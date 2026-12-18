// Package trust keeps the store of approved project configuration files. An approval pins the
// SHA-256 of the file, so any change to the file invalidates it.
package trust

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
)

// Entry is the approval of one project file.
type Entry struct {
	SHA256 string    `json:"sha256"`
	Time   time.Time `json:"time"`
	// Keys are the loosened keys the user saw when approving.
	Keys []string `json:"keys"`
}

// Store is the trust store file. Entries are keyed by the repository's git common directory, so an
// approval covers every worktree whose project file has the same content.
type Store struct {
	path string
}

// DefaultPath returns the path of the trust store.
func DefaultPath() (string, error) {
	dir, err := config.StateDir()
	if err != nil {
		return "", err
	}

	return filepath.Join(dir, "trust.json"), nil
}

// Open returns the store at path. The file need not exist.
func Open(path string) *Store { return &Store{path: path} }

// Path returns the store's file path.
func (s *Store) Path() string { return s.path }

// List returns all approvals.
func (s *Store) List() (map[string]Entry, error) {
	entries := map[string]Entry{}

	data, err := os.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return entries, nil
	}

	if err != nil {
		return nil, fmt.Errorf("read trust store: %w", err)
	}

	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, fmt.Errorf("%s: %w", s.path, err)
	}

	return entries, nil
}

// Trusted reports whether the project file with the given hash is approved for the repository.
func (s *Store) Trusted(commonDir, sha256 string) (bool, error) {
	entries, err := s.List()
	if err != nil {
		return false, err
	}

	e, ok := entries[commonDir]

	return ok && sha256 != "" && e.SHA256 == sha256, nil
}

// Grant approves a project file, replacing an earlier approval for the repository.
func (s *Store) Grant(commonDir string, e Entry) error {
	entries, err := s.List()
	if err != nil {
		return err
	}

	entries[commonDir] = e

	return s.write(entries)
}

// Revoke removes the approval for the repository and reports whether there was one.
func (s *Store) Revoke(commonDir string) (bool, error) {
	entries, err := s.List()
	if err != nil {
		return false, err
	}

	if _, ok := entries[commonDir]; !ok {
		return false, nil
	}

	delete(entries, commonDir)

	return true, s.write(entries)
}

func (s *Store) write(entries map[string]Entry) error {
	data, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		return fmt.Errorf("encode trust store: %w", err)
	}

	return config.WriteFileAtomic(s.path, append(data, '\n'))
}
