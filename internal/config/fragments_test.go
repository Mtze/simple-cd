package config

import (
	"context"
	"errors"
	"strings"
	"testing"
)

const baseConfig = `
defaults: {registries: [ghcr.io/org/]}
targets:
  - {id: central, project: org/central, type: helm, agent: true, namespace: a}
`

// fakeSource is a FragmentSource in memory; receipts land on the fragments
// like annotations on a ConfigMap.
type fakeSource struct {
	frags    map[string]*Fragment
	err      error
	receipts int
}

func (s *fakeSource) set(name, data string) {
	if s.frags == nil {
		s.frags = map[string]*Fragment{}
	}
	if f := s.frags[name]; f != nil {
		f.Data = []byte(data)
		return
	}
	s.frags[name] = &Fragment{Name: name, Data: []byte(data)}
}

func (s *fakeSource) List(context.Context) ([]Fragment, error) {
	if s.err != nil {
		return nil, s.err
	}
	var out []Fragment
	for _, f := range s.frags {
		out = append(out, *f)
	}
	return out, nil
}

func (s *fakeSource) Receipt(_ context.Context, name, accepted, errMsg string) error {
	s.receipts++
	s.frags[name].Accepted, s.frags[name].Error = accepted, errMsg
	return nil
}

func holderWith(t *testing.T, src *fakeSource) *Holder {
	t.Helper()
	base, err := Parse([]byte(baseConfig))
	if err != nil {
		t.Fatal(err)
	}
	h := NewStaticHolder(base)
	if err := h.UseFragments(context.Background(), src); err != nil {
		t.Fatal(err)
	}
	return h
}

const appFragment = `
project: org/app
registries: [ghcr.io/app/]
targets:
  - {id: app-test, type: helm, agent: true, namespace: app}
  - {id: app-vm, type: compose, agent: true}
`

func TestFragmentAddsProjectAndTargets(t *testing.T) {
	src := &fakeSource{}
	src.set("app", appFragment)
	h := holderWith(t, src)

	c := h.Get()
	tg, ok := c.Target("app-test")
	if !ok || tg.Project != "org/app" || tg.Release != "app" {
		t.Fatalf("target from fragment: %+v", tg)
	}
	if vm, _ := c.Target("app-vm"); vm.Dir != "/opt/simple-cd/app-vm" {
		t.Fatalf("defaults not applied to fragment targets: %+v", vm)
	}
	if got := c.Registries("org/app"); len(got) != 1 || got[0] != "ghcr.io/app/" {
		t.Fatalf("registries %v", got)
	}
	if _, ok := c.Target("central"); !ok {
		t.Fatal("target of the file is gone")
	}
	if h.LastError() != nil {
		t.Fatal(h.LastError())
	}
	st := h.Fragments()
	if len(st) != 1 || st[0].Project != "org/app" || st[0].Targets != 2 || st[0].Accepted != Hash([]byte(appFragment)) {
		t.Fatalf("status %+v", st)
	}
	if f := src.frags["app"]; f.Accepted != Hash([]byte(appFragment)) || f.Error != "" {
		t.Fatalf("receipt %+v", f)
	}

	// Nothing changed: no second receipt.
	n := src.receipts
	h.Reload(context.Background())
	if src.receipts != n {
		t.Fatal("receipt written again without a change")
	}
}

func TestFragmentRejected(t *testing.T) {
	cases := map[string]struct{ data, want string }{
		"empty":              {"", "missing or empty"},
		"unknown key":        {"project: org/app\nprojects: {}", "not found"},
		"bad project":        {"project: app", "owner/repo"},
		"project of file":    {"project: Org/Central", "already configured"},
		"foreign project":    {"project: org/app\ntargets: [{id: x, project: org/other, type: helm, agent: true, namespace: a}]", "leave out project"},
		"id of file":         {"project: org/app\ntargets: [{id: central, type: helm, agent: true, namespace: a}]", "already used by project org/central"},
		"invalid target":     {"project: org/app\ntargets: [{id: x, type: helm, agent: true}]", "namespace is required"},
		"push without allow": {"project: org/app\ntargets: [{id: x, type: helm, push: true, namespace: a}]", "push targets need"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			src := &fakeSource{}
			src.set("app", tc.data)
			h := holderWith(t, src)
			if err := h.LastError(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %v, want %q", err, tc.want)
			}
			if len(h.Get().Targets) != 1 {
				t.Fatal("rejected fragment changed the configuration")
			}
			if f := src.frags["app"]; f.Accepted != "" || !strings.Contains(f.Error, tc.want) {
				t.Fatalf("receipt %+v", f)
			}
		})
	}
}

func TestFragmentPushAllowedByItself(t *testing.T) {
	src := &fakeSource{}
	src.set("app", "project: org/app\npush: true\ntargets: [{id: x, type: helm, push: true, namespace: a}]")
	if err := holderWith(t, src).LastError(); err != nil {
		t.Fatal(err)
	}
}

func TestBrokenFragmentKeepsItsLastContentAndTheOthers(t *testing.T) {
	src := &fakeSource{}
	src.set("app", appFragment)
	src.set("other", "project: org/other\ntargets: [{id: other, type: helm, agent: true, namespace: o}]")
	h := holderWith(t, src)

	src.set("app", "project: org/app\ntargets: [{id: BAD}]")
	h.Reload(context.Background())
	c := h.Get()
	if _, ok := c.Target("app-test"); !ok {
		t.Fatal("broken fragment lost its accepted targets")
	}
	if _, ok := c.Target("other"); !ok {
		t.Fatal("broken fragment took another project down")
	}
	f := src.frags["app"]
	if f.Accepted != Hash([]byte(appFragment)) || f.Error == "" {
		t.Fatalf("receipt must name the active hash and the error: %+v", f)
	}

	// Removing the fragment removes the project.
	delete(src.frags, "app")
	h.Reload(context.Background())
	if h.Get().HasProject("org/app") || h.LastError() != nil {
		t.Fatalf("removed fragment still active, err %v", h.LastError())
	}
}

func TestNewFragmentCannotTakeOverARunningOne(t *testing.T) {
	src := &fakeSource{}
	src.set("zzz", appFragment)
	h := holderWith(t, src)

	// "aaa" sorts first, but "zzz" is active and keeps project and ids.
	src.set("aaa", "project: org/thief\ntargets: [{id: app-test, type: helm, agent: true, namespace: t}]")
	h.Reload(context.Background())
	if tg, _ := h.Get().Target("app-test"); tg.Project != "org/app" {
		t.Fatalf("app-test now belongs to %s", tg.Project)
	}
	if f := src.frags["aaa"]; f.Accepted != "" || !strings.Contains(f.Error, "already used") {
		t.Fatalf("receipt %+v", f)
	}
}

func TestRestartKeepsTheWinnerOfACollision(t *testing.T) {
	thief := "project: org/thief\ntargets: [{id: app-test, type: helm, agent: true, namespace: t}]"
	src := &fakeSource{}
	src.set("zzz", appFragment)
	src.set("aaa", thief)
	// The receipts of the run before the restart: zzz was active, aaa rejected.
	src.frags["zzz"].Accepted = Hash([]byte(appFragment))
	src.frags["aaa"].Error = "taken"

	h := holderWith(t, src)
	if tg, _ := h.Get().Target("app-test"); tg.Project != "org/app" {
		t.Fatalf("after a restart app-test belongs to %s", tg.Project)
	}
}

func TestListFailureKeepsFragments(t *testing.T) {
	src := &fakeSource{}
	src.set("app", appFragment)
	h := holderWith(t, src)

	src.err = errors.New("api down")
	h.Reload(context.Background())
	if !h.Get().HasProject("org/app") {
		t.Fatal("failed listing removed the project")
	}
	if err := h.LastError(); err == nil || !strings.Contains(err.Error(), "api down") {
		t.Fatalf("error %v", err)
	}
	if len(h.Fragments()) != 1 {
		t.Fatal("status lost")
	}

	// A server must not start without its fragments.
	base, _ := Parse([]byte(baseConfig))
	if err := NewStaticHolder(base).UseFragments(context.Background(), src); err == nil {
		t.Fatal("start with a failing source must fail")
	}
}

func TestMergeForValidate(t *testing.T) {
	base, _ := Parse([]byte(baseConfig))
	c, err := Merge(base, map[string][]byte{"app.yaml": []byte(appFragment)})
	if err != nil || len(c.Targets) != 3 {
		t.Fatalf("%v, %d targets", err, len(c.Targets))
	}
	if _, err := Merge(base, map[string][]byte{"bad.yaml": []byte("project: x")}); err == nil || !strings.Contains(err.Error(), "bad.yaml") {
		t.Fatalf("error %v", err)
	}
}
