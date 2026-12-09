package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Mtze/simple-cd/internal/agentapi"
	"github.com/Mtze/simple-cd/internal/store"
)

// fakeAgents takes the target from the token itself.
type fakeAgents struct{}

func (fakeAgents) Verify(_ context.Context, token string) (string, time.Time, error) {
	if token == "" || token == "bad" {
		return "", time.Time{}, errors.New("bad token")
	}
	return token, time.Now().Add(time.Hour), nil
}

const agentConfig = `
defaults: {registries: [ghcr.io/org/], push: true}
targets:
  - {id: app-agent, project: org/app, type: helm, agent: true, namespace: app}
  - {id: app-other, project: org/app, type: helm, agent: true, namespace: other}
  - {id: app-push, project: org/app, type: helm, push: true, namespace: push}
`

type sse struct{ event, data string }

func openStream(t *testing.T, e *env, token string) <-chan sse {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, "GET", e.srv.URL+"/agent/v1/stream?run=run-1&host=pod-1&slots=2&version=dev", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 {
		t.Fatalf("stream: %s", resp.Status)
	}
	ch := make(chan sse, 32)
	go func() {
		defer resp.Body.Close()
		sc := bufio.NewScanner(resp.Body)
		var cur sse
		for sc.Scan() {
			line := sc.Text()
			switch {
			case strings.HasPrefix(line, "event: "):
				cur.event = line[7:]
			case strings.HasPrefix(line, "data: "):
				cur.data = line[6:]
			case line == "":
				ch <- cur
				cur = sse{}
			}
		}
		close(ch)
	}()
	return ch
}

func next(t *testing.T, ch <-chan sse, event string) string {
	t.Helper()
	for {
		select {
		case m, ok := <-ch:
			if !ok {
				t.Fatalf("stream ended waiting for %s", event)
			}
			if m.event == event {
				return m.data
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no %s event", event)
		}
	}
}

func agentPost(t *testing.T, e *env, token, path string, body any) int {
	t.Helper()
	var rd io.Reader
	switch b := body.(type) {
	case []byte:
		rd = bytes.NewReader(b)
	default:
		raw, _ := json.Marshal(b)
		rd = bytes.NewReader(raw)
	}
	req, _ := http.NewRequest("POST", e.srv.URL+path, rd)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func addAgentJob(t *testing.T, e *env, target string) int64 {
	t.Helper()
	d, err := e.s.Store.InsertDeployment(ctx, &store.Deployment{TargetID: target, Slot: time.Now().String(), Actor: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	spec, _ := json.Marshal(map[string]any{"deploymentId": d.ID, "kind": "deploy", "type": "helm", "targetId": target})
	if _, err := e.s.Store.InsertAgentJob(ctx, d.ID, target, spec, 10*time.Minute, ""); err != nil {
		t.Fatal(err)
	}
	e.s.Wakes.Wake(target) // what store.Listen does in the server
	return d.ID
}

func TestAgentAuth(t *testing.T) {
	e := setupConfig(t, agentConfig)
	e.s.Agents = fakeAgents{}
	for _, token := range []string{"", "bad"} {
		if code := agentPost(t, e, token, "/agent/v1/jobs/1/ack", agentapi.Ack{}); code != 401 {
			t.Errorf("token %q: %d", token, code)
		}
	}
	// A session cookie or a Keycloak user never reaches the agent routes.
	resp, _ := e.do(t, &dev, "POST", "/agent/v1/jobs/1/ack", agentapi.Ack{})
	if resp.StatusCode != 401 {
		t.Errorf("browser user: %d", resp.StatusCode)
	}
}

func TestAgentJobFlow(t *testing.T) {
	e := setupConfig(t, agentConfig)
	e.s.Agents = fakeAgents{}
	ch := openStream(t, e, "app-agent")

	var tg agentapi.Target
	json.Unmarshal([]byte(next(t, ch, agentapi.EventTarget)), &tg)
	if !tg.Configured || tg.Namespace != "app" || tg.Type != "helm" {
		t.Fatalf("target event %+v", tg)
	}
	if p := next(t, ch, agentapi.EventPing); p != `{"jobs":[]}` {
		t.Fatalf("ping %s", p)
	}

	addAgentJob(t, e, "app-other") // never shown to app-agent
	id := addAgentJob(t, e, "app-agent")
	var job agentapi.Job
	json.Unmarshal([]byte(next(t, ch, agentapi.EventJob)), &job)
	if job.ID != id || job.Claim == "" || job.Spec.TargetID != "app-agent" || time.Until(job.Deadline) < 9*time.Minute {
		t.Fatalf("job %+v", job)
	}
	base := "/agent/v1/jobs/" + itoa(id)
	if code := agentPost(t, e, "app-other", base+"/ack", agentapi.Ack{Claim: job.Claim}); code != 404 {
		t.Errorf("ack by another target: %d", code)
	}
	if code := agentPost(t, e, "app-agent", base+"/ack", agentapi.Ack{Claim: "wrong"}); code != 410 {
		t.Errorf("ack with a wrong claim: %d", code)
	}
	if code := agentPost(t, e, "app-agent", base+"/ack", agentapi.Ack{Claim: job.Claim}); code != 204 {
		t.Fatalf("ack: %d", code)
	}
	if code := agentPost(t, e, "app-agent", base+"/log?offset=0&claim="+job.Claim, []byte("==> helm upgrade\n")); code != 204 {
		t.Fatalf("log: %d", code)
	}
	if code := agentPost(t, e, "app-agent", base+"/log?offset=0&claim="+job.Claim, []byte(strings.Repeat("x", agentapi.MaxChunkBytes+1))); code != 413 {
		t.Errorf("oversized chunk: %d", code)
	}
	fin := agentapi.Finish{Claim: job.Claim, Succeeded: true, Revision: 4}
	for range 2 {
		if code := agentPost(t, e, "app-agent", base+"/finish", fin); code != 204 {
			t.Fatalf("finish: %d", code)
		}
	}
	j, _ := e.s.Store.AgentJob(ctx, id)
	logText, _ := e.s.Store.AgentLog(ctx, id, 0)
	if !j.Done || !j.Succeeded || j.Revision != 4 || string(logText) != "==> helm upgrade\n" {
		t.Fatalf("job %+v, log %q", j, logText)
	}

	// The server fails a job: the stream cancels it, a late finish is refused
	// and noted in the deployment's log.
	id2 := addAgentJob(t, e, "app-agent")
	json.Unmarshal([]byte(next(t, ch, agentapi.EventJob)), &job)
	agentPost(t, e, "app-agent", "/agent/v1/jobs/"+itoa(id2)+"/ack", agentapi.Ack{Claim: job.Claim})
	e.s.Store.FailAgentJob(ctx, id2, "target agent lost")
	e.s.Wakes.Wake("app-agent")
	// The finished first job may get a cancel too, which the agent ignores.
	for c := next(t, ch, agentapi.EventCancel); c != `{"id":`+itoa(id2)+`}`; c = next(t, ch, agentapi.EventCancel) {
	}
	e.s.Store.Finish(ctx, id2, store.StatusFailed, "==> log\n", "target agent lost")
	if code := agentPost(t, e, "app-agent", "/agent/v1/jobs/"+itoa(id2)+"/finish", agentapi.Finish{Claim: job.Claim, Succeeded: true}); code != 410 {
		t.Fatalf("late finish: %d", code)
	}
	d, _ := e.s.Store.Deployment(ctx, id2)
	if d.Log == nil || !strings.Contains(*d.Log, "reported success after the deployment had failed") || d.Status != store.StatusFailed {
		t.Fatalf("deployment %+v", d)
	}
}

func TestAgentUnconfiguredTarget(t *testing.T) {
	e := setupConfig(t, agentConfig)
	e.s.Agents = fakeAgents{}
	for _, target := range []string{"app-new", "app-push"} {
		ch := openStream(t, e, target)
		if tg := next(t, ch, agentapi.EventTarget); tg != `{"id":"`+target+`","configured":false}` {
			t.Fatalf("target %s", tg)
		}
		addAgentJob(t, e, target)
		if p := next(t, ch, agentapi.EventPing); p != `{"jobs":[]}` {
			t.Fatalf("unconfigured target got a job: %s", p)
		}
	}
}

func TestAgentReport(t *testing.T) {
	e := setupConfig(t, agentConfig)
	e.s.Agents = fakeAgents{}
	rep := agentapi.Report{Run: "run-1", Checks: []agentapi.Check{{Name: "vault", OK: true}},
		State: []agentapi.Slot{{Slot: "", Release: &agentapi.Release{Status: "deployed", Revision: 3}}}}
	if code := agentPost(t, e, "app-agent", "/agent/v1/report", rep); code != 409 {
		t.Fatalf("report before connect: %d", code)
	}
	ch := openStream(t, e, "app-agent")
	next(t, ch, agentapi.EventPing)
	if code := agentPost(t, e, "app-agent", "/agent/v1/report", rep); code != 204 {
		t.Fatalf("report: %d", code)
	}
	if code := agentPost(t, e, "app-agent", "/agent/v1/report", map[string]any{"run": "run-1", "env": "x"}); code != 400 {
		t.Fatalf("unknown field: %d", code)
	}
	st, _ := e.s.Store.AgentState(ctx, "app-agent")
	runs, _ := e.s.Store.AgentRuns(ctx, "app-agent")
	if len(st) != 1 || len(runs) != 1 || !strings.Contains(string(runs[0].Checks), `"vault"`) {
		t.Fatalf("state %v, runs %v", st, runs)
	}
}

func TestAdminAgentsAndTargetView(t *testing.T) {
	e := setupConfig(t, agentConfig)
	e.s.Agents = fakeAgents{}
	ch := openStream(t, e, "app-agent")
	next(t, ch, agentapi.EventPing)
	openStream(t, e, "app-unknown")
	other := "sha256:" + strings.Repeat("f", 64)
	rep := agentapi.Report{Run: "run-1", Checks: []agentapi.Check{{Name: "vault", OK: true}},
		State: []agentapi.Slot{{Workloads: []agentapi.Workload{{Kind: "Deployment", Name: "app", Images: []string{"ghcr.io/org/app@" + other}}}}}}
	if code := agentPost(t, e, "app-agent", "/agent/v1/report", rep); code != 204 {
		t.Fatalf("report: %d", code)
	}
	d, _ := e.s.Store.InsertDeployment(ctx, &store.Deployment{ArtifactID: &e.a.ID, TargetID: "app-agent", Actor: "alice"})
	e.s.Store.Finish(ctx, d.ID, store.StatusSucceeded, "", "")

	resp, out := e.do(t, &dev, "GET", "/api/admin/agents", nil)
	if resp.StatusCode != 403 {
		t.Fatalf("developer sees admin agents: %d", resp.StatusCode)
	}
	resp, out = e.do(t, &admin, "GET", "/api/admin/agents", nil)
	b, _ := json.Marshal(out)
	var rows struct{ Agents []agentRow }
	json.Unmarshal(b, &rows)
	got := map[string]agentRow{}
	for _, r := range rows.Agents {
		got[r.Target] = r
	}
	if resp.StatusCode != 200 || len(got) != 3 || got["app-unknown"].Configured || !got["app-agent"].Agent.Ready || got["app-other"].Agent.Online {
		t.Fatalf("admin agents: %s", b)
	}

	_, out = e.do(t, &dev, "GET", "/api/targets/app-agent", nil)
	b, _ = json.Marshal(out["target"])
	if !strings.Contains(string(b), `"online":true`) || !strings.Contains(string(b), "Deployment app runs ghcr.io/org/app@"+other) {
		t.Fatalf("target view: %s", b)
	}
	_, out = e.do(t, &dev, "GET", "/api/targets/app-push", nil)
	if _, ok := out["target"].(map[string]any)["agent"]; ok {
		t.Fatal("push target has an agent view")
	}
}
