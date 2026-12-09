package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Mtze/simple-cd/internal/agentapi"
	"github.com/Mtze/simple-cd/internal/executor"
	"github.com/Mtze/simple-cd/internal/repoconfig"
)

// verify checks a job against the installation and returns why the agent
// refuses it, or "".
func (a *Agent) verify(j agentapi.Job) string {
	s, own, kind := j.Spec, a.id(), a.cfg.kind()
	switch {
	case s.TargetID != own:
		return fmt.Sprintf("the job is for target %q, this target agent serves %q", s.TargetID, own)
	case s.Type != kind:
		return fmt.Sprintf("the job is a %s deployment, this target agent runs %s", s.Type, kind)
	case j.MinVersion != "" && older(a.cfg.Version, j.MinVersion):
		return fmt.Sprintf("update the target agent: the job needs version %s, this agent is %s", j.MinVersion, a.cfg.Version)
	}
	switch kind {
	case "helm":
		h := s.Helm
		if h == nil {
			return "the job has no helm section"
		}
		switch {
		case a.cfg.Previews && h.Preview && strings.HasPrefix(h.Namespace, "pr-"):
			if err := a.previewReady(context.Background()); err != nil {
				return "this target agent takes no preview jobs until its checks pass: " + err.Error()
			}
		case a.cfg.Previews:
			return fmt.Sprintf("namespace %q is not a preview namespace (pr-*); this target agent only deploys previews", h.Namespace)
		case h.Preview || h.Namespace != a.cfg.Namespace:
			return fmt.Sprintf("the job deploys to namespace %q, this target agent deploys to %q only", h.Namespace, a.cfg.Namespace)
		}
		if s.Kind == "deploy" && !chartAllowed(h.Chart, a.cfg.Registries) {
			return fmt.Sprintf("chart %s is not in the registries this target agent allows (%s)", h.Chart, strings.Join(a.cfg.Registries, ", "))
		}
	case "compose":
		if s.Compose == nil {
			return "the job has no compose section"
		}
		if filepath.Clean(s.Compose.Dir) != a.dir() {
			return fmt.Sprintf("the job deploys to directory %q, this target agent deploys to %q only", s.Compose.Dir, a.dir())
		}
	}
	return ""
}

// chartAllowed checks the chart repository, without tag or digest, against
// the agent's registries.
func chartAllowed(chart string, registries []string) bool {
	if !strings.HasPrefix(chart, "oci://") {
		return false
	}
	repo := repoconfig.ChartRef(chart)
	repo, _, _ = strings.Cut(repo, "@")
	if i := strings.LastIndex(repo, ":"); i > strings.LastIndex(repo, "/") {
		repo = repo[:i]
	}
	return repo != "" && repoconfig.AllowedBy(repo, registries)
}

// older reports whether version v is below min. A version that is not
// x.y.z (a development build) is never older.
func older(v, min string) bool {
	parse := func(s string) ([]int, bool) {
		s, _, _ = strings.Cut(strings.TrimPrefix(s, "v"), "-")
		var out []int
		for _, p := range strings.Split(s, ".") {
			n, err := strconv.Atoi(p)
			if err != nil {
				return nil, false
			}
			out = append(out, n)
		}
		return out, true
	}
	have, ok1 := parse(v)
	want, ok2 := parse(min)
	if !ok1 || !ok2 {
		return false
	}
	for i := 0; i < max(len(have), len(want)); i++ {
		h, w := at(have, i), at(want, i)
		if h != w {
			return h < w
		}
	}
	return false
}

func at(s []int, i int) int {
	if i < len(s) {
		return s[i]
	}
	return 0
}

func (a *Agent) dir() string {
	if a.cfg.Dir != "" {
		return filepath.Clean(a.cfg.Dir)
	}
	return "/opt/simple-cd/" + a.id()
}

// execute runs an acked and verified job and reports its result.
func (a *Agent) execute(j agentapi.Job, r *running) {
	ctx, cancel := context.WithCancel(context.Background())
	if !j.Deadline.IsZero() {
		ctx, cancel = context.WithDeadline(context.Background(), j.Deadline)
	}
	defer cancel()
	a.mu.Lock()
	r.cancel = cancel
	if r.cancelled {
		cancel()
	}
	a.mu.Unlock()

	spec := j.Spec
	if spec.Compose != nil {
		c := *spec.Compose
		c.Dir, c.Host = a.dir(), ""
		spec.Compose = &c
	}
	a.log.Printf("job %d taken: %s %s of deployment %d (%s %s)", j.ID, spec.Type, spec.Kind, spec.DeploymentID, spec.Repo, spec.SHA)

	l := &jobLog{}
	name := fmt.Sprintf("job-%d", j.ID)
	secrets, home := filepath.Join(a.cfg.SecretsDir, name), filepath.Join(a.cfg.Home, name)
	defer os.RemoveAll(secrets)
	defer os.RemoveAll(home)
	err := a.prepareHome(home)

	shipped := make(chan struct{})
	stop := make(chan struct{})
	go func() { a.shipLog(j, l, cancel, stop); close(shipped) }()

	if err == nil {
		err = executor.RunWith(ctx, spec, executor.Options{
			Vault: a.cfg.Vault, Layout: a.cfg.Layout, SecretsDir: secrets, Home: home, PlainHTTP: a.cfg.PlainHTTP,
			Agent: &executor.Agent{
				Namespace: a.cfg.OwnNamespace, ServiceAccount: serviceAccount,
				PreviewPodSecurity: a.cfg.PreviewPodSecurity,
				Registries:         a.cfg.Registries, ComposeAllow: a.cfg.ComposeAllow,
			},
		}, l)
	}
	revision := 0
	if err == nil && spec.Type == "helm" && spec.Helm != nil {
		a.mu.Lock()
		if spec.Kind == "deploy" {
			a.releases[spec.Helm.Namespace] = spec.Helm.Release
		} else {
			delete(a.releases, spec.Helm.Namespace)
		}
		a.mu.Unlock()
		if spec.Kind == "deploy" {
			if rel, herr := a.helmHistory(context.Background(), home, spec.Helm.Release, spec.Helm.Namespace); herr != nil {
				fmt.Fprintf(l, "==> Could not read the Helm revision: %v\n", herr)
			} else if rel != nil {
				revision = rel.Revision
			}
		}
	}
	msg := "done"
	if err != nil {
		msg = err.Error()
		fmt.Fprintf(l, "==> FAILED: %s\n", msg)
	} else {
		fmt.Fprintln(l, "==> Done")
	}
	close(stop)
	<-shipped
	a.finish(j, err == nil, msg, revision, l)
}

// prepareHome creates the job's HOME and links the registry logins into it.
func (a *Agent) prepareHome(home string) error {
	if err := os.MkdirAll(home, 0o700); err != nil {
		return fmt.Errorf("job home: %w", err)
	}
	if a.cfg.DockerConfig == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Join(home, ".docker"), 0o700); err != nil {
		return err
	}
	return os.Symlink(a.cfg.DockerConfig, filepath.Join(home, ".docker", "config.json"))
}

// shipLog sends the log about once a second while the job runs. A 410
// means the job is no longer ours, so it stops the job.
func (a *Agent) shipLog(j agentapi.Job, l *jobLog, cancel context.CancelFunc, stop <-chan struct{}) {
	t := time.NewTicker(logInterval)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
		}
		if code, _ := a.sendLog(j, l); code == http.StatusGone {
			a.log.Printf("job %d: the server answered 410 to the log, stopping the job", j.ID)
			cancel()
			return
		}
	}
}

// sendLog posts the unsent log in chunks. It returns the last status, 200
// when nothing was left.
func (a *Agent) sendLog(j agentapi.Job, l *jobLog) (int, error) {
	for {
		chunk, off := l.pending()
		if len(chunk) == 0 {
			return http.StatusOK, nil
		}
		q := url.Values{"offset": {strconv.Itoa(off)}, "claim": {j.Claim}}
		code, err := a.request(context.Background(), jobPath(j.ID, "log"), q, "application/octet-stream", chunk)
		if err != nil || code/100 != 2 {
			return code, err
		}
		l.sent(len(chunk))
	}
}

// finish flushes the log and reports the result, retrying for a while so a
// short outage of the server loses nothing.
func (a *Agent) finish(j agentapi.Job, ok bool, msg string, revision int, l *jobLog) {
	until := time.Now().Add(finishRetry)
	if l != nil {
		if code, err := retry(until, func() (int, error) { return a.sendLog(j, l) }); err != nil || code/100 != 2 {
			a.log.Printf("job %d: could not send the whole log (%d, %v)", j.ID, code, err)
		}
	}
	code, err := retry(until, func() (int, error) {
		return a.postJSON(context.Background(), jobPath(j.ID, "finish"),
			agentapi.Finish{Claim: j.Claim, Succeeded: ok, Message: msg, Revision: revision})
	})
	result := "failed"
	if ok {
		result = "succeeded"
	}
	switch {
	case err != nil:
		a.log.Printf("job %d %s, but the server did not take the result: %v", j.ID, result, err)
	case code == http.StatusGone:
		a.log.Printf("job %d %s after the server had already failed it", j.ID, result)
	case code/100 != 2:
		a.log.Printf("job %d %s, the server answered %d to finish", j.ID, result, code)
	default:
		a.log.Printf("job %d finished: %s: %s", j.ID, result, msg)
	}
	a.triggerReport()
}

// jobLog buffers a job's output in memory up to the server's limit.
type jobLog struct {
	mu    sync.Mutex
	buf   []byte
	acked int
	full  bool
}

const truncated = "\n==> The target agent dropped the rest of the log, it is over the limit\n"

func (l *jobLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	room := agentapi.MaxLogBytes - len(truncated) - len(l.buf)
	switch {
	case l.full:
	case len(p) <= room:
		l.buf = append(l.buf, p...)
	default:
		l.buf = append(append(l.buf, p[:max(room, 0)]...), truncated...)
		l.full = true
	}
	return len(p), nil
}

func (l *jobLog) pending() ([]byte, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	end := min(len(l.buf), l.acked+chunkBytes)
	return l.buf[l.acked:end:end], l.acked
}

func (l *jobLog) sent(n int) {
	l.mu.Lock()
	l.acked += n
	l.mu.Unlock()
}

func (l *jobLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return string(l.buf)
}

// helmHistory reads the newest revision of a release. Never helm status or
// get values: those print the values and the manifest.
func (a *Agent) helmHistory(ctx context.Context, home, release, ns string) (*agentapi.Release, error) {
	out, err := a.tool(ctx, home, "", "helm", "history", release, "--namespace", ns, "--max", "1", "-o", "json")
	if err != nil {
		return nil, err
	}
	var h []struct {
		Revision   int    `json:"revision"`
		Updated    string `json:"updated"`
		Status     string `json:"status"`
		Chart      string `json:"chart"`
		AppVersion string `json:"app_version"`
	}
	if err := json.Unmarshal(out, &h); err != nil {
		return nil, fmt.Errorf("parse helm history: %w", err)
	}
	if len(h) == 0 {
		return nil, nil
	}
	r := h[len(h)-1]
	return &agentapi.Release{Status: r.Status, Revision: r.Revision, Chart: r.Chart, AppVersion: r.AppVersion, Updated: r.Updated}, nil
}
