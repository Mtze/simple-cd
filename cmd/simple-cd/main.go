// Command simple-cd is the delivery server.
//
//	simple-cd [serve]               run the server (default)
//	simple-cd validate config.yaml [project.yaml ...]
//	                                check a target config and project fragments, for CI
//	simple-cd migrate               apply database migrations and exit
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Mtze/simple-cd/internal/api"
	"github.com/Mtze/simple-cd/internal/auth"
	"github.com/Mtze/simple-cd/internal/config"
	"github.com/Mtze/simple-cd/internal/core"
	"github.com/Mtze/simple-cd/internal/github"
	"github.com/Mtze/simple-cd/internal/ingest"
	"github.com/Mtze/simple-cd/internal/registry"
	"github.com/Mtze/simple-cd/internal/runner"
	"github.com/Mtze/simple-cd/internal/store"
	"github.com/Mtze/simple-cd/internal/vault"
	"github.com/Mtze/simple-cd/internal/worker"
	"github.com/Mtze/simple-cd/web"
)

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	cmd := "serve"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	var err error
	switch cmd {
	case "serve":
		err = serve()
	case "validate":
		err = validate(os.Args[2:])
	case "migrate":
		err = migrate()
	case "vault":
		err = vaultCmd(os.Args[2:])
	default:
		err = fmt.Errorf("unknown command %q (serve, validate, migrate, vault)", cmd)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

// vaultCmd holds helpers for setting up Vault.
func vaultCmd(args []string) error {
	if len(args) != 1 || args[0] != "jwt-config" {
		return errors.New("usage: kubectl get --raw /openid/v1/jwks | simple-cd vault jwt-config")
	}
	keys, err := vault.JWKSToPEM(os.Stdin)
	if err != nil {
		return err
	}
	fmt.Print(keys)
	return nil
}

func validate(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: simple-cd validate <config.yaml> [project.yaml ...]")
	}
	cfg, err := config.Load(args[0])
	if err != nil {
		return err
	}
	// More files are project fragments, checked together with the configuration.
	fragments := map[string][]byte{}
	for _, path := range args[1:] {
		if fragments[path], err = os.ReadFile(path); err != nil {
			return err
		}
	}
	if cfg, err = config.Merge(cfg, fragments); err != nil {
		return err
	}
	fmt.Printf("ok: %d projects, %d targets\n", len(cfg.ProjectNames()), len(cfg.Targets))
	return nil
}

// fromVault holds the server's own secrets from Vault, by setting name.
var fromVault = map[string]string{}

// serverSecretKeys maps the keys of the server's Vault secret to settings.
var serverSecretKeys = map[string]string{
	"database_url":          "SIMPLECD_DATABASE_URL",
	"oidc_client_secret":    "SIMPLECD_OIDC_CLIENT_SECRET",
	"github_private_key":    "SIMPLECD_GITHUB_PRIVATE_KEY",
	"github_webhook_secret": "SIMPLECD_GITHUB_WEBHOOK_SECRET",
	"registry_auth":         "SIMPLECD_REGISTRY_AUTH",
}

// loadServerSecrets reads the server's own secret from Vault when
// SIMPLECD_VAULT_SERVER_ROLE is set. A setting in the environment wins.
// shortcut: read once at start and checked against the targets configured
// then, restart after a rotation; re-read on a timer when that is needed.
func loadServerSecrets(ctx context.Context, cfg *config.Config) error {
	role := env("SIMPLECD_VAULT_SERVER_ROLE", "")
	if role == "" {
		return nil
	}
	addr := env("VAULT_ADDR", "")
	if addr == "" {
		return errors.New("SIMPLECD_VAULT_SERVER_ROLE needs VAULT_ADDR")
	}
	c := vault.New(addr, vault.JWT(env("SIMPLECD_VAULT_AUTH_MOUNT", "simple-cd-kubernetes"), role,
		env("SIMPLECD_SA_TOKEN_FILE", "/var/run/secrets/kubernetes.io/serviceaccount/token")))
	c.Namespace = env("VAULT_NAMESPACE", "")
	var ids []string
	for _, t := range cfg.Targets {
		ids = append(ids, t.ID)
	}
	secrets, err := vault.ServerSecrets(ctx, c, vault.LayoutFromEnv(os.Getenv), ids)
	if err != nil {
		return err
	}
	for key, value := range secrets {
		name, ok := serverSecretKeys[key]
		if !ok {
			slog.Warn("unknown key in the server's Vault secret", "key", key)
			continue
		}
		fromVault[name] = value
	}
	slog.Info("read the server's secrets from Vault", "keys", len(fromVault))
	return nil
}

// env reads a setting; NAME_FILE takes precedence so secrets can come from
// mounted files, then the environment, then the server's secret in Vault.
func env(name, def string) string {
	if f := os.Getenv(name + "_FILE"); f != "" {
		data, err := os.ReadFile(f)
		if err != nil {
			slog.Error("read secret file", "var", name+"_FILE", "err", err)
			os.Exit(1)
		}
		return strings.TrimSpace(string(data))
	}
	if v := os.Getenv(name); v != "" {
		return v
	}
	if v := fromVault[name]; v != "" {
		return v
	}
	return def
}

func required(names ...string) error {
	var missing []string
	for _, n := range names {
		if env(n, "") == "" {
			missing = append(missing, n)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("missing settings: %s", strings.Join(missing, ", "))
	}
	return nil
}

func migrate() error {
	ctx := context.Background()
	st, err := store.Open(ctx, env("SIMPLECD_DATABASE_URL", ""))
	if err != nil {
		return err
	}
	defer st.Close()
	return st.Migrate(ctx)
}

func serve() error {
	if err := required("SIMPLECD_CONFIG"); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	cfg, err := config.NewHolder(env("SIMPLECD_CONFIG", ""))
	if err != nil {
		return err
	}
	if env("SIMPLECD_CONFIG_FRAGMENTS", "") == "true" {
		k, err := runner.InCluster()
		if err != nil {
			return fmt.Errorf("SIMPLECD_CONFIG_FRAGMENTS: %w", err)
		}
		if err := cfg.UseFragments(ctx, runner.ConfigFragments{Kube: k}); err != nil {
			return fmt.Errorf("project fragments: %w", err)
		}
	}
	if err := loadServerSecrets(ctx, cfg.Get()); err != nil {
		return fmt.Errorf("server secrets from Vault: %w", err)
	}
	if err := required("SIMPLECD_DATABASE_URL", "SIMPLECD_BASE_URL",
		"SIMPLECD_OIDC_ISSUER", "SIMPLECD_OIDC_CLIENT_ID", "SIMPLECD_OIDC_CLIENT_SECRET",
		"SIMPLECD_GITHUB_APP_ID", "SIMPLECD_GITHUB_PRIVATE_KEY", "SIMPLECD_GITHUB_WEBHOOK_SECRET"); err != nil {
		return err
	}
	baseURL := strings.TrimSuffix(env("SIMPLECD_BASE_URL", ""), "/")
	go cfg.Watch(ctx, 10*time.Second)

	st, err := store.Open(ctx, env("SIMPLECD_DATABASE_URL", ""))
	if err != nil {
		return err
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}

	sessionTTL, err := config.ParseDuration(env("SIMPLECD_SESSION_TTL", "4h"))
	if err != nil {
		return err
	}
	roleRefresh, err := config.ParseDuration(env("SIMPLECD_ROLE_REFRESH", "5m"))
	if err != nil {
		return err
	}
	authn, err := auth.New(ctx, auth.Config{
		Issuer: env("SIMPLECD_OIDC_ISSUER", ""), ClientID: env("SIMPLECD_OIDC_CLIENT_ID", ""),
		ClientSecret: env("SIMPLECD_OIDC_CLIENT_SECRET", ""), BaseURL: baseURL, SessionTTL: sessionTTL,
		MCPClientID: env("SIMPLECD_MCP_CLIENT_ID", ""), RoleRefresh: roleRefresh,
	}, st)
	if err != nil {
		return err
	}

	key, err := github.ParsePrivateKey([]byte(env("SIMPLECD_GITHUB_PRIVATE_KEY", "")))
	if err != nil {
		return err
	}
	var appID int64
	if _, err := fmt.Sscan(env("SIMPLECD_GITHUB_APP_ID", ""), &appID); err != nil {
		return fmt.Errorf("SIMPLECD_GITHUB_APP_ID: %w", err)
	}
	app := &github.App{ID: appID, Key: key, BaseURL: env("SIMPLECD_GITHUB_API_URL", "https://api.github.com")}
	reporter := &github.Reporter{App: app, BaseURL: baseURL}

	reg := &registry.Checker{PlainHTTP: map[string]bool{}}
	for _, host := range strings.Split(env("SIMPLECD_REGISTRY_PLAIN_HTTP", ""), ",") {
		if host != "" {
			slog.Warn("registry is reached over plain http: for test setups only", "host", host)
			reg.PlainHTTP[host] = true
		}
	}
	if f := env("SIMPLECD_REGISTRY_AUTH_FILE", ""); f != "" {
		if reg.Credentials, err = registry.LoadDockerConfig(f); err != nil {
			return err
		}
	} else if a := fromVault["SIMPLECD_REGISTRY_AUTH"]; a != "" {
		if reg.Credentials, err = registry.ParseDockerConfig([]byte(a)); err != nil {
			return err
		}
	}

	push, err := newRunner(baseURL)
	if err != nil {
		return err
	}
	if push == nil {
		slog.Info("SIMPLECD_EXECUTOR_IMAGE is empty: deploying through target agents only")
	}
	run := &runner.Switch{Push: push, Agent: &runner.Agent{Store: st, Config: cfg}}
	vh := &vaultHealth{}
	if addr := env("VAULT_ADDR", ""); addr != "" {
		go vh.watch(ctx, vault.New(addr, nil))
	}

	var checker core.RegistryChecker = reg
	if env("SIMPLECD_REGISTRY_CHECK", "on") == "off" {
		slog.Warn("registry checks are off: for local development only")
		checker = nil
	}
	svc := &core.Service{Store: st, Config: cfg, Registry: checker, Notifier: reporter, VaultDown: vh.down}
	gitHost := env("SIMPLECD_GIT_SSH_HOST", "github.com")
	w := &worker.Worker{
		Store: st, Config: cfg, Core: svc, Runner: run, Reporter: reporter,
		GitURL: func(repo string) string { return "git@" + gitHost + ":" + repo + ".git" },
	}
	go w.Run(ctx)

	events, wakes := &api.Hub{}, &api.Wakes{}
	go st.Listen(ctx, func(e store.Event) {
		if e.Kind == store.EventAgent {
			wakes.Wake(e.Target)
			return
		}
		events.Publish(e)
	})

	srv := &api.Server{
		Store: st, Config: cfg, Core: svc, Auth: authn, Runner: run, BaseURL: baseURL, Events: events,
		ClientID: env("SIMPLECD_OIDC_CLIENT_ID", ""), Issuer: env("SIMPLECD_OIDC_ISSUER", ""),
		MCPClientID: env("SIMPLECD_MCP_CLIENT_ID", ""), RoleRefresh: roleRefresh,
		WebhookSecret: []byte(env("SIMPLECD_GITHUB_WEBHOOK_SECRET", "")), UI: web.Dist(),
		Ingest: &ingest.Ingester{Config: cfg, Store: st, Core: svc, Registry: checker,
			GitHub: func(id int64) ingest.RepoAPI { return app.Client(id) }},
		Agents: &auth.AgentVerifier{VaultAddr: env("VAULT_ADDR", "")}, Wakes: wakes, Shutdown: ctx, NoPush: push == nil,
	}
	httpSrv := &http.Server{
		Addr: env("SIMPLECD_LISTEN", ":8080"), Handler: srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 120 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		httpSrv.Shutdown(shutdown)
	}()
	slog.Info("simple-cd listening", "addr", httpSrv.Addr, "baseURL", baseURL, "ui", srv.UI != nil)
	if err := httpSrv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// executorEnv collects the settings passed through to every executor run.
func executorEnv() map[string]string {
	out := map[string]string{}
	for _, k := range []string{"VAULT_ADDR", "VAULT_NAMESPACE", "SIMPLECD_VAULT_ROLE", "SIMPLECD_VAULT_AUTH_MOUNT",
		"SIMPLECD_VAULT_KV_MOUNT", "SIMPLECD_VAULT_PREFIX", "SIMPLECD_REGISTRY_PLAIN_HTTP"} {
		if v := os.Getenv(k); v != "" {
			out[k] = v
		}
	}
	return out
}

// vaultHealth asks Vault's sys/health every 30 seconds, for the admin
// banner and the reason in "target agent offline".
type vaultHealth struct {
	mu    sync.Mutex
	since time.Time
	err   error
}

func (v *vaultHealth) watch(ctx context.Context, c *vault.Client) {
	for {
		err := c.Health(ctx)
		v.mu.Lock()
		if err != nil && v.err == nil {
			v.since = time.Now()
			slog.Warn("vault unreachable", "err", err)
		}
		v.err = err
		v.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-time.After(30 * time.Second):
		}
	}
}

func (v *vaultHealth) down() string {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.err == nil {
		return ""
	}
	return fmt.Sprintf("Vault unreachable since %s: %v", v.since.UTC().Format(time.RFC3339), v.err)
}

// newRunner returns the push runner, or nil when the server deploys through
// target agents only.
func newRunner(baseURL string) (runner.Runner, error) {
	switch mode := env("SIMPLECD_RUNNER", "kubernetes"); mode {
	case "kubernetes":
		if env("SIMPLECD_EXECUTOR_IMAGE", "") == "" {
			return nil, nil
		}
		k, err := runner.InCluster()
		if err != nil {
			return nil, err
		}
		k.Image = env("SIMPLECD_EXECUTOR_IMAGE", "")
		k.AnsibleImage = env("SIMPLECD_EXECUTOR_ANSIBLE_IMAGE", k.Image)
		k.Env = executorEnv()
		if ns := env("SIMPLECD_JOB_NAMESPACE", ""); ns != "" {
			k.Namespace = ns
		}
		return k, nil
	case "process":
		// The process runner hands the server's own secrets to every deploy.
		if strings.HasPrefix(baseURL, "https://") {
			return nil, errors.New("the process runner is for local development only and refuses an https SIMPLECD_BASE_URL")
		}
		slog.Warn("using the process runner: for local development only")
		e := executorEnv()
		if t := os.Getenv("VAULT_TOKEN"); t != "" {
			e["VAULT_TOKEN"] = t
		}
		return &runner.Process{
			Binary: env("SIMPLECD_EXECUTOR_BINARY", "simple-cd-executor"),
			Env:    e,
			Dir:    filepath.Join(os.TempDir(), "simple-cd-runs"),
		}, nil
	default:
		return nil, fmt.Errorf("SIMPLECD_RUNNER must be kubernetes or process, not %q", mode)
	}
}
