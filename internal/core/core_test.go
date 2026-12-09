package core

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Mtze/simple-cd/internal/config"
	"github.com/Mtze/simple-cd/internal/registry"
	"github.com/Mtze/simple-cd/internal/repoconfig"
	"github.com/Mtze/simple-cd/internal/store"
	"github.com/Mtze/simple-cd/internal/store/storetest"
)

const digest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

const testConfig = `
defaults:
  registries: [ghcr.io/org/]
  push: true
targets:
  - id: app-test
    project: org/app
    type: helm
    lockable: true
    push: true
    namespace: app
    values: {resources: {cpu: 500m}}
  - id: app-previews
    project: org/app
    type: helm
    preview: true
    autoDeploy: {from: [pr]}
    push: true
  - id: app-prod
    project: org/app
    type: compose
    role: deploy:app-prod
    push: true
    host: vm1
    dir: /opt/app
`

var (
	ctx        = context.Background()
	alice      = User{Username: "alice", Roles: []string{"project:org/app:developer"}}
	bob        = User{Username: "bob", Roles: []string{"project:org/app:developer"}}
	maint      = User{Username: "mia", Roles: []string{"project:org/app:maintainer"}}
	stranger   = User{Username: "sam"}
	admin      = User{Username: "root", Roles: []string{RolePlatformAdmin}}
	composeYML = "services:\n  app:\n    image: ${APP_IMAGE}\n"
)

type fakeRegistry struct{ missing, denied map[string]bool }

func (f fakeRegistry) Exists(_ context.Context, repo, ref string) (bool, error) {
	if f.denied[repo+"@"+ref] {
		return false, registry.ErrDenied
	}
	if f.missing[repo] {
		return false, errors.New("connection refused")
	}
	return !f.missing[repo+"@"+ref], nil
}

type fakeNotifier struct{ skipped []string }

func (f *fakeNotifier) AutoDeploySkipped(_ context.Context, _ *store.Artifact, target, reason string) {
	f.skipped = append(f.skipped, target+": "+reason)
}

func newService(t *testing.T) (*Service, *fakeNotifier, *time.Time) {
	cfg, err := config.Parse([]byte(testConfig))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	n := &fakeNotifier{}
	s := &Service{
		Store: storetest.New(t), Config: config.NewStaticHolder(cfg),
		Registry: fakeRegistry{}, Notifier: n, Now: func() time.Time { return now },
	}
	return s, n, &now
}

func addArtifact(t *testing.T, s *Service, sha string, pr int, values string) *store.Artifact {
	t.Helper()
	files := map[string]*string{"deploy/docker-compose.yml": &composeYML}
	if values != "" {
		files["deploy/values-test.yaml"] = &values
	}
	a := &store.Artifact{
		Repo: "org/app", SHA: sha, Source: config.SourcePR, RefName: "feature", PR: &pr, RunID: time.Now().UnixNano(),
		TriggeringActor: "octocat",
		Manifest: repoconfig.Manifest{
			Version: 1, Images: []repoconfig.Image{{Name: "app", Ref: "ghcr.io/org/app@" + digest}},
			Helm: &repoconfig.ManifestHelm{Version: "1.0.0"}, AutoDeploy: []string{"app-previews"},
		},
		RepoConfig: &repoconfig.RepoConfig{
			Helm: &repoconfig.HelmConfig{
				Chart: "oci://ghcr.io/org/charts/app",
				Set:   map[string]string{"image": "{images.app.ref}"},
				Targets: map[string]repoconfig.HelmTarget{
					"app-test":     {Values: "deploy/values-test.yaml"},
					"app-previews": {Set: map[string]string{"host": "pr-{cd.pr}.example.org"}},
				},
			},
			Compose: &repoconfig.ComposeConfig{Path: "deploy/docker-compose.yml"},
		},
		Files: files,
	}
	out, _, err := s.Store.UpsertArtifact(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func finish(t *testing.T, s *Service, d *store.Deployment, status string) {
	t.Helper()
	if err := s.Store.Finish(ctx, d.ID, status, "", ""); err != nil {
		t.Fatal(err)
	}
}

func TestPermissions(t *testing.T) {
	cfg, _ := config.Parse([]byte(testConfig))
	test, _ := cfg.Target("app-test")
	prod, _ := cfg.Target("app-prod")
	cases := []struct {
		u    User
		t    config.Target
		want Permissions
	}{
		{alice, test, Permissions{Deploy: true}},
		{alice, prod, Permissions{}},
		{User{Username: "x", Roles: []string{"project:org/app:developer", "deploy:app-prod"}}, prod, Permissions{Deploy: true}},
		{maint, test, Permissions{Deploy: true, Override: true, Maintenance: true}},
		{maint, prod, Permissions{Maintenance: true}},
		{stranger, test, Permissions{}},
		{admin, prod, Permissions{Deploy: true, Override: true, Maintenance: true}},
		{User{Roles: []string{"project:other/app:maintainer"}}, test, Permissions{}},
		{User{Roles: []string{"project:org/app:maintainer", "deploy:app-prod"}}, prod, Permissions{Deploy: true, Override: true, Maintenance: true}},
		{User{Roles: []string{"deploy:app-prod"}}, prod, Permissions{}},
	}
	for i, c := range cases {
		if got := PermissionsFor(c.u, c.t); got != c.want {
			t.Errorf("case %d: got %+v want %+v", i, got, c.want)
		}
	}
}

func TestAccessFor(t *testing.T) {
	join := func(groups [][]string) string {
		var out []string
		for _, g := range groups {
			out = append(out, strings.Join(g, "+"))
		}
		return strings.Join(out, " | ")
	}
	open := AccessFor(config.Target{ID: "t", Project: "Org/App"})
	if got := join(open.Deploy); got != "platform-admin | project:org/app:developer | project:org/app:maintainer" {
		t.Errorf("deploy = %s", got)
	}
	prod := AccessFor(config.Target{ID: "p", Project: "org/app", Role: "deploy:p"})
	for name, c := range map[string]struct{ got, want string }{
		"deploy":      {join(prod.Deploy), "platform-admin | project:org/app:developer+deploy:p | project:org/app:maintainer+deploy:p"},
		"override":    {join(prod.Override), "platform-admin | project:org/app:maintainer+deploy:p"},
		"maintenance": {join(prod.Maintenance), "platform-admin | project:org/app:maintainer"},
	} {
		if c.got != c.want {
			t.Errorf("%s = %s", name, c.got)
		}
	}
}

func TestRoles(t *testing.T) {
	cfg, err := config.Parse([]byte(`
defaults: {registries: [ghcr.io/org/], push: true}
projects:
  Org/Zeta: {}
targets:
  - {id: app-prod, project: org/app, type: helm, role: deploy:prod, push: true, namespace: app}
  - {id: app-prod-2, project: org/app, type: helm, role: deploy:prod, push: true, namespace: app2}
`))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, r := range Roles(cfg) {
		names = append(names, r.Name)
	}
	want := "platform-admin viewer project:org/app:developer project:org/app:maintainer " +
		"project:org/zeta:developer project:org/zeta:maintainer deploy:prod"
	if got := strings.Join(names, " "); got != want {
		t.Fatalf("roles = %s", got)
	}
}

func TestTargetStatusPrecedence(t *testing.T) {
	lockable := config.Target{Lockable: true}
	preview := config.Target{Preview: true}
	now := time.Now()
	later := now.Add(time.Hour)
	locked := store.TargetState{LockHolder: "a", LockUntil: &later}
	active := []*store.Deployment{{}}
	cases := []struct {
		t      config.Target
		st     store.TargetState
		active []*store.Deployment
		want   string
	}{
		{lockable, store.TargetState{Maintenance: true, LockHolder: "a", LockUntil: &later}, active, StatusMaintenance},
		{lockable, locked, active, StatusDeploying},
		{lockable, locked, nil, StatusLocked},
		{config.Target{}, locked, nil, StatusAvailable}, // not lockable: lock row ignored
		{preview, store.TargetState{}, active, StatusAvailable},
	}
	for i, c := range cases {
		if got := TargetStatus(c.t, c.st, c.active, now); got != c.want {
			t.Errorf("case %d: got %s want %s", i, got, c.want)
		}
	}
}

func TestPreviewNamespace(t *testing.T) {
	if got := PreviewNamespace("Org/My_App", 42); got != "pr-my-app-42" {
		t.Errorf("got %s", got)
	}
	long := PreviewNamespace("org/"+strings.Repeat("a", 80), 12345)
	if len(long) > 63 || !strings.HasPrefix(long, "pr-aaa") || !strings.HasSuffix(long, "-12345") {
		t.Errorf("long = %s (%d)", long, len(long))
	}
	if PreviewNamespace("org/"+strings.Repeat("a", 80), 1) == PreviewNamespace("other/"+strings.Repeat("a", 80), 1) {
		t.Error("hash does not separate repos")
	}
}

func TestReadiness(t *testing.T) {
	s, _, _ := newService(t)
	cfg := s.Config.Get()
	a := addArtifact(t, s, "aaa1111", 7, "replicas: 2\n")
	for _, id := range []string{"app-test", "app-previews", "app-prod"} {
		tg, _ := cfg.Target(id)
		if r := Readiness(cfg, tg, a); len(r) != 0 {
			t.Errorf("%s: %v", id, r)
		}
	}
	// Branch artifact on a preview target, evil registry, missing values file.
	a.Source, a.PR = config.SourceBranch, nil
	a.Manifest.Images[0].Ref = "docker.io/evil/app@" + digest
	delete(a.Files, "deploy/values-test.yaml")
	prev, _ := cfg.Target("app-previews")
	r := strings.Join(Readiness(cfg, prev, a), "|")
	for _, want := range []string{"only accept pull request", "outside the allowed registries", "cd.pr"} { // host needs the PR
		if !strings.Contains(r, want) {
			t.Errorf("missing %q in %s", want, r)
		}
	}
	test, _ := cfg.Target("app-test")
	if r := strings.Join(Readiness(cfg, test, a), "|"); !strings.Contains(r, "values file") {
		t.Errorf("values file reason missing: %s", r)
	}
}

func TestDeployLockingAndOverride(t *testing.T) {
	s, _, now := newService(t)
	a := addArtifact(t, s, "aaa1111", 7, "replicas: 2\n")
	req := DeployRequest{TargetID: "app-test", ArtifactID: a.ID}

	if _, err := s.Deploy(ctx, stranger, req); !errors.Is(err, ErrForbidden) {
		t.Fatalf("stranger: %v", err)
	}
	d1, err := s.Deploy(ctx, alice, req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Deploy(ctx, alice, req); !errors.Is(err, ErrSlotBusy) {
		t.Fatalf("second while running: %v", err)
	}
	finish(t, s, d1, store.StatusFailed) // lock stays after a failure

	var locked *LockedError
	if _, err := s.Deploy(ctx, bob, req); !errors.As(err, &locked) || locked.Holder != "alice" {
		t.Fatalf("bob: %v", err)
	}
	if _, err := s.Deploy(ctx, bob, DeployRequest{TargetID: "app-test", ArtifactID: a.ID, Override: true}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("developer override: %v", err)
	}
	d2, err := s.Deploy(ctx, alice, req) // holder redeploys and extends
	if err != nil {
		t.Fatal(err)
	}
	finish(t, s, d2, store.StatusSucceeded)
	d3, err := s.Deploy(ctx, maint, DeployRequest{TargetID: "app-test", ArtifactID: a.ID, Override: true})
	if err != nil {
		t.Fatal(err)
	}
	finish(t, s, d3, store.StatusSucceeded)
	states, _ := s.Store.TargetStates(ctx)
	if st := states["app-test"]; st.LockHolder != "mia" || !st.LockUntil.Equal(now.Add(time.Hour)) {
		t.Fatalf("lock not transferred: %+v", st)
	}
	events, _ := s.Store.LockEvents(ctx, "app-test", 10)
	var actions []string
	for _, e := range events {
		actions = append(actions, e.Action)
	}
	if strings.Join(actions, ",") != "overridden,extended,acquired" {
		t.Fatalf("lock history = %v", actions)
	}

	// Lock expires: bob may deploy again.
	*now = now.Add(2 * time.Hour)
	if _, err := s.Deploy(ctx, bob, req); err != nil {
		t.Fatalf("after expiry: %v", err)
	}
}

func TestDeployMaintenanceAndRelease(t *testing.T) {
	s, _, _ := newService(t)
	a := addArtifact(t, s, "aaa1111", 7, "replicas: 2\n")
	req := DeployRequest{TargetID: "app-test", ArtifactID: a.ID}

	if err := s.SetMaintenance(ctx, alice, "app-test", true, "upgrade"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("developer maintenance: %v", err)
	}
	if err := s.SetMaintenance(ctx, maint, "app-test", true, ""); err == nil {
		t.Fatal("maintenance without reason")
	}
	if err := s.SetMaintenance(ctx, maint, "app-test", true, "upgrade"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Deploy(ctx, maint, req); !errors.Is(err, ErrMaintenance) {
		t.Fatalf("deploy during maintenance: %v", err)
	}
	s.SetMaintenance(ctx, maint, "app-test", false, "")
	d, err := s.Deploy(ctx, alice, req)
	if err != nil {
		t.Fatal(err)
	}
	finish(t, s, d, store.StatusSucceeded)
	if err := s.ReleaseLock(ctx, bob, "app-test", false); !errors.Is(err, ErrForbidden) {
		t.Fatalf("bob released alice's lock: %v", err)
	}
	if err := s.ReleaseLock(ctx, alice, "app-test", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Deploy(ctx, bob, req); err != nil {
		t.Fatalf("after release: %v", err)
	}
}

func TestDeployRequiresConfirmationWhenConfigChanges(t *testing.T) {
	s, _, _ := newService(t)
	a := addArtifact(t, s, "aaa1111", 7, "replicas: 2\n")
	d, err := s.Deploy(ctx, alice, DeployRequest{TargetID: "app-test", ArtifactID: a.ID})
	if err != nil {
		t.Fatal(err)
	}
	finish(t, s, d, store.StatusSucceeded)
	s.ReleaseLock(ctx, alice, "app-test", false)

	same := addArtifact(t, s, "bbb2222", 7, "replicas: 2\n")
	d, err = s.Deploy(ctx, alice, DeployRequest{TargetID: "app-test", ArtifactID: same.ID})
	if err != nil {
		t.Fatalf("unchanged config needed confirmation: %v", err)
	}
	finish(t, s, d, store.StatusSucceeded)

	changed := addArtifact(t, s, "ccc3333", 7, "replicas: 5\n")
	var ce *ConfirmationError
	if _, err := s.Deploy(ctx, alice, DeployRequest{TargetID: "app-test", ArtifactID: changed.ID}); !errors.As(err, &ce) {
		t.Fatalf("expected confirmation: %v", err)
	}
	if !strings.Contains(ce.Diff, "-  replicas: 2") || !strings.Contains(ce.Diff, "+  replicas: 5") {
		t.Fatalf("diff = %s", ce.Diff)
	}
	plan, err := s.PlanDeploy(ctx, alice, "app-test", changed.ID)
	if err != nil || plan.Diff != ce.Diff || !plan.Permissions.Deploy {
		t.Fatalf("plan = %+v, %v", plan, err)
	}
	if _, err := s.Deploy(ctx, alice, DeployRequest{TargetID: "app-test", ArtifactID: changed.ID, Confirm: true}); err != nil {
		t.Fatal(err)
	}
}

func TestDeployRechecksRegistry(t *testing.T) {
	s, _, _ := newService(t)
	a := addArtifact(t, s, "aaa1111", 7, "replicas: 2\n")
	s.Registry = fakeRegistry{missing: map[string]bool{"ghcr.io/org/app@" + digest: true}}
	var nd *NotDeployableError
	if _, err := s.Deploy(ctx, alice, DeployRequest{TargetID: "app-test", ArtifactID: a.ID}); !errors.As(err, &nd) {
		t.Fatalf("expected not deployable: %v", err)
	}
	stored, _ := s.Store.Artifact(ctx, a.ID)
	if len(stored.Reasons) != 1 || !strings.Contains(stored.Reasons[0], "image missing") {
		t.Fatalf("reasons = %v", stored.Reasons)
	}

	// Access denied counts as missing, an unreachable registry is an error.
	b := addArtifact(t, s, "bbb2222", 7, "replicas: 2\n")
	s.Registry = fakeRegistry{denied: map[string]bool{"ghcr.io/org/charts/app@1.0.0": true}}
	if _, err := s.Deploy(ctx, alice, DeployRequest{TargetID: "app-test", ArtifactID: b.ID}); !errors.As(err, &nd) || !strings.Contains(nd.Reasons[0], "not accessible") {
		t.Fatalf("denied: %v", err)
	}
	c := addArtifact(t, s, "ccc3333", 7, "replicas: 2\n")
	s.Registry = fakeRegistry{missing: map[string]bool{"ghcr.io/org/app": true}}
	var ru *RegistryUnavailableError
	if _, err := s.Deploy(ctx, alice, DeployRequest{TargetID: "app-test", ArtifactID: c.ID}); !errors.As(err, &ru) {
		t.Fatalf("unreachable: %v", err)
	}
}

func TestAutoDeployQueueAndSkip(t *testing.T) {
	s, n, _ := newService(t)
	a := addArtifact(t, s, "aaa1111", 7, "")
	a.Manifest.AutoDeploy = []string{"app-previews", "app-test", "missing"}
	s.AutoDeploy(ctx, a)
	if len(n.skipped) != 2 || !strings.Contains(n.skipped[0], "does not allow auto-deploy") || !strings.Contains(n.skipped[1], "unknown target") {
		t.Fatalf("skipped = %v", n.skipped)
	}
	active, _ := s.Store.ActiveDeployments(ctx, "app-previews")
	if len(active) != 1 || active[0].Slot != "7" || active[0].Actor != AutoDeployActor || active[0].ActorDetail != "octocat" {
		t.Fatalf("active = %+v", active)
	}
	if p, err := s.Store.LivePreview(ctx, "app-previews", 7); err != nil || p.Namespace != "pr-app-7" {
		t.Fatalf("preview = %+v, %v", p, err)
	}

	// Two more pushes while the first runs: only the newest waits.
	b := addArtifact(t, s, "bbb2222", 7, "")
	c := addArtifact(t, s, "ccc3333", 7, "")
	s.AutoDeploy(ctx, b)
	s.AutoDeploy(ctx, c)
	// Another PR has its own slot and starts right away.
	other := addArtifact(t, s, "ddd4444", 8, "")
	s.AutoDeploy(ctx, other)
	active, _ = s.Store.ActiveDeployments(ctx, "app-previews")
	if len(active) != 2 {
		t.Fatalf("active = %d", len(active))
	}
	finish(t, s, active[0], store.StatusSucceeded)
	if err := s.ProcessQueue(ctx); err != nil {
		t.Fatal(err)
	}
	active, _ = s.Store.ActiveDeployments(ctx, "app-previews")
	var started *store.Deployment
	for _, d := range active {
		if d.Slot == "7" {
			started = d
		}
	}
	if started == nil || *started.ArtifactID != c.ID {
		t.Fatalf("queued deploy = %+v", started)
	}
}

func TestPRClosedTearsDownPreview(t *testing.T) {
	s, _, _ := newService(t)
	a := addArtifact(t, s, "aaa1111", 7, "")
	s.AutoDeploy(ctx, a)
	active, _ := s.Store.ActiveDeployments(ctx, "app-previews")

	// Deploy still running: the teardown waits and is retried.
	if err := s.PRClosed(ctx, "org/app", 7); err != nil {
		t.Fatal(err)
	}
	finish(t, s, active[0], store.StatusSucceeded)
	if err := s.RetryPreviewTeardowns(ctx); err != nil {
		t.Fatal(err)
	}
	active, _ = s.Store.ActiveDeployments(ctx, "app-previews")
	if len(active) != 1 || active[0].Kind != store.KindTeardown || active[0].Actor != SystemActor {
		t.Fatalf("teardown not scheduled: %+v", active)
	}
	p, _ := s.Store.LivePreview(ctx, "app-previews", 7)
	if p.Status != store.PreviewDeleting {
		t.Fatalf("preview status = %s", p.Status)
	}
	arts, _ := s.Store.ListArtifacts(ctx, "org/app", store.ArtifactFilter{})
	if len(arts) != 0 {
		t.Fatal("closed PR artifacts still listed")
	}
}

func TestBuildSpec(t *testing.T) {
	s, _, _ := newService(t)
	cfg := s.Config.Get()
	a := addArtifact(t, s, "aaa1111", 7, "replicas: 2\nresources: {cpu: 1}\n")
	test, _ := cfg.Target("app-test")
	spec, err := BuildSpec(cfg, test, a, &store.Deployment{ID: 1, Kind: store.KindDeploy}, "")
	if err != nil {
		t.Fatal(err)
	}
	h := spec.Helm
	if h.Timeout != "28m0s" || helmTimeout(2*time.Minute) != 90*time.Second {
		t.Fatalf("helm timeout = %s", h.Timeout)
	}
	if len(spec.Images) != 1 || spec.Images[0] != "ghcr.io/org/app@"+digest {
		t.Fatalf("images = %v", spec.Images)
	}
	if h.Namespace != "app" || h.Chart != "oci://ghcr.io/org/charts/app" || h.Version != "1.0.0" {
		t.Fatalf("helm = %+v", h)
	}
	// Inline target values win over the repo file, maps are merged.
	if h.Values["replicas"] != 2 || h.Values["resources"].(map[string]any)["cpu"] != "500m" {
		t.Fatalf("values = %v", h.Values)
	}
	if h.Set["image"] != "ghcr.io/org/app@"+digest {
		t.Fatalf("set = %v", h.Set)
	}

	prev, _ := cfg.Target("app-previews")
	spec, err = BuildSpec(cfg, prev, a, &store.Deployment{ID: 2, Kind: store.KindDeploy}, "")
	if err != nil || !spec.Helm.Preview || spec.Helm.Namespace != "pr-app-7" || spec.Helm.Set["host"] != "pr-7.example.org" || spec.Helm.Labels["cd/pr"] != "7" {
		t.Fatalf("preview spec = %+v, %v", spec.Helm, err)
	}

	prod, _ := cfg.Target("app-prod")
	spec, err = BuildSpec(cfg, prod, a, &store.Deployment{ID: 3, Kind: store.KindDeploy}, "")
	if err != nil || spec.Compose.Env["APP_IMAGE"] != "ghcr.io/org/app@"+digest || spec.Compose.ComposeFile != composeYML {
		t.Fatalf("compose spec = %+v, %v", spec.Compose, err)
	}

	spec, err = BuildSpec(cfg, prev, nil, &store.Deployment{ID: 4, Kind: store.KindTeardown, Slot: "7"}, "")
	if err != nil || spec.Helm.Namespace != "pr-app-7" || spec.Helm.Labels["cd/managed"] != "true" {
		t.Fatalf("teardown spec = %+v, %v", spec.Helm, err)
	}
}

func TestDeployWithPlanDigest(t *testing.T) {
	s, _, _ := newService(t)
	first := addArtifact(t, s, "aaa1111", 7, "replicas: 2\n")
	d, err := s.Deploy(ctx, alice, DeployRequest{TargetID: "app-test", ArtifactID: first.ID})
	if err != nil {
		t.Fatal(err)
	}
	finish(t, s, d, store.StatusSucceeded)

	changed := addArtifact(t, s, "bbb2222", 7, "replicas: 5\n")
	plan, err := s.PlanDeploy(ctx, alice, "app-test", changed.ID)
	if err != nil || plan.Diff == "" || len(plan.Digest) != 16 {
		t.Fatalf("plan = %+v, %v", plan, err)
	}

	// Someone else deploys to the slot after the plan was made: the old digest no longer holds.
	other := addArtifact(t, s, "ccc3333", 7, "replicas: 3\n")
	d, err = s.Deploy(ctx, alice, DeployRequest{TargetID: "app-test", ArtifactID: other.ID, Confirm: true})
	if err != nil {
		t.Fatal(err)
	}
	finish(t, s, d, store.StatusSucceeded)
	var pc *PlanChangedError
	_, err = s.Deploy(ctx, alice, DeployRequest{TargetID: "app-test", ArtifactID: changed.ID, Digest: plan.Digest})
	if !errors.As(err, &pc) || pc.Digest == plan.Digest || !strings.Contains(pc.Diff, "-  replicas: 3") {
		t.Fatalf("stale digest: %v", err)
	}

	// The new digest counts as confirmation and the actor detail lands on the deployment.
	d, err = s.Deploy(ctx, alice, DeployRequest{TargetID: "app-test", ArtifactID: changed.ID, Digest: pc.Digest, ActorDetail: "via MCP"})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Store.Deployment(ctx, d.ID); got.ActorDetail != "via MCP" {
		t.Fatalf("actor detail = %q", got.ActorDetail)
	}
}

func TestReleaseOwnLockOnly(t *testing.T) {
	s, _, _ := newService(t)
	a := addArtifact(t, s, "aaa1111", 7, "replicas: 2\n")
	d, err := s.Deploy(ctx, alice, DeployRequest{TargetID: "app-test", ArtifactID: a.ID})
	if err != nil {
		t.Fatal(err)
	}
	finish(t, s, d, store.StatusSucceeded)
	if err := s.ReleaseLock(ctx, maint, "app-test", true); !errors.Is(err, ErrForbidden) {
		t.Fatalf("maintainer released alice's lock with ownOnly: %v", err)
	}
	if err := s.ReleaseLock(ctx, alice, "app-test", true); err != nil {
		t.Fatalf("alice could not release her own lock: %v", err)
	}
}

func TestAgentOffline(t *testing.T) {
	s, n, _ := newService(t)
	cfg, err := config.Parse([]byte(strings.ReplaceAll(testConfig, "    push: true\n    namespace: app", "    agent: true\n    namespace: app")))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Targets[1].Push, cfg.Targets[1].Agent = false, true // app-previews
	s.Config = config.NewStaticHolder(cfg)
	s.VaultDown = func() string { return "Vault unreachable since 10:00" }
	a := addArtifact(t, s, "aaa1111", 7, "replicas: 1\n")

	// A manual deploy is refused at once instead of holding slot and lock.
	_, err = s.Deploy(ctx, alice, DeployRequest{TargetID: "app-test", ArtifactID: a.ID, Confirm: true})
	var off *AgentOfflineError
	if !errors.As(err, &off) || !strings.Contains(err.Error(), "never connected; likely reason: Vault unreachable") {
		t.Fatalf("deploy to offline agent: %v", err)
	}

	// An auto-deploy waits in the queue.
	s.AutoDeploy(ctx, a)
	if len(n.skipped) != 0 {
		t.Fatalf("skipped %v", n.skipped)
	}
	if d, _ := s.Store.ActiveDeployments(ctx, "app-previews"); len(d) != 0 {
		t.Fatalf("deployment started for an offline agent: %v", d)
	}
	if q, _ := s.Store.QueuedReady(ctx); len(q) != 1 {
		t.Fatalf("queue %v", q)
	}

	// Once the agent is seen, the queue starts it and deploys work.
	s.Store.ConnectAgent(ctx, store.AgentRun{Target: "app-previews", Run: "r", Host: "h", Slots: 2, Version: "dev"}, "s")
	s.Store.ConnectAgent(ctx, store.AgentRun{Target: "app-test", Run: "r", Host: "h", Slots: 2, Version: "dev"}, "s")
	if err := s.ProcessQueue(ctx); err != nil {
		t.Fatal(err)
	}
	if d, _ := s.Store.ActiveDeployments(ctx, "app-previews"); len(d) != 1 {
		t.Fatalf("queued deploy did not start: %v", d)
	}
	if _, err := s.Deploy(ctx, alice, DeployRequest{TargetID: "app-test", ArtifactID: a.ID, Confirm: true}); err != nil {
		t.Fatalf("deploy to online agent: %v", err)
	}

	// Seen 40 seconds ago is offline again, with the time.
	s.Store.Pool.Exec(ctx, `UPDATE agent_status SET last_seen = now() - interval '40 seconds'`)
	p, _ := s.Store.PreviewsOfPR(ctx, "org/app", 7)
	if len(p) != 1 {
		t.Fatalf("previews %v", p)
	}
	if err := s.TeardownPreview(ctx, &maint, p[0]); !errors.Is(err, ErrAgentOffline) || !strings.Contains(err.Error(), "offline since") {
		t.Fatalf("teardown with offline agent: %v", err)
	}
}
