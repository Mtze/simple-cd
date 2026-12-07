package store_test

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/Mtze/simple-cd/internal/store"
	"github.com/Mtze/simple-cd/internal/store/storetest"
)

var slotSeq int

func agentJob(t *testing.T, s *store.Store, target string) int64 {
	t.Helper()
	slotSeq++ // one active deployment per slot
	d, err := s.InsertDeployment(ctx, &store.Deployment{TargetID: target, Slot: fmt.Sprint(slotSeq), Actor: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	ok, err := s.InsertAgentJob(ctx, d.ID, target, []byte(`{"targetId":"`+target+`"}`), 10*time.Minute, "")
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	return d.ID
}

func TestAgentJobInsertTwice(t *testing.T) {
	s := storetest.New(t)
	id := agentJob(t, s, "app")
	if ok, err := s.InsertAgentJob(ctx, id, "app", []byte(`{}`), time.Minute, ""); ok || err != nil {
		t.Fatalf("second insert: %v %v", ok, err)
	}
}

func TestAgentClaimOnlyOnce(t *testing.T) {
	s := storetest.New(t)
	id := agentJob(t, s, "app")
	agentJob(t, s, "other")

	// Two replicas race for the same job for two runs: exactly one wins.
	var wg sync.WaitGroup
	wins := make(chan string, 2)
	for _, run := range []string{"run-a", "run-b"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if j, err := s.ClaimAgentJob(ctx, "app", run, "host", 2); err == nil {
				wins <- j.ClaimedBy
			} else if !errors.Is(err, store.ErrNotFound) {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	close(wins)
	var winners []string
	for w := range wins {
		winners = append(winners, w)
	}
	if len(winners) != 1 {
		t.Fatalf("winners %v", winners)
	}
	j, _ := s.AgentJob(ctx, id)
	if j.ClaimedBy != winners[0] || j.Claim == "" || j.Deadline.Sub(j.CreatedAt) < 9*time.Minute {
		t.Fatalf("job %+v", j)
	}
}

func TestAgentAckWindow(t *testing.T) {
	s := storetest.New(t)
	id := agentJob(t, s, "app")
	j, err := s.ClaimAgentJob(ctx, "app", "run-a", "h", 1)
	if err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.AckAgentJob(ctx, id, "wrong"); ok {
		t.Fatal("ack with a wrong claim")
	}
	// A lost ack: the claim expires and another run re-claims.
	s.Pool.Exec(ctx, `UPDATE agent_jobs SET claimed_at = now() - interval '20 seconds'`)
	if ok, _ := s.AckAgentJob(ctx, id, j.Claim); ok {
		t.Fatal("stale ack accepted")
	}
	j2, err := s.ClaimAgentJob(ctx, "app", "run-b", "h", 1)
	if err != nil || j2.Claim == j.Claim {
		t.Fatalf("re-claim: %v %+v", err, j2)
	}
	if ok, _ := s.AckAgentJob(ctx, id, j2.Claim); !ok {
		t.Fatal("fresh ack refused")
	}
	if ok, _ := s.AckAgentJob(ctx, id, j2.Claim); !ok {
		t.Fatal("repeated ack refused")
	}
	// Acked jobs stay with their run even after the window.
	s.Pool.Exec(ctx, `UPDATE agent_jobs SET claimed_at = now() - interval '20 seconds'`)
	if _, err := s.ClaimAgentJob(ctx, "app", "run-c", "h", 1); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("acked job re-claimed: %v", err)
	}
	if ids, _ := s.RunJobs(ctx, "app", "run-b"); len(ids) != 1 || ids[0] != id {
		t.Fatalf("run jobs %v", ids)
	}
}

func TestAgentSlots(t *testing.T) {
	s := storetest.New(t)
	agentJob(t, s, "app")
	agentJob(t, s, "app")
	if _, err := s.ClaimAgentJob(ctx, "app", "run", "h", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimAgentJob(ctx, "app", "run", "h", 1); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("second claim with one slot: %v", err)
	}
	if _, err := s.ClaimAgentJob(ctx, "app", "run", "h", 2); err != nil {
		t.Fatalf("second slot: %v", err)
	}
}

func TestAgentFinish(t *testing.T) {
	s := storetest.New(t)
	id := agentJob(t, s, "app")
	j, _ := s.ClaimAgentJob(ctx, "app", "run", "h", 1)
	if err := s.FinishAgentJob(ctx, id, j.Claim, true, "ok", 3); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishAgentJob(ctx, id, j.Claim, true, "ok", 3); err != nil {
		t.Fatalf("repeated finish: %v", err)
	}
	if err := s.FinishAgentJob(ctx, id, "other", true, "", 0); !errors.Is(err, store.ErrGone) {
		t.Fatalf("foreign claim: %v", err)
	}
	if ok, _ := s.FailAgentJob(ctx, id, "late"); ok {
		t.Fatal("server failed a finished job")
	}
	got, _ := s.AgentJob(ctx, id)
	if !got.Succeeded || got.Revision != 3 || got.FinishedBy != "agent" {
		t.Fatalf("job %+v", got)
	}

	id2 := agentJob(t, s, "app")
	j2, _ := s.ClaimAgentJob(ctx, "app", "run", "h", 1)
	if ok, _ := s.FailAgentJob(ctx, id2, "target agent lost"); !ok {
		t.Fatal("fail")
	}
	if err := s.FinishAgentJob(ctx, id2, j2.Claim, true, "", 0); !errors.Is(err, store.ErrLateFinish) {
		t.Fatalf("late finish: %v", err)
	}
}

func TestAgentLog(t *testing.T) {
	s := storetest.New(t)
	id := agentJob(t, s, "app")
	j, _ := s.ClaimAgentJob(ctx, "app", "run", "h", 1)
	for _, c := range []struct {
		off  int64
		data string
	}{{0, "hello "}, {11, "!"}, {6, "world"}, {6, "world"}} {
		if ok, err := s.AppendAgentLog(ctx, id, j.Claim, c.off, []byte(c.data), 100); !ok || err != nil {
			t.Fatal(ok, err)
		}
	}
	if got, _ := s.AgentLog(ctx, id, 0); string(got) != "hello world!" {
		t.Fatalf("log %q", got)
	}
	if got, _ := s.AgentLog(ctx, id, 8); string(got) != "rld!" {
		t.Fatalf("log from 8: %q", got)
	}
	s.AppendAgentLog(ctx, id, j.Claim, 12, []byte("way past the limit"), 20)
	if got, _ := s.AgentLog(ctx, id, 0); string(got) != "hello world!" {
		t.Fatalf("over-limit chunk stored: %q", got)
	}
	if ok, _ := s.AppendAgentLog(ctx, id, "other", 12, []byte("x"), 100); ok {
		t.Fatal("log with a foreign claim")
	}
}

func TestAgentRunsAndRestart(t *testing.T) {
	s := storetest.New(t)
	run := store.AgentRun{Target: "app", Run: "r1", Host: "pod-1", Slots: 2, Version: "0.2.0"}
	if err := s.ConnectAgent(ctx, run, "stream-1"); err != nil {
		t.Fatal(err)
	}
	if err := s.ConnectAgent(ctx, run, "stream-2"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.TouchAgent(ctx, "app", "r1", "stream-1"); ok {
		t.Fatal("replaced stream still touches")
	}
	if ok, _ := s.TouchAgent(ctx, "app", "r1", "stream-2"); !ok {
		t.Fatal("current stream cannot touch")
	}
	last, now, ok, err := s.AgentLastSeen(ctx, "app")
	if err != nil || !ok || now.Sub(last) > time.Minute {
		t.Fatal(last, now, ok, err)
	}
	if _, _, ok, _ := s.AgentLastSeen(ctx, "other"); ok {
		t.Fatal("unknown target seen")
	}

	id := agentJob(t, s, "app")
	j, _ := s.ClaimAgentJob(ctx, "app", "r1", "pod-1", 2)
	s.AckAgentJob(ctx, id, j.Claim)
	failed, err := s.FailOldRuns(ctx, "app", "pod-1", "r2", "restarted")
	if err != nil || len(failed) != 1 || failed[0] != id {
		t.Fatal(failed, err)
	}
}

func TestAgentState(t *testing.T) {
	s := storetest.New(t)
	if err := s.SaveAgentState(ctx, "app", map[string][]byte{"": []byte(`{"a":1}`), "7": []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveAgentState(ctx, "app", map[string][]byte{"7": []byte(`{"b":2}`)}); err != nil {
		t.Fatal(err)
	}
	st, err := s.AgentState(ctx, "app")
	if err != nil || len(st) != 1 || st[0].Slot != "7" || string(st[0].Report) != `{"b": 2}` {
		t.Fatalf("state %+v %v", st, err)
	}
}
