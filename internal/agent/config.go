package agent

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Mtze/simple-cd/internal/vault"
)

// Config is what the agent knows from its installation. The target id is
// not part of it: it comes from the Vault identity token.
type Config struct {
	Server     string       // base URL of the simple-cd server
	HTTP       *http.Client // to the server, without a timeout because the stream is long
	Vault      *vault.Client
	Layout     vault.Layout
	Version    string
	Host       string
	Registries []string // allowed chart and image prefixes
	PlainHTTP  []string // registry hosts reached over plain http, for test setups
	Slots      int      // jobs at once

	// Helm: either Namespace or Previews.
	Namespace          string
	Previews           bool
	PreviewPodSecurity string
	OwnNamespace       string // the agent's own namespace, from the service account

	// Compose.
	Dir          string // "" means /opt/simple-cd/<target id>
	ComposeAllow map[string]string

	SecretsDir   string // a subdirectory per job, removed after it
	Home         string // a subdirectory per job, removed after it
	DockerConfig string // registry logins, linked into each job's HOME
	Log          io.Writer
}

const serviceAccount = "simple-cd-agent"

var namespaceFile = "/var/run/secrets/kubernetes.io/serviceaccount/namespace"

// FromEnv reads the settings of docs/plans/target-agent.md.
func FromEnv(getenv func(string) string, version string) (Config, error) {
	c := Config{
		Server:             strings.TrimRight(getenv("SIMPLECD_AGENT_SERVER"), "/"),
		Layout:             vault.LayoutFromEnv(getenv),
		Version:            version,
		Registries:         list(getenv("SIMPLECD_AGENT_REGISTRIES")),
		PlainHTTP:          list(getenv("SIMPLECD_REGISTRY_PLAIN_HTTP")),
		Slots:              2,
		Namespace:          getenv("SIMPLECD_AGENT_NAMESPACE"),
		Previews:           getenv("SIMPLECD_AGENT_PREVIEWS") == "true",
		PreviewPodSecurity: or(getenv("SIMPLECD_AGENT_PREVIEW_POD_SECURITY"), "baseline"),
		Dir:                getenv("SIMPLECD_AGENT_DIR"),
		SecretsDir:         or(getenv("SIMPLECD_SECRETS_DIR"), "/secrets"),
		Home:               or(getenv("HOME"), "/tmp"),
		Log:                os.Stdout,
	}
	var errs []error
	if !strings.HasPrefix(c.Server, "http://") && !strings.HasPrefix(c.Server, "https://") {
		errs = append(errs, errors.New("SIMPLECD_AGENT_SERVER must be an http(s) URL"))
	}
	if len(c.Registries) == 0 {
		errs = append(errs, errors.New("SIMPLECD_AGENT_REGISTRIES must list at least one registry prefix"))
	}
	if s := getenv("SIMPLECD_AGENT_SLOTS"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 {
			errs = append(errs, fmt.Errorf("SIMPLECD_AGENT_SLOTS must be a positive number, not %q", s))
		}
		c.Slots = n
	}
	if c.Namespace != "" && c.Previews {
		errs = append(errs, errors.New("set either SIMPLECD_AGENT_NAMESPACE or SIMPLECD_AGENT_PREVIEWS, not both"))
	}
	if c.Dir != "" && !filepath.IsAbs(c.Dir) {
		errs = append(errs, fmt.Errorf("SIMPLECD_AGENT_DIR must be an absolute path, not %q", c.Dir))
	}
	c.ComposeAllow = map[string]string{}
	for _, e := range list(getenv("SIMPLECD_AGENT_COMPOSE_ALLOW")) {
		svc, hash, ok := strings.Cut(e, "=")
		if !ok || svc == "" || hash == "" {
			errs = append(errs, fmt.Errorf("SIMPLECD_AGENT_COMPOSE_ALLOW: %q is not service=hash", e))
		}
		c.ComposeAllow[svc] = hash
	}
	if c.kind() == "helm" {
		ns, err := os.ReadFile(namespaceFile)
		if err != nil {
			errs = append(errs, fmt.Errorf("a Helm target agent needs its own namespace: %w", err))
		}
		c.OwnNamespace = strings.TrimSpace(string(ns))
	}

	tr := http.DefaultTransport.(*http.Transport).Clone()
	if f := getenv("SIMPLECD_AGENT_CA_FILE"); f != "" {
		pool, err := x509.SystemCertPool()
		if err != nil {
			pool = x509.NewCertPool()
		}
		pem, err := os.ReadFile(f)
		if err != nil || !pool.AppendCertsFromPEM(pem) {
			errs = append(errs, fmt.Errorf("SIMPLECD_AGENT_CA_FILE %s holds no PEM certificate (%v)", f, err))
		}
		tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	}
	c.HTTP = &http.Client{Transport: tr}

	addr := getenv("VAULT_ADDR")
	login, err := vaultLogin(getenv)
	if err != nil {
		errs = append(errs, err)
	}
	if addr == "" {
		errs = append(errs, errors.New("VAULT_ADDR is not set"))
	}
	c.Vault = vault.New(addr, login)
	c.Vault.Namespace = getenv("VAULT_NAMESPACE")
	c.Vault.HTTP = &http.Client{Transport: tr, Timeout: 30 * time.Second}

	c.Host, _ = os.Hostname()
	c.DockerConfig = dockerConfig(getenv)
	return c, errors.Join(errs...)
}

// vaultLogin parses SIMPLECD_AGENT_VAULT_AUTH.
func vaultLogin(getenv func(string) string) (vault.Login, error) {
	auth := getenv("SIMPLECD_AGENT_VAULT_AUTH")
	switch kind, rest, _ := strings.Cut(auth, ":"); kind {
	case "jwt":
		i := strings.LastIndex(rest, "/")
		if i <= 0 || i == len(rest)-1 {
			break
		}
		return vault.JWT(rest[:i], rest[i+1:], or(getenv("SIMPLECD_AGENT_VAULT_TOKEN_FILE"), "/var/run/secrets/vault/token")), nil
	case "approle":
		mount, file, ok := strings.Cut(rest, ":")
		if !ok || mount == "" || file == "" {
			break
		}
		return vault.AppRole(mount, file), nil
	case "token":
		if getenv("VAULT_TOKEN") == "" {
			return nil, errors.New("SIMPLECD_AGENT_VAULT_AUTH=token needs VAULT_TOKEN")
		}
		return vault.Token(getenv("VAULT_TOKEN")), nil
	}
	return nil, fmt.Errorf("SIMPLECD_AGENT_VAULT_AUTH must be jwt:<mount>/<role>, approle:<mount>:<file> or token, not %q", auth)
}

// dockerConfig finds the registry logins for docker compose pull. The
// Compose agent's container mounts them at /root/.docker/config.json while
// HOME is /tmp, so the user's home directory counts too.
func dockerConfig(getenv func(string) string) string {
	var dirs []string
	if d := getenv("DOCKER_CONFIG"); d != "" {
		dirs = append(dirs, d)
	}
	if h := getenv("HOME"); h != "" {
		dirs = append(dirs, filepath.Join(h, ".docker"))
	}
	if u, err := user.Current(); err == nil && u.HomeDir != "" {
		dirs = append(dirs, filepath.Join(u.HomeDir, ".docker"))
	}
	for _, d := range dirs {
		if p := filepath.Join(d, "config.json"); fileExists(p) {
			return p
		}
	}
	return ""
}

func (c Config) kind() string {
	if c.Namespace != "" || c.Previews {
		return "helm"
	}
	return "compose"
}

func list(s string) []string {
	var out []string
	for _, e := range strings.Split(s, ",") {
		if e = strings.TrimSpace(e); e != "" {
			out = append(out, e)
		}
	}
	return out
}

func or(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
