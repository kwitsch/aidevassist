// Command fakelsp is a scripted language server for tests. FAKE_LSP_SCRIPT names a JSON file:
//
//	{"results": {"<method>": <result>}, "initDelayMs": 0, "exitAfterInit": false, "childPidFile": "", "failInit": false,
//	 "stallAfterInit": false, "garbageOn": "<method>"}
//
// Every received message is appended to FAKE_LSP_LOG as one JSON line.
package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
)

type script struct {
	Results       map[string]json.RawMessage `json:"results"`
	InitDelayMs   int                        `json:"initDelayMs"`
	ExitAfterInit bool                       `json:"exitAfterInit"`
	FailInit      bool                       `json:"failInit"`
	ChildPidFile  string                     `json:"childPidFile"`
	// ProgressMs makes the server report work in progress for this long after a document is opened.
	ProgressMs int `json:"progressMs"`
	// StallAfterInit makes the server stop reading once it is initialized; it stays alive.
	StallAfterInit bool `json:"stallAfterInit"`
	// GarbageOn names a method that is answered with a broken frame; the server stays alive.
	GarbageOn string `json:"garbageOn"`
}

// stalled stops the reading of stdin.
var stalled atomic.Bool

type stdio struct{}

func (stdio) Read(p []byte) (int, error) {
	// Sleeping, not blocked for good: the runtime ends a process whose goroutines all wait forever.
	for stalled.Load() {
		time.Sleep(time.Hour)
	}

	return os.Stdin.Read(p)
}

func (stdio) Write(p []byte) (int, error) { return os.Stdout.Write(p) }
func (stdio) Close() error                { return nil }

func main() {
	var sc script

	if path := os.Getenv("FAKE_LSP_SCRIPT"); path != "" {
		if data, err := os.ReadFile(path); err == nil {
			_ = json.Unmarshal(data, &sc)
		}
	}

	logFile := os.Getenv("FAKE_LSP_LOG")

	record := func(method string, params json.RawMessage) {
		if logFile == "" {
			return
		}

		f, err := os.OpenFile(logFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			return
		}
		defer f.Close()

		line, _ := json.Marshal(map[string]any{"method": method, "params": params})
		_, _ = f.Write(append(line, '\n'))
	}

	var conn *lsp.Conn

	conn = lsp.NewConn(stdio{}, func(method string, params json.RawMessage) (any, error) {
		record(method, params)

		if method == sc.GarbageOn {
			_, _ = os.Stdout.WriteString("Content-Length: nope\r\n\r\n")

			return nil, nil
		}

		switch method {
		case "initialized":
			stalled.Store(sc.StallAfterInit)

			return nil, nil
		case "initialize":
			time.Sleep(time.Duration(sc.InitDelayMs) * time.Millisecond)

			if sc.FailInit {
				return nil, &lsp.RPCError{Code: -32001, Message: "init failed on purpose"}
			}

			if sc.ChildPidFile != "" {
				child := exec.Command("sleep", "300")
				if child.Start() == nil {
					_ = os.WriteFile(sc.ChildPidFile, []byte(strconv.Itoa(child.Process.Pid)), 0o600)
				}
			}

			if sc.ExitAfterInit {
				go func() { time.Sleep(50 * time.Millisecond); os.Exit(3) }()
			}

			return map[string]any{"capabilities": map[string]any{}}, nil
		case "textDocument/didOpen":
			if sc.ProgressMs > 0 {
				go func() {
					_ = conn.Notify(context.Background(), "$/progress", map[string]any{"token": "load", "value": map[string]string{"kind": "begin", "title": "loading"}})

					time.Sleep(time.Duration(sc.ProgressMs) * time.Millisecond)

					_ = conn.Notify(context.Background(), "$/progress", map[string]any{"token": "load", "value": map[string]string{"kind": "end"}})
				}()
			}

			return nil, nil
		case "shutdown":
			return nil, nil
		case "exit":
			os.Exit(0)
		}

		if res, ok := sc.Results[method]; ok {
			return res, nil
		}

		return nil, nil
	})

	<-conn.Done()
}
