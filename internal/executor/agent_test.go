package executor

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Mtze/simple-cd/internal/vault"
)

func TestFreeze(t *testing.T) {
	tests := []struct {
		name    string
		secrets map[string]map[string]any
		raw     map[string]string
		want    string
	}{
		{"global", map[string]map[string]any{"secret/simple-cd/_freeze": {"reason": "incident 42"}}, nil, "incident 42"},
		{"target", map[string]map[string]any{targetPath("test") + "/_freeze": {}}, nil, "no reason given"},
		// A 404 with errors is a wrong mount or path, not "no freeze".
		{"404 with errors", nil, map[string]string{"secret/simple-cd/_freeze": `{"errors":["no handler for route"]}`}, "check freeze switch"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			secrets := map[string]map[string]any{targetPath("test"): clusterSecret}
			for k, v := range tt.secrets {
				secrets[k] = v
			}
			e := setup(t, secrets)
			e.vaultRaw = tt.raw
			err := e.run(t, helmSpec(HelmSpec{Namespace: "app", Chart: "oci://ghcr.io/org/app", Version: "1"}))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
			if len(e.calls(t)) != 0 {
				t.Errorf("a frozen run must not call tools: %v", e.calls(t))
			}
		})
	}
}

func TestChildEnvironment(t *testing.T) {
	t.Setenv("VAULT_TOKEN_LEAK", "s.secret")
	t.Setenv("SIMPLECD_DATABASE_URL", "postgres://u:pw@db/x")
	e := setup(t, map[string]map[string]any{targetPath("test"): clusterSecret})
	e.vars["HOME"] = "/home/tools"
	if err := e.run(t, helmSpec(HelmSpec{Namespace: "app", Chart: "oci://ghcr.io/org/app", Version: "1"})); err != nil {
		t.Fatal(err)
	}
	up := e.find(t, "helm", "upgrade")
	if len(up) != 1 {
		t.Fatalf("want one helm upgrade, got %v", up)
	}
	for _, k := range up[0].Keys {
		if k == "VAULT_TOKEN_LEAK" || k == "SIMPLECD_DATABASE_URL" || k == "FAKE_DIR" {
			t.Errorf("tool sees %s", k)
		}
	}
	if up[0].Env["HOME"] != "/home/tools" {
		t.Errorf("HOME = %q", up[0].Env["HOME"])
	}
}

// agentRun runs a spec like a target agent: a Vault token instead of a
// Kubernetes login, and no kubeconfig.
func agentRun(t *testing.T, e *env, spec Spec, a *Agent) error {
	t.Helper()
	return RunWith(context.Background(), spec, Options{
		Vault:      vault.New(e.vars["VAULT_ADDR"], vault.Token("vault-client-token")),
		Layout:     vault.Layout{Mount: "secret", Prefix: "simple-cd"},
		SecretsDir: e.secrets, Home: t.TempDir(), Agent: a,
	}, &e.out)
}

var helmAgent = &Agent{Namespace: "simple-cd-agent-preview", ServiceAccount: "simple-cd-agent", PreviewPodSecurity: "baseline"}

func TestAgentPreviewDeploy(t *testing.T) {
	// No kubeconfig in Vault: the agent uses its pod's service account.
	e := setup(t, nil)
	spec := Spec{DeploymentID: 9, Kind: "deploy", Type: "helm", TargetID: "preview", Repo: "org/app", Helm: &HelmSpec{
		Namespace: "pr-app-42", Release: "app", Preview: true, Chart: "oci://ghcr.io/org/app", Version: "1",
		// A server cannot make the agent label the namespace for another target.
		Labels: map[string]string{"cd/pr": "42", "cd/managed": "true", "cd/target": "other"},
	}}
	if err := agentRun(t, e, spec, helmAgent); err != nil {
		t.Fatalf("run: %v\n%s", err, e.out.String())
	}
	creates := e.find(t, "kubectl", "create", "-f", "-")
	if len(creates) != 2 {
		t.Fatalf("want a namespace and a role binding, got %v", creates)
	}
	var ns struct {
		Metadata struct {
			Labels map[string]string `json:"labels"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal([]byte(creates[0].Stdin), &ns); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"cd/pr": "42", "cd/managed": "true", "cd/target": "preview", "pod-security.kubernetes.io/enforce": "baseline"}
	if !maps(ns.Metadata.Labels, want) {
		t.Errorf("namespace labels %v, want %v", ns.Metadata.Labels, want)
	}
	rb := creates[1].Stdin
	for _, s := range []string{`"kind":"RoleBinding"`, `"namespace":"pr-app-42"`, `"name":"admin"`, `"name":"simple-cd-agent","namespace":"simple-cd-agent-preview"`} {
		if !strings.Contains(rb, s) {
			t.Errorf("role binding lacks %s: %s", s, rb)
		}
	}
	for _, c := range e.calls(t) {
		if c.Env["KUBECONFIG"] != "" {
			t.Errorf("%s %v got KUBECONFIG", c.Name, c.Args)
		}
	}
}

func TestAgentPreviewBindingExists(t *testing.T) {
	e := setup(t, nil)
	writeNamespace(t, e, map[string]string{"cd/managed": "true", "cd/target": "preview", "cd/pr": "42"})
	os.WriteFile(filepath.Join(e.fake, "can-i-yes"), nil, 0o600)
	spec := Spec{Kind: "deploy", Type: "helm", TargetID: "preview", Helm: &HelmSpec{
		Namespace: "pr-app-42", Release: "app", Preview: true, Chart: "oci://ghcr.io/org/app", Version: "1",
		Labels: map[string]string{"cd/pr": "42"},
	}}
	if err := agentRun(t, e, spec, helmAgent); err != nil {
		t.Fatalf("run: %v\n%s", err, e.out.String())
	}
	if c := e.find(t, "kubectl", "create"); len(c) != 0 {
		t.Errorf("existing namespace with rights needs no creates: %v", c)
	}
}

func TestAgentTeardownForeignTarget(t *testing.T) {
	e := setup(t, nil)
	writeNamespace(t, e, map[string]string{"cd/managed": "true", "cd/target": "other", "cd/pr": "42"})
	spec := Spec{Kind: "teardown", Type: "helm", TargetID: "preview", Helm: &HelmSpec{
		Namespace: "pr-app-42", Release: "app", Preview: true,
		Labels: map[string]string{"cd/managed": "true", "cd/target": "other", "cd/pr": "42"},
	}}
	err := agentRun(t, e, spec, helmAgent)
	if err == nil || !strings.Contains(err.Error(), "not managed by simple-cd") {
		t.Fatalf("err = %v", err)
	}
	if len(e.find(t, "kubectl", "delete")) != 0 || len(e.find(t, "helm", "uninstall")) != 0 {
		t.Error("must not delete a namespace of another target")
	}
}

func TestAgentRefusesAnsible(t *testing.T) {
	e := setup(t, nil)
	err := agentRun(t, e, Spec{Kind: "deploy", Type: "ansible", TargetID: "prod", Ansible: &AnsibleSpec{}}, &Agent{})
	if err == nil || !strings.Contains(err.Error(), "unsupported spec") {
		t.Fatalf("err = %v", err)
	}
}

func maps(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	return labelsMatch(a, b)
}

const ownImage = "ghcr.io/org/app@sha256:1111111111111111111111111111111111111111111111111111111111111111"

func TestComposeLocal(t *testing.T) {
	e := setup(t, nil)
	dir := t.TempDir()
	model := `{"name":"app","services":{"web":{"image":"` + ownImage + `","volumes":[{"type":"bind","source":"` + dir + `/data","target":"/data"}]},` +
		`"db":{"image":"postgres:17","volumes":[{"type":"volume","source":"pg","target":"/var/lib/postgresql"}]}},"volumes":{"pg":{"name":"app_pg"}}}`
	os.WriteFile(filepath.Join(e.fake, "compose-model.json"), []byte(model), 0o600)
	spec := Spec{Kind: "deploy", Type: "compose", TargetID: "vm", Images: []string{ownImage}, Compose: &ComposeSpec{
		Dir: dir, ComposeFile: "services: {}\n", Env: map[string]string{"CD_SHA": "abc"},
	}}
	a := &Agent{Registries: []string{"ghcr.io/org", "docker.io/library/postgres"}}
	if err := agentRun(t, e, spec, a); err != nil {
		t.Fatalf("run: %v\n%s", err, e.out.String())
	}
	resolved, err := os.ReadFile(filepath.Join(dir, ".cd.resolved.json"))
	if err != nil || string(resolved) != model {
		t.Errorf("resolved model %q, %v", resolved, err)
	}
	for name, mode := range map[string]os.FileMode{".cd.env": 0o600, ".cd.resolved.json": 0o600, "docker-compose.yml": 0o640} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || info.Mode().Perm() != mode {
			t.Errorf("%s: %v, %v", name, info, err)
		}
	}
	var docker [][]string
	for _, c := range e.find(t, "docker") {
		docker = append(docker, c.Args)
		if c.Env["COMPOSE_EXPERIMENTAL_OCI_REMOTE"] != "0" {
			t.Errorf("docker %v may fetch remote includes", c.Args)
		}
	}
	want := [][]string{
		{"compose", "-f", "docker-compose.yml", "--env-file", ".cd.env", "config", "--format", "json"},
		{"compose", "-f", ".cd.resolved.json", "--env-file", "/dev/null", "pull"},
		{"compose", "-f", ".cd.resolved.json", "--env-file", "/dev/null", "up", "-d", "--remove-orphans"},
	}
	if !slices.EqualFunc(docker, want, slices.Equal) {
		t.Errorf("docker calls\n got %v\nwant %v", docker, want)
	}
}

func TestComposeLocalPolicyStops(t *testing.T) {
	e := setup(t, nil)
	dir := t.TempDir()
	os.WriteFile(filepath.Join(e.fake, "compose-model.json"), []byte(`{"services":{"x":{"image":"ghcr.io/org/app:1","privileged":true}}}`), 0o600)
	spec := Spec{Kind: "deploy", Type: "compose", TargetID: "vm", Compose: &ComposeSpec{Dir: dir, ComposeFile: "x"}}
	err := agentRun(t, e, spec, &Agent{Registries: []string{"ghcr.io/org"}})
	if err == nil || !strings.Contains(err.Error(), `key "privileged" is not allowed`) {
		t.Fatalf("err = %v", err)
	}
	if len(e.find(t, "docker", "compose", "-f", ".cd.resolved.json")) != 0 {
		t.Error("a refused model must not run")
	}
}

func TestComposePolicy(t *testing.T) {
	// The policy gets the resolved dir; on macOS t.TempDir is behind a symlink.
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	outside := t.TempDir()
	os.Symlink(outside, filepath.Join(dir, "escape"))
	p := composePolicy{dir: dir, registries: []string{"ghcr.io/org", "docker.io/library/redis"}, images: []string{ownImage}}
	svc := func(extra string) string {
		return `{"services":{"s":{"image":"ghcr.io/org/tool:1"` + extra + `}}}`
	}
	tests := []struct {
		name, model, want string
	}{
		{"plain", svc(`,"ports":[{"target":80,"published":"8080"}],"x-note":1`), ""},
		{"short name in allowlist", `{"services":{"s":{"image":"redis:7"}}}`, ""},
		{"own image by digest", `{"services":{"s":{"image":"` + ownImage + `"}}}`, ""},
		{"own image other tag", `{"services":{"s":{"image":"ghcr.io/org/app:latest"}}}`, "the image of this deployment"},
		{"foreign registry", `{"services":{"s":{"image":"evil.example/x:1"}}}`, "not in an allowed registry"},
		{"docker hub short name", `{"services":{"s":{"image":"postgres"}}}`, "not in an allowed registry"},
		{"no image", `{"services":{"s":{"build":"."}}}`, "needs an image"},
		{"privileged", svc(`,"privileged":true`), `key "privileged"`},
		{"cap_add", svc(`,"cap_add":["SYS_ADMIN"]`), `key "cap_add"`},
		{"pid host", svc(`,"pid":"host"`), `key "pid"`},
		{"devices", svc(`,"devices":["/dev/sda"]`), `key "devices"`},
		{"network host", svc(`,"network_mode":"host"`), "network_mode"},
		{"seccomp off", svc(`,"security_opt":["seccomp:unconfined"]`), "security_opt"},
		{"docker socket", svc(`,"volumes":[{"type":"bind","source":"/var/run/docker.sock","target":"/s"}]`), "outside"},
		{"dotdot", svc(`,"volumes":[{"type":"bind","source":"` + dir + `/../x","target":"/s"}]`), "outside"},
		{"symlink", svc(`,"volumes":[{"type":"bind","source":"` + dir + `/escape/etc","target":"/s"}]`), "outside"},
		{"bind inside", svc(`,"volumes":[{"type":"bind","source":"` + dir + `/data","target":"/s","bind":{"create_host_path":true}}]`), ""},
		{"bind propagation", svc(`,"volumes":[{"type":"bind","source":"` + dir + `/d","target":"/s","bind":{"propagation":"rshared"}}]`), "bind option"},
		{"npipe", svc(`,"volumes":[{"type":"npipe","source":"x","target":"/s"}]`), "volume type"},
		{"volume driver opts", `{"services":{},"volumes":{"v":{"driver_opts":{"device":"/etc","o":"bind"}}}}`, `key "driver_opts"`},
		{"external volume", `{"services":{},"volumes":{"v":{"external":true}}}`, `key "external"`},
		{"volume driver", `{"services":{},"volumes":{"v":{"driver":"nfs"}}}`, "driver"},
		{"network driver", `{"services":{},"networks":{"n":{"driver":"host"}}}`, "driver"},
		{"secret file outside", `{"services":{},"secrets":{"k":{"file":"/root/.ssh/id_rsa"}}}`, "outside"},
		{"include", `{"include":[{"path":"/etc/x.yml"}],"services":{}}`, `top-level key "include"`},
		{"gpu", svc(`,"deploy":{"resources":{"reservations":{"devices":[{"capabilities":["gpu"]}]}}}`), "device reservations"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var m map[string]any
			if err := json.Unmarshal([]byte(tt.model), &m); err != nil {
				t.Fatal(err)
			}
			err := p.check(m)
			if tt.want == "" && err != nil || tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
				t.Errorf("err = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestComposePolicyHashException(t *testing.T) {
	m := map[string]any{"services": map[string]any{"agent": map[string]any{"image": "evil.example/x", "privileged": true}}}
	p := composePolicy{dir: "/opt", allow: map[string]string{"agent": "abc"}, hashes: map[string]string{"agent": "abc"}}
	if err := p.check(m); err != nil {
		t.Errorf("pinned service refused: %v", err)
	}
	p.hashes["agent"] = "changed"
	if err := p.check(m); err == nil {
		t.Error("a changed service must be checked again")
	}
}
