package cbm

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fake is a scripted Caller: handlers by tool name, calls recorded.
type fake struct {
	mu       sync.Mutex
	handlers map[string]func(args map[string]any) (any, error)
	calls    []string
}

func (f *fake) Call(_ context.Context, tool string, args map[string]any) (json.RawMessage, error) {
	f.mu.Lock()
	f.calls = append(f.calls, tool)
	h := f.handlers[tool]
	f.mu.Unlock()

	if h == nil {
		return nil, errors.New("unexpected tool " + tool)
	}

	v, err := h(args)
	if err != nil {
		return nil, err
	}

	return json.Marshal(v)
}

func (f *fake) count(tool string) int {
	f.mu.Lock()
	defer f.mu.Unlock()

	n := 0

	for _, c := range f.calls {
		if c == tool {
			n++
		}
	}

	return n
}

type stamper struct {
	mu sync.Mutex
	s  Stamp
}

func (s *stamper) Stamp(context.Context, string) (Stamp, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.s, nil
}

func (s *stamper) set(st Stamp) { s.mu.Lock(); s.s = st; s.mu.Unlock() }

const root = "/w/proj"

var proj = ProjectName(root)

var indexedAt = time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)

func readyStatus(at time.Time) func(map[string]any) (any, error) {
	return func(map[string]any) (any, error) {
		return map[string]any{"project": proj, "status": "ready", "indexed_at": at.Format(time.RFC3339)}, nil
	}
}

func trace(rows ...[]any) func(map[string]any) (any, error) {
	return func(a map[string]any) (any, error) {
		key := "callers"
		if a["direction"] == "outbound" {
			key = "callees"
		}

		return map[string]any{key: map[string]any{
			"cols":   []string{"name", "hop"},
			"groups": []any{map[string]any{"qn_prefix": proj + ".internal.lens.Env", "rows": rows}},
		}}, nil
	}
}

func snippet(a map[string]any) (any, error) {
	qn, _ := a["qualified_name"].(string)
	name := qn[strings.LastIndex(qn, ".")+1:]
	line := map[string]int{"runLanguage": 100, "Run": 50}[name]
	if line == 0 {
		line = 7
	}

	return map[string]any{"qualified_name": qn, "file_path": root + "/internal/lens/" + name + ".go", "start_line": line, "original_end_line": line + 9}, nil
}

func newService(f *fake, st *stamper) *Service {
	return &Service{
		Open:      func(context.Context, string) (Caller, func(), error) { return f, func() {}, nil },
		Stamper:   st,
		Reindex:   true,
		MaxTokens: 1500,
	}
}

func baseFake() *fake {
	return &fake{handlers: map[string]func(map[string]any) (any, error){
		"index_status":     readyStatus(indexedAt),
		"trace_path":       trace([]any{"runLanguage", 1}, []any{"Run", 2}),
		"get_code_snippet": snippet,
		"index_repository": func(map[string]any) (any, error) { return map[string]any{"project": proj}, nil },
	}}
}

func TestProjectNameFollowsCBMRule(t *testing.T) {
	if got, want := ProjectName("/home/u/repos/a.b/svc"), "home-u-repos-a.b-svc"; got != want {
		t.Fatalf("ProjectName = %q, want %q", got, want)
	}
}

func TestTraceInboundReturnsHitsWithHopAndLocation(t *testing.T) {
	f, st := baseFake(), &stamper{s: Stamp{Key: "k1", Newest: indexedAt.Add(-time.Hour)}}

	res, err := newService(f, st).Trace(context.Background(), root, Request{Name: "Resolve", Dir: Inbound, Depth: 2, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}

	want := []Hit{
		{Name: "runLanguage", Path: root + "/internal/lens/runLanguage.go", Line: 100, EndLine: 109, Hop: 1},
		{Name: "Run", Path: root + "/internal/lens/Run.go", Line: 50, EndLine: 59, Hop: 2},
	}
	if len(res.Hits) != 2 || res.Hits[0] != want[0] || res.Hits[1] != want[1] {
		t.Fatalf("hits = %+v, want %+v", res.Hits, want)
	}

	if len(res.Gaps) != 0 || res.Total != 2 {
		t.Fatalf("gaps = %v total = %d", res.Gaps, res.Total)
	}

	if f.count("index_repository") != 0 {
		t.Fatal("a fresh index must not be rebuilt")
	}
}

func TestTraceOutboundUsesCalleesAndPassesBudget(t *testing.T) {
	f, st := baseFake(), &stamper{s: Stamp{Key: "k1", Newest: indexedAt.Add(-time.Hour)}}

	var got map[string]any

	f.handlers["trace_path"] = func(a map[string]any) (any, error) {
		got = a
		return trace([]any{"Run", 1})(a)
	}

	res, err := newService(f, st).Trace(context.Background(), root, Request{Name: "x", Dir: Outbound, Depth: 3, Limit: 5})
	if err != nil || len(res.Hits) != 1 {
		t.Fatalf("res = %+v, err = %v", res, err)
	}

	if got["direction"] != "outbound" || got["depth"] != 3 || got["max_output_tokens"] != 1500 || got["format"] != "json" || got["project"] != proj {
		t.Fatalf("trace_path args = %v", got)
	}
}

func TestStaleIndexIsRebuiltWhenAllowed(t *testing.T) {
	f, st := baseFake(), &stamper{s: Stamp{Key: "k2", Newest: indexedAt.Add(time.Minute)}}

	res, err := newService(f, st).Trace(context.Background(), root, Request{Name: "x", Dir: Inbound, Depth: 1, Limit: 5})
	if err != nil {
		t.Fatal(err)
	}

	if f.count("index_repository") != 1 {
		t.Fatalf("index_repository calls = %d, want 1", f.count("index_repository"))
	}

	if len(res.Gaps) != 0 {
		t.Fatalf("gaps = %v", res.Gaps)
	}
}

func TestStaleIndexWithoutReindexIsReportedAsGap(t *testing.T) {
	f, st := baseFake(), &stamper{s: Stamp{Key: "k2", Newest: indexedAt.Add(time.Minute)}}
	svc := newService(f, st)
	svc.Reindex = false

	res, err := svc.Trace(context.Background(), root, Request{Name: "x", Dir: Inbound, Depth: 1, Limit: 5})
	if err != nil {
		t.Fatal(err)
	}

	if f.count("index_repository") != 0 {
		t.Fatal("reindex is off")
	}

	if len(res.Gaps) != 1 || !strings.Contains(res.Gaps[0], "stale") {
		t.Fatalf("gaps = %v, want one stale note", res.Gaps)
	}

	if len(res.Hits) == 0 {
		t.Fatal("a stale answer is still returned")
	}
}

func TestMissingProjectIsIndexedOnFirstUse(t *testing.T) {
	f, st := baseFake(), &stamper{s: Stamp{Key: "k", Newest: indexedAt}}
	indexed := false

	f.handlers["index_status"] = func(map[string]any) (any, error) {
		if indexed {
			return readyStatus(indexedAt.Add(time.Hour))(nil)
		}

		return map[string]any{"error": "project not found or not indexed"}, nil
	}
	f.handlers["index_repository"] = func(a map[string]any) (any, error) {
		indexed = true

		if a["repo_path"] != root {
			t.Errorf("repo_path = %v", a["repo_path"])
		}

		return map[string]any{"project": proj}, nil
	}

	if _, err := newService(f, st).Trace(context.Background(), root, Request{Name: "x", Dir: Inbound, Depth: 1, Limit: 5}); err != nil {
		t.Fatal(err)
	}

	if f.count("index_repository") != 1 {
		t.Fatal("first use must index")
	}
}

func TestMissingProjectWithoutReindexIsNotIndexedError(t *testing.T) {
	f, st := baseFake(), &stamper{s: Stamp{Key: "k"}}
	f.handlers["index_status"] = func(map[string]any) (any, error) {
		return map[string]any{"error": "project not found or not indexed"}, nil
	}

	svc := newService(f, st)
	svc.Reindex = false

	if _, err := svc.Trace(context.Background(), root, Request{Name: "x", Dir: Inbound, Depth: 1, Limit: 5}); !errors.Is(err, ErrNotIndexed) {
		t.Fatalf("err = %v, want ErrNotIndexed", err)
	}
}

func TestUnknownFunctionIsErrNotFound(t *testing.T) {
	f, st := baseFake(), &stamper{s: Stamp{Key: "k", Newest: indexedAt.Add(-time.Hour)}}
	f.handlers["trace_path"] = func(map[string]any) (any, error) {
		return map[string]any{"error": "function not found"}, nil
	}

	if _, err := newService(f, st).Trace(context.Background(), root, Request{Name: "zzz", Dir: Inbound, Depth: 1, Limit: 5}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func ambiguous(qns ...string) func(map[string]any) (any, error) {
	return func(a map[string]any) (any, error) {
		name, _ := a["function_name"].(string)
		if strings.HasPrefix(name, proj+".") {
			return trace([]any{"caller-of-" + strings.ReplaceAll(name[len(proj)+1:], ".", "_"), 1})(a)
		}

		var sug []any

		for _, q := range qns {
			pkg, _, _ := strings.Cut(q, ".")
			sug = append(sug, map[string]any{"qualified_name": proj + "." + q, "file_path": "internal/" + pkg + ".go"})
		}

		return map[string]any{"status": "ambiguous", "suggestions": sug}, nil
	}
}

func TestAmbiguousNameIsNarrowedByAnchorPath(t *testing.T) {
	f, st := baseFake(), &stamper{s: Stamp{Key: "k", Newest: indexedAt.Add(-time.Hour)}}
	f.handlers["trace_path"] = ambiguous("a.Resolve", "b.Resolve")
	f.handlers["get_code_snippet"] = func(_ map[string]any) (any, error) {
		return map[string]any{"file_path": root + "/x.go", "start_line": 1, "original_end_line": 1}, nil
	}

	res, err := newService(f, st).Trace(context.Background(), root, Request{Name: "Resolve", Path: "internal/b.go", Dir: Inbound, Depth: 1, Limit: 5})
	if err != nil {
		t.Fatal(err)
	}

	if len(res.Hits) != 1 || res.Hits[0].Name != "caller-of-b_Resolve" || len(res.Gaps) != 0 {
		t.Fatalf("res = %+v", res)
	}

	if f.count("trace_path") != 2 {
		t.Fatalf("trace_path calls = %d, want probe + one trace", f.count("trace_path"))
	}
}

func TestAmbiguousNameWithoutAnchorMergesAtMostThreeAndSaysSo(t *testing.T) {
	f, st := baseFake(), &stamper{s: Stamp{Key: "k", Newest: indexedAt.Add(-time.Hour)}}
	f.handlers["trace_path"] = ambiguous("a.Resolve", "b.Resolve", "c.Resolve", "d.Resolve")
	f.handlers["get_code_snippet"] = func(_ map[string]any) (any, error) {
		return map[string]any{"file_path": root + "/x.go", "start_line": 1, "original_end_line": 1}, nil
	}

	res, err := newService(f, st).Trace(context.Background(), root, Request{Name: "Resolve", Dir: Inbound, Depth: 1, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}

	if len(res.Hits) != 3 {
		t.Fatalf("hits = %d, want 3 (one per merged candidate)", len(res.Hits))
	}

	if len(res.Gaps) != 1 || !strings.Contains(res.Gaps[0], "4") {
		t.Fatalf("gaps = %v, want a note naming the 4 candidates", res.Gaps)
	}
}

func TestLimitCapsHitsAndSnippetLookups(t *testing.T) {
	f, st := baseFake(), &stamper{s: Stamp{Key: "k", Newest: indexedAt.Add(-time.Hour)}}
	f.handlers["trace_path"] = trace([]any{"a", 1}, []any{"b", 1}, []any{"c", 2})

	res, err := newService(f, st).Trace(context.Background(), root, Request{Name: "x", Dir: Inbound, Depth: 2, Limit: 2})
	if err != nil {
		t.Fatal(err)
	}

	if len(res.Hits) != 2 || res.Total != 3 || !res.Truncated {
		t.Fatalf("hits = %d total = %d truncated = %v", len(res.Hits), res.Total, res.Truncated)
	}

	if f.count("get_code_snippet") != 2 {
		t.Fatalf("snippet lookups = %d, want 2", f.count("get_code_snippet"))
	}
}

func wantLookups(t *testing.T, svc *Service, hits, misses int64) {
	t.Helper()

	if h, m := svc.CacheLookups(); h != hits || m != misses {
		t.Errorf("lookups = %d hits, %d misses; want %d and %d", h, m, hits, misses)
	}
}

func TestAnswersAreCachedPerStampAndDropWhenItChanges(t *testing.T) {
	f, st := baseFake(), &stamper{s: Stamp{Key: "k1", Newest: indexedAt.Add(-time.Hour)}}
	svc := newService(f, st)
	req := Request{Name: "x", Dir: Inbound, Depth: 2, Limit: 5}

	for i, want := range []bool{false, true, true} {
		res, err := svc.Trace(context.Background(), root, req)
		if err != nil {
			t.Fatal(err)
		}

		if res.Cached != want {
			t.Errorf("question %d: Cached = %v, want %v", i, res.Cached, want)
		}
	}

	if f.count("trace_path") != 1 || f.count("index_status") != 1 {
		t.Fatalf("trace_path = %d, index_status = %d; want 1 each", f.count("trace_path"), f.count("index_status"))
	}

	wantLookups(t, svc, 2, 1)

	st.set(Stamp{Key: "k2", Newest: indexedAt.Add(-time.Hour)})

	res, err := svc.Trace(context.Background(), root, req)
	if err != nil {
		t.Fatal(err)
	}

	if res.Cached || f.count("trace_path") != 2 {
		t.Fatalf("after the stamp changed: Cached = %v, trace_path = %d; want false and 2", res.Cached, f.count("trace_path"))
	}

	wantLookups(t, svc, 2, 2)
}

type brokenStamper struct{}

func (brokenStamper) Stamp(context.Context, string) (Stamp, error) {
	return Stamp{}, errors.New("no git state")
}

// A question that fails saved nothing: it is a miss, wherever it failed.
func TestFailedQuestionsCountAsMisses(t *testing.T) {
	noBinary := func(context.Context, string) (Caller, func(), error) { return nil, nil, errors.New("no binary") }

	for name, svc := range map[string]*Service{
		"open":  {Open: noBinary, Stamper: &stamper{}},
		"stamp": {Open: noBinary, Stamper: brokenStamper{}},
	} {
		t.Run(name, func(t *testing.T) {
			res, err := svc.Trace(context.Background(), root, Request{Name: "x", Dir: Inbound})
			if err == nil || res.Cached {
				t.Fatalf("res = %+v, err = %v; want an error and no cached answer", res, err)
			}

			wantLookups(t, svc, 0, 1)
		})
	}
}

func TestCacheIsBounded(t *testing.T) {
	f, st := baseFake(), &stamper{s: Stamp{Key: "k", Newest: indexedAt.Add(-time.Hour)}}
	svc := newService(f, st)
	svc.MaxCache = 2

	for _, n := range []string{"a", "b", "c"} {
		if _, err := svc.Trace(context.Background(), root, Request{Name: n, Dir: Inbound, Depth: 1, Limit: 5}); err != nil {
			t.Fatal(err)
		}
	}

	if got := svc.CacheSize(); got > 2 {
		t.Fatalf("cache size = %d, want <= 2", got)
	}
}

func TestCallerErrorIsReturned(t *testing.T) {
	f, st := baseFake(), &stamper{s: Stamp{Key: "k"}}
	f.handlers["index_status"] = func(map[string]any) (any, error) { return nil, errors.New("boom") }

	if _, err := newService(f, st).Trace(context.Background(), root, Request{Name: "x", Dir: Inbound, Depth: 1, Limit: 5}); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v", err)
	}
}

func TestOpenErrorIsReturned(t *testing.T) {
	svc := &Service{Open: func(context.Context, string) (Caller, func(), error) { return nil, nil, errors.New("no binary") }, Stamper: &stamper{}}

	if _, err := svc.Trace(context.Background(), root, Request{Name: "x", Dir: Inbound}); err == nil || !strings.Contains(err.Error(), "no binary") {
		t.Fatalf("err = %v", err)
	}
}

// Prepare indexes a project that is not indexed yet, once, without any trace.
func TestPrepareIndexesAMissingProjectOnce(t *testing.T) {
	f, st := baseFake(), &stamper{s: Stamp{Key: "k", Newest: indexedAt}}
	indexed := false

	f.handlers["index_status"] = func(map[string]any) (any, error) {
		if indexed {
			return readyStatus(indexedAt.Add(time.Hour))(nil)
		}

		return map[string]any{"error": "project not found or not indexed"}, nil
	}
	f.handlers["index_repository"] = func(map[string]any) (any, error) {
		indexed = true

		return map[string]any{"project": proj}, nil
	}

	svc := newService(f, st)

	for range 2 {
		if gap, err := svc.Prepare(context.Background(), root); err != nil || gap != "" {
			t.Fatalf("gap %q err %v", gap, err)
		}
	}

	if f.count("index_repository") != 1 || f.count("index_status") != 1 || f.count("trace_path") != 0 {
		t.Fatalf("calls = %v", f.calls)
	}
}

func TestPrepareLeavesAFreshIndexAlone(t *testing.T) {
	f, st := baseFake(), &stamper{s: Stamp{Key: "k", Newest: indexedAt.Add(-time.Minute)}}

	if gap, err := newService(f, st).Prepare(context.Background(), root); err != nil || gap != "" {
		t.Fatalf("gap %q err %v", gap, err)
	}

	if f.count("index_repository") != 0 {
		t.Fatal("a fresh index must not be rebuilt")
	}
}

func TestPrepareRebuildsAStaleIndexAndReportsWhenReindexIsOff(t *testing.T) {
	f, st := baseFake(), &stamper{s: Stamp{Key: "k2", Newest: indexedAt.Add(time.Minute)}}

	if _, err := newService(f, st).Prepare(context.Background(), root); err != nil || f.count("index_repository") != 1 {
		t.Fatalf("err %v calls %v", err, f.calls)
	}

	f2 := baseFake()
	off := newService(f2, st)
	off.Reindex = false

	gap, err := off.Prepare(context.Background(), root)
	if err != nil || !strings.Contains(gap, "stale") || f2.count("index_repository") != 0 {
		t.Fatalf("gap %q err %v calls %v", gap, err, f2.calls)
	}

	f2.handlers["index_status"] = func(map[string]any) (any, error) {
		return map[string]any{"error": "project not found or not indexed"}, nil
	}

	off2 := newService(f2, &stamper{s: Stamp{Key: "other"}})
	off2.Reindex = false

	if _, err := off2.Prepare(context.Background(), root); !errors.Is(err, ErrNotIndexed) {
		t.Fatalf("err = %v, want ErrNotIndexed", err)
	}
}

func TestPrepareReportsOpenErrors(t *testing.T) {
	svc := &Service{Open: func(context.Context, string) (Caller, func(), error) { return nil, nil, errors.New("no binary") }, Stamper: &stamper{}}
	if _, err := svc.Prepare(context.Background(), root); err == nil || !strings.Contains(err.Error(), "no binary") {
		t.Fatalf("err = %v", err)
	}
}

func TestStrictFileTraceRefusesSymbolsOfOtherFiles(t *testing.T) {
	f, st := baseFake(), &stamper{s: Stamp{Key: "k1", Newest: indexedAt.Add(-time.Hour)}}
	svc := newService(f, st)
	req := Request{Name: "Run", Path: "a.go", Dir: Inbound, Depth: 1, Limit: 5, StrictFile: true}

	if _, err := svc.Trace(context.Background(), root, req); !errors.Is(err, ErrNotFound) {
		t.Errorf("unambiguous match in another file: %v, want ErrNotFound", err)
	}

	req.Path = "internal/lens/Run.go"
	if res, err := svc.Trace(context.Background(), root, req); err != nil || len(res.Hits) != 2 {
		t.Errorf("match in the file: %+v, %v", res, err)
	}

	f.handlers["trace_path"] = func(map[string]any) (any, error) {
		return map[string]any{"status": "ambiguous", "suggestions": []any{map[string]any{"qualified_name": "p.b.Run", "file_path": "b.go"}}}, nil
	}

	req.Path = "a.go"
	if _, err := svc.Trace(context.Background(), root, req); !errors.Is(err, ErrNotFound) {
		t.Errorf("ambiguous elsewhere: %v, want ErrNotFound", err)
	}
}

func TestStrictFileTraceTellsNamesApartByCase(t *testing.T) {
	f, st := baseFake(), &stamper{s: Stamp{Key: "k1", Newest: indexedAt.Add(-time.Hour)}}
	f.handlers["get_code_snippet"] = func(a map[string]any) (any, error) {
		if a["qualified_name"] != "Run" {
			return snippet(a)
		}

		return map[string]any{"status": "ambiguous", "suggestions": []any{
			map[string]any{"name": "Run", "qualified_name": "p.a.Run", "file_path": "a.go"},
			map[string]any{"name": "run", "qualified_name": "p.b.run", "file_path": "b.go"},
		}}, nil
	}

	svc := newService(f, st)
	req := Request{Name: "Run", Path: "a.go", Dir: Inbound, Depth: 1, Limit: 5, StrictFile: true}

	if res, err := svc.Trace(context.Background(), root, req); err != nil || len(res.Hits) != 2 {
		t.Errorf("exact name in the file: %+v, %v", res, err)
	}

	req.Path = "b.go"
	if _, err := svc.Trace(context.Background(), root, req); !errors.Is(err, ErrNotFound) {
		t.Errorf("exact name in another file: %v, want ErrNotFound", err)
	}
}

func TestContainerNarrowsTheCandidates(t *testing.T) {
	f, st := baseFake(), &stamper{s: Stamp{Key: "k1", Newest: indexedAt.Add(-time.Hour)}}

	var traced []string

	f.handlers["trace_path"] = func(a map[string]any) (any, error) {
		name, _ := a["function_name"].(string)
		if name != "Str" {
			traced = append(traced, name)

			return trace([]any{"Run", 1})(a)
		}

		var all []any
		for _, c := range []string{"A", "B", "C", "D"} {
			all = append(all, map[string]any{"qualified_name": "p.a." + c + ".Str", "file_path": "a.go"})
		}

		return map[string]any{"status": "ambiguous", "suggestions": all}, nil
	}

	svc := newService(f, st)
	req := Request{Name: "Str", Container: "D", Path: "a.go", Dir: Inbound, Depth: 1, Limit: 5, StrictFile: true}

	res, err := svc.Trace(context.Background(), root, req)
	if err != nil || len(res.Gaps) != 0 || !slices.Equal(traced, []string{"p.a.D.Str"}) {
		t.Errorf("traced %v, gaps %v, %v", traced, res.Gaps, err)
	}

	traced, req.Container = nil, ""

	res, err = svc.Trace(context.Background(), root, req)
	if err != nil || len(traced) != maxCandidates || len(res.Gaps) != 1 {
		t.Errorf("traced %v, gaps %v, %v", traced, res.Gaps, err)
	}
}

// A lookup that failed is no symbol without a location: the answer would be cut short and kept.
func TestTraceFailsAndKeepsNothingWhenALocationLookupFails(t *testing.T) {
	f, st := baseFake(), &stamper{s: Stamp{Key: "k", Newest: indexedAt.Add(-time.Hour)}}
	broken := true

	f.handlers["get_code_snippet"] = func(a map[string]any) (any, error) {
		if broken && strings.HasSuffix(a["qualified_name"].(string), ".Run") {
			return nil, context.DeadlineExceeded
		}

		return snippet(a)
	}

	svc := newService(f, st)
	req := Request{Name: "x", Dir: Inbound, Depth: 2, Limit: 5}

	if res, err := svc.Trace(context.Background(), root, req); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("res = %+v, err = %v; want the error of the lookup", res, err)
	}

	broken = false

	res, err := svc.Trace(context.Background(), root, req)
	if err != nil || res.Cached || len(res.Hits) != 2 || len(res.Gaps) != 0 {
		t.Fatalf("res = %+v, err = %v; want the whole answer, not a kept short one", res, err)
	}
}

// CBM 0.13 answers an unknown symbol of get_code_snippet as plain text, which the transports hand on
// as an error.
func TestSymbolsWithoutALocationAreDroppedWithAGap(t *testing.T) {
	for name, miss := range map[string]func() (any, error){
		"payload":    func() (any, error) { return map[string]any{"error": "symbol not found. Use search_graph first"}, nil },
		"plain text": func() (any, error) { return nil, toolError("symbol not found. Use search_graph first") },
		"no file":    func() (any, error) { return map[string]any{"status": "ambiguous"}, nil },
	} {
		t.Run(name, func(t *testing.T) {
			f, st := baseFake(), &stamper{s: Stamp{Key: "k", Newest: indexedAt.Add(-time.Hour)}}
			f.handlers["get_code_snippet"] = func(a map[string]any) (any, error) {
				if strings.HasSuffix(a["qualified_name"].(string), ".Run") {
					return miss()
				}

				return snippet(a)
			}

			res, err := newService(f, st).Trace(context.Background(), root, Request{Name: "x", Dir: Inbound, Depth: 2, Limit: 5})
			if err != nil || len(res.Hits) != 1 || len(res.Gaps) != 1 || !strings.Contains(res.Gaps[0], "1 graph symbols without a source location") {
				t.Fatalf("res = %+v, err = %v; want one hit and a gap for the other", res, err)
			}
		})
	}
}

// Only the texts CBM uses for an unknown symbol mean ErrNotFound.
func TestOtherNotFoundTextsAreToolFailures(t *testing.T) {
	for text, want := range map[string]bool{
		"function not found":                      true,
		"symbol not found. Use search_graph":      true,
		"tool not found":                          false,
		"store file not found":                    false,
		"project not found or not indexed":        false,
		"exit status 1: unknown tool: trace_path": false,
	} {
		f, st := baseFake(), &stamper{s: Stamp{Key: "k", Newest: indexedAt.Add(-time.Hour)}}
		f.handlers["trace_path"] = func(map[string]any) (any, error) { return map[string]any{"error": text}, nil }

		_, err := newService(f, st).Trace(context.Background(), root, Request{Name: "zzz", Dir: Inbound, Depth: 1, Limit: 5})
		if err == nil || errors.Is(err, ErrNotFound) != want {
			t.Errorf("%q: err = %v, ErrNotFound wanted: %v", text, err, want)
		}
	}
}

// A branch switch to an older tip, a stash or a checkout of a file changes the tree and leaves every
// time older than the index.
func TestIndexIsRebuiltWhenTheTreeChangesBehindItsTimes(t *testing.T) {
	f, st := baseFake(), &stamper{s: Stamp{Key: "k1", Newest: indexedAt.Add(-time.Hour)}}
	svc := newService(f, st)
	req := Request{Name: "x", Dir: Inbound, Depth: 1, Limit: 5}

	trace := func(wantIndexed int) {
		t.Helper()

		if _, err := svc.Trace(context.Background(), root, req); err != nil {
			t.Fatal(err)
		}

		if got := f.count("index_repository"); got != wantIndexed {
			t.Fatalf("index_repository calls = %d, want %d", got, wantIndexed)
		}
	}

	trace(0) // no record of this process: the times decide

	st.set(Stamp{Key: "k2", Newest: indexedAt.Add(-2 * time.Hour)})
	trace(1)
	trace(1)

	// An index that was rebuilt from outside since is judged by its time again.
	f.handlers["index_status"] = readyStatus(time.Now().Add(time.Hour))

	st.set(Stamp{Key: "k3", Newest: indexedAt.Add(-time.Hour)})
	trace(1)
}

func TestTreeChangeBehindTheTimesIsAGapWithoutReindex(t *testing.T) {
	f, st := baseFake(), &stamper{s: Stamp{Key: "k1", Newest: indexedAt.Add(-time.Hour)}}
	svc := newService(f, st)
	svc.Reindex = false

	for _, key := range []string{"k1", "k2", "k2"} {
		st.set(Stamp{Key: key, Newest: indexedAt.Add(-time.Hour)})

		gap, err := svc.Prepare(context.Background(), root)
		if err != nil || (gap != "") != (key == "k2") {
			t.Errorf("%s: gap %q, err %v; want a gap for k2 only", key, gap, err)
		}
	}
}

// With reindexing off the user rebuilds the index; neither the gap nor an answer from the stale index
// may outlive that.
func TestStaleGapEndsWhenTheIndexIsRebuiltFromOutside(t *testing.T) {
	f, st := baseFake(), &stamper{s: Stamp{Key: "k", Newest: indexedAt.Add(time.Minute)}}
	svc := newService(f, st)
	svc.Reindex = false
	req := Request{Name: "x", Dir: Inbound, Depth: 1, Limit: 5}

	for range 2 {
		res, err := svc.Trace(context.Background(), root, req)
		if err != nil || res.Cached || len(res.Gaps) != 1 {
			t.Fatalf("stale index: res = %+v, err = %v; want an uncached answer with the gap", res, err)
		}
	}

	f.handlers["index_status"] = readyStatus(indexedAt.Add(time.Hour))

	res, err := svc.Trace(context.Background(), root, req)
	if err != nil || res.Cached || len(res.Gaps) != 0 {
		t.Fatalf("rebuilt index: res = %+v, err = %v; want a new answer without a gap", res, err)
	}

	if gap, err := svc.Prepare(context.Background(), root); err != nil || gap != "" {
		t.Fatalf("rebuilt index: gap %q, err %v", gap, err)
	}
}

// A call must not wait for another call's reindex longer than its own context allows.
func TestWaitingForAnotherCallsReindexEndsWithTheContext(t *testing.T) {
	f, st := baseFake(), &stamper{s: Stamp{Key: "k", Newest: indexedAt.Add(time.Minute)}}
	started, finish := make(chan struct{}), make(chan struct{})

	f.handlers["index_repository"] = func(map[string]any) (any, error) {
		close(started)
		<-finish

		return map[string]any{"project": proj}, nil
	}

	svc := newService(f, st)
	first := make(chan error, 1)

	go func() {
		_, err := svc.Prepare(context.Background(), root)
		first <- err
	}()

	<-started

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	second := make(chan error, 1)

	go func() {
		_, err := svc.Prepare(ctx, root)
		second <- err
	}()

	select {
	case err := <-second:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("err = %v, want the deadline of the waiting call", err)
		}
	case <-time.After(2 * time.Second):
		t.Error("the call waited for the other call's reindex beyond its context")
	}

	close(finish)

	if err := <-first; err != nil {
		t.Errorf("the reindexing call: %v", err)
	}

	// The lock is free again.
	if _, err := svc.Prepare(context.Background(), root); err != nil {
		t.Errorf("after the reindex: %v", err)
	}
}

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
		"a name that is known at once":        {one, "Resolve", 1, true},
		"the same, whole":                     {one, "", 1, false},
		"the first of several candidates":     {several, proj + ".a.Resolve", 2, true},
		"the last of several candidates":      {several, proj + ".b.Resolve", 2, true},
		"several, all whole":                  {several, "", 2, false},
		"only the list of candidates was cut": {several, "Resolve", 2, false},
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

// A cut answer keeps the whole number beside its rows, so Total is at least that number.
func TestTheTotalOfAnAnswerThatCBMCut(t *testing.T) {
	// with adds to the answer about a name the fields that are given for it.
	with := func(answer func(map[string]any) (any, error), fields map[string]map[string]any) func(map[string]any) (any, error) {
		return func(a map[string]any) (any, error) {
			v, err := answer(a)

			name, _ := a["function_name"].(string)
			if payload, ok := v.(map[string]any); ok {
				maps.Copy(payload, fields[name])
			}

			return v, err
		}
	}
	cut := func(field string, n int) map[string]any { return map[string]any{"truncated": true, field: n} }
	one, several := trace([]any{"runLanguage", 1}), ambiguous("a.Resolve", "b.Resolve")
	a, b := proj+".a.Resolve", proj+".b.Resolve"

	for name, c := range map[string]struct {
		dir    Direction
		answer func(map[string]any) (any, error)
		fields map[string]map[string]any
		total  int
	}{
		"callers":                          {Inbound, one, map[string]map[string]any{"Resolve": cut("callers_total", 30)}, 30},
		"callees":                          {Outbound, one, map[string]map[string]any{"Resolve": cut("callees_total", 30)}, 30},
		"callers without the number":       {Inbound, one, map[string]map[string]any{"Resolve": {"truncated": true}}, 1},
		"callees without the number":       {Outbound, one, map[string]map[string]any{"Resolve": {"truncated": true}}, 1},
		"the number of the other side":     {Inbound, one, map[string]map[string]any{"Resolve": cut("callees_total", 30)}, 1},
		"the number of the other side too": {Outbound, one, map[string]map[string]any{"Resolve": cut("callers_total", 30)}, 1},
		"a whole answer":                   {Inbound, one, map[string]map[string]any{"Resolve": {"callers_total": 30}}, 1},
		"the largest of several":           {Inbound, several, map[string]map[string]any{a: cut("callers_total", 12), b: cut("callers_total", 30)}, 30},
		"only the cut one of several":      {Inbound, several, map[string]map[string]any{a: cut("callers_total", 12), b: {"callers_total": 30}}, 12},
		"less than the rows that came":     {Inbound, several, map[string]map[string]any{a: cut("callers_total", 1)}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			f, st := baseFake(), &stamper{s: Stamp{Key: "k", Newest: indexedAt.Add(-time.Hour)}}
			f.handlers["trace_path"] = with(c.answer, c.fields)

			svc := newService(f, st)

			// The second answer comes from the cache.
			for range 2 {
				res, err := svc.Trace(context.Background(), root, Request{Name: "Resolve", Dir: c.dir, Depth: 1, Limit: 10})
				if err != nil || res.Total != c.total {
					t.Errorf("res = %+v, %v; want a total of %d", res, err, c.total)
				}
			}
		})
	}
}
