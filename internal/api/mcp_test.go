package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Mtze/simple-cd/internal/core"
	"github.com/Mtze/simple-cd/internal/store"
)

type mcpReply struct {
	status int
	header http.Header
	body   map[string]any
}

// rpc sends one JSON-RPC message to /mcp. modern adds the 2026-07-28 _meta and headers.
func (e *env) rpc(t *testing.T, u *core.User, method string, params map[string]any, modern bool, edit func(*http.Request)) mcpReply {
	t.Helper()
	if params == nil {
		params = map[string]any{}
	}
	if modern {
		params["_meta"] = map[string]any{
			"io.modelcontextprotocol/protocolVersion":    mcpModern,
			"io.modelcontextprotocol/clientCapabilities": map[string]any{},
		}
	}
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	req, _ := http.NewRequest("POST", e.srv.URL+"/mcp", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	if u != nil {
		tok, _ := json.Marshal(u)
		req.Header.Set("Authorization", "Bearer "+string(tok))
	}
	if modern {
		req.Header.Set("MCP-Protocol-Version", mcpModern)
		req.Header.Set("Mcp-Method", method)
		if name, ok := params["name"].(string); ok {
			req.Header.Set("Mcp-Name", name)
		}
	}
	if edit != nil {
		edit(req)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	json.Unmarshal(raw, &out)
	return mcpReply{resp.StatusCode, resp.Header, out}
}

// tool calls a tool and returns the decoded JSON of its text and whether it is an error.
func (e *env) tool(t *testing.T, u *core.User, name string, args map[string]any) (map[string]any, bool) {
	t.Helper()
	r := e.rpc(t, u, "tools/call", map[string]any{"name": name, "arguments": args}, true, nil)
	result, ok := r.body["result"].(map[string]any)
	if r.status != 200 || !ok || result["resultType"] != "complete" {
		t.Fatalf("%s: %d %v", name, r.status, r.body)
	}
	text := result["content"].([]any)[0].(map[string]any)["text"].(string)
	var out map[string]any
	json.Unmarshal([]byte(text), &out)
	if out == nil {
		out = map[string]any{"text": text}
	}
	return out, result["isError"] == true
}

func rpcCode(r mcpReply) float64 {
	e, _ := r.body["error"].(map[string]any)
	code, _ := e["code"].(float64)
	return code
}

func TestMCPOffByDefault(t *testing.T) {
	e := setup(t)
	if r := e.rpc(t, &dev, "tools/list", nil, true, nil); r.status != 404 {
		t.Fatalf("/mcp without MCP client: %d", r.status)
	}
	resp, _ := e.do(t, nil, "GET", "/.well-known/oauth-protected-resource", nil)
	if resp.StatusCode != 404 {
		t.Fatalf("metadata without MCP client: %d", resp.StatusCode)
	}
}

func TestMCPAuthAndTransport(t *testing.T) {
	e := setup(t)
	e.s.MCPClientID = "simple-cd-mcp"

	_, meta := e.do(t, nil, "GET", "/.well-known/oauth-protected-resource/mcp", nil)
	if meta["resource"] != "https://cd.example.org/mcp" || meta["authorization_servers"].([]any)[0] != "https://kc.example.org/realms/main" {
		t.Fatalf("metadata = %v", meta)
	}

	r := e.rpc(t, nil, "tools/list", nil, true, nil)
	if r.status != 401 || r.header.Get("WWW-Authenticate") != `Bearer resource_metadata="https://cd.example.org/.well-known/oauth-protected-resource"` {
		t.Fatalf("no token: %d %q", r.status, r.header.Get("WWW-Authenticate"))
	}
	r = e.rpc(t, nil, "tools/list", nil, true, func(req *http.Request) { req.Header.Set("Authorization", "Bearer garbage") })
	if r.status != 401 || !strings.Contains(r.header.Get("WWW-Authenticate"), `error="invalid_token"`) {
		t.Fatalf("bad token: %d %v", r.status, r.header)
	}
	// The session of the UI does not count: /mcp takes bearer tokens only.
	r = e.rpc(t, nil, "tools/list", nil, true, func(req *http.Request) {
		b, _ := json.Marshal(dev)
		req.Header.Set("X-Test-User", string(b))
	})
	if r.status != 401 {
		t.Fatalf("session instead of token: %d", r.status)
	}
	r = e.rpc(t, &dev, "tools/list", nil, true, func(req *http.Request) { req.Header.Set("Origin", "https://evil.example") })
	if r.status != 403 {
		t.Fatalf("foreign origin: %d", r.status)
	}
	resp, _ := e.do(t, &dev, "GET", "/mcp", nil)
	if resp.StatusCode != 405 {
		t.Fatalf("GET /mcp: %d", resp.StatusCode)
	}

	// 2026-07-28
	r = e.rpc(t, &dev, "server/discover", nil, true, nil)
	res, _ := r.body["result"].(map[string]any)
	if r.status != 200 || res["resultType"] != "complete" || res["supportedVersions"].([]any)[0] != mcpModern || res["cacheScope"] != "public" {
		t.Fatalf("discover = %d %v", r.status, r.body)
	}
	r = e.rpc(t, &dev, "tools/list", nil, true, func(req *http.Request) { req.Header.Set("Mcp-Method", "tools/call") })
	if r.status != 400 || rpcCode(r) != rpcHeaderMismatch {
		t.Fatalf("header mismatch: %d %v", r.status, r.body)
	}
	r = e.rpc(t, &dev, "tools/call", map[string]any{"name": "whoami"}, true, func(req *http.Request) { req.Header.Set("Mcp-Name", "=?base64?d2hvYW1p?=") })
	if r.status != 200 || r.body["error"] != nil {
		t.Fatalf("base64 Mcp-Name: %d %v", r.status, r.body)
	}
	r = e.rpc(t, &dev, "tools/list", nil, true, func(req *http.Request) { req.Header.Del("MCP-Protocol-Version") })
	if r.status != 400 || rpcCode(r) != rpcHeaderMismatch {
		t.Fatalf("missing version header: %d %v", r.status, r.body)
	}
	r = e.rpc(t, &dev, "tools/list", map[string]any{"_meta": map[string]any{"io.modelcontextprotocol/protocolVersion": "1900-01-01"}}, false, nil)
	if r.status != 400 || rpcCode(r) != rpcBadVersion {
		t.Fatalf("old version: %d %v", r.status, r.body)
	}
	if r := e.rpc(t, &dev, "resources/list", nil, true, nil); r.status != 404 || rpcCode(r) != rpcMethodNotFound {
		t.Fatalf("unknown method: %d %v", r.status, r.body)
	}

	// 2025-11-25
	r = e.rpc(t, &dev, "initialize", map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "t", "version": "1"}}, false, nil)
	res, _ = r.body["result"].(map[string]any)
	if r.status != 200 || res["protocolVersion"] != "2025-11-25" || res["serverInfo"].(map[string]any)["name"] != "simple-cd" || res["resultType"] != nil {
		t.Fatalf("initialize = %d %v", r.status, r.body)
	}
	b, _ := json.Marshal(dev)
	req, _ := http.NewRequest("POST", e.srv.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","method":"notifications/initialized"}`))
	req.Header.Set("Authorization", "Bearer "+string(b))
	resp, _ = http.DefaultClient.Do(req)
	if resp.StatusCode != 202 {
		t.Fatalf("notification: %d", resp.StatusCode)
	}
	r = e.rpc(t, &dev, "tools/list", nil, false, func(req *http.Request) { req.Header.Set("MCP-Protocol-Version", "2025-11-25") })
	res, _ = r.body["result"].(map[string]any)
	if r.status != 200 || len(res["tools"].([]any)) != len(mcpTools) || res["resultType"] != nil {
		t.Fatalf("legacy tools/list = %d %v", r.status, r.body)
	}
	if r := e.rpc(t, &dev, "tools/list", nil, false, func(req *http.Request) { req.Header.Set("MCP-Protocol-Version", "1900-01-01") }); r.status != 400 {
		t.Fatalf("unknown legacy version header: %d", r.status)
	}
}

func TestMCPReadTools(t *testing.T) {
	e := setup(t)
	e.s.MCPClientID = "simple-cd-mcp"

	r := e.rpc(t, &dev, "tools/list", nil, true, nil)
	tools := r.body["result"].(map[string]any)["tools"].([]any)
	writes := map[string]bool{}
	for _, raw := range tools {
		tool := raw.(map[string]any)
		meta, _ := tool["_meta"].(map[string]any)
		ro, _ := tool["annotations"].(map[string]any)["readOnlyHint"].(bool)
		if meta["anthropic/requiresUserInteraction"] == true {
			writes[tool["name"].(string)] = true
		} else if !ro {
			t.Errorf("%s is neither read-only nor confirmed", tool["name"])
		}
	}
	if len(writes) != 3 || !writes["deploy"] || !writes["release_lock"] || !writes["set_maintenance"] {
		t.Fatalf("confirmed tools = %v", writes)
	}

	me, isErr := e.tool(t, &dev, "whoami", nil)
	if isErr || me["user"].(map[string]any)["username"] != "alice" {
		t.Fatalf("whoami = %v", me)
	}
	project, isErr := e.tool(t, &dev, "get_project", map[string]any{"project": "org/app"})
	if isErr || len(project["targets"].([]any)) != 2 {
		t.Fatalf("get_project = %v", project)
	}
	if out, isErr := e.tool(t, &dev, "get_project", map[string]any{"project": "org"}); !isErr || out["code"] != "bad_request" {
		t.Fatalf("bad project = %v", out)
	}
	if out, isErr := e.tool(t, &dev, "get_target", map[string]any{"target": "nope"}); !isErr || out["code"] != "not_found" {
		t.Fatalf("unknown target = %v", out)
	}
	if out, isErr := e.tool(t, &dev, "get_target", map[string]any{"target": "app-test", "extra": 1}); !isErr || out["code"] != "bad_request" {
		t.Fatalf("unknown argument = %v", out)
	}
	plan, isErr := e.tool(t, &dev, "plan_deployment", map[string]any{"target": "app-test", "artifactId": e.a.ID})
	if isErr || len(plan["digest"].(string)) != 16 {
		t.Fatalf("plan = %v", plan)
	}
	if r := e.rpc(t, &dev, "tools/call", map[string]any{"name": "nope"}, true, nil); rpcCode(r) != rpcInvalidParams {
		t.Fatalf("unknown tool: %v", r.body)
	}

	d, _ := e.s.Store.InsertDeployment(ctx, &store.Deployment{ArtifactID: &e.a.ID, TargetID: "app-test", Actor: "alice"})
	if out, _ := e.tool(t, &dev, "get_deployment_log", map[string]any{"id": d.ID}); out["finished"] != false || !strings.Contains(out["log"].(string), "waits for the worker") {
		t.Fatalf("pending log = %v", out)
	}
	e.s.Store.Finish(ctx, d.ID, store.StatusFailed, "one\r\ntwo\nthree\n", "exit 1")
	out, _ := e.tool(t, &dev, "get_deployment_log", map[string]any{"id": d.ID, "lines": 2})
	if out["status"] != "failed" || out["finished"] != true || out["truncated"] != true || strings.Contains(out["log"].(string), "one") || !strings.Contains(out["log"].(string), "three") {
		t.Fatalf("log = %v", out)
	}
}

func TestMCPWriteTools(t *testing.T) {
	e := setupConfig(t, testConfig+`  - {id: app-closed, project: org/app, type: helm, cluster: "vault:c", namespace: closed, mcp: false}
`)
	e.s.MCPClientID = "simple-cd-mcp"
	maint := core.User{Username: "mia", Roles: []string{"project:org/app:maintainer"}}
	stranger := core.User{Username: "sam", Roles: []string{"viewer"}}

	plan, _ := e.tool(t, &dev, "plan_deployment", map[string]any{"target": "app-test", "artifactId": e.a.ID})
	args := func(change map[string]any) map[string]any {
		a := map[string]any{"target": "app-test", "artifactId": e.a.ID, "sha": "abc1234", "refName": "main", "digest": plan["digest"]}
		for k, v := range change {
			a[k] = v
		}
		return a
	}
	for name, c := range map[string]struct {
		u    core.User
		args map[string]any
		code string
	}{
		"wrong sha":        {dev, args(map[string]any{"sha": "fff1234"}), "bad_request"},
		"wrong ref":        {dev, args(map[string]any{"refName": "feature"}), "bad_request"},
		"short sha":        {dev, args(map[string]any{"sha": "abc"}), "bad_request"},
		"no digest":        {dev, args(map[string]any{"digest": ""}), "bad_request"},
		"override":         {dev, args(map[string]any{"override": true}), "bad_request"},
		"stale digest":     {dev, args(map[string]any{"digest": "0000000000000000"}), "plan_changed"},
		"no role":          {stranger, args(nil), "forbidden"},
		"target says no":   {dev, args(map[string]any{"target": "app-closed"}), "forbidden"},
		"unknown target":   {dev, args(map[string]any{"target": "nope"}), "not_found"},
		"unknown artifact": {dev, args(map[string]any{"artifactId": 999999}), "not_found"},
	} {
		if out, isErr := e.tool(t, &c.u, "deploy", c.args); !isErr || out["code"] != c.code {
			t.Errorf("%s: %v", name, out)
		}
	}

	out, isErr := e.tool(t, &dev, "deploy", args(nil))
	if isErr || out["actorDetail"] != "via MCP" {
		t.Fatalf("deploy = %v", out)
	}
	events, _ := e.s.Store.AuditEvents(ctx, 0, 50)
	var calls int
	for _, ev := range events {
		if ev.Action == "mcp.call" && ev.Object == "deploy" && ev.Actor == "alice" {
			calls++
		}
	}
	if calls == 0 {
		t.Fatal("no mcp.call audit event")
	}
	e.s.Store.Finish(ctx, int64(out["id"].(float64)), store.StatusSucceeded, "", "")

	// alice holds the lock now; a maintainer may not take it through MCP.
	if out, isErr := e.tool(t, &maint, "release_lock", map[string]any{"target": "app-test"}); !isErr || out["code"] != "forbidden" {
		t.Fatalf("maintainer released alice's lock: %v", out)
	}
	if out, isErr := e.tool(t, &dev, "release_lock", map[string]any{"target": "app-test"}); isErr {
		t.Fatalf("release own lock: %v", out)
	}

	if out, isErr := e.tool(t, &maint, "set_maintenance", map[string]any{"target": "app-test", "enabled": true}); !isErr || out["code"] != "bad_request" {
		t.Fatalf("maintenance without reason: %v", out)
	}
	if out, isErr := e.tool(t, &maint, "set_maintenance", map[string]any{"target": "app-closed", "enabled": true, "reason": "x"}); !isErr || out["code"] != "forbidden" {
		t.Fatalf("maintenance on closed target: %v", out)
	}
	if out, isErr := e.tool(t, &maint, "set_maintenance", map[string]any{"target": "app-test", "enabled": true, "reason": "upgrade"}); isErr {
		t.Fatalf("maintenance: %v", out)
	}
	// Reading a closed target stays allowed.
	if out, isErr := e.tool(t, &dev, "get_target", map[string]any{"target": "app-closed"}); isErr {
		t.Fatalf("read closed target: %v", out)
	}
}
