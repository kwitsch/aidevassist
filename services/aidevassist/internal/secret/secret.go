// Package secret reads access tokens from credential files.
package secret

import (
	"fmt"
	"os"
	"strings"
)

// Read returns the token in the file at path. An empty path means "no token" and yields "".
// A configured file must exist, be non-empty and not be accessible to group or others, like an ssh
// key. Errors never contain the token.
func Read(path string) (string, error) {
	if path == "" {
		return "", nil
	}

	fi, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("read the token file: %w", err)
	}

	if m := fi.Mode().Perm(); m&0o077 != 0 {
		return "", fmt.Errorf("token file %s has mode %04o; it must not be accessible to group or others (chmod 600)", path, m)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read the token file: %w", err)
	}

	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", fmt.Errorf("token file %s is empty", path)
	}

	return token, nil
}
