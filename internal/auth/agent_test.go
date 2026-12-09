package auth

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
)

// fakeVaultOIDC serves Vault's discovery document and keys. The issuer is
// Vault's api_addr, which differs from the address the server uses.
func fakeVaultOIDC(t *testing.T) (*httptest.Server, func(claims map[string]any) string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	jwk := jose.JSONWebKey{Key: &key.PublicKey, KeyID: "k1", Algorithm: "RS256", Use: "sig"}
	const issuer = "https://vault.internal:8200/v1/identity/oidc"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/identity/oidc/.well-known/openid-configuration":
			json.NewEncoder(w).Encode(map[string]any{"issuer": issuer, "jwks_uri": issuer + "/.well-known/keys"})
		case "/v1/identity/oidc/.well-known/keys":
			json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{jwk}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: jose.JSONWebKey{Key: key, KeyID: "k1"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sign := func(claims map[string]any) string {
		base := map[string]any{"iss": issuer, "aud": "simple-cd-server", "sub": "entity-1",
			"iat": time.Now().Unix(), "exp": time.Now().Add(15 * time.Minute).Unix()}
		for k, v := range claims {
			base[k] = v
		}
		payload, _ := json.Marshal(base)
		obj, err := signer.Sign(payload)
		if err != nil {
			t.Fatal(err)
		}
		tok, _ := obj.CompactSerialize()
		return tok
	}
	return srv, sign
}

func TestAgentVerifier(t *testing.T) {
	srv, sign := fakeVaultOIDC(t)
	v := &AgentVerifier{VaultAddr: srv.URL}
	ctx := context.Background()

	target, exp, err := v.Verify(ctx, sign(map[string]any{"simple_cd_target": "app-test"}))
	if err != nil || target != "app-test" || time.Until(exp) < 14*time.Minute {
		t.Fatalf("valid token: %q %v %v", target, exp, err)
	}
	for name, claims := range map[string]map[string]any{
		"no target claim": {},
		"empty target":    {"simple_cd_target": ""},
		"other audience":  {"simple_cd_target": "app-test", "aud": "someone-else"},
		"expired":         {"simple_cd_target": "app-test", "exp": time.Now().Add(-time.Minute).Unix()},
		"other issuer":    {"simple_cd_target": "app-test", "iss": "https://evil.example.org"},
	} {
		if _, _, err := v.Verify(ctx, sign(claims)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	tok := sign(map[string]any{"simple_cd_target": "app-test"})
	if _, _, err := v.Verify(ctx, tok[:len(tok)-4]+"AAAA"); err == nil || !strings.Contains(err.Error(), "signature") {
		t.Errorf("forged signature: %v", err)
	}
}

func TestAgentVerifierVaultDown(t *testing.T) {
	v := &AgentVerifier{VaultAddr: "http://127.0.0.1:1"}
	if _, _, err := v.Verify(context.Background(), "x.y.z"); err == nil {
		t.Fatal("verified without Vault")
	}
}
