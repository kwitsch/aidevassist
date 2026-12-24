// Package secret reads access tokens from credential files.
package secret

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
)

// Read returns the token in the file at path. An empty path means "no token" and yields "".
// A configured file must exist, be non-empty and not be accessible to group or others, like an ssh
// key. Errors contain neither the token nor the path, which may be a token set by mistake.
func Read(path string) (string, error) {
	if path == "" {
		return "", nil
	}

	fi, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("read the token file: %w", withoutPath(err))
	}

	if m := fi.Mode().Perm(); m&0o077 != 0 {
		return "", fmt.Errorf("the token file has mode %04o; it must not be accessible to group or others (chmod 600)", m)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read the token file: %w", withoutPath(err))
	}

	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", errors.New("the token file is empty")
	}

	return token, nil
}

// withoutPath returns the reason inside a file error, which names the path otherwise.
func withoutPath(err error) error {
	if pathErr, ok := errors.AsType[*fs.PathError](err); ok {
		return pathErr.Err
	}

	return err
}
