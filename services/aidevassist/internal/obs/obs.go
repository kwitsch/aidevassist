// Package obs writes the daemon's JSONL journal. The daemon is its single writer.
package obs

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// Log appends one JSON object per line to a file.
type Log struct {
	path string
	mu   sync.Mutex
}

// Open returns a log for path. An empty path disables the log. The file is created on first write.
func Open(path string) *Log { return &Log{path: path} }

// Write appends entry as one line. It is safe for concurrent use.
func (l *Log) Write(entry any) error {
	if l.path == "" {
		return nil
	}

	data, err := json.Marshal(entry)
	if err != nil {
		return fmt.Errorf("encode journal entry: %w", err)
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	if err := os.MkdirAll(filepath.Dir(l.path), 0o700); err != nil {
		return fmt.Errorf("create journal directory: %w", err)
	}

	f, err := os.OpenFile(l.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("open journal: %w", err)
	}

	if _, err := f.Write(append(data, '\n')); err != nil {
		_ = f.Close()

		return fmt.Errorf("write journal: %w", err)
	}

	return f.Close()
}
