package core

import (
	"fmt"
	"strings"

	"github.com/Mtze/simple-cd/internal/agentapi"
	"github.com/Mtze/simple-cd/internal/repoconfig"
	"github.com/Mtze/simple-cd/internal/store"
)

// Drift lists how a slot's install state differs from its last successful
// deployment: a workload runs another digest of one of the artifact's
// images, or the Helm release moved on. Images of other repositories, such
// as a database from a chart dependency, never count. Drift is shown, it
// never blocks a deploy.
func Drift(last *store.Deployment, a *store.Artifact, s agentapi.Slot) []string {
	var out []string
	if r := s.Release; r != nil {
		if strings.HasPrefix(r.Status, "pending-") {
			out = append(out, "the Helm release is stuck in "+r.Status)
		}
		if last != nil && last.Revision > 0 && r.Revision > last.Revision {
			out = append(out, fmt.Sprintf("Helm revision %d is newer than revision %d of the last deployment", r.Revision, last.Revision))
		}
	}
	if a == nil {
		return out
	}
	want := map[string]string{} // repository => digest
	for _, img := range a.Manifest.Images {
		if ref, err := repoconfig.ParseImageRef(img.Ref); err == nil {
			want[ref.Repository] = ref.Digest
		}
	}
	for _, w := range s.Workloads {
		for _, img := range w.Images {
			// The configured image string, which simple-cd pins by digest; the
			// runtime's imageID differs between runtimes and would report false drift.
			name, digest, _ := strings.Cut(img, "@")
			if i := strings.LastIndex(name, ":"); i > strings.LastIndex(name, "/") {
				name = name[:i]
			}
			if d, ok := want[name]; ok && d != digest {
				out = append(out, fmt.Sprintf("%s %s runs %s, the last deployment set %s@%s", w.Kind, w.Name, img, name, d))
			}
		}
	}
	return out
}
