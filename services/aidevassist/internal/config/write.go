package config

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
)

// Set validates one value against the schema and writes it to the configuration file.
// It creates the file with mode 0600. Comments in an existing file are not preserved.
func Set(path, name, value string) error {
	k, ok := Lookup(name)
	if !ok {
		return fmt.Errorf("%s: unknown key", name)
	}

	v, err := CheckValue(k, value)
	if err != nil {
		return err
	}

	tree, err := readTree(path)
	if err != nil {
		return err
	}

	// A quoted duplicate ("decide.url" = ...) would keep its old value next to the new one.
	removeKey(tree, "", name)

	if err := setPath(tree, strings.Split(name, "."), v); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}

	return writeTree(path, tree)
}

// CheckValue returns the value Set would write for value, in the type of the key, or the error of Set.
func CheckValue(k Key, value string) (any, error) {
	v, err := ParseValue(k, value)
	if err == nil {
		v, err = Coerce(k, v)
	}

	if err == nil {
		err = InRange(k, v)
	}

	if err != nil {
		return nil, fmt.Errorf("%s: %w", k.Name, err)
	}

	return v, nil
}

// Unset removes a key from the configuration file. The key need not be in the schema and other keys may be invalid.
// Comments are not preserved.
func Unset(path, name string) error {
	tree, err := readTree(path)
	if err != nil {
		return err
	}

	if !removeKey(tree, "", name) {
		return fmt.Errorf("%s: not set in %s", name, path)
	}

	return writeTree(path, tree)
}

// removeKey deletes every leaf whose dotted name is name, and the tables this empties. It reports whether it found one.
// The names are those LoadLenient reports, so the nested and the quoted form of a key are both removed.
func removeKey(tree map[string]any, prefix, name string) bool {
	found := false

	for part, v := range tree {
		if sub, ok := v.(map[string]any); ok {
			if removeKey(sub, prefix+part+".", name) {
				found = true

				if len(sub) == 0 {
					delete(tree, part)
				}
			}

			continue
		}

		if displayKey(prefix+part) == name {
			delete(tree, part)

			found = true
		}
	}

	return found
}

// writeTree encodes the tree as TOML and replaces the configuration file with it.
func writeTree(path string, tree map[string]any) error {
	var buf bytes.Buffer

	enc := toml.NewEncoder(&buf)
	enc.Indent = ""

	if err := enc.Encode(tree); err != nil {
		return fmt.Errorf("encode configuration: %w", err)
	}

	return WriteFileAtomic(path, buf.Bytes())
}

func setPath(tree map[string]any, parts []string, v any) error {
	for i, part := range parts[:len(parts)-1] {
		next, ok := tree[part]
		if !ok {
			sub := map[string]any{}
			tree[part] = sub
			tree = sub

			continue
		}

		sub, ok := next.(map[string]any)
		if !ok {
			parent := strings.Join(parts[:i+1], ".")

			return fmt.Errorf("%q in the existing file is not a table; remove it with: aidevassist config unset %s", parent, parent)
		}

		tree = sub
	}

	tree[parts[len(parts)-1]] = v

	return nil
}

// WriteFileAtomic replaces path with data through a temporary file in the same directory.
// The file gets mode 0600, a newly created directory mode 0700. A path that is a symbolic link
// stays one: the file it points to is replaced.
func WriteFileAtomic(path string, data []byte) error {
	path, err := writeTarget(path)
	if err != nil {
		return err
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}

	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("create temporary file: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // fails after the rename, as intended

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()

		return fmt.Errorf("write %s: %w", tmp.Name(), err)
	}

	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close %s: %w", tmp.Name(), err)
	}

	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("replace %s: %w", path, err)
	}

	return nil
}

// writeTarget returns the file that a write to path replaces: path itself, or the file a symbolic
// link at path resolves to. A link whose target does not exist is an error.
func writeTarget(path string) (string, error) {
	target, err := filepath.EvalSymlinks(path)
	if err == nil {
		return target, nil
	}

	if !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("resolve %s: %w", path, err)
	}

	if _, err := os.Lstat(path); err == nil {
		return "", fmt.Errorf("%s is a link to a file that does not exist", path)
	}

	return path, nil
}
