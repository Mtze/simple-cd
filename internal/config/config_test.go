package config

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const valid = `
defaults:
  registries: [ghcr.io/org/]
  lockDuration: 2h
projects:
  org/app:
    registries: [ghcr.io/org/app]
  org/tools:
    push: true
targets:
  - id: app-test
    project: org/app
    type: helm
    agent: true
    lockable: true
    namespace: app
    values:
      replicas: 1
  - id: app-previews
    project: org/app
    type: helm
    preview: true
    previewTTL: 48h
    autoDeploy:
      from: [pr]
    agent: true
  - id: app-prod
    project: org/app
    type: compose
    role: deploy:app-prod
    agent: true
    jobTimeout: 10m
  - id: tools-vm
    project: org/tools
    type: ansible
    ansible:
      source: git@github.com:org/infra.git
      ref: main
      playbook: playbooks/tools.yml
      inventory: inventories/prod
`

func TestParseValid(t *testing.T) {
	c, err := Parse([]byte(valid))
	if err != nil {
		t.Fatal(err)
	}
	if got := len(c.Targets); got != 4 {
		t.Fatalf("targets = %d", got)
	}
	test, _ := c.Target("app-test")
	if test.Release != "app" {
		t.Errorf("default release = %q", test.Release)
	}
	if test.Values["replicas"] != 1 {
		t.Errorf("inline values = %v", test.Values)
	}
	if c.LockDuration(test) != 2*time.Hour {
		t.Errorf("lock duration = %v", c.LockDuration(test))
	}
	prev, _ := c.Target("app-previews")
	if c.PreviewTTL(prev) != 48*time.Hour {
		t.Errorf("preview ttl = %v", c.PreviewTTL(prev))
	}
	prod, _ := c.Target("app-prod")
	if prod.Dir != "/opt/simple-cd/app-prod" {
		t.Errorf("compose agent dir = %q", prod.Dir)
	}
	if c.AllowsPush("org/app") || !c.AllowsPush("Org/Tools") {
		t.Errorf("push permission wrong")
	}
	if c.JobTimeout(prod) != 10*time.Minute || c.JobTimeout(test) != 30*time.Minute {
		t.Errorf("job timeouts wrong")
	}
	if c.Defaults.AuditRetention.D() != 365*24*time.Hour || c.Defaults.KeepBranchArtifacts != 50 {
		t.Errorf("defaults not applied: %+v", c.Defaults)
	}
	if r := c.Registries("org/app"); r[0] != "ghcr.io/org/app" {
		t.Errorf("project registries = %v", r)
	}
	if r := c.Registries("org/tools"); r[0] != "ghcr.io/org/" {
		t.Errorf("default registries = %v", r)
	}
	if !c.HasProject("ORG/app") || c.HasProject("org/other") {
		t.Errorf("HasProject wrong")
	}
	if len(c.TargetsOf("org/app")) != 3 {
		t.Errorf("TargetsOf wrong")
	}
}

func TestParseRejects(t *testing.T) {
	cases := map[string]struct{ yaml, want string }{
		"unknown key": {`targets: [{id: a, project: o/r, type: helm, clustr: x}]`, "clustr"},
		"bad id":      {`defaults: {registries: [r/]}` + "\n" + `targets: [{id: A_B, project: o/r, type: compose, agent: true}]`, "id must be"},
		"duplicate": {`defaults: {registries: [r/]}
targets:
  - {id: a, project: o/r, type: compose, agent: true}
  - {id: a, project: o/r, type: compose, agent: true}`, "duplicate"},
		"no registries":       {`targets: [{id: a, project: o/r, type: compose, agent: true}]`, "no allowed registries"},
		"preview lockable":    {`defaults: {registries: [r/]}` + "\n" + `targets: [{id: a, project: o/r, type: helm, agent: true, preview: true, lockable: true}]`, "cannot be lockable"},
		"preview compose":     {`defaults: {registries: [r/]}` + "\n" + `targets: [{id: a, project: o/r, type: compose, agent: true, preview: true}]`, "only supported for helm"},
		"relative dir":        {`defaults: {registries: [r/]}` + "\n" + `targets: [{id: a, project: o/r, type: compose, agent: true, dir: opt}]`, "absolute"},
		"neither":             {`defaults: {registries: [r/]}` + "\n" + `targets: [{id: a, project: o/r, type: helm, namespace: n}]`, "set agent: true (recommended) or push: true"},
		"both":                {`defaults: {registries: [r/], push: true}` + "\n" + `targets: [{id: a, project: o/r, type: helm, namespace: n, agent: true, push: true}]`, "set agent: true"},
		"push not allowed":    {`defaults: {registries: [r/]}` + "\n" + `targets: [{id: a, project: o/r, type: helm, namespace: n, push: true}]`, "push targets need defaults.push"},
		"project forbids":     {`defaults: {registries: [r/], push: true}` + "\n" + `projects: {o/r: {push: false}}` + "\n" + `targets: [{id: a, project: o/r, type: helm, namespace: n, push: true}]`, "push targets need"},
		"ansible needs push":  {`defaults: {registries: [r/]}` + "\n" + `targets: [{id: a, project: o/r, type: ansible, ansible: {source: repo, inventory: i}}]`, "push targets need"},
		"ansible agent":       {`defaults: {registries: [r/], push: true}` + "\n" + `targets: [{id: a, project: o/r, type: ansible, agent: true, ansible: {source: repo, inventory: i}}]`, "cannot use a target agent"},
		"compose push host":   {`defaults: {registries: [r/], push: true}` + "\n" + `targets: [{id: a, project: o/r, type: compose, push: true, dir: /d}]`, "host is required"},
		"compose agent host":  {`defaults: {registries: [r/]}` + "\n" + `targets: [{id: a, project: o/r, type: compose, agent: true, host: h}]`, "host is only for push"},
		"id default":          {`defaults: {registries: [r/]}` + "\n" + `targets: [{id: default, project: o/r, type: compose, agent: true}]`, "reserved"},
		"old cluster":         {`defaults: {registries: [r/]}` + "\n" + `targets: [{id: a, project: o/r, type: helm, agent: true, namespace: n, cluster: "vault:c"}]`, "key kubeconfig, in the Vault secret secret/simple-cd/targets/a"},
		"old ssh":             {`defaults: {registries: [r/]}` + "\n" + `targets: [{id: a, project: o/r, type: compose, agent: true, ssh: "vault:c"}]`, "ssh_private_key"},
		"old registry":        {`defaults: {registries: [r/]}` + "\n" + `targets: [{id: a, project: o/r, type: helm, agent: true, namespace: n, registryCredentials: "vault:c"}]`, "registry_username"},
		"old values":          {`defaults: {registries: [r/]}` + "\n" + `targets: [{id: a, project: o/r, type: helm, agent: true, namespace: n, values: "vault:c"}]`, "key values"},
		"old credentials":     {`defaults: {registries: [r/], push: true}` + "\n" + `targets: [{id: a, project: o/r, type: ansible, ansible: {source: repo, inventory: i, credentials: "vault:c"}}]`, "ansible.credentials was removed"},
		"helm namespace":      {`defaults: {registries: [r/]}` + "\n" + `targets: [{id: a, project: o/r, type: helm, agent: true}]`, "namespace is required"},
		"bad source":          {`defaults: {registries: [r/]}` + "\n" + `targets: [{id: a, project: o/r, type: helm, agent: true, namespace: n, autoDeploy: {from: [tag]}}]`, "unknown source"},
		"branches w/o branch": {`defaults: {registries: [r/]}` + "\n" + `targets: [{id: a, project: o/r, type: helm, agent: true, namespace: n, autoDeploy: {from: [pr], branches: [main]}}]`, "requires from"},
		"ansible missing":     {`defaults: {registries: [r/]}` + "\n" + `targets: [{id: a, project: o/r, type: ansible}]`, "ansible block"},
		"bad duration":        {`defaults: {lockDuration: soon}`, "invalid duration"},
		"ansible no ref":      {`defaults: {registries: [r/]}` + "\n" + `targets: [{id: a, project: o/r, type: ansible, ansible: {source: "git@x:y.git", playbook: p.yml, inventory: i}}]`, "ansible.ref is required"},
		"negative default":    {`defaults: {registries: [r/], jobTimeout: -1m}`, "defaults.jobTimeout must be positive"},
		"url scheme":          {`defaults: {registries: [r/]}` + "\n" + `targets: [{id: a, project: o/r, type: helm, agent: true, namespace: n, url: "javascript:alert(1)"}]`, "url must be"},
		"url pr not preview":  {`defaults: {registries: [r/]}` + "\n" + `targets: [{id: a, project: o/r, type: helm, agent: true, namespace: n, url: "https://pr-{pr}.example.org"}]`, "only works for preview"},
		"bad type":            {`defaults: {registries: [r/]}` + "\n" + `targets: [{id: a, project: o/r, type: k8s}]`, "type must be"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte(tc.yaml))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestAllowsAutoDeploy(t *testing.T) {
	prev := Target{AutoDeploy: &AutoDeploy{From: []string{SourcePR}}}
	staging := Target{AutoDeploy: &AutoDeploy{From: []string{SourceBranch}, Branches: []string{"main"}}}
	none := Target{}
	cases := []struct {
		t              Target
		source, branch string
		want           bool
	}{
		{prev, SourcePR, "feature", true},
		{prev, SourceBranch, "main", false},
		{staging, SourceBranch, "main", true},
		{staging, SourceBranch, "feature", false},
		{staging, SourcePR, "main", false},
		{none, SourcePR, "", false},
	}
	for i, c := range cases {
		if got := c.t.AllowsAutoDeploy(c.source, c.branch); got != c.want {
			t.Errorf("case %d: got %v", i, got)
		}
	}
}

func TestParseDuration(t *testing.T) {
	if d, _ := ParseDuration("90d"); d != 90*24*time.Hour {
		t.Errorf("90d = %v", d)
	}
	if _, err := ParseDuration("xd"); err == nil {
		t.Error("xd accepted")
	}
}

func TestHolderKeepsOldConfigOnError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(valid), 0o600); err != nil {
		t.Fatal(err)
	}
	h, err := NewHolder(path)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(path, []byte("targets: [{id: BAD}]"), 0o600)
	h.Reload(context.Background())
	if h.LastError() == nil || len(h.Get().Targets) != 4 {
		t.Fatal("broken config replaced the active one")
	}
	os.WriteFile(path, []byte(strings.Replace(valid, "app-test", "app-qa", 1)), 0o600)
	h.Reload(context.Background())
	if h.LastError() != nil {
		t.Fatal(h.LastError())
	}
	if _, ok := h.Get().Target("app-qa"); !ok {
		t.Fatal("valid config not loaded")
	}
}

func TestPreviewURL(t *testing.T) {
	tg := Target{URL: "https://pr-{pr}.app.example.org"}
	if got := tg.PreviewURL(42); got != "https://pr-42.app.example.org" {
		t.Fatal(got)
	}
}

func TestAllowsMCP(t *testing.T) {
	c, err := Parse([]byte(`
defaults: {registries: [ghcr.io/org/]}
targets:
  - {id: open, project: org/app, type: helm, agent: true, namespace: a}
  - {id: closed, project: org/app, type: helm, agent: true, namespace: b, mcp: false}
`))
	if err != nil {
		t.Fatal(err)
	}
	open, _ := c.Target("open")
	closed, _ := c.Target("closed")
	if !open.AllowsMCP() || closed.AllowsMCP() {
		t.Fatalf("open %v, closed %v", open.AllowsMCP(), closed.AllowsMCP())
	}
}
