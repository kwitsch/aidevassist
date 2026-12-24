// Package secret reads access tokens from credential files.
package secret

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"syscall"
)

// maxTokenFile bounds the bytes read from a token file.
const maxTokenFile = 64 << 10

// Read returns the token in the file at path. An empty path means "no token" and yields "".
// A configured file must exist, be a regular file, be non-empty and not be accessible to group or
// others, like an ssh key. The file is opened once, and the checks and the read use that handle, so
// the file that passed the checks is the file that is read. Errors contain neither the token nor
// the path, which may be a token set by mistake.
func Read(path string) (string, error) {
	if path == "" {
		return "", nil
	}

	// O_NONBLOCK: opening a named pipe must not wait for a writer.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", fmt.Errorf("read the token file: %w", withoutPath(err))
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("read the token file: %w", withoutPath(err))
	}

	if !fi.Mode().IsRegular() {
		return "", errors.New("the token file is not a regular file")
	}

	if m := fi.Mode().Perm(); m&0o077 != 0 {
		return "", fmt.Errorf("the token file has mode %04o; it must not be accessible to group or others (chmod 600)", m)
	}

	data, err := io.ReadAll(io.LimitReader(f, maxTokenFile+1))
	if err != nil {
		return "", fmt.Errorf("read the token file: %w", withoutPath(err))
	}

	if len(data) > maxTokenFile {
		return "", fmt.Errorf("the token file holds more than %d bytes", maxTokenFile)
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
