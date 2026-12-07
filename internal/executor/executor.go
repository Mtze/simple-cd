package executor

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Mtze/simple-cd/internal/vault"
)

// Options say where a run gets its secrets and how it reaches the target.
type Options struct {
	Vault      *vault.Client
	Layout     vault.Layout
	SecretsDir string   // secret material, mode 0700; created when missing
	Home       string   // HOME of the deployment tools
	PlainHTTP  []string // registry hosts helm reaches over http (test setups)
	// Agent is set when a target agent runs the job: helm and kubectl use the
	// pod's service account, Compose runs on this host, and preview
	// namespaces get the agent's own labels.
	Agent *Agent
}

// Agent holds what a target agent knows from its installation.
type Agent struct {
	Namespace          string            // the agent's own namespace (Helm)
	ServiceAccount     string            // the agent's service account (Helm)
	PreviewPodSecurity string            // Pod Security level of new preview namespaces
	Registries         []string          // allowed image prefixes (Compose)
	ComposeAllow       map[string]string // service => config hash that skips the Compose policy
}

type executor struct {
	out    io.Writer
	spec   Spec
	opts   Options
	env    []string // added to the environment of every child process
	secret map[string]any
}

// Run executes one deploy or teardown inside an executor Job, configured from
// the environment. Progress and tool output go to out.
func Run(ctx context.Context, spec Spec, getenv func(string) string, out io.Writer) error {
	addr := getenv("VAULT_ADDR")
	if addr == "" {
		return fmt.Errorf("VAULT_ADDR is not set")
	}
	login := vault.Token(getenv("VAULT_TOKEN"))
	if getenv("VAULT_TOKEN") == "" {
		login = vault.JWT(envOr(getenv, "SIMPLECD_VAULT_AUTH_MOUNT", "simple-cd-kubernetes"),
			envOr(getenv, "SIMPLECD_VAULT_ROLE", "simple-cd-executor"),
			envOr(getenv, "SIMPLECD_SA_TOKEN_FILE", "/var/run/secrets/kubernetes.io/serviceaccount/token"))
	}
	v := vault.New(addr, login)
	v.Namespace = getenv("VAULT_NAMESPACE")
	return RunWith(ctx, spec, Options{
		Vault: v, Layout: vault.LayoutFromEnv(getenv),
		SecretsDir: envOr(getenv, "SIMPLECD_SECRETS_DIR", "/secrets"),
		Home:       envOr(getenv, "HOME", "/tmp"),
		PlainHTTP:  strings.Split(getenv("SIMPLECD_REGISTRY_PLAIN_HTTP"), ","),
	}, out)
}

// RunWith executes one deploy or teardown with explicit options.
func RunWith(ctx context.Context, spec Spec, opts Options, out io.Writer) error {
	x := &executor{out: out, spec: spec, opts: opts}
	x.logf("==> Deployment %d: %s %s for target %s (repo %s, sha %s)", spec.DeploymentID, spec.Type, spec.Kind, spec.TargetID, spec.Repo, spec.SHA)

	var step func(context.Context) error
	switch {
	case spec.Type == "helm" && spec.Helm != nil && spec.Kind == "deploy":
		step = func(ctx context.Context) error { return x.helmDeploy(ctx, spec.Helm) }
	case spec.Type == "helm" && spec.Helm != nil && spec.Kind == "teardown":
		step = func(ctx context.Context) error { return x.helmTeardown(ctx, spec.Helm) }
	case spec.Type == "compose" && spec.Compose != nil && spec.Kind == "deploy":
		step = func(ctx context.Context) error { return x.composeDeploy(ctx, spec.Compose) }
	case spec.Type == "ansible" && spec.Ansible != nil && spec.Kind == "deploy" && opts.Agent == nil:
		step = func(ctx context.Context) error { return x.ansibleDeploy(ctx, spec.Ansible) }
	default:
		return fmt.Errorf("unsupported spec: type %q, kind %q (or its %s section is missing)", spec.Type, spec.Kind, spec.Type)
	}
	if !validID(spec.TargetID) {
		return fmt.Errorf("invalid target id %q", spec.TargetID)
	}
	if err := os.MkdirAll(x.opts.SecretsDir, 0o700); err != nil {
		return fmt.Errorf("secrets dir: %w", err)
	}
	if err := x.checkFreeze(ctx); err != nil {
		return err
	}
	return step(ctx)
}

// checkFreeze refuses while a freeze switch exists in Vault. Only a plain
// "not found" counts as no freeze, see vault.Client.Exists.
func (x *executor) checkFreeze(ctx context.Context) error {
	x.logf("==> Checking the freeze switches in Vault")
	for _, p := range []string{x.opts.Layout.GlobalFreeze(), x.opts.Layout.TargetFreeze(x.spec.TargetID)} {
		frozen, data, err := x.opts.Vault.Exists(ctx, p)
		if err != nil {
			return fmt.Errorf("check freeze switch: %w", err)
		}
		if frozen {
			reason, _ := data["reason"].(string)
			if reason == "" {
				reason = "no reason given"
			}
			return fmt.Errorf("deployments are frozen by vault secret %q: %s", p, reason)
		}
	}
	return nil
}

// targetSecret reads the target's secret once. A target without a secret
// gets an empty map; steps that need a key say which one is missing.
func (x *executor) targetSecret(ctx context.Context) (map[string]any, string, error) {
	p := x.opts.Layout.Target(x.spec.TargetID)
	if x.secret != nil {
		return x.secret, p, nil
	}
	exists, data, err := x.opts.Vault.Exists(ctx, p)
	if err != nil {
		return nil, p, err
	}
	if !exists {
		data = map[string]any{}
	}
	x.secret = data
	return data, p, nil
}

// secretKey returns one key of the target's secret.
func (x *executor) secretKey(ctx context.Context, key string, required bool) (string, error) {
	data, p, err := x.targetSecret(ctx)
	if err != nil {
		return "", err
	}
	return vault.String(data, p, key, required)
}

func (x *executor) logf(format string, args ...any) {
	fmt.Fprintf(x.out, format+"\n", args...)
}

// writeSecret stores secret material in the in-memory secrets dir.
func (x *executor) writeSecret(name string, data []byte) (string, error) {
	p := filepath.Join(x.opts.SecretsDir, name)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		return "", err
	}
	// WriteFile keeps the mode of an existing file, so enforce it.
	return p, os.Chmod(p, 0o600)
}

// run streams the child's output to out. stdin may be empty.
func (x *executor) run(ctx context.Context, dir, stdin, name string, args ...string) error {
	return x.exec(ctx, dir, stdin, x.out, name, args...)
}

// output returns the child's stdout and streams only its stderr.
func (x *executor) output(ctx context.Context, name string, args ...string) ([]byte, error) {
	var buf bytes.Buffer
	err := x.exec(ctx, "", "", &buf, name, args...)
	return buf.Bytes(), err
}

// passEnv lists the variables a deployment tool may see from our own
// environment. Nothing else passes: a Compose file could read a Vault token
// or a setting through interpolation, and Helm plugins see everything.
var passEnv = []string{
	"PATH", "TMPDIR", "TZ", "SSL_CERT_FILE", "SSL_CERT_DIR", "DOCKER_HOST",
	"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy",
	// Without these, helm and kubectl do not find the cluster from inside a pod.
	"KUBERNETES_SERVICE_HOST", "KUBERNETES_SERVICE_PORT",
}

func (x *executor) childEnv() []string {
	return append(BaseEnv(x.opts.Home), x.env...)
}

// BaseEnv is the environment a deployment tool starts from: HOME and the
// variables in passEnv. Target agents run their own checks with it too.
func BaseEnv(home string) []string {
	env := []string{"HOME=" + home}
	for _, k := range passEnv {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

func (x *executor) exec(ctx context.Context, dir, stdin string, stdout io.Writer, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = x.childEnv()
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Stdout = stdout
	cmd.Stderr = x.out
	// SIGTERM first so helm and ansible get a chance to clean up, then kill.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 15 * time.Second
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("%s %s: cancelled: %w", name, firstArg(args), ctx.Err())
		}
		return fmt.Errorf("%s %s: %w", name, firstArg(args), err)
	}
	return nil
}

func firstArg(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return args[0]
}

// shellQuote quotes s for a POSIX shell.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func envOr(getenv func(string) string, key, def string) string {
	if v := getenv(key); v != "" {
		return v
	}
	return def
}

// validID matches the target id pattern of the configuration; the id becomes
// part of a Vault path, so it must not contain slashes or dots.
func validID(id string) bool {
	if len(id) == 0 || len(id) > 63 {
		return false
	}
	for i, r := range id {
		ok := r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' && i > 0 && i < len(id)-1
		if !ok {
			return false
		}
	}
	return true
}
