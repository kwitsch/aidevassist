// Package rg is the text search backend: it runs ripgrep and returns places in files, never source text.
package rg

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/proc"
)

// maxScan bounds how many matches one search reads. Beyond it the search stops and Total is a lower bound.
const maxScan = 5000

// maxFileSize skips generated blobs.
const maxFileSize = "2M"

// Searcher runs the rg binary.
type Searcher struct {
	// Bin is the rg binary: an absolute path or a name resolved through PATH.
	Bin string
}

// Query is one search. The pattern is a literal string, never a regular expression.
type Query struct {
	// Root is the absolute directory to search; paths of hits are relative to it.
	Root    string
	Pattern string
	// Word only accepts matches that are whole words.
	Word bool
	// Globs narrow the search to files that match one of them (rg glob syntax, relative to Root).
	Globs []string
	// Regex reads Pattern as a regular expression instead of a literal. Only the daemon's own
	// patterns set it; a caller's query is always literal.
	Regex bool
	// Limit is the number of hits to return; further hits are only counted.
	Limit int
	// Skip names the files whose matches are no hits and take no place of the limit; they are
	// counted in Result.Skipped. Nil keeps every match.
	Skip func(rel string) bool
}

// Hit is one matching line.
type Hit struct {
	Path string
	Line int
}

// Result of a search. Hits are ordered by path and line.
type Result struct {
	Hits []Hit
	// Total counts all matches seen; it is a lower bound when Truncated and the scan limit was reached.
	Total     int
	Truncated bool
	// Skipped counts the matches of Total that Query.Skip left out.
	Skipped int
}

type event struct {
	Type string `json:"type"`
	Data struct {
		Path struct {
			Text string `json:"text"`
		} `json:"path"`
		LineNumber int `json:"line_number"`
	} `json:"data"`
}

// Search runs q. A search without matches is a result, not an error.
func (s Searcher) Search(ctx context.Context, q Query) (Result, error) {
	switch {
	case q.Pattern == "":
		return Result{}, errors.New("rg: empty pattern")
	case !filepath.IsAbs(q.Root):
		return Result{}, fmt.Errorf("rg: root %q is not absolute", q.Root)
	}

	args := []string{"--json", "--no-config", "--sort", "path", "--smart-case", "--max-filesize", maxFileSize}
	if !q.Regex {
		args = append(args, "--fixed-strings")
	}

	if q.Word {
		args = append(args, "--word-regexp")
	}

	for _, g := range q.Globs {
		args = append(args, "--glob", g)
	}

	args = append(args, "--regexp", q.Pattern, "--", ".")

	// scanCtx lets us stop rg once enough matches are read without calling that a failure.
	scanCtx, stopScan := context.WithCancel(ctx)
	defer stopScan()

	cmd := exec.CommandContext(scanCtx, s.Bin, args...)
	cmd.Dir = q.Root
	cmd.Env = proc.Env("LC_ALL=C")

	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return Result{}, fmt.Errorf("rg: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return Result{}, fmt.Errorf("rg: start %s: %w", s.Bin, err)
	}

	res, finished, readErr := read(stdout, q, stopScan)

	waitErr := cmd.Wait()

	if err := ctx.Err(); err != nil {
		return Result{}, fmt.Errorf("rg: %w", err)
	}

	if readErr != nil {
		return Result{}, fmt.Errorf("rg: read output: %w", readErr)
	}

	// rg ends every search it finished with a summary: also one without a match (exit 1) and one that
	// could not read some of the files (exit 2). Without the summary rg failed or was killed, and what
	// it found so far is no result, unless the stop was ours, at the scan limit.
	if !finished && scanCtx.Err() == nil {
		if waitErr == nil {
			waitErr = errors.New("ended without a summary")
		}

		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return Result{}, fmt.Errorf("rg: %w: %s", waitErr, msg)
		}

		return Result{}, fmt.Errorf("rg: %w", waitErr)
	}

	return res, nil
}

// read collects the matches of q. finished says that rg printed its summary, the last event of a
// search that ran to its end.
func read(r io.Reader, q Query, stop context.CancelFunc) (res Result, finished bool, err error) {
	dec := json.NewDecoder(r)

	for {
		var ev event
		if err := dec.Decode(&ev); err != nil {
			if errors.Is(err, io.EOF) {
				return res, finished, nil
			}

			// Killing rg at the scan limit cuts the stream; that is not a failure.
			if res.Total >= maxScan {
				return res, finished, nil
			}

			return res, finished, err
		}

		if ev.Type == "summary" {
			finished = true
		}

		if ev.Type != "match" || ev.Data.Path.Text == "" {
			continue
		}

		res.Total++

		switch rel := filepath.Clean(ev.Data.Path.Text); {
		case q.Skip != nil && q.Skip(rel):
			res.Skipped++
		case len(res.Hits) < q.Limit:
			res.Hits = append(res.Hits, Hit{Path: rel, Line: ev.Data.LineNumber})
		default:
			res.Truncated = true
		}

		if res.Total >= maxScan {
			// Behind skipped matches there may be hits that were never read.
			res.Truncated = res.Truncated || res.Total > q.Limit || res.Skipped > 0
			stop()

			// Drain what rg already wrote so Wait does not block.
			_, _ = io.Copy(io.Discard, r)

			return res, finished, nil
		}
	}
}
