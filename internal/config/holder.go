package config

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"reflect"
	"sync"
	"time"
)

// Holder keeps the active configuration and reloads it when the file or a
// project fragment changes. An invalid file never becomes active: the old
// config stays and the error is kept for the admin banner. The same holds
// for every fragment on its own.
type Holder struct {
	path string
	src  FragmentSource

	mu      sync.RWMutex
	cfg     *Config // base plus the accepted fragments
	base    *Config // from the file
	raw     []byte
	lastErr error
	fragErr error             // the fragments could not be listed
	valid   map[string][]byte // last accepted content of every fragment
	status  []FragmentStatus
}

func NewHolder(path string) (*Holder, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	cfg, err := Parse(raw)
	if err != nil {
		return nil, err
	}
	return &Holder{path: path, cfg: cfg, base: cfg, raw: raw}, nil
}

// NewStaticHolder wraps a fixed config, mainly for tests.
func NewStaticHolder(c *Config) *Holder { return &Holder{cfg: c, base: c} }

// UseFragments adds project fragments from src to the configuration. The
// first listing must work, so a server never starts without projects that it
// had before only because the source is unreachable.
func (h *Holder) UseFragments(ctx context.Context, src FragmentSource) error {
	h.src = src
	h.Reload(ctx)
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.fragErr
}

func (h *Holder) Get() *Config {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.cfg
}

// LastError returns what the admin banner shows: the error of the most
// recent failed reload and of every fragment that is not active, or nil.
func (h *Holder) LastError() error {
	h.mu.RLock()
	defer h.mu.RUnlock()
	errs := []error{h.lastErr}
	if h.fragErr != nil {
		errs = append(errs, fmt.Errorf("project fragments: %w", h.fragErr))
	}
	for _, st := range h.status {
		if st.Error != "" {
			errs = append(errs, fmt.Errorf("project fragment %s: %s", st.Name, st.Error))
		}
	}
	return errors.Join(errs...)
}

// Fragments returns the status of every project fragment.
func (h *Holder) Fragments() []FragmentStatus {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.status
}

// Reload reads the file and the fragments again. It compares content instead
// of mtime because ConfigMap updates swap symlinks.
func (h *Holder) Reload(ctx context.Context) {
	if h.path != "" {
		h.reloadFile()
	}
	if h.src == nil {
		return
	}
	frags, err := h.src.List(ctx)

	h.mu.Lock()
	h.fragErr = err
	if err != nil {
		// A failed listing must not look like "all fragments are gone":
		// keep the accepted ones, on top of a base that may have changed.
		slog.Error("listing project fragments failed, keeping the accepted ones", "err", err)
		frags = nil
		for name, data := range h.valid {
			frags = append(frags, Fragment{Name: name, Data: data})
		}
	}
	cfg, status, valid := merge(h.base, frags, h.valid)
	if err != nil {
		status = h.status
	} else if !reflect.DeepEqual(status, h.status) {
		slog.Info("project fragments reloaded", "fragments", len(status), "targets", len(cfg.Targets))
	}
	h.cfg, h.status, h.valid = cfg, status, valid
	h.mu.Unlock()
	if err != nil {
		return
	}

	byName := map[string]FragmentStatus{}
	for _, st := range status {
		byName[st.Name] = st
	}
	for _, f := range frags {
		st := byName[f.Name]
		if f.Accepted == st.Accepted && f.Error == st.Error {
			continue
		}
		if err := h.src.Receipt(ctx, f.Name, st.Accepted, st.Error); err != nil {
			slog.Error("writing the receipt of a project fragment failed", "fragment", f.Name, "err", err)
		}
	}
}

func (h *Holder) reloadFile() {
	raw, err := os.ReadFile(h.path)
	h.mu.Lock()
	defer h.mu.Unlock()
	if err != nil {
		h.lastErr = err
		return
	}
	if bytes.Equal(raw, h.raw) {
		return
	}
	cfg, err := Parse(raw)
	if err != nil {
		h.lastErr = err
		h.raw = raw // don't log the same broken file every tick
		slog.Error("config reload failed, keeping previous config", "err", err)
		return
	}
	h.base, h.raw, h.lastErr = cfg, raw, nil
	if h.src == nil {
		// With fragments the merge that follows swaps the config, so that
		// their projects never disappear for a moment.
		h.cfg = cfg
	}
	slog.Info("config reloaded", "targets", len(cfg.Targets))
}

// Watch polls the file and the fragments until ctx ends.
func (h *Holder) Watch(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			h.Reload(ctx)
		}
	}
}
