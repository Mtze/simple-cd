package vault

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeVault answers logins at auth/<mount>/login with a token per login and
// serves secrets to any token it issued.
func fakeVault(t *testing.T, ttl int, secrets map[string]map[string]any, raw map[string]string) (*httptest.Server, *[]map[string]string) {
	t.Helper()
	var logins []map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/login") {
			var body map[string]string
			json.NewDecoder(r.Body).Decode(&body)
			logins = append(logins, body)
			json.NewEncoder(w).Encode(map[string]any{"auth": map[string]any{"client_token": "t", "lease_duration": ttl}})
			return
		}
		if r.Header.Get("X-Vault-Token") != "t" {
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte(`{"errors":["permission denied"]}`))
			return
		}
		p := strings.TrimPrefix(r.URL.Path, "/v1/")
		if body, ok := raw[p]; ok {
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(body))
			return
		}
		data, ok := secrets[p]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"errors":[]}`))
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"data": data}})
	}))
	t.Cleanup(srv.Close)
	return srv, &logins
}

func TestLayout(t *testing.T) {
	l := LayoutFromEnv(func(string) string { return "" })
	if l.Target("app") != "secret/simple-cd/targets/app" || l.TargetFreeze("app") != "secret/simple-cd/targets/app/_freeze" ||
		l.GlobalFreeze() != "secret/simple-cd/_freeze" || l.Server() != "secret/simple-cd/server" {
		t.Errorf("default layout %+v", l)
	}
	if got := DataPath("kv/team/x"); got != "kv/data/team/x" {
		t.Errorf("DataPath = %q", got)
	}
}

func TestJWTLoginRereadsTokenAndRenews(t *testing.T) {
	srv, logins := fakeVault(t, 30, map[string]map[string]any{"secret/data/a": {"k": "v"}}, nil)
	file := filepath.Join(t.TempDir(), "jwt")
	os.WriteFile(file, []byte("first\n"), 0o600)
	c := New(srv.URL, JWT("simple-cd-kubernetes", "simple-cd-agent", file))
	ctx := context.Background()
	if _, err := c.Read(ctx, "secret/a"); err != nil {
		t.Fatal(err)
	}
	// A TTL under a minute counts as about to expire: the next call logs in again
	// and picks up the rotated token file.
	os.WriteFile(file, []byte("second"), 0o600)
	if _, err := c.Read(ctx, "secret/a"); err != nil {
		t.Fatal(err)
	}
	if len(*logins) != 2 || (*logins)[0]["jwt"] != "first" || (*logins)[1]["jwt"] != "second" || (*logins)[1]["role"] != "simple-cd-agent" {
		t.Errorf("logins %v", *logins)
	}
}

func TestAppRoleFile(t *testing.T) {
	srv, logins := fakeVault(t, 900, map[string]map[string]any{"secret/data/a": {}}, nil)
	file := filepath.Join(t.TempDir(), "approle")
	os.WriteFile(file, []byte("role_id = r1\nsecret_id=s1\n"), 0o600)
	c := New(srv.URL, AppRole("simple-cd-approle", file))
	for range 2 {
		if _, err := c.Read(context.Background(), "secret/a"); err != nil {
			t.Fatal(err)
		}
	}
	if len(*logins) != 1 || (*logins)[0]["role_id"] != "r1" || (*logins)[0]["secret_id"] != "s1" {
		t.Errorf("logins %v", *logins)
	}

	os.WriteFile(file, []byte("role_id=r1\n"), 0o600)
	c = New(srv.URL, AppRole("simple-cd-approle", file))
	if _, err := c.Read(context.Background(), "secret/a"); err == nil || !strings.Contains(err.Error(), "secret_id") {
		t.Errorf("err = %v", err)
	}
}

func TestExists(t *testing.T) {
	srv, _ := fakeVault(t, 0, map[string]map[string]any{"secret/data/on": {"reason": "x"}},
		map[string]string{"secret/data/odd": `{"errors":["no handler for route"]}`})
	c := New(srv.URL, Token("t"))
	ctx := context.Background()
	if ok, data, err := c.Exists(ctx, "secret/on"); !ok || err != nil || data["reason"] != "x" {
		t.Errorf("on: %v %v %v", ok, data, err)
	}
	if ok, _, err := c.Exists(ctx, "secret/off"); ok || err != nil {
		t.Errorf("off: %v %v", ok, err)
	}
	if _, _, err := c.Exists(ctx, "secret/odd"); err == nil {
		t.Error("a 404 with errors must be an error")
	}
	if _, _, err := New(srv.URL, Token("wrong")).Exists(ctx, "secret/off"); err == nil {
		t.Error("403 must be an error")
	}
}

func TestString(t *testing.T) {
	data := map[string]any{"a": "1", "n": 2.0}
	if v, err := String(data, "p", "a", true); v != "1" || err != nil {
		t.Errorf("a: %q %v", v, err)
	}
	if v, err := String(data, "p", "missing", false); v != "" || err != nil {
		t.Errorf("optional: %q %v", v, err)
	}
	if _, err := String(data, "p", "missing", true); err == nil || !strings.Contains(err.Error(), `"missing"`) {
		t.Errorf("required: %v", err)
	}
	if _, err := String(data, "p", "n", true); err == nil {
		t.Error("a number is not a string")
	}
}
