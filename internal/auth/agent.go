package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Mtze/simple-cd/internal/agentapi"
	"github.com/coreos/go-oidc/v3/oidc"
)

// AgentVerifier checks the Vault identity tokens of target agents. It needs
// no Vault token: the signing keys are public. It reads the issuer from
// Vault's discovery document but loads the keys from VaultAddr, because the
// issuer carries Vault's api_addr, which the server may not reach.
type AgentVerifier struct {
	VaultAddr string
	HTTP      *http.Client

	mu       sync.Mutex
	verifier *oidc.IDTokenVerifier
}

// Verify returns the target the token was issued for and when it expires.
func (v *AgentVerifier) Verify(ctx context.Context, token string) (string, time.Time, error) {
	ver, err := v.load(ctx)
	if err != nil {
		return "", time.Time{}, err
	}
	id, err := ver.Verify(ctx, token)
	if err != nil {
		return "", time.Time{}, err
	}
	var claims map[string]any
	if err := id.Claims(&claims); err != nil {
		return "", time.Time{}, err
	}
	// An entity without the metadata gets a valid token with an empty claim.
	target, _ := claims[agentapi.TargetClaim].(string)
	if target == "" {
		return "", time.Time{}, fmt.Errorf("token has no %s claim", agentapi.TargetClaim)
	}
	return target, id.Expiry, nil
}

func (v *AgentVerifier) load(ctx context.Context) (*oidc.IDTokenVerifier, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.verifier != nil {
		return v.verifier, nil
	}
	if v.VaultAddr == "" {
		return nil, errors.New("target agents need VAULT_ADDR")
	}
	client := v.HTTP
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	base := strings.TrimRight(v.VaultAddr, "/") + "/v1/identity/oidc"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/.well-known/openid-configuration", nil)
	if err != nil {
		return nil, err
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("vault oidc discovery: %w", err)
	}
	defer res.Body.Close()
	var doc struct {
		Issuer string `json:"issuer"`
	}
	if res.StatusCode != http.StatusOK || json.NewDecoder(res.Body).Decode(&doc) != nil || doc.Issuer == "" {
		return nil, fmt.Errorf("vault oidc discovery: %s", res.Status)
	}
	// The key set keeps its own context for later refreshes.
	keys := oidc.NewRemoteKeySet(oidc.ClientContext(context.Background(), client), base+"/.well-known/keys")
	v.verifier = oidc.NewVerifier(doc.Issuer, keys, &oidc.Config{ClientID: agentapi.Audience})
	return v.verifier, nil
}
