package executor

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var (
	safeDir  = regexp.MustCompile(`^/[A-Za-z0-9._/-]*$`)
	safeHost = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]*$`)
	safeUser = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*$`)
	envKey   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

func (x *executor) composeDeploy(ctx context.Context, c *ComposeSpec) error {
	if !safeDir.MatchString(c.Dir) || path.Clean(c.Dir) != c.Dir || c.Dir == "/" {
		return fmt.Errorf("compose dir %q must be a clean absolute path of letters, digits, '.', '_', '-' and '/'", c.Dir)
	}
	envFile, err := cdEnv(c.Env)
	if err != nil {
		return err
	}
	if x.opts.Agent != nil {
		return x.composeLocal(ctx, c, envFile)
	}
	return x.composeSSH(ctx, c, envFile)
}

// composeSSH deploys over SSH from an executor Job (push targets).
func (x *executor) composeSSH(ctx context.Context, c *ComposeSpec, envFile string) error {
	if !safeHost.MatchString(c.Host) {
		return fmt.Errorf("compose host %q is not a plain host name", c.Host)
	}
	x.logf("==> Reading SSH credentials")
	keyFile, khFile, user, err := x.sshCredentials(ctx, true)
	if err != nil {
		return err
	}
	if user == "" {
		user = "deploy"
	}

	ssh := func(stdin, remote string) error {
		return x.run(ctx, "", stdin, "ssh", "-i", keyFile, "-o", "IdentitiesOnly=yes", "-o", "BatchMode=yes",
			"-o", "StrictHostKeyChecking=yes", "-o", "UserKnownHostsFile="+khFile, user+"@"+c.Host, remote)
	}
	// Write to a temp file and rename, so a dropped connection never leaves a half written file.
	upload := func(name, content string) error {
		dir := shellQuote(c.Dir)
		tmp := dir + "/." + name + ".tmp"
		return ssh(content, "mkdir -p "+dir+" && cat > "+tmp+" && mv "+tmp+" "+dir+"/"+name)
	}

	x.logf("==> Uploading docker-compose.yml to %s:%s", c.Host, c.Dir)
	if err := upload("docker-compose.yml", c.ComposeFile); err != nil {
		return err
	}
	x.logf("==> Uploading .cd.env")
	if err := upload(".cd.env", envFile); err != nil {
		return err
	}
	x.logf("==> docker compose pull && up -d on %s", c.Host)
	// Plain POSIX sh syntax, the login shell of the deploy user runs it.
	compose := "docker compose $E --env-file .cd.env"
	return ssh("", "cd "+shellQuote(c.Dir)+" && if [ -f .env ]; then E='--env-file .env'; else E=; fi && "+
		compose+" pull && "+compose+" up -d --remove-orphans")
}

// sshCredentials writes the SSH key and known_hosts of the target's secret.
func (x *executor) sshCredentials(ctx context.Context, needKnownHosts bool) (keyFile, khFile, user string, err error) {
	key, err := x.secretKey(ctx, "ssh_private_key", true)
	if err != nil {
		return "", "", "", err
	}
	// No trust on first use: without known_hosts we cannot tell the VM from an impostor.
	knownHosts, err := x.secretKey(ctx, "ssh_known_hosts", needKnownHosts)
	if err != nil {
		return "", "", "", err
	}
	if user, err = x.secretKey(ctx, "ssh_user", false); err != nil {
		return "", "", "", err
	}
	if user != "" && !safeUser.MatchString(user) {
		return "", "", "", fmt.Errorf("vault secret %q: key \"ssh_user\" is not a valid user name", x.opts.Layout.Target(x.spec.TargetID))
	}
	if keyFile, err = x.writeSecret("ssh_key", []byte(withNewline(key))); err != nil {
		return "", "", "", err
	}
	if knownHosts != "" {
		if khFile, err = x.writeSecret("known_hosts", []byte(withNewline(knownHosts))); err != nil {
			return "", "", "", err
		}
	}
	return keyFile, khFile, user, nil
}

// composeLocal deploys on this host from a target agent. It lets Compose
// resolve the files, checks the resolved model against the Compose policy
// and runs exactly the checked model, so .env cannot change what runs after
// the check.
func (x *executor) composeLocal(ctx context.Context, c *ComposeSpec, envFile string) error {
	dir, err := filepath.EvalSymlinks(c.Dir)
	if err != nil {
		return fmt.Errorf("compose dir: %w", err)
	}
	// Remote includes would fetch files we never check.
	x.env = append(x.env, "COMPOSE_EXPERIMENTAL_OCI_REMOTE=0", "COMPOSE_EXPERIMENTAL_GIT_REMOTE=0")

	x.logf("==> Writing docker-compose.yml and .cd.env to %s", dir)
	if err := writeAtomic(dir, "docker-compose.yml", []byte(c.ComposeFile), 0o640); err != nil {
		return err
	}
	if err := writeAtomic(dir, ".cd.env", []byte(envFile), 0o600); err != nil {
		return err
	}
	files := []string{"compose", "-f", "docker-compose.yml"}
	if _, err := os.Stat(filepath.Join(dir, ".env")); err == nil {
		files = append(files, "--env-file", ".env")
	}
	files = append(files, "--env-file", ".cd.env")

	x.logf("==> Resolving the Compose model")
	model, err := x.outputIn(ctx, dir, "docker", append(files, "config", "--format", "json")...)
	if err != nil {
		return err
	}
	var hashes map[string]string
	if len(x.opts.Agent.ComposeAllow) > 0 {
		out, err := x.outputIn(ctx, dir, "docker", append(files, "config", "--hash", "*")...)
		if err != nil {
			return err
		}
		hashes = parseHashes(string(out))
	}
	x.logf("==> Checking the Compose model against the policy")
	p := composePolicy{dir: dir, registries: x.opts.Agent.Registries, images: x.spec.Images,
		allow: x.opts.Agent.ComposeAllow, hashes: hashes}
	var m map[string]any
	if err := json.Unmarshal(model, &m); err != nil {
		return fmt.Errorf("parse the Compose model: %w", err)
	}
	if err := p.check(m); err != nil {
		return err
	}
	// The model holds values from .env, so it is never logged.
	if err := writeAtomic(dir, ".cd.resolved.json", model, 0o600); err != nil {
		return err
	}
	resolved := []string{"compose", "-f", ".cd.resolved.json", "--env-file", "/dev/null"}
	x.logf("==> docker compose pull && up -d")
	if err := x.run(ctx, dir, "", "docker", append(resolved, "pull")...); err != nil {
		return err
	}
	return x.run(ctx, dir, "", "docker", append(resolved, "up", "-d", "--remove-orphans")...)
}

func (x *executor) outputIn(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
	var buf strings.Builder
	err := x.exec(ctx, dir, "", &buf, name, args...)
	return []byte(buf.String()), err
}

// parseHashes reads the "service hash" lines of docker compose config --hash.
func parseHashes(out string) map[string]string {
	h := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if f := strings.Fields(line); len(f) == 2 {
			h[f[0]] = f[1]
		}
	}
	return h
}

// writeAtomic writes through a temp file and rename.
func writeAtomic(dir, name string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(dir, "."+name+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, name))
}

// cdEnv renders KEY=value lines, sorted so the file is stable between deploys.
func cdEnv(env map[string]string) (string, error) {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		if !envKey.MatchString(k) {
			return "", fmt.Errorf("compose env: invalid variable name %q", k)
		}
		if strings.ContainsAny(env[k], "\n\r") {
			return "", fmt.Errorf("compose env: value of %s contains a newline", k)
		}
		b.WriteString(k + "=" + env[k] + "\n")
	}
	return b.String(), nil
}

// withNewline fixes keys stored without a trailing newline, which ssh rejects.
func withNewline(s string) string {
	if strings.HasSuffix(s, "\n") {
		return s
	}
	return s + "\n"
}
