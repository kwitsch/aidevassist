package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/record"
)

// debugDir is the name of the record directory in the state directory: the daemon writes it and
// `cli debug` reads it.
const debugDir = "debug"

// cliDebug summarizes the debug records of dir without the daemon.
func cliDebug(dir string) (any, error) {
	if dir == "" {
		state, err := config.StateDir()
		if err != nil {
			return nil, err
		}

		dir = filepath.Join(state, debugDir)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read the debug records: %w", err)
	}

	r := &segmentReader{}
	defer r.close()

	for _, e := range entries {
		if record.IsSegment(e.Name()) {
			r.paths = append(r.paths, filepath.Join(dir, e.Name()))
		}
	}

	return record.Summarize(r)
}

// segmentReader reads files one after another with a line break behind each, so that a file without a
// final one does not spoil the first line of the next. A file that is gone is passed over: the daemon
// removes old segments at any time.
type segmentReader struct {
	paths []string
	file  *os.File
}

func (r *segmentReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}

	for r.file == nil {
		if len(r.paths) == 0 {
			return 0, io.EOF
		}

		f, err := os.Open(r.paths[0])
		r.paths = r.paths[1:]

		if errors.Is(err, fs.ErrNotExist) {
			continue
		}

		if err != nil {
			return 0, err
		}

		r.file = f
	}

	n, err := r.file.Read(p)
	if errors.Is(err, io.EOF) {
		r.close()

		p[0] = '\n'

		return 1, nil
	}

	return n, err
}

func (r *segmentReader) close() {
	if r.file != nil {
		r.file.Close()
		r.file = nil
	}
}
