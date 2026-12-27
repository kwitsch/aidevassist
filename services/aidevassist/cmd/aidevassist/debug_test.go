package main

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/record"
)

const (
	gateRecord     = `{"v":1,"ts":"2026-12-25T10:00:00Z","tool":"gate","status":200,"ms":10}`
	rejectedRecord = `{"v":1,"ts":"2026-12-25T10:00:01Z","tool":"explore","rejected":true,"ms":0,"response":"no \"lense\""}`
)

func segment(t *testing.T, dir, name, content string) {
	t.Helper()

	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCLIDebugSummarizesEverySegment(t *testing.T) {
	dir := t.TempDir()

	// The first segment ends within a record: only that line is lost.
	segment(t, dir, "calls-20261224T100000Z-1.jsonl", gateRecord+"\n"+gateRecord+"\n"+gateRecord[:30])
	segment(t, dir, "calls-20261225T100000Z-2.jsonl", rejectedRecord+"\n"+gateRecord+"\n")
	segment(t, dir, "notes.txt", gateRecord+"\n")

	// A segment that is gone when it is opened: the name is listed, the file is not there.
	if err := os.Symlink(filepath.Join(dir, "gone"), filepath.Join(dir, "calls-20261225T090000Z-1.jsonl")); err != nil {
		t.Fatal(err)
	}

	t.Setenv("AIDEVASSIST_SOCKET", filepath.Join(t.TempDir(), "none.sock"))

	var got record.Summary
	if err := json.Unmarshal([]byte(mustRun(t, "cli", "debug", "--dir", dir)), &got); err != nil {
		t.Fatal(err)
	}

	if got.Calls["gate"] != 3 || got.Rejected["explore"] != 1 || got.Skipped != 1 || got.P95Ms != 10 {
		t.Errorf("summary = %+v", got)
	}

	table := mustRun(t, "cli", "debug", "--dir", dir, "--format", "table")
	for _, want := range []string{"calls.gate ", "rejected.explore ", `1 "no \"lense\""`, "skipped "} {
		if !strings.Contains(table, want) {
			t.Errorf("the table lacks %q:\n%s", want, table)
		}
	}
}

func TestCLIDebugReadsTheDirectoryOfTheDaemonByDefault(t *testing.T) {
	home(t)

	opts, err := daemonOptions()
	if err != nil {
		t.Fatal(err)
	}

	if code, _, stderr := exec1(t, "cli", "debug"); code != exitFailure || !strings.Contains(stderr, "read the debug records") {
		t.Errorf("no directory: exit %d, stderr %q", code, stderr)
	}

	if err := os.MkdirAll(opts.DebugPath, 0o700); err != nil {
		t.Fatal(err)
	}

	if out := mustRun(t, "cli", "debug"); !strings.Contains(out, `"calls":{}`) || !strings.Contains(out, `"p50Ms":0`) {
		t.Errorf("an empty directory = %s, want an all-zero summary", out)
	}

	segment(t, opts.DebugPath, "calls-20261225T100000Z-1.jsonl", gateRecord+"\n")

	if out := mustRun(t, "cli", "debug"); !strings.Contains(out, `"calls":{"gate":1}`) {
		t.Errorf("summary = %s", out)
	}
}

func TestCLIDebugFailsOnAnUnreadableSegment(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "calls-20261225T100000Z-1.jsonl"), 0o700); err != nil {
		t.Fatal(err)
	}

	if code, stdout, stderr := exec1(t, "cli", "debug", "--dir", dir); code != exitFailure || stdout != "" || stderr == "" {
		t.Errorf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

func TestCLIDebugUsage(t *testing.T) {
	if code, _, stderr := exec1(t, "cli", "debug", "extra"); code != exitUsage || !strings.Contains(stderr, "aidevassist cli debug [--dir <dir>] [--format json|table]") {
		t.Errorf("exit %d, stderr %q", code, stderr)
	}

	if _, stdout, _ := exec1(t, "help"); !strings.Contains(stdout, "cli debug [--dir <dir>] [--format json|table]") {
		t.Errorf("help = %q", stdout)
	}
}

// Unlike the MCP server the CLI reports no refusal: a bad input makes no connection at all.
func TestCLIWithABadInputContactsNoDaemon(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "d.sock")

	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}

	var connections atomic.Int32

	stopped := make(chan struct{})

	go func() {
		defer close(stopped)

		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}

			connections.Add(1)

			_ = conn.Close()
		}
	}()

	withStdin(t, `{"question":"q","txt":"t"}`)

	if code, _, stderr := exec1(t, "cli", "gate", "--socket", socket); code != exitFailure || !strings.Contains(stderr, "txt") {
		t.Errorf("exit %d, stderr %q", code, stderr)
	}

	_ = ln.Close()
	<-stopped

	if n := connections.Load(); n != 0 {
		t.Errorf("%d connections, want none", n)
	}
}
