// Package auth implements the Keycloak login: OIDC authorization code flow
// with PKCE, server-side sessions in Postgres and RP-initiated logout, and
// the bearer tokens of MCP clients.
// Roles come from the client roles in the ID token or access token
// (resource_access.<client>.roles).
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/Mtze/simple-cd/internal/core"
	"github.com/Mtze/simple-cd/internal/store"
	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

type Config struct {
	Issuer       string
	ClientID     string
	ClientSecret string
	BaseURL      string // public URL of simple-cd, e.g. https://cd.example.org
	SessionTTL   time.Duration
	RoleRefresh  time.Duration // how old the roles of a session may get; 0 reads them at login only
	MCPClientID  string        // public client whose access tokens /mcp accepts; empty turns bearer tokens off
}

type Auth struct {
	cfg        Config
	store      *store.Store
	provider   *oidc.Provider
	verifier   *oidc.IDTokenVerifier
	oauth      oauth2.Config
	endURL     string
	secure     bool
	cookieKey  string
	loginKey   string
	refreshKey string
}

// New discovers the provider. It fails fast when Keycloak is unreachable,
// so a misconfigured deployment does not start half-working.
func New(ctx context.Context, cfg Config, s *store.Store) (*Auth, error) {
	provider, err := oidc.NewProvider(ctx, cfg.Issuer)
	if err != nil {
		return nil, fmt.Errorf("oidc discovery: %w", err)
	}
	var meta struct {
		EndSession string `json:"end_session_endpoint"`
	}
	if err := provider.Claims(&meta); err != nil {
		return nil, err
	}
	if cfg.SessionTTL == 0 {
		cfg.SessionTTL = 4 * time.Hour
	}
	secure := strings.HasPrefix(cfg.BaseURL, "https://")
	name, login, refresh := "simplecd_session", "simplecd_login", "simplecd_refresh"
	if secure {
		// only sent over https, host-only, path /
		name, login, refresh = "__Host-"+name, "__Host-"+login, "__Host-"+refresh
	}
	return &Auth{
		cfg: cfg, store: s, provider: provider,
		verifier: provider.Verifier(&oidc.Config{ClientID: cfg.ClientID}),
		oauth: oauth2.Config{
			ClientID: cfg.ClientID, ClientSecret: cfg.ClientSecret, Endpoint: provider.Endpoint(),
			RedirectURL: strings.TrimSuffix(cfg.BaseURL, "/") + "/auth/callback",
			Scopes:      []string{oidc.ScopeOpenID, "profile", "email"},
		},
		endURL: meta.EndSession, secure: secure, cookieKey: name, loginKey: login, refreshKey: refresh,
	}, nil
}

func randomString(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand never fails on supported platforms
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func hashID(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:])
}

// safeReturn only allows local paths, so the login cannot redirect elsewhere.
// Parsing rejects control characters such as a tab, which browsers drop
// ("/\t/evil" becomes "//evil"); a backslash counts as a slash in browsers.
func safeReturn(p string) string {
	u, err := url.Parse(p)
	if err != nil || u.Scheme != "" || u.Host != "" || u.Opaque != "" || !strings.HasPrefix(u.Path, "/") ||
		strings.Contains(p, "\\") || strings.HasPrefix(path.Clean(u.Path)+"/", "/auth/") {
		return "/"
	}
	u.Path, u.RawPath, u.Fragment = path.Clean(u.Path), "", ""
	return u.RequestURI()
}

// loginState lives in a short-lived cookie between Login and Callback, so
// only the browser that started a login can finish it, and anonymous login
// requests store nothing on the server.
type loginState struct {
	State    string `json:"s"`
	Verifier string `json:"v"`
	Nonce    string `json:"n"`
	Return   string `json:"r"`
}

// Login starts the authorization code flow with PKCE.
func (a *Auth) Login(w http.ResponseWriter, r *http.Request) {
	ls := loginState{State: randomString(24), Verifier: oauth2.GenerateVerifier(), Nonce: randomString(24),
		Return: safeReturn(r.URL.Query().Get("return"))}
	raw, _ := json.Marshal(ls)
	c := a.cookie(base64.RawURLEncoding.EncodeToString(raw), 600)
	c.Name = a.loginCookieName(ls.State)
	http.SetCookie(w, c)
	url := a.oauth.AuthCodeURL(ls.State, oauth2.S256ChallengeOption(ls.Verifier), oidc.Nonce(ls.Nonce))
	http.Redirect(w, r, url, http.StatusFound)
}

// loginCookieName is unique per login, so logins in several tabs at once do
// not overwrite each other.
func (a *Auth) loginCookieName(state string) string {
	return a.loginKey + "-" + state[:min(len(state), 12)]
}

// takeLoginState reads and clears the login cookie; it must match the state
// Keycloak sent back.
func (a *Auth) takeLoginState(w http.ResponseWriter, r *http.Request) (loginState, bool) {
	var ls loginState
	state := r.URL.Query().Get("state")
	c, err := r.Cookie(a.loginCookieName(state))
	if state == "" || err != nil {
		return ls, false
	}
	clear := a.cookie("", -1)
	clear.Name = c.Name
	http.SetCookie(w, clear)
	raw, err := base64.RawURLEncoding.DecodeString(c.Value)
	if err != nil || json.Unmarshal(raw, &ls) != nil || ls.State != state {
		return ls, false
	}
	ls.Return = safeReturn(ls.Return)
	return ls, true
}

// reservedNames are the actors the server records for its own actions; a
// person with such a name would be indistinguishable in the audit log.
var reservedNames = []string{core.SystemActor, core.AutoDeployActor, "github"}

// Callback finishes the login and creates the session.
func (a *Auth) Callback(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := r.URL.Query()
	if e := q.Get("error"); e != "" {
		http.Error(w, "login failed: "+e, http.StatusUnauthorized)
		return
	}
	req, ok := a.takeLoginState(w, r)
	if !ok {
		http.Error(w, "login expired, please try again", http.StatusBadRequest)
		return
	}
	tok, err := a.oauth.Exchange(ctx, q.Get("code"), oauth2.VerifierOption(req.Verifier))
	if err != nil {
		slog.Warn("code exchange failed", "err", err)
		http.Error(w, "login failed", http.StatusUnauthorized)
		return
	}
	rawID, _ := tok.Extra("id_token").(string)
	idTok, err := a.verifier.Verify(ctx, rawID)
	if err != nil || idTok.Nonce != req.Nonce {
		slog.Warn("id token rejected", "err", err)
		http.Error(w, "login failed", http.StatusUnauthorized)
		return
	}
	var claims Claims
	if err := idTok.Claims(&claims); err != nil {
		http.Error(w, "login failed", http.StatusUnauthorized)
		return
	}
	user := claims.User(a.cfg.ClientID)
	if len(user.Roles) == 0 || slices.Contains(reservedNames, user.Username) {
		slog.Info("login refused", "user", user.Username, "roles", len(user.Roles))
		http.Error(w, "your account has no access to simple-cd, ask an administrator for a role", http.StatusForbidden)
		return
	}
	id := randomString(32)
	err = a.store.CreateSession(ctx, store.Session{
		IDHash: hashID(id), Subject: idTok.Subject, Username: user.Username, Name: user.Name, Email: user.Email,
		Roles: user.Roles, IDToken: rawID, ExpiresAt: time.Now().Add(a.cfg.SessionTTL),
	})
	if err != nil {
		slog.Error("create session", "err", err)
		http.Error(w, "login failed", http.StatusInternalServerError)
		return
	}
	a.store.Audit(ctx, user.Username, "auth.login", "", map[string]any{"roles": user.Roles})
	http.SetCookie(w, a.cookie(id, int(a.cfg.SessionTTL.Seconds())))
	if a.cfg.RoleRefresh > 0 {
		if tok.RefreshToken == "" {
			slog.Warn("Keycloak sent no refresh token, the session ends at its first role refresh", "user", user.Username)
		} else {
			http.SetCookie(w, a.refreshCookie(tok.RefreshToken, int(a.cfg.SessionTTL.Seconds())))
		}
	}
	http.Redirect(w, r, req.Return, http.StatusFound)
}

func (a *Auth) cookie(value string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name: a.cookieKey, Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: a.secure, SameSite: http.SameSiteLaxMode,
	}
}

// refreshCookie holds the Keycloak refresh token. It lives only in the
// browser: the server never stores it, so a database leak yields none.
func (a *Auth) refreshCookie(value string, maxAge int) *http.Cookie {
	c := a.cookie(value, maxAge)
	c.Name = a.refreshKey
	return c
}

// Logout deletes the session and returns the Keycloak end-session URL.
func (a *Auth) Logout(w http.ResponseWriter, r *http.Request) {
	var idToken string
	if c, err := r.Cookie(a.cookieKey); err == nil {
		if s, err := a.store.Session(r.Context(), hashID(c.Value)); err == nil {
			idToken = s.IDToken
			a.store.Audit(r.Context(), s.Username, "auth.logout", "", nil)
		}
		a.store.DeleteSession(r.Context(), hashID(c.Value))
	}
	http.SetCookie(w, a.cookie("", -1))
	http.SetCookie(w, a.refreshCookie("", -1))
	logout := strings.TrimSuffix(a.cfg.BaseURL, "/") + "/"
	if a.endURL != "" {
		q := url.Values{"client_id": {a.cfg.ClientID}, "post_logout_redirect_uri": {logout}}
		if idToken != "" {
			q.Set("id_token_hint", idToken)
		}
		logout = a.endURL + "?" + q.Encode()
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"logoutUrl": logout})
}

type ctxKey struct{}

// Middleware loads the session. Requests without one get 401; the UI then
// sends the browser to /auth/login, which is instant with an SSO session.
func (a *Auth) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(a.cookieKey)
		if err != nil {
			unauthenticated(w)
			return
		}
		s, err := a.store.Session(r.Context(), hashID(c.Value))
		if errors.Is(err, store.ErrNotFound) {
			unauthenticated(w)
			return
		}
		if err != nil {
			http.Error(w, "session lookup failed", http.StatusInternalServerError)
			return
		}
		if a.cfg.RoleRefresh > 0 && time.Since(s.RolesCheckedAt) > a.cfg.RoleRefresh && !a.refresh(w, r, s) {
			unauthenticated(w)
			return
		}
		u := core.User{Username: s.Username, Name: s.Name, Email: s.Email, Roles: s.Roles}
		next.ServeHTTP(w, r.WithContext(WithUser(r.Context(), u)))
	})
}

// refresh renews the roles of a due session with the refresh token, so role
// changes and disabled users in Keycloak take effect within RoleRefresh.
// It updates s and returns false when the session has ended.
func (a *Auth) refresh(w http.ResponseWriter, r *http.Request, s *store.Session) bool {
	ctx := r.Context()
	if won, err := a.store.ClaimRoleRefresh(ctx, s.IDHash, s.RolesCheckedAt); err != nil || !won {
		return true // another request refreshes this session
	}
	end := func(reason string) bool {
		slog.Info("session ended at role refresh", "user", s.Username, "reason", reason)
		a.store.DeleteSession(ctx, s.IDHash)
		http.SetCookie(w, a.cookie("", -1))
		http.SetCookie(w, a.refreshCookie("", -1))
		return false
	}
	// Without the cookie a disabled user could keep an old session alive.
	c, err := r.Cookie(a.refreshKey)
	if err != nil || c.Value == "" {
		return end("no refresh token")
	}
	rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tok, err := a.oauth.TokenSource(rctx, &oauth2.Token{RefreshToken: c.Value}).Token()
	var re *oauth2.RetrieveError
	if errors.As(err, &re) && re.ErrorCode == "invalid_grant" {
		return end("refresh token rejected")
	}
	// A Keycloak outage must not lock everyone out; the session TTL still applies.
	keep := func(err error) bool {
		slog.Warn("role refresh failed, keeping the roles", "user", s.Username, "err", err)
		return true
	}
	if err != nil {
		return keep(err)
	}
	rawID, _ := tok.Extra("id_token").(string)
	idTok, err := a.verifier.Verify(rctx, rawID)
	if err != nil {
		return keep(err)
	}
	var claims Claims
	if err := idTok.Claims(&claims); err != nil {
		return keep(err)
	}
	if idTok.Subject != s.Subject {
		return end("other subject")
	}
	user := claims.User(a.cfg.ClientID)
	if len(user.Roles) == 0 {
		return end("no role")
	}
	if !slices.Equal(slices.Sorted(slices.Values(s.Roles)), slices.Sorted(slices.Values(user.Roles))) {
		a.store.Audit(ctx, s.Username, "auth.roles", "", map[string]any{"old": s.Roles, "new": user.Roles})
	}
	if err := a.store.UpdateSessionUser(ctx, s.IDHash, user.Name, user.Email, user.Roles); err != nil {
		slog.Error("store refreshed roles", "err", err)
	}
	s.Name, s.Email, s.Roles = user.Name, user.Email, user.Roles
	if tok.RefreshToken != "" && tok.RefreshToken != c.Value {
		http.SetCookie(w, a.refreshCookie(tok.RefreshToken, int(time.Until(s.ExpiresAt).Seconds())))
	}
	return true
}

var errBearer = errors.New("invalid bearer token")

// BearerUser checks an access token of the MCP client. The audience check
// alone is not enough: the ID token of a browser login also has the server's
// client as audience, so the token must be an access token (typ Bearer)
// issued to the MCP client (azp).
func (a *Auth) BearerUser(ctx context.Context, raw string) (core.User, error) {
	if a.cfg.MCPClientID == "" {
		return core.User{}, errBearer
	}
	tok, err := a.verifier.Verify(ctx, raw)
	if err != nil {
		return core.User{}, err
	}
	var claims Claims
	if err := tok.Claims(&claims); err != nil {
		return core.User{}, err
	}
	if claims.Type != "Bearer" || claims.AuthorizedParty != a.cfg.MCPClientID {
		return core.User{}, errBearer
	}
	user := claims.User(a.cfg.ClientID)
	if len(user.Roles) == 0 || slices.Contains(reservedNames, user.Username) {
		return core.User{}, errBearer
	}
	return user, nil
}

func unauthenticated(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	w.Write([]byte(`{"error":"unauthenticated","code":"unauthenticated"}`))
}

func WithUser(ctx context.Context, u core.User) context.Context {
	return context.WithValue(ctx, ctxKey{}, u)
}

// UserFrom returns the logged-in user; only valid behind Middleware.
func UserFrom(ctx context.Context) core.User {
	u, _ := ctx.Value(ctxKey{}).(core.User)
	return u
}

// Claims are the token claims we use.
type Claims struct {
	Subject           string `json:"sub"`
	Type              string `json:"typ"` // Keycloak: "ID" or "Bearer"
	AuthorizedParty   string `json:"azp"`
	PreferredUsername string `json:"preferred_username"`
	Name              string `json:"name"`
	Email             string `json:"email"`
	ResourceAccess    map[string]struct {
		Roles []string `json:"roles"`
	} `json:"resource_access"`
}

// User maps claims to a user with the client roles of clientID.
func (c Claims) User(clientID string) core.User {
	username := c.PreferredUsername
	if username == "" {
		username = c.Subject
	}
	roles := c.ResourceAccess[clientID].Roles
	if roles == nil {
		roles = []string{}
	}
	return core.User{Username: username, Name: c.Name, Email: c.Email, Roles: roles}
}
