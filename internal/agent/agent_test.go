package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Mtze/simple-cd/internal/agentapi"
	"github.com/Mtze/simple-cd/internal/executor"
	"github.com/Mtze/simple-cd/internal/vault"
)

var fakeTools = []string{"helm", "kubectl", "docker"}

// The test binary doubles as helm, kubectl and docker: setup links it under
// those names first in PATH, and fakeTool answers from files in that
// directory and records every call to calls.jsonl.
func TestMain(m *testing.M) {
	if name := filepath.Base(os.Args[0]); slices.Contains(fakeTools, name) {
		os.Exit(fakeTool(name, os.Args[1:]))
	}
	os.Exit(m.Run())
}

const leak = "LEAKED-VALUE"

func fakeTool(name string, args []string) int {
	dir := filepath.SplitList(os.Getenv("PATH"))[0]
	line, _ := json.Marshal(append([]string{name}, args...))
	if f, err := os.OpenFile(filepath.Join(dir, "calls.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		f.Write(append(line, '\n'))
		f.Close()
	}
	has := func(f string) bool { _, err := os.Stat(filepath.Join(dir, f)); return err == nil }
	cmd := name + " " + strings.Join(args, " ")
	switch {
	case strings.HasPrefix(cmd, "helm upgrade"):
		if b, err := os.ReadFile(filepath.Join(dir, "helm-sleep")); err == nil {
			d, _ := time.ParseDuration(strings.TrimSpace(string(b)))
			time.Sleep(d)
		}
		fmt.Println("Release \"app\" has been upgraded.")
	case strings.HasPrefix(cmd, "helm history"):
		// Extra fields stand in for what a careless command would print.
		fmt.Printf(`[{"revision":3,"updated":"2026-12-05T10:00:00Z","status":"deployed","chart":"app-1.0.0","app_version":"1.0","description":"Upgrade complete","values":{"password":%q}}]`, leak)
	case strings.HasPrefix(cmd, "helm list"):
		fmt.Print(`[{"name":"app","status":"deployed"}]`)
	case strings.HasPrefix(cmd, "helm version"):
		fmt.Println("v4.3.2+gabc")
	case strings.HasPrefix(cmd, "kubectl auth can-i"):
		fmt.Println("yes")
	case strings.HasPrefix(cmd, "kubectl version"):
		fmt.Print(`{"serverVersion":{"major":"1","minor":"31","gitVersion":"v1.31.2"}}`)
	case strings.HasPrefix(cmd, "kubectl create rolebinding"):
		if has("policy") {
			fmt.Fprintln(os.Stderr, `error: rolebindings.rbac.authorization.k8s.io "simple-cd-agent-probe" is forbidden: ValidatingAdmissionPolicy 'simple-cd-preview-agent-x' with binding 'simple-cd-preview-agent-x' denied request`)
			return 1
		}
		fmt.Println("rolebinding.rbac.authorization.k8s.io/simple-cd-agent-probe")
	case strings.HasPrefix(cmd, "kubectl get namespace "):
		fmt.Print("baseline")
	case strings.HasPrefix(cmd, "kubectl get namespaces"):
		fmt.Print("pr-12\t12\n")
	case strings.HasPrefix(cmd, "kubectl get deployments"):
		// One line as the jsonpath asks for, and a whole object as if kubectl ignored it.
		fmt.Print("Deployment\tweb\t2\t1\t\t\tghcr.io/org/app@sha256:aaa ghcr.io/org/sidecar:1\n")
		fmt.Print("DaemonSet\tagent\t\t\t3\t3\tghcr.io/org/agent:1\n")
		fmt.Printf(`{"kind":"Deployment","metadata":{"name":"x","labels":{"secret":%q},"annotations":{"a":%q}},"spec":{"template":{"spec":{"containers":[{"env":[{"name":"P","value":%q}]}]}}}}`+"\n", leak, leak, leak)
	case strings.HasPrefix(cmd, "docker version"):
		fmt.Println("29.10.1")
	case strings.HasPrefix(cmd, "docker compose version"):
		fmt.Println("5.8.1")
	case name == "docker" && slices.Contains(args, "ps"):
		fmt.Printf(`{"Service":"web","State":"running","Health":"healthy","Labels":"k=%s","Command":"run --password %s"}`+"\n", leak, leak)
		fmt.Printf(`{"Service":"db","State":"exited","Health":"","Labels":"","Command":""}` + "\n")
	}
	return 0
}

// fakeVault answers the agent's identity token, capabilities and KV reads.
func fakeVault(t *testing.T, target string) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/identity/oidc/token/simple-cd-agent":
			payload, _ := json.Marshal(map[string]any{agentapi.TargetClaim: target, "exp": time.Now().Add(15 * time.Minute).Unix()})
			tok := "e30." + base64.RawURLEncoding.EncodeToString(payload) + ".sig"
			json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"token": tok}})
		case r.URL.Path == "/v1/sys/capabilities-self":
			json.NewEncoder(w).Encode(map[string]any{"capabilities": []string{"read"}})
		case r.URL.Path == "/v1/secret/data/simple-cd/targets/"+target:
			json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"data": map[string]any{"values": "password: " + leak}}})
		default:
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"errors":[]}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// fakeServer implements the agent routes of the server.
type fakeServer struct {
	*httptest.Server
	events chan string
	end    chan struct{}

	mu          sync.Mutex
	connects    []url.Values
	acks        []int64
	ackCode     map[int64]int
	logs        map[int64][]byte
	logCode     map[int64]int
	finishes    map[int64][]agentapi.Finish
	finishCodes []int
	reports     []agentapi.Report
}

func newFakeServer(t *testing.T) *fakeServer {
	f := &fakeServer{events: make(chan string, 32), end: make(chan struct{}, 1),
		ackCode: map[int64]int{}, logs: map[int64][]byte{}, logCode: map[int64]int{}, finishes: map[int64][]agentapi.Finish{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /agent/v1/stream", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer e30.") {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		f.connects = append(f.connects, r.URL.Query())
		f.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		for {
			select {
			case e := <-f.events:
				io.WriteString(w, e)
				w.(http.Flusher).Flush()
			case <-f.end:
				return
			case <-r.Context().Done():
				return
			}
		}
	})
	id := func(r *http.Request) int64 { n, _ := strconv.ParseInt(r.PathValue("id"), 10, 64); return n }
	mux.HandleFunc("POST /agent/v1/jobs/{id}/ack", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.acks = append(f.acks, id(r))
		w.WriteHeader(or2(f.ackCode[id(r)], http.StatusNoContent)) // as the server answers
	})
	mux.HandleFunc("POST /agent/v1/jobs/{id}/log", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		off, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		f.mu.Lock()
		defer f.mu.Unlock()
		if c := f.logCode[id(r)]; c != 0 {
			w.WriteHeader(c)
			return
		}
		if off == len(f.logs[id(r)]) {
			f.logs[id(r)] = append(f.logs[id(r)], body...)
		}
	})
	mux.HandleFunc("POST /agent/v1/jobs/{id}/finish", func(w http.ResponseWriter, r *http.Request) {
		var fin agentapi.Finish
		json.NewDecoder(r.Body).Decode(&fin)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.finishes[id(r)] = append(f.finishes[id(r)], fin)
		code := 200
		if len(f.finishCodes) > 0 {
			code, f.finishCodes = f.finishCodes[0], f.finishCodes[1:]
		}
		w.WriteHeader(code)
	})
	mux.HandleFunc("POST /agent/v1/report", func(w http.ResponseWriter, r *http.Request) {
		var rep agentapi.Report
		json.NewDecoder(r.Body).Decode(&rep)
		f.mu.Lock()
		f.reports = append(f.reports, rep)
		f.mu.Unlock()
	})
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	return f
}

func or2(n, def int) int {
	if n == 0 {
		return def
	}
	return n
}

func (f *fakeServer) send(event string, v any) {
	b, _ := json.Marshal(v)
	f.events <- "event: " + event + "\ndata: " + string(b) + "\n\n"
}

func (f *fakeServer) finished(id int64) []agentapi.Finish {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.finishes[id])
}

type syncBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type harness struct {
	srv   *fakeServer
	fake  string // directory of the fake tools
	cfg   Config
	log   *syncBuf
	stop  context.CancelFunc
	done  chan struct{}
	agent *Agent
}

func setup(t *testing.T, edit func(*Config)) *harness {
	t.Helper()
	fake := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range fakeTools {
		if err := os.Symlink(self, filepath.Join(fake, n)); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", fake+string(os.PathListSeparator)+os.Getenv("PATH"))
	retryWait, logInterval = 10*time.Millisecond, 20*time.Millisecond

	h := &harness{srv: newFakeServer(t), fake: fake, log: &syncBuf{}}
	h.cfg = Config{
		Server: h.srv.URL, HTTP: h.srv.Client(),
		Vault: vault.New(fakeVault(t, "app").URL, vault.Token("t")), Layout: vault.Layout{Mount: "secret", Prefix: "simple-cd"},
		Version: "1.2.0", Host: "host-1", Registries: []string{"ghcr.io/org"}, Slots: 2,
		Namespace: "app", OwnNamespace: "simple-cd-agent-app", PreviewPodSecurity: "baseline",
		SecretsDir: t.TempDir(), Home: t.TempDir(), Log: h.log,
	}
	if edit != nil {
		edit(&h.cfg)
	}
	return h
}

func (h *harness) start(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	h.stop, h.done, h.agent = cancel, make(chan struct{}), New(h.cfg)
	go func() { h.agent.Run(ctx); close(h.done) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-h.done:
		case <-time.After(10 * time.Second):
			t.Error("the agent did not stop")
		}
	})
	t.Cleanup(func() { h.srv.CloseClientConnections() })
	h.srv.send(agentapi.EventTarget, agentapi.Target{ID: "app", Configured: true, Type: "helm", Namespace: "app"})
	h.srv.send(agentapi.EventPing, agentapi.Ping{})
}

func (h *harness) calls(t *testing.T) []string {
	data, _ := os.ReadFile(filepath.Join(h.fake, "calls.jsonl"))
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var args []string
		if json.Unmarshal([]byte(line), &args) == nil {
			out = append(out, strings.Join(args, " "))
		}
	}
	return out
}

func (h *harness) called(t *testing.T, prefix string) bool {
	return slices.ContainsFunc(h.calls(t), func(c string) bool { return strings.HasPrefix(c, prefix) })
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	// Generous, because under -race every fake tool call starts a large binary.
	deadline := time.Now().Add(60 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func helmJob(id int64, mod func(*executor.Spec)) agentapi.Job {
	s := executor.Spec{DeploymentID: 100 + id, Kind: "deploy", Type: "helm", TargetID: "app", Repo: "org/app", SHA: "abc",
		Helm: &executor.HelmSpec{Namespace: "app", Release: "app", Chart: "oci://ghcr.io/org/charts/app", Version: "1.0.0"}}
	if mod != nil {
		mod(&s)
	}
	return agentapi.Job{ID: id, Claim: fmt.Sprintf("claim-%d", id), Spec: s, Deadline: time.Now().Add(time.Minute)}
}

func TestJobIsAckedRunAndFinishedWithLog(t *testing.T) {
	h := setup(t, nil)
	h.start(t)
	h.srv.send(agentapi.EventJob, helmJob(7, nil))
	waitFor(t, "finish", func() bool { return len(h.srv.finished(7)) == 1 })

	fin := h.srv.finished(7)[0]
	if !fin.Succeeded || fin.Claim != "claim-7" || fin.Revision != 3 {
		t.Errorf("finish = %+v", fin)
	}
	h.srv.mu.Lock()
	log := string(h.srv.logs[7])
	acks := slices.Clone(h.srv.acks)
	h.srv.mu.Unlock()
	if !strings.Contains(log, "helm upgrade --install app") || !strings.Contains(log, "has been upgraded") || !strings.HasSuffix(log, "==> Done\n") {
		t.Errorf("log:\n%s", log)
	}
	if strings.Contains(log, leak) {
		t.Error("the job log holds a secret value")
	}
	if !slices.Equal(acks, []int64{7}) {
		t.Errorf("acks = %v", acks)
	}
	for _, d := range []string{h.cfg.SecretsDir, h.cfg.Home} {
		if _, err := os.Stat(filepath.Join(d, "job-7")); !os.IsNotExist(err) {
			t.Errorf("%s/job-7 is left behind: %v", d, err)
		}
	}
	for _, c := range h.calls(t) {
		if strings.HasPrefix(c, "helm status") || strings.HasPrefix(c, "helm get") {
			t.Errorf("agent called %q", c)
		}
	}
	if l := h.log.String(); !strings.Contains(l, "job 7 taken") || !strings.Contains(l, "job 7 finished: succeeded") {
		t.Errorf("agent log:\n%s", l)
	}
}

func TestForeignJobsAreRefused(t *testing.T) {
	tests := []struct {
		name string
		job  agentapi.Job
		want string
	}{
		{"other target", helmJob(1, func(s *executor.Spec) { s.TargetID = "prod" }), `the job is for target "prod", this target agent serves "app"`},
		{"other namespace", helmJob(1, func(s *executor.Spec) { s.Helm.Namespace = "kube-system" }), `namespace "kube-system", this target agent deploys to "app" only`},
		{"preview on a namespace agent", helmJob(1, func(s *executor.Spec) { s.Helm.Namespace, s.Helm.Preview = "pr-1", true }), `namespace "pr-1"`},
		{"foreign registry", helmJob(1, func(s *executor.Spec) { s.Helm.Chart = "oci://ghcr.io/org-evil/app" }), "chart oci://ghcr.io/org-evil/app is not in the registries"},
		{"other kind", helmJob(1, func(s *executor.Spec) {
			s.Type, s.Helm, s.Compose = "compose", nil, &executor.ComposeSpec{Dir: "/opt/simple-cd/app"}
		}), "the job is a compose deployment, this target agent runs helm"},
		{"newer agent needed", func() agentapi.Job { j := helmJob(1, nil); j.MinVersion = "1.3.0"; return j }(), "update the target agent: the job needs version 1.3.0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := setup(t, nil)
			h.start(t)
			h.srv.send(agentapi.EventJob, tt.job)
			waitFor(t, "finish", func() bool { return len(h.srv.finished(1)) == 1 })
			fin := h.srv.finished(1)[0]
			if fin.Succeeded || !strings.Contains(fin.Message, tt.want) {
				t.Errorf("finish = %+v, want %q", fin, tt.want)
			}
			if h.called(t, "helm upgrade") {
				t.Error("a refused job ran helm")
			}
		})
	}
}

func TestUnknownFieldsAskForUpdate(t *testing.T) {
	h := setup(t, nil)
	h.start(t)
	h.srv.events <- "event: job\ndata: " + `{"id":4,"claim":"c","spec":{"type":"helm","targetId":"app","newThing":true}}` + "\n\n"
	waitFor(t, "finish", func() bool { return len(h.srv.finished(4)) == 1 })
	if fin := h.srv.finished(4)[0]; fin.Succeeded || !strings.Contains(fin.Message, "update the target agent") || !strings.Contains(fin.Message, "newThing") {
		t.Errorf("finish = %+v", fin)
	}
}

func TestComposeDirectoryGuard(t *testing.T) {
	h := setup(t, func(c *Config) { c.Namespace = "" })
	h.start(t)
	h.srv.send(agentapi.EventJob, helmJob(2, func(s *executor.Spec) {
		s.Type, s.Helm, s.Compose = "compose", nil, &executor.ComposeSpec{Dir: "/etc", Host: "x"}
	}))
	waitFor(t, "finish", func() bool { return len(h.srv.finished(2)) == 1 })
	if fin := h.srv.finished(2)[0]; fin.Succeeded || !strings.Contains(fin.Message, `directory "/etc", this target agent deploys to "/opt/simple-cd/app" only`) {
		t.Errorf("finish = %+v", fin)
	}
}

func TestPreviewJobsWaitForTheAdmissionPolicy(t *testing.T) {
	h := setup(t, func(c *Config) { c.Namespace, c.Previews = "", true })
	h.start(t)
	h.srv.send(agentapi.EventJob, helmJob(3, func(s *executor.Spec) { s.Helm.Namespace, s.Helm.Preview = "pr-12", true }))
	waitFor(t, "finish", func() bool { return len(h.srv.finished(3)) == 1 })
	if fin := h.srv.finished(3)[0]; fin.Succeeded || !strings.Contains(fin.Message, "admission policy is missing") {
		t.Errorf("finish = %+v", fin)
	}
	if h.called(t, "helm upgrade") || h.called(t, "kubectl create -f") {
		t.Error("a preview job ran without the admission policy")
	}
}

func TestAckGoneDropsTheJob(t *testing.T) {
	h := setup(t, nil)
	h.srv.ackCode[5] = http.StatusGone
	h.start(t)
	h.srv.send(agentapi.EventJob, helmJob(5, nil))
	waitFor(t, "drop", func() bool { return strings.Contains(h.log.String(), "job 5: the claim is gone") })
	time.Sleep(100 * time.Millisecond)
	if len(h.srv.finished(5)) != 0 || h.called(t, "helm upgrade") {
		t.Error("a job without ack ran or finished")
	}
}

func TestCancelAndPingStopARunningJob(t *testing.T) {
	for _, how := range []string{"cancel", "ping"} {
		t.Run(how, func(t *testing.T) {
			h := setup(t, nil)
			os.WriteFile(filepath.Join(h.fake, "helm-sleep"), []byte("30s"), 0o600)
			h.start(t)
			h.srv.send(agentapi.EventJob, helmJob(6, nil))
			waitFor(t, "helm upgrade", func() bool { return h.called(t, "helm upgrade") })
			h.srv.send(agentapi.EventPing, agentapi.Ping{Jobs: []int64{6}})
			time.Sleep(50 * time.Millisecond)
			if len(h.srv.finished(6)) != 0 {
				t.Fatal("a job listed in the ping was stopped")
			}
			if how == "cancel" {
				h.srv.send(agentapi.EventCancel, agentapi.Cancel{ID: 6})
			} else {
				h.srv.send(agentapi.EventPing, agentapi.Ping{Jobs: []int64{99}})
			}
			waitFor(t, "finish", func() bool { return len(h.srv.finished(6)) == 1 })
			if fin := h.srv.finished(6)[0]; fin.Succeeded || !strings.Contains(fin.Message, "cancel") {
				t.Errorf("finish = %+v", fin)
			}
		})
	}
}

func TestLogGoneStopsTheJob(t *testing.T) {
	h := setup(t, nil)
	h.srv.logCode[8] = http.StatusGone
	os.WriteFile(filepath.Join(h.fake, "helm-sleep"), []byte("30s"), 0o600)
	h.start(t)
	h.srv.send(agentapi.EventJob, helmJob(8, nil))
	waitFor(t, "finish", func() bool { return len(h.srv.finished(8)) == 1 })
	if fin := h.srv.finished(8)[0]; fin.Succeeded {
		t.Errorf("finish = %+v", fin)
	}
}

func TestFinishIsRetriedAfter500(t *testing.T) {
	h := setup(t, nil)
	h.srv.finishCodes = []int{500, 502, 200}
	h.start(t)
	h.srv.send(agentapi.EventJob, helmJob(9, nil))
	waitFor(t, "three finishes", func() bool { return len(h.srv.finished(9)) == 3 })
	time.Sleep(100 * time.Millisecond)
	fins := h.srv.finished(9)
	if len(fins) != 3 || fins[0] != fins[2] || !fins[2].Succeeded {
		t.Errorf("finishes = %+v", fins)
	}
}

func TestSlotLimitAndShutdown(t *testing.T) {
	h := setup(t, func(c *Config) { c.Slots = 1 })
	os.WriteFile(filepath.Join(h.fake, "helm-sleep"), []byte("1s"), 0o600)
	h.start(t)
	h.srv.send(agentapi.EventJob, helmJob(10, nil))
	waitFor(t, "helm upgrade", func() bool { return h.called(t, "helm upgrade") })
	h.srv.send(agentapi.EventJob, helmJob(11, nil))
	waitFor(t, "slot log", func() bool { return strings.Contains(h.log.String(), "job 11: all 1 slots are busy") })

	// SIGTERM: the running job finishes before Run returns.
	h.stop()
	select {
	case <-h.done:
	case <-time.After(10 * time.Second):
		t.Fatal("the agent did not stop")
	}
	if fins := h.srv.finished(10); len(fins) != 1 || !fins[0].Succeeded {
		t.Errorf("finish of the running job = %+v", fins)
	}
	h.srv.mu.Lock()
	defer h.srv.mu.Unlock()
	if !slices.Equal(h.srv.acks, []int64{10}) {
		t.Errorf("acks = %v, the agent acked beyond its slots", h.srv.acks)
	}
}

func TestReconnectAfterTheStreamEnds(t *testing.T) {
	h := setup(t, nil)
	h.start(t)
	waitFor(t, "connect", func() bool { h.srv.mu.Lock(); defer h.srv.mu.Unlock(); return len(h.srv.connects) == 1 })
	h.srv.end <- struct{}{}
	waitFor(t, "reconnect", func() bool { h.srv.mu.Lock(); defer h.srv.mu.Unlock(); return len(h.srv.connects) == 2 })
	h.srv.mu.Lock()
	defer h.srv.mu.Unlock()
	a, b := h.srv.connects[0], h.srv.connects[1]
	if a.Get("run") == "" || a.Get("run") != b.Get("run") || a.Get("slots") != "2" || a.Get("version") != "1.2.0" || a.Get("host") != "host-1" {
		t.Errorf("connects = %v", h.srv.connects)
	}
}

func TestReportHasChecksAndNoValues(t *testing.T) {
	for _, kind := range []string{"helm", "compose"} {
		t.Run(kind, func(t *testing.T) {
			h := setup(t, func(c *Config) {
				if kind == "compose" {
					c.Namespace, c.Dir = "", t.TempDir()
				}
			})
			if kind == "compose" {
				model := fmt.Sprintf(`{"name":"app","services":{"web":{"image":"ghcr.io/org/app@sha256:aaa","environment":{"PASSWORD":%q},"deploy":{"replicas":2}},"db":{"image":"postgres:17"}}}`, leak)
				os.WriteFile(filepath.Join(h.cfg.Dir, ".cd.resolved.json"), []byte(model), 0o600)
			}
			h.start(t)
			waitFor(t, "report", func() bool { h.srv.mu.Lock(); defer h.srv.mu.Unlock(); return len(h.srv.reports) > 0 })
			h.srv.mu.Lock()
			rep := h.srv.reports[0]
			h.srv.mu.Unlock()
			raw, _ := json.Marshal(rep)
			if strings.Contains(string(raw), leak) {
				t.Fatalf("report holds a value: %s", raw)
			}
			if rep.Run == "" {
				t.Error("report without run")
			}
			names := map[string]bool{}
			for _, c := range rep.Checks {
				names[c.Name] = c.OK
			}
			want := []string{"vault: read the target secret", "vault: read the freeze switches", "helm version", "kubernetes: rights in namespace app", "kubernetes: pod security of namespace app"}
			if kind == "compose" {
				want = []string{"vault: read the target secret", "docker version", "docker compose version", "directory writable"}
			}
			for _, n := range want {
				if ok, found := names[n]; !found || !ok {
					t.Errorf("check %q: found=%v ok=%v in %+v", n, found, ok, rep.Checks)
				}
			}
			if len(rep.State) != 1 {
				t.Fatalf("state = %+v", rep.State)
			}
			s := rep.State[0]
			if kind == "helm" {
				if s.Release == nil || s.Release.Revision != 3 || s.Release.Status != "deployed" || s.Release.AppVersion != "1.0" {
					t.Errorf("release = %+v", s.Release)
				}
				wantW := []agentapi.Workload{
					{Kind: "Deployment", Name: "web", Desired: 2, Ready: 1, Images: []string{"ghcr.io/org/app@sha256:aaa", "ghcr.io/org/sidecar:1"}},
					{Kind: "DaemonSet", Name: "agent", Desired: 3, Ready: 3, Images: []string{"ghcr.io/org/agent:1"}},
				}
				if fmt.Sprint(s.Workloads) != fmt.Sprint(wantW) {
					t.Errorf("workloads = %+v", s.Workloads)
				}
				for _, c := range h.calls(t) {
					if strings.HasPrefix(c, "kubectl get deployments") && !strings.Contains(c, "-o jsonpath=") {
						t.Errorf("workloads read without jsonpath: %s", c)
					}
				}
			} else {
				wantW := []agentapi.Workload{
					{Kind: "service", Name: "db", Desired: 1, Ready: 0, State: "exited", Images: []string{"postgres:17"}},
					{Kind: "service", Name: "web", Desired: 2, Ready: 1, State: "running", Health: "healthy", Images: []string{"ghcr.io/org/app@sha256:aaa"}},
				}
				if fmt.Sprint(s.Workloads) != fmt.Sprint(wantW) {
					t.Errorf("workloads = %+v", s.Workloads)
				}
			}
		})
	}
}

func TestPreviewReportListsPreviewNamespaces(t *testing.T) {
	h := setup(t, func(c *Config) { c.Namespace, c.Previews = "", true })
	os.WriteFile(filepath.Join(h.fake, "policy"), nil, 0o600)
	h.start(t)
	waitFor(t, "report", func() bool { h.srv.mu.Lock(); defer h.srv.mu.Unlock(); return len(h.srv.reports) > 0 })
	h.srv.mu.Lock()
	rep := h.srv.reports[0]
	h.srv.mu.Unlock()
	for _, c := range rep.Checks {
		if !c.OK && c.Name != "configuration" {
			t.Errorf("check %+v failed", c)
		}
	}
	if len(rep.State) != 1 || rep.State[0].Slot != "12" || rep.State[0].Release == nil {
		t.Errorf("state = %+v", rep.State)
	}
	if err := h.agent.previewReady(context.Background()); err != nil {
		t.Errorf("previewReady = %v", err)
	}
}

func TestFromEnv(t *testing.T) {
	ns := filepath.Join(t.TempDir(), "namespace")
	os.WriteFile(ns, []byte("simple-cd-agent-app\n"), 0o600)
	namespaceFile = ns
	env := map[string]string{
		"SIMPLECD_AGENT_SERVER": "https://cd.example.org/", "VAULT_ADDR": "https://vault.example.org",
		"SIMPLECD_AGENT_VAULT_AUTH": "jwt:simple-cd-jwt-c1/app", "SIMPLECD_AGENT_REGISTRIES": "ghcr.io/org, docker.io/library/postgres",
		"SIMPLECD_AGENT_NAMESPACE": "app", "SIMPLECD_AGENT_SLOTS": "3", "SIMPLECD_REGISTRY_PLAIN_HTTP": "kind-registry:5000",
	}
	c, err := FromEnv(func(k string) string { return env[k] }, "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if c.Server != "https://cd.example.org" || c.Slots != 3 || c.kind() != "helm" || c.OwnNamespace != "simple-cd-agent-app" ||
		!slices.Equal(c.Registries, []string{"ghcr.io/org", "docker.io/library/postgres"}) || c.PreviewPodSecurity != "baseline" ||
		c.Layout.Mount != "secret" || c.SecretsDir != "/secrets" || !slices.Equal(c.PlainHTTP, []string{"kind-registry:5000"}) {
		t.Errorf("config %+v", c)
	}

	env = map[string]string{
		"SIMPLECD_AGENT_SERVER": "cd.example.org", "VAULT_ADDR": "https://vault",
		"SIMPLECD_AGENT_VAULT_AUTH": "approle:simple-cd-approle", "SIMPLECD_AGENT_SLOTS": "0",
		"SIMPLECD_AGENT_COMPOSE_ALLOW": "proxy",
	}
	_, err = FromEnv(func(k string) string { return env[k] }, "1.0.0")
	for _, want := range []string{"SIMPLECD_AGENT_SERVER", "SIMPLECD_AGENT_REGISTRIES", "SIMPLECD_AGENT_SLOTS", "SIMPLECD_AGENT_VAULT_AUTH", "SIMPLECD_AGENT_COMPOSE_ALLOW"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want it to name %s", err, want)
		}
	}
}

func TestChartAllowedAndVersions(t *testing.T) {
	regs := []string{"ghcr.io/org"}
	for chart, want := range map[string]bool{
		"oci://ghcr.io/org/charts/app":     true,
		"oci://ghcr.io/org/charts/app:1.0": true,
		"oci://ghcr.io/org-evil/app":       false,
		"ghcr.io/org/charts/app":           false,
		"oci://":                           false,
	} {
		if got := chartAllowed(chart, regs); got != want {
			t.Errorf("chartAllowed(%q) = %v", chart, got)
		}
	}
	if !older("1.2.0", "1.10.0") || older("1.10.0", "1.2.0") || older("1.2.0", "1.2") || older("dev", "9.0.0") || !older("v0.9.1", "0.10") {
		t.Error("older is wrong")
	}
}
