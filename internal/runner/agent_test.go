package runner

import (
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/Mtze/simple-cd/internal/config"
	"github.com/Mtze/simple-cd/internal/executor"
	"github.com/Mtze/simple-cd/internal/store"
	"github.com/Mtze/simple-cd/internal/store/storetest"
)

func agentSetup(t *testing.T) (*Agent, *store.Store) {
	t.Helper()
	s := storetest.New(t)
	cfg, err := config.Parse([]byte(`
defaults: {registries: [ghcr.io/org/]}
targets:
  - {id: app, project: org/app, type: helm, agent: true, namespace: app}
`))
	if err != nil {
		t.Fatal(err)
	}
	return &Agent{Store: s, Config: config.NewStaticHolder(cfg)}, s
}

func startAgentJob(t *testing.T, a *Agent, s *store.Store, target string) string {
	t.Helper()
	d, err := s.InsertDeployment(ctx, &store.Deployment{TargetID: target, Actor: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	name := AgentJobName(d.ID)
	j := Job{Name: name, Spec: executor.Spec{DeploymentID: d.ID, TargetID: target, Type: "helm"}, Timeout: time.Minute}
	if err := a.Start(ctx, j); err != nil {
		t.Fatal(err)
	}
	if err := a.Start(ctx, j); !errors.Is(err, ErrExists) {
		t.Fatalf("second start: %v", err)
	}
	return name
}

// longRunning pretends State has been called steadily for an hour, so the
// timeouts count from the events, not from the last gap.
func longRunning(a *Agent) {
	a.lastCall, a.resumed = time.Now(), time.Now().Add(-time.Hour)
}

func TestAgentRunnerPickupTimeout(t *testing.T) {
	a, s := agentSetup(t)
	name := startAgentJob(t, a, s, "app")
	if st, err := a.State(ctx, name); err != nil || st.Done {
		t.Fatalf("fresh job: %+v %v", st, err)
	}
	s.Pool.Exec(ctx, `UPDATE agent_jobs SET created_at = now() - interval '6 minutes'`)
	// Right after a gap in State calls nothing fails: the worker may just
	// have become leader.
	a.lastCall = time.Now().Add(-time.Minute)
	if st, _ := a.State(ctx, name); st.Done {
		t.Fatal("failed right after a gap")
	}
	longRunning(a)
	st, err := a.State(ctx, name)
	if err != nil || !st.Done || st.Succeeded || !strings.Contains(st.Message, "did not pick up the deployment (never seen)") {
		t.Fatalf("state %+v %v", st, err)
	}
}

func TestAgentRunnerLost(t *testing.T) {
	a, s := agentSetup(t)
	name := startAgentJob(t, a, s, "app")
	s.ConnectAgent(ctx, store.AgentRun{Target: "app", Run: "r1", Host: "pod-1", Slots: 1, Version: "dev"}, "st")
	j, _ := s.ClaimAgentJob(ctx, "app", "r1", "pod-1", 1)
	s.AckAgentJob(ctx, j.DeploymentID, j.Claim)
	longRunning(a)
	if st, _ := a.State(ctx, name); st.Done {
		t.Fatal("running job failed")
	}
	s.Pool.Exec(ctx, `UPDATE agent_status SET last_seen = now() - interval '6 minutes'`)
	longRunning(a)
	st, _ := a.State(ctx, name)
	if !st.Done || !strings.Contains(st.Message, "target agent lost (host pod-1") {
		t.Fatalf("state %+v", st)
	}
	// The agent's late finish loses.
	if err := s.FinishAgentJob(ctx, j.DeploymentID, j.Claim, true, "", 0); !errors.Is(err, store.ErrLateFinish) {
		t.Fatal(err)
	}
}

func TestAgentRunnerFinishAndLogs(t *testing.T) {
	a, s := agentSetup(t)
	name := startAgentJob(t, a, s, "app")
	j, _ := s.ClaimAgentJob(ctx, "app", "r1", "h", 1)
	s.AckAgentJob(ctx, j.DeploymentID, j.Claim)
	s.AppendAgentLog(ctx, j.DeploymentID, j.Claim, 0, []byte("==> hello\n"), 1<<20)

	rc, err := a.Logs(ctx, name, true)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan string)
	go func() {
		b, _ := io.ReadAll(rc)
		done <- string(b)
	}()
	s.AppendAgentLog(ctx, j.DeploymentID, j.Claim, 10, []byte("==> Done\n"), 1<<20)
	s.FinishAgentJob(ctx, j.DeploymentID, j.Claim, true, "", 2)
	select {
	case got := <-done:
		if got != "==> hello\n==> Done\n" {
			t.Fatalf("followed log %q", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("follow did not end")
	}
	if st, _ := a.State(ctx, name); !st.Done || !st.Succeeded {
		t.Fatalf("state %+v", st)
	}
}

func TestAgentRunnerTargetRemoved(t *testing.T) {
	a, s := agentSetup(t)
	name := startAgentJob(t, a, s, "gone")
	if st, _ := a.State(ctx, name); !st.Done || st.Message != "target removed from the configuration" {
		t.Fatalf("state %+v", st)
	}
}

func TestSwitch(t *testing.T) {
	a, s := agentSetup(t)
	sw := &Switch{Agent: a}
	name := startAgentJob(t, a, s, "app")
	if err := sw.Delete(ctx, name); err != nil {
		t.Fatal(err)
	}
	if st, _ := sw.State(ctx, name); !st.Done || st.Message != "cancelled" {
		t.Fatalf("state %+v", st)
	}
	if err := sw.Start(ctx, Job{Name: JobName(9)}); err == nil || !strings.Contains(err.Error(), "target agents only") {
		t.Fatalf("push without a push runner: %v", err)
	}
}
