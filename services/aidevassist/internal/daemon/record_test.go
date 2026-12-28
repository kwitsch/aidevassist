package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/egress"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/gittest"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/record"
)

const (
	collecting  = "[debug]\ncollect = true\n"
	testSession = "0a1b2c3d-1111-2222-3333-444455556666"
	testSecret  = "AKIA_FAKE_SECRET"
)

// records returns the records of a directory in order.
func records(t *testing.T, dir string) []map[string]any {
	t.Helper()

	paths, err := filepath.Glob(filepath.Join(dir, "calls-*.jsonl"))
	if err != nil {
		t.Fatal(err)
	}

	var out []map[string]any
	for _, path := range paths {
		out = append(out, logLines(t, path)...)
	}

	return out
}

// recorded stops the daemon, which writes what is queued, and returns the records.
func (in *instance) recorded(t *testing.T) []map[string]any {
	t.Helper()
	in.stopAndWait(t)

	return records(t, in.debugPath())
}

// send posts raw bytes and returns status and body.
func (in *instance) send(t *testing.T, path string, body []byte, header http.Header) (int, string) {
	t.Helper()

	req, err := http.NewRequest(http.MethodPost, "http://daemon"+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}

	if header != nil {
		req.Header = header
	}

	resp, err := in.client.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}

	return resp.StatusCode, string(raw)
}

func (in *instance) noRecords(t *testing.T) {
	t.Helper()

	if _, err := os.Stat(in.debugPath()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%s: %v, want no such directory", in.debugPath(), err)
	}
}

func TestCollectingChangesNoAnswer(t *testing.T) {
	url, _ := typedD1(t)
	scanner := &fakeScanner{}
	config := d1Config(url)
	off, on := startScanned(t, config, scanner.build), startScanned(t, config+collecting, scanner.build)
	repo := repoWithCommit(t)

	oversized := []byte(`{"scope":{"projectDir":"/r"},"input":{"text":"` + strings.Repeat("a", maxRequestBody) + `"}}`)

	type request struct {
		path   string
		body   []byte
		header http.Header
		status int
	}

	cases := []request{
		{"/v1/delegate/gate", bodyBytes(t, delegateReq(repo, sampleGate)), nil, 200},
		{"/v1/delegate/gate", []byte(`{"scope":{},"nope":1}`), nil, 400},
		{"/v1/delegate/gate", []byte(`not json`), nil, 400},
		{"/v1/delegate/gate", nil, nil, 400},
		{"/v1/delegate/gate", oversized, nil, 400},
		{"/v1/delegate/gate", bodyBytes(t, childReq(repo, sampleGate)), nil, 403},
		{"/v1/delegate/gate", bodyBytes(t, delegateReq(repo, sampleGate)), http.Header{api.HeaderProtocol: {"999"}}, 409},
		{"/v1/debug/rejected", []byte(`{"scope":{"projectDir":"/r"},"tool":"gate","error":"e"}`), nil, 204},
		{"/v1/debug/rejected", []byte(`{"tool":"gate","error":"e","more":1}`), nil, 400},
		{"/v1/debug/rejected", []byte(`{"tool":"gate","error":"e"} x`), nil, 400},
		{"/v1/debug/rejected", oversized, nil, 400},
		{"/v1/debug/rejected", []byte(`{"tool":"gate","error":"e"}`), http.Header{api.HeaderProtocol: {"999"}}, 409},
	}

	for i, c := range cases {
		wantStatus, wantBody := off.send(t, c.path, c.body, c.header)
		status, body := on.send(t, c.path, c.body, c.header)

		if status != wantStatus || body != wantBody || status != c.status {
			t.Errorf("case %d %s: %d %.200q with the option on, %d %.200q off, want status %d", i, c.path, status, body, wantStatus, wantBody, c.status)
		}
	}

	off.stopAndWait(t)
	off.noRecords(t)

	got := on.recorded(t)
	if len(got) != 8 {
		t.Fatalf("%d records, want seven calls and one refusal", len(got))
	}

	if r := got[0]; r["tool"] != "gate" || r["status"] != 200.0 || r["client"] != "cli" || r["pid"] != 7.0 || r["request"].(map[string]any)["input"] == nil ||
		r["response"].(map[string]any)["verdict"] != "accept" || r["gates"].(map[string]any)["accept"] != 0.85 || r["code"] != nil || r["withheld"] != nil {
		t.Errorf("gate = %v", r)
	}

	if got[1]["code"] != "bad_request" || got[2]["request"] != "not json" || got[3]["request"] != "" || got[5]["code"] != "scope" || got[5]["decideChild"] != true {
		t.Errorf("records = %v", got[1:6])
	}

	if r := got[4]; r["truncated"] != true || r["request"].(map[string]any)["omittedBytes"] != float64(len(oversized)) || r["pid"] != nil {
		t.Errorf("oversized = %.300v", r)
	}

	if r := got[6]; r["status"] != 409.0 || r["code"] != "protocol" || r["request"].(map[string]any)["input"] == nil {
		t.Errorf("protocol = %v", r)
	}

	if r := got[7]; r["rejected"] != true || r["tool"] != "gate" || r["status"] != nil || r["ms"] != 0.0 || r["response"] != "e" {
		t.Errorf("refusal = %v", r)
	}

	info, err := os.Stat(on.debugPath())
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("directory mode = %v, %v", info, err)
	}
}

// Every kind of step reaches the records, and the text of an out file with it.
func TestRecordsHoldTheSteps(t *testing.T) {
	url, _ := typedD1(t)

	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"model":"real-model","choices":[{"message":{"role":"assistant","content":"` + externalAnswer + `"}}]}`))
	}))
	t.Cleanup(llm.Close)

	claude, _ := scriptedClaude(t, "#!/bin/sh\ncat >/dev/null\n"+`echo '{"is_error":false,"structured_output":{"verdict":"adjust","advice":"look at main.go"}}'`+"\n")

	in := startScanned(t, d1Config(url)+fmt.Sprintf("[loop]\nbackend = \"external\"\n[llm]\nurl = %q\nmodels = [\"m1\"]\n[advise]\nmode = \"brief\"\n[explore.bin]\nclaude = %q\n", llm.URL, claude)+collecting, (&fakeScanner{}).build)
	repo := d1Repo(t)

	exploreOK(t, in, request(repo, "", textLensOf("n", "needle")))

	var out api.LoopOutput
	if code := in.post(t, "/v1/delegate/summarize", loopBody(repo, "the parser", "a.ts"), &out); code != http.StatusOK || out.Path == "" {
		t.Fatalf("summarize: %d %+v", code, out)
	}

	advice, code := consult(t, in, api.Scope{ProjectDir: repo, SessionID: "not-a-uuid", PID: 5}, api.AdviseInput{Stage: "plan", Question: "q", SessionID: testSession, Diff: true})
	if code != http.StatusOK || advice.Status != api.AdviseOK {
		t.Fatalf("advise: %d %+v", code, advice)
	}

	kinds := func(r map[string]any) []string {
		var names []string

		steps, _ := r["steps"].([]any)
		for _, s := range steps {
			names = append(names, s.(map[string]any)["kind"].(string))
		}

		return names
	}

	got := in.recorded(t)
	if len(got) != 3 {
		t.Fatalf("%d records, want 3", len(got))
	}

	for i, want := range [][]string{{"decision", "filter", "journal"}, {"external", "decision", "answer"}, {"child", "answer", "journal"}} {
		for _, kind := range want {
			if !slices.Contains(kinds(got[i]), kind) {
				t.Errorf("record %d has the steps %v, want %s", i, kinds(got[i]), kind)
			}
		}
	}

	if raw := fmt.Sprint(got[1]["steps"]); !strings.Contains(raw, externalAnswer) {
		t.Errorf("steps = %s, want the text of the out file", raw)
	}

	if got[2]["session"] != testSession || got[2]["pid"] != 5.0 {
		t.Errorf("advise header = %v %v", got[2]["session"], got[2]["pid"])
	}
}

// A secret in the part of the diff that is cut away for the reviewer withholds the record.
func TestASecretInTheCutDiffWithholdsTheRecord(t *testing.T) {
	claude, _ := scriptedClaude(t, "#!/bin/sh\ncat >/dev/null\n"+`echo '{"is_error":false,"structured_output":{"verdict":"adjust","advice":"fine"}}'`+"\n")
	in := startScanned(t, fmt.Sprintf("[advise]\nmode = \"brief\"\n[advise.brief]\ndiff_bytes = 1000\n[explore.bin]\nclaude = %q\n", claude)+collecting, (&fakeScanner{}).build)

	repo := repoWithCommit(t)
	writeFile(t, filepath.Join(repo, "a.ts"), strings.Repeat("// line\n", 300)+"// "+testSecret+"\n"+strings.Repeat("// line\n", 300))

	out, _ := consult(t, in, api.Scope{ProjectDir: repo, SessionID: testSession}, api.AdviseInput{Stage: "verify", Question: "q", Diff: true})
	if out.Status != api.AdviseOK {
		t.Fatalf("advise = %+v", out)
	}

	got := in.recorded(t)
	if len(got) != 1 || got[0]["withheld"] != "secret" || got[0]["request"] != nil || got[0]["session"] != testSession {
		t.Errorf("records = %v", got)
	}

	if raw := fmt.Sprint(got); strings.Contains(raw, "AKIA") {
		t.Error("a part of the secret is in the record")
	}
}

func TestAMissingScannerWithholdsAndChangesNoAnswer(t *testing.T) {
	url, _ := typedD1(t)
	in := startScanned(t, d1Config(url)+collecting, noScanner)

	var out api.GateOutput
	if code := in.post(t, "/v1/delegate/gate", delegateReq(repoWithCommit(t), sampleGate), &out); code != http.StatusOK || out.Verdict != api.VerdictAccept {
		t.Errorf("gate: %d %+v", code, out)
	}

	if got := in.recorded(t); len(got) != 1 || got[0]["withheld"] != "scan_failed" || got[0]["status"] != 200.0 {
		t.Errorf("records = %v", got)
	}
}

func TestAnUnwritableDirectoryChangesNoAnswer(t *testing.T) {
	url, _ := typedD1(t)
	in := startScanned(t, d1Config(url)+collecting, (&fakeScanner{}).build)

	if err := os.MkdirAll(filepath.Dir(in.debugPath()), 0o700); err != nil {
		t.Fatal(err)
	}

	writeFile(t, in.debugPath(), "a file, not a directory")

	var out api.GateOutput
	if code := in.post(t, "/v1/delegate/gate", delegateReq(repoWithCommit(t), sampleGate), &out); code != http.StatusOK || out.Verdict != api.VerdictAccept {
		t.Errorf("gate: %d %+v", code, out)
	}
}

func TestAProjectFileCannotSwitchCollectingOn(t *testing.T) {
	in := start(t, "")
	repo := gittest.Repo(t)
	writeFile(t, filepath.Join(repo, ".aidevassist.toml"), collecting)

	if code, e := in.failed(t, "/v1/delegate/gate", delegateReq(repo, sampleGate)); code != http.StatusUnprocessableEntity || e.Code != api.CodeConfig {
		t.Errorf("status %d, %+v; want 422 config", code, e)
	}

	in.stopAndWait(t)
	in.noRecords(t)
}

// A rejected project file is an error of a recorded call.
func TestAConfigRefusalIsRecorded(t *testing.T) {
	in := startScanned(t, collecting, (&fakeScanner{}).build)
	repo := gittest.Repo(t)
	writeFile(t, filepath.Join(repo, ".aidevassist.toml"), "[debug]\nmax_mb = 1\n")

	in.failed(t, "/v1/delegate/gate", delegateReq(repo, sampleGate))

	if got := in.recorded(t); len(got) != 1 || got[0]["code"] != "config" || got[0]["status"] != 422.0 {
		t.Errorf("records = %v", got)
	}
}

func TestReloadSwitchesCollecting(t *testing.T) {
	bins := withoutRealBinaries("")
	in := startScanned(t, bins, (&fakeScanner{}).build)

	switchTo := func(toml string, want bool) {
		t.Helper()
		writeFile(t, in.configPath, toml)

		in.reload <- struct{}{}

		for deadline := time.Now().Add(3 * time.Second); in.configValue(t, "debug.collect") != any(want); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("debug.collect did not become %v", want)
			}
		}
	}

	in.send(t, "/v1/delegate/gate", []byte(`"before"`), nil)
	switchTo(bins+collecting, true)
	in.send(t, "/v1/delegate/gate", []byte(`"while"`), nil)
	switchTo(bins, false)
	in.send(t, "/v1/delegate/gate", []byte(`"after"`), nil)

	if got := in.recorded(t); len(got) != 1 || got[0]["request"] != "while" {
		t.Errorf("records = %v, want only the call while the option was on", got)
	}
}

// The log names the directory at start and at each reload, but only while the option is on.
func TestTheLogNamesTheRecordDirectory(t *testing.T) {
	dir := t.TempDir()
	config, debugPath := filepath.Join(dir, "config.toml"), filepath.Join(dir, "debug")

	writeFile(t, config, collecting)

	logged := captureLog(t)

	d, err := New(Options{ConfigPath: config, DebugPath: debugPath})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(d.pool.Close)
	t.Cleanup(func() { d.closeRecorder(context.Background()) })

	if text := logged(); strings.Count(text, debugPath) != 1 {
		t.Errorf("log at start = %q, want one line that names %s", text, debugPath)
	}

	logged = captureLog(t)

	d.reload()

	if text := logged(); strings.Count(text, debugPath) != 1 {
		t.Errorf("log at a reload = %q, want one line that names %s", text, debugPath)
	}

	writeFile(t, config, "")

	logged = captureLog(t)

	d.reload()

	off, err := New(Options{ConfigPath: config, DebugPath: debugPath})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(off.pool.Close)
	t.Cleanup(func() { off.closeRecorder(context.Background()) })

	if text := logged(); strings.Contains(text, debugPath) {
		t.Errorf("log with the option off = %q, want no line that names %s", text, debugPath)
	}
}

func TestARefusalWithASecretKeepsOnlyItsHeader(t *testing.T) {
	in := startScanned(t, collecting, (&fakeScanner{}).build)

	calls := []api.RejectedCall{
		{Scope: api.Scope{SessionID: testSession, Client: api.ClientMCP, PID: 3}, Tool: "explore", Arguments: json.RawMessage(`{"lense": [1]}`), Error: "unexpected \"lense\"", Truncated: true},
		{Scope: api.Scope{SessionID: "ghp_" + strings.Repeat("a", 36), Client: "other"}, Tool: testSecret, Error: "unknown tool"},
	}

	for _, c := range calls {
		if code, body := in.send(t, "/v1/debug/rejected", bodyBytes(t, c), nil); code != http.StatusNoContent || body != "" {
			t.Errorf("answer = %d %q, want 204 without a body", code, body)
		}
	}

	got := in.recorded(t)
	if len(got) != 2 {
		t.Fatalf("records = %v", got)
	}

	if r := got[0]; r["tool"] != "explore" || r["session"] != testSession || r["truncated"] != true || r["response"] != calls[0].Error ||
		fmt.Sprint(r["request"]) != "map[arguments:map[lense:[1]] tool:explore]" {
		t.Errorf("refusal = %v", r)
	}

	if r := got[1]; r["tool"] != "unknown" || r["withheld"] != "secret" || r["session"] != nil || r["client"] != nil || strings.Contains(fmt.Sprint(r), "AKIA") || strings.Contains(fmt.Sprint(r), "ghp_") {
		t.Errorf("refusal with a secret = %v", r)
	}
}

// The record package holds the names a second time, because it imports nothing of the daemon.
func TestTheRecordKnowsEveryName(t *testing.T) {
	dir := t.TempDir()
	w := record.NewWriter(dir)
	w.Configure(record.Limits{MaxBytes: 1 << 30, Keep: time.Hour}, func(context.Context, string) error { return nil })

	d, err := New(Options{ConfigPath: filepath.Join(t.TempDir(), "absent.toml")})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(d.pool.Close)

	var names []string

	for _, p := range d.posts() {
		if p.tool != "" {
			names = append(names, p.tool)
		}
	}

	codes := []string{api.CodeBadRequest, api.CodeConfig, api.CodeProtocol, api.CodeScope, api.CodeInternal, api.CodeUpstream}

	for i, name := range names {
		body := bodyBytes(t, api.ErrorBody{Error: api.Error{Code: codes[i%len(codes)]}})
		client := []string{api.ClientMCP, api.ClientCLI}[i%2]
		w.Submit(record.Entry{Tool: name, Client: client, Status: 500, Response: body}, nil)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	w.Close(ctx)

	got := records(t, dir)
	if len(got) != 11 {
		t.Fatalf("%d records, want one per tool", len(got))
	}

	for i, r := range got {
		if r["tool"] != names[i] || r["code"] != codes[i%len(codes)] || r["client"] == nil {
			t.Errorf("record = %v, want tool %s and code %s", r, names[i], codes[i%len(codes)])
		}
	}
}

// The records are scanned one at a time: a scan that was given up keeps its place until it has ended,
// so that large records never take the scans of payloads and decisions.
func TestRecordScansRunOneAtATime(t *testing.T) {
	var calls atomic.Int32

	started, release := make(chan struct{}, 4), make(chan struct{})
	t.Cleanup(func() { close(release) })

	// It ignores its context, like a slow rule of the library.
	scan := func(context.Context, string) (bool, error) {
		calls.Add(1)
		started <- struct{}{}
		<-release

		return false, nil
	}

	d, err := New(Options{
		ConfigPath: filepath.Join(t.TempDir(), "absent.toml"),
		newScanner: func() (egress.ScanFunc, error) { return scan, nil },
	})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(d.pool.Close)

	scanFor := func(limit time.Duration) <-chan error {
		done := make(chan error, 1)

		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), limit)
			defer cancel()

			done <- d.scanRecord(ctx, "a record")
		}()

		return done
	}

	// The limit leaves the scan time to start.
	first := scanFor(time.Second)

	<-started

	if err := <-first; err == nil {
		t.Error("a scan that was given up counts as clean")
	}

	if err := <-scanFor(20 * time.Millisecond); err == nil {
		t.Error("a scan that never started counts as clean")
	}

	select {
	case <-started:
		t.Fatal("a second scan started while the first one was still running")
	case <-time.After(100 * time.Millisecond):
	}

	if n := calls.Load(); n != 1 {
		t.Fatalf("%d scans started, want 1", n)
	}

	release <- struct{}{} // the first scan ends

	second := scanFor(10 * time.Second)

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("no scan started after the first one had ended")
	}

	release <- struct{}{}

	if err := <-second; err != nil {
		t.Errorf("the scan after the first one: %v", err)
	}
}

// The recorder gets the scan that runs one at a time, after a reload too. Its own goroutine gives a
// scan up only after the limit of 30 s, which passes at once in the bubble.
func TestTheRecorderScansOneAtATime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32

		release := make(chan struct{})

		// It ignores its context, like a slow rule of the library.
		scan := func(context.Context, string) (bool, error) {
			calls.Add(1)
			<-release

			return false, nil
		}

		dir := t.TempDir()
		config, debugPath := filepath.Join(dir, "config.toml"), filepath.Join(dir, "debug")
		writeFile(t, config, collecting)

		d, err := New(Options{ConfigPath: config, DebugPath: debugPath, newScanner: func() (egress.ScanFunc, error) { return scan, nil }})
		if err != nil {
			t.Fatal(err)
		}

		t.Cleanup(d.pool.Close)
		t.Cleanup(func() { d.closeRecorder(context.Background()) })
		t.Cleanup(func() { close(release) })

		scans := func(want int32) {
			t.Helper()
			synctest.Wait()

			if n := calls.Load(); n != want {
				t.Fatalf("%d scans started, want %d", n, want)
			}
		}

		d.recorder.Submit(record.Entry{Tool: "gate"}, nil)
		scans(1)

		d.reload()
		d.recorder.Submit(record.Entry{Tool: "rank"}, nil)

		// Past the limit of the first record, within that of the second.
		time.Sleep(45 * time.Second)
		scans(1)

		release <- struct{}{} // the first scan ends

		scans(2)

		release <- struct{}{}

		synctest.Wait()

		got := records(t, debugPath)
		if len(got) != 2 || got[0]["withheld"] != "scan_failed" || got[1]["tool"] != "rank" || got[1]["withheld"] != nil {
			t.Errorf("records = %v, want the first one withheld and the second one cleared", got)
		}
	})
}

// slowDaemon returns a daemon, not serving, whose secret scan takes the time wait.
func slowDaemon(t *testing.T, wait time.Duration) (d *Daemon, debugPath string) {
	t.Helper()

	dir := t.TempDir()
	config := filepath.Join(dir, "config.toml")
	writeFile(t, config, withoutRealBinaries("[daemon]\ndrain_timeout_ms = 1000\n"+collecting))

	debugPath = filepath.Join(dir, "debug")

	d, err := New(Options{ConfigPath: config, TrustPath: filepath.Join(dir, "trust.json"), DebugPath: debugPath, newScanner: (&fakeScanner{wait: wait}).build})
	if err != nil {
		t.Fatal(err)
	}

	return d, debugPath
}

func queueOne(d *Daemon) {
	d.Handler().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1/delegate/gate", strings.NewReader(`{}`)))
}

func TestQueuedRecordsAreWrittenWhenServingFails(t *testing.T) {
	d, dir := slowDaemon(t, 500*time.Millisecond)

	ln, err := net.Listen("unix", filepath.Join(t.TempDir(), "d.sock"))
	if err != nil {
		t.Fatal(err)
	}

	_ = ln.Close()

	queueOne(d)

	if err := d.Serve(context.Background(), ln); err == nil || !strings.HasPrefix(err.Error(), "serve:") {
		t.Errorf("Serve = %v, want the error of the listener", err)
	}

	if got := records(t, dir); len(got) != 1 {
		t.Errorf("%d records, want 1", len(got))
	}
}

func TestQueuedRecordsAreWrittenOnStopAndAfterAFailedDrain(t *testing.T) {
	for name, c := range map[string]struct {
		hang bool
		scan time.Duration
	}{
		"stop": {false, 500 * time.Millisecond},
		// Longer than the drain of 1 s, shorter than drain and flush together.
		"drain": {true, 1500 * time.Millisecond},
	} {
		t.Run(name, func(t *testing.T) {
			d, dir := slowDaemon(t, c.scan)
			socket := filepath.Join(t.TempDir(), "d.sock")

			ln, err := net.Listen("unix", socket)
			if err != nil {
				t.Fatal(err)
			}

			ctx, stop := context.WithCancel(context.Background())
			defer stop()

			done := make(chan error, 1)

			go func() { done <- d.Serve(ctx, ln) }()

			if c.hang {
				conn, err := net.Dial("unix", socket)
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()

				// The body never comes, so the request is still running when the drain ends.
				if _, err := io.WriteString(conn, "POST /v1/delegate/gate HTTP/1.1\r\nHost: d\r\nContent-Length: 10\r\n\r\n"); err != nil {
					t.Fatal(err)
				}

				time.Sleep(200 * time.Millisecond)
			}

			queueOne(d)
			stop()

			if err := <-done; (err != nil) != c.hang || (c.hang && !strings.HasPrefix(err.Error(), "drain:")) {
				t.Errorf("Serve = %v", err)
			}

			if got := records(t, dir); len(got) != 1 {
				t.Errorf("%d records, want 1", len(got))
			}
		})
	}
}

// debug.max_mb counts megabytes and debug.keep_days days, at the start and after a reload.
func TestTheRecordLimitsReachTheWriter(t *testing.T) {
	dir := t.TempDir()
	config, debugPath := filepath.Join(dir, "config.toml"), filepath.Join(dir, "debug")

	if err := os.MkdirAll(debugPath, 0o700); err != nil {
		t.Fatal(err)
	}

	var names []string

	for i, s := range []struct {
		days int
		size int64
	}{{10, 1}, {5, 1}, {3, 3 << 20}, {2, 3 << 20}, {1, 1 << 20}} {
		at := time.Now().UTC().Add(-time.Duration(s.days) * 24 * time.Hour)
		names = append(names, fmt.Sprintf("calls-%s-%d.jsonl", at.Format("20060102T150405Z"), i+1))
		path := filepath.Join(debugPath, names[i])
		writeFile(t, path, "")

		if err := os.Truncate(path, s.size); err != nil {
			t.Fatal(err)
		}
	}

	left := func(want []string) {
		t.Helper()

		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			entries, err := os.ReadDir(debugPath)
			if err != nil {
				t.Fatal(err)
			}

			var got []string
			for _, e := range entries {
				got = append(got, e.Name())
			}

			slices.Sort(got)

			sorted := slices.Sorted(slices.Values(want))
			if slices.Equal(got, sorted) {
				return
			}

			if time.Now().After(deadline) {
				t.Fatalf("segments = %v, want %v", got, sorted)
			}
		}
	}

	writeFile(t, config, "[debug]\nmax_mb = 8\nkeep_days = 7\n")

	d, err := New(Options{ConfigPath: config, DebugPath: debugPath})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(d.pool.Close)
	t.Cleanup(func() { d.closeRecorder(context.Background()) })

	left(names[1:])

	writeFile(t, config, "[debug]\nmax_mb = 5\nkeep_days = 4\n")
	d.reload()

	// The age takes the second, the size the third.
	left(names[3:])
}

// A body of unknown length counts as the bytes that were read.
func TestAnOversizedChunkedBodyIsMarked(t *testing.T) {
	in := startScanned(t, collecting, (&fakeScanner{}).build)

	// Behind the MultiReader the client knows no length.
	req, err := http.NewRequest(http.MethodPost, "http://daemon/v1/delegate/gate", io.MultiReader(strings.NewReader(strings.Repeat("a", maxRequestBody+100))))
	if err != nil {
		t.Fatal(err)
	}

	if req.ContentLength != 0 {
		t.Fatalf("content length %d, want none", req.ContentLength)
	}

	resp, err := in.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", resp.StatusCode)
	}

	got := in.recorded(t)
	if len(got) != 1 || got[0]["truncated"] != true || got[0]["request"].(map[string]any)["omittedBytes"] != float64(maxRequestBody) {
		t.Errorf("records = %.300v", got)
	}
}

// Past record.MaxCaptured a successful body is only counted; that of an error is kept.
func TestCopiedBodiesPastTheCap(t *testing.T) {
	chunk := bytes.Repeat([]byte("a"), record.MaxCaptured/2+1)

	for _, status := range []int{http.StatusOK, http.StatusInternalServerError} {
		client := httptest.NewRecorder()
		out := &copied{ResponseWriter: client, status: http.StatusOK}
		out.WriteHeader(status)

		for range 3 {
			if n, err := out.Write(chunk); n != len(chunk) || err != nil {
				t.Fatalf("Write = %d, %v", n, err)
			}
		}

		size := 3 * len(chunk)
		if client.Body.Len() != size || out.size != int64(size) {
			t.Errorf("%d: the client got %d bytes, size %d, want %d", status, client.Body.Len(), out.size, size)
		}

		failed := status == http.StatusInternalServerError
		if out.left == failed || (failed && out.body.Len() != size) || (!failed && out.body.Len() != 0) {
			t.Errorf("%d: left %v, %d bytes kept", status, out.left, out.body.Len())
		}
	}
}
