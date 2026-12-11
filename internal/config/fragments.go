package config

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"

	"go.yaml.in/yaml/v3"
)

// Fragment is one project's part of the configuration. It comes from a
// ConfigMap in the server's namespace, written by whoever sets up the project
// (usually its own Terraform configuration), so projects with separate
// Terraform states do not have to share the one configuration file.
type Fragment struct {
	Name string // name of the ConfigMap
	Data []byte // its key project.yaml

	// The receipt found on the ConfigMap, to write a new one only on a change.
	Accepted string
	Error    string
}

// FragmentStatus says what the server did with a fragment.
type FragmentStatus struct {
	Name     string `json:"name"`
	Project  string `json:"project"`
	Targets  int    `json:"targets"`
	Accepted string `json:"accepted"`        // hash of the content that is active, empty when none is
	Error    string `json:"error,omitempty"` // why the current content is not active
}

// FragmentSource lists the fragments and writes the receipt back.
type FragmentSource interface {
	List(ctx context.Context) ([]Fragment, error)
	// Receipt records the hash of the active content and the error of the
	// current content; an empty value removes that part of the receipt.
	Receipt(ctx context.Context, name, accepted, errMsg string) error
}

// Hash identifies the content of a fragment in its receipt. Whoever writes a
// fragment computes the same value and waits for it (sha256 in Terraform).
func Hash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// projectFile is the format of a fragment: exactly one project. Its targets
// leave out project, so a fragment cannot add targets to another project.
type projectFile struct {
	Project    string   `yaml:"project"`
	Registries []string `yaml:"registries"`
	Push       *bool    `yaml:"push"`
	Targets    []Target `yaml:"targets"`
}

// withFragment returns a copy of c with the fragment's project and targets,
// or the reason why the fragment cannot be added. c itself stays unchanged.
func (c *Config) withFragment(data []byte) (*Config, string, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, "", errors.New("the key project.yaml is missing or empty")
	}
	var f projectFile
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		return nil, "", fmt.Errorf("parse project.yaml: %w", err)
	}
	if !projectPattern.MatchString(f.Project) {
		return nil, "", errors.New("project must be owner/repo")
	}
	if name, ok := c.Project(f.Project); ok {
		return nil, f.Project, fmt.Errorf("project %s is already configured elsewhere", name)
	}
	out := *c
	out.Projects = maps.Clone(c.Projects)
	if out.Projects == nil {
		out.Projects = map[string]Project{}
	}
	out.Projects[f.Project] = Project{Registries: f.Registries, Push: f.Push}
	out.Targets = slices.Clone(c.Targets)
	for _, t := range f.Targets {
		if t.Project != "" && t.Project != f.Project {
			return nil, f.Project, fmt.Errorf("target %q: leave out project, the fragment belongs to %s", t.ID, f.Project)
		}
		if other, ok := c.Target(t.ID); ok {
			return nil, f.Project, fmt.Errorf("target %q: the id is already used by project %s", t.ID, other.Project)
		}
		t.Project = f.Project
		out.Targets = append(out.Targets, t)
	}
	out.applyDefaults()
	// Everything in c was valid before, so every problem comes from the fragment.
	if err := out.Validate(); err != nil {
		return nil, f.Project, err
	}
	return &out, f.Project, nil
}

// merge adds the fragments to the base configuration one by one. A fragment
// that does not fit never blocks the others: it stays on its last accepted
// content (valid, by fragment name) or is left out. Fragments that are
// already active go first, so a new fragment cannot take a project or a
// target id away from a running one. After a restart the receipt says which
// ones were active, so every replica decides a collision the same way.
func merge(base *Config, frags []Fragment, valid map[string][]byte) (*Config, []FragmentStatus, map[string][]byte) {
	frags = slices.Clone(frags)
	active := func(f Fragment) bool {
		if old := valid[f.Name]; old != nil {
			return bytes.Equal(old, f.Data)
		}
		return f.Accepted == Hash(f.Data)
	}
	sort.SliceStable(frags, func(i, j int) bool {
		if a, b := active(frags[i]), active(frags[j]); a != b {
			return a
		}
		return frags[i].Name < frags[j].Name
	})
	cfg, next := base, map[string][]byte{}
	var status []FragmentStatus
	for _, f := range frags {
		st := FragmentStatus{Name: f.Name}
		data := f.Data
		c, project, err := cfg.withFragment(data)
		if err != nil {
			st.Error = err.Error()
			if old := valid[f.Name]; old != nil && !bytes.Equal(old, data) {
				if c2, p2, err2 := cfg.withFragment(old); err2 == nil {
					c, project, data, err = c2, p2, old, nil
				}
			}
		}
		st.Project = project
		if err == nil {
			st.Targets = len(c.Targets) - len(cfg.Targets)
			st.Accepted = Hash(data)
			cfg, next[f.Name] = c, data
		}
		status = append(status, st)
	}
	sort.Slice(status, func(i, j int) bool { return status[i].Name < status[j].Name })
	return cfg, status, next
}

// Merge checks a configuration together with project fragments, for
// "simple-cd validate". It returns the first fragment that does not fit.
func Merge(base *Config, fragments map[string][]byte) (*Config, error) {
	var frags []Fragment
	for name, data := range fragments {
		frags = append(frags, Fragment{Name: name, Data: data})
	}
	cfg, status, _ := merge(base, frags, nil)
	for _, st := range status {
		if st.Error != "" {
			return nil, fmt.Errorf("%s: %s", st.Name, st.Error)
		}
	}
	return cfg, nil
}
