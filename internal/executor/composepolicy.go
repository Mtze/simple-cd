package executor

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Mtze/simple-cd/internal/repoconfig"
)

// composePolicy checks a resolved Compose model (docker compose config
// --format json) before a target agent runs it. It is an allowlist, because
// Compose keeps adding host access under new keys; an unknown key refuses
// the deployment, and a new Compose feature needs a release of the agent.
type composePolicy struct {
	dir        string            // the target directory, symlinks resolved
	registries []string          // allowed image prefixes
	images     []string          // the deployment's own images, pinned by digest
	allow      map[string]string // service => config hash that skips the check
	hashes     map[string]string // service => config hash of this model
}

var (
	topLevelKeys = set("name", "services", "networks", "volumes", "secrets", "configs")
	serviceKeys  = set("image", "command", "entrypoint", "environment", "container_name", "depends_on",
		"healthcheck", "labels", "expose", "ports", "restart", "hostname", "domainname", "networks", "volumes",
		"tmpfs", "secrets", "configs", "profiles", "working_dir", "user", "init", "read_only", "cap_drop",
		"security_opt", "network_mode", "extra_hosts", "dns", "logging", "stop_grace_period", "stop_signal",
		"shm_size", "ulimits", "mem_limit", "cpus", "deploy", "pull_policy", "platform", "tty", "stdin_open", "scale")
	volumeEntryKeys = set("type", "source", "target", "read_only", "bind", "volume", "tmpfs", "consistency")
	bindKeys        = set("create_host_path", "selinux")
	namedVolumeKeys = set("name", "driver", "labels")
	fileObjectKeys  = set("name", "file", "content", "environment")
)

func set(keys ...string) map[string]bool {
	m := map[string]bool{}
	for _, k := range keys {
		m[k] = true
	}
	return m
}

func (p composePolicy) check(m map[string]any) error {
	var errs []error
	add := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }

	for _, k := range sortedKeys(m) {
		if !topLevelKeys[k] && !strings.HasPrefix(k, "x-") {
			add("top-level key %q is not allowed", k)
		}
	}
	for _, name := range sortedKeys(asMap(m["volumes"])) {
		v := asMap(asMap(m["volumes"])[name])
		for _, k := range sortedKeys(v) {
			if !namedVolumeKeys[k] {
				add("volume %q: key %q is not allowed (driver options and external volumes can reach host paths)", name, k)
			}
		}
		if d, _ := v["driver"].(string); d != "" && d != "local" {
			add("volume %q: driver %q is not allowed", name, d)
		}
	}
	for _, name := range sortedKeys(asMap(m["networks"])) {
		n := asMap(asMap(m["networks"])[name])
		if d, _ := n["driver"].(string); d != "" && d != "bridge" {
			add("network %q: driver %q is not allowed", name, d)
		}
	}
	for _, kind := range []string{"secrets", "configs"} {
		for _, name := range sortedKeys(asMap(m[kind])) {
			o := asMap(asMap(m[kind])[name])
			for _, k := range sortedKeys(o) {
				if !fileObjectKeys[k] {
					add("%s %q: key %q is not allowed", kind, name, k)
				}
			}
			if f, ok := o["file"].(string); ok && !p.inside(f) {
				add("%s %q: file %s is outside %s", kind, name, f, p.dir)
			}
		}
	}
	services := asMap(m["services"])
	for _, name := range sortedKeys(services) {
		if h, ok := p.allow[name]; ok && h != "" && h == p.hashes[name] {
			continue // an admin pinned this exact service configuration
		}
		for _, err := range p.service(name, asMap(services[name])) {
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("the Compose file breaks the target agent's Compose policy:\n%w", errors.Join(errs...))
	}
	return nil
}

func (p composePolicy) service(name string, s map[string]any) []error {
	var errs []error
	add := func(format string, a ...any) {
		errs = append(errs, fmt.Errorf("service %q: "+format, append([]any{name}, a...)...))
	}
	for _, k := range sortedKeys(s) {
		if !serviceKeys[k] && !strings.HasPrefix(k, "x-") {
			add("key %q is not allowed", k)
		}
	}
	image, _ := s["image"].(string)
	if image == "" {
		add("needs an image")
	} else if err := p.image(image); err != nil {
		add("%v", err)
	}
	for _, v := range asList(s["volumes"]) {
		vol := asMap(v)
		for _, k := range sortedKeys(vol) {
			if !volumeEntryKeys[k] {
				add("volume key %q is not allowed", k)
			}
		}
		for _, k := range sortedKeys(asMap(vol["bind"])) {
			if !bindKeys[k] {
				add("bind option %q is not allowed", k)
			}
		}
		src, _ := vol["source"].(string)
		switch vol["type"] {
		case "bind":
			if !p.inside(src) {
				add("bind mount %s is outside %s", src, p.dir)
			}
		case "volume", "tmpfs":
		default:
			add("volume type %v is not allowed", vol["type"])
		}
	}
	if nm, ok := s["network_mode"].(string); ok && nm != "none" && nm != "bridge" && !strings.HasPrefix(nm, "service:") {
		add("network_mode %q is not allowed", nm)
	}
	for _, o := range asList(s["security_opt"]) {
		if o != "no-new-privileges" && o != "no-new-privileges:true" {
			add("security_opt %v is not allowed", o)
		}
	}
	if devices := asList(asMap(asMap(asMap(s["deploy"])["resources"])["reservations"])["devices"]); len(devices) > 0 {
		add("device reservations are not allowed")
	}
	for _, kind := range []string{"secrets", "configs"} {
		for _, ref := range asList(s[kind]) {
			if _, ok := ref.(string); !ok && asMap(ref)["source"] == nil {
				add("%s entry %v needs a source", kind, ref)
			}
		}
	}
	return errs
}

// image checks the registry prefix, and that an image of the deployment's
// own repositories is the exact digest the job deploys.
func (p composePolicy) image(ref string) error {
	full := normalizeImage(ref)
	repo := imageRepo(full)
	if !repoconfig.AllowedBy(repo, p.registries) {
		return fmt.Errorf("image %s is not in an allowed registry of this target agent", ref)
	}
	for _, own := range p.images {
		ownFull := normalizeImage(own)
		if imageRepo(ownFull) != repo {
			continue
		}
		_, digest, pinned := strings.Cut(ownFull, "@")
		if pinned && !strings.HasSuffix(full, "@"+digest) || !pinned && ownFull != full {
			return fmt.Errorf("image %s must be %s, the image of this deployment", ref, own)
		}
	}
	return nil
}

// normalizeImage expands Docker's short names: postgres is
// docker.io/library/postgres, user/app is docker.io/user/app.
func normalizeImage(ref string) string {
	first, rest, ok := strings.Cut(ref, "/")
	if !ok {
		return "docker.io/library/" + ref
	}
	if !strings.ContainsAny(first, ".:") && first != "localhost" {
		return "docker.io/" + first + "/" + rest
	}
	return ref
}

// imageRepo strips tag and digest.
func imageRepo(ref string) string {
	ref, _, _ = strings.Cut(ref, "@")
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		ref = ref[:i]
	}
	return ref
}

// inside reports whether p lies inside the target directory after resolving
// symlinks of its longest existing prefix.
func (p composePolicy) inside(target string) bool {
	if !filepath.IsAbs(target) {
		return false
	}
	resolved := resolveExisting(filepath.Clean(target))
	return resolved == p.dir || strings.HasPrefix(resolved, p.dir+string(filepath.Separator))
}

func resolveExisting(p string) string {
	var tail []string
	for cur := p; ; cur = filepath.Dir(cur) {
		if _, err := os.Lstat(cur); err == nil {
			if r, err := filepath.EvalSymlinks(cur); err == nil {
				return filepath.Join(append([]string{r}, tail...)...)
			}
		}
		if cur == filepath.Dir(cur) {
			return p
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
	}
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func asList(v any) []any {
	l, _ := v.([]any)
	return l
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
