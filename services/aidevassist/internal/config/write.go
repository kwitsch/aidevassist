package config

import (
	"bytes"
	"fmt"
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

	v, err := ParseValue(k, value)
	if err == nil {
		v, err = Coerce(k, v)
	}

	if err == nil {
		err = InRange(k, v)
	}

	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}

	tree, err := readTree(path)
	if err != nil {
		return err
	}

	if err := setPath(tree, strings.Split(name, "."), v); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}

	var buf bytes.Buffer

	enc := toml.NewEncoder(&buf)
	enc.Indent = ""

	if err := enc.Encode(tree); err != nil {
		return fmt.Errorf("encode configuration: %w", err)
	}

	return WriteFileAtomic(path, buf.Bytes())
}

func setPath(tree map[string]any, parts []string, v any) error {
	for _, part := range parts[:len(parts)-1] {
		next, ok := tree[part]
		if !ok {
			sub := map[string]any{}
			tree[part] = sub
			tree = sub

			continue
		}

		sub, ok := next.(map[string]any)
		if !ok {
			return fmt.Errorf("%q in the existing file is not a table", part)
		}

		tree = sub
	}

	tree[parts[len(parts)-1]] = v

	return nil
}

// WriteFileAtomic replaces path with data through a temporary file in the same directory.
// The file gets mode 0600, a newly created directory mode 0700.
func WriteFileAtomic(path string, data []byte) error {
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
