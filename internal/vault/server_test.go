package vault

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestServerSecrets(t *testing.T) {
	caps := map[string][]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/sys/capabilities-self":
			var body struct{ Paths []string }
			json.NewDecoder(r.Body).Decode(&body)
			c, ok := caps[body.Paths[0]]
			if !ok {
				c = []string{"deny"}
			}
			json.NewEncoder(w).Encode(map[string]any{"capabilities": c, body.Paths[0]: c})
		case "/v1/secret/data/simple-cd/server":
			json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"data": map[string]any{
				"database_url": "postgres://db", "github_webhook_secret": "hook"}}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := New(srv.URL, Token("t"))
	l := LayoutFromEnv(func(string) string { return "" })
	ctx := context.Background()

	got, err := ServerSecrets(ctx, c, l, []string{"app-test"})
	if err != nil || got["database_url"] != "postgres://db" || got["github_webhook_secret"] != "hook" {
		t.Fatalf("secrets %v, %v", got, err)
	}

	for name, c2 := range map[string]map[string][]string{
		"made-up target":    {"secret/data/simple-cd/targets/x": {"read"}},
		"configured target": {"secret/data/simple-cd/targets/app-test": {"read"}},
		"root token":        {"secret/data/simple-cd/targets/x": {"root"}},
	} {
		caps = c2
		_, err := ServerSecrets(ctx, c, l, []string{"app-test"})
		if err == nil || !strings.Contains(err.Error(), "must not reach target secrets") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
