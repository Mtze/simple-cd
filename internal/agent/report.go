package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Mtze/simple-cd/internal/agentapi"
	"github.com/Mtze/simple-cd/internal/executor"
	"github.com/Mtze/simple-cd/internal/vault"
)

// reportLoop sends the report after each target event, after each job and
// at least every minute.
func (a *Agent) reportLoop(ctx context.Context) {
	t := time.NewTicker(agentapi.ReportInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-a.reportNow:
		case <-t.C:
		}
		a.mu.Lock()
		ready := a.target != nil
		a.mu.Unlock()
		if ready {
			a.sendReport(ctx)
		}
	}
}

func (a *Agent) sendReport(ctx context.Context) {
	r := agentapi.Report{Run: a.run, Checks: a.checks(ctx), State: a.state(ctx)}
	b, _ := json.Marshal(r)
	for len(b) > agentapi.MaxReportBytes && len(r.State) > 0 {
		r.State = r.State[:len(r.State)-1]
		b, _ = json.Marshal(r)
	}
	code, err := a.request(ctx, "/report", nil, "application/json", b)
	if err == nil && code/100 != 2 {
		err = fmt.Errorf("server answered %d", code)
	}
	if err != nil && ctx.Err() == nil {
		a.log.Printf("report: %v", err)
	}
}

// checks tests what the agent needs, without reading any secret.
func (a *Agent) checks(ctx context.Context) []agentapi.Check {
	var cs []agentapi.Check
	add := func(name string, err error, detail string) {
		c := agentapi.Check{Name: name, OK: err == nil, Detail: detail}
		if err != nil {
			c.Detail = err.Error()
		}
		cs = append(cs, c)
	}
	id := a.id()

	secret := vault.DataPath(a.cfg.Layout.Target(id))
	caps, err := a.cfg.Vault.Capabilities(ctx, secret)
	if err == nil && !slices.Contains(caps, "read") && !slices.Contains(caps, "root") {
		err = fmt.Errorf("no read capability on %s (%s)", secret, strings.Join(caps, ", "))
	}
	add("vault: read the target secret", err, secret)

	detail := "no freeze"
	err = nil
	for _, p := range []string{a.cfg.Layout.GlobalFreeze(), a.cfg.Layout.TargetFreeze(id)} {
		frozen, _, ferr := a.cfg.Vault.Exists(ctx, p)
		if ferr != nil {
			err = ferr
			break
		}
		if frozen {
			detail = "deployments are frozen by " + p
		}
	}
	add("vault: read the freeze switches", err, detail)
	add("configuration", a.configMismatch(), "the server's configuration matches this installation")

	if a.cfg.kind() == "helm" {
		out, err := a.tool(ctx, "", "", "helm", "version", "--short")
		add("helm version", err, strings.TrimSpace(string(out)))
		if a.cfg.Previews {
			add("kubernetes: create and delete preview namespaces", a.canI(ctx, "", []string{"create", "delete"}, []string{"namespaces"}), "")
			pc := a.previewChecks(ctx)
			cs = append(cs, pc...)
		} else {
			ns := a.cfg.Namespace
			add("kubernetes: rights in namespace "+ns, a.canI(ctx, ns, []string{"create", "update", "delete"},
				[]string{"deployments.apps", "services", "secrets", "configmaps"}), "create, update and delete")
			out, err := a.tool(ctx, "", "", "kubectl", "get", "namespace", ns, "-o", `jsonpath={.metadata.labels.pod-security\.kubernetes\.io/enforce}`)
			level := strings.TrimSpace(string(out))
			if err == nil && level == "" {
				err = fmt.Errorf("namespace %s enforces no Pod Security level", ns)
			}
			add("kubernetes: pod security of namespace "+ns, err, "enforce="+level)
		}
	} else {
		out, err := a.tool(ctx, "", "", "docker", "version", "--format", "{{.Server.Version}}")
		add("docker version", err, strings.TrimSpace(string(out)))
		out, err = a.tool(ctx, "", "", "docker", "compose", "version", "--short")
		add("docker compose version", err, strings.TrimSpace(string(out)))
		add("directory writable", writable(a.dir()), a.dir())
	}
	return cs
}

// configMismatch compares the server's view of the target with the installation.
func (a *Agent) configMismatch() error {
	a.mu.Lock()
	t := a.target
	a.mu.Unlock()
	switch {
	case t == nil || !t.Configured:
		return errors.New("the target is not in the server's configuration yet")
	case t.Type != a.cfg.kind():
		return fmt.Errorf("the configuration says %s, this target agent runs %s", t.Type, a.cfg.kind())
	case t.Type == "helm" && t.Preview != a.cfg.Previews:
		return fmt.Errorf("the configuration says preview=%v, this target agent has previews=%v", t.Preview, a.cfg.Previews)
	case t.Type == "helm" && !t.Preview && t.Namespace != a.cfg.Namespace:
		return fmt.Errorf("the configuration names namespace %q, this target agent deploys to %q", t.Namespace, a.cfg.Namespace)
	case t.Type == "compose" && t.Dir != "" && filepath.Clean(t.Dir) != a.dir():
		return fmt.Errorf("the configuration names directory %q, this target agent deploys to %q", t.Dir, a.dir())
	}
	return nil
}

func (a *Agent) canI(ctx context.Context, ns string, verbs, resources []string) error {
	var missing []string
	for _, res := range resources {
		for _, verb := range verbs {
			args := []string{"auth", "can-i", verb, res}
			if ns != "" {
				args = append(args, "--namespace", ns)
			}
			out, _ := a.tool(ctx, "", "", "kubectl", args...)
			if strings.TrimSpace(string(out)) != "yes" {
				missing = append(missing, verb+" "+res)
			}
		}
	}
	if len(missing) > 0 {
		return errors.New("missing: " + strings.Join(missing, ", "))
	}
	return nil
}

// previewChecks proves the cluster can hold a preview agent to its own
// namespaces: the admission policy needs Kubernetes 1.30, and a RoleBinding
// in the agent's own namespace must be refused. The result gates preview jobs.
func (a *Agent) previewChecks(ctx context.Context) []agentapi.Check {
	var cs []agentapi.Check
	var errs []error
	add := func(name string, err error, detail string) {
		c := agentapi.Check{Name: name, OK: err == nil, Detail: detail}
		if err != nil {
			c.Detail = err.Error()
			errs = append(errs, err)
		}
		cs = append(cs, c)
	}

	out, err := a.tool(ctx, "", "", "kubectl", "version", "-o", "json")
	var v struct {
		ServerVersion struct {
			Major, Minor, GitVersion string
		} `json:"serverVersion"`
	}
	if err == nil {
		err = json.Unmarshal(out, &v)
	}
	if err == nil {
		major, _ := strconv.Atoi(strings.TrimRight(v.ServerVersion.Major, "+"))
		minor, _ := strconv.Atoi(strings.TrimRight(v.ServerVersion.Minor, "+"))
		if major < 1 || major == 1 && minor < 30 {
			err = fmt.Errorf("kubernetes %s is older than 1.30, which the admission policy needs", v.ServerVersion.GitVersion)
		}
	}
	add("kubernetes 1.30 or newer", err, v.ServerVersion.GitVersion)

	ns := a.cfg.OwnNamespace
	_, err = a.tool(ctx, "", "", "kubectl", "create", "rolebinding", "simple-cd-agent-probe", "--clusterrole=admin",
		"--serviceaccount="+ns+":"+serviceAccount, "--namespace", ns, "--dry-run=server", "-o", "name")
	switch {
	case err == nil:
		err = fmt.Errorf("a role binding in %s was allowed: the admission policy is missing, so a preview chart could act outside its namespace", ns)
	case strings.Contains(err.Error(), "ValidatingAdmissionPolicy"):
		err = nil
	default:
		err = fmt.Errorf("the probe role binding failed for another reason than the admission policy: %w", err)
	}
	add("kubernetes: admission policy holds the agent to its preview namespaces", err, "a dry-run role binding in "+ns+" was refused")

	a.mu.Lock()
	a.preview, a.checked = errors.Join(errs...), true
	a.mu.Unlock()
	return cs
}

func (a *Agent) previewReady(ctx context.Context) error {
	a.mu.Lock()
	err, checked := a.preview, a.checked
	a.mu.Unlock()
	if !checked {
		a.previewChecks(ctx)
		return a.previewReady(ctx)
	}
	return err
}

func writable(dir string) error {
	f, err := os.CreateTemp(dir, ".simple-cd-agent-check-*")
	if err != nil {
		return err
	}
	f.Close()
	return os.Remove(f.Name())
}

// state reads what is installed. Only allowlisted fields leave the target:
// every command selects them itself, so values, environment variables,
// labels and annotations never reach this process's parsers.
func (a *Agent) state(ctx context.Context) []agentapi.Slot {
	switch {
	case a.cfg.kind() == "compose":
		return a.composeState(ctx)
	case !a.cfg.Previews:
		return []agentapi.Slot{a.helmSlot(ctx, "", a.cfg.Namespace)}
	}
	out, err := a.tool(ctx, "", "", "kubectl", "get", "namespaces", "-l", "cd/managed=true,cd/target="+a.id(),
		"-o", `jsonpath={range .items[*]}{.metadata.name}{"\t"}{.metadata.labels.cd/pr}{"\n"}{end}`)
	if err != nil {
		return []agentapi.Slot{{Error: err.Error()}}
	}
	var slots []agentapi.Slot
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		ns, pr, _ := strings.Cut(line, "\t")
		if !strings.HasPrefix(ns, "pr-") {
			continue
		}
		slots = append(slots, a.helmSlot(ctx, or(pr, strings.TrimPrefix(ns, "pr-")), ns))
	}
	return slots
}

func (a *Agent) helmSlot(ctx context.Context, slot, ns string) agentapi.Slot {
	s := agentapi.Slot{Slot: slot}
	a.mu.Lock()
	release := a.releases[ns]
	a.mu.Unlock()
	if release == "" {
		out, err := a.tool(ctx, "", "", "helm", "list", "--namespace", ns, "-o", "json")
		if err != nil {
			s.Error = err.Error()
			return s
		}
		var l []struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(out, &l); err != nil {
			s.Error = "parse helm list: " + err.Error()
			return s
		}
		if len(l) > 0 {
			release = l[0].Name
		}
	}
	if release != "" {
		rel, err := a.helmHistory(ctx, "", release, ns)
		if err != nil {
			s.Error = err.Error()
			return s
		}
		s.Release = rel
	}
	out, err := a.tool(ctx, "", "", "kubectl", "get", "deployments,statefulsets,daemonsets", "--namespace", ns, "-o",
		`jsonpath={range .items[*]}{.kind}{"\t"}{.metadata.name}{"\t"}{.spec.replicas}{"\t"}{.status.readyReplicas}{"\t"}{.status.desiredNumberScheduled}{"\t"}{.status.numberReady}{"\t"}{.spec.template.spec.containers[*].image}{"\n"}{end}`)
	if err != nil {
		s.Error = err.Error()
		return s
	}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.Split(line, "\t")
		if len(f) != 7 {
			continue
		}
		w := agentapi.Workload{Kind: f[0], Name: f[1], Desired: atoi(f[2]), Ready: atoi(f[3]), Images: strings.Fields(f[6])}
		if f[0] == "DaemonSet" {
			w.Desired, w.Ready = atoi(f[4]), atoi(f[5])
		}
		s.Workloads = append(s.Workloads, w)
	}
	return s
}

// composeState reads the services from the model the agent checked and
// ran, and their containers from docker compose ps. The model holds values
// from .env, so only the image of each service is taken from it.
func (a *Agent) composeState(ctx context.Context) []agentapi.Slot {
	dir := a.dir()
	data, err := os.ReadFile(filepath.Join(dir, ".cd.resolved.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	s := agentapi.Slot{}
	var m struct {
		Services map[string]struct {
			Image  string `json:"image"`
			Scale  *int   `json:"scale"`
			Deploy *struct {
				Replicas *int `json:"replicas"`
			} `json:"deploy"`
		} `json:"services"`
	}
	if err == nil {
		err = json.Unmarshal(data, &m)
	}
	if err != nil {
		// A JSON error could quote a value from .env, so it stays out of the report.
		s.Error = "cannot read the deployed Compose model .cd.resolved.json"
		return []agentapi.Slot{s}
	}
	out, err := a.tool(ctx, "", dir, "docker", "compose", "-f", ".cd.resolved.json", "--env-file", "/dev/null", "ps", "--all", "--format", "json")
	if err != nil {
		s.Error = err.Error()
	}
	type container struct{ Service, State, Health string }
	byService := map[string][]container{}
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		// Older Compose prints one array, newer one object per line.
		var one container
		var many []container
		raw := json.RawMessage{}
		if err := dec.Decode(&raw); err != nil {
			break
		}
		if json.Unmarshal(raw, &many) != nil {
			many = nil
			if json.Unmarshal(raw, &one) == nil {
				many = []container{one}
			}
		}
		for _, c := range many {
			byService[c.Service] = append(byService[c.Service], c)
		}
	}
	names := make([]string, 0, len(m.Services))
	for n := range m.Services {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		svc := m.Services[n]
		w := agentapi.Workload{Kind: "service", Name: n, Desired: 1, Images: []string{svc.Image}}
		switch {
		case svc.Deploy != nil && svc.Deploy.Replicas != nil:
			w.Desired = *svc.Deploy.Replicas
		case svc.Scale != nil:
			w.Desired = *svc.Scale
		}
		for i, c := range byService[n] {
			if i == 0 {
				w.State, w.Health = c.State, c.Health
			}
			if c.State == "running" && (c.Health == "" || c.Health == "healthy") {
				w.Ready++
			}
		}
		s.Workloads = append(s.Workloads, w)
	}
	return []agentapi.Slot{s}
}

func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

// tool runs a command of the report with the same small environment the
// executor gives deployment tools, so no setting or token reaches it. An
// error carries the first line of stderr.
func (a *Agent) tool(ctx context.Context, home, dir, name string, args ...string) ([]byte, error) {
	if home == "" {
		home = filepath.Join(a.cfg.Home, "agent")
		os.MkdirAll(home, 0o700)
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = executor.BaseEnv(home)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		line, _, _ := strings.Cut(strings.TrimSpace(stderr.String()), "\n")
		if len(line) > 300 {
			line = line[:300]
		}
		return stdout.Bytes(), fmt.Errorf("%s %s: %v: %s", name, args[0], err, line)
	}
	return stdout.Bytes(), nil
}
