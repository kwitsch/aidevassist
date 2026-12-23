package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp/lsptest"
)

// fakeServer writes a wrapper script that starts the scripted language server and returns its path. It stands in for npx and go:
// asked like npx for the path of a command it prints its own, any other call serves.
func fakeServer(t *testing.T, script map[string]any) string {
	t.Helper()

	env, _ := lsptest.Script(t, script)
	path := filepath.Join(t.TempDir(), "npx")
	body := "#!/bin/sh\ncase \"$*\" in *\"-c command -v \"*) echo \"$0\"; exit ;; esac\nexport " + strings.Join(env, " ") + "\nexec " + lsptest.Binary(t) + ` "$@"` + "\n"

	if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}

	return path
}

func tsRepoWithCommit(t *testing.T) string {
	t.Helper()

	repo := repoWithCommit(t)
	writeFile(t, filepath.Join(repo, "package.json"), "{}")
	writeFile(t, filepath.Join(repo, "def.ts"), "export function run() {}\n")
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-q", "-m", "ts")

	return repo
}

func definitionScript(repo string) map[string]any {
	return map[string]any{"results": map[string]any{
		"textDocument/definition": []any{map[string]any{"uri": "file://" + repo + "/def.ts", "range": map[string]any{"start": map[string]int{"line": 0, "character": 16}, "end": map[string]int{"line": 0, "character": 19}}}},
	}}
}

var defLens = api.Lens{ID: "d", Kind: api.KindDefinition, Query: "where", At: &api.Pos{Path: "a.ts", Line: 1}}

func TestExploreDefinitionThroughTheLanguageServerIsWarmOnTheSecondCall(t *testing.T) {
	repo := tsRepoWithCommit(t)
	in := start(t, fmt.Sprintf("[explore.bin]\nnpx = %q\n", fakeServer(t, definitionScript(repo))))

	first := exploreOK(t, in, request(repo, "", defLens))
	l := first.Lenses[0]

	if l.Status != api.LensResolved || len(l.Evidence) != 1 || l.Evidence[0].Path != "def.ts" || l.Evidence[0].Via != "lsp" || l.Evidence[0].Role != "definition" || first.Daemon.Warm {
		t.Fatalf("first call: lens %+v, warm %v; want a resolved lsp lens and a cold start", l, first.Daemon.Warm)
	}

	if second := exploreOK(t, in, request(repo, "", defLens)); !second.Daemon.Warm || second.Lenses[0].Status != api.LensResolved {
		t.Errorf("second call: warm %v, lens %+v; want warm", second.Daemon.Warm, second.Lenses[0])
	}

	data, err := os.ReadFile(in.logPath)
	if err != nil || !strings.Contains(string(data), `"warm":true`) || !strings.Contains(string(data), `"warm":false`) || strings.Count(string(data), `"cold":true`) != 1 {
		t.Errorf("journal = %s (%v), want one cold and one warm entry", data, err)
	}
}

func TestStatusListsLanguageServerInstances(t *testing.T) {
	repo := tsRepoWithCommit(t)
	in := start(t, fmt.Sprintf("[explore.bin]\nnpx = %q\n", fakeServer(t, definitionScript(repo))))

	var before api.Status
	in.get(t, "/v1/status", nil, &before)

	if len(before.LSP) != 0 {
		t.Errorf("instances before any call: %+v", before.LSP)
	}

	if before.RSSKB <= 0 || before.Calls != 0 || before.LSPStarts != 0 {
		t.Errorf("rss = %d, calls = %d, starts = %d before any call", before.RSSKB, before.Calls, before.LSPStarts)
	}

	exploreOK(t, in, request(repo, "", defLens))

	var after api.Status
	in.get(t, "/v1/status", nil, &after)

	if after.Calls != 0 || after.LSPStarts != 1 {
		t.Errorf("calls = %d, starts = %d after one call; want 0 and 1", after.Calls, after.LSPStarts)
	}

	if len(after.LSP) != 1 || after.LSP[0].Root != repo || after.LSP[0].State != "ready" || after.LSP[0].PID == 0 || after.LSP[0].RSSKB <= 0 || after.LSP[0].LastUse == "" || !strings.Contains(after.LSP[0].Detail, "tsserver") {
		t.Errorf("instances = %+v", after.LSP)
	}
}

func TestStatusCountsRunningCalls(t *testing.T) {
	repo := tsRepoWithCommit(t)
	script := definitionScript(repo)
	script["initDelayMs"] = 1500

	in := start(t, fmt.Sprintf("[explore.bin]\nnpx = %q\n", fakeServer(t, script)))
	done := make(chan struct{})

	go func() { exploreOK(t, in, request(repo, "", defLens)); close(done) }()

	var s api.Status
	for deadline := time.Now().Add(time.Second); s.Calls != 1 && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		in.get(t, "/v1/status", nil, &s)
	}

	<-done

	if s.Calls != 1 {
		t.Errorf("calls = %d while one runs", s.Calls)
	}
}

func TestMissingLanguageServerFallsBackToText(t *testing.T) {
	repo := tsRepoWithCommit(t)
	in := start(t, "[explore.bin]\nnpx = \"/nonexistent/npx\"\n")

	out := exploreOK(t, in, request(repo, "", api.Lens{ID: "r", Kind: api.KindReferences, Query: "q", Symbol: "run"}))

	if l := out.Lenses[0]; l.Status != api.LensPartial || len(l.Evidence) == 0 || l.Evidence[0].Via != "rg" || !strings.Contains(strings.Join(l.Gaps, " "), "language server unavailable") {
		t.Errorf("lens = %+v", l)
	}
}

func TestDaemonStaysWhileALanguageServerLivesAndStopsItOnExit(t *testing.T) {
	repo := tsRepoWithCommit(t)
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	script := definitionScript(repo)
	script["childPidFile"] = pidFile

	in := start(t, fmt.Sprintf("[daemon]\nidle_exit_ms = 300\n[explore.bin]\nnpx = %q\n", fakeServer(t, script)))

	exploreOK(t, in, request(repo, "", defLens))

	select {
	case err := <-in.done:
		t.Fatalf("the daemon exited (%v) while a language server was alive", err)
	case <-time.After(1500 * time.Millisecond):
	}

	data, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}

	pid, _ := strconv.Atoi(strings.TrimSpace(string(data)))
	if syscall.Kill(pid, 0) != nil {
		t.Fatal("the server's child is not running")
	}

	in.stop()

	select {
	case err := <-in.done:
		if err != nil {
			t.Errorf("Serve: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the daemon did not stop")
	}

	in.done <- nil // the cleanup of start reads it again

	deadline := time.Now().Add(5 * time.Second)
	for syscall.Kill(pid, 0) == nil && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}

	if syscall.Kill(pid, 0) == nil {
		t.Error("a child of the language server survived the daemon")
	}
}

func TestExploreLanguageLensOutsideTypeScriptProjectIsAnsweredByText(t *testing.T) {
	in := start(t, "")
	repo := repoWithCommit(t)
	writeFile(t, filepath.Join(repo, "a.ts"), "run()\n")

	l := exploreOK(t, in, request(repo, "", api.Lens{ID: "d", Kind: api.KindDefinition, Query: "q", Symbol: "run"})).Lenses[0]
	if l.Status != api.LensPartial || !strings.Contains(strings.Join(l.Gaps, " "), "no TypeScript project") {
		t.Errorf("lens = %+v", l)
	}
}

// Go and TypeScript files of one root go to different servers.
func TestExploreUsesTheServerOfTheFilesLanguage(t *testing.T) {
	repo := tsRepoWithCommit(t)
	writeFile(t, filepath.Join(repo, "b.go"), "package b\n")

	symbols := func(name string) map[string]any {
		r := map[string]any{"start": map[string]int{"line": 0, "character": 0}, "end": map[string]int{"line": 0, "character": 1}}

		return map[string]any{"results": map[string]any{"textDocument/documentSymbol": []any{map[string]any{"name": name, "kind": 12, "range": r, "selectionRange": r}}}}
	}

	in := start(t, fmt.Sprintf("[explore.bin]\nnpx = %q\ngo = %q\n", fakeServer(t, symbols("fromTS")), fakeServer(t, symbols("fromGo"))))
	out := exploreOK(t, in, request(repo, "",
		api.Lens{ID: "ts", Kind: api.KindOutline, Query: "q", At: &api.Pos{Path: "def.ts", Line: 1}},
		api.Lens{ID: "go", Kind: api.KindOutline, Query: "q", At: &api.Pos{Path: "b.go", Line: 1}}))

	for i, want := range []string{"fromTS", "fromGo"} {
		if l := out.Lenses[i]; len(l.Evidence) != 1 || l.Evidence[0].Symbol != want {
			t.Errorf("lens %d = %+v, want %s", i, l, want)
		}
	}

	var status api.Status

	in.get(t, "/v1/status", nil, &status)

	if len(status.LSP) != 2 || status.LSP[0].Language != "go" || status.LSP[1].Language != "typescript" {
		t.Errorf("instances = %+v", status.LSP)
	}
}

func TestStatusJSONHasAnEmptyInstanceListNotNull(t *testing.T) {
	in := start(t, "")

	var raw map[string]json.RawMessage
	if code := in.get(t, "/v1/status", nil, &raw); code != http.StatusOK {
		t.Fatalf("status %d", code)
	}

	if string(raw["lsp"]) != "[]" {
		t.Errorf("lsp = %s, want []", raw["lsp"])
	}
}
