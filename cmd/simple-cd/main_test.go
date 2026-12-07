package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mtze/simple-cd/internal/config"
)

func TestProcessRunnerRefusesHTTPS(t *testing.T) {
	t.Setenv("SIMPLECD_RUNNER", "process")
	if _, err := newRunner("https://cd.example.org"); err == nil {
		t.Fatal("process runner accepted an https base URL")
	}
	if _, err := newRunner("http://127.0.0.1:8080"); err != nil {
		t.Fatal(err)
	}
}

func TestServerSecretsFromVault(t *testing.T) {
	var role string
	broad := false
	vaultSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/auth/simple-cd-kubernetes/login":
			var body map[string]string
			json.NewDecoder(r.Body).Decode(&body)
			role = body["role"]
			json.NewEncoder(w).Encode(map[string]any{"auth": map[string]any{"client_token": "t", "lease_duration": 900}})
		case "/v1/sys/capabilities-self":
			c := []string{"deny"}
			if broad {
				c = []string{"read"}
			}
			json.NewEncoder(w).Encode(map[string]any{"capabilities": c})
		case "/v1/secret/data/simple-cd/server":
			json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"data": map[string]any{
				"database_url": "postgres://from-vault", "github_webhook_secret": "hook-from-vault"}}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer vaultSrv.Close()
	token := filepath.Join(t.TempDir(), "token")
	os.WriteFile(token, []byte("sa-jwt"), 0o600)
	t.Setenv("VAULT_ADDR", vaultSrv.URL)
	t.Setenv("SIMPLECD_VAULT_SERVER_ROLE", "simple-cd-server")
	t.Setenv("SIMPLECD_SA_TOKEN_FILE", token)
	t.Setenv("SIMPLECD_GITHUB_WEBHOOK_SECRET", "hook-from-env")
	t.Cleanup(func() { fromVault = map[string]string{} })
	cfg := &config.Config{Targets: []config.Target{{ID: "app-test"}}}

	if err := loadServerSecrets(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	if role != "simple-cd-server" || env("SIMPLECD_DATABASE_URL", "") != "postgres://from-vault" ||
		env("SIMPLECD_GITHUB_WEBHOOK_SECRET", "") != "hook-from-env" {
		t.Errorf("role %q, database %q, webhook %q", role, env("SIMPLECD_DATABASE_URL", ""), env("SIMPLECD_GITHUB_WEBHOOK_SECRET", ""))
	}

	broad = true
	if err := loadServerSecrets(context.Background(), cfg); err == nil || !strings.Contains(err.Error(), "must not reach target secrets") {
		t.Errorf("too broad a policy: %v", err)
	}
}
