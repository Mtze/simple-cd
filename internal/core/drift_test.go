package core

import (
	"strings"
	"testing"

	"github.com/Mtze/simple-cd/internal/agentapi"
	"github.com/Mtze/simple-cd/internal/repoconfig"
	"github.com/Mtze/simple-cd/internal/store"
)

func TestDrift(t *testing.T) {
	a := &store.Artifact{Manifest: repoconfig.Manifest{Images: []repoconfig.Image{{Name: "app", Ref: "ghcr.io/org/app@" + digest}}}}
	last := &store.Deployment{Revision: 4}
	ok := agentapi.Slot{
		Release: &agentapi.Release{Status: "deployed", Revision: 4},
		Workloads: []agentapi.Workload{{Kind: "Deployment", Name: "app",
			Images: []string{"ghcr.io/org/app:1.0@" + digest, "docker.io/library/postgres:17"}}},
	}
	if d := Drift(last, a, ok); len(d) != 0 {
		t.Fatalf("no drift expected: %v", d)
	}
	other := "sha256:" + strings.Repeat("f", 64)
	bad := agentapi.Slot{
		Release:   &agentapi.Release{Status: "pending-upgrade", Revision: 6},
		Workloads: []agentapi.Workload{{Kind: "Deployment", Name: "app", Images: []string{"ghcr.io/org/app@" + other}}},
	}
	d := strings.Join(Drift(last, a, bad), "\n")
	for _, want := range []string{"stuck in pending-upgrade", "revision 6 is newer than revision 4", "Deployment app runs ghcr.io/org/app@" + other} {
		if !strings.Contains(d, want) {
			t.Errorf("drift lacks %q:\n%s", want, d)
		}
	}
	if d := Drift(nil, nil, bad); len(d) != 1 {
		t.Errorf("without a last deployment only the stuck release counts: %v", d)
	}
}
