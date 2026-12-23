package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/cbm"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/cbm/cbmtest"
)

func cbmScript(repo string) map[string]any {
	proj := cbm.ProjectName(repo)

	return map[string]any{
		// Indexed in the future: never stale.
		"index_status": map[string]any{"project": proj, "status": "ready", "indexed_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)},
		"trace_path": map[string]any{"callers": map[string]any{
			"cols":   []string{"name", "hop"},
			"groups": []any{map[string]any{"qn_prefix": proj + ".pkg", "rows": [][]any{{"caller", 1}, {"top", 2}}}},
		}},
		"get_code_snippet:" + proj + ".pkg.caller": map[string]any{"file_path": repo + "/def.ts", "start_line": 1, "original_end_line": 4},
		"get_code_snippet:" + proj + ".pkg.top":    map[string]any{"file_path": repo + "/def.ts", "start_line": 9, "original_end_line": 9},
	}
}

var impactLens = api.Lens{ID: "i", Kind: api.KindImpact, Query: "who calls run", Symbol: "run"}

func cbmConfig(bin, mode string) string {
	return fmt.Sprintf("[explore.bin]\ncbm = %q\n[explore.cbm]\nmode = %q\n", bin, mode)
}

func logLines(t *testing.T, path string) []map[string]any {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	var out []map[string]any

	for _, l := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(l), &m) == nil {
			out = append(out, m)
		}
	}

	return out
}

func TestExploreImpactThroughCBMInBothModes(t *testing.T) {
	for _, mode := range []string{"mcp", "cli"} {
		t.Run(mode, func(t *testing.T) {
			repo := tsRepoWithCommit(t)
			bin, logPath := cbmtest.Binary(t, cbmScript(repo))
			in := start(t, cbmConfig(bin, mode))

			out := exploreOK(t, in, request(repo, "", impactLens))
			l := out.Lenses[0]

			if l.Status != api.LensResolved || len(l.Evidence) != 2 || l.Evidence[0].Via != "cbm" || l.Evidence[0].Symbol != "caller" || l.Evidence[0].Path != "def.ts" || l.Evidence[1].Hop != 2 || strings.Join(l.Backends, ",") != "cbm" {
				t.Fatalf("lens = %+v", l)
			}

			calls := logLines(t, logPath)
			if len(calls) == 0 || calls[0]["mode"] != mode {
				t.Fatalf("calls = %v, want the %s transport", calls, mode)
			}

			// A second call is answered from the cache: no new trace.
			traces := 0

			for _, c := range calls {
				if c["tool"] == "trace_path" {
					traces++
				}
			}

			exploreOK(t, in, request(repo, "", impactLens))

			again := 0

			for _, c := range logLines(t, logPath) {
				if c["tool"] == "trace_path" {
					again++
				}
			}

			if again != traces {
				t.Errorf("trace_path calls %d -> %d on a repeated lens, want a cache hit", traces, again)
			}
		})
	}
}

func TestGraphCacheLookupsReachStatusAndJournal(t *testing.T) {
	repo := tsRepoWithCommit(t)
	bin, _ := cbmtest.Binary(t, cbmScript(repo))
	in := start(t, cbmConfig(bin, "cli"))

	for range 2 {
		exploreOK(t, in, request(repo, "", impactLens))
	}

	entries := logLines(t, in.logPath)
	if len(entries) != 2 {
		t.Fatalf("%d journal lines, want 2", len(entries))
	}

	// A counter of 0 is left out.
	if e := entries[0]; e["graphMisses"] != float64(1) || e["graphHits"] != nil {
		t.Errorf("first line = %v, want graphMisses 1 and no graphHits", e)
	}

	if e := entries[1]; e["graphHits"] != float64(1) || e["graphMisses"] != nil {
		t.Errorf("second line = %v, want graphHits 1 and no graphMisses", e)
	}

	var st api.Status
	in.get(t, "/v1/status", nil, &st)

	if st.CBMCacheHits != 1 || st.CBMCacheMisses != 1 {
		t.Errorf("status = %d hits, %d misses; want 1 and 1", st.CBMCacheHits, st.CBMCacheMisses)
	}
}

func TestMissingCBMBinaryIsAGapNotAFailure(t *testing.T) {
	repo := tsRepoWithCommit(t)
	in := start(t, cbmConfig("/nonexistent/cbm", "mcp"))

	out := exploreOK(t, in, request(repo, "", impactLens))

	if l := out.Lenses[0]; l.Status != api.LensError || !strings.Contains(strings.Join(l.Gaps, " "), "code graph unavailable") {
		t.Errorf("lens = %+v", l)
	}
}

func TestStatusListsCBMFrontendsAndDaemonStaysWhileOneLives(t *testing.T) {
	repo := tsRepoWithCommit(t)
	bin, logPath := cbmtest.Binary(t, cbmScript(repo))
	in := start(t, "[daemon]\nidle_exit_ms = 300\n"+cbmConfig(bin, "mcp"))

	exploreOK(t, in, request(repo, "", impactLens))

	var st api.Status
	in.get(t, "/v1/status", nil, &st)

	if len(st.CBM) != 1 || st.CBM[0].Root != repo || st.CBM[0].PID == 0 || st.CBM[0].LastUse == "" || st.CBMCache < 1 {
		t.Fatalf("status cbm = %+v cache = %d", st.CBM, st.CBMCache)
	}

	select {
	case err := <-in.done:
		t.Fatalf("the daemon exited (%v) while a CBM frontend was alive", err)
	case <-time.After(1200 * time.Millisecond):
	}

	pid := int(logLines(t, logPath)[0]["pid"].(float64))

	in.stop()

	select {
	case err := <-in.done:
		if err != nil {
			t.Errorf("Serve: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("daemon did not stop")
	}

	in.done <- nil // the cleanup of start reads it again

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && syscall.Kill(pid, 0) == nil {
		time.Sleep(20 * time.Millisecond)
	}

	if syscall.Kill(pid, 0) == nil {
		t.Errorf("CBM frontend %d outlived the daemon", pid)
	}
}

func TestCBMCliModeLeavesNoFrontend(t *testing.T) {
	repo := tsRepoWithCommit(t)
	bin, _ := cbmtest.Binary(t, cbmScript(repo))
	in := start(t, cbmConfig(bin, "cli"))

	exploreOK(t, in, request(repo, "", impactLens))

	var st api.Status
	in.get(t, "/v1/status", nil, &st)

	if len(st.CBM) != 0 {
		t.Errorf("cli mode listed frontends: %+v", st.CBM)
	}
}

var textLens = api.Lens{ID: "t", Kind: api.KindText, Query: "x"}

func countTool(t *testing.T, logPath, tool string) int {
	t.Helper()

	n := 0

	for _, c := range logLines(t, logPath) {
		if c["tool"] == tool {
			n++
		}
	}

	return n
}

// An explore call prepares the code graph index first, even when no lens needs the graph.
func TestExploreIndexesAStaleRepositoryAtStart(t *testing.T) {
	repo := tsRepoWithCommit(t)
	script := cbmScript(repo)
	script["index_status"] = map[string]any{"project": cbm.ProjectName(repo), "status": "ready", "indexed_at": "2000-01-01T00:00:00Z"}
	script["index_repository"] = map[string]any{"project": cbm.ProjectName(repo)}

	bin, logPath := cbmtest.Binary(t, script)
	in := start(t, cbmConfig(bin, "mcp"))

	out := exploreOK(t, in, request(repo, "", textLens))
	if !out.Index.Fresh || out.Index.Reason != "" {
		t.Errorf("index = %+v", out.Index)
	}

	if countTool(t, logPath, "index_repository") != 1 || countTool(t, logPath, "trace_path") != 0 {
		t.Fatalf("calls = %v", logLines(t, logPath))
	}

	exploreOK(t, in, request(repo, "", textLens))

	if countTool(t, logPath, "index_repository") != 1 {
		t.Error("an unchanged repository must not be indexed again")
	}
}

func TestExploreLeavesAFreshIndexAlone(t *testing.T) {
	repo := tsRepoWithCommit(t)
	bin, logPath := cbmtest.Binary(t, cbmScript(repo))
	in := start(t, cbmConfig(bin, "mcp"))

	if out := exploreOK(t, in, request(repo, "", textLens)); !out.Index.Fresh {
		t.Errorf("index = %+v", out.Index)
	}

	if countTool(t, logPath, "index_repository") != 0 {
		t.Error("a fresh index must not be rebuilt")
	}
}

func TestExploreReportsAnUnavailableGraphInTheIndexState(t *testing.T) {
	repo := tsRepoWithCommit(t)
	in := start(t, cbmConfig("/nonexistent/cbm", "mcp"))

	out := exploreOK(t, in, request(repo, "", textLens))
	if out.Index.Fresh || !strings.Contains(out.Index.Reason, "code graph") || out.Lenses[0].Status == api.LensError {
		t.Errorf("index = %+v lens = %+v", out.Index, out.Lenses[0])
	}
}

func TestExploreImpactOfADiffThroughCBM(t *testing.T) {
	repo := tsRepoWithCommit(t)
	script := cbmScript(repo)
	// The trace names no file: the snippet of the bare name says where the symbol lies.
	script["get_code_snippet:run"] = map[string]any{"file_path": filepath.Join(repo, "def.ts"), "start_line": 1}

	bin, logPath := cbmtest.Binary(t, script)
	in := start(t, cbmConfig(bin, "mcp"))

	writeFile(t, filepath.Join(repo, "def.ts"), "export function run() {\n  return 2;\n}\n")

	l := exploreOK(t, in, request(repo, "", api.Lens{ID: "d", Kind: api.KindImpact, Base: "HEAD"})).Lenses[0]

	// There is no language server in the tests: the name comes from the declaration line.
	if l.Status != api.LensPartial || len(l.Evidence) != 2 || l.Evidence[0].Symbol != "caller" || l.Evidence[0].Role != "impact" || l.Evidence[0].Note != "through run" || l.Evidence[1].Hop != 2 {
		t.Errorf("lens = %+v", l)
	}

	names := []string{}

	for _, c := range logLines(t, logPath) {
		if args, ok := c["args"].(map[string]any); ok && c["tool"] == "trace_path" {
			names = append(names, fmt.Sprint(args["function_name"]))
		}
	}

	if strings.Join(names, ",") != "run" {
		t.Errorf("traced %v, want run once", names)
	}
}
