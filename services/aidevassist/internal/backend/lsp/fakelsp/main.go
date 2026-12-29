// Command fakelsp is a scripted language server for tests. FAKE_LSP_SCRIPT names a JSON file:
//
//		{"results": {"<method>": <result>}, "initDelayMs": 0, "exitAfterInit": false, "childPidFile": "", "failInit": false,
//		 "stallAfterInit": false, "garbageOn": "<method>", "itemResults": {"<method>": {"<name>": <result>}},
//		 "holds": {"<method>": "<path>"}, "progress": "<path>"}
//
//	  - itemResults holds the results of requests that have params.item.name, by that name. They go before results.
//	  - holds makes the answer to a request of a method wait until the file exists. The request is in the log before
//	    the wait, and other requests are answered.
//	  - progress names a file whose new complete lines are the params of $/progress notifications. The server sends
//	    each one and then logs it with the method $/progress.
//
// Every received message is appended to FAKE_LSP_LOG as one JSON line with its method, its params and, as time, the
// microseconds of the Unix time when it arrived.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
)

// pollEvery is the time between two looks at a file that the test writes.
const pollEvery = 10 * time.Millisecond

type script struct {
	Results       map[string]json.RawMessage            `json:"results"`
	ItemResults   map[string]map[string]json.RawMessage `json:"itemResults"`
	Holds         map[string]string                     `json:"holds"`
	Progress      string                                `json:"progress"`
	InitDelayMs   int                                   `json:"initDelayMs"`
	ExitAfterInit bool                                  `json:"exitAfterInit"`
	FailInit      bool                                  `json:"failInit"`
	ChildPidFile  string                                `json:"childPidFile"`
	// ProgressMs makes the server report work in progress for this long after a document is opened.
	ProgressMs int `json:"progressMs"`
	// StallAfterInit makes the server stop reading once it is initialized; it stays alive.
	StallAfterInit bool `json:"stallAfterInit"`
	// GarbageOn names a method that is answered with a broken frame; the server stays alive.
	GarbageOn string `json:"garbageOn"`
}

// result is the scripted answer to a request, null without one.
func (sc *script) result(method string, params json.RawMessage) json.RawMessage {
	var p struct {
		Item struct {
			Name string `json:"name"`
		} `json:"item"`
	}

	if json.Unmarshal(params, &p) == nil {
		if res, ok := sc.ItemResults[method][p.Item.Name]; ok {
			return res
		}
	}

	return sc.Results[method]
}

// hold waits until the file of a method exists.
func (sc *script) hold(method string) {
	path, held := sc.Holds[method]

	for held {
		if _, err := os.Stat(path); err == nil {
			return
		}

		time.Sleep(pollEvery)
	}
}

// follow hands out every new complete line of a file, for as long as the process lives.
func follow(path string, line func(text []byte)) {
	for done := 0; ; time.Sleep(pollEvery) {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}

		for done < len(data) {
			end := bytes.IndexByte(data[done:], '\n')
			if end < 0 {
				break
			}

			line(data[done : done+end])

			done += end + 1
		}
	}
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

	record := func(arrived time.Time, method string, params json.RawMessage) {
		if logFile == "" {
			return
		}

		f, err := os.OpenFile(logFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			return
		}
		defer f.Close()

		line, _ := json.Marshal(map[string]any{"method": method, "params": params, "time": arrived.UnixMicro()})
		_, _ = f.Write(append(line, '\n'))
	}

	var conn *lsp.Conn

	conn = lsp.NewConn(stdio{}, func(method string, params json.RawMessage) (any, error) {
		record(time.Now(), method, params)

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

		sc.hold(method)

		return sc.result(method, params), nil
	})

	if sc.Progress != "" {
		go follow(sc.Progress, func(text []byte) {
			params := json.RawMessage(text)
			if conn.Notify(context.Background(), "$/progress", params) == nil {
				record(time.Now(), "$/progress", params)
			}
		})
	}

	<-conn.Done()
}
