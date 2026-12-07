// Package vault is the small Vault client of simple-cd: login, KV v2 reads,
// capability checks and identity tokens, over plain HTTP.
//
// Every secret simple-cd uses lives below one prefix of one KV v2 mount
// (docs/adr/0016-secrets-only-in-vault-with-policy-per-reader.md):
//
//	<mount>/<prefix>/server                   the server's own secrets
//	<mount>/<prefix>/targets/<id>             one target's secrets
//	<mount>/<prefix>/_freeze                  stops all deployments while it exists
//	<mount>/<prefix>/targets/<id>/_freeze     stops one target's deployments
package vault

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// Layout names the KV v2 mount and the prefix below it.
type Layout struct {
	Mount  string // default "secret"
	Prefix string // default "simple-cd"
}

// LayoutFromEnv reads SIMPLECD_VAULT_KV_MOUNT and SIMPLECD_VAULT_PREFIX.
func LayoutFromEnv(getenv func(string) string) Layout {
	l := Layout{Mount: getenv("SIMPLECD_VAULT_KV_MOUNT"), Prefix: getenv("SIMPLECD_VAULT_PREFIX")}
	if l.Mount == "" {
		l.Mount = "secret"
	}
	if l.Prefix == "" {
		l.Prefix = "simple-cd"
	}
	return l
}

func (l Layout) Server() string                { return l.Mount + "/" + l.Prefix + "/server" }
func (l Layout) Target(id string) string       { return l.Mount + "/" + l.Prefix + "/targets/" + id }
func (l Layout) GlobalFreeze() string          { return l.Mount + "/" + l.Prefix + "/_freeze" }
func (l Layout) TargetFreeze(id string) string { return l.Target(id) + "/_freeze" }

// DataPath turns a KV v2 secret path such as "secret/simple-cd/server" into
// the API path the policies name ("secret/data/simple-cd/server").
func DataPath(p string) string {
	mount, rest, _ := strings.Cut(strings.Trim(p, "/"), "/")
	return mount + "/data/" + rest
}

// Login returns a fresh client token and how long it lives.
type Login func(ctx context.Context, c *Client) (token string, ttl time.Duration, err error)

// Client talks to one Vault. It logs in on first use and again before the
// token expires, so long-running target agents keep working.
type Client struct {
	Addr      string
	Namespace string // Vault Enterprise namespace, optional
	HTTP      *http.Client
	Login     Login

	mu      sync.Mutex
	token   string
	expires time.Time
}

// New returns a client for addr with the given login.
func New(addr string, login Login) *Client {
	return &Client{Addr: strings.TrimRight(addr, "/"), Login: login, HTTP: &http.Client{Timeout: 30 * time.Second}}
}

// Token logs in with a fixed token (local development and tests).
func Token(token string) Login {
	return func(context.Context, *Client) (string, time.Duration, error) { return token, 0, nil }
}

// JWT logs in at a Kubernetes or JWT auth mount with a token read from file
// at every login, because projected tokens rotate.
func JWT(mount, role, tokenFile string) Login {
	return func(ctx context.Context, c *Client) (string, time.Duration, error) {
		jwt, err := os.ReadFile(tokenFile)
		if err != nil {
			return "", 0, fmt.Errorf("read service account token: %w", err)
		}
		return c.login(ctx, mount, map[string]string{"role": role, "jwt": strings.TrimSpace(string(jwt))})
	}
}

// AppRole logs in with role_id and secret_id from a file of "key=value" lines.
func AppRole(mount, file string) Login {
	return func(ctx context.Context, c *Client) (string, time.Duration, error) {
		data, err := os.ReadFile(file)
		if err != nil {
			return "", 0, fmt.Errorf("read AppRole file: %w", err)
		}
		creds := map[string]string{}
		for _, line := range strings.Split(string(data), "\n") {
			if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
				creds[strings.TrimSpace(k)] = strings.TrimSpace(v)
			}
		}
		if creds["role_id"] == "" || creds["secret_id"] == "" {
			return "", 0, fmt.Errorf("AppRole file %s needs the lines role_id=... and secret_id=...", file)
		}
		return c.login(ctx, mount, map[string]string{"role_id": creds["role_id"], "secret_id": creds["secret_id"]})
	}
}

func (c *Client) login(ctx context.Context, mount string, body map[string]string) (string, time.Duration, error) {
	b, _ := json.Marshal(body)
	var resp struct {
		Auth struct {
			ClientToken   string `json:"client_token"`
			LeaseDuration int    `json:"lease_duration"`
		} `json:"auth"`
	}
	if _, err := c.call(ctx, "", http.MethodPost, "/v1/auth/"+mount+"/login", b, &resp); err != nil {
		return "", 0, fmt.Errorf("vault login at %s: %w", mount, err)
	}
	if resp.Auth.ClientToken == "" {
		return "", 0, fmt.Errorf("vault login at %s: no client token in response", mount)
	}
	return resp.Auth.ClientToken, time.Duration(resp.Auth.LeaseDuration) * time.Second, nil
}

// tokenFor returns a valid token, logging in when there is none or it is
// about to expire.
func (c *Client) tokenFor(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" && (c.expires.IsZero() || time.Until(c.expires) > time.Minute) {
		return c.token, nil
	}
	if c.Login == nil {
		return "", errors.New("vault: no login configured")
	}
	tok, ttl, err := c.Login(ctx, c)
	if err != nil {
		return "", err
	}
	c.token, c.expires = tok, time.Time{}
	if ttl > 0 {
		c.expires = time.Now().Add(ttl)
	}
	return tok, nil
}

// Forget drops the token, so the next call logs in again.
func (c *Client) Forget() {
	c.mu.Lock()
	c.token = ""
	c.mu.Unlock()
}

// StatusError is a Vault answer other than 200.
type StatusError struct {
	Code   int
	Errors []string
}

func (e *StatusError) Error() string {
	msg := strings.Join(e.Errors, "; ")
	if msg == "" {
		msg = "no error message"
	}
	return fmt.Sprintf("%d %s: %s", e.Code, http.StatusText(e.Code), msg)
}

// IsNotFound reports a plain "no secret here": 404 with an empty errors list.
// A 404 from a missing mount or route carries a message and is not this.
func IsNotFound(err error) bool {
	var se *StatusError
	return errors.As(err, &se) && se.Code == http.StatusNotFound && len(se.Errors) == 0
}

func (c *Client) do(ctx context.Context, method, path string, body []byte, out any) error {
	tok, err := c.tokenFor(ctx)
	if err != nil {
		return err
	}
	_, err = c.call(ctx, tok, method, path, body, out)
	return err
}

func (c *Client) call(ctx context.Context, token, method, path string, body []byte, out any) (int, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Addr+path, rd)
	if err != nil {
		return 0, err
	}
	if token != "" {
		req.Header.Set("X-Vault-Token", token)
	}
	if c.Namespace != "" {
		req.Header.Set("X-Vault-Namespace", c.Namespace)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.HTTP.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return res.StatusCode, err
	}
	if res.StatusCode != http.StatusOK {
		// Vault error bodies only carry messages, never secret data.
		var e struct {
			Errors []string `json:"errors"`
		}
		_ = json.Unmarshal(data, &e)
		return res.StatusCode, &StatusError{Code: res.StatusCode, Errors: e.Errors}
	}
	if out == nil {
		return res.StatusCode, nil
	}
	return res.StatusCode, json.Unmarshal(data, out)
}

// Read returns the data of a KV v2 secret such as "secret/simple-cd/server".
func (c *Client) Read(ctx context.Context, p string) (map[string]any, error) {
	var resp struct {
		Data struct {
			Data map[string]any `json:"data"`
		} `json:"data"`
	}
	if err := c.do(ctx, http.MethodGet, "/v1/"+DataPath(p), nil, &resp); err != nil {
		return nil, fmt.Errorf("vault secret %q: %w", p, err)
	}
	if resp.Data.Data == nil {
		return map[string]any{}, nil
	}
	return resp.Data.Data, nil
}

// Exists reports whether a KV v2 secret exists. Only a 404 with an empty
// errors list means no; every other answer is an error, so a wrong mount or
// a missing right can never switch a freeze off.
func (c *Client) Exists(ctx context.Context, p string) (bool, map[string]any, error) {
	data, err := c.Read(ctx, p)
	if IsNotFound(err) {
		return false, nil, nil
	}
	if err != nil {
		return false, nil, err
	}
	return true, data, nil
}

// Capabilities returns the caller's capabilities on a path.
func (c *Client) Capabilities(ctx context.Context, p string) ([]string, error) {
	body, _ := json.Marshal(map[string][]string{"paths": {p}})
	var resp struct {
		Capabilities []string `json:"capabilities"`
		Data         struct {
			Capabilities []string `json:"capabilities"`
		} `json:"data"`
	}
	if err := c.do(ctx, http.MethodPost, "/v1/sys/capabilities-self", body, &resp); err != nil {
		return nil, fmt.Errorf("vault capabilities on %q: %w", p, err)
	}
	if len(resp.Data.Capabilities) > 0 {
		return resp.Data.Capabilities, nil
	}
	return resp.Capabilities, nil
}

// IdentityToken fetches a signed identity token of the caller's entity.
func (c *Client) IdentityToken(ctx context.Context, role string) (string, error) {
	var resp struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	if err := c.do(ctx, http.MethodGet, "/v1/identity/oidc/token/"+role, nil, &resp); err != nil {
		return "", fmt.Errorf("vault identity token %s: %w", role, err)
	}
	if resp.Data.Token == "" {
		return "", fmt.Errorf("vault identity token %s: empty", role)
	}
	return resp.Data.Token, nil
}

// Health checks that Vault answers and is unsealed.
func (c *Client) Health(ctx context.Context) error {
	code, err := c.call(ctx, "", http.MethodGet, "/v1/sys/health?standbyok=true&perfstandbyok=true", nil, nil)
	if err != nil {
		return err
	}
	if code != http.StatusOK {
		return fmt.Errorf("vault health: %d", code)
	}
	return nil
}

// Claims decodes the payload of a JWT without checking it. Only for tokens
// that came straight from Vault over TLS, such as our own identity token.
func Claims(token string) (map[string]any, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, errors.New("not a JWT")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, err
	}
	var claims map[string]any
	return claims, json.Unmarshal(payload, &claims)
}

// String returns key from secret data. A missing required key is an error
// that names the key but never a value.
func String(data map[string]any, ref, key string, required bool) (string, error) {
	raw, ok := data[key]
	if !ok || raw == nil {
		if required {
			return "", fmt.Errorf("vault secret %q has no key %q", ref, key)
		}
		return "", nil
	}
	s, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("vault secret %q: key %q is not a string", ref, key)
	}
	if required && s == "" {
		return "", fmt.Errorf("vault secret %q: key %q is empty", ref, key)
	}
	return s, nil
}
