//go:build e2e

// Package e2e drives a complete simple-cd installation in a kind cluster:
// GitHub webhooks, the registry check, the Keycloak login, a deploy through an
// executor Job that reads its secrets from Vault, and a preview from pull
// request to teardown. Start the environment with `make e2e-up` first.
package e2e

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	server        = "http://127.0.0.1:18080"
	fakeGitHub    = "http://127.0.0.1:18082"
	registry      = "http://127.0.0.1:5001" // kind-registry:5000 inside the cluster
	webhookSecret = "e2e-webhook-secret"
	repo          = "example/demo"
	kubeContext   = "kind-simple-cd-e2e"
	chart         = "oci://kind-registry:5000/e2e/charts/demo"
)

const repoConfig = `helm:
  chart: ` + chart + `
  set:
    image.repository: "{images.app.repository}"
    image.digest: "{images.app.digest}"
  targets:
    e2e-test:
      values: deploy/values-test.yaml
    e2e-agent:
      values: deploy/values-test.yaml
    e2e-previews:
      set:
        message: "pr-{cd.pr}"
compose:
  path: deploy/compose.yaml
`

const composeFile = `services:
  app:
    image: ${APP_IMAGE}
    restart: unless-stopped
`

// The issuer must look the same to simple-cd in the cluster and to this test,
// so the test reaches http://keycloak:18081 through the kind port mapping.
func newClient() *http.Client {
	jar, _ := cookiejar.New(nil)
	var d net.Dialer
	return &http.Client{
		Jar:     jar,
		Timeout: 30 * time.Second,
		Transport: &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if addr == "keycloak:18081" {
				addr = "127.0.0.1:18081"
			}
			return d.DialContext(ctx, network, addr)
		}},
	}
}

func TestDelivery(t *testing.T) {
	stamp := time.Now().UnixNano()
	sha := func(n int) string { return fmt.Sprintf("%038x%02d", stamp, n) }
	runID := func(n int) int64 { return stamp/1e6 + int64(n) }
	image := "kind-registry:5000/e2e/demo@" + digest(t, "e2e/demo", "1")
	pr := int(stamp%1000) + 1
	previewNS := fmt.Sprintf("pr-demo-%d", pr)

	c := newClient()
	login(t, c, "alice")

	var mainArtifact int64
	t.Run("ingest a main build", func(t *testing.T) {
		// Several streams, so they spread over both replicas behind the NodePort:
		// the event must reach a browser on a replica that did not get the webhook.
		var streams []*bufio.Reader
		for range 4 {
			streams = append(streams, eventStream(t, c))
		}
		publish(t, run{ID: runID(1), SHA: sha(1), Image: image, Event: "push", Branch: "main"})
		a := waitArtifact(t, c, sha(1))
		if r := a.Readiness["e2e-test"]; len(r) != 0 {
			t.Fatalf("artifact not deployable to e2e-test: %v", r)
		}
		mainArtifact = a.ID
		for i, rd := range streams {
			waitChange(t, rd, i)
		}
	})

	t.Run("registry check finds a missing image", func(t *testing.T) {
		missing := "kind-registry:5000/e2e/demo@sha256:" + strings.Repeat("0", 64)
		publish(t, run{ID: runID(2), SHA: sha(2), Image: missing, Event: "push", Branch: "main"})
		a := waitArtifact(t, c, sha(2))
		if !slices.ContainsFunc(a.Readiness["e2e-test"], func(r string) bool { return strings.Contains(r, "missing in registry") }) {
			t.Fatalf("want a missing-image reason, got %v", a.Readiness)
		}
	})

	t.Run("deploy with secrets from Vault", func(t *testing.T) {
		if mainArtifact == 0 {
			t.Skip("no artifact")
		}
		var d struct{ ID int64 }
		api(t, c, "POST", "/api/targets/e2e-test/deployments", map[string]any{"artifactId": mainArtifact, "confirm": true}, &d, 201)
		status, log := followLog(t, c, d.ID)
		if status != "succeeded" {
			t.Fatalf("deployment %d %s:\n%s", d.ID, status, log)
		}
		for _, want := range []string{"Checking the freeze switches in Vault", "Reading cluster credentials", "helm upgrade --install demo " + chart} {
			if !strings.Contains(log, want) {
				t.Errorf("log lacks %q:\n%s", want, log)
			}
		}
		cm := configMap(t, "e2e-app")
		want := map[string]string{"message": "from the repository", "greeting": "hello from vault", "image": image}
		for k, v := range want {
			if cm[k] != v {
				t.Errorf("configmap %s = %q, want %q", k, cm[k], v)
			}
		}
		waitStatus(t, "e2e-test", sha(1), "success")
	})

	t.Run("deploy through the target agent", func(t *testing.T) {
		if mainArtifact == 0 {
			t.Skip("no artifact")
		}
		var detail struct {
			Target struct {
				Agent struct{ Ready bool }
				State []struct {
					Release *struct{ Revision int }
					Drift   []string
				}
			}
		}
		eventually(t, 2*time.Minute, "agent of e2e-agent ready", func() bool {
			api(t, c, "GET", "/api/targets/e2e-agent", nil, &detail, 200)
			return detail.Target.Agent.Ready
		})
		var d struct{ ID int64 }
		api(t, c, "POST", "/api/targets/e2e-agent/deployments", map[string]any{"artifactId": mainArtifact, "confirm": true}, &d, 201)
		status, log := followLog(t, c, d.ID)
		if status != "succeeded" {
			t.Fatalf("deployment %d %s:\n%s", d.ID, status, log)
		}
		if strings.Contains(log, "Reading cluster credentials") || !strings.Contains(log, "helm upgrade --install demo "+chart) {
			t.Errorf("agent log:\n%s", log)
		}
		cm := configMap(t, "e2e-agent-app")
		if cm["greeting"] != "hello from the agent" || cm["image"] != image {
			t.Errorf("configmap %v", cm)
		}
		waitStatus(t, "e2e-agent", sha(1), "success")

		// The agent reports the release it installed; nothing drifted.
		eventually(t, 2*time.Minute, "agent reports the release", func() bool {
			api(t, c, "GET", "/api/targets/e2e-agent", nil, &detail, 200)
			st := detail.Target.State
			return len(st) == 1 && st[0].Release != nil && st[0].Release.Revision >= 1
		})
		if d := detail.Target.State[0].Drift; len(d) != 0 {
			t.Errorf("drift after a clean deployment: %v", d)
		}
	})

	t.Run("deploy through the Compose target agent", func(t *testing.T) {
		if mainArtifact == 0 {
			t.Skip("no artifact")
		}
		var detail struct {
			Target struct {
				Agent struct{ Ready bool }
				State []struct {
					Workloads []struct{ Name, Image, State string }
					Drift     []string
				}
			}
		}
		eventually(t, 2*time.Minute, "agent of e2e-compose ready", func() bool {
			api(t, c, "GET", "/api/targets/e2e-compose", nil, &detail, 200)
			return detail.Target.Agent.Ready
		})
		var d struct{ ID int64 }
		api(t, c, "POST", "/api/targets/e2e-compose/deployments", map[string]any{"artifactId": mainArtifact, "confirm": true}, &d, 201)
		status, log := followLog(t, c, d.ID)
		if status != "succeeded" {
			t.Fatalf("deployment %d %s:\n%s", d.ID, status, log)
		}
		// up.sh runs the agent against its own Docker daemon in this container.
		out, err := exec.Command("docker", "exec", "simple-cd-e2e-compose", "docker", "ps",
			"--filter", "label=com.docker.compose.service=app", "--format", "{{.Image}} {{.Status}}").CombinedOutput()
		// docker ps drops the digest; the drift check below compares it.
		if err != nil || !strings.HasPrefix(string(out), "kind-registry:5000/e2e/demo ") || !strings.Contains(string(out), "Up") {
			t.Errorf("app container: %v %s", err, out)
		}
		eventually(t, 2*time.Minute, "agent reports the workload", func() bool {
			api(t, c, "GET", "/api/targets/e2e-compose", nil, &detail, 200)
			st := detail.Target.State
			return len(st) == 1 && len(st[0].Workloads) > 0
		})
		if d := detail.Target.State[0].Drift; len(d) != 0 {
			t.Errorf("drift after a clean deployment: %v %+v", d, detail.Target.State[0].Workloads)
		}
	})

	t.Run("deploy through MCP", func(t *testing.T) {
		if mainArtifact == 0 {
			t.Skip("no artifact")
		}
		token := mcpToken(t, "alice")
		var projects []struct{ Name string }
		mcpTool(t, token, "list_projects", nil, &projects)
		if len(projects) == 0 || projects[0].Name != repo {
			t.Fatalf("projects = %+v", projects)
		}
		var plan struct{ Digest string }
		mcpTool(t, token, "plan_deployment", map[string]any{"target": "e2e-test", "artifactId": mainArtifact}, &plan)
		var d struct {
			ID          int64
			ActorDetail string
		}
		mcpTool(t, token, "deploy", map[string]any{"target": "e2e-test", "artifactId": mainArtifact, "sha": sha(1), "refName": "main", "digest": plan.Digest}, &d)
		if d.ActorDetail != "via MCP" {
			t.Errorf("actorDetail = %q", d.ActorDetail)
		}
		var log struct {
			Status   string
			Finished bool
			Log      string
		}
		eventually(t, 3*time.Minute, "MCP deployment finished", func() bool {
			mcpTool(t, token, "get_deployment_log", map[string]any{"id": d.ID, "lines": 500}, &log)
			return log.Finished
		})
		if log.Status != "succeeded" || !strings.Contains(log.Log, "helm upgrade --install demo") {
			t.Fatalf("deployment %d %s:\n%s", d.ID, log.Status, log.Log)
		}
	})

	t.Run("preview from pull request to teardown", func(t *testing.T) {
		publish(t, run{ID: runID(3), SHA: sha(3), Image: image, Event: "pull_request", Branch: "feature", PR: pr,
			AutoDeploy: []string{"e2e-previews"}})
		env := fmt.Sprintf("e2e-previews/pr-%d", pr)
		waitStatus(t, env, sha(3), "success")

		labels := kubectlJSON[struct {
			Metadata struct{ Labels map[string]string }
		}](t, "get", "namespace", previewNS)
		if l := labels.Metadata.Labels; l["cd/managed"] != "true" || l["cd/target"] != "e2e-previews" || l["cd/pr"] != fmt.Sprint(pr) {
			t.Errorf("preview namespace labels %v", l)
		}
		if m := configMap(t, previewNS)["message"]; m != fmt.Sprintf("pr-%d", pr) {
			t.Errorf("preview message %q", m)
		}

		// A preview chart runs as the preview agent. It must not read a foreign
		// Secret (a chart's lookup), bind itself to admin in its own namespace or
		// create a namespace outside pr-*.
		as := "--as=system:serviceaccount:simple-cd-agent-e2e-previews:simple-cd-agent"
		if out, _ := kubectl("auth", "can-i", "get", "secrets", "-n", "simple-cd", as); strings.TrimSpace(out) != "no" {
			t.Errorf("preview agent may read secrets in simple-cd: %s", out)
		}
		for _, args := range [][]string{
			{"create", "rolebinding", "escape", "--clusterrole=admin", "--serviceaccount=simple-cd-agent-e2e-previews:simple-cd-agent", "-n", "simple-cd-agent-e2e-previews"},
			{"create", "namespace", "e2e-escape"},
		} {
			out, err := kubectl(append(args, as, "--dry-run=server")...)
			if err == nil || !strings.Contains(out, "ValidatingAdmissionPolicy") {
				t.Errorf("preview agent %v: err %v, %s", args, err, out)
			}
		}

		webhook(t, "pull_request", map[string]any{"action": "closed", "number": pr,
			"repository": map[string]any{"full_name": repo}, "installation": map[string]any{"id": 1}})
		waitStatus(t, env, sha(3), "inactive")
		eventually(t, 2*time.Minute, "preview namespace deleted", func() bool {
			out, err := kubectl("get", "namespace", previewNS, "--ignore-not-found", "-o", "jsonpath={.status.phase}")
			return err == nil && (out == "" || out == "Terminating")
		})
	})
}

// login runs the authorization code flow through the Keycloak login form.
func login(t *testing.T, c *http.Client, user string) {
	t.Helper()
	resp, err := c.Get(server + "/auth/login")
	if err != nil {
		t.Fatal(err)
	}
	page, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	m := regexp.MustCompile(`<form[^>]*action="([^"]+)"`).FindSubmatch(page)
	if m == nil {
		t.Fatalf("no login form at %s:\n%s", resp.Request.URL, page)
	}
	resp, err = c.PostForm(html.UnescapeString(string(m[1])), url.Values{"username": {user}, "password": {"dev"}, "credentialId": {""}})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	var me struct{ User struct{ Username string } }
	api(t, c, "GET", "/api/me", nil, &me, 200)
	if me.User.Username != user {
		t.Fatalf("logged in as %q, want %q", me.User.Username, user)
	}
}

// mcpToken logs in like an MCP client: authorization code flow with PKCE for
// the public client simple-cd-mcp, stopping at the redirect to the loopback port.
func mcpToken(t *testing.T, user string) string {
	t.Helper()
	const issuer, redirect = "http://keycloak:18081/realms/simple-cd", "http://localhost:8976/callback"
	c := newClient()
	c.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		if strings.HasPrefix(r.URL.String(), redirect) {
			return http.ErrUseLastResponse
		}
		return nil
	}
	verifier := fmt.Sprintf("%064x", time.Now().UnixNano())
	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{"client_id": {"simple-cd-mcp"}, "response_type": {"code"}, "scope": {"openid"}, "redirect_uri": {redirect},
		"state": {"e2e"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}}
	resp, err := c.Get(issuer + "/protocol/openid-connect/auth?" + q.Encode())
	if err != nil {
		t.Fatal(err)
	}
	page, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	m := regexp.MustCompile(`<form[^>]*action="([^"]+)"`).FindSubmatch(page)
	if m == nil {
		t.Fatalf("no login form at %s:\n%s", resp.Request.URL, page)
	}
	resp, err = c.PostForm(html.UnescapeString(string(m[1])), url.Values{"username": {user}, "password": {"dev"}, "credentialId": {""}})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	loc, _ := url.Parse(resp.Header.Get("Location"))
	resp, err = c.PostForm(issuer+"/protocol/openid-connect/token", url.Values{"grant_type": {"authorization_code"}, "client_id": {"simple-cd-mcp"},
		"code": {loc.Query().Get("code")}, "redirect_uri": {redirect}, "code_verifier": {verifier}})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var tok struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tok); err != nil || tok.AccessToken == "" {
		t.Fatalf("no access token: %s %v", resp.Status, err)
	}
	return tok.AccessToken
}

// mcpTool calls a tool over MCP (revision 2026-07-28) and decodes its JSON text into out.
func mcpTool(t *testing.T, token, name string, args map[string]any, out any) {
	t.Helper()
	if args == nil {
		args = map[string]any{}
	}
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{
		"name": name, "arguments": args,
		"_meta": map[string]any{"io.modelcontextprotocol/protocolVersion": "2026-07-28", "io.modelcontextprotocol/clientCapabilities": map[string]any{}},
	}})
	req, _ := http.NewRequest("POST", server+"/mcp", strings.NewReader(string(b)))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2026-07-28")
	req.Header.Set("Mcp-Method", "tools/call")
	req.Header.Set("Mcp-Name", name)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var reply struct {
		Result struct {
			Content []struct{ Text string }
			IsError bool
		}
		Error any
	}
	if err := json.NewDecoder(resp.Body).Decode(&reply); err != nil || reply.Error != nil || reply.Result.IsError || len(reply.Result.Content) == 0 {
		t.Fatalf("%s: %s %+v %v", name, resp.Status, reply, err)
	}
	if err := json.Unmarshal([]byte(reply.Result.Content[0].Text), out); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

func api(t *testing.T, c *http.Client, method, path string, body, out any, want int) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = strings.NewReader(string(b))
	}
	req, _ := http.NewRequest(method, server+path, rd)
	req.Header.Set("X-Requested-With", "simple-cd")
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != want {
		t.Fatalf("%s %s: %s: %s", method, path, resp.Status, data)
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
	}
}

// followLog reads the log stream until the deployment ends.
// eventStream opens GET /api/events and waits until it is subscribed.
func eventStream(t *testing.T, c *http.Client) *bufio.Reader {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, "GET", server+"/api/events", nil)
	resp, err := (&http.Client{Jar: c.Jar}).Do(req) // no client timeout, the context bounds it
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/events: %s", resp.Status)
	}
	rd := bufio.NewReader(resp.Body)
	if l, err := rd.ReadString('\n'); err != nil || l != ": connected\n" {
		t.Fatalf("event stream did not start: %q %v", l, err)
	}
	return rd
}

// waitChange reads stream i until the artifacts of the project changed.
func waitChange(t *testing.T, rd *bufio.Reader, i int) {
	t.Helper()
	want := `data: {"kind":"artifacts","project":"` + repo + `"}`
	for {
		l, err := rd.ReadString('\n')
		if err != nil {
			t.Fatalf("stream %d ended without a change event: %v", i, err)
		}
		if strings.TrimSuffix(l, "\n") == want {
			return
		}
	}
}

func followLog(t *testing.T, c *http.Client, id int64) (status, log string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", fmt.Sprintf("%s/api/deployments/%d/log", server, id), nil)
	stream := &http.Client{Jar: c.Jar} // no client timeout, the context bounds it
	resp, err := stream.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var b strings.Builder
	event := ""
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "event: "):
			event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: ") && event == "status":
			status = strings.TrimPrefix(line, "data: ")
		case strings.HasPrefix(line, "data: ") && event == "log":
			b.WriteString(strings.TrimPrefix(line, "data: ") + "\n")
		}
	}
	return status, b.String()
}

type run struct {
	ID         int64
	SHA        string
	Image      string
	Event      string
	Branch     string
	PR         int
	AutoDeploy []string
}

// publish does what a workflow with cd-publish does: the run and its files go
// to the fake GitHub, then GitHub sends the workflow_run webhook.
func publish(t *testing.T, r run) {
	t.Helper()
	manifest, _ := json.Marshal(map[string]any{
		"version": 1, "images": []any{map[string]string{"name": "app", "ref": r.Image}},
		"helm": map[string]string{"version": "1.0.0"}, "autoDeploy": r.AutoDeploy,
	})
	var pulls []int
	if r.PR != 0 {
		pulls = []int{r.PR}
	}
	post(t, fakeGitHub+"/_e2e/runs", map[string]any{
		"repo": repo, "id": r.ID, "sha": r.SHA, "deployJson": string(manifest), "pulls": pulls,
		"files": map[string]string{".cd.yaml": repoConfig, "deploy/values-test.yaml": "message: from the repository\n", "deploy/compose.yaml": composeFile},
	})
	var prs []map[string]int
	for _, n := range pulls {
		prs = append(prs, map[string]int{"number": n})
	}
	webhook(t, "workflow_run", map[string]any{
		"action": "completed", "repository": map[string]any{"full_name": repo}, "installation": map[string]any{"id": 1},
		"workflow_run": map[string]any{
			"id": r.ID, "path": ".github/workflows/ci.yml", "event": r.Event, "status": "completed", "conclusion": "success",
			"head_branch": r.Branch, "head_sha": r.SHA, "html_url": "https://github.com/example/demo/actions/runs/" + fmt.Sprint(r.ID),
			"head_repository": map[string]any{"full_name": repo}, "triggering_actor": map[string]any{"login": "octocat"},
			"pull_requests": prs,
		},
	})
}

func webhook(t *testing.T, event string, payload any) {
	t.Helper()
	body, _ := json.Marshal(payload)
	mac := hmac.New(sha256.New, []byte(webhookSecret))
	mac.Write(body)
	req, _ := http.NewRequest("POST", server+"/webhooks/github", strings.NewReader(string(body)))
	req.Header.Set("X-GitHub-Event", event)
	req.Header.Set("X-GitHub-Delivery", fmt.Sprint(time.Now().UnixNano()))
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 202 {
		t.Fatalf("webhook %s: %s", event, resp.Status)
	}
}

func post(t *testing.T, u string, body any) {
	t.Helper()
	b, _ := json.Marshal(body)
	resp, err := http.Post(u, "application/json", strings.NewReader(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		t.Fatalf("POST %s: %s", u, resp.Status)
	}
}

type artifact struct {
	ID        int64
	SHA       string
	Readiness map[string][]string
}

func waitArtifact(t *testing.T, c *http.Client, sha string) artifact {
	t.Helper()
	var found artifact
	eventually(t, 30*time.Second, "artifact "+sha, func() bool {
		var list []artifact
		api(t, c, "GET", "/api/projects/"+repo+"/artifacts", nil, &list, 200)
		for _, a := range list {
			if a.SHA == sha {
				found = a
				return true
			}
		}
		return false
	})
	return found
}

// waitStatus waits until simple-cd reported state for the environment to GitHub.
func waitStatus(t *testing.T, env, ref, state string) {
	t.Helper()
	eventually(t, 6*time.Minute, fmt.Sprintf("GitHub status %s for %s", state, env), func() bool {
		resp, err := http.Get(fakeGitHub + "/_e2e/statuses")
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		var list []struct{ Environment, Ref, State string }
		json.NewDecoder(resp.Body).Decode(&list)
		for _, s := range list {
			if s.Environment == env && s.Ref == ref && s.State == state {
				return true
			}
			if s.Environment == env && s.Ref == ref && (s.State == "failure" || s.State == "error") {
				t.Fatalf("deployment to %s failed, see the deployment log in simple-cd", env)
			}
		}
		return false
	})
}

// digest asks the registry for the digest of a tag.
func digest(t *testing.T, repository, tag string) string {
	t.Helper()
	req, _ := http.NewRequest("HEAD", registry+"/v2/"+repository+"/manifests/"+tag, nil)
	req.Header.Set("Accept", strings.Join([]string{
		"application/vnd.oci.image.index.v1+json", "application/vnd.docker.distribution.manifest.list.v2+json",
		"application/vnd.oci.image.manifest.v1+json", "application/vnd.docker.distribution.manifest.v2+json",
	}, ", "))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("registry: %v (did you run make e2e-up?)", err)
	}
	resp.Body.Close()
	d := resp.Header.Get("Docker-Content-Digest")
	if resp.StatusCode != 200 || d == "" {
		t.Fatalf("registry %s:%s: %s", repository, tag, resp.Status)
	}
	return d
}

func kubectl(args ...string) (string, error) {
	out, err := exec.Command("kubectl", append([]string{"--context", kubeContext}, args...)...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func kubectlJSON[T any](t *testing.T, args ...string) T {
	t.Helper()
	var v T
	out, err := kubectl(append(args, "-o", "json")...)
	if err != nil {
		t.Fatalf("kubectl %v: %v\n%s", args, err, out)
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func configMap(t *testing.T, ns string) map[string]string {
	t.Helper()
	return kubectlJSON[struct{ Data map[string]string }](t, "-n", ns, "get", "configmap", "demo").Data
}

func eventually(t *testing.T, timeout time.Duration, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %s waiting for %s", timeout, what)
		}
		time.Sleep(time.Second)
	}
}

// TestRoleRefresh grants and removes a role in Keycloak while a user is
// logged in; the session must follow within oidc.roleRefresh (e2e/values.yaml).
func TestRoleRefresh(t *testing.T) {
	const role = "project:example/demo:developer"
	c := newClient()
	login(t, c, "guest")
	user := kcAdmin(t, "GET", "/users?exact=true&username=guest", nil)[0]["id"]
	client := kcAdmin(t, "GET", "/clients?clientId=simple-cd", nil)[0]["id"]
	var grant []map[string]any
	for _, r := range kcAdmin(t, "GET", fmt.Sprintf("/clients/%s/roles", client), nil) {
		if r["name"] == role {
			grant = append(grant, r)
		}
	}
	if len(grant) != 1 {
		t.Fatalf("role %s not in the realm", role)
	}
	mapping := fmt.Sprintf("/users/%s/role-mappings/clients/%s", user, client)
	t.Cleanup(func() { kcAdmin(t, "DELETE", mapping, grant) })
	hasRole := func(want bool) func() bool {
		return func() bool {
			var me struct{ User struct{ Roles []string } }
			api(t, c, "GET", "/api/me", nil, &me, 200)
			return slices.Contains(me.User.Roles, role) == want
		}
	}

	kcAdmin(t, "POST", mapping, grant)
	eventually(t, 30*time.Second, "the granted role in the session", hasRole(true))
	kcAdmin(t, "DELETE", mapping, grant)
	eventually(t, 30*time.Second, "the removed role to leave the session", hasRole(false))
}

// kcAdmin calls the admin API of the simple-cd realm as Keycloak's bootstrap admin.
func kcAdmin(t *testing.T, method, path string, body any) []map[string]any {
	t.Helper()
	c := newClient()
	resp, err := c.PostForm("http://keycloak:18081/realms/master/protocol/openid-connect/token",
		url.Values{"grant_type": {"password"}, "client_id": {"admin-cli"}, "username": {"admin"}, "password": {"admin"}})
	if err != nil {
		t.Fatal(err)
	}
	var tok struct {
		AccessToken string `json:"access_token"`
	}
	json.NewDecoder(resp.Body).Decode(&tok)
	resp.Body.Close()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = strings.NewReader(string(b))
	}
	req, _ := http.NewRequest(method, "http://keycloak:18081/admin/realms/simple-cd"+path, rd)
	req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err = c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		t.Fatalf("keycloak %s %s: %s: %s", method, path, resp.Status, data)
	}
	var out []map[string]any
	json.Unmarshal(data, &out)
	return out
}

// TestProjectFragment checks the project that e2e/terraform-project adds
// through a ConfigMap: the server accepted it, the Keycloak roles the modules
// create are the ones the server expects, and a group that the module
// project grants a role passes it on to its members.
func TestProjectFragment(t *testing.T) {
	admin := newClient()
	login(t, admin, "root")

	var frags struct {
		Fragments []struct {
			Name, Project, Accepted, Error string
			Targets                        int
		}
	}
	api(t, admin, "GET", "/api/admin/fragments", nil, &frags, 200)
	if len(frags.Fragments) != 1 || frags.Fragments[0].Project != "Example/Fragment" ||
		frags.Fragments[0].Targets != 2 || frags.Fragments[0].Accepted == "" || frags.Fragments[0].Error != "" {
		t.Fatalf("fragments: %+v", frags.Fragments)
	}
	cm := kubectlJSON[struct {
		Metadata struct{ Annotations map[string]string }
	}](t, "-n", "simple-cd", "get", "configmap", frags.Fragments[0].Name)
	if cm.Metadata.Annotations["simple-cd/accepted"] != frags.Fragments[0].Accepted {
		t.Fatalf("receipt on the ConfigMap: %v", cm.Metadata.Annotations)
	}
	var detail struct {
		Target struct {
			Project  string
			Lockable bool
		}
	}
	api(t, admin, "GET", "/api/targets/e2e-fragment", nil, &detail, 200)
	if detail.Target.Project != "Example/Fragment" || !detail.Target.Lockable {
		t.Fatalf("target from the fragment: %+v", detail.Target)
	}
	if out, err := kubectl("-n", "simple-cd-executors", "get", "serviceaccount", "e2e-fragment-ansible"); err != nil {
		t.Fatalf("service account of the push target: %v\n%s", err, out)
	}

	// Role names and descriptions exist in core.Roles and in the modules.
	out, err := exec.Command("terraform", "-chdir=terraform-project", "output", "-json", "roles").Output()
	if err != nil {
		t.Fatalf("terraform output: %v", err)
	}
	var fromModules map[string]string
	if err := json.Unmarshal(out, &fromModules); err != nil {
		t.Fatal(err)
	}
	var list struct {
		Roles []struct{ Name, Description string }
	}
	api(t, admin, "GET", "/api/admin/roles", nil, &list, 200)
	fromServer := map[string]string{}
	for _, r := range list.Roles {
		fromServer[r.Name] = r.Description
	}
	for name, desc := range fromModules {
		if fromServer[name] != desc {
			t.Errorf("role %s: modules say %q, server says %q", name, desc, fromServer[name])
		}
	}
	for name := range fromServer {
		if _, ok := fromModules[name]; !ok && strings.Contains(name, "fragment") {
			t.Errorf("role %s of the server is not created by the modules", name)
		}
	}

	// The roles exist in the server's client and reach users through the group.
	const role = "project:example/fragment:developer"
	c := newClient()
	login(t, c, "guest")
	user := kcAdmin(t, "GET", "/users?exact=true&username=guest", nil)[0]["id"]
	group := kcAdmin(t, "GET", "/groups?exact=true&search=fragment-developers", nil)[0]["id"]
	member := fmt.Sprintf("/users/%s/groups/%s", user, group)
	t.Cleanup(func() { kcAdmin(t, "DELETE", member, nil) })
	kcAdmin(t, "PUT", member, nil)
	eventually(t, 30*time.Second, "the roles of the group in the session", func() bool {
		var me struct{ User struct{ Roles []string } }
		api(t, c, "GET", "/api/me", nil, &me, 200)
		return slices.Contains(me.User.Roles, role) && slices.Contains(me.User.Roles, "deploy:e2e-fragment")
	})
}
