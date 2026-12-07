package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Mtze/simple-cd/internal/agentapi"
	"github.com/Mtze/simple-cd/internal/config"
	"github.com/Mtze/simple-cd/internal/executor"
	"github.com/Mtze/simple-cd/internal/store"
)

// AgentVerifier checks a target agent's Vault identity token.
type AgentVerifier interface {
	Verify(ctx context.Context, token string) (target string, expires time.Time, err error)
}

// Wakes lets a job insert reach the stream of its target on this replica at
// once. It only shortens the wait: streams also claim at every ping, because
// Postgres notifications are best effort. The zero value is ready to use.
type Wakes struct {
	mu   sync.Mutex
	subs map[string]map[chan struct{}]struct{}
}

// Wake never blocks; one buffered slot per stream coalesces wakes.
func (w *Wakes) Wake(target string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for c := range w.subs[target] {
		select {
		case c <- struct{}{}:
		default:
		}
	}
}

func (w *Wakes) subscribe(target string) (<-chan struct{}, func()) {
	c := make(chan struct{}, 1)
	w.mu.Lock()
	if w.subs == nil {
		w.subs = map[string]map[chan struct{}]struct{}{}
	}
	if w.subs[target] == nil {
		w.subs[target] = map[chan struct{}]struct{}{}
	}
	w.subs[target][c] = struct{}{}
	w.mu.Unlock()
	return c, func() {
		w.mu.Lock()
		delete(w.subs[target], c)
		w.mu.Unlock()
	}
}

// agentRoutes serves /agent/v1/. It never looks at cookies, so the CSRF
// check of /api/ does not apply; every request needs an identity token.
func (s *Server) agentRoutes() http.Handler {
	mux := http.NewServeMux()
	p := agentapi.Path
	mux.HandleFunc("GET "+p+"/stream", s.agentAuth(s.agentStream))
	mux.HandleFunc("POST "+p+"/report", s.agentAuth(s.agentReport))
	mux.HandleFunc("POST "+p+"/jobs/{id}/ack", s.agentAuth(s.agentAck))
	mux.HandleFunc("POST "+p+"/jobs/{id}/log", s.agentAuth(s.agentLog))
	mux.HandleFunc("POST "+p+"/jobs/{id}/finish", s.agentAuth(s.agentFinish))
	mux.HandleFunc(p+"/", func(w http.ResponseWriter, r *http.Request) { writeError(w, 404, "not_found", "not found") })
	return mux
}

type agentHandler func(w http.ResponseWriter, r *http.Request, target string, expires time.Time)

func (s *Server) agentAuth(next agentHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || s.Agents == nil {
			writeError(w, 401, "unauthorized", "a Vault identity token of a target agent is required")
			return
		}
		target, exp, err := s.Agents.Verify(r.Context(), token)
		if err != nil {
			slog.Info("target agent token refused", "remote", r.RemoteAddr, "err", err)
			writeError(w, 401, "unauthorized", "invalid identity token")
			return
		}
		next(w, r, target, exp)
	}
}

// agentTarget is what the configuration says about an agent's target. A
// target that is missing or not an agent target gets no jobs.
func (s *Server) agentTarget(id string) (agentapi.Target, bool) {
	t, ok := s.Config.Get().Target(id)
	if !ok || !t.Agent {
		return agentapi.Target{ID: id}, false
	}
	return agentapi.Target{ID: id, Configured: true, Type: t.Type, Namespace: t.Namespace, Dir: dirOf(t), Preview: t.Preview}, true
}

func dirOf(t config.Target) string {
	if t.Type == config.TypeCompose {
		return t.Dir
	}
	return ""
}

func (s *Server) agentAudit(ctx context.Context, action, target string, r *http.Request, details map[string]any) {
	details["remote"] = r.RemoteAddr
	if err := s.Store.Audit(ctx, "target-agent", action, target, details); err != nil {
		slog.Error("audit", "action", action, "err", err)
	}
}

func (s *Server) agentStream(w http.ResponseWriter, r *http.Request, target string, expires time.Time) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, 500, "internal", "streaming unsupported")
		return
	}
	q := r.URL.Query()
	run, host, version := q.Get("run"), q.Get("host"), q.Get("version")
	slots, err := strconv.Atoi(q.Get("slots"))
	if run == "" || host == "" || err != nil || slots < 1 || slots > 64 {
		writeError(w, 400, "bad_request", "run, host and slots (1 to 64) are required")
		return
	}
	// shortcut: only a missing version is refused; compare versions once an
	// incompatible agent release exists.
	if version == "" {
		writeError(w, 426, "upgrade_required", "update the target agent")
		return
	}
	ctx := r.Context()
	stream := randomHex()
	if err := s.Store.ConnectAgent(ctx, store.AgentRun{Target: target, Run: run, Host: host, Slots: slots, Version: version}, stream); err != nil {
		fail(w, err)
		return
	}
	s.agentAudit(ctx, "agent.connected", target, r, map[string]any{"run": run, "host": host, "version": version})
	// A new run on the same host means that agent restarted: its old jobs
	// will never finish.
	msg := fmt.Sprintf("the target agent restarted during the deployment (host %s), the target may be half deployed", host)
	if ids, err := s.Store.FailOldRuns(ctx, target, host, run, msg); err != nil {
		slog.Error("fail jobs of old agent runs", "target", target, "err", err)
	} else if len(ids) > 0 {
		slog.Warn("failed jobs of a restarted target agent", "target", target, "host", host, "deployments", ids)
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	send := func(event string, v any) error {
		b, _ := json.Marshal(v) // one line: JSON escapes line breaks
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b); err != nil {
			return err
		}
		flusher.Flush()
		return nil
	}

	wake, unsubscribe := s.Wakes.subscribe(target)
	defer unsubscribe()
	shutdown := s.Shutdown
	if shutdown == nil {
		shutdown = context.Background()
	}
	tokenEnd := time.NewTimer(time.Until(expires))
	defer tokenEnd.Stop()
	touch := time.NewTicker(10 * time.Second)
	defer touch.Stop()
	ping := time.NewTicker(agentapi.PingInterval)
	defer ping.Stop()

	var lastTarget agentapi.Target
	active := map[int64]bool{}
	// dispatch claims what the run may take, cancels jobs that ended on the
	// server's side and tells the agent which jobs still count.
	dispatch := func() error {
		t, configured := s.agentTarget(target)
		if t != lastTarget {
			if err := send(agentapi.EventTarget, t); err != nil {
				return err
			}
			lastTarget = t
		}
		for configured {
			j, err := s.Store.ClaimAgentJob(ctx, target, run, host, slots)
			if errors.Is(err, store.ErrNotFound) {
				break
			}
			if err != nil {
				return err
			}
			if err := send(agentapi.EventJob, agentapi.Job{ID: j.DeploymentID, Claim: j.Claim, Spec: specOf(j), Deadline: j.Deadline, MinVersion: j.MinVersion}); err != nil {
				return err
			}
			s.agentAudit(ctx, "agent.claimed", target, r, map[string]any{"deployment": j.DeploymentID, "run": run, "host": host})
		}
		ids, err := s.Store.RunJobs(ctx, target, run)
		if err != nil {
			return err
		}
		for id := range active {
			if !slices.Contains(ids, id) {
				if err := send(agentapi.EventCancel, agentapi.Cancel{ID: id}); err != nil {
					return err
				}
			}
		}
		clear(active)
		for _, id := range ids {
			active[id] = true
		}
		return send(agentapi.EventPing, agentapi.Ping{Jobs: ids})
	}

	if err := dispatch(); err != nil {
		slog.Warn("target agent stream", "target", target, "err", err)
		return
	}
	for {
		var err error
		select {
		case <-ctx.Done():
			return
		case <-shutdown.Done():
			return
		case <-tokenEnd.C:
			return // the agent reconnects with a fresh token
		case <-touch.C:
			var ok bool
			if ok, err = s.Store.TouchAgent(ctx, target, run, stream); err == nil && !ok {
				return // a newer stream of this run took over
			}
		case <-ping.C:
			err = dispatch()
		case <-wake:
			err = dispatch()
		}
		if err != nil {
			slog.Warn("target agent stream", "target", target, "err", err)
			return
		}
	}
}

func specOf(j *store.AgentJob) executor.Spec {
	var spec executor.Spec
	json.Unmarshal(j.Spec, &spec) // the worker wrote it from this type
	return spec
}

func (s *Server) agentReport(w http.ResponseWriter, r *http.Request, target string, _ time.Time) {
	var rep agentapi.Report
	if err := decodeLimited(r, &rep, agentapi.MaxReportBytes); err != nil {
		writeError(w, 400, "bad_request", err.Error())
		return
	}
	if _, err := s.Store.AgentRun(r.Context(), target, rep.Run); err != nil {
		writeError(w, 409, "unknown_run", "connect the stream before reporting")
		return
	}
	checks, _ := json.Marshal(rep.Checks)
	if err := s.Store.SaveAgentChecks(r.Context(), target, rep.Run, checks); err != nil {
		fail(w, err)
		return
	}
	slots := map[string][]byte{}
	for _, sl := range rep.State {
		slots[sl.Slot], _ = json.Marshal(sl)
	}
	if err := s.Store.SaveAgentState(r.Context(), target, slots); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// agentJob loads a job of the caller's target. A job of another target is
// "not found", so an agent learns nothing about other targets.
func (s *Server) agentJob(w http.ResponseWriter, r *http.Request, target string) (*store.AgentJob, bool) {
	id, ok := pathID(r, "id")
	if !ok {
		writeError(w, 404, "not_found", "not found")
		return nil, false
	}
	j, err := s.Store.AgentJob(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) || err == nil && j.Target != target {
		writeError(w, 404, "not_found", "not found")
		return nil, false
	}
	if err != nil {
		fail(w, err)
		return nil, false
	}
	return j, true
}

func gone(w http.ResponseWriter) {
	writeError(w, 410, "gone", "the job is done or belongs to another claim; stop it")
}

func (s *Server) agentAck(w http.ResponseWriter, r *http.Request, target string, _ time.Time) {
	j, ok := s.agentJob(w, r, target)
	if !ok {
		return
	}
	var a agentapi.Ack
	if err := decodeLimited(r, &a, 4096); err != nil {
		writeError(w, 400, "bad_request", err.Error())
		return
	}
	acked, err := s.Store.AckAgentJob(r.Context(), j.DeploymentID, a.Claim)
	if err != nil {
		fail(w, err)
		return
	}
	if !acked {
		gone(w)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) agentLog(w http.ResponseWriter, r *http.Request, target string, _ time.Time) {
	j, ok := s.agentJob(w, r, target)
	if !ok {
		return
	}
	offset, err := strconv.ParseInt(r.URL.Query().Get("offset"), 10, 64)
	if err != nil || offset < 0 {
		writeError(w, 400, "bad_request", "offset is required")
		return
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, agentapi.MaxChunkBytes+1))
	if err != nil || len(data) > agentapi.MaxChunkBytes {
		writeError(w, 413, "too_large", fmt.Sprintf("log chunks are limited to %d bytes", agentapi.MaxChunkBytes))
		return
	}
	held, err := s.Store.AppendAgentLog(r.Context(), j.DeploymentID, r.URL.Query().Get("claim"), offset, data, agentapi.MaxLogBytes)
	if err != nil {
		fail(w, err)
		return
	}
	if !held {
		gone(w)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) agentFinish(w http.ResponseWriter, r *http.Request, target string, _ time.Time) {
	j, ok := s.agentJob(w, r, target)
	if !ok {
		return
	}
	var f agentapi.Finish
	if err := decodeLimited(r, &f, 1<<16); err != nil {
		writeError(w, 400, "bad_request", err.Error())
		return
	}
	ctx := r.Context()
	err := s.Store.FinishAgentJob(ctx, j.DeploymentID, f.Claim, f.Succeeded, f.Message, f.Revision)
	result := "failed"
	if f.Succeeded {
		result = "success"
	}
	switch {
	case errors.Is(err, store.ErrLateFinish):
		s.Store.AppendDeploymentLog(ctx, j.DeploymentID, fmt.Sprintf("\n==> the target agent reported %s after the deployment had failed\n", result))
		s.agentAudit(ctx, "agent.late_finish", target, r, map[string]any{"deployment": j.DeploymentID, "result": result})
		gone(w)
	case errors.Is(err, store.ErrGone):
		gone(w)
	case err != nil:
		fail(w, err)
	default:
		s.agentAudit(ctx, "agent.finished", target, r, map[string]any{"deployment": j.DeploymentID, "result": result, "revision": f.Revision})
		w.WriteHeader(http.StatusNoContent)
	}
}

func decodeLimited(r *http.Request, v any, limit int64) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, limit))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

func randomHex() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// agentRow is one row of Admin > Agents: a target with an agent in the
// configuration, or an agent that connected for a target the configuration
// does not have (yet).
type agentRow struct {
	Target     string           `json:"target"`
	Configured bool             `json:"configured"`
	Type       string           `json:"type,omitempty"`
	Project    string           `json:"project,omitempty"`
	Agent      *agentView       `json:"agent"`
	Runs       []store.AgentRun `json:"runs"`
}

func (s *Server) agents(w http.ResponseWriter, r *http.Request) {
	snap, err := s.loadSnapshot(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	rows := []agentRow{}
	seen := map[string]bool{}
	for _, t := range snap.cfg.Targets {
		if !t.Agent {
			continue
		}
		seen[t.ID] = true
		rows = append(rows, agentRow{Target: t.ID, Configured: true, Type: t.Type, Project: t.Project,
			Agent: agentOf(snap.runs[t.ID]), Runs: runsOrEmpty(snap.runs[t.ID])})
	}
	for target, runs := range snap.runs {
		if !seen[target] {
			rows = append(rows, agentRow{Target: target, Agent: agentOf(runs), Runs: runs})
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Target < rows[j].Target })
	out := map[string]any{"agents": rows}
	if s.Core.VaultDown != nil {
		if msg := s.Core.VaultDown(); msg != "" {
			out["vaultError"] = msg
		}
	}
	writeJSON(w, 200, out)
}

func runsOrEmpty(r []store.AgentRun) []store.AgentRun {
	if r == nil {
		return []store.AgentRun{}
	}
	return r
}
