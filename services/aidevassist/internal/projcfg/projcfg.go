// Package projcfg merges the project file (.aidevassist.toml in the session's repository root) into
// the daemon configuration. It enforces the key classes: strict keys are rejected, policy keys that
// loosen the data flow need trust, tuning keys are clamped to the daemon's bounds.
package projcfg

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
)

const maxFileSize = 64 << 10

// Trust answers whether a project file is approved.
type Trust interface {
	Trusted(commonDir, sha256 string) (bool, error)
}

// Error is a rejected project file. Callers answer it with the error code "config".
type Error struct {
	File     string
	Problems []string
}

func (e *Error) Error() string {
	return fmt.Sprintf("%s: %s", e.File, strings.Join(e.Problems, "; "))
}

// Resolve returns the effective configuration for a session. With an empty projectDir it returns
// the daemon configuration alone.
func Resolve(ctx context.Context, cfg *config.Config, trust Trust, git Git, projectDir string) (*api.EffectiveConfig, error) {
	eff := &api.EffectiveConfig{ProjectDir: projectDir}

	for _, k := range config.Keys() {
		eff.Entries = append(eff.Entries, api.ConfigEntry{Key: k.Name, Value: cfg.Get(k.Name), Source: cfg.Source(k.Name), Class: string(k.Class)})
	}

	if projectDir == "" {
		return eff, nil
	}

	var err error

	if eff.Home, err = git.Toplevel(ctx, projectDir); err != nil {
		return nil, err
	}

	if eff.CommonDir, err = git.CommonDir(ctx, projectDir); err != nil {
		return nil, err
	}

	file := filepath.Join(eff.Home, cfg.String("project.file"))

	data, err := readInside(eff.Home, file)
	if errors.Is(err, fs.ErrNotExist) {
		return eff, nil
	}

	if err != nil {
		return nil, &Error{File: file, Problems: []string{err.Error()}}
	}

	sum := sha256.Sum256(data)
	eff.File, eff.FileSHA256 = file, hex.EncodeToString(sum[:])

	tree := map[string]any{}
	if err := toml.Unmarshal(data, &tree); err != nil {
		return nil, &Error{File: file, Problems: []string{err.Error()}}
	}

	m := merger{cfg: cfg, trust: trust, eff: eff}
	m.apply(config.Flatten(tree))

	if len(m.problems) > 0 {
		return nil, &Error{File: file, Problems: m.problems}
	}

	return eff, nil
}

// readInside reads file after checking that it resolves to a regular file below home.
func readInside(home, file string) ([]byte, error) {
	if _, err := os.Lstat(file); err != nil {
		return nil, err
	}

	real, err := filepath.EvalSymlinks(file)
	if err != nil {
		return nil, fmt.Errorf("resolve the file: %w", err)
	}

	if rel, err := filepath.Rel(home, real); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, errors.New("the file resolves to a path outside the repository")
	}

	info, err := os.Stat(real)
	if err != nil {
		return nil, fmt.Errorf("stat the file: %w", err)
	}

	if !info.Mode().IsRegular() || info.Size() > maxFileSize {
		return nil, fmt.Errorf("the file must be a regular file of at most %d bytes", maxFileSize)
	}

	data, err := os.ReadFile(real)
	if err != nil {
		return nil, fmt.Errorf("read the file: %w", err)
	}

	return data, nil
}

type merger struct {
	cfg      *config.Config
	trust    Trust
	eff      *api.EffectiveConfig
	problems []string

	trustChecked bool
	trusted      bool
	trustNote    string
}

func (m *merger) apply(flat map[string]any) {
	names := make([]string, 0, len(flat))
	for name := range flat {
		names = append(names, name)
	}

	sort.Strings(names)

	for _, name := range names {
		k, ok := config.Lookup(name)

		switch {
		case !ok:
			m.reject(name, "unknown key")
		case k.Class == config.Strict:
			m.reject(name, "strict key, set it in the daemon configuration")
		default:
			m.merge(k, flat[name])
		}
	}
}

func (m *merger) reject(name, reason string) {
	m.problems = append(m.problems, name+": "+reason)
}

func (m *merger) merge(k config.Key, raw any) {
	v, err := config.Coerce(k, raw)
	if err != nil {
		m.reject(k.Name, err.Error())

		return
	}

	entry := api.ConfigEntry{Key: k.Name, Value: v, Source: api.SourceProject, Class: string(k.Class)}

	switch k.Class {
	case config.Tuning:
		if clamped, changed := config.Clamp(k, v); changed {
			entry.Value, entry.Requested = clamped, v
			entry.Note = fmt.Sprintf("clamped to %d..%d", k.Min, k.Max)
		}
	case config.Policy:
		if k.Name == "loop.backend" && !contains(m.cfg.Strings("loop.project_may_set"), v.(string)) {
			m.reject(k.Name, fmt.Sprintf("%q is not allowed by loop.project_may_set", v))

			return
		}

		daemon := m.cfg.Get(k.Name)
		if k.IsExternal(v) && v != daemon && m.cfg.Bool("project.require_trust") && !m.isTrusted() {
			entry.Value, entry.Requested, entry.Source = daemon, v, api.SourceProjectUntrusted
			entry.Note = m.trustNote
		}
	}

	for i := range m.eff.Entries {
		if m.eff.Entries[i].Key == k.Name {
			m.eff.Entries[i] = entry
		}
	}
}

// isTrusted asks the trust store once per file. A store that cannot be read counts as no trust.
func (m *merger) isTrusted() bool {
	if !m.trustChecked {
		m.trustChecked = true
		m.trustNote = "not trusted, run `aidevassist trust` in a terminal to approve"

		ok, err := m.trust.Trusted(m.eff.CommonDir, m.eff.FileSHA256)
		if err != nil {
			m.trustNote = "not trusted, the trust store is unreadable: " + err.Error()
		}

		m.trusted = ok && err == nil
	}

	return m.trusted
}

func contains(list []string, s string) bool {
	for _, item := range list {
		if item == s {
			return true
		}
	}

	return false
}
