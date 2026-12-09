package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// EventAgent wakes the streams of Target: a job was added or ended.
const EventAgent = "agent"

// AgentJob is a deployment that a target agent runs. Now is Postgres' clock
// at the time of the read; every timeout compares against it.
type AgentJob struct {
	DeploymentID int64           `db:"deployment_id"`
	Target       string          `db:"target"`
	Spec         json.RawMessage `db:"spec"`
	Deadline     time.Time       `db:"deadline"`
	MinVersion   string          `db:"min_agent_version"`
	CreatedAt    time.Time       `db:"created_at"`
	ClaimedBy    string          `db:"claimed_by"`
	ClaimedHost  string          `db:"claimed_host"`
	Claim        string          `db:"claim"`
	ClaimedAt    *time.Time      `db:"claimed_at"`
	AckedAt      *time.Time      `db:"acked_at"`
	Done         bool            `db:"done"`
	FinishedBy   string          `db:"finished_by"`
	Succeeded    bool            `db:"succeeded"`
	Message      string          `db:"message"`
	Revision     int             `db:"revision"`
	Now          time.Time       `db:"now"`
}

const agentJobCols = `deployment_id, target, spec, deadline, min_agent_version, created_at, claimed_by, claimed_host,
	claim, claimed_at, acked_at, done, finished_by, succeeded, message, revision, now() AS now`

// ackWindow is agentapi.AckWindow; store does not import agentapi.
const ackWindow = "15 seconds"

// InsertAgentJob adds a job for a target agent. It returns false when the
// job exists already, for example after a worker restart.
func (s *Store) InsertAgentJob(ctx context.Context, id int64, target string, spec []byte, timeout time.Duration, minVersion string) (bool, error) {
	tag, err := s.db.Exec(ctx, `INSERT INTO agent_jobs (deployment_id, target, spec, deadline, min_agent_version)
		VALUES ($1, $2, $3, now() + $4 * interval '1 second', $5) ON CONFLICT DO NOTHING`,
		id, target, spec, int64(timeout.Seconds()), minVersion)
	if err != nil {
		return false, err
	}
	s.notify(ctx, Event{Kind: EventAgent, Target: target})
	return tag.RowsAffected() == 1, nil
}

func (s *Store) AgentJob(ctx context.Context, id int64) (*AgentJob, error) {
	rows, err := s.db.Query(ctx, `SELECT `+agentJobCols+` FROM agent_jobs WHERE deployment_id = $1`, id)
	if err != nil {
		return nil, err
	}
	j, err := pgx.CollectExactlyOneRow(rows, pgx.RowToAddrOfStructByName[AgentJob])
	return j, notFound(err)
}

// ClaimAgentJob gives the run the oldest job of its target that nobody
// holds: unclaimed, or claimed but not acked within the ack window. The run
// gets at most slots jobs at once. ErrNotFound means there is nothing to do.
func (s *Store) ClaimAgentJob(ctx context.Context, target, run, host string, slots int) (*AgentJob, error) {
	claim := randomID()
	rows, err := s.db.Query(ctx, `
		WITH busy AS (
			SELECT count(*) AS n FROM agent_jobs
			WHERE target = $1 AND claimed_by = $2 AND NOT done
			  AND (acked_at IS NOT NULL OR claimed_at > now() - interval '`+ackWindow+`')
		), pick AS (
			SELECT deployment_id AS pick_id FROM agent_jobs
			WHERE target = $1 AND NOT done AND acked_at IS NULL
			  AND (claimed_at IS NULL OR claimed_at <= now() - interval '`+ackWindow+`')
			  AND (SELECT n FROM busy) < $4
			ORDER BY created_at LIMIT 1 FOR UPDATE SKIP LOCKED
		)
		UPDATE agent_jobs j SET claimed_by = $2, claimed_host = $3, claim = $5, claimed_at = now()
		FROM pick WHERE j.deployment_id = pick.pick_id
		RETURNING `+agentJobCols, target, run, host, slots, claim)
	if err != nil {
		return nil, err
	}
	j, err := pgx.CollectExactlyOneRow(rows, pgx.RowToAddrOfStructByName[AgentJob])
	return j, notFound(err)
}

// AckAgentJob takes a claimed job. Ack and a re-claim cannot both win: a
// claim older than the ack window is lost unless it was acked before.
func (s *Store) AckAgentJob(ctx context.Context, id int64, claim string) (bool, error) {
	tag, err := s.db.Exec(ctx, `UPDATE agent_jobs SET acked_at = coalesce(acked_at, now())
		WHERE deployment_id = $1 AND claim = $2 AND NOT done
		  AND (acked_at IS NOT NULL OR claimed_at > now() - interval '`+ackWindow+`')`, id, claim)
	return tag.RowsAffected() == 1, err
}

// RunJobs lists the jobs the server counts as active for a run: acked, or
// claimed within the ack window.
func (s *Store) RunJobs(ctx context.Context, target, run string) ([]int64, error) {
	rows, err := s.db.Query(ctx, `SELECT deployment_id FROM agent_jobs
		WHERE target = $1 AND claimed_by = $2 AND NOT done
		  AND (acked_at IS NOT NULL OR claimed_at > now() - interval '`+ackWindow+`')
		ORDER BY deployment_id`, target, run)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if ids == nil {
		ids = []int64{}
	}
	return ids, err
}

// AppendAgentLog stores a log chunk of a running job. It returns false when
// the claim no longer holds the job. A chunk past the log limit is dropped.
func (s *Store) AppendAgentLog(ctx context.Context, id int64, claim string, offset int64, data []byte, limit int64) (bool, error) {
	var ok bool
	err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM agent_jobs WHERE deployment_id = $1 AND claim = $2 AND NOT done)`, id, claim).Scan(&ok)
	if err != nil || !ok {
		return false, err
	}
	if offset < 0 || offset+int64(len(data)) > limit {
		return true, nil
	}
	_, err = s.db.Exec(ctx, `INSERT INTO agent_log (deployment_id, "offset", data) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, id, offset, data)
	return true, err
}

// AgentLog returns the log from offset on, as far as it is contiguous.
func (s *Store) AgentLog(ctx context.Context, id, offset int64) ([]byte, error) {
	rows, err := s.db.Query(ctx, `SELECT "offset", data FROM agent_log WHERE deployment_id = $1 AND "offset" + length(data) > $2 ORDER BY "offset"`, id, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []byte
	next := offset
	for rows.Next() {
		var off int64
		var data []byte
		if err := rows.Scan(&off, &data); err != nil {
			return nil, err
		}
		if off > next {
			break // a chunk is missing, wait for its retry
		}
		out = append(out, data[next-off:]...)
		next = off + int64(len(data))
	}
	return out, rows.Err()
}

// Finish results.
var (
	ErrGone        = errors.New("the job is done or held by another claim")
	ErrLateFinish  = errors.New("the server failed the job before the agent finished it")
	errUnreachable = errors.New("unreachable")
)

// FinishAgentJob records the agent's result. A repeated finish of the same
// claim succeeds; a finish after the server failed the job is ErrLateFinish.
func (s *Store) FinishAgentJob(ctx context.Context, id int64, claim string, succeeded bool, message string, revision int) error {
	tag, err := s.db.Exec(ctx, `UPDATE agent_jobs SET done = true, finished_by = 'agent', succeeded = $3, message = $4,
		revision = $5, finished_at = now() WHERE deployment_id = $1 AND claim = $2 AND NOT done`, id, claim, succeeded, message, revision)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 1 {
		_, err := s.db.Exec(ctx, `UPDATE deployments SET revision = $2 WHERE id = $1`, id, revision)
		return err
	}
	j, err := s.AgentJob(ctx, id)
	switch {
	case err != nil:
		return err
	case j.Claim != claim:
		return ErrGone
	case j.FinishedBy == "agent":
		return nil
	case j.FinishedBy == "server":
		return ErrLateFinish
	}
	return errUnreachable
}

// FailAgentJob ends a job from the server's side. It races cleanly with the
// agent's finish: only one of them updates the row.
func (s *Store) FailAgentJob(ctx context.Context, id int64, message string) (bool, error) {
	var target string
	err := s.db.QueryRow(ctx, `UPDATE agent_jobs SET done = true, finished_by = 'server', succeeded = false, message = $2,
		finished_at = now() WHERE deployment_id = $1 AND NOT done RETURNING target`, id, message).Scan(&target)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	s.notify(ctx, Event{Kind: EventAgent, Target: target})
	return true, nil
}

// FailOldRuns fails the acked jobs of other runs on the same host: that
// agent restarted, so its jobs will never finish.
func (s *Store) FailOldRuns(ctx context.Context, target, host, run, message string) ([]int64, error) {
	rows, err := s.db.Query(ctx, `UPDATE agent_jobs SET done = true, finished_by = 'server', succeeded = false, message = $4,
		finished_at = now() WHERE target = $1 AND claimed_host = $2 AND claimed_by <> $3 AND acked_at IS NOT NULL AND NOT done
		RETURNING deployment_id`, target, host, run, message)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

// AppendDeploymentLog adds text to a finished deployment's log, for example
// a late result of a target agent.
func (s *Store) AppendDeploymentLog(ctx context.Context, id int64, text string) error {
	_, err := s.db.Exec(ctx, `UPDATE deployments SET log = coalesce(log, '') || $2 WHERE id = $1`, id, text)
	return err
}

// AgentRun is one agent process.
type AgentRun struct {
	Target      string          `db:"target" json:"target"`
	Run         string          `db:"run" json:"run"`
	Host        string          `db:"host" json:"host"`
	Slots       int             `db:"slots" json:"slots"`
	Version     string          `db:"version" json:"version"`
	Checks      json.RawMessage `db:"checks" json:"checks"`
	ConnectedAt time.Time       `db:"connected_at" json:"connectedAt"`
	LastSeen    time.Time       `db:"last_seen" json:"lastSeen"`
	Now         time.Time       `db:"now" json:"-"`
}

const agentRunCols = `target, run, host, slots, version, checks, connected_at, last_seen, now() AS now`

// ConnectAgent records a new stream of a run. A newer stream of the same run
// replaces the older one, which notices at its next TouchAgent.
func (s *Store) ConnectAgent(ctx context.Context, r AgentRun, stream string) error {
	_, err := s.db.Exec(ctx, `INSERT INTO agent_status (target, run, host, slots, version, stream)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (target, run) DO UPDATE SET host = $3, slots = $4, version = $5, stream = $6, last_seen = now()`,
		r.Target, r.Run, r.Host, r.Slots, r.Version, stream)
	return err
}

// TouchAgent marks the run as seen. It returns false when another stream
// took over the run.
func (s *Store) TouchAgent(ctx context.Context, target, run, stream string) (bool, error) {
	tag, err := s.db.Exec(ctx, `UPDATE agent_status SET last_seen = now() WHERE target = $1 AND run = $2 AND stream = $3`, target, run, stream)
	return tag.RowsAffected() == 1, err
}

// AgentRuns lists the runs of a target, or of every target with target "".
func (s *Store) AgentRuns(ctx context.Context, target string) ([]AgentRun, error) {
	rows, err := s.db.Query(ctx, `SELECT `+agentRunCols+` FROM agent_status WHERE $1 = '' OR target = $1 ORDER BY target, last_seen DESC`, target)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByName[AgentRun])
}

// AgentRun returns one run.
func (s *Store) AgentRun(ctx context.Context, target, run string) (*AgentRun, error) {
	rows, err := s.db.Query(ctx, `SELECT `+agentRunCols+` FROM agent_status WHERE target = $1 AND run = $2`, target, run)
	if err != nil {
		return nil, err
	}
	r, err := pgx.CollectExactlyOneRow(rows, pgx.RowToAddrOfStructByName[AgentRun])
	return r, notFound(err)
}

// AgentLastSeen returns when any run of the target was last seen, and
// Postgres' clock. ok is false when no run was ever seen.
func (s *Store) AgentLastSeen(ctx context.Context, target string) (last, now time.Time, ok bool, err error) {
	var seen *time.Time
	err = s.db.QueryRow(ctx, `SELECT max(last_seen), now() FROM agent_status WHERE target = $1`, target).Scan(&seen, &now)
	if err != nil || seen == nil {
		return time.Time{}, now, false, err
	}
	return *seen, now, true, nil
}

// SaveAgentChecks stores the capability checks of a run.
func (s *Store) SaveAgentChecks(ctx context.Context, target, run string, checks json.RawMessage) error {
	_, err := s.db.Exec(ctx, `UPDATE agent_status SET checks = $3, last_seen = now() WHERE target = $1 AND run = $2`, target, run, checks)
	return err
}

// TargetSlotState is the last install report of one slot.
type TargetSlotState struct {
	Target     string          `db:"target" json:"-"`
	Slot       string          `db:"slot" json:"slot"`
	Report     json.RawMessage `db:"report" json:"report"`
	ReportedAt time.Time       `db:"reported_at" json:"reportedAt"`
}

// SaveAgentState replaces the install state of a target: slots missing from
// the report are gone, for example a deleted preview namespace.
func (s *Store) SaveAgentState(ctx context.Context, target string, slots map[string][]byte) error {
	return s.WithTx(ctx, func(tx *Store) error {
		keep := make([]string, 0, len(slots))
		for slot, report := range slots {
			keep = append(keep, slot)
			if _, err := tx.db.Exec(ctx, `INSERT INTO agent_target_state (target, slot, report) VALUES ($1, $2, $3)
				ON CONFLICT (target, slot) DO UPDATE SET report = $3, reported_at = now()`, target, slot, report); err != nil {
				return err
			}
		}
		_, err := tx.db.Exec(ctx, `DELETE FROM agent_target_state WHERE target = $1 AND NOT (slot = ANY($2))`, target, keep)
		return err
	})
}

// AgentState returns the install state of a target, or of all with "".
func (s *Store) AgentState(ctx context.Context, target string) ([]TargetSlotState, error) {
	rows, err := s.db.Query(ctx, `SELECT target, slot, report, reported_at FROM agent_target_state WHERE $1 = '' OR target = $1 ORDER BY target, slot`, target)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByName[TargetSlotState])
}

// DeleteOldAgentData removes runs not seen for a week and the jobs and logs
// of deployments that ended more than a day ago; the worker has copied
// their log into the deployment by then.
func (s *Store) DeleteOldAgentData(ctx context.Context) error {
	if _, err := s.db.Exec(ctx, `DELETE FROM agent_status WHERE last_seen < now() - interval '7 days'`); err != nil {
		return err
	}
	_, err := s.db.Exec(ctx, `DELETE FROM agent_jobs WHERE done AND finished_at < now() - interval '1 day'`)
	return err
}

func randomID() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}
