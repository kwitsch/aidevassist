// Package projcfg merges the project file (.aidevassist.toml in the session's repository root) into
// the daemon configuration. It enforces the key classes: strict keys are rejected, policy keys that
// loosen the data flow need trust, tuning keys are clamped to the daemon's bounds, restrict keys are
// added to the daemon's list.
package projcfg

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/dataclass"
)

const (
	maxFileSize = 64 << 10
	// maxKeyName bounds the bytes of a key name in a problem.
	maxKeyName = 200
)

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
func Resolve(ctx context.Context, cfg *config.Config, trust Trust, git ExecGit, projectDir string) (*api.EffectiveConfig, error) {
	eff := &api.EffectiveConfig{ProjectDir: projectDir}

	for _, k := range config.Keys() {
		eff.Entries = append(eff.Entries, api.ConfigEntry{Key: k.Name, Value: cfg.Get(k.Name), Source: cfg.Source(k.Name), Class: string(k.Class)})
	}

	if projectDir == "" {
		return eff, nil
	}

	var err error

	if eff.Home, eff.CommonDir, err = git.Repo(ctx, projectDir); err != nil {
		return nil, err
	}

	data, flat, err := readTree(cfg, eff.Home)
	if errors.Is(err, fs.ErrNotExist) {
		return eff, nil
	}

	if err != nil {
		return nil, err
	}

	file := projectFile(cfg, eff.Home)
	sum := sha256.Sum256(data)
	eff.File, eff.FileSHA256 = file, hex.EncodeToString(sum[:])

	m := merger{cfg: cfg, trust: trust, eff: eff}
	m.apply(flat)

	if len(m.problems) > 0 {
		return nil, &Error{File: file, Problems: m.problems}
	}

	return eff, nil
}

func projectFile(cfg *config.Config, home string) string {
	return filepath.Join(home, cfg.String("project.file"))
}

// readTree returns the raw bytes and the flattened keys of the project file in home. A missing file
// is fs.ErrNotExist; every other problem is an *Error. Only a missing directory entry is a missing
// file: a link whose target does not exist is a problem, so that the data classes of the tree are
// never dropped for it.
func readTree(cfg *config.Config, home string) (data []byte, flat map[string]any, err error) {
	file := projectFile(cfg, home)

	if _, err := os.Lstat(file); errors.Is(err, fs.ErrNotExist) {
		return nil, nil, fs.ErrNotExist
	}

	data, err = readInside(home, file)
	if err != nil {
		return nil, nil, &Error{File: file, Problems: []string{err.Error()}}
	}

	tree, err := config.ParseTOML(data)
	if err != nil {
		return nil, nil, &Error{File: file, Problems: []string{err.Error()}}
	}

	return data, config.Flatten(tree), nil
}

// Rules returns the data classes of an effective configuration.
func Rules(eff *api.EffectiveConfig) dataclass.Rules {
	list := func(key string) []string {
		e, _ := eff.Entry(key)
		patterns, _ := e.Value.([]string)

		return patterns
	}

	return dataclass.Rules{C2: list("data_classes.c2"), C3: list("data_classes.c3")}
}

// AddRoot adds the data classes of the project file in root to eff, for a call on another working
// tree than eff.Home. Every key of that file outside data_classes is ignored.
func AddRoot(eff *api.EffectiveConfig, cfg *config.Config, root string) error {
	if root == eff.Home {
		return nil
	}

	_, flat, err := readTree(cfg, root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}

	if err != nil {
		return err
	}

	// A value in the place of the table is kept, so that it is refused as an unknown key.
	maps.DeleteFunc(flat, func(name string, _ any) bool {
		return name != "data_classes" && !strings.HasPrefix(name, "data_classes.")
	})

	m := merger{cfg: cfg, eff: eff}
	m.apply(flat)

	if len(m.problems) > 0 {
		return &Error{File: projectFile(cfg, root), Problems: m.problems}
	}

	return nil
}

// readInside reads file after checking that it resolves to a regular file below home.
func readInside(home, file string) ([]byte, error) {
	resolved, err := filepath.EvalSymlinks(file)
	if err != nil {
		return nil, fmt.Errorf("resolve the file: %w", err)
	}

	if rel, err := filepath.Rel(home, resolved); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, errors.New("the file resolves to a path outside the repository")
	}

	info, err := os.Stat(resolved)
	if err != nil {
		return nil, fmt.Errorf("stat the file: %w", err)
	}

	if !info.Mode().IsRegular() || info.Size() > maxFileSize {
		return nil, fmt.Errorf("the file must be a regular file of at most %d bytes", maxFileSize)
	}

	data, err := os.ReadFile(resolved)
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
	for _, name := range slices.Sorted(maps.Keys(flat)) {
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
	m.problems = append(m.problems, displayKey(name)+": "+reason)
}

// displayKey is a key name for a problem, which a terminal prints: cut to maxKeyName bytes and, like
// the names in the problems of the daemon configuration, quoted by strconv.Quote when it holds what
// is not printable, a control character or a line separator for one.
func displayKey(name string) string {
	cut := len(name) > maxKeyName
	if cut {
		end := maxKeyName
		// A character that the cut divides goes as a whole.
		for end > 0 && !utf8.RuneStart(name[end]) {
			end--
		}

		name = name[:end]
	}

	if !utf8.ValidString(name) || strings.ContainsFunc(name, func(r rune) bool { return !unicode.IsPrint(r) }) {
		name = strconv.Quote(name)
	}

	if cut {
		name += "..."
	}

	return name
}

func (m *merger) merge(k config.Key, raw any) {
	v, err := config.Coerce(k, raw)
	if err != nil {
		m.reject(k.Name, err.Error())

		return
	}

	entry := api.ConfigEntry{Key: k.Name, Value: v, Source: api.SourceProject, Class: string(k.Class)}

	switch k.Class {
	case config.Restrict:
		patterns, ok := v.([]string)
		if !ok {
			m.reject(k.Name, "a restrict key must be a list of strings")

			return
		}

		entry.Value, entry.Note = m.union(k.Name, patterns), "added to the daemon's patterns"
	case config.Tuning:
		if clamped, changed := config.Clamp(k, v); changed {
			entry.Value, entry.Requested = clamped, v
			entry.Note = fmt.Sprintf("clamped to %d..%d", k.Min, k.Max)
		}
	case config.Policy:
		// A value that is no string is in no list: it is refused like a backend that is not allowed.
		if backend, _ := v.(string); k.Name == "loop.backend" && !slices.Contains(m.cfg.Strings("loop.project_may_set"), backend) {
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

// union returns the current list of a key plus the patterns not yet in it, in a new slice: the
// current one can be the default of the schema.
func (m *merger) union(name string, patterns []string) []string {
	current, _ := m.eff.Entry(name)
	have, _ := current.Value.([]string)
	out := append([]string{}, have...)

	for _, pattern := range patterns {
		if !slices.Contains(out, pattern) {
			out = append(out, pattern)
		}
	}

	return out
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
