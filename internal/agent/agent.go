// Package agent is the target agent: it holds a stream to the server, runs
// the target's jobs in process with the executor and reports what is
// installed (docs/plans/target-agent.md, protocol in internal/agentapi).
//
// The agent trusts its installation, not the server: it checks every job
// against its own target id from Vault, its kind, namespace or directory and
// its registry list before it runs it.
package agent

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	mrand "math/rand/v2"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Mtze/simple-cd/internal/agentapi"
	"github.com/Mtze/simple-cd/internal/vault"
)

// Timing, variables so tests can shorten them.
var (
	streamIdle  = 3 * agentapi.PingInterval // no event for this long: the connection is dead
	finishRetry = 10 * time.Minute          // how long log and finish are retried
	retryWait   = time.Second               // first wait between retries
	logInterval = time.Second               // how often the log is sent while a job runs
	backoffMax  = 30 * time.Second
	tooOldWait  = 30 * time.Second
)

const (
	identityRole = "simple-cd-agent"
	chunkBytes   = 64 << 10
)

// Agent is one run of a target agent.
type Agent struct {
	cfg Config
	run string
	log *log.Logger

	mu       sync.Mutex
	targetID string
	token    string
	tokenExp time.Time
	target   *agentapi.Target
	jobs     map[int64]*running
	stopping bool
	releases map[string]string // namespace => release of the last job there
	preview  error             // result of the preview checks
	checked  bool              // preview holds a result

	wg        sync.WaitGroup
	reportNow chan struct{}
}

type running struct {
	cancel    context.CancelFunc // set once the job runs
	cancelled bool               // a cancel came before the job ran
}

// New returns an agent with a fresh run id.
func New(cfg Config) *Agent {
	b := make([]byte, 12)
	rand.Read(b)
	if cfg.Log == nil {
		cfg.Log = io.Discard
	}
	return &Agent{
		cfg: cfg, run: hex.EncodeToString(b),
		// One line per action on our own stdout, so a compromised server cannot erase what happened.
		log:       log.New(cfg.Log, "agent: ", log.LstdFlags|log.LUTC),
		jobs:      map[int64]*running{},
		releases:  map[string]string{},
		reportNow: make(chan struct{}, 1),
	}
}

// Run holds the stream until ctx ends, then stops taking jobs, lets the
// running ones finish within their deadlines and returns.
func (a *Agent) Run(ctx context.Context) error {
	a.log.Printf("starting %s agent version %s on host %s, run %s", a.cfg.kind(), a.cfg.Version, a.cfg.Host, a.run)
	reportCtx, stopReports := context.WithCancel(context.Background())
	reportsDone := make(chan struct{})
	go func() { a.reportLoop(reportCtx); close(reportsDone) }()

	failures := 0
	for ctx.Err() == nil {
		connected, err := a.stream(ctx)
		if ctx.Err() != nil {
			break
		}
		if connected {
			failures = 0
		}
		if err == nil {
			a.log.Printf("the server closed the stream, reconnecting")
			continue
		}
		failures++
		wait := backoff(failures)
		var se *statusError
		if errors.As(err, &se) && se.code == http.StatusUpgradeRequired {
			wait = tooOldWait
		}
		a.log.Printf("stream: %v; reconnecting in %s", err, wait.Round(time.Millisecond))
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
	}

	a.mu.Lock()
	a.stopping = true
	n := len(a.jobs)
	a.mu.Unlock()
	a.log.Printf("stopping: no new jobs, waiting for %d running", n)
	a.wg.Wait()
	stopReports()
	<-reportsDone
	a.log.Printf("stopped")
	return nil
}

func backoff(failures int) time.Duration {
	base := min(backoffMax, time.Second<<min(failures-1, 5))
	return max(time.Second, base/2+mrand.N(base/2+1))
}

type statusError struct {
	code int
	msg  string
}

func (e *statusError) Error() string { return e.msg }

// stream holds one stream. It reports whether events arrived and returns
// nil when the server closed the stream cleanly, which it does when the
// identity token expires.
func (a *Agent) stream(ctx context.Context) (bool, error) {
	tok, err := a.freshToken(ctx)
	if err != nil {
		return false, err
	}
	q := url.Values{"version": {a.cfg.Version}, "host": {a.cfg.Host}, "run": {a.run}, "slots": {strconv.Itoa(a.cfg.Slots)}}
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(sctx, http.MethodGet, a.cfg.Server+agentapi.Path+"/stream?"+q.Encode(), nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "text/event-stream")
	res, err := a.cfg.HTTP.Do(req)
	if err != nil {
		return false, err
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		a.dropToken()
		return false, &statusError{res.StatusCode, "the server refused the identity token (401)"}
	case http.StatusUpgradeRequired:
		return false, &statusError{res.StatusCode, "the server needs a newer target agent (426), update it"}
	default:
		return false, &statusError{res.StatusCode, "stream: " + res.Status}
	}
	a.log.Printf("connected to %s as target %s", a.cfg.Server, a.id())

	// A half-open connection looks like a quiet stream; pings every 15 s tell them apart.
	idle := time.AfterFunc(streamIdle, cancel)
	defer idle.Stop()
	got := false
	err = readEvents(res.Body, func(event string, data []byte) {
		idle.Reset(streamIdle)
		got = true
		a.handle(ctx, event, data)
	})
	switch {
	case ctx.Err() != nil:
		return got, ctx.Err()
	case sctx.Err() != nil:
		return got, fmt.Errorf("no event from the server for %s", streamIdle)
	case err != nil:
		return got, err
	case !got:
		return false, errors.New("the server closed the stream without an event")
	}
	return true, nil
}

// readEvents parses Server-Sent Events until the body ends.
func readEvents(r io.Reader, fn func(event string, data []byte)) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 16<<20) // a job carries its Compose file and values
	event, data := "", []byte(nil)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			if event != "" || data != nil {
				fn(or(event, "message"), data)
			}
			event, data = "", nil
		case strings.HasPrefix(line, ":"):
		case strings.HasPrefix(line, "event:"):
			event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			v := strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " ")
			if data != nil {
				data = append(data, '\n')
			}
			data = append(data, v...)
		}
	}
	return sc.Err()
}

func (a *Agent) handle(ctx context.Context, event string, data []byte) {
	switch event {
	case agentapi.EventTarget:
		var t agentapi.Target
		if err := json.Unmarshal(data, &t); err != nil {
			a.log.Printf("ignoring a target event: %v", err)
			return
		}
		a.mu.Lock()
		changed := a.target == nil || *a.target != t
		a.target = &t
		a.mu.Unlock()
		if changed {
			a.log.Printf("target %s: configured=%v type=%q namespace=%q dir=%q preview=%v", t.ID, t.Configured, t.Type, t.Namespace, t.Dir, t.Preview)
		}
		a.triggerReport()
	case agentapi.EventJob:
		a.onJob(ctx, data)
	case agentapi.EventCancel:
		var c agentapi.Cancel
		if err := json.Unmarshal(data, &c); err == nil {
			a.cancelJob(c.ID, "the server cancelled it")
		}
	case agentapi.EventPing:
		var p agentapi.Ping
		if err := json.Unmarshal(data, &p); err != nil {
			return
		}
		a.mu.Lock()
		var gone []int64
		for id, r := range a.jobs {
			if r.cancel != nil && !slices.Contains(p.Jobs, id) {
				gone = append(gone, id)
			}
		}
		a.mu.Unlock()
		for _, id := range gone {
			a.cancelJob(id, "the server no longer counts it as active")
		}
	}
}

// onJob reserves a slot and takes the job in the background. Decoding
// happens here, because a job this agent cannot read still needs an ack and
// a finish, so the deployment fails with a clear message instead of a
// timeout.
func (a *Agent) onJob(ctx context.Context, data []byte) {
	var head struct {
		ID    int64  `json:"id"`
		Claim string `json:"claim"`
	}
	if err := json.Unmarshal(data, &head); err != nil || head.ID == 0 || head.Claim == "" {
		a.log.Printf("ignoring a job event without id and claim (%v)", err)
		return
	}
	var j agentapi.Job
	refusal := ""
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&j); err != nil {
		j = agentapi.Job{ID: head.ID, Claim: head.Claim}
		refusal = "update the target agent: it cannot read this job (" + err.Error() + ")"
	}

	a.mu.Lock()
	switch {
	case a.stopping || ctx.Err() != nil || a.jobs[j.ID] != nil:
		a.mu.Unlock()
		return
	case len(a.jobs) >= a.cfg.Slots:
		a.mu.Unlock()
		// No ack: the server gives the claim to another run after the ack window.
		a.log.Printf("job %d: all %d slots are busy, not taking it", j.ID, a.cfg.Slots)
		return
	}
	r := &running{}
	a.jobs[j.ID] = r
	a.wg.Add(1)
	a.mu.Unlock()
	go a.take(ctx, j, r, refusal)
}

func (a *Agent) take(ctx context.Context, j agentapi.Job, r *running, refusal string) {
	defer a.wg.Done()
	defer func() {
		a.mu.Lock()
		delete(a.jobs, j.ID)
		a.mu.Unlock()
	}()
	code, err := a.postJSON(ctx, jobPath(j.ID, "ack"), agentapi.Ack{Claim: j.Claim})
	switch {
	case err != nil:
		a.log.Printf("job %d: ack failed: %v", j.ID, err)
		return
	case code == http.StatusGone:
		a.log.Printf("job %d: the claim is gone, dropping the job", j.ID)
		return
	case code/100 != 2:
		a.log.Printf("job %d: ack answered %d, dropping the job", j.ID, code)
		return
	}
	if refusal == "" {
		refusal = a.verify(j)
	}
	if refusal != "" {
		a.log.Printf("job %d refused: %s", j.ID, refusal)
		a.finish(j, false, refusal, 0, nil)
		return
	}
	a.execute(j, r)
}

func (a *Agent) cancelJob(id int64, reason string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	r := a.jobs[id]
	if r == nil {
		return
	}
	a.log.Printf("job %d: stopping, %s", id, reason)
	r.cancelled = true
	if r.cancel != nil {
		r.cancel()
	}
}

func (a *Agent) triggerReport() {
	select {
	case a.reportNow <- struct{}{}:
	default:
	}
}

var validID = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// freshToken fetches a new identity token and takes the target id from it.
func (a *Agent) freshToken(ctx context.Context) (string, error) {
	tok, err := a.cfg.Vault.IdentityToken(ctx, identityRole)
	if err != nil {
		var se *vault.StatusError
		if errors.As(err, &se) && (se.Code == http.StatusForbidden || se.Code == http.StatusUnauthorized) {
			a.cfg.Vault.Forget()
		}
		return "", err
	}
	claims, err := vault.Claims(tok)
	if err != nil {
		return "", fmt.Errorf("vault identity token: %w", err)
	}
	id, _ := claims[agentapi.TargetClaim].(string)
	if !validID.MatchString(id) {
		return "", fmt.Errorf("the Vault identity token has no valid target in %s (%q): the agent's Vault entity lacks the target metadata", agentapi.TargetClaim, id)
	}
	exp, _ := claims["exp"].(float64)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.targetID != "" && a.targetID != id {
		return "", fmt.Errorf("the Vault identity changed from target %s to %s; restart the agent", a.targetID, id)
	}
	a.targetID, a.token, a.tokenExp = id, tok, time.Unix(int64(exp), 0)
	return tok, nil
}

// bearer returns the cached identity token while it lives a while longer.
func (a *Agent) bearer(ctx context.Context) (string, error) {
	a.mu.Lock()
	tok, exp := a.token, a.tokenExp
	a.mu.Unlock()
	if tok != "" && time.Until(exp) > 2*time.Minute {
		return tok, nil
	}
	return a.freshToken(ctx)
}

func (a *Agent) dropToken() {
	a.mu.Lock()
	a.token = ""
	a.mu.Unlock()
	a.cfg.Vault.Forget()
}

func (a *Agent) id() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.targetID
}

func jobPath(id int64, action string) string {
	return fmt.Sprintf("/jobs/%d/%s", id, action)
}

// request sends one request to the server and returns its status. Only
// transport errors are errors.
func (a *Agent) request(ctx context.Context, path string, query url.Values, contentType string, body []byte) (int, error) {
	tok, err := a.bearer(ctx)
	if err != nil {
		return 0, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	u := a.cfg.Server + agentapi.Path + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", contentType)
	res, err := a.cfg.HTTP.Do(req)
	if err != nil {
		return 0, err
	}
	io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
	res.Body.Close()
	if res.StatusCode == http.StatusUnauthorized {
		a.dropToken()
	}
	return res.StatusCode, nil
}

func (a *Agent) postJSON(ctx context.Context, path string, v any) (int, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return 0, err
	}
	return a.request(ctx, path, nil, "application/json", b)
}

// retry calls f until the server gives a final answer: anything but a
// network error, 401 or 5xx. It gives up at until.
func retry(until time.Time, f func() (int, error)) (int, error) {
	wait := retryWait
	for {
		code, err := f()
		if err == nil && code < 500 && code != http.StatusUnauthorized {
			return code, nil
		}
		if err == nil {
			err = fmt.Errorf("server answered %d", code)
		}
		if time.Now().Add(wait).After(until) {
			return code, err
		}
		time.Sleep(wait)
		wait = min(2*wait, 30*time.Second)
	}
}
