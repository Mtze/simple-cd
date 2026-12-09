package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Mtze/simple-cd/internal/config"
	"github.com/Mtze/simple-cd/internal/store"
)

// AgentJobName names jobs that a target agent runs. Push jobs keep JobName,
// so Switch routes State, Logs and Delete by the prefix.
func AgentJobName(deploymentID int64) string { return fmt.Sprintf("agent-%d", deploymentID) }

// Timeouts of agent jobs.
const (
	PickupTimeout = 5 * time.Minute  // a job nobody acked fails after this
	LostTimeout   = 5 * time.Minute  // an acked job whose run went quiet fails after this
	stateGap      = 30 * time.Second // State calls further apart than this restart both clocks
)

// Agent hands jobs to target agents through Postgres. The agents' streams
// claim them (internal/api); Agent only inserts, watches and fails them.
type Agent struct {
	Store  *store.Store
	Config *config.Holder

	mu       sync.Mutex
	lastCall time.Time
	resumed  time.Time
}

func (a *Agent) Start(ctx context.Context, j Job) error {
	spec, err := json.Marshal(j.Spec)
	if err != nil {
		return err
	}
	ok, err := a.Store.InsertAgentJob(ctx, j.Spec.DeploymentID, j.Spec.TargetID, spec, j.Timeout, "")
	if err != nil {
		return err
	}
	if !ok {
		return ErrExists
	}
	return nil
}

func agentID(name string) (int64, error) {
	s, ok := strings.CutPrefix(name, "agent-")
	if !ok {
		return 0, ErrNotFound
	}
	id, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, ErrNotFound
	}
	return id, nil
}

func (a *Agent) job(ctx context.Context, name string) (*store.AgentJob, error) {
	id, err := agentID(name)
	if err != nil {
		return nil, err
	}
	j, err := a.Store.AgentJob(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrNotFound
	}
	return j, err
}

// State fails jobs whose agent is gone. Both timeouts count from the later
// of the event and the end of a gap in State calls, so a new worker leader,
// a server rollout or a Postgres failover fails nothing. All times come from
// Postgres.
func (a *Agent) State(ctx context.Context, name string) (State, error) {
	j, err := a.job(ctx, name)
	if err != nil {
		return State{}, err
	}
	if j.Done {
		return State{Done: true, Succeeded: j.Succeeded, Message: j.Message}, nil
	}
	a.mu.Lock()
	if a.lastCall.IsZero() || j.Now.Sub(a.lastCall) > stateGap {
		a.resumed = j.Now
	}
	a.lastCall = j.Now
	resumed := a.resumed
	a.mu.Unlock()
	since := func(t time.Time) time.Duration {
		if resumed.After(t) {
			t = resumed
		}
		return j.Now.Sub(t)
	}

	msg := ""
	if _, ok := a.Config.Get().Target(j.Target); !ok {
		msg = "target removed from the configuration"
	} else if j.AckedAt == nil {
		if since(j.CreatedAt) > PickupTimeout {
			msg = "target agent did not pick up the deployment (" + a.lastSeen(ctx, j.Target) + ")"
		}
	} else if r, err := a.Store.AgentRun(ctx, j.Target, j.ClaimedBy); err == nil && since(r.LastSeen) > LostTimeout {
		msg = fmt.Sprintf("target agent lost (host %s, last seen %s)", r.Host, r.LastSeen.UTC().Format(time.RFC3339))
	} else if errors.Is(err, store.ErrNotFound) && since(*j.AckedAt) > LostTimeout {
		msg = "target agent lost (host " + j.ClaimedHost + ")"
	}
	if msg == "" {
		return State{}, nil
	}
	if ok, err := a.Store.FailAgentJob(ctx, j.DeploymentID, msg); err != nil {
		return State{}, err
	} else if !ok {
		return a.State(ctx, name) // the agent finished in the meantime
	}
	return State{Done: true, Message: msg}, nil
}

func (a *Agent) lastSeen(ctx context.Context, target string) string {
	last, _, ok, err := a.Store.AgentLastSeen(ctx, target)
	if err != nil || !ok {
		return "never seen"
	}
	return "last seen " + last.UTC().Format(time.RFC3339)
}

// Logs reads the agent's log. With follow it polls once per second until
// the job is done and the log has no gap left.
func (a *Agent) Logs(ctx context.Context, name string, follow bool) (io.ReadCloser, error) {
	j, err := a.job(ctx, name)
	if err != nil {
		return nil, err
	}
	id := j.DeploymentID
	if !follow {
		data, err := a.Store.AgentLog(ctx, id, 0)
		if err != nil {
			return nil, err
		}
		return io.NopCloser(strings.NewReader(string(data))), nil
	}
	pr, pw := io.Pipe()
	go func() {
		var off int64
		for {
			data, err := a.Store.AgentLog(ctx, id, off)
			if err != nil {
				pw.CloseWithError(err)
				return
			}
			if len(data) > 0 {
				if _, err := pw.Write(data); err != nil {
					return
				}
				off += int64(len(data))
			}
			j, err := a.Store.AgentJob(ctx, id)
			if err != nil {
				pw.CloseWithError(err)
				return
			}
			if j.Done && len(data) == 0 {
				pw.Close()
				return
			}
			select {
			case <-ctx.Done():
				pw.CloseWithError(ctx.Err())
				return
			case <-time.After(time.Second):
			}
		}
	}()
	return pr, nil
}

// Delete ends the job; the agent's stream sends it a cancel.
func (a *Agent) Delete(ctx context.Context, name string) error {
	id, err := agentID(name)
	if err != nil {
		return nil
	}
	_, err = a.Store.FailAgentJob(ctx, id, "cancelled")
	return err
}

// Switch routes jobs to target agents or to the push runner. Push is nil on
// a server that deploys through target agents only.
type Switch struct {
	Push  Runner
	Agent *Agent
}

var errNoPush = errors.New("this server deploys through target agents only (SIMPLECD_EXECUTOR_IMAGE is empty), so push targets cannot run")

func (s *Switch) pick(name string) (Runner, error) {
	if strings.HasPrefix(name, "agent-") {
		return s.Agent, nil
	}
	if s.Push == nil {
		return nil, errNoPush
	}
	return s.Push, nil
}

func (s *Switch) Start(ctx context.Context, j Job) error {
	r, err := s.pick(j.Name)
	if err != nil {
		return err
	}
	return r.Start(ctx, j)
}

func (s *Switch) State(ctx context.Context, name string) (State, error) {
	r, err := s.pick(name)
	if err != nil {
		return State{}, err
	}
	return r.State(ctx, name)
}

func (s *Switch) Logs(ctx context.Context, name string, follow bool) (io.ReadCloser, error) {
	r, err := s.pick(name)
	if err != nil {
		return nil, err
	}
	return r.Logs(ctx, name, follow)
}

func (s *Switch) Delete(ctx context.Context, name string) error {
	r, err := s.pick(name)
	if err != nil {
		return err
	}
	return r.Delete(ctx, name)
}
