# Plan: call graph walk, compared with CBM

Goal: a package `internal/graph` that follows callers or callees breadth first over a language server or the shell index and says what is missing, and a test that compares it with `codebase-memory-mcp` (CBM) on this repository. No lens uses the package. The language server client waits for reported work in every question, the shell index gives columns and kinds, and a cut answer of CBM is `truncated`. Step 4a of `docs/external-programs.md`; CBM stays, and step 4b does not start.

Spec: `spec.md` (decided; this plan repeats what an implementer needs).

Conventions for every task:

- Go paths without a prefix are below `services/aidevassist/`; `go` and `golangci-lint` run in that directory. Everything else runs at the top of the checkout. The module path of the repository is `github.com/kwitsch/aidevassist/services/aidevassist`, written `MOD` in import lists below: replace it.
- `PLAN_DIR` in a command is the directory that holds this plan. The file `section3.patch` in it is the production code of task 2.
- Write the test first, see it fail for the stated reason, then implement. While you work run only the tests of the package you touch; before the commit run the checks that the task names.
- The tasks run one after the other in one checkout. Every task ends with exactly one commit on a tree that builds, whose tests pass and that has no lint finding.
- The code of all tasks was built and tested in this order: take it as it is. When something does not build or a test fails, compare your files with the plan first. Then find out whether the code or the test contradicts the text of the task, correct the smallest thing and say so in your answer. Never change an expected value of a test to what the code gives without checking it by hand against the rules in the task.
- Before each commit run `golangci-lint fmt`, which repairs the alignment and the import order. A `//nolint` names its linter and gives the reason.
- golangci-lint analyses a package together with its tests, so what a test of the same task uses is not unused. Do not add something for a later task.
- A loop over the entries of an answer looks at the context at least every 1,024 steps. Do not leave such a look out to save a line.
- The tests need the default `TMPDIR`: a long one breaks the socket paths of the daemon tests.
- In a table or a paragraph of a Markdown file the text to replace is given as a fragment of a long line: replace the fragment, keep the rest of the line.
- `dprint` leaves out `.claude/worktrees`, where this checkout may lie. Its command therefore always gets the option `--excludes-override` with the list of the toolchain section below. To repair formatting run the same command with `fmt` instead of `check`.

## Global Constraints

- New package: `internal/graph`. It imports the standard library and `internal/backend/lsp`, nothing else, and not `os`.
- No code outside of tests imports `internal/graph`.
- No file of `internal/lens`, `internal/config`, `plugins/` or `install/` changes. `go.mod` and `go.sum` do not change. No configuration key is added or removed.
- `internal/graph` starts no goroutine. A walk has one question under way at a time.
- Questions for calls of one walk: at most `200`, the exported constant `graph.MaxRequests`.
- Symbols of one walk: at most `5000`.
- Name of a hit: at most `256` bytes, cut at the start of a character.
- Depth of a walk: at most `3`.
- Steps of a loop over the entries of an answer between two looks at the context: at most `1024`, in the client and in the walk.
- These values are constants. The bound of symbols is an unexported variable, because tests lower it.
- `settleAfterOpen` stays `150` milliseconds. `ScanWindow` stays `200` milliseconds. `ready` polls every `25` milliseconds.
- Title of a workspace that does not load: `Error loading workspace`, compared for equality.
- A walk makes the daemon read and open the file of its start and no other one.
- An answer of a walk is complete as far as the server has loaded the projects, or `Missing` is not zero, or `Walk` returns an error.
- The lenses send the same messages in the same order as before.
- Environment variable of the comparison: `AIDEVASSIST_LIVE_CBM`, the path of a CBM binary. No other one is read by it.
- The comparison never stops a process that it did not start, and no part of it runs side by side.
- Tests are written before the logic they test. No test compares two measured times; a test may check that a wait took at least a given time, or that a call returned long before a far deadline.
- All text, code and commits are in English.
- One pull request. Step 4b of `docs/external-programs.md` is not implemented; step 5 is on `main` already.
- `docs/build/**` of earlier tasks is not changed.
- The documents of the repository get the numbers of the finished comparison only, none of the probes.
- Every commit is made with `git -c user.name=Kwitsch -c user.email=10324063+kwitsch@users.noreply.github.com commit`. Messages have no `Co-authored-by:` trailer, no `Generated with` footer and no `Claude-Session:` line.
- Only the caller pushes, opens pull requests, switches the branch, runs the live test and the comparison with CBM, and starts or stops `codebase-memory-mcp`. No task does that.

## Verification toolchain

- Setup: `pnpm install --frozen-lockfile`, `cd services/aidevassist && go mod download` (two commands in this order)
- Test: `(cd services/aidevassist && go test -count=1 -p 3 ./... && go test -race -count=1 -p 3 -skip TestMapRangesIsLinearInTheLines $(go list ./... | grep -E '/internal/(graph|backend/lsp|backend/shell|backend/cbm|lens|daemon)$')) & go=$!; bats install/test; bats=$?; pnpm --filter build-scripts --filter explore-training test; pnpm=$?; wait "$go" && [ "$bats" = 0 ] && [ "$pnpm" = 0 ]` (the package list comes from go list, because one package exists only from task 3 on. The Go tests run next to the script and workspace tests. TMPDIR must be the default one)
- Lint: `(cd services/aidevassist && go vet ./... && golangci-lint run) && shellcheck install/install.sh .github/scripts/*.sh` (golangci-lint 2.16.0 type-checks and also reports gofmt and goimports)
- Format check: `dprint check --allow-no-files <files> --excludes-override '**/node_modules' '**/pnpm-lock.yaml' '**/*.mjs' '**/*.bats' 'plugins/*/plugin/**'` (Markdown, YAML, JSON, TypeScript and shell; Go formatting is part of Lint)
- Coverage: none

The machine of this run has a processor without AVX2, on which the published binaries of rolldown and oxlint end with an illegal instruction. The build and the tests of the plugin and `pnpm lint` therefore run only in CI, before the merge; no file of the plugin changes. It is also too slow for the fixed time limits of `TestMapRangesIsLinearInTheLines` (`internal/lens`) and `TestTheQueueIsBoundedInBytes` (`internal/record`) under the race detector, on `main` too. The race detector therefore runs here for the packages this plan changes or that use them, without the first of these tests, and in CI for all.

### Task 1: The scripted language server holds answers back and reports progress on demand

Files: change `internal/backend/lsp/fakelsp/main.go`, `internal/backend/lsp/client_test.go`; create `internal/backend/lsp/fakelsp_test.go`.

Consumes: nothing. Produces: `fakelsp.itemResults`, `fakelsp.holds`, `fakelsp.progress`, `fakelsp.time`, `lsptests.helpers`.

New keys of the script and one new field of the log:

| Key           | Type                                     | Meaning                                                                                                                                                                    |
| ------------- | ---------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `itemResults` | method, then name of the item, to result | the result of a request that has `params.item.name`; it goes before `results`                                                                                              |
| `holds`       | method to a path                         | the answer to a request of this method waits until the file exists (poll every 10 ms). The request is in the log before the wait, and other requests are answered          |
| `progress`    | a path                                   | the server reads the file every 10 ms; each new complete line is the JSON params of a `$/progress` notification, which it sends and then logs with the method `$/progress` |
| `time` (log)  | number                                   | the microseconds of the Unix time when the message arrived                                                                                                                 |

The tests below use the client of today, so they fail by what the server does.

**Step 1.** In `internal/backend/lsp/client_test.go` the type `logged` becomes

```go
type logged struct {
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	// Time is when the message arrived, in microseconds of the Unix time.
	Time int64 `json:"time"`
}
```

**Step 2.** Write `internal/backend/lsp/fakelsp_test.go`. Later tests of the package use its helpers.

```go
package lsp_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"MOD/internal/backend/lsp"
)

// item is an entry of the call hierarchy: a function in a file of its own.
func item(name string, line, char int) map[string]any {
	at := map[string]int{"line": line, "character": char}
	place := map[string]any{"start": at, "end": at}

	return map[string]any{"name": name, "kind": 12, "uri": "file:///r/" + name + ".ts", "range": place, "selectionRange": place}
}

// relations is an answer about callers, with the end "from", or about callees, with "to".
func relations(end string, items ...map[string]any) []any {
	out := make([]any, 0, len(items))
	for _, it := range items {
		out = append(out, map[string]any{end: it, "fromRanges": []any{}})
	}

	return out
}

// aside runs something next to the test.
func aside(run func() error) <-chan error {
	done := make(chan error, 1)

	go func() { done <- run() }()

	return done
}

// asking asks a question next to the test.
func asking[A, T any](ask func(context.Context, A) ([]T, error), of A) <-chan error {
	return aside(func() error {
		_, err := ask(context.Background(), of)

		return err
	})
}

// answer asks a question that has an answer.
func answer[A, T any](t *testing.T, ask func(context.Context, A) ([]T, error), of A) []T {
	t.Helper()

	got, err := ask(context.Background(), of)
	if err != nil {
		t.Fatal(err)
	}

	return got
}

// wantWaiting fails when a question has its answer already.
func wantWaiting(t *testing.T, done <-chan error) {
	t.Helper()

	select {
	case err := <-done:
		t.Fatalf("the question has its answer (%v), want it to wait", err)
	case <-time.After(50 * time.Millisecond):
	}
}

// waitLogged waits until the server has n messages of a method in its log.
func waitLogged(t *testing.T, logPath, method string, n int) {
	t.Helper()
	waitUntil(t, func() bool { return count(readLog(t, logPath), method) >= n })
}

func appendTo(t *testing.T, path, text string) {
	t.Helper()

	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	if _, err := f.WriteString(text); err != nil {
		t.Fatal(err)
	}
}

// report lets the server report that a work begins or ends; path is what the script names as progress.
func report(t *testing.T, path, kind, title string) {
	t.Helper()

	line, err := json.Marshal(map[string]any{"token": "w", "value": map[string]string{"kind": kind, "title": title}})
	if err != nil {
		t.Fatal(err)
	}

	appendTo(t, path, string(line)+"\n")
}

func TestTheFakeServerAnswersByItem(t *testing.T) {
	c, dir, _ := startFake(t, map[string]any{
		"results": map[string]any{
			"textDocument/prepareCallHierarchy": []any{item("target", 1, 16)},
			"callHierarchy/incomingCalls":       relations("from", item("any", 3, 0)),
			"callHierarchy/outgoingCalls":       relations("to", item("any", 3, 0)),
		},
		"itemResults": map[string]any{
			"callHierarchy/incomingCalls": map[string]any{"target": relations("from", item("own", 5, 2))},
			"callHierarchy/outgoingCalls": map[string]any{"other": relations("to", item("own", 5, 2))},
		},
	}, nil)
	pos := lsp.Position{Path: filepath.Join(dir, "a.ts")}

	if in := answer(t, c.Incoming, pos); len(in) != 1 || in[0].Name != "own" {
		t.Errorf("incoming = %+v, want the result of the item", in)
	}

	if out := answer(t, c.Outgoing, pos); len(out) != 1 || out[0].Name != "any" {
		t.Errorf("outgoing = %+v, want the result of the method", out)
	}
}

func TestTheFakeServerHoldsAnAnswerBack(t *testing.T) {
	release := filepath.Join(t.TempDir(), "release")
	c, dir, logPath := startFake(t, map[string]any{"holds": map[string]string{"textDocument/references": release}}, nil)
	pos := lsp.Position{Path: filepath.Join(dir, "a.ts")}

	done := asking(c.References, pos)
	waitLogged(t, logPath, "textDocument/references", 1)

	// Other requests are answered meanwhile.
	answer(t, c.Definition, pos)
	wantWaiting(t, done)
	write(t, release, "")

	if err := <-done; err != nil {
		t.Error(err)
	}
}

func TestTheFakeServerReportsProgressOnDemand(t *testing.T) {
	reports := filepath.Join(t.TempDir(), "progress")
	c, dir, logPath := startFake(t, map[string]any{"progress": reports}, nil)

	appendTo(t, reports, `{"token":"w",`)
	time.Sleep(50 * time.Millisecond)

	if n := count(readLog(t, logPath), "$/progress"); n != 0 {
		t.Errorf("%d reports for a line that is not complete", n)
	}

	appendTo(t, reports, `"value":{"kind":"begin","title":"loading"}}`+"\n")
	waitLogged(t, logPath, "$/progress", 1)

	// The first question opens the file and waits for the work.
	done := asking(c.References, lsp.Position{Path: filepath.Join(dir, "a.ts")})

	time.Sleep(300 * time.Millisecond)
	wantWaiting(t, done)
	report(t, reports, "end", "")
	waitLogged(t, logPath, "$/progress", 2)

	if err := <-done; err != nil {
		t.Error(err)
	}
}

func TestTheFakeServerLogsWhenAMessageArrived(t *testing.T) {
	before := time.Now().UnixMicro()
	_, _, logPath := startFake(t, map[string]any{}, nil)

	waitLogged(t, logPath, "initialized", 1)

	for _, e := range readLog(t, logPath) {
		if e.Time < before {
			t.Errorf("%s arrived at %d, want a time from %d on", e.Method, e.Time, before)
		}
	}
}
```

**Step 3.** Run `go test ./internal/backend/lsp -run TestTheFakeServer`. Expected: all four fail: `incoming` is `any`, the held question has its answer, no report arrives within 5 s, and the times are 0.

**Step 4.** `internal/backend/lsp/fakelsp/main.go` becomes

```go
// Command fakelsp is a scripted language server for tests. FAKE_LSP_SCRIPT names a JSON file:
//
//	{"results": {"<method>": <result>}, "initDelayMs": 0, "exitAfterInit": false, "childPidFile": "", "failInit": false,
//	 "stallAfterInit": false, "garbageOn": "<method>", "itemResults": {"<method>": {"<name>": <result>}},
//	 "holds": {"<method>": "<path>"}, "progress": "<path>"}
//
//   - itemResults holds the results of requests that have params.item.name, by that name. They go before results.
//   - holds makes the answer to a request of a method wait until the file exists. The request is in the log before
//     the wait, and other requests are answered.
//   - progress names a file whose new complete lines are the params of $/progress notifications. The server sends
//     each one and then logs it with the method $/progress.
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

	"MOD/internal/backend/lsp"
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
```

**Step 5.** Run `go test ./internal/backend/lsp ./internal/lens ./internal/daemon`. Expected: `ok` three times.

**Step 6.** Checks: `go vet ./... && golangci-lint run`, `go test -race ./internal/backend/lsp`. Commit with the message `Fakelsp: results by item, held answers, progress on demand and times in the log`.

### Task 2: The client waits for reported work and answers from the entries of a walk

Files: change `internal/backend/lsp/client.go`, `internal/backend/lsp/watch.go`, `internal/backend/lsp/language.go`, `internal/backend/lsp/unsent_test.go`, `internal/backend/lsp/client_test.go`; create `internal/backend/lsp/ready_test.go`, `internal/backend/lsp/walk_test.go`, `internal/backend/lsp/state_test.go`.

Consumes: `fakelsp.itemResults`, `fakelsp.holds`, `fakelsp.progress`, `fakelsp.time`, `lsptests.helpers`. Produces: `lsp.Call`, `lsp.ErrGone`, `lsp.Client.Prepare`, `lsp.Client.Callers`, `lsp.Client.Callees`, `lsp.KindFile`, `lsp.KindModule`, `lsp.KindNamespace`, `lsp.KindPackage`, `lsp.KindMethod`, `lsp.KindFunction`, `lsp.KindVariable`.

The production code of this task is `section3.patch`. It passed the tests of the package under the race detector and golangci-lint. What it does, to check the tests against:

- **A telling** is a change that the server is told: everything `report` sends for at least one event, and the `didChange` of `sync`. It raises `telling`, then `told`, sends, sets `opened` to now (unless the notification was not sent), raises `told` again and lowers `telling`. A `didOpen` and the `didClose` of `evict` are none.
- **`ready`** reads `opened` once; when it is set, it waits until 150 ms have passed since it; then it always waits until `progress` is empty; it clears `opened` only when it still is what it read; it returns the error of the context, and the caller then sends nothing.
- **`handle`** keeps a `begin` with the title `Error loading workspace` in `broken`, any other one in `progress`. An `end` removes the token from both. `ready` does not wait for `broken`.
- **`refresh`** returns `the files of the project cannot be listed: <cause>` or `the language server was not told of changed files`. The questions of the lenses ignore it, `Prepare` returns it.
- **`Prepare`**: `refresh`, `sync`, wait until no telling is under way, read `told`, `ready`, once more from the telling on when something was told meanwhile; the error `the language server cannot load the workspace` while `broken` is not empty; then `textDocument/prepareCallHierarchy`. Every entry holds the state: the document of the start and the value of `told`.
- **`Callers` and `Callees`** check the state, wait in `ready`, check it again, send one message with an item that is built from the entry, and check it once more. The reasons of `ErrGone`, in this order: `the language server ended`, `the entry comes from no answer`, `the file of the start was closed`, `files changed`, `the workspace does not load`. An entry that cannot be read (no object, no `uri`, a path above 4,096 bytes) makes the whole answer an error.
- **`Incoming` and `Outgoing`** send what they sent before, fill `Char` and `Kind`, and leave the state zero.

**Step 1.** Write `internal/backend/lsp/ready_test.go`. It compiles with the client of today.

```go
package lsp_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"MOD/internal/backend/lsp"
)

// settle is the time that a server gets to begin its work after an opening or a change.
const settle = 150 * time.Millisecond

// clock is the time now, as the log of the server writes it.
func clock() time.Time { return time.Now().Truncate(time.Microsecond) }

// sentAt returns when the first message of a method reached the server.
func sentAt(t *testing.T, logPath, method string) time.Time {
	t.Helper()

	for _, e := range readLog(t, logPath) {
		if e.Method == method {
			return time.UnixMicro(e.Time)
		}
	}

	t.Fatalf("no %s in the log", method)

	return time.Time{}
}

// seen waits until the client has read n reports of the server. It reads messages in order, and an outline waits for
// no work. The file must be open.
func seen(t *testing.T, c *lsp.Client, logPath, path string, n int) {
	t.Helper()
	waitLogged(t, logPath, "$/progress", n)
	answer(t, c.DocumentSymbols, path)
}

// The end of the wait for one file must not end the wait for another one. A check of the second question alone would
// show nothing: it waits because it opened the file itself.
func TestAQuestionWaitsForAnOpeningNextToAnother(t *testing.T) {
	c, dir, logPath := startFake(t, map[string]any{}, nil)
	a, b := lsp.Position{Path: filepath.Join(dir, "a.ts")}, lsp.Position{Path: filepath.Join(dir, "b.ts")}
	write(t, b.Path, "b")

	first := asking(c.References, a)

	time.Sleep(100 * time.Millisecond)

	before := clock()
	second := asking(c.Definition, b)

	if err := <-first; err != nil {
		t.Fatal(err)
	}

	answer(t, c.Implementation, b)

	if err := <-second; err != nil {
		t.Fatal(err)
	}

	if early := before.Add(settle).Sub(sentAt(t, logPath, "textDocument/implementation")); early > 0 {
		t.Errorf("the third question was sent %v before the server had its time for b.ts", early)
	}
}

func TestAQuestionWaitsForWorkThatIsReportedLater(t *testing.T) {
	reports := filepath.Join(t.TempDir(), "progress")
	c, dir, logPath := startFake(t, map[string]any{"progress": reports}, nil)
	pos := lsp.Position{Path: filepath.Join(dir, "a.ts")}

	answer(t, c.References, pos)
	report(t, reports, "begin", "Loading packages")
	seen(t, c, logPath, pos.Path, 1)

	done := asking(c.References, pos)

	time.Sleep(200 * time.Millisecond)

	if n := count(readLog(t, logPath), "textDocument/references"); n != 1 {
		t.Errorf("%d questions reached the server while it works, want the first one only", n)
	}

	report(t, reports, "end", "")

	if err := <-done; err != nil {
		t.Error(err)
	}
}

func TestAQuestionThatTellsAChangeWaits(t *testing.T) {
	for name, listed := range map[string]bool{"a file that is not open": true, "an open file without a list": false} {
		t.Run(name, func(t *testing.T) {
			c, dir, _ := startFake(t, map[string]any{}, func(s *lsp.Spec) {
				if listed {
					write(t, filepath.Join(s.Root, "b.ts"), "b")

					s.Files = listTS(s.Root)
				}
			})
			pos, changed := lsp.Position{Path: filepath.Join(dir, "a.ts")}, "a.ts"

			if listed {
				changed = "b.ts"
			}

			answer(t, c.References, pos)
			write(t, filepath.Join(dir, changed), "changed, and longer than it was before: 0123456789")
			time.Sleep(lsp.ScanWindow)

			started := time.Now()

			answer(t, c.References, pos)

			if took := time.Since(started); took < settle {
				t.Errorf("the question took %v, want at least %v behind the change", took, settle)
			}
		})
	}
}

func TestNothingIsSentWhenTheContextEndsInTheWait(t *testing.T) {
	c, dir, logPath := startFake(t, map[string]any{"progressMs": 20_000}, nil)
	pos := lsp.Position{Path: filepath.Join(dir, "a.ts")}

	// Whether a message with an ended context goes out is chance, so once would show little.
	for range 10 {
		for name, ask := range map[string]func(context.Context) error{
			"References": func(ctx context.Context) error {
				_, err := c.References(ctx, pos)

				return err
			},
			"Incoming": func(ctx context.Context) error {
				_, err := c.Incoming(ctx, pos)

				return err
			},
		} {
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)

			if err := ask(ctx); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("%s = %v, want the deadline", name, err)
			}

			cancel()
		}
	}

	answer(t, c.DocumentSymbols, pos.Path)

	log := readLog(t, logPath)
	if count(log, "textDocument/references")+count(log, "textDocument/prepareCallHierarchy") != 0 {
		t.Errorf("messages = %v, want no question", methods(log))
	}
}

// gopls reports a workspace that it cannot load as work that ends when the error is repaired.
func TestNoQuestionWaitsForAWorkspaceThatDoesNotLoad(t *testing.T) {
	reports := filepath.Join(t.TempDir(), "progress")
	c, dir, logPath := startFake(t, map[string]any{"progress": reports}, nil)
	a, b := lsp.Position{Path: filepath.Join(dir, "a.ts")}, lsp.Position{Path: filepath.Join(dir, "b.ts")}
	write(t, b.Path, "b")

	answer(t, c.References, a)
	report(t, reports, "begin", "Error loading workspace")
	seen(t, c, logPath, a.Path, 1)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if _, err := c.References(ctx, b); err != nil {
		t.Errorf("a question about a workspace that does not load: %v", err)
	}

	report(t, reports, "end", "")
	seen(t, c, logPath, a.Path, 2)
	answer(t, c.References, a)
}
```

**Step 2.** Run `go test ./internal/backend/lsp -run 'TestAQuestion|TestNothingIsSent|TestNoQuestion'`. Expected with the client of today: `TestAQuestionWaitsForAnOpeningNextToAnother` fails by about 100 ms; `TestAQuestionWaitsForWorkThatIsReportedLater` finds 2 questions; `an open file without a list` fails, while `a file that is not open` passes already; `TestNothingIsSentWhenTheContextEndsInTheWait` finds questions in the log; `TestNoQuestionWaitsForAWorkspaceThatDoesNotLoad` ends with the deadline after 10 s.

**Step 3.** Write `internal/backend/lsp/walk_test.go`:

```go
package lsp_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"MOD/internal/backend/lsp"
)

const (
	prepareMethod  = "textDocument/prepareCallHierarchy"
	incomingMethod = "callHierarchy/incomingCalls"
	outgoingMethod = "callHierarchy/outgoingCalls"
)

// chain is a script with the start f0, its callers f1, f2 and f3, each of the one before, and its callee g1.
func chain(extra map[string]any) map[string]any {
	script := map[string]any{
		"results": map[string]any{prepareMethod: []any{item("f0", 1, 10)}},
		"itemResults": map[string]any{
			incomingMethod: map[string]any{
				"f0": relations("from", item("f1", 2, 3)), "f1": relations("from", item("f2", 4, 5)), "f2": relations("from", item("f3", 0, 7)),
			},
			outgoingMethod: map[string]any{"f0": relations("to", item("g1", 8, 1))},
		},
	}
	maps.Copy(script, extra)

	return script
}

// places writes entries as "name path:line:column/kind".
func places(calls []lsp.Call) string {
	var out []string
	for _, c := range calls {
		out = append(out, fmt.Sprintf("%s %s:%d:%d/%d", c.Name, c.Path, c.Line, c.Char, c.Kind))
	}

	return strings.Join(out, ", ")
}

func wantGone(t *testing.T, err error, reason string) {
	t.Helper()

	if !errors.Is(err, lsp.ErrGone) || err.Error() != lsp.ErrGone.Error()+": "+reason {
		t.Errorf("err = %v, want ErrGone: %s", err, reason)
	}
}

func TestAWalkOverAChain(t *testing.T) {
	c, dir, _ := startFake(t, chain(nil), nil)
	pos := lsp.Position{Path: filepath.Join(dir, "a.ts"), Line: 1}

	start := answer(t, c.Prepare, pos)
	if got := places(start); got != "f0 /r/f0.ts:1:10/12" {
		t.Fatalf("Prepare = %s", got)
	}

	if got := places(answer(t, c.Incoming, pos)); got != "f1 /r/f1.ts:2:3/12" {
		t.Errorf("Incoming = %s", got)
	}

	if got := places(answer(t, c.Callees, start[0])); got != "g1 /r/g1.ts:8:1/12" {
		t.Errorf("Callees = %s", got)
	}

	at := start[0]

	for _, want := range []string{"f1 /r/f1.ts:2:3/12", "f2 /r/f2.ts:4:5/12", "f3 /r/f3.ts:0:7/12"} {
		got := answer(t, c.Callers, at)
		if places(got) != want {
			t.Fatalf("the callers of %s are %q, want %q", at.Name, places(got), want)
		}

		at = got[0]
	}

	if got := answer(t, c.Callers, at); len(got) != 0 {
		t.Errorf("the callers of f3 are %q, want none", places(got))
	}
}

func TestPrepareReturnsEveryItem(t *testing.T) {
	for want, items := range map[string][]any{
		"": {}, "f0 /r/f0.ts:1:10/12, g0 /r/g0.ts:2:0/12": {item("f0", 1, 10), item("g0", 2, 0)},
	} {
		c, dir, _ := startFake(t, map[string]any{"results": map[string]any{prepareMethod: items}}, nil)

		if got := places(answer(t, c.Prepare, lsp.Position{Path: filepath.Join(dir, "a.ts")})); got != want {
			t.Errorf("Prepare = %q, want %q", got, want)
		}
	}
}

func TestAQuestionAboutAnEntryIsOneMessage(t *testing.T) {
	elsewhere := t.TempDir()
	if err := errors.Join(os.Symlink("/etc/hosts", filepath.Join(elsewhere, "link")), syscall.Mkfifo(filepath.Join(elsewhere, "pipe"), 0o600)); err != nil {
		t.Fatal(err)
	}

	var odd []map[string]any

	for _, name := range []string{"missing", "link", "pipe"} {
		it := item(name, 0, 0)
		it["uri"] = "file://" + filepath.Join(elsewhere, name)
		odd = append(odd, it)
	}

	c, dir, logPath := startFake(t, map[string]any{
		"results":     map[string]any{prepareMethod: []any{item("f0", 1, 10)}},
		"itemResults": map[string]any{incomingMethod: map[string]any{"f0": relations("from", odd...)}},
	}, func(s *lsp.Spec) { s.Files = listTS(s.Root) })

	start := answer(t, c.Prepare, lsp.Position{Path: filepath.Join(dir, "a.ts")})
	before := len(readLog(t, logPath))

	// A change that nobody asks about is not looked for.
	write(t, filepath.Join(dir, "new.ts"), "new")
	time.Sleep(lsp.ScanWindow)

	callers := answer(t, c.Callers, start[0])
	if len(callers) != 3 {
		t.Fatalf("callers = %s", places(callers))
	}

	for _, of := range callers {
		answer(t, c.Callers, of)
	}

	answer(t, c.Callees, start[0])

	log := readLog(t, logPath)[before:]
	if want := []string{incomingMethod, incomingMethod, incomingMethod, incomingMethod, outgoingMethod}; !slices.Equal(methods(log), want) {
		t.Fatalf("messages = %v, want %v", methods(log), want)
	}

	var got, want any

	at := `{"start": {"line": 1, "character": 10}, "end": {"line": 1, "character": 10}}`
	text := `{"item": {"name": "f0", "kind": 12, "uri": "file:///r/f0.ts", "range": ` + at + `, "selectionRange": ` + at + `}}`

	if err := errors.Join(json.Unmarshal(log[0].Params, &got), json.Unmarshal([]byte(text), &want)); err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(got, want) {
		t.Errorf("params = %s, want %s", log[0].Params, text)
	}
}

func TestAnEntryThatCannotBeRead(t *testing.T) {
	for name, bad := range map[string]any{
		"no uri": map[string]any{"from": map[string]any{"name": "x"}}, "a number": map[string]any{"from": 7}, "no end": map[string]any{},
		"a path that no file has": map[string]any{"from": map[string]any{"name": "x", "uri": "file:///" + strings.Repeat("d", 4096)}},
	} {
		c, dir, _ := startFake(t, map[string]any{"results": map[string]any{
			prepareMethod: []any{item("f0", 1, 10)}, incomingMethod: append(relations("from", item("f1", 2, 3)), bad),
		}}, nil)
		pos := lsp.Position{Path: filepath.Join(dir, "a.ts")}

		if got := places(answer(t, c.Incoming, pos)); got != "f1 /r/f1.ts:2:3/12" {
			t.Errorf("%s: Incoming = %q, want the other entry", name, got)
		}

		got, err := c.Callers(context.Background(), answer(t, c.Prepare, pos)[0])
		if got != nil || err == nil || err.Error() != incomingMethod+": an entry of the answer cannot be read" {
			t.Errorf("%s: Callers = %q, %v; want an error", name, places(got), err)
		}
	}
}

func TestAnEntryWithoutAState(t *testing.T) {
	c, dir, logPath := startFake(t, chain(nil), nil)
	pos := lsp.Position{Path: filepath.Join(dir, "a.ts")}

	answer(t, c.Prepare, pos)

	built := lsp.Call{Name: "f0", Path: "/r/f0.ts", Line: 1, Char: 10, Kind: lsp.KindFunction}
	_, err := c.Callers(context.Background(), built)
	wantGone(t, err, "the entry comes from no answer")

	if n := count(readLog(t, logPath), incomingMethod); n != 0 {
		t.Errorf("%d questions for an entry without a state", n)
	}

	_, err = c.Callees(context.Background(), answer(t, c.Incoming, pos)[0])
	wantGone(t, err, "the entry comes from no answer")
}

func TestTheFileOfTheStartIsClosedForRoom(t *testing.T) {
	release := filepath.Join(t.TempDir(), "release")
	c, dir, logPath := startFake(t, chain(map[string]any{"holds": map[string]string{incomingMethod: release}}), func(s *lsp.Spec) { s.MaxOpenDocs = 1 })
	write(t, filepath.Join(dir, "b.ts"), "b")

	start := answer(t, c.Prepare, lsp.Position{Path: filepath.Join(dir, "a.ts")})
	done := asking(c.Callers, start[0])

	waitLogged(t, logPath, incomingMethod, 1)
	answer(t, c.Definition, lsp.Position{Path: filepath.Join(dir, "b.ts")})
	write(t, release, "")
	wantGone(t, <-done, "the file of the start was closed")

	_, err := c.Callers(context.Background(), start[0])
	wantGone(t, err, "the file of the start was closed")

	if n := count(readLog(t, logPath), incomingMethod); n != 1 {
		t.Errorf("%d questions, want none behind the first one", n)
	}
}

// The state is looked at behind the wait as well, before anything is sent.
func TestNothingIsSentWhenTheStartIsClosedInTheWait(t *testing.T) {
	reports := filepath.Join(t.TempDir(), "progress")
	c, dir, logPath := startFake(t, chain(map[string]any{"progress": reports}), func(s *lsp.Spec) { s.MaxOpenDocs = 1 })
	a, b := lsp.Position{Path: filepath.Join(dir, "a.ts")}, filepath.Join(dir, "b.ts")
	write(t, b, "b")

	start := answer(t, c.Prepare, a)

	report(t, reports, "begin", "Loading packages")
	seen(t, c, logPath, a.Path, 1)

	callers := asking(c.Callers, start[0])
	wantWaiting(t, callers)
	answer(t, c.DocumentSymbols, b)

	again := asking(c.Prepare, a)

	waitLogged(t, logPath, "textDocument/didOpen", 3)
	wantWaiting(t, again)
	answer(t, c.DocumentSymbols, b)
	report(t, reports, "end", "")

	wantGone(t, <-callers, "the file of the start was closed")
	wantGone(t, <-again, "the file of the start was closed")

	log := readLog(t, logPath)
	if n, m := count(log, prepareMethod), count(log, incomingMethod); n != 1 || m != 0 {
		t.Errorf("%d and %d questions, want the first one only", n, m)
	}
}

func TestTheEndOfTheContextGoesBeforeTheState(t *testing.T) {
	for _, held := range []string{incomingMethod, prepareMethod} {
		release := filepath.Join(t.TempDir(), "release")
		c, dir, logPath := startFake(t, chain(map[string]any{"holds": map[string]string{held: release}}), nil)
		a, b := lsp.Position{Path: filepath.Join(dir, "a.ts")}, filepath.Join(dir, "b.ts")
		write(t, b, "b")
		answer(t, c.DocumentSymbols, b)

		ctx, cancel := context.WithCancel(context.Background())
		done := aside(func() error {
			start, err := c.Prepare(ctx, a)
			if err == nil {
				_, err = c.Callers(ctx, start[0])
			}

			return err
		})

		waitLogged(t, logPath, held, 1)
		write(t, b, "changed and longer")
		answer(t, c.DocumentSymbols, b)
		cancel()

		if err := <-done; !errors.Is(err, context.Canceled) || errors.Is(err, lsp.ErrGone) {
			t.Errorf("%s: %v, want the error of the context", held, err)
		}
	}
}

// Every question uses the file of the start, so another one is closed first.
func TestAQuestionKeepsTheFileOfTheStartOpen(t *testing.T) {
	c, dir, _ := startFake(t, chain(nil), func(s *lsp.Spec) { s.MaxOpenDocs = 2 })
	start := answer(t, c.Prepare, lsp.Position{Path: filepath.Join(dir, "a.ts")})

	for _, name := range []string{"b.ts", "c.ts", "d.ts"} {
		path := filepath.Join(dir, name)
		write(t, path, name)
		answer(t, c.Definition, lsp.Position{Path: path})
		answer(t, c.Callers, start[0])
	}
}

func TestTheFileOfTheStartIsDeleted(t *testing.T) {
	c, dir, _ := startFake(t, chain(nil), func(s *lsp.Spec) {
		write(t, filepath.Join(s.Root, "b.ts"), "b")

		s.Files = listTS(s.Root)
	})
	a := filepath.Join(dir, "a.ts")
	start := answer(t, c.Prepare, lsp.Position{Path: a})

	if err := os.Remove(a); err != nil {
		t.Fatal(err)
	}

	time.Sleep(lsp.ScanWindow)
	answer(t, c.Definition, lsp.Position{Path: filepath.Join(dir, "b.ts")})

	_, err := c.Callers(context.Background(), start[0])
	wantGone(t, err, "the file of the start was closed")

	if _, err := c.Prepare(context.Background(), lsp.Position{Path: a}); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Prepare in a file that is gone = %v", err)
	}
}

func TestAStoppedServerEndsAWalk(t *testing.T) {
	c, dir, _ := startFake(t, chain(nil), nil)
	start := answer(t, c.Prepare, lsp.Position{Path: filepath.Join(dir, "a.ts")})

	c.Stop()

	_, err := c.Callers(context.Background(), start[0])
	wantGone(t, err, "the language server ended")
}

func TestAChangeThatIsToldEndsAWalk(t *testing.T) {
	for name, listed := range map[string]bool{"a new file": true, "an open file": false} {
		for _, held := range []string{"", incomingMethod, prepareMethod} {
			t.Run(name+" "+held, func(t *testing.T) {
				release, extra := filepath.Join(t.TempDir(), "release"), map[string]any{}
				if held != "" {
					extra["holds"] = map[string]string{held: release}
				}

				c, dir, logPath := startFake(t, chain(extra), func(s *lsp.Spec) {
					write(t, filepath.Join(s.Root, "b.ts"), "b")

					if listed {
						s.Files = listTS(s.Root)
					}
				})
				a, b := lsp.Position{Path: filepath.Join(dir, "a.ts")}, lsp.Position{Path: filepath.Join(dir, "b.ts")}
				answer(t, c.Definition, b)

				// change lets another question tell the server of a change.
				change := func() {
					file := "b.ts"
					if listed {
						file = "new.ts"
					}

					write(t, filepath.Join(dir, file), "changed and longer")
					time.Sleep(lsp.ScanWindow)
					answer(t, c.Definition, b)
				}

				if held == prepareMethod {
					done := asking(c.Prepare, a)

					waitLogged(t, logPath, held, 1)
					change()
					write(t, release, "")
					wantGone(t, <-done, "files changed")

					return
				}

				start := answer(t, c.Prepare, a)

				if held == "" {
					change()

					_, err := c.Callers(context.Background(), start[0])
					wantGone(t, err, "files changed")

					return
				}

				done := asking(c.Callers, start[0])

				waitLogged(t, logPath, held, 1)
				change()
				write(t, release, "")
				wantGone(t, <-done, "files changed")
			})
		}
	}
}

func TestPrepareWaitsAgainWhenAChangeIsTold(t *testing.T) {
	reports := filepath.Join(t.TempDir(), "progress")
	c, dir, logPath := startFake(t, chain(map[string]any{"progress": reports}), nil)
	a, b := lsp.Position{Path: filepath.Join(dir, "a.ts")}, lsp.Position{Path: filepath.Join(dir, "b.ts")}
	write(t, b.Path, "b")

	answer(t, c.Definition, b)
	report(t, reports, "begin", "Loading packages")
	seen(t, c, logPath, b.Path, 1)

	var start []lsp.Call

	done := aside(func() (err error) {
		start, err = c.Prepare(context.Background(), a)

		return err
	})

	waitLogged(t, logPath, "textDocument/didOpen", 2)
	time.Sleep(50 * time.Millisecond)

	// An outline tells the change of its file and waits for nothing.
	before := clock()

	write(t, b.Path, "changed and longer")
	answer(t, c.DocumentSymbols, b.Path)
	report(t, reports, "end", "")

	if err := <-done; err != nil {
		t.Fatal(err)
	}

	if early := before.Add(settle).Sub(sentAt(t, logPath, prepareMethod)); early > 0 {
		t.Errorf("Prepare asked %v before the server had its time for the change", early)
	}

	answer(t, c.Callers, start[0])
}

func TestAFailingFileListIsAnErrorOfPrepareOnly(t *testing.T) {
	cause := errors.New("no git")
	c, dir, logPath := startFake(t, chain(nil), func(s *lsp.Spec) {
		s.Files = func(context.Context) ([]string, error) { return nil, cause }
	})
	pos := lsp.Position{Path: filepath.Join(dir, "a.ts")}

	time.Sleep(lsp.ScanWindow)

	if _, err := c.Prepare(context.Background(), pos); !errors.Is(err, cause) || err.Error() != "the files of the project cannot be listed: no git" {
		t.Errorf("Prepare = %v, want the error of the listing", err)
	}

	if n := count(readLog(t, logPath), prepareMethod); n != 0 {
		t.Errorf("%d questions behind the error", n)
	}

	if got := answer(t, c.Incoming, pos); len(got) != 1 {
		t.Errorf("Incoming = %q, want its answer", places(got))
	}
}

func TestCallersWaitForReportedWork(t *testing.T) {
	reports := filepath.Join(t.TempDir(), "progress")
	c, dir, logPath := startFake(t, chain(map[string]any{"progress": reports}), nil)
	pos := lsp.Position{Path: filepath.Join(dir, "a.ts")}
	start := answer(t, c.Prepare, pos)

	report(t, reports, "begin", "Loading packages")
	seen(t, c, logPath, pos.Path, 1)

	for range 10 {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		if _, err := c.Callers(ctx, start[0]); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Callers = %v, want the deadline", err)
		}

		cancel()
	}

	done := asking(c.Callers, start[0])

	time.Sleep(200 * time.Millisecond)

	if n := count(readLog(t, logPath), incomingMethod); n != 0 {
		t.Errorf("%d questions reached the server while it works", n)
	}

	report(t, reports, "end", "")

	if err := <-done; err != nil {
		t.Error(err)
	}
}

const cannotLoad = "the language server cannot load the workspace"

func TestNoWalkInAWorkspaceThatDoesNotLoad(t *testing.T) {
	reports := filepath.Join(t.TempDir(), "progress")
	c, dir, logPath := startFake(t, chain(map[string]any{"progress": reports}), nil)
	pos := lsp.Position{Path: filepath.Join(dir, "a.ts")}
	start := answer(t, c.Prepare, pos)

	report(t, reports, "begin", "Error loading workspace")
	seen(t, c, logPath, pos.Path, 1)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if _, err := c.Prepare(ctx, pos); err == nil || err.Error() != cannotLoad {
		t.Errorf("Prepare = %v, want %q", err, cannotLoad)
	}

	_, err := c.Callers(ctx, start[0])
	wantGone(t, err, "the workspace does not load")

	if n := count(readLog(t, logPath), prepareMethod); n != 1 {
		t.Errorf("%d times asked for a start, want the first time only", n)
	}

	report(t, reports, "end", "")
	seen(t, c, logPath, pos.Path, 2)

	answer(t, c.Callers, start[0])
	answer(t, c.Prepare, pos)
}

func TestTheWorkspaceStopsLoadingWhilePrepareAsks(t *testing.T) {
	dir := t.TempDir()
	reports, release := filepath.Join(dir, "progress"), filepath.Join(dir, "release")
	c, root, logPath := startFake(t, chain(map[string]any{"progress": reports, "holds": map[string]string{prepareMethod: release}}), nil)
	pos := lsp.Position{Path: filepath.Join(root, "a.ts")}

	done := asking(c.Prepare, pos)

	waitLogged(t, logPath, prepareMethod, 1)
	report(t, reports, "begin", "Error loading workspace")
	seen(t, c, logPath, pos.Path, 1)
	write(t, release, "")

	if err := <-done; err == nil || err.Error() != cannotLoad {
		t.Errorf("Prepare = %v, want %q", err, cannotLoad)
	}
}
```

**Step 4.** Write `internal/backend/lsp/state_test.go`, in the package itself:

```go
package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

// countdown is a context that is over after a number of looks at it.
type countdown struct {
	context.Context

	left atomic.Int64
}

func countdownFrom(looks int) *countdown {
	c := &countdown{Context: context.Background()}
	c.left.Store(int64(looks))

	return c
}

func (c *countdown) Err() error {
	if c.left.Add(-1) < 0 {
		return context.Canceled
	}

	return nil
}

// answeredClient returns a client over a pipe, without a process, whose requests answer answers, and a place in a file.
func answeredClient(t *testing.T, answer Handler) (*Client, Position) {
	t.Helper()

	conn, _ := pair(t, answer, nil)
	c := &Client{spec: Spec{MaxOpenDocs: 8}, conn: conn, exited: make(chan struct{}), docs: map[string]*doc{}, progress: map[string]bool{}, broken: map[string]bool{}}
	pos := Position{Path: filepath.Join(t.TempDir(), "a.ts")}

	put(t, pos.Path, "a")

	return c, pos
}

// calledBy answers for one function that has n callers.
func calledBy(n int) Handler {
	entry := func(name string) map[string]any { return map[string]any{"name": name, "kind": KindFunction, "uri": "file:///r/a.ts"} }
	callers := make([]any, n)

	for i := range callers {
		callers[i] = map[string]any{"from": entry(fmt.Sprintf("f%d", i))}
	}

	return func(method string, _ json.RawMessage) (any, error) {
		switch method {
		case "textDocument/prepareCallHierarchy":
			return []any{entry("f")}, nil
		case "callHierarchy/incomingCalls":
			return callers, nil
		}

		return nil, nil
	}
}

// prepared returns the only entry at a place.
func prepared(t *testing.T, c *Client, pos Position) Call {
	t.Helper()

	got, err := c.Prepare(context.Background(), pos)
	if err != nil || len(got) != 1 {
		t.Fatalf("Prepare = %+v, %v; want one entry", got, err)
	}

	return got[0]
}

func TestReadingAnAnswerEndsWithTheContext(t *testing.T) {
	const n = 3 * lookEvery

	c, pos := answeredClient(t, calledBy(n))
	first := prepared(t, c, pos)

	for name, ask := range map[string]func(context.Context) ([]Call, error){
		"a position": func(ctx context.Context) ([]Call, error) { return c.Incoming(ctx, pos) },
		"an entry":   func(ctx context.Context) ([]Call, error) { return c.Callers(ctx, first) },
	} {
		for looks := 0; ; looks++ {
			got, err := ask(countdownFrom(looks))
			if err == nil {
				// One look in ready, and one for every 1,024 entries.
				if len(got) != n || looks < 4 {
					t.Errorf("the callers of %s: %d after %d looks, want %d after 4 or more", name, len(got), looks, n)
				}

				break
			}

			if got != nil || !errors.Is(err, context.Canceled) {
				t.Fatalf("the callers of %s after %d looks: %d, %v; want the error of the context only", name, looks, len(got), err)
			}
		}
	}
}

func TestReadingManyStartsEndsWithTheContext(t *testing.T) {
	const n = 3 * lookEvery

	items := slices.Repeat([]map[string]any{{"name": "f", "kind": KindFunction, "uri": "file:///r/a.ts"}}, n)
	c, pos := answeredClient(t, func(string, json.RawMessage) (any, error) { return items, nil })

	for looks := 0; ; looks++ {
		got, err := c.Prepare(countdownFrom(looks), pos)
		if err == nil {
			// One look in ready, one behind the answer, and one for every 1,024 entries.
			if len(got) != n || looks < 5 {
				t.Errorf("%d entries after %d looks, want %d after 5 or more", len(got), looks, n)
			}

			break
		}

		if got != nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("after %d looks: %d entries, %v; want the error of the context only", looks, len(got), err)
		}
	}
}

// A state from before a change does not hold when it is told, and one that was read meanwhile not behind it.
func TestATellingCountsAtBothEnds(t *testing.T) {
	c, _ := answeredClient(t, nil)
	before := state{doc: &doc{}, told: c.told.Load()}
	end := c.tell()
	during := state{doc: &doc{}, told: c.told.Load()}

	if before.told == during.told {
		t.Error("the beginning of a telling does not count")
	}

	end()

	if err := c.same(during, false); !errors.Is(err, ErrGone) {
		t.Errorf("same = %v, want ErrGone", err)
	}
}

// A question that lies wholly inside of a telling sees it.
func TestATellingUnderWayIsAChange(t *testing.T) {
	var asked atomic.Int64

	called := calledBy(1)
	c, pos := answeredClient(t, func(method string, params json.RawMessage) (any, error) {
		if method == "textDocument/prepareCallHierarchy" {
			asked.Add(1)
		}

		return called(method, params)
	})
	first := prepared(t, c, pos)

	c.telling.Add(1)

	if _, err := c.Callers(context.Background(), first); !errors.Is(err, ErrGone) {
		t.Errorf("Callers during a telling = %v, want ErrGone", err)
	}

	done := start(func() error {
		_, err := c.Prepare(context.Background(), pos)

		return err
	})

	select {
	case err := <-done:
		t.Fatalf("Prepare did not wait for the end of the telling: %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	if n := asked.Load(); n != 1 {
		t.Errorf("%d questions, want none during the telling", n)
	}

	c.telling.Add(-1)

	if err := <-done; err != nil {
		t.Error(err)
	}

	if got, err := c.Callers(context.Background(), first); err != nil || len(got) != 1 {
		t.Errorf("Callers behind it = %+v, %v; want one", got, err)
	}
}

func TestAnErrorOfTheServerIsNotTheEndOfAWalk(t *testing.T) {
	called := calledBy(1)
	c, pos := answeredClient(t, func(method string, params json.RawMessage) (any, error) {
		if method == "callHierarchy/incomingCalls" {
			return nil, &RPCError{Code: -32000, Message: "no package"}
		}

		return called(method, params)
	})

	_, err := c.Callers(context.Background(), prepared(t, c, pos))

	var rpcErr *RPCError
	if !errors.As(err, &rpcErr) || errors.Is(err, ErrGone) {
		t.Errorf("Callers = %v, want the error of the server", err)
	}
}
```

**Step 5.** Run `go vet ./internal/backend/lsp`. Expected: `c.Prepare undefined`, `undefined: lookEvery` and the like: the tests of the steps 3 and 4 do not compile without the new methods.

**Step 6.** Apply the production code. At the top of the checkout:

```bash
patch -p1 --dry-run < "$PLAN_DIR/section3.patch" && patch -p1 < "$PLAN_DIR/section3.patch"
git status --short
```

Expected: `client.go`, `watch.go` and `unsent_test.go` are patched without fuzz and without a rejected part; `git status` shows no `.orig` and no `.rej` file. The patch changes `unsent_test.go` too, because `refresh` returns an error now: `refreshing` discards it explicitly, and `TestFileEventsThatWereNotSentAreSentByTheNextRefresh` expects one behind the notification that was not sent.

**Step 7.** What the patch does not hold:

- `internal/backend/lsp/language.go`: at its end add

  ```go
  // Symbol kinds of the protocol, as far as a walk over the call hierarchy tells them apart.
  const (
  	KindFile      = 1
  	KindModule    = 2
  	KindNamespace = 3
  	KindPackage   = 4
  	KindMethod    = 6
  	KindFunction  = 12
  	KindVariable  = 13
  )
  ```

- `internal/backend/lsp/client.go`: the comments of the new exported names say what the page of the interface says. That of `Call` becomes `// Call is one end of a call relation. Line and Char are 0-based and those of the name, Char in UTF-16 units. It is comparable, and it holds the state of the server that named it, which Callers and Callees go on from.`
- `internal/backend/lsp/unsent_test.go`: in `TestFileEventsThatWereNotSentAreSentByTheNextRefresh` the check of the error names its text:

  ```go
  if err := c.refresh(ended()); err == nil || err.Error() != "the language server was not told of changed files" {
  	t.Errorf("refresh = %v after events that were not sent", err)
  }
  ```

- `internal/backend/lsp/client_test.go`, `TestWaitingForLoadingEndsWithTheContext`: the comment `// The request still goes out when the wait is cut short by the deadline; here the deadline also` and its second line `// ends the request itself.` become `// The deadline cuts the wait short, and no request goes out then.`

**Step 8.** Run `go test ./internal/backend/lsp` and `go test -race -count=3 ./internal/backend/lsp`. Expected: `ok`. Then `go test ./internal/lens ./internal/daemon ./internal/anchor`. Expected: `ok`.

**Step 9.** Show that the tests bite, each change alone and undone again: in `idle` clear `opened` always, see `TestAQuestionWaitsForAnOpeningNextToAnother` fail; in `settled` return right behind the first `ready`, see `TestPrepareWaitsAgainWhenAChangeIsTold` fail; in `entries` replace the condition of the look by `i < 0`, see `TestReadingAnAnswerEndsWithTheContext` fail.

**Step 10.** Checks: `go vet ./... && golangci-lint run`, `go test ./...`; at the top of the checkout `git diff --stat origin/main -- services/aidevassist/internal/lens services/aidevassist/internal/config services/aidevassist/go.mod services/aidevassist/go.sum plugins install` prints nothing. Commit with the message `Language servers: every question waits for reported work, and entries of the call hierarchy can be asked further`.

### Task 3: The walk

Files: create `internal/graph/graph.go`, `internal/graph/follow.go`, `internal/graph/graph_test.go`, `internal/graph/follow_test.go`; change `.golangci.yml`.

Consumes: `lsp.Call`, `lsp.ErrGone`, `lsp.Client.Prepare`, `lsp.Client.Callers`, `lsp.Client.Callees`, `lsp.KindFile`, `lsp.KindModule`, `lsp.KindNamespace`, `lsp.KindPackage`, `lsp.KindMethod`, `lsp.KindFunction`, `lsp.KindVariable`. Produces: `graph.Walk`, `graph.Server`, `graph.Query`, `graph.Direction`, `graph.Result`, `graph.Hit`, `graph.Missing`, `graph.MaxRequests`, `graph.ErrNoFunction`, `graph.ErrRequests`, `graph.ErrSymbols`.

The rules. The expected values of the tests come from them, not from the code:

1. When the context has ended, `Walk` returns its error. Then it asks `Prepare`; its error is that of `Walk`, and no entry is `ErrNoFunction`.
2. `Depth` of 0 or less gives no hits, above 3 it counts as 3. `Requests` below 0 counts as 0, above 200 as 200. There are no defaults.
3. Level 0 are the entries of `Prepare`. They are always asked and are no hits.
4. For each level `h` from 0 to `Depth - 1`: for `h > 0` pick the hits of hop `h` that are followed, in their order; ask the picked symbols one after the other, and before each look at the context, then at the requests; take each answer before the next question; sort the new hits. A level without a picked symbol ends the walk.
5. A symbol is known by path, line, name (the cut one) and whether its kind is File. A new one becomes a hit with the hop `h + 1`. A symbol of level 0 that turns up is a hit too, but is not asked again, so it never counts in `Unasked` either.
6. Order of the hits: hop, code before tests, path, line, name, a script before a function. Paths outside of the root count as no test.
7. `Requests` counts the questions without `Prepare` and without one that ended in `lsp.ErrGone`.
8. What ends a walk early goes into `Ended`: the error of the context (before a question, during one, or while an answer is taken), `ErrRequests`, `ErrSymbols` (a new hit would be the 5,001st), an `lsp.ErrGone`. `Unasked` is the current symbol and the picked ones behind it. `Hop` becomes `h + 1` when it is zero. When several of these hold at one moment, the first one in this order decides. What was taken before stays.
9. While an answer is taken, the context is looked at after every 1,024 entries and not before the first one.
10. Any other error of a question while the context lives: `Failed` up by one, the first one is `Failure`, `Hop` becomes `h + 1` when it is zero, and the walk goes on.
11. The context is looked at before and after each `Follow`. When it has ended, the answer of `Follow` counts for nothing. `Unasked` then counts the picked symbols and, of the others of the level, those for which none of the rows 1 to 4 below holds.

Which entries are followed; the first row that holds decides:

| #   | Entry                                                                                                                        | Followed                         |
| --- | ---------------------------------------------------------------------------------------------------------------------------- | -------------------------------- |
| 1   | the path is empty, or cannot be made relative to the root, or is not local, or a directory in it has the name `node_modules` | no                               |
| 2   | kind File, Module, Namespace or Package                                                                                      | no                               |
| 3   | kind Variable, and the path ends in `.go`                                                                                    | no                               |
| 4   | direction `In`, the path ends in `_test.go`, and the name is that of a Go test function                                      | no, and `Result.Tests` up by one |
| 5   | `Follow` is not nil and says no                                                                                              | no                               |
| 6   | everything else                                                                                                              | yes                              |

An entry that is not followed stays a hit. `Tests` counts in the levels that are picked, so never in the last hop, and also behind the end of the context.

**Step 1.** Write `internal/graph/graph_test.go`:

```go
package graph

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"MOD/internal/backend/lsp"
)

var _ Server = (*lsp.Client)(nil)

// memory is a server with a fixed graph, by the names of the functions. It records each question.
type memory struct {
	start    []lsp.Call
	failing  error // of Prepare
	in, out  map[string][]lsp.Call
	errs     map[string]error
	during   func(name string) // runs while a question is under way
	prepared int
	asked    []string // callees with a ">" in front
}

func (m *memory) Prepare(context.Context, lsp.Position) ([]lsp.Call, error) {
	m.prepared++

	return m.start, m.failing
}

func (m *memory) Callers(_ context.Context, of lsp.Call) ([]lsp.Call, error) {
	m.asked = append(m.asked, of.Name)

	return m.answer(of.Name, m.in)
}

func (m *memory) Callees(_ context.Context, of lsp.Call) ([]lsp.Call, error) {
	m.asked = append(m.asked, ">"+of.Name)

	return m.answer(of.Name, m.out)
}

func (m *memory) answer(name string, calls map[string][]lsp.Call) ([]lsp.Call, error) {
	if m.during != nil {
		m.during(name)
	}

	if err := m.errs[name]; err != nil {
		return nil, err
	}

	return calls[name], nil
}

// at is a function in a file below the root.
func at(rel string, line int, name string) lsp.Call {
	return lsp.Call{Name: name, Path: "/root/" + rel, Line: line, Kind: lsp.KindFunction}
}

// functions returns functions by their names, each in a file of its own: the order of the names is that of the
// paths. One whose name begins with Test is a Go test in a test file.
func functions(names string) []lsp.Call {
	var out []lsp.Call

	for name := range strings.FieldsSeq(names) {
		rel := name + ".go"
		if strings.HasPrefix(name, "Test") {
			rel = name + "_test.go"
		}

		out = append(out, at(rel, 1, name))
	}

	return out
}

// graphOf makes a graph from lists of names.
func graphOf(lists map[string]string) map[string][]lsp.Call {
	out := map[string][]lsp.Call{}
	for name, calls := range lists {
		out[name] = functions(calls)
	}

	return out
}

// callersOf is a server with the start a and these callers.
func callersOf(lists map[string]string) *memory {
	return &memory{start: functions("a"), in: graphOf(lists)}
}

// numbered returns the names f000000, f000001 and so on.
func numbered(n int) string {
	var out strings.Builder
	for i := range n {
		fmt.Fprintf(&out, "f%06d ", i)
	}

	return out.String()
}

// hops writes hits as "name1 other2", with their hops.
func hops(hits []Hit) string {
	out := make([]string, 0, len(hits))
	for _, h := range hits {
		out = append(out, fmt.Sprintf("%s%d", h.Name, h.Hop))
	}

	return strings.Join(out, " ")
}

func walked(ctx context.Context, t *testing.T, m *memory, q Query) Result {
	t.Helper()

	q.Root = "/root"

	res, err := Walk(ctx, m, lsp.Position{}, q)
	if err != nil {
		t.Fatal(err)
	}

	return res
}

// wantWalk compares the hits with their hops, the questions and what is missing.
func wantWalk(ctx context.Context, t *testing.T, m *memory, q Query, hits, asked string, missing Missing) Result {
	t.Helper()

	res := walked(ctx, t, m, q)
	if got := hops(res.Hits); got != hits {
		t.Errorf("hits = %q, want %q", got, hits)
	}

	if got := strings.Join(m.asked, " "); got != asked {
		t.Errorf("asked = %q, want %q", got, asked)
	}

	if res.Missing != missing {
		t.Errorf("missing = %+v, want %+v", res.Missing, missing)
	}

	return res
}

func lower(t *testing.T, limit *int, to int) {
	t.Helper()

	old := *limit
	*limit = to

	t.Cleanup(func() { *limit = old })
}

func TestTheShapesOfAGraph(t *testing.T) {
	for name, c := range map[string]struct {
		graph       map[string]string
		hits, asked string
	}{
		"a chain":                     {map[string]string{"a": "b", "b": "c", "c": "d", "d": "e"}, "b1 c2 d3", "a b c"},
		"a cycle over the start":      {map[string]string{"a": "b", "b": "a"}, "b1 a2", "a b"},
		"a cycle behind the start":    {map[string]string{"a": "b", "b": "c", "c": "b"}, "b1 c2", "a b c"},
		"a function calls itself":     {map[string]string{"a": "a"}, "a1", "a"},
		"a caller calls itself":       {map[string]string{"a": "b", "b": "b"}, "b1", "a b"},
		"a diamond, the smallest hop": {map[string]string{"a": "b c", "b": "d", "c": "d b"}, "b1 c1 d2", "a b c d"},
		"no callers":                  {map[string]string{}, "", "a"},
	} {
		t.Run(name, func(t *testing.T) {
			res := wantWalk(context.Background(), t, callersOf(c.graph), Query{Depth: 3, Requests: 10}, c.hits, c.asked, Missing{})
			if want := len(strings.Fields(c.asked)); res.Requests != want || res.Tests != 0 {
				t.Errorf("%d requests and %d tests, want %d and none", res.Requests, res.Tests, want)
			}

			// The same graph the other way round.
			other := &memory{start: functions("a"), out: graphOf(c.graph)}
			asked := ">" + strings.ReplaceAll(c.asked, " ", " >")
			wantWalk(context.Background(), t, other, Query{Dir: Out, Depth: 3, Requests: 10}, c.hits, asked, Missing{})
		})
	}
}

func TestTheDepth(t *testing.T) {
	for depth, want := range map[int][2]string{
		-1: {"", ""}, 0: {"", ""}, 1: {"b1", "a"}, 2: {"b1 c2", "a b"}, 3: {"b1 c2 d3", "a b c"}, 4: {"b1 c2 d3", "a b c"},
	} {
		m := callersOf(map[string]string{"a": "b", "b": "c", "c": "d", "d": "e"})
		wantWalk(context.Background(), t, m, Query{Depth: depth, Requests: 10}, want[0], want[1], Missing{})
	}
}

func TestTheStart(t *testing.T) {
	over, cancel := context.WithCancel(context.Background())
	cancel()

	broken := errors.New("broken")

	for name, c := range map[string]struct {
		ctx      context.Context
		m        *memory
		want     error
		prepared int
	}{
		"no function":  {context.Background(), &memory{}, ErrNoFunction, 1},
		"an error":     {context.Background(), &memory{start: functions("a"), failing: broken}, broken, 1},
		"no time left": {over, callersOf(nil), context.Canceled, 0},
	} {
		res, err := Walk(c.ctx, c.m, lsp.Position{}, Query{Root: "/root", Depth: 1, Requests: 1})
		if !errors.Is(err, c.want) || res.Hits != nil || c.m.prepared != c.prepared || len(c.m.asked) != 0 {
			t.Errorf("%s: %+v, %v after %d and %d questions; want %v", name, res, err, c.m.prepared, len(c.m.asked), c.want)
		}
	}

	// Both entries are asked. One that turns up as a hit is not asked again.
	two := &memory{start: functions("a b"), in: graphOf(map[string]string{"a": "c", "b": "c a", "c": "d"})}
	wantWalk(context.Background(), t, two, Query{Depth: 2, Requests: 10}, "a1 c1 d2", "a b c", Missing{})
}

func TestWhatTellsSymbolsApart(t *testing.T) {
	script, twice := at("p.sh", 0, "p.sh"), at("x.go", 3, "x")
	script.Kind, twice.Char = lsp.KindFile, 9

	m := &memory{start: functions("a"), in: map[string][]lsp.Call{"a": {
		at("z.go", 3, "x"), at("x.go", 5, "x"), at("x.go", 3, "y"), at("x.go", 3, "x"), at("p.sh", 0, "p.sh"), script, twice,
	}}}

	res := wantWalk(context.Background(), t, m, Query{Depth: 2, Requests: 10}, "p.sh1 p.sh1 x1 y1 x1 x1", "a p.sh x y x x", Missing{})

	want := []lsp.Call{script, at("p.sh", 0, "p.sh"), at("x.go", 3, "x"), at("x.go", 3, "y"), at("x.go", 5, "x"), at("z.go", 3, "x")}
	for i, h := range res.Hits {
		if h.Call != want[i] {
			t.Errorf("hit %d = %+v, want %+v", i, h.Call, want[i])
		}
	}
}

func TestCodeComesBeforeTests(t *testing.T) {
	outside := at("", 1, "outside")
	outside.Path = "/else/a_test.go"

	m := &memory{start: functions("a"), in: map[string][]lsp.Call{"a": {at("b_test.go", 1, "helper"), at("d.go", 1, "d"), outside, at("c.go", 2, "c")}}}
	test := func(rel string) bool { return strings.HasSuffix(rel, "_test.go") }

	wantWalk(context.Background(), t, m, Query{Depth: 2, Requests: 3, Test: test}, "outside1 c1 d1 helper1", "a c d",
		Missing{Hop: 2, Unasked: 1, Ended: ErrRequests})
}

func TestTheRequestsAreBounded(t *testing.T) {
	if MaxRequests != 200 || symbolLimit != 5000 || nameLimit != 256 || maxDepth != 3 || lookEvery != 1024 {
		t.Error("the bounds are not those of the spec")
	}

	// A graph twice as large asks no question more.
	for _, n := range []int{1000, 2000} {
		m := callersOf(map[string]string{"a": numbered(n)})
		res := walked(context.Background(), t, m, Query{Depth: 2, Requests: 201})

		if want := (Missing{Hop: 2, Unasked: n - 199, Ended: ErrRequests}); res.Missing != want || len(res.Hits) != n || res.Requests != 200 || len(m.asked) != 200 {
			t.Errorf("%d callers: %d hits, %d requests, %d questions, missing %+v; want %+v", n, len(res.Hits), res.Requests, len(m.asked), res.Missing, want)
		}
	}

	// All callers are there when nobody asks further.
	m := callersOf(map[string]string{"a": numbered(1000)})
	if res := walked(context.Background(), t, m, Query{Depth: 1, Requests: 1}); len(res.Hits) != 1000 || res.Missing != (Missing{}) {
		t.Errorf("%d hits, missing %+v; want 1000 and nothing", len(res.Hits), res.Missing)
	}

	for _, requests := range []int{0, -1} {
		res := wantWalk(context.Background(), t, callersOf(map[string]string{"a": "b"}), Query{Depth: 2, Requests: requests}, "", "", Missing{Hop: 1, Unasked: 1, Ended: ErrRequests})
		if res.Requests != 0 {
			t.Errorf("%d requests, want none", res.Requests)
		}
	}
}

func TestTheSymbolsAreBounded(t *testing.T) {
	lower(t, &symbolLimit, 3)

	// Reached exactly. Known symbols behind the last new one do not count.
	wantWalk(context.Background(), t, callersOf(map[string]string{"a": "b c d b"}), Query{Depth: 1, Requests: 9}, "b1 c1 d1", "a", Missing{})
	wantWalk(context.Background(), t, callersOf(map[string]string{"a": "b c d e f"}), Query{Depth: 1, Requests: 9}, "b1 c1 d1", "a", Missing{Hop: 1, Unasked: 1, Ended: ErrSymbols})

	// In the middle of the answer about b; c is behind it.
	wantWalk(context.Background(), t, callersOf(map[string]string{"a": "b c", "b": "d e"}), Query{Depth: 2, Requests: 9}, "b1 c1 d2", "a b", Missing{Hop: 2, Unasked: 2, Ended: ErrSymbols})
}

func TestALargeAnswer(t *testing.T) {
	m := callersOf(map[string]string{"a": numbered(100_000)})

	res := walked(context.Background(), t, m, Query{Depth: 3, Requests: 9})
	if want := (Missing{Hop: 1, Unasked: 1, Ended: ErrSymbols}); len(res.Hits) != 5000 || res.Missing != want || res.Requests != 1 {
		t.Errorf("%d hits, %d requests, missing %+v; want 5000, 1 and %+v", len(res.Hits), res.Requests, res.Missing, want)
	}

	same := &memory{start: functions("a"), in: map[string][]lsp.Call{"a": slices.Repeat(functions("b"), 100_000)}}
	wantWalk(context.Background(), t, same, Query{Depth: 1, Requests: 9}, "b1", "a", Missing{})
}

func TestTheLengthOfAName(t *testing.T) {
	x := strings.Repeat("x", 256)

	for name, want := range map[string]string{x: x, x + "x": x, x[:255] + "ä": x[:255], x[:254] + "ä": x[:254] + "ä"} {
		m := &memory{start: functions("a"), in: map[string][]lsp.Call{"a": {at("b.go", 1, name)}}}
		if res := walked(context.Background(), t, m, Query{Depth: 1, Requests: 1}); len(res.Hits) != 1 || res.Hits[0].Name != want {
			t.Errorf("a name of %d bytes becomes %+v, want one of %d bytes", len(name), res.Hits, len(want))
		}
	}

	// Two names on one line that agree up to there are one.
	m := &memory{start: functions("a"), in: map[string][]lsp.Call{"a": {at("b.go", 1, x+"1"), at("b.go", 1, x+"2")}}}
	if res := walked(context.Background(), t, m, Query{Depth: 1, Requests: 1}); len(res.Hits) != 1 {
		t.Errorf("%d hits, want one", len(res.Hits))
	}

	// A start with a long name that calls itself is still the start.
	own := []lsp.Call{at("a.go", 1, x+"1")}
	m = &memory{start: own, in: map[string][]lsp.Call{x + "1": own}}
	wantWalk(context.Background(), t, m, Query{Depth: 2, Requests: 9}, x+"1", x+"1", Missing{})
}

// countdown is a context that is over after a number of looks at it.
type countdown struct {
	context.Context

	left atomic.Int64
}

func countdownFrom(looks int) *countdown {
	c := &countdown{Context: context.Background()}
	c.left.Store(int64(looks))

	return c
}

func (c *countdown) Err() error {
	if c.left.Add(-1) < 0 {
		return context.Canceled
	}

	return nil
}

// The looks are: at the start, before the question about a, before and after Follow for b and for c, before the
// questions about b and about c.
func TestTheContextEndsAtEachLook(t *testing.T) {
	calls := map[string]string{"a": "b c", "b": "d", "c": "e"}
	all := func(context.Context, string) bool { return true }

	if _, err := Walk(countdownFrom(0), callersOf(calls), lsp.Position{}, Query{Root: "/root", Depth: 2, Requests: 9, Follow: all}); !errors.Is(err, context.Canceled) {
		t.Errorf("without a look: %v, want the error of the context", err)
	}

	for looks, c := range []struct {
		hits, asked  string
		hop, unasked int
	}{
		1: {"", "", 1, 1},
		2: {"b1 c1", "a", 2, 2},
		3: {"b1 c1", "a", 2, 2},
		4: {"b1 c1", "a", 2, 2},
		5: {"b1 c1", "a", 2, 2},
		6: {"b1 c1", "a", 2, 2},
		7: {"b1 c1 d2", "a b", 2, 1},
		8: {"b1 c1 d2 e2", "a b c", 0, 0},
	} {
		if looks == 0 {
			continue
		}

		missing := Missing{Hop: c.hop, Unasked: c.unasked}
		if c.hop > 0 {
			missing.Ended = context.Canceled
		}

		t.Run(strconv.Itoa(looks), func(t *testing.T) {
			res := wantWalk(countdownFrom(looks), t, callersOf(calls), Query{Depth: 2, Requests: 9, Follow: all}, c.hits, c.asked, missing)
			if want := len(strings.Fields(c.asked)); res.Requests != want {
				t.Errorf("%d requests, want %d", res.Requests, want)
			}
		})
	}
}

func TestTheContextEndsWhileAnAnswerIsTaken(t *testing.T) {
	ended := Missing{Hop: 1, Unasked: 1, Ended: context.Canceled}

	// Two looks come before the answer.
	for looks, c := range map[int]struct {
		hits    int
		missing Missing
	}{2: {1024, ended}, 3: {2048, ended}, 4: {3000, Missing{}}} {
		m := callersOf(map[string]string{"a": numbered(3000)})

		res := walked(countdownFrom(looks), t, m, Query{Depth: 1, Requests: 9})
		if len(res.Hits) != c.hits || res.Missing != c.missing {
			t.Errorf("after %d looks: %d hits, missing %+v; want %d and %+v", looks, len(res.Hits), res.Missing, c.hits, c.missing)
		}
	}
}

// The looks are: at the start, two while 3,000 entries of Prepare are read, before the first question.
func TestTheContextEndsWhileTheStartsAreRead(t *testing.T) {
	for looks, ended := range map[int]error{1: context.Canceled, 2: context.Canceled, 3: context.Canceled, 4: ErrRequests} {
		m := &memory{start: functions(numbered(3000))}

		wantWalk(countdownFrom(looks), t, m, Query{Depth: 1}, "", "", Missing{Hop: 1, Unasked: 3000, Ended: ended})
	}
}

func TestTheContextEndsAroundAQuestion(t *testing.T) {
	calls := map[string]string{"a": "b c", "b": "d", "c": "e"}
	gone := fmt.Errorf("%w: files changed", lsp.ErrGone)

	for name, c := range map[string]struct {
		err      error // of the question about b
		hits     string
		unasked  int
		requests int
	}{
		"behind an answer":             {nil, "b1 c1 d2", 1, 2},
		"during a question":            {fmt.Errorf("callers: %w", context.Canceled), "b1 c1", 2, 2},
		"with another error":           {errors.New("broken"), "b1 c1", 2, 2},
		"when the state is gone as well": {gone, "b1 c1", 2, 1},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			m := callersOf(calls)
			m.errs = map[string]error{"b": c.err}
			m.during = func(name string) {
				if name == "b" {
					cancel()
				}
			}

			res := wantWalk(ctx, t, m, Query{Depth: 2, Requests: 9}, c.hits, "a b", Missing{Hop: 2, Unasked: c.unasked, Ended: context.Canceled})
			if res.Requests != c.requests {
				t.Errorf("%d requests, want %d", res.Requests, c.requests)
			}
		})
	}
}

func TestAFailedQuestionDoesNotEndTheWalk(t *testing.T) {
	for _, failure := range []error{&lsp.RPCError{Code: -32000, Message: "no package"}, errors.New("broken")} {
		m := callersOf(map[string]string{"a": "b c d", "d": "e", "e": "f"})
		m.errs = map[string]error{"b": failure, "c": errors.New("the second one")}

		res := wantWalk(context.Background(), t, m, Query{Depth: 3, Requests: 9}, "b1 c1 d1 e2 f3", "a b c d e", Missing{Hop: 2, Failed: 2, Failure: failure})
		if res.Requests != 5 {
			t.Errorf("%d requests, want 5", res.Requests)
		}
	}
}

// The hop is the first one that can lack symbols, and what failed is not unasked.
func TestAFailureKeepsItsHopWhenTheWalkEndsLater(t *testing.T) {
	failure := errors.New("broken")
	m := &memory{start: functions("a b"), in: graphOf(map[string]string{"b": "c d e"}), errs: map[string]error{"a": failure}}

	wantWalk(context.Background(), t, m, Query{Depth: 2, Requests: 3}, "c1 d1 e1", "a b c",
		Missing{Hop: 1, Unasked: 2, Ended: ErrRequests, Failed: 1, Failure: failure})
}

func TestAStateThatIsGoneEndsTheWalk(t *testing.T) {
	gone := fmt.Errorf("%w: files changed", lsp.ErrGone)
	m := callersOf(map[string]string{"a": "b c d", "b": "e", "d": "f"})
	m.errs = map[string]error{"c": gone}

	res := wantWalk(context.Background(), t, m, Query{Depth: 3, Requests: 9}, "b1 c1 d1 e2", "a b c", Missing{Hop: 2, Unasked: 2, Ended: gone})
	if res.Requests != 2 {
		t.Errorf("%d requests, want 2: the refused one does not count", res.Requests)
	}
}
```

Write the keys of the table in `TestTheContextEndsAroundAQuestion` as `golangci-lint fmt` aligns them.

**Step 2.** Write `internal/graph/follow_test.go`:

```go
package graph

import (
	"context"
	"slices"
	"testing"

	"MOD/internal/backend/lsp"
)

// next reports whether a walk asks an entry that the start has as a caller or callee, and what it counts as a test.
func next(t *testing.T, dir Direction, c lsp.Call) (asked bool, tests int) {
	t.Helper()

	around := map[string][]lsp.Call{"start": {c}}
	m := &memory{start: []lsp.Call{at("start.go", 0, "start")}, in: around, out: around}

	res := walked(context.Background(), t, m, Query{Dir: dir, Depth: 2, Requests: 9})
	if len(res.Hits) != 1 || res.Hits[0].Call != c || res.Missing != (Missing{}) {
		t.Errorf("%+v: hits %+v, missing %+v; want the entry as the only hit", c, res.Hits, res.Missing)
	}

	return len(m.asked) == 2, res.Tests
}

func TestWhichEntriesAreFollowed(t *testing.T) {
	for _, c := range []struct {
		path string
		kind int
		want bool
	}{
		{"/root/a.go", lsp.KindFunction, true},
		{"/root/a.go", lsp.KindMethod, true},
		{"/root/a.go", 0, true},
		{"/root/my_node_modules/a.ts", lsp.KindFunction, true},
		{"/root/node_modules", lsp.KindFunction, true}, // a file, no directory
		{"/root/a.ts", lsp.KindVariable, true},
		{"", lsp.KindFunction, false},
		{"a.go", lsp.KindFunction, false},
		{"/else/a.go", lsp.KindFunction, false},
		{"/root/../else/a.go", lsp.KindFunction, false},
		{"/root/node_modules/a.ts", lsp.KindFunction, false},
		{"/root/x/node_modules/y/a.ts", lsp.KindFunction, false},
		{"/root/a.sh", lsp.KindFile, false},
		{"/root/a.ts", lsp.KindModule, false},
		{"/root/a.ts", lsp.KindNamespace, false},
		{"/root/a.go", lsp.KindPackage, false},
		{"/root/a.go", lsp.KindVariable, false},
	} {
		for _, dir := range []Direction{In, Out} {
			entry := lsp.Call{Name: "init", Path: c.path, Line: 4, Kind: c.kind}
			if got, tests := next(t, dir, entry); got != c.want || tests != 0 {
				t.Errorf("%q of kind %d, direction %d: followed %v with %d tests, want %v and none", c.path, c.kind, dir, got, tests, c.want)
			}
		}
	}
}

func TestTheNamesOfGoTests(t *testing.T) {
	for name, test := range map[string]bool{
		"Test": true, "TestX": true, "Test_x": true, "Testx": false, "TestMain": true, "Benchmark1": true, "FuzzÄ": true, "ExampleX": true, "Examples": false,
		"helper": false, "aTest": false, "Tes": false,
	} {
		for _, rel := range []string{"a_test.go", "a.go"} {
			for _, dir := range []Direction{In, Out} {
				want := 0
				if test && rel == "a_test.go" && dir == In {
					want = 1
				}

				followed, tests := next(t, dir, at(rel, 3, name))
				if followed != (want == 0) || tests != want {
					t.Errorf("%s in %s, direction %d: followed %v, %d tests; want %d", name, rel, dir, followed, tests, want)
				}
			}
		}
	}
}

// The first row that holds decides, so these are no tests.
func TestARowBeforeTheTests(t *testing.T) {
	variable := at("a_test.go", 3, "TestX")
	variable.Kind = lsp.KindVariable

	for _, c := range []lsp.Call{variable, at("node_modules/a_test.go", 3, "TestX")} {
		if followed, tests := next(t, In, c); followed || tests != 0 {
			t.Errorf("%+v: followed %v, %d tests; want neither", c, followed, tests)
		}
	}
}

// In the last hop nothing is picked, so nothing counts as a test.
func TestTestsOfTheLastHopAreNotCounted(t *testing.T) {
	res := wantWalk(context.Background(), t, callersOf(map[string]string{"a": "TestX"}), Query{Depth: 1, Requests: 9}, "TestX1", "a", Missing{})
	if res.Tests != 0 {
		t.Errorf("%d tests, want none", res.Tests)
	}
}

func TestAScriptBesideAFunctionOfItsName(t *testing.T) {
	script := at("a.sh", 0, "a.sh")
	script.Kind = lsp.KindFile

	m := &memory{start: functions("a"), in: map[string][]lsp.Call{"a": {at("a.sh", 0, "a.sh"), script}, "a.sh": functions("b")}}
	wantWalk(context.Background(), t, m, Query{Depth: 2, Requests: 9}, "a.sh1 a.sh1 b2", "a a.sh", Missing{})
}

func TestAFileThatFollowRefuses(t *testing.T) {
	var seen []string

	follow := func(_ context.Context, rel string) bool {
		seen = append(seen, rel)

		return rel != "d/secret.go"
	}

	m := &memory{start: functions("a"), in: map[string][]lsp.Call{"a": append(functions("b TestX"), at("d/secret.go", 1, "secret"))}}
	res := wantWalk(context.Background(), t, m, Query{Depth: 2, Requests: 9, Follow: follow}, "TestX1 b1 secret1", "a b", Missing{})

	// It is asked behind the other rows only.
	if want := []string{"b.go", "d/secret.go"}; !slices.Equal(seen, want) || res.Tests != 1 {
		t.Errorf("Follow was asked for %q, %d tests; want %q and one", seen, res.Tests, want)
	}
}

func TestTheContextEndsInFollow(t *testing.T) {
	for _, answer := range []bool{true, false} {
		ctx, cancel := context.WithCancel(context.Background())

		// b is picked, c is judged when the time ends, d and the test stand behind it.
		m := callersOf(map[string]string{"a": "b c d zz"})
		m.in["a"] = append(m.in["a"], at("z_test.go", 1, "TestZ"))

		follow := func(_ context.Context, rel string) bool {
			if rel == "c.go" {
				cancel()

				return answer
			}

			return true
		}

		res := wantWalk(ctx, t, m, Query{Depth: 2, Requests: 9, Follow: follow}, "b1 c1 d1 TestZ1 zz1", "a", Missing{Hop: 2, Unasked: 4, Ended: context.Canceled})
		if res.Tests != 1 || res.Requests != 1 {
			t.Errorf("%d tests and %d requests, want one each", res.Tests, res.Requests)
		}

		cancel()
	}
}

func TestAPanicInFollowReachesTheCaller(t *testing.T) {
	defer func() {
		if v := recover(); v != "boom" {
			t.Errorf("recovered %v, want boom", v)
		}
	}()

	follow := func(context.Context, string) bool { panic("boom") }

	walked(context.Background(), t, callersOf(map[string]string{"a": "b"}), Query{Depth: 2, Requests: 9, Follow: follow})
	t.Error("the walk went on")
}
```

**Step 3.** Run `go test ./internal/graph`. Expected: it does not compile, `undefined: Server`.

**Step 4.** Write `internal/graph/graph.go`:

```go
// Package graph follows calls over several hops: breadth first, from one function, over the call hierarchy of a
// language server or of the shell index. An answer is complete as far as the server has loaded the projects, or it
// says what is missing.
package graph

import (
	"cmp"
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"MOD/internal/backend/lsp"
)

// MaxRequests is the largest number of questions for calls of one walk.
const MaxRequests = 200

const (
	maxDepth  = 3
	nameLimit = 256  // bytes of a name
	lookEvery = 1024 // entries of an answer between two looks at the context
)

// symbolLimit bounds the hits of one walk. Only tests change it.
var symbolLimit = 5000

// What Walk returns, or a walk names as the reason of its end.
var (
	// ErrNoFunction is the error of Walk when the server names no function at the start.
	ErrNoFunction = errors.New("no function stands at the start of the walk")
	// ErrRequests ends a walk that has no question left and a symbol to ask.
	ErrRequests = errors.New("the walk used up its requests")
	// ErrSymbols ends a walk in front of the hit above the bound.
	ErrSymbols = errors.New("the walk found more than 5000 symbols")
)

// Server answers the questions of a walk: *lsp.Client and *shell.Handle.
type Server interface {
	// Prepare returns the functions that the name at pos means, none for any other place.
	Prepare(ctx context.Context, pos lsp.Position) ([]lsp.Call, error)
	// Callers and Callees go on from an entry of an earlier answer of the same server. The error is
	// lsp.ErrGone when the state that the entry comes from is gone.
	Callers(ctx context.Context, of lsp.Call) ([]lsp.Call, error)
	Callees(ctx context.Context, of lsp.Call) ([]lsp.Call, error)
}

// Direction says which calls a walk follows.
type Direction int

// The two directions.
const (
	In  Direction = iota // callers
	Out                  // callees
)

// Query is what a walk is asked. It has no defaults: a Depth of 0 gives no hits, and Requests of 0 ends the walk with
// ErrRequests.
type Query struct {
	// Root is absolute. Nothing outside of it is followed.
	Root string
	Dir  Direction
	// Depth is the number of hops, at most 3.
	Depth int
	// Requests bounds the questions for calls, up to MaxRequests.
	Requests int
	// Follow says whether the walk may go on from a file, relative to Root; nil: from every file. Its answer counts for
	// nothing when ctx has ended.
	Follow func(ctx context.Context, rel string) bool
	// Test names the test files: their hits come after those in code and are asked last. nil: no file is a test.
	Test func(rel string) bool
}

// Result holds each symbol once, with its smallest hop, by hop, code before tests, path, line and name.
type Result struct {
	Hits []Hit
	// Requests is the number of questions for calls, without one that ended in lsp.ErrGone.
	Requests int
	// Tests is the number of hits that are Go test functions, whose callers were not asked.
	Tests   int
	Missing Missing
}

// Hit is a symbol of the walk, as the server named it but for a name that was too long.
type Hit struct {
	lsp.Call

	// Hop is the number of calls between it and the start.
	Hop int
}

// Missing says what a walk lacks. Its zero value says that the walk is complete as far as the server has loaded the
// projects.
type Missing struct {
	// Hop is the first hop that can lack symbols. One behind it can have a larger hop than its real one.
	Hop int
	// Unasked counts the symbols whose calls were not asked for, or whose answer was not taken to its end.
	Unasked int
	// Ended is what ended the walk early: the error of the context, lsp.ErrGone, ErrRequests or ErrSymbols.
	Ended error
	// Failed counts the symbols whose question failed, Failure is the first of these errors.
	Failed  int
	Failure error
}

// Walk follows the calls from the function at start, in the goroutine of its caller and with one question at a time.
// The error says that there is no start: ErrNoFunction, that of Prepare, or that of a context that had ended before.
// Whatever goes wrong later is in Missing.
func Walk(ctx context.Context, srv Server, start lsp.Position, q Query) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}

	level, err := srv.Prepare(ctx, start)
	if err != nil {
		return Result{}, err
	}

	if len(level) == 0 {
		return Result{}, ErrNoFunction
	}

	w := &walk{
		q: q, question: srv.Callers, limit: min(max(q.Requests, 0), MaxRequests),
		starts: map[symbol]bool{}, known: map[symbol]bool{}, tests: map[string]bool{},
	}
	if q.Dir == Out {
		w.question = srv.Callees
	}

	for i, c := range level {
		// When the time is over, ask says so before the first question.
		if i > 0 && i%lookEvery == 0 && ctx.Err() != nil {
			break
		}

		w.starts[symbolOf(c)] = true
	}

	last := 0 // where the hits of the last hop begin

	for h := range min(q.Depth, maxDepth) {
		if h > 0 {
			hits := w.res.Hits[last:]
			last = len(w.res.Hits)
			level = w.pick(ctx, h+1, hits)
		}

		if len(level) == 0 {
			break
		}

		w.ask(ctx, h+1, level)
		slices.SortFunc(w.res.Hits[last:], w.compare)

		if w.over() {
			break
		}
	}

	return w.res, nil
}

// symbol is what tells two symbols apart. A script and a function with the name of its file on line 1 are two.
type symbol struct {
	path   string
	line   int
	name   string
	script bool
}

func symbolOf(c lsp.Call) symbol {
	return symbol{path: c.Path, line: c.Line, name: cut(c.Name), script: c.Kind == lsp.KindFile}
}

// cut returns the first 256 bytes of a longer name, without a part of a character. The rest of it does not stay in
// memory.
func cut(name string) string {
	if len(name) <= nameLimit {
		return name
	}

	end := nameLimit
	for end > 0 && !utf8.RuneStart(name[end]) {
		end--
	}

	return strings.Clone(name[:end])
}

// walk is one walk under way.
type walk struct {
	q        Query
	question func(ctx context.Context, of lsp.Call) ([]lsp.Call, error)
	limit    int // of the requests
	starts   map[symbol]bool
	known    map[symbol]bool // the hits
	tests    map[string]bool // the paths of the hits, and whether they are test files
	res      Result
}

// end names what ends the walk. unasked symbols of the level were not asked, or not to the end.
func (w *walk) end(err error, hop, unasked int) {
	w.lack(hop)

	w.res.Missing.Ended, w.res.Missing.Unasked = err, unasked
}

// over reports whether something ended the walk.
func (w *walk) over() bool { return w.res.Missing.Ended != nil }

// lack says that a hop can lack symbols.
func (w *walk) lack(hop int) {
	if w.res.Missing.Hop == 0 {
		w.res.Missing.Hop = hop
	}
}

// ask asks the symbols of a level one after the other and takes the answers; the new hits get the hop.
func (w *walk) ask(ctx context.Context, hop int, level []lsp.Call) {
	for i, of := range level {
		unasked := len(level) - i

		if err := ctx.Err(); err != nil {
			w.end(err, hop, unasked)

			return
		}

		if w.res.Requests == w.limit {
			w.end(ErrRequests, hop, unasked)

			return
		}

		answer, err := w.question(ctx, of)

		gone := errors.Is(err, lsp.ErrGone)
		if !gone {
			w.res.Requests++
		}

		if err == nil {
			if err := w.take(ctx, hop, answer); err != nil {
				w.end(err, hop, unasked)

				return
			}

			continue
		}

		if ended := ctx.Err(); ended != nil {
			err, gone = ended, true
		}

		if gone {
			w.end(err, hop, unasked)

			return
		}

		w.lack(hop)

		if w.res.Missing.Failed++; w.res.Missing.Failed == 1 {
			w.res.Missing.Failure = err
		}
	}
}

// take adds what is new in an answer. An error ends the walk; what was taken before it stays.
func (w *walk) take(ctx context.Context, hop int, answer []lsp.Call) error {
	for i, c := range answer {
		if i > 0 && i%lookEvery == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}

		c.Name = cut(c.Name)

		s := symbolOf(c)
		if w.known[s] {
			continue
		}

		if len(w.res.Hits) >= symbolLimit {
			return ErrSymbols
		}

		w.known[s] = true
		w.res.Hits = append(w.res.Hits, Hit{Call: c, Hop: hop})

		if _, seen := w.tests[c.Path]; !seen && w.q.Test != nil {
			rel, ok := w.q.relative(c.Path)
			w.tests[c.Path] = ok && w.q.Test(rel)
		}
	}

	return nil
}

// compare orders the hits of a hop.
func (w *walk) compare(a, b Hit) int {
	return cmp.Or(
		first(!w.tests[a.Path], !w.tests[b.Path]),
		strings.Compare(a.Path, b.Path),
		cmp.Compare(a.Line, b.Line),
		strings.Compare(a.Name, b.Name),
		first(a.Kind == lsp.KindFile, b.Kind == lsp.KindFile),
	)
}

// first orders what has a property before what has it not.
func first(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return -1
	}

	return 1
}

// relative returns a path relative to the root. ok is false for one that is not below it.
func (q *Query) relative(path string) (rel string, ok bool) {
	if path == "" {
		return "", false
	}

	rel, err := filepath.Rel(q.Root, path)

	return rel, err == nil && filepath.IsLocal(rel)
}
```

**Step 5.** Write `internal/graph/follow.go`:

```go
package graph

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"MOD/internal/backend/lsp"
)

// verdict says whether a walk goes on from an entry, as far as the entry itself tells.
type verdict int

const (
	ends   verdict = iota // nothing calls it, or it lies outside
	goTest                // a Go test function: only the test runner calls it
	open                  // Query.Follow decides
)

// judge looks at an entry. rel is its path relative to the root.
func (q *Query) judge(c lsp.Call) (rel string, v verdict) {
	rel, ok := q.relative(c.Path)
	if !ok || slices.Contains(strings.Split(filepath.Dir(rel), string(filepath.Separator)), "node_modules") {
		return rel, ends
	}

	switch c.Kind {
	case lsp.KindFile, lsp.KindModule, lsp.KindNamespace, lsp.KindPackage:
		return rel, ends
	case lsp.KindVariable:
		// The initializer of a package variable: its callers would be all uses of the variable.
		if strings.HasSuffix(rel, ".go") {
			return rel, ends
		}
	}

	if q.Dir == In && strings.HasSuffix(rel, "_test.go") && isGoTest(c.Name) {
		return rel, goTest
	}

	return rel, open
}

// isGoTest reports whether the test runner of Go takes a function with this name for a test.
func isGoTest(name string) bool {
	for _, prefix := range []string{"Test", "Benchmark", "Fuzz", "Example"} {
		if rest, ok := strings.CutPrefix(name, prefix); ok {
			next, _ := utf8.DecodeRuneInString(rest)

			return rest == "" || !unicode.IsLower(next)
		}
	}

	return false
}

// pick returns the hits of the last hop that are asked for the next one, in their order, and counts the tests. When
// the context ends it returns none: the picked ones are unasked then, and with them those that only Follow could
// have refused.
func (w *walk) pick(ctx context.Context, hop int, hits []Hit) []lsp.Call {
	var (
		picked []lsp.Call
		ended  error
	)

	for _, hit := range hits {
		rel, v := w.q.judge(hit.Call)
		if v == goTest {
			w.res.Tests++
		}

		if v != open || w.starts[symbolOf(hit.Call)] {
			continue
		}

		if ended == nil && w.q.Follow != nil {
			var follow bool

			if ended = ctx.Err(); ended == nil {
				follow = w.q.Follow(ctx, rel)
				ended = ctx.Err()
			}

			if ended == nil && !follow {
				continue
			}
		}

		picked = append(picked, hit.Call)
	}

	if ended != nil {
		w.end(ended, hop, len(picked))

		return nil
	}

	return picked
}
```

**Step 6.** `.golangci.yml`, rule `wrapper`: behind the entry of `internal/lens` add

```yaml
- pkg: github.com/kwitsch/aidevassist/services/aidevassist/internal/graph
  desc: the session wrapper must not import domain packages
```

**Step 7.** Run `go test -race ./internal/graph`. Expected: `ok`.

**Step 8.** Show that the rule of the linter bites: add `_ "MOD/internal/graph"` with a comment line in front of it (without one, revive reports the line instead of depguard) to the imports of a file of `internal/front`, run `golangci-lint run ./internal/front/...`, see the finding of `depguard`, and undo it.

**Step 9.** Checks: `go vet ./... && golangci-lint run`, `go test ./...`; `go list -f '{{join .Imports "\n"}}' ./internal/graph` names of this module only `internal/backend/lsp`, and not `os`; at the top of the checkout `git grep -nE '^\s+go |go func|wg\.Go' -- services/aidevassist/internal/graph ':!*_test.go'` prints nothing (run it after `git add`). Commit with the message `Graph: a walk over callers and callees that says what is missing, not in use yet`.

### Task 4: The shell index names column and kind, and its entries can be asked further

Files: change `internal/backend/shell/answer.go`, `internal/backend/shell/answer_test.go`, `internal/backend/shell/reference_test.go`; create `internal/backend/shell/walk_test.go`.

Consumes: `graph.Walk`, `graph.Server`, `graph.Query`, `graph.MaxRequests`, `lsp.Call`, `lsp.KindFile`, `lsp.KindFunction`, `lsp.KindVariable`. Produces: `shell.Handle.Prepare`, `shell.Handle.Callers`, `shell.Handle.Callees`.

- A function in an answer has the column of its name and the kind Function. A script has the kind File, its base name, the line 0 and the column 0.
- What tells two callers apart is file, line, name and whether it is a script. So a script and a function with the name of its file on line 1 are two entries, the script first. The evidence of the lenses does not change: `finishEvidence` shows such a pair once.
- `Prepare` returns one entry when a function name stands at the place, by the rules of `Incoming`: a definition, or a call, also of a command without a definition. The entry has the name, the place that was asked and the kind Function. For a variable and any other place it returns nothing and no error.
- A start in a file that is not in the index of the root first gives the error that it gives today (a syntax error, unreadable, excluded). When it can be read, the error is `<rel> is not among the files that git lists`, because the calls in it would be missing in the next hop.
- `Callers` and `Callees` answer as `Incoming` and `Outgoing` do at the place of the entry.

**Step 1.** `internal/backend/shell/answer_test.go`: the comment and the third check of `TestCallersAndCalleesHoldNoEntryTwice` change:

- `// Path, line and name tell the ends of a call apart, so two that share them are one entry.` becomes `// Path, line, name and whether it is a script tell the ends of a call apart, so two that share them are one entry.`
- `// The script and its function b.sh are both b.sh on line 1; x is another one.` becomes `// The script and its function b.sh are both b.sh on line 1, and they are two entries; x is another one.`
- `wantCalls(t, h, "b.sh", "|k()", "b.sh b.sh:0, x b.sh:0", "")` becomes `wantCalls(t, h, "b.sh", "|k()", "b.sh b.sh:0, b.sh b.sh:0, x b.sh:0", "")`

**Step 2.** `internal/backend/shell/reference_test.go`: the plain implementation writes the kind behind each caller and callee. A script (`01`) sorts before a function (`12`) of the same name.

- In `around` the two returns become

  ```go
  return fmt.Sprintf("%s:%06d %s %02d", f.rel, m.line, f.facts.names[m.name], lsp.KindFunction)
  ```

  and

  ```go
  return fmt.Sprintf("%s:%06d %s %02d", f.rel, 0, path.Base(f.rel), lsp.KindFile)
  ```

- In `callees` the line with `Sprintf` becomes

  ```go
  out = append(out, fmt.Sprintf("%s:%06d %s %02d", p.files[target.file].rel, t.line, p.name(target), lsp.KindFunction))
  ```

- In `compare`, in the loop over `list`, the line becomes

  ```go
  got = append(got, fmt.Sprintf("%s:%06d %s %02d", strings.TrimPrefix(l.Path, h.root+"/"), l.Line, l.Name, l.Kind))
  ```

- Behind `TestEveryAnswerEqualsThatOfThePlainIndex` add

  ```go
  // The random scripts have no function with the name of a file.
  func TestTheAnswersAboutAScriptAndAFunctionOfItsName(t *testing.T) {
  	h := openHandle(t, map[string]string{
  		"b.sh": "b.sh() { k; b.sh; }; k; b.sh\nx() { k; }\nk() { :; }", "c.sh": "c.sh() { b.sh; }; k", "d.sh": "k\nd.sh() { k; }",
  	})

  	s, err := h.files(context.Background())
  	if err != nil {
  		t.Fatal(err)
  	}

  	p := plainIndex{root: h.root, files: s.files}

  	for file, f := range s.files {
  		for i, m := range f.facts.marks {
  			compare(t, h, p, spotOf{file, i}, position(h, f.rel, m))
  		}
  	}
  }
  ```

**Step 3.** Write `internal/backend/shell/walk_test.go`:

```go
package shell

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"MOD/internal/backend/lsp"
	"MOD/internal/graph"
)

var _ graph.Server = (*Handle)(nil)

func TestTheKindAndTheColumnOfACall(t *testing.T) {
	h := openHandle(t, map[string]string{
		"a.sh": "f() { :; }\n  main() { f; g; }\n: é; function g { f; }\nf\n",
		"b.sh": "b.sh() { k; }; k\nk() { :; }\n",
	})
	in := func(rel string, line, char int, name string, kind int) lsp.Call {
		return lsp.Call{Name: name, Path: filepath.Join(h.root, rel), Line: line, Char: char, Kind: kind}
	}

	for _, c := range []struct {
		rel, text string
		ask       func(context.Context, lsp.Position) ([]lsp.Call, error)
		want      []lsp.Call
	}{
		{"a.sh", "|f()", h.Incoming, []lsp.Call{in("a.sh", 0, 0, "a.sh", lsp.KindFile), in("a.sh", 1, 2, "main", lsp.KindFunction), in("a.sh", 2, 14, "g", lsp.KindFunction)}},
		{"a.sh", "|main", h.Outgoing, []lsp.Call{in("a.sh", 0, 0, "f", lsp.KindFunction), in("a.sh", 2, 14, "g", lsp.KindFunction)}},
		{"b.sh", "|k()", h.Incoming, []lsp.Call{in("b.sh", 0, 0, "b.sh", lsp.KindFile), in("b.sh", 0, 0, "b.sh", lsp.KindFunction)}},
	} {
		got, err := c.ask(context.Background(), cursor(t, h, c.rel, c.text))
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s in %s: %+v, %v; want %+v", c.text, c.rel, got, err, c.want)
		}
	}
}

func TestPrepareNamesTheFunctionAtAPlace(t *testing.T) {
	h := openHandle(t, map[string]string{"a.sh": "main() { f; jq; }\nX=1; : $X\nexport Y=1\nfunction f { :; }\n# main\n"})

	for text, want := range map[string]string{
		"|main()": "main", "ma|in()": "main", "{ |f;": "f", "; |jq": "jq", "|function f": "f",
		"|X=1": "", "$|X": "", "|export Y": "", "# |main": "", "main() |{": "",
	} {
		pos := cursor(t, h, "a.sh", text)

		var entries []lsp.Call
		if want != "" {
			entries = []lsp.Call{{Name: want, Path: pos.Path, Line: pos.Line, Char: pos.Char, Kind: lsp.KindFunction}}
		}

		if got, err := h.Prepare(context.Background(), pos); err != nil || !slices.Equal(got, entries) {
			t.Errorf("%q: %+v, %v; want %+v", text, got, err, entries)
		}
	}
}

func TestPrepareEndsWithTheContext(t *testing.T) {
	h := openHandle(t, map[string]string{"a.sh": defined})

	for looks := 0; ; looks++ {
		got, err := h.x.Open(h.git, h.root, nil).Prepare(countdownFrom(looks), cursor(t, h, "a.sh", "|f()"))
		if err == nil {
			if len(got) != 1 || looks == 0 {
				t.Errorf("%d entries after %d looks", len(got), looks)
			}

			break
		}

		if got != nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("after %d looks: %+v, %v; want the error of the context only", looks, got, err)
		}
	}
}

func TestAnEntryOfEveryFunctionOfThisRepository(t *testing.T) {
	h, asked := repository(t), 0

	s, err := h.files(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	for _, f := range s.files {
		for _, sym := range f.facts.symbols {
			if sym.fn == none {
				continue
			}

			pos := lsp.Position{Path: filepath.Join(h.root, f.rel), Line: int(sym.line), Char: int(sym.char)}

			entries, err := h.Prepare(context.Background(), pos)
			if err != nil || len(entries) != 1 || entries[0].Name != f.facts.names[sym.name] {
				t.Fatalf("%s:%d: %+v, %v", f.rel, pos.Line+1, entries, err)
			}

			asked++

			for name, ask := range map[string]struct {
				entry func(context.Context, lsp.Call) ([]lsp.Call, error)
				place func(context.Context, lsp.Position) ([]lsp.Call, error)
			}{"callers": {h.Callers, h.Incoming}, "callees": {h.Callees, h.Outgoing}} {
				got, err := ask.entry(context.Background(), entries[0])
				want, wantErr := ask.place(context.Background(), pos)

				if err != nil || wantErr != nil || !slices.Equal(got, want) {
					t.Errorf("the %s of %s: %+v, %v; at its place %+v, %v", name, entries[0].Name, got, err, want, wantErr)
				}
			}
		}
	}

	if asked < 83 {
		t.Errorf("only %d functions", asked)
	}
}

func TestAStartInAFileThatIsNotInTheIndex(t *testing.T) {
	h := openHandle(t, map[string]string{"a.sh": "f() { :; }", "x.sh": "g() { f; }\ng", "broken.sh": "if", "hidden.sh": "if", "secret.sh": defined})
	git, _ := h.git.(*fakeGit)
	git.files = []string{"a.sh", "broken.sh", "secret.sh"}
	h.exclude = func(_ context.Context, rel string) bool { return rel == "secret.sh" }

	for rel, text := range map[string]string{
		"x.sh":      "x.sh is not among the files that git lists",
		"broken.sh": "shell syntax error in broken.sh",
		"hidden.sh": "shell syntax error in hidden.sh",
		"secret.sh": "cannot read secret.sh for the shell index",
		"none.sh":   "cannot read none.sh for the shell index",
		"../o.sh":   "cannot read ../o.sh for the shell index",
	} {
		pos := lsp.Position{Path: filepath.Join(h.root, rel)}

		_, err := h.Prepare(context.Background(), pos)
		wantError(t, err, text)

		_, err = graph.Walk(context.Background(), h, pos, graph.Query{Root: h.root, Depth: 2, Requests: graph.MaxRequests})
		wantError(t, err, text)
	}
}

// Counted by hand in install/install.sh: config_check is called by configure_repair and configure_missing, both by
// configure, and that by main. No other script of the repository calls one of them.
func TestAWalkOverTheScriptsOfThisRepository(t *testing.T) {
	h := repository(t)
	git, _ := h.git.(*fakeGit)

	res, err := graph.Walk(context.Background(), h, cursor(t, h, "install/install.sh", "\n|config_check() {"),
		graph.Query{Root: h.root, Depth: 3, Requests: graph.MaxRequests})
	if err != nil {
		t.Fatal(err)
	}

	var got []string

	for _, hit := range res.Hits {
		rel, err := filepath.Rel(h.root, hit.Path)
		if err != nil {
			t.Fatal(err)
		}

		got = append(got, fmt.Sprintf("%s %s %d/%d", rel, hit.Name, hit.Hop, hit.Kind))

		// The place of a hit is that of its name.
		if at := cursor(t, h, rel, "\n|"+hit.Name+"() {"); at.Line != hit.Line || at.Char != hit.Char {
			t.Errorf("%s stands at %d:%d, the hit says %d:%d", hit.Name, at.Line, at.Char, hit.Line, hit.Char)
		}
	}

	want := "install/install.sh configure_repair 1/12, install/install.sh configure_missing 1/12, install/install.sh configure 2/12, install/install.sh main 3/12"
	if strings.Join(got, ", ") != want || res.Missing != (graph.Missing{}) || res.Requests != 4 {
		t.Errorf("hits %q after %d requests, missing %+v; want %q", got, res.Requests, res.Missing, want)
	}

	if n := git.calls.Load(); n != 1 {
		t.Errorf("the files were listed %d times, want once", n)
	}
}
```

**Step 4.** Run `go vet ./internal/backend/shell`. Expected: `*Handle does not implement graph.Server (missing method Callees)`. With `walk_test.go` moved away for a moment `go test ./internal/backend/shell -run 'HoldNoEntryTwice|PlainIndex|FunctionOfItsName'` fails: one entry for the script and the function, and the kind is 0.

**Step 5.** Change `internal/backend/shell/answer.go`:

- The constants `kindFunction` and `kindVariable` go, with their comment. In `DocumentSymbols` they become `lsp.KindFunction` and `lsp.KindVariable`.
- In front of `named` add `find`, and `named` becomes:

  ```go
  // find returns the files of the root and the relative path of a file that a request names. more holds the facts of
  // one that is not among them, nil for one that is.
  func (h *Handle) find(ctx context.Context, name string) (s *state, rel string, more *facts, err error) {
  	rel, ok := h.relative(name)
  	if !ok {
  		return nil, rel, nil, &Error{"cannot read " + rel + " for the shell index"}
  	}

  	if s, err = h.files(ctx); err != nil {
  		return nil, rel, nil, err
  	}

  	if _, listed := s.index[rel]; !listed {
  		if more, err = h.one(ctx, rel); err != nil {
  			return nil, rel, nil, err
  		}
  	}

  	return s, rel, more, nil
  }

  // named returns the files of an answer and what a position names in them. ok is false when it names nothing.
  func (h *Handle) named(work *steps, pos lsp.Position) (s *state, t target, ok bool, err error) {
  	s, rel, more, err := h.find(work.ctx, pos.Path)
  	if err != nil {
  		return nil, target{}, false, err
  	}

  	if more != nil {
  		if s, err = h.with(work.ctx, s, rel, more); err != nil {
  			return nil, target{}, false, err
  		}
  	}

  	file := s.index[rel]

  	m, ok := s.files[file].facts.at(pos.Line, pos.Char)
  	if !ok {
  		return nil, target{}, false, nil
  	}

  	return s, s.aim(work, file, m), true, work.err
  }
  ```

- `call`, `sortCalls` and `Incoming` become:

  ```go
  // call returns one end of a call relation: a function, or the script for a call outside of functions, which
  // has the kind File, the name of its file and the line 0.
  func (s *state) call(file, fn int32) lsp.Call {
  	f := s.files[file]
  	c := lsp.Call{Name: path.Base(f.rel), Path: s.path(file), Kind: lsp.KindFile}

  	if fn != none {
  		symbol := f.facts.symbols[f.facts.funcs[fn]]
  		c.Name, c.Line, c.Char, c.Kind = f.facts.names[symbol.name], int(symbol.line), int(symbol.char), lsp.KindFunction
  	}

  	return c
  }

  // sortCalls orders an answer by path, line and name. The kind of a script is lower than that of a function, so the
  // script comes before a function with the name of its file on line 1.
  func sortCalls(work *steps, list []lsp.Call) ([]lsp.Call, error) {
  	order(work, list, func(a, b lsp.Call) int {
  		return cmp.Or(strings.Compare(a.Path, b.Path), cmp.Compare(a.Line, b.Line), strings.Compare(a.Name, b.Name), cmp.Compare(a.Kind, b.Kind))
  	})

  	return list, work.err
  }

  // Incoming returns the callers of the function at pos.
  func (h *Handle) Incoming(ctx context.Context, pos lsp.Position) (out []lsp.Call, err error) {
  	defer done(ctx, &out, &err)

  	work := steps{ctx: ctx}

  	s, t, ok, err := h.named(&work, pos)
  	if err != nil || !ok || t.variable {
  		return nil, err
  	}

  	// What tells two callers apart: two functions of one name can stand on one line, and a function can have the
  	// name of its script.
  	type caller struct {
  		file   int32
  		line   int
  		name   string
  		script bool
  	}

  	found, seen := results[lsp.Call]{work: &work}, map[caller]bool{}

  	s.uses(&work, t, func(file int32, m *mark) bool {
  		call := s.call(file, m.fn)

  		c := caller{file: file, line: call.Line, name: call.Name, script: m.fn == none}
  		if seen[c] {
  			return true
  		}

  		seen[c] = true

  		return found.add(call)
  	})

  	return sortCalls(&work, found.list)
  }
  ```

- Behind `Outgoing` add:

  ```go
  // Prepare returns the function whose name stands at pos, as the start of a walk with Callers and Callees: a
  // definition, or a call, also of a command that no file defines. For any other place it returns nothing. A file
  // that git does not list is an error: the next question of the walk would not know the calls in it.
  func (h *Handle) Prepare(ctx context.Context, pos lsp.Position) (out []lsp.Call, err error) {
  	defer done(ctx, &out, &err)

  	s, rel, more, err := h.find(ctx, pos.Path)

  	switch {
  	case err != nil:
  		return nil, err
  	case more != nil:
  		return nil, &Error{rel + " is not among the files that git lists"}
  	}

  	f := s.files[s.index[rel]].facts

  	m, ok := f.at(pos.Line, pos.Char)
  	if !ok || m.kind != call && m.kind != funcDef {
  		return nil, nil
  	}

  	return []lsp.Call{{Name: f.names[m.name], Path: pos.Path, Line: pos.Line, Char: pos.Char, Kind: lsp.KindFunction}}, nil
  }

  // Callers returns the callers of an entry of an earlier answer, as Incoming does at its place.
  func (h *Handle) Callers(ctx context.Context, of lsp.Call) ([]lsp.Call, error) {
  	return h.Incoming(ctx, lsp.Position{Path: of.Path, Line: of.Line, Char: of.Char})
  }

  // Callees returns the functions that an entry of an earlier answer calls, as Outgoing does at its place.
  func (h *Handle) Callees(ctx context.Context, of lsp.Call) ([]lsp.Call, error) {
  	return h.Outgoing(ctx, lsp.Position{Path: of.Path, Line: of.Line, Char: of.Char})
  }
  ```

**Step 6.** Run `go test ./internal/backend/shell ./internal/lens ./internal/daemon`. Expected: `ok` three times.

**Step 7.** Checks: `go vet ./... && golangci-lint run`, `go test -race ./internal/backend/shell ./internal/graph`; at the top of the checkout `git grep -ln 'internal/graph"' -- services` names only `services/aidevassist/internal/backend/shell/walk_test.go` (run it after `git add`). Commit with the message `Shell index: column and kind of callers and callees, and entries that can be asked further`.

### Task 5: A cut answer of the code graph is truncated

Files: change `internal/backend/cbm/service.go`, `internal/backend/cbm/service_test.go`.

Consumes: nothing. Produces: `cbm.Result.Truncated`.

CBM 0.13.0 marks an answer of `trace_path` that it cut at `max_output_tokens` with `"truncated": true`; a whole answer does not have the field. Nobody reads it today, so a cut answer looks complete. `Result.Truncated` becomes true for it, besides the case of today (more rows than `Limit`). `Hits` and `Total` stay as they are. The lenses then say `truncated` with `next = "refine"` without a change of their own.

**Step 1.** Add to `internal/backend/cbm/service_test.go`:

```go
// CBM cuts an answer at max_output_tokens and says so in the answer. Only one whose rows are used counts.
func TestAnAnswerThatCBMCutIsTruncated(t *testing.T) {
	// cutting adds the field to the answers about a name.
	cutting := func(answer func(map[string]any) (any, error), cut string) func(map[string]any) (any, error) {
		return func(a map[string]any) (any, error) {
			v, err := answer(a)

			if payload, ok := v.(map[string]any); ok && a["function_name"] == cut {
				payload["truncated"] = true
			}

			return v, err
		}
	}
	one, several := trace([]any{"runLanguage", 1}), ambiguous("a.Resolve", "b.Resolve")

	for name, c := range map[string]struct {
		answer func(map[string]any) (any, error)
		cut    string
		hits   int
		want   bool
	}{
		"a name that is known at once":         {one, "Resolve", 1, true},
		"the same, whole":                      {one, "", 1, false},
		"the first of several candidates":      {several, proj + ".a.Resolve", 2, true},
		"the last of several candidates":       {several, proj + ".b.Resolve", 2, true},
		"several, all whole":                   {several, "", 2, false},
		"only the list of candidates was cut":  {several, "Resolve", 2, false},
	} {
		t.Run(name, func(t *testing.T) {
			f, st := baseFake(), &stamper{s: Stamp{Key: "k", Newest: indexedAt.Add(-time.Hour)}}
			f.handlers["trace_path"] = cutting(c.answer, c.cut)

			svc := newService(f, st)

			// The second answer comes from the cache.
			for range 2 {
				res, err := svc.Trace(context.Background(), root, Request{Name: "Resolve", Dir: Inbound, Depth: 1, Limit: 10})
				if err != nil || res.Truncated != c.want || len(res.Hits) != c.hits || res.Total != c.hits {
					t.Errorf("res = %+v, %v; want truncated %v with %d hits", res, err, c.want, c.hits)
				}
			}
		})
	}
}
```

**Step 2.** Run `go test ./internal/backend/cbm -run TestAnAnswerThatCBMCut`. Expected: the three rows that want `true` fail.

**Step 3.** Change `internal/backend/cbm/service.go`:

- `traceResp` gets at its end

  ```go
  // Truncated says that CBM cut the answer at max_output_tokens.
  Truncated bool `json:"truncated"`
  ```

- In `trace` the part from `// An unambiguous name was answered by the probe already.` to the end of the loop over `sets` becomes

  ```go
  	// An unambiguous name was answered by the probe already.
  	var answers []*traceResp
  	if first != nil {
  		answers = append(answers, first)
  	}

  	for _, n := range names {
  		resp, err := s.traceOne(ctx, c, project, n, r)
  		if err != nil {
  			return res, err
  		}

  		answers = append(answers, resp)
  	}

  	for _, resp := range answers {
  		res.Truncated = res.Truncated || resp.Truncated

  		for _, nd := range nodesOf(resp, r.Dir) {
  			if old, ok := best[nd.qn]; !ok {
  				best[nd.qn] = nd
  				order = append(order, nd.qn)
  			} else if nd.hop < old.hop {
  				best[nd.qn] = nd
  			}
  		}
  	}
  ```

- `traceOne` becomes

  ```go
  func (s *Service) traceOne(ctx context.Context, c Caller, project, name string, r Request) (*traceResp, error) {
  	var resp traceResp
  	if err := s.call(ctx, c, "trace_path", s.traceArgs(project, name, r), &resp); err != nil {
  		return nil, err
  	}

  	return &resp, nil
  }
  ```

- In the type `Result` the field gets a comment: `// Truncated is true when there are more hits than Limit, or when CBM cut an answer at MaxTokens.` in front of `Truncated bool`.

**Step 4.** Run `go test ./internal/backend/cbm ./internal/lens ./internal/daemon`. Expected: `ok` three times.

**Step 5.** Checks: `go vet ./... && golangci-lint run`, `go test -race ./internal/backend/cbm`; at the top of the checkout `git grep -n '"truncated"' -- services/aidevassist/internal/backend/cbm/service.go` has a match. Commit with the message `Code graph: an answer that CBM cut is truncated`.

### Task 6: The comparison with CBM

Files: create `internal/daemon/graph_live_test.go`, `internal/daemon/graph_sample_test.go`.

Consumes: `graph.Walk`, `graph.Query`, `graph.Direction`, `graph.Result`, `graph.Hit`, `graph.Missing`, `graph.MaxRequests`, `lsp.Call`, `lsp.Client.Prepare`, `lsp.KindMethod`, `lsp.KindFunction`, `cbm.Result.Truncated`. Produces: `daemon.TestTheWalkAgainstCBM`.

The live test is run by the caller only: do not set `AIDEVASSIST_LIVE_CBM` and do not start CBM. What decides about the numbers (the percentile, the matching of hits, the choice and the order of the sample) lies in functions of its own in `graph_sample_test.go`, with unit tests that need no environment. The other file asks the two sides and prints.

Everything the task writes is test code, so tests first means: the unit tests first, then the functions they call, then the live test.

**Step 1.** Write the unit tests at the top of `internal/daemon/graph_sample_test.go`, with the imports that the whole file needs (step 3):

```go
func TestThePercentile(t *testing.T) {
	for n, want := range map[int][2]int{1: {1, 1}, 20: {10, 19}, 25: {13, 24}, 40: {20, 38}} {
		values := make([]time.Duration, n)
		for i := range values {
			values[i] = time.Duration((i*7)%n + 1) // every position once, not in order
		}

		if got := [2]int{int(percentile(values, 50)), int(percentile(values, 95))}; got != want {
			t.Errorf("%d values: p50 and p95 stand at %v, want %v", n, got, want)
		}
	}
}

func TestTheMatchingOfHits(t *testing.T) {
	hit := func(path string, line int, name string) graph.Hit {
		return graph.Hit{Call: lsp.Call{Path: path, Line: line, Name: name}, Hop: 1}
	}

	both, ours, theirs := match("/root", []graph.Hit{
		hit("/root/a.go", 3, "Run"), hit("/root/a.go", 9, "Run"), hit("/root/b.go", 1, "(*Env).run"), hit("/root/b_test.go", 1, "TestRun"), hit("/else/c.go", 1, "Out"),
	}, []cbm.Hit{
		{Path: "/root/a.go", Line: 1, Name: "Run"}, {Path: "b.go", Line: 1, Name: "Env.run"}, {Path: "/root/b.go", Line: 7, Name: "Run"}, {Path: "/root/b.go", Line: 8, Name: "Run"},
	})

	if both != 2 {
		t.Errorf("%d hits of both sides, want Run in a.go and run in b.go", both)
	}

	if want := []place{{"b_test.go", "TestRun"}}; !slices.Equal(ours, want) {
		t.Errorf("only of the walk: %v, want %v", ours, want)
	}

	if len(theirs) != 1 || theirs[0].Line != 7 {
		t.Errorf("only of CBM: %v, want Run in b.go once", theirs)
	}
}

func TestTheChoiceOfTheSample(t *testing.T) {
	outline := []lsp.Symbol{
		{Name: "arrow", Kind: lsp.KindVariable, SelLine: 1},
		{Name: "plain", Kind: lsp.KindFunction, SelLine: 2},
		{Name: "limit", Kind: lsp.KindVariable, SelLine: 3},
		{Name: "map() callback", Kind: lsp.KindFunction, SelLine: 4},
		{Name: "Pool", Kind: 5, SelLine: 5},
		{Name: "close", Kind: lsp.KindMethod, SelLine: 6, Depth: 1},
		{Name: "(*Env[T]).run", Kind: lsp.KindMethod, SelLine: 7},
		{Name: "refused", Kind: lsp.KindFunction, SelLine: 8},
	}

	// The call hierarchy calls the arrow function a function, and names what is around limit.
	prepare := func(sym lsp.Symbol) ([]lsp.Call, error) {
		switch sym.Name {
		case "limit":
			return []lsp.Call{{Name: "around", Kind: lsp.KindFunction}}, nil
		case "Pool":
			return []lsp.Call{{Name: "Pool", Kind: 5}}, nil
		case "refused":
			return nil, fmt.Errorf("prepare: %w", &lsp.RPCError{Code: 1, Message: "refused is not a function"})
		}

		return []lsp.Call{{Name: lastPart(sym.Name), Kind: lsp.KindFunction}}, nil
	}

	for lang, want := range map[lsp.Language]string{
		lsp.TypeScript: "arrow plain Pool.close Env.run",
		lsp.Go:         "plain Pool.close Env.run refused",
	} {
		chosen, err := choose(lang, "a", outline, prepare)
		if err != nil {
			t.Fatal(err)
		}

		var got []string
		for _, s := range chosen {
			got = append(got, strings.TrimPrefix(s.container+"."+s.name, "."))
		}

		if strings.Join(got, " ") != want {
			t.Errorf("%s: %q, want %q", lang, got, want)
		}
	}

	lost := func(lsp.Symbol) ([]lsp.Call, error) { return nil, lsp.ErrGone }
	if _, err := choose(lsp.TypeScript, "a", outline, lost); !errors.Is(err, lsp.ErrGone) {
		t.Errorf("a server that is gone: %v, want its error", err)
	}
}

func TestWhichFilesTheSampleTakes(t *testing.T) {
	names := []string{"a.go", "a_test.go", "x/b.ts", "x/b.test.ts", "x/b.spec.ts", "x/c.tsx", "plugins/p/plugin/d.ts", "plugin.ts", "README.md"}

	if got := sources(names, ".go"); !slices.Equal(got, []string{"a.go"}) {
		t.Errorf("Go files = %q", got)
	}

	if got := sources(names, ".ts"); !slices.Equal(got, []string{"x/b.ts", "plugin.ts"}) {
		t.Errorf("TypeScript files = %q", got)
	}
}

func TestTheDrawIsTheSameTwice(t *testing.T) {
	var all []subject
	for i := range 60 {
		all = append(all, subject{rel: fmt.Sprintf("%d.go", i%7), name: fmt.Sprintf("f%d", i), sym: lsp.Symbol{Line: i % 5}})
	}

	first := draw(all)
	slices.Reverse(all)

	if again := draw(all); !slices.Equal(first, again) {
		t.Error("the order of the draw depends on the order of the outlines")
	}

	if slices.IsSortedFunc(first, bySource) || len(first) != 60 {
		t.Errorf("%d symbols, want 60 in a shuffled order", len(first))
	}

	sample, warm := split(first[:50])
	if !slices.Equal(sample, first[:40]) || !slices.Equal(warm, first[40:50]) {
		t.Errorf("%d symbols and %d for the warm-up, want 40 and the 10 behind them", len(sample), len(warm))
	}

	if sample, warm := split(first[:12]); len(sample) != 2 || len(warm) != 10 {
		t.Errorf("of 12: %d and %d, want 2 and 10", len(sample), len(warm))
	}
}
```

**Step 2.** Run `go vet ./internal/daemon`. Expected: `undefined: percentile`, `undefined: match` and the like.

**Step 3.** Put this in front of the tests of the same file:

```go
package daemon

import (
	"cmp"
	"errors"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"MOD/internal/backend/cbm"
	"MOD/internal/backend/lsp"
	"MOD/internal/graph"
)

// The sample of the comparison: the last symbols of a draw are for the warm-up.
const (
	sampleFull = 40
	warmUpSize = 10
	sampleMin  = 25
)

var identifier = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*$`)

// lastPart is a name without its receiver, class or package.
func lastPart(name string) string { return name[strings.LastIndexByte(name, '.')+1:] }

func isFunction(kind int) bool { return kind == lsp.KindFunction || kind == lsp.KindMethod }

// testFile reports whether a file holds tests, in the languages of the comparison.
func testFile(rel string) bool {
	name := filepath.Base(rel)

	return strings.HasSuffix(name, "_test.go") || strings.Contains(name, ".test.") || strings.Contains(name, ".spec.")
}

// sources returns the files with an extension that are neither tests nor generated.
func sources(names []string, ext string) []string {
	var out []string

	for _, name := range names {
		generated := slices.Contains(strings.Split(filepath.Dir(name), "/"), "plugin")
		if filepath.Ext(name) == ext && !testFile(name) && !generated {
			out = append(out, name)
		}
	}

	return out
}

// subject is a function that both sides are asked about.
type subject struct {
	rel  string
	name string // its last part
	// container is the receiver type, or the class around a method.
	container string
	sym       lsp.Symbol
}

// containerOf names the receiver type or the class of the entry number i of an outline, "" for none.
func containerOf(outline []lsp.Symbol, i int) string {
	sym := outline[i]

	if end := strings.LastIndexByte(sym.Name, '.'); end >= 0 {
		owner, _, _ := strings.Cut(sym.Name[:end], "[")

		return lastPart(strings.Trim(owner, "(*)"))
	}

	const class, iface, structure = 5, 11, 23

	for _, around := range slices.Backward(outline[:i]) {
		if around.Depth < sym.Depth {
			if slices.Contains([]int{class, iface, structure}, around.Kind) {
				return lastPart(around.Name)
			}

			return ""
		}
	}

	return ""
}

// choose returns the functions of an outline. In TypeScript the outline calls a function that is assigned to a name a
// variable, so there the call hierarchy says what is one: prepare asks it.
func choose(lang lsp.Language, rel string, outline []lsp.Symbol, prepare func(lsp.Symbol) ([]lsp.Call, error)) ([]subject, error) {
	var out []subject

	for i, sym := range outline {
		name := lastPart(sym.Name)
		if !identifier.MatchString(name) {
			continue
		}

		chosen := isFunction(sym.Kind)

		if lang == lsp.TypeScript {
			calls, err := prepare(sym)

			// A server that refuses says that the entry is no function. Any other error says nothing about it.
			var refused *lsp.RPCError
			if err != nil && !errors.As(err, &refused) {
				return nil, fmt.Errorf("%s: %w", rel, err)
			}

			chosen = slices.ContainsFunc(calls, func(c lsp.Call) bool { return isFunction(c.Kind) && lastPart(c.Name) == name })
		}

		if chosen {
			out = append(out, subject{rel: rel, name: name, container: containerOf(outline, i), sym: sym})
		}
	}

	return out, nil
}

// bySource orders subjects by path, line and name; the column keeps two of one name on a line in order.
func bySource(a, b subject) int {
	return cmp.Or(strings.Compare(a.rel, b.rel), cmp.Compare(a.sym.Line, b.sym.Line), strings.Compare(a.name, b.name), cmp.Compare(a.sym.SelChar, b.sym.SelChar))
}

// draw returns all subjects in the order of the draw, which is the same for the same subjects.
func draw(all []subject) []subject {
	out := slices.Clone(all)
	slices.SortFunc(out, bySource)

	r := rand.New(rand.NewPCG(7, 7))
	r.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })

	return out
}

// split divides the drawn symbols that CBM knows into the sample and those for the warm-up behind it.
func split(known []subject) (sample, warm []subject) {
	at := max(len(known)-warmUpSize, 0)

	return known[:at], known[at:]
}

// percentile returns the value at the position ceil(p/100 * n) of the sorted values, counted from 1.
func percentile(values []time.Duration, p int) time.Duration {
	sorted := slices.Sorted(slices.Values(values))

	return sorted[(p*len(sorted)+99)/100-1]
}

// place is what two hits have in common that are the same: the lines differ, because CBM names the start of a
// declaration.
type place struct{ rel, name string }

// placeOf returns the place of a hit. ok is false for one outside of the root.
func placeOf(root, path, name string) (p place, ok bool) {
	rel := path

	if filepath.IsAbs(path) {
		var err error
		if rel, err = filepath.Rel(root, path); err != nil {
			return place{}, false
		}
	}

	return place{filepath.Clean(rel), lastPart(name)}, filepath.IsLocal(rel)
}

// match compares the hits of both sides, each place once. CBM knows nothing outside of the root, so those of the walk
// there are left out.
func match(root string, walk []graph.Hit, other []cbm.Hit) (both int, onlyWalk []place, onlyCBM []cbm.Hit) {
	theirs, seen := map[place]cbm.Hit{}, map[place]bool{}

	for _, h := range other {
		p, _ := placeOf(root, h.Path, h.Name)
		if _, known := theirs[p]; !known {
			theirs[p] = h
		}
	}

	for _, h := range walk {
		p, ok := placeOf(root, h.Path, h.Name)
		if !ok || seen[p] {
			continue
		}

		seen[p] = true

		if _, known := theirs[p]; known {
			both++
		} else {
			onlyWalk = append(onlyWalk, p)
		}
	}

	for _, h := range other {
		p, _ := placeOf(root, h.Path, h.Name)
		if !seen[p] {
			seen[p] = true
			onlyCBM = append(onlyCBM, h)
		}
	}

	return both, onlyWalk, onlyCBM
}
```

**Step 4.** Run `go test ./internal/daemon -run 'ThePercentile|TheMatching|TheChoice|WhichFiles|TheDraw'`. Expected: `ok`. The functions that only step 5 uses are used by the tests already, except for `sampleFull` and `sampleMin`.

**Step 5.** Write `internal/daemon/graph_live_test.go`:

```go
package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"MOD/internal/backend/cbm"
	"MOD/internal/backend/lsp"
	"MOD/internal/config"
	"MOD/internal/gittest"
	"MOD/internal/graph"
)

// question is what a group asks about every symbol.
type question struct {
	dir   graph.Direction
	depth int
}

var questions = []question{{graph.In, 1}, {graph.In, 2}, {graph.In, 3}, {graph.Out, 1}}

func (q question) direction() string {
	if q.dir == graph.Out {
		return "callees"
	}

	return "callers"
}

func (q question) String() string { return fmt.Sprintf("%s %d", q.direction(), q.depth) }

// walkedOnce is one walk about a symbol.
type walkedOnce struct {
	res graph.Result
	err error
}

func (w walkedOnce) complete() bool { return w.err == nil && w.res.Missing == graph.Missing{} }

// why says what a walk lacks.
func (w walkedOnce) why() string {
	if w.err != nil {
		return w.err.Error()
	}

	m := w.res.Missing

	return fmt.Sprintf("from hop %d on: %d not asked, %d failed: %v", m.Hop, m.Unasked, m.Failed, errors.Join(m.Ended, m.Failure))
}

// symbols lists the hits, whatever their order and hop.
func (w walkedOnce) symbols() []string {
	var out []string
	for _, h := range w.res.Hits {
		out = append(out, fmt.Sprintf("%s:%d %s %v", h.Path, h.Line, h.Name, h.Kind == lsp.KindFile))
	}

	slices.Sort(out)

	return out
}

// compared is the comparison for one language.
type compared struct {
	cfg  *config.Config
	root string
	lang lsp.Language
}

// server starts a language server in a pool of its own.
func (c *compared) server(t *testing.T) (srv *lsp.Client, end func()) {
	t.Helper()

	pool := newPool(c.cfg)
	t.Cleanup(pool.Close)

	lease, _, err := pool.Acquire(t.Context(), c.lang, c.root)
	if err != nil {
		t.Fatalf("the language server: %v", err)
	}

	// The TypeScript server knows the calls in a project only when a file of it is open: one of each project that the
	// tsconfig.json of this repository refers to.
	if c.lang == lsp.TypeScript {
		for _, rel := range []string{"plugins/aidevassist/src/mod/commit.ts", "plugins/aidevassist/src/mod/commit.test.ts", "development/explore-training/src/score.ts"} {
			if _, err := lease.DocumentSymbols(t.Context(), filepath.Join(c.root, rel)); err != nil {
				t.Fatal(err)
			}
		}
	}

	return lease.Client, func() {
		lease.Release()
		pool.Close()
	}
}

// code starts a frontend of CBM and lets it look at the index.
func (c *compared) code(t *testing.T) (svc *cbm.Service, end func()) {
	t.Helper()

	svc, fronts := newGraph(c.cfg)
	end = func() {
		if fronts != nil {
			fronts.Close()
		}
	}

	t.Cleanup(end)

	if gap, err := svc.Prepare(t.Context(), c.root); err != nil || gap != "" {
		// A frontend that ends at its start takes its message with it. The command line of CBM says it again.
		_, why := (&cbm.CLI{Bin: c.cfg.String("explore.bin.cbm")}).Call(t.Context(), "index_status", map[string]any{"project": cbm.ProjectName(c.root), "format": "json"})
		t.Fatalf("CBM cannot be had: %v %s; its command line says: %v", err, gap, why)
	}

	return svc, end
}

func (c *compared) walk(ctx context.Context, srv *lsp.Client, s subject, q question) walkedOnce {
	res, err := graph.Walk(ctx, srv, lsp.Position{Path: filepath.Join(c.root, s.rel), Line: s.sym.SelLine, Char: s.sym.SelChar},
		graph.Query{Root: c.root, Dir: q.dir, Depth: q.depth, Requests: graph.MaxRequests, Test: testFile})

	return walkedOnce{res, err}
}

func (c *compared) trace(ctx context.Context, svc *cbm.Service, s subject, q question, limit int) (cbm.Result, error) {
	dir := cbm.Inbound
	if q.dir == graph.Out {
		dir = cbm.Outbound
	}

	return svc.Trace(ctx, c.root, cbm.Request{Name: s.name, Path: s.rel, Container: s.container, StrictFile: true, Dir: dir, Depth: q.depth, Limit: limit})
}

// sample draws the functions of the repository that CBM knows, and counts those it does not know.
func (c *compared) sample(t *testing.T) (known []subject, unknown int) {
	t.Helper()

	srv, endServer := c.server(t)
	defer endServer()

	ext := ".go"
	if c.lang == lsp.TypeScript {
		ext = ".ts"
	}

	var all []subject

	for _, rel := range sources(strings.Split(gittest.Run(t, c.root, "ls-files", "-z"), "\x00"), ext) {
		path := filepath.Join(c.root, rel)

		outline, err := srv.DocumentSymbols(t.Context(), path)
		if err != nil {
			t.Fatalf("the outline of %s: %v", rel, err)
		}

		found, err := choose(c.lang, rel, outline, func(sym lsp.Symbol) ([]lsp.Call, error) {
			return srv.Prepare(t.Context(), lsp.Position{Path: path, Line: sym.SelLine, Char: sym.SelChar})
		})
		if err != nil {
			t.Fatal(err)
		}

		all = append(all, found...)
	}

	svc, endCBM := c.code(t)
	defer endCBM()

	for _, s := range draw(all) {
		if len(known) == sampleFull+warmUpSize {
			break
		}

		_, err := c.trace(t.Context(), svc, s, question{graph.In, 1}, 1)

		switch {
		case errors.Is(err, cbm.ErrNotFound):
			unknown++
		case err != nil:
			t.Fatalf("CBM about %s in %s: %v", s.sym.Name, s.rel, err)
		default:
			known = append(known, s)
		}
	}

	return known, unknown
}

// group holds the measurements of one question.
type group struct {
	q                    question
	first, repeated      [2][]time.Duration // of the walk and of CBM
	walks                []walkedOnce       // the first one of each symbol
	incomplete           []string
	requests, mostOfWalk int
	// The hits, from the run with the large limit.
	theirs []cbm.Result
}

const (
	ofWalk = iota
	ofCBM
)

func (g *group) note(s subject, w walkedOnce) {
	if !w.complete() {
		g.incomplete = append(g.incomplete, s.name+": "+w.why())
	}
}

// sameHits fails the test when two complete walks of one question differ: then a server had not loaded.
func (g *group) sameHits(t *testing.T, s subject, a, b walkedOnce) {
	t.Helper()

	if x, y := a.symbols(), b.symbols(); a.complete() && b.complete() && !slices.Equal(x, y) {
		t.Errorf("%s of %s in %s: two walks, %d and %d hits, and not the same", g.q, s.sym.Name, s.rel, len(x), len(y))
	}
}

// measure asks both sides one question about every symbol, twice, with processes of its own. warm is the symbol of the
// warm-up.
func (c *compared) measure(t *testing.T, q question, sample []subject, warm subject) *group {
	t.Helper()

	srv, endServer := c.server(t)
	defer endServer()

	svc, endCBM := c.code(t)
	defer endCBM()

	g, limit := &group{q: q}, int(c.cfg.Int("explore.evidence_per_lens"))

	ask := func(s subject, walkFirst bool) (w walkedOnce, took [2]time.Duration) {
		sides := []func(){
			func() { w = c.walk(t.Context(), srv, s, q) },
			func() {
				if _, err := c.trace(t.Context(), svc, s, q, limit); err != nil {
					t.Fatalf("CBM about %s in %s: %v", s.sym.Name, s.rel, err)
				}
			},
		}

		order := []int{ofWalk, ofCBM}
		if !walkFirst {
			slices.Reverse(order)
		}

		for _, side := range order {
			begin := time.Now()

			sides[side]()

			took[side] = time.Since(begin)
		}

		return w, took
	}

	atStart, _ := ask(warm, true)
	g.note(warm, atStart)

	for i, s := range sample {
		w, took := ask(s, i%2 == 0)
		g.note(s, w)

		g.walks = append(g.walks, w)
		g.requests += w.res.Requests
		g.mostOfWalk = max(g.mostOfWalk, w.res.Requests)

		for side := range took {
			g.first[side] = append(g.first[side], took[side])
		}
	}

	for i, s := range sample {
		w, took := ask(s, i%2 == 0)
		g.note(s, w)
		g.sameHits(t, s, g.walks[i], w)

		for side := range took {
			g.repeated[side] = append(g.repeated[side], took[side])
		}
	}

	atEnd := c.walk(t.Context(), srv, warm, q)
	g.note(warm, atEnd)
	g.sameHits(t, warm, atStart, atEnd)

	return g
}

// warmest asks the walk all questions about all symbols, so that the cache of the server on disk is warm, and returns
// for each question the symbol of the warm-up with the most hits.
func (c *compared) warmest(t *testing.T, sample, warm []subject) []subject {
	t.Helper()

	srv, end := c.server(t)
	defer end()

	out := make([]subject, 0, len(questions))

	for _, q := range questions {
		for _, s := range sample {
			c.walk(t.Context(), srv, s, q)
		}

		most, best := -1, subject{}

		for _, s := range warm {
			if n := len(c.walk(t.Context(), srv, s, q).res.Hits); n > most {
				most, best = n, s
			}
		}

		out = append(out, best)
	}

	return out
}

// allHits asks CBM for all hits of all questions, in a run of its own: the times are those with the limit of the lenses.
func (c *compared) allHits(t *testing.T, sample []subject, groups []*group) {
	t.Helper()

	svc, end := c.code(t)
	defer end()

	svc.MaxTokens = 20_000

	for _, g := range groups {
		for _, s := range sample {
			res, err := c.trace(t.Context(), svc, s, g.q, 5000)
			if err != nil {
				t.Fatalf("CBM about %s in %s: %v", s.sym.Name, s.rel, err)
			}

			g.theirs = append(g.theirs, res)
		}
	}
}

// table writes a Markdown table.
func table(head string, rows []string) string {
	line := "|" + strings.Repeat(" --- |", strings.Count(head, "|")-1)

	return "\n" + strings.Join(slices.Concat([]string{head, line}, rows), "\n")
}

func times(values []time.Duration) string {
	ms := func(d time.Duration) string { return strconv.FormatFloat(float64(d.Microseconds())/1000, 'f', 1, 64) }

	return ms(percentile(values, 50)) + " / " + ms(percentile(values, 95)) + " / " + ms(slices.Max(values))
}

func (c *compared) timeTable(groups []*group) string {
	var rows []string

	for _, g := range groups {
		verdict := "missed"
		if percentile(g.first[ofWalk], 95) <= percentile(g.first[ofCBM], 95) {
			verdict = "held"
		}

		rows = append(rows, fmt.Sprintf("| %s %s | %d | %s | %s | %s | %s | %d / %d | %d | %s |", c.lang, g.q, len(g.walks),
			times(g.first[ofWalk]), times(g.first[ofCBM]), times(g.repeated[ofWalk]), times(g.repeated[ofCBM]), g.requests, g.mostOfWalk, len(g.incomplete), verdict))
	}

	return table("| Question | Symbols | Walk, first: p50 / p95 / max, ms | CBM, first | Walk, repeated | CBM, repeated | Requests: all / most of a walk | Walks not complete | p95 of the first answer |", rows)
}

// hitTables returns the counts of the hits, and each hit that only CBM has.
func (c *compared) hitTables(sample []subject, groups []*group) (counts, onlyCBM string) {
	var rows, lines []string

	for _, g := range groups {
		both, code, tests, notAsked, theirs := 0, 0, 0, 0, 0

		var cut []string

		for i, s := range sample {
			n, ours, others := match(c.root, g.walks[i].res.Hits, g.theirs[i].Hits)
			both, theirs, notAsked = both+n, theirs+len(others), notAsked+g.walks[i].res.Tests

			for _, p := range ours {
				if testFile(p.rel) {
					tests++
				} else {
					code++
				}
			}

			if g.theirs[i].Truncated {
				cut = append(cut, s.name)
			}

			for _, h := range others {
				p, _ := placeOf(c.root, h.Path, h.Name)
				lines = append(lines, fmt.Sprintf("| %s | %s in %s | %s | %d | %s | %d | %s |", c.lang, s.sym.Name, s.rel, g.q.direction(), g.q.depth, p.rel, h.Line, h.Name))
			}
		}

		rows = append(rows, fmt.Sprintf("| %s %s | %d | %d | %d | %d | %d | %s |", c.lang, g.q, both, theirs, code, tests, notAsked, strings.Join(cut, ", ")))
	}

	return table("| Question | Both | Only CBM | Only the walk, code | Only the walk, tests | Test functions not asked | Cut answers of CBM |", rows),
		table("| Language | Symbol | Direction | Depth | Path | Line | Name |", lines)
}

// TestTheWalkAgainstCBM asks the walk and CBM the same questions about functions of this repository and prints the
// times and the hits as Markdown tables. It runs only when AIDEVASSIST_LIVE_CBM names a codebase-memory-mcp binary,
// with -timeout 30m; /go or /typescript behind its name takes one language.
//
// It takes the environment that it is given. CBM allows one daemon per account. While the installed service uses CBM
// with another cache directory, CBM refuses to start: that service must have been idle for
// explore.cbm.idle_shutdown_ms. The test then fails with the text of CBM; it never stops a process of somebody else.
//
// A time, or a hit that only one side has, never fails it. Two complete walks with different hits do.
func TestTheWalkAgainstCBM(t *testing.T) {
	bin := os.Getenv("AIDEVASSIST_LIVE_CBM")
	if bin == "" {
		t.Skip("AIDEVASSIST_LIVE_CBM names no codebase-memory-mcp binary")
	}

	cfg := loadConfig(t, "[explore.bin]\ncbm = "+strconv.Quote(bin)+"\n")
	root := gittest.Run(t, ".", "rev-parse", "--show-toplevel")

	for _, lang := range []lsp.Language{lsp.Go, lsp.TypeScript} {
		t.Run(string(lang), func(t *testing.T) {
			c := &compared{cfg: cfg, root: root, lang: lang}

			known, unknown := c.sample(t)

			sample, warm := split(known)
			if len(sample) < sampleMin {
				t.Fatalf("%d symbols that CBM knows, want at least %d", len(sample), sampleMin)
			}

			warmest := c.warmest(t, sample, warm)

			var groups []*group
			for i, q := range questions {
				groups = append(groups, c.measure(t, q, sample, warmest[i]))
			}

			c.allHits(t, sample, groups)

			t.Logf("CBM did not know %d of the %d symbols that were drawn. One pass over the questions came before the groups, so the disk cache of gopls was warm.", unknown, unknown+len(known))
			t.Log(c.timeTable(groups))

			for _, g := range groups {
				for _, reason := range g.incomplete {
					t.Logf("not complete, %s: %s", g.q, reason)
				}
			}

			counts, onlyCBM := c.hitTables(sample, groups)
			t.Log(counts)
			t.Log(onlyCBM)
		})
	}
}
```

**Step 6.** Run `env -u AIDEVASSIST_LIVE_CBM go test -count=1 -v ./internal/daemon -run 'TestTheWalkAgainstCBM|ThePercentile|TheMatching|TheChoice|WhichFiles|TheDraw'`. Expected: the comparison skips with `AIDEVASSIST_LIVE_CBM names no codebase-memory-mcp binary`, the others pass.

**Step 7.** Checks: `go vet ./... && golangci-lint run`, `go test -race ./internal/daemon`; at the top of the checkout `git grep -ln 'internal/graph"' -- services` names only files that end in `_test.go` (run it after `git add`). Commit with the message `Graph: a test that compares the walk with CBM on this repository`.

### Task 7: Documentation and the acceptance checks

Files: change `docs/specs/call-graph.md`, `docs/external-programs.md`, `docs/handover.md`, `docs/explore.md`.

Consumes: `graph.Walk`, `daemon.TestTheWalkAgainstCBM`, `lsp.Client.Prepare`, `shell.Handle.Prepare`, `cbm.Result.Truncated`. Produces: nothing.

No test covers text, so this task has none. The numbers of the comparison are missing on purpose: the caller runs it behind this task and fills them in with a commit of its own. The cells with `–` in the two tables named under "Left to the caller" stay as they are; write no number of your own and none of the probes.

**Step 1.** Replace `docs/specs/call-graph.md` as a whole:

````markdown
# Spec: call graph without CBM

As of: 2026-12-29 · Status: step 4a built, its acceptance point 2 failed, step 4b not started · Kind: internal (`services/aidevassist/internal/graph`) · Steps 4a and 4b of [external-programs.md](../external-programs.md) · Needs: [shell-index](shell-index.md)

Answers `callers`, `callees` and `impact` by walking the call hierarchy of the language servers, breadth first. There is no index, so nothing is built before the first answer and nothing goes stale.

The walk exists as a package with its tests, and no lens uses it. It is slower than CBM at the 95th percentile of the first answer ([measurements](#measurements)). By the rule of [step 4a](#step-4a-build-and-compare) CBM stays and step 4b does not start. What the owner can decide is in [handover.md](../handover.md#replacing-external-programs).

## Why this can replace CBM

- The daemon already runs the servers for the languages it knows, and asks them for the first hop.
- `gopls` resolves types. On `cbm.Service.Trace`, which production code calls only through the interface `lens.Graph`, it finds all 25 callers; CBM finds the 23 in tests and misses both real ones.

## The walk

```go
// Walk follows the calls from the function at start, in the goroutine of its caller and with one question at a time.
func Walk(ctx context.Context, srv Server, start lsp.Position, q Query) (Result, error)

type Server interface {
	Prepare(ctx context.Context, pos lsp.Position) ([]lsp.Call, error)
	Callers(ctx context.Context, of lsp.Call) ([]lsp.Call, error)
	Callees(ctx context.Context, of lsp.Call) ([]lsp.Call, error)
}
```

`*lsp.Client` and `*shell.Handle` are servers. `Query` holds the root, the direction, the depth, the number of requests, and two functions: `Follow` says whether the walk may go on from a file, `Test` names the test files.

1. **Start.** One position. `Prepare` returns the functions that the name there means; all of them are asked. None is the error `no function stands at the start of the walk`. A caller with several starts asks several walks and divides the requests among them.
2. **One request at a time.** `gopls` answers the requests of a connection one after the other, and four at once were not faster for either server. So a walk needs no goroutine, and a question of another session waits behind one short question, not behind a level.
3. **From entry to entry.** A hop does not ask for a position again: it sends the entry of the answer before, with its name, kind, file and place. The daemon reads and opens the file of the start and no other one.
4. **States.** A server that has no document open, or has not loaded, answers with fewer hits and no error. So every entry holds the state of the server that named it: the open document of the start, and how many changes the server had been told. When the document was closed, a change was told, the server ended or the workspace does not load any more, the error is `lsp.ErrGone`, and the walk ends. What the server has not loaded and does not report stays unknown (see "What is lost").
5. **Symbols.** A symbol is known by path, line, name and whether it is a script. It is counted once and keeps its smallest hop. Cycles end by themselves.
6. **Order:** by hop, inside a hop code before tests, then path, line and name.

The first row that holds says whether the walk goes on from an entry. Every entry stays among the hits.

| Entry                                                                            | Followed                                              |
| -------------------------------------------------------------------------------- | ----------------------------------------------------- |
| outside the root, without a file, or below a directory `node_modules`            | no                                                    |
| kind File, Module, Namespace or Package: a script, a module, a package           | no: nothing calls it                                  |
| kind Variable in a `.go` file: the initializer of a package variable             | no: the server would give all uses of the variable    |
| for callers: a function in a `_test.go` file with the name of a Go test          | no: only the test runner calls it; the result counts it |
| `Follow` says no: a C3 file                                                      | no: `finishEvidence` drops and counts the hit as today |
| everything else                                                                  | yes                                                   |

The kind of an entry replaces the rule for scripts of the first version of this page: the shell index gives a script the kind File, so that a function with the name of its file on line 1 is no longer taken for it.

| Limit    | Value                    | When it is reached                                                                     |
| -------- | ------------------------ | -------------------------------------------------------------------------------------- |
| depth    | at most 3                | nothing to report                                                                      |
| requests | at most 200 per walk     | `Missing` names the hop, the number of symbols that were not asked, and `ErrRequests`  |
| symbols  | at most 5,000 per walk   | the same with `ErrSymbols`                                                             |
| names    | 256 bytes                | the rest is cut; two on one line that agree up to there are one                        |
| paths    | 4,096 bytes, as in Linux | the question fails and is counted in `Missing`; those of the start have no bound       |
| time     | the context of the walk  | the hits so far, and `Missing` with the error of the context                           |

A question that fails for another reason does not end the walk: `Missing` counts it and keeps the first error.

## Per language

| Language                                      | `callers`, `callees`   | `impact`               |
| --------------------------------------------- | ---------------------- | ---------------------- |
| Go                                            | `gopls`                | `gopls`                |
| TypeScript and JavaScript                     | TypeScript 7           | TypeScript 7           |
| shell                                         | the shell index        | the shell index        |
| no server for the language, or none available | text search, `partial` | text search, `partial` |

- **Text search** gives mentions with the role `mention` and the gap `no call graph for this file; showing text matches`.
- **A type, a constant or a variable** has no callers. `impact` then takes its references and walks on from the functions around them. That is new; CBM's answer for such symbols differs per language.
- **Calls between languages** are not followed.
- **Callers are uses.** `gopls` names every function that refers to another one, also as a value, and calls through an interface that a type fulfils. A chain through a common method such as `Close` can hold functions that never reach the start.
- The cross-check of the graph with the language server (`confirmedBy`) goes, because there is only one source left.

## Step 4a: build and compare

The package and its tests, not used by any lens. `TestTheWalkAgainstCBM` in `internal/daemon` runs when `AIDEVASSIST_LIVE_CBM` names a binary. It compares both sides on this repository, 40 functions and methods per language in the order of a fixed seed, with `callers` at depth 1, 2 and 3 and `callees` at depth 1, and prints the times, the counts of the hits and every hit that only CBM has.

**Accepted** when all of this holds; the pull request of 4a shows the numbers:

1. Every hit that only CBM has is read. No real call is missing from the walk, except for those named in "What is lost".
2. The walk with a running server is not slower than CBM with a running frontend, at the 95th percentile of the first answer. **Failed.**

A third point, the total of the arm `replay` of [explore-training.md](../explore-training.md) with the walk switched in, is left out: a planned call holds only `outline`, `symbol` and `text` lenses, so none reaches the code graph, and the total cannot change.

If a point fails, CBM stays, 4b is not started, and the result goes into [handover.md](../handover.md).

## Measurements

Milliseconds, 40 symbols per row, on this repository with CBM 0.13.0 and the limit of the lenses. The first answer decides. The repeated answer of CBM comes from the cache of the daemon; the walk has no cache.

| Question             | Walk, first: p50 / p95 / max | CBM, first: p50 / p95 / max | Walk, repeated: p95 | CBM, repeated: p95 | Point 2 |
| -------------------- | ---------------------------- | --------------------------- | ------------------- | ------------------ | ------- |
| Go callers 1         | –                            | –                           | –                   | –                  | –       |
| Go callers 2         | –                            | –                           | –                   | –                  | –       |
| Go callers 3         | –                            | –                           | –                   | –                  | –       |
| Go callees 1         | –                            | –                           | –                   | –                  | –       |
| TypeScript callers 1 | –                            | –                           | –                   | –                  | –       |
| TypeScript callers 2 | –                            | –                           | –                   | –                  | –       |
| TypeScript callers 3 | –                            | –                           | –                   | –                  | –       |
| TypeScript callees 1 | –                            | –                           | –                   | –                  | –       |

## Step 4b: switch and remove

Not started, because acceptance point 2 failed.

- `runGraph`, `traceSymbols` and `graphAfterLanguageServer` use the walk. Evidence carries `via: "lsp"` and `hop`. Without a place, up to three candidates of one name are walked and merged, and a gap says how many there were, as today.
- `Missing` becomes the status: a failed question, `lsp.ErrGone` or the end of the time make the answer `partial`; `ErrRequests` and `ErrSymbols` make it `truncated` with `next = "refine"`. The gap names the hop.
- Removed: `internal/backend/cbm` with its fake server; the keys `explore.cbm.*` and `explore.bin.cbm`; `prepareIndex` and the field `index` of the answer; `cbm`, `cbmCache`, `cbmCacheHits` and `cbmCacheMisses` of `/v1/status`; `graphCache` of `cli measure`; the idle condition for frontends; the checks `bin.cbm` and `cbm contract` of `doctor`.
- `GitStamper` moves to `internal/graph` when a cache of answers is wanted. Otherwise it goes too.
- Two open items of [handover.md](../handover.md#open) end with this: the wait of `explore` for the index and the frontend that hangs in a call.
- The MCP description of `explore` and the skills of the plugin are checked for promises about the graph.

## What is lost

- Callers and impact in languages without a server (decision 1 in [external-programs.md](../external-programs.md#decisions-to-confirm)).
- The graph without a toolchain: a Go repository on a machine without `go`, or without network while `go run` asks for `gopls`, gets text matches.
- A cold server costs time that a finished index did not: the first `impact` in a session waits for `gopls` or `tsc`, bounded by `explore.lsp.cold_start_timeout_ms` and the lens timeout.
- Callers in a TypeScript project of which no file is open: the server answers from the projects it has loaded and does not say that others exist. The callers in tests of this repository are such a case, because tsconfig.json only refers to its projects. The `callers` of today's lenses have the same gap, because they ask the same server.
- A Go test that another test hands on, as in `t.Run("x", TestX)`: the callers of test functions are not asked.
- The callers of a method in a `_test.go` file whose name is that of a test, such as `TestX`: the server names a method without its receiver.
- The last line of a symbol: the entry of a server names only its first place, as the answers with depth 1 do today.

## Tests

- **The walk:** a server in memory with a fixed graph: a chain, cycles, a diamond (smallest hop wins), 1,000 callers, each bound, an error on the second level, a context that ends at each of its looks, a state that is gone.
- **The language server client:** each reason why a state is gone, before and during a question; what a question waits for; the messages of a hop.
- **The shell index:** the walk from `config_check` in `install/install.sh`, counted by hand; every function of the scripts of this repository asked as an entry and at its place.
- **For 4b:** order and evidence limit with tests among the hits; C3 files; `impact` with `base`: a changed function, a changed type, a deleted one, one in a language without a server. The existing tests of `graph.go` and `diff.go` are rewritten against the walk, not deleted.

## Live test

For 4b: a foreground daemon without `codebase-memory-mcp` in its `PATH` and a real stdio MCP session on this repository. `callers` with depth 3 of a Go function, `callers` of a TypeScript function of the plugin, `impact` of `config_check` in `install.sh`, `impact` with `base` on a branch with a change, and `impact` in a Python file, which must answer `partial`. After the idle time no child process is left.
````

**Step 2.** `docs/external-programs.md`:

- `As of: 2026-12-28 · Status: steps 1 to 3 and 5 implemented, the others planned` becomes `As of: 2026-12-29 · Status: steps 1 to 3 and 5 implemented, step 4a built, step 4b not started`. The paragraph behind it and the row and the section of step 5 stay as they are.
- Row 4a of the first table: `a breadth-first walk over the language servers, compared with CBM` becomes `a breadth-first walk over the language servers, compared with CBM (done: slower than CBM, so CBM stays)`.
- Row 4b: `the switch: the lenses use the walk, the CBM adapter is removed` becomes `the switch: the lenses use the walk, the CBM adapter is removed (not started: 4a missed its acceptance point 2)`.
- The table "What stays external" gets behind the row `bash` the row

  ```markdown
  | `codebase-memory-mcp` | the walk that would replace it is slower at the 95th percentile of the first answer ([call-graph](specs/call-graph.md#measurements)) |
  ```

- "Measurements": behind the row `direct callers of cbm.Service.Trace` (the last one of the table) add the row, with the dashes as they are:

  ```markdown
  | first answer for callers of 40 Go functions at depth 3, 95th percentile, measured on 2026-12-29 | CBM: – | the walk: – |
  ```

**Step 3.** `docs/handover.md`:

- Behind the last bullet of "Since then, by release" add: "- After `v0.6.0`: a walk over the call hierarchy of the language servers and the shell index exists as the package `internal/graph`, with a test that compares it with CBM; no lens uses it ([spec](specs/call-graph.md)). Every question to a language server waits for work that the server reports, but not for a workspace that does not load, and an answer that CBM cut at `explore.cbm.max_output_tokens` is `truncated`."
- Row 4a of "Replacing external programs": the cell "Done when" becomes "done: [call-graph](specs/call-graph.md) is built and compared on 40 functions each in Go and TypeScript. Acceptance point 2 failed: the walk is slower than CBM at the 95th percentile of the first answer ([numbers](specs/call-graph.md#measurements)), so CBM stays".
- Row 4b: the cell "Done when" becomes "not started, because acceptance point 2 of 4a failed; the adapter, its keys and its pins stay".
- Behind that table add a paragraph: "Open to the owner after step 4a, without a recommendation: to change the time rule of the [spec](specs/call-graph.md#step-4a-build-and-compare), or to ask for a cache of answers in front of the walk. A cache would change repeated answers only, not the first one. Until then nothing of step 4b is done."
- The two items under "Open" that end with step 4b (`explore` waits for the index, CBM frontend that hangs in a call) stay as they are.

**Step 4.** `docs/explore.md`:

| Place                                    | Old fragment                                                                                                           | New text                                                                                                                                                                                                                                                                                                                                                                                                                                    |
| ---------------------------------------- | ---------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| "Not implemented yet"                    | `steps 4a, 4b` and `call graph over the language servers instead of CBM ([call-graph](specs/call-graph.md))`           | `step 4b` and `the lenses use the call graph over the language servers instead of CBM; not started, because the walk of step 4a is slower ([call-graph](specs/call-graph.md))`                                                                                                                                                                                                                                                              |
| §4.1, behind the row `internal/nofollow` | –                                                                                                                      | a new row: `` `internal/graph` ``, `a walk over callers and callees through a language server or the shell index; used by no lens ([call-graph](specs/call-graph.md))`, `` `backend/lsp` ``, `present`                                                                                                                                                                                                                                      |
| §4.1, rules of the linter, first row     | `` `lens`, `anchor`, ``                                                                                                | `` `lens`, `graph`, `anchor`, ``                                                                                                                                                                                                                                                                                                                                                                                                            |
| §8.1, row "Tools used", at its end       | `` `auto_index` stays off. ``                                                                                          | `` `auto_index` stays off. An answer that CBM cut at `max_output_tokens` (`"truncated": true`) makes the lens `truncated` with `next = "refine"`. ``                                                                                                                                                                                                                                                                                        |
| §8.2, row "Readiness"                    | `after a document was opened just now, or files changed, a request waits until the server reports no work in progress` | ``every question for definitions, references, implementations or calls waits until the server reports no work in progress, and before that until 150 ms have passed since a document was opened or a change was told, so that the server can begin its work. It does not wait for a workspace that does not load, which `gopls` reports as work with the title `Error loading workspace`. When the time ends in the wait, nothing is sent`` |
| §14, row "Adapter"                       | `LSP against the real server on a fixture;`                                                                            | ``LSP against the real server on a fixture; the walk over calls against a server in memory and, with `AIDEVASSIST_LIVE_CBM`, against a real CBM on this repository;``                                                                                                                                                                                                                                                                       |

**Step 5.** Format the changed pages: `dprint fmt docs/specs/call-graph.md docs/external-programs.md docs/handover.md docs/explore.md --excludes-override '**/node_modules' '**/pnpm-lock.yaml' '**/*.mjs' '**/*.bats' 'plugins/*/plugin/**'`. Then run the same with `check`. Expected: no output about a file.

**Step 6.** Commit with the message `Docs: the walk over calls is built, and CBM stays`.

**Step 7.** Acceptance checks, after the commit. Run each at the top of the checkout and compare:

```bash
git diff --stat origin/main -- services/aidevassist/internal/lens services/aidevassist/internal/config services/aidevassist/go.mod services/aidevassist/go.sum plugins install
git grep -nE '^\s+go |go func|wg\.Go' -- services/aidevassist/internal/graph ':!*_test.go'
git grep -ln 'internal/graph"' -- services
git grep -n '"truncated"' -- services/aidevassist/internal/backend/cbm/service.go
(cd services/aidevassist && go list -f '{{join .Imports "\n"}}' ./internal/graph)
(cd services/aidevassist && env -u AIDEVASSIST_LIVE_CBM go test -count=1 -v ./internal/daemon -run TestTheWalkAgainstCBM)
```

Expected: nothing; nothing; only files that end in `_test.go`; one line; a list whose only package of this module is `internal/backend/lsp`, without `os`; a skipped test that names `AIDEVASSIST_LIVE_CBM`. Then run the commands `Test` and `Lint` of the toolchain. Expected: both pass. When something is wrong, do not amend: say so in your answer.

## Left to the caller

These criteria of the spec need CBM, a running daemon or a pull request, so no task covers them. The caller does them after task 7 and before the pull request:

- The comparison: `AIDEVASSIST_LIVE_CBM=<path of codebase-memory-mcp 0.13.0> go test -count=1 -timeout 30m -v ./internal/daemon -run TestTheWalkAgainstCBM` in `services/aidevassist`, when the installed service has not used CBM for `explore.cbm.idle_shutdown_ms`. A second run draws the same symbols.
- The numbers, as a commit of its own. Places: in `docs/specs/call-graph.md`, section "Measurements", all cells with `–` of the only table there (the column "Point 2" holds `held` or `missed`); in `docs/external-programs.md`, section "Measurements", the two `–` of the last row; the date in that row when it is another one. When the comparison holds point 2 in every row, the texts of task 7 that say "failed" are wrong: correct them before the commit.
- The live test with a foreground daemon of this branch and the installed release: `callers` and `callees` with depth 1 of a Go, a TypeScript and a shell function give the same places. In a scratch Go module: a `references` lens, then a syntax error in `go.mod`, then the lens twice more, both back long before the timeout; after the repair it answers as at first.
- The pull request: the three tables, a verdict for every hit that only CBM has, "acceptance point 2 failed" with the numbers, why point 3 is left out, and what the live test did and showed.

## Machine-readable tasks

```json
[
  {
    "id": 1,
    "title": "The scripted language server holds answers back and reports progress on demand",
    "files": [
      "services/aidevassist/internal/backend/lsp/fakelsp/main.go",
      "services/aidevassist/internal/backend/lsp/client_test.go",
      "services/aidevassist/internal/backend/lsp/fakelsp_test.go"
    ],
    "consumes": [],
    "produces": ["fakelsp.itemResults", "fakelsp.holds", "fakelsp.progress", "fakelsp.time", "lsptests.helpers"],
    "complexity": "standard"
  },
  {
    "id": 2,
    "title": "The client waits for reported work and answers from the entries of a walk",
    "files": [
      "services/aidevassist/internal/backend/lsp/client.go",
      "services/aidevassist/internal/backend/lsp/watch.go",
      "services/aidevassist/internal/backend/lsp/language.go",
      "services/aidevassist/internal/backend/lsp/unsent_test.go",
      "services/aidevassist/internal/backend/lsp/client_test.go",
      "services/aidevassist/internal/backend/lsp/ready_test.go",
      "services/aidevassist/internal/backend/lsp/walk_test.go",
      "services/aidevassist/internal/backend/lsp/state_test.go"
    ],
    "consumes": ["fakelsp.itemResults", "fakelsp.holds", "fakelsp.progress", "fakelsp.time", "lsptests.helpers"],
    "produces": [
      "lsp.Call",
      "lsp.ErrGone",
      "lsp.Client.Prepare",
      "lsp.Client.Callers",
      "lsp.Client.Callees",
      "lsp.KindFile",
      "lsp.KindModule",
      "lsp.KindNamespace",
      "lsp.KindPackage",
      "lsp.KindMethod",
      "lsp.KindFunction",
      "lsp.KindVariable"
    ],
    "complexity": "complex"
  },
  {
    "id": 3,
    "title": "The walk",
    "files": [
      "services/aidevassist/internal/graph/graph.go",
      "services/aidevassist/internal/graph/follow.go",
      "services/aidevassist/internal/graph/graph_test.go",
      "services/aidevassist/internal/graph/follow_test.go",
      "services/aidevassist/.golangci.yml"
    ],
    "consumes": [
      "lsp.Call",
      "lsp.ErrGone",
      "lsp.Client.Prepare",
      "lsp.Client.Callers",
      "lsp.Client.Callees",
      "lsp.KindFile",
      "lsp.KindModule",
      "lsp.KindNamespace",
      "lsp.KindPackage",
      "lsp.KindMethod",
      "lsp.KindFunction",
      "lsp.KindVariable"
    ],
    "produces": [
      "graph.Walk",
      "graph.Server",
      "graph.Query",
      "graph.Direction",
      "graph.Result",
      "graph.Hit",
      "graph.Missing",
      "graph.MaxRequests",
      "graph.ErrNoFunction",
      "graph.ErrRequests",
      "graph.ErrSymbols"
    ],
    "complexity": "complex"
  },
  {
    "id": 4,
    "title": "The shell index names column and kind, and its entries can be asked further",
    "files": [
      "services/aidevassist/internal/backend/shell/answer.go",
      "services/aidevassist/internal/backend/shell/answer_test.go",
      "services/aidevassist/internal/backend/shell/reference_test.go",
      "services/aidevassist/internal/backend/shell/walk_test.go"
    ],
    "consumes": [
      "graph.Walk",
      "graph.Server",
      "graph.Query",
      "graph.MaxRequests",
      "lsp.Call",
      "lsp.KindFile",
      "lsp.KindFunction",
      "lsp.KindVariable"
    ],
    "produces": ["shell.Handle.Prepare", "shell.Handle.Callers", "shell.Handle.Callees"],
    "complexity": "standard"
  },
  {
    "id": 5,
    "title": "A cut answer of the code graph is truncated",
    "files": ["services/aidevassist/internal/backend/cbm/service.go", "services/aidevassist/internal/backend/cbm/service_test.go"],
    "consumes": [],
    "produces": ["cbm.Result.Truncated"],
    "complexity": "trivial"
  },
  {
    "id": 6,
    "title": "The comparison with CBM",
    "files": [
      "services/aidevassist/internal/daemon/graph_live_test.go",
      "services/aidevassist/internal/daemon/graph_sample_test.go"
    ],
    "consumes": [
      "graph.Walk",
      "graph.Query",
      "graph.Direction",
      "graph.Result",
      "graph.Hit",
      "graph.Missing",
      "graph.MaxRequests",
      "lsp.Call",
      "lsp.Client.Prepare",
      "lsp.KindMethod",
      "lsp.KindFunction",
      "cbm.Result.Truncated"
    ],
    "produces": ["daemon.TestTheWalkAgainstCBM"],
    "complexity": "complex"
  },
  {
    "id": 7,
    "title": "Documentation and the acceptance checks",
    "files": ["docs/specs/call-graph.md", "docs/external-programs.md", "docs/handover.md", "docs/explore.md"],
    "consumes": ["graph.Walk", "daemon.TestTheWalkAgainstCBM", "lsp.Client.Prepare", "shell.Handle.Prepare", "cbm.Result.Truncated"],
    "produces": [],
    "complexity": "standard"
  }
]
```
