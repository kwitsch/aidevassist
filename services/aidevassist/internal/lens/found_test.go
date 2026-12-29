package lens

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/cbm"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/search"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/shell"
)

// step is one answer of a backend. With end the time of the lens is over when it comes.
type step struct {
	hits []string // "<symbol> <path>", in line 1
	err  error
	end  bool
}

// script answers every kind of request with the next step and ends the context of the lens.
type script struct {
	root   string
	cancel context.CancelFunc
	traces []step
	finds  []step
	server step // of the language server; an error is that of its start, which blocks until the end
	judged step
}

func next(steps *[]step) step {
	if len(*steps) == 0 {
		return step{err: errors.New("asked once too often")}
	}

	s := (*steps)[0]
	*steps = (*steps)[1:]

	return s
}

func (s *script) over(ctx context.Context, at step) error {
	if !at.end {
		return at.err
	}

	s.cancel()
	<-ctx.Done()

	if at.err != nil {
		return ctx.Err()
	}

	return nil
}

func (s *script) Trace(ctx context.Context, _ string, _ cbm.Request) (cbm.Result, error) {
	at := next(&s.traces)

	var res cbm.Result

	for _, hit := range at.hits {
		name, path, _ := strings.Cut(hit, " ")
		res.Hits = append(res.Hits, cbm.Hit{Name: name, Path: abs(s.root, path), Line: 1, Hop: 1})
	}

	res.Total = len(res.Hits)

	return res, s.over(ctx, at)
}

func (s *script) Search(ctx context.Context, _ search.Query) (search.Result, error) {
	at := next(&s.finds)

	var res search.Result

	for _, hit := range at.hits {
		_, path, _ := strings.Cut(hit, " ")
		res.Hits = append(res.Hits, search.Hit{Path: path, Line: 1})
	}

	res.Total = len(res.Hits)

	return res, s.over(ctx, at)
}

func (s *script) Acquire(ctx context.Context, _ lsp.Language, _ string, _ shell.Exclude) (Server, func(), bool, error) {
	if s.server.err != nil {
		return nil, nil, false, s.over(ctx, s.server)
	}

	return scriptServer{&fakeLanguage{}, s}, func() {}, true, nil
}

func (s *script) Score(ctx context.Context, _, _ string, items []string) ([]float64, int, error) {
	return slices.Repeat([]float64{0.9}, len(items)), 0, s.over(ctx, s.judged)
}

type scriptServer struct {
	*fakeLanguage

	*script
}

func (s scriptServer) Incoming(ctx context.Context, _ lsp.Position) ([]lsp.Call, error) {
	var calls []lsp.Call

	for _, hit := range s.server.hits {
		name, path, _ := strings.Cut(hit, " ")
		calls = append(calls, lsp.Call{Name: name, Path: abs(s.root, path)})
	}

	return calls, s.over(ctx, s.server)
}

// What a lens had found, and knew to be open, when its time was over stays in its answer, with a gap that names what
// is missing. An answer of a backend whose classes were not all known in time goes as a whole.
func TestWhatWasFoundInTimeStays(t *testing.T) {
	names := []string{"One", "Two", "Three"}

	source := func(body string) string {
		out := []string{"package a\n"}
		for _, name := range names {
			out = append(out, fmt.Sprintf("func %s() {\n%s}\n", name, body))
		}

		return strings.Join(out, "\n")
	}

	root := diffRepo(t, map[string]string{"a.go": source(""), "m.go": "package a\n", "m_test.go": "package a\n"}, map[string]string{"a.go": source("\tx()\n")})

	const (
		noServer = "language server unavailable: spawn failed; symbols taken from declaration lines"
		secret   = "1 results in C3 files were dropped (pattern secrets)"
		ended    = "context canceled"
	)

	impact := api.Lens{Kind: api.KindImpact, Base: "base"}
	callers := api.Lens{Kind: api.KindCallers, Query: "q", Symbol: "One", Depth: 2, At: &api.Pos{Path: "a.go", Line: 3}}
	found := step{hits: []string{"m m.go", "hidden secrets/s.go"}}
	unknown := step{err: cbm.ErrNotFound}
	stops := step{err: errors.New("stopped"), end: true}
	failing := step{err: errors.New("spawn failed")}

	for name, c := range map[string]struct {
		script script
		lens   api.Lens
		status api.LensStatus
		places string
		gaps   []string
	}{
		// These are the answers of the release before the check of the classes had a limit.
		"the server of a cross-check does not start": {script{traces: []step{found}, server: stops}, callers,
			api.LensResolved, "m.go", []string{"language server cross-check failed: language server unavailable: " + ended, secret}},
		"a trace is stopped": {script{traces: []step{found, stops}, server: failing}, impact,
			api.LensPartial, "m.go", []string{noServer, secret, "code graph unavailable: " + ended, "2 changed symbols were not traced"}},
		"a search is stopped": {script{traces: []step{found, unknown, unknown}, finds: []step{{hits: []string{"Two n.go"}}, stops}, server: failing}, impact,
			api.LensPartial, "m.go n.go", []string{noServer, "1 changed symbol is not in the code graph and was not searched: " + ended, "1 changed symbol is not in the code graph; showing text matches", secret}},
		"the first search is stopped": {script{traces: []step{found, unknown, unknown}, finds: []step{stops}, server: failing}, impact,
			api.LensPartial, "m.go", []string{noServer, "2 changed symbols are not in the code graph and were not searched: " + ended, secret}},
		// The time ends with an answer: its classes are not known, so that answer goes and nothing else.
		"the calls of a cross-check come too late": {script{traces: []step{found}, server: step{hits: []string{"late late.go", "hidden secrets/t.go"}, end: true}}, callers,
			api.LensResolved, "m.go", []string{"language server cross-check failed: " + ended, secret}},
		"a trace comes too late": {script{traces: []step{found, {hits: []string{"late late.go", "hidden secrets/t.go"}, end: true}}, server: failing}, impact,
			api.LensPartial, "m.go", []string{noServer, secret, "code graph unavailable: " + ended, "2 changed symbols were not traced"}},
		"a search comes too late": {script{traces: []step{found, unknown, unknown}, finds: []step{{hits: []string{"Two n.go"}}, {hits: []string{"Three late.go"}, end: true}}, server: failing}, impact,
			api.LensPartial, "m.go n.go", []string{noServer, "1 changed symbol is not in the code graph and was not searched: " + ended, "1 changed symbol is not in the code graph; showing text matches", secret}},
		"the companions come too late": {script{finds: []step{{hits: []string{"One m.go"}}}, judged: stops}, api.Lens{Kind: api.KindText, Query: "One"},
			api.LensResolved, "m.go", []string{"not filtered: " + ended, "not all companions are shown: " + ended}},
	} {
		ctx, cancel := context.WithCancel(context.Background())

		s := c.script
		s.root, s.cancel = root, cancel

		env := diffEnv(&s, &s, &s)
		env.Judge = &s

		p := diffParams(root)
		p.Classes, p.Task = classParams(root).Classes, "the task"
		c.lens.ID = "l"

		got, _ := env.Run(ctx, p, c.lens)

		var places []string
		for _, ev := range got.Evidence {
			places = append(places, ev.Path)
		}

		if got.Status != c.status || strings.Join(places, " ") != c.places || !slices.Equal(got.Gaps, c.gaps) {
			t.Errorf("%s:\n got %s, %q, gaps %q\nwant %s, %q, gaps %q", name, got.Status, places, got.Gaps, c.status, c.places, c.gaps)
		}

		if leaks(t, got, "late") || leaks(t, got, "hidden") || leaks(t, got, "secrets/") {
			t.Errorf("%s: %+v names a place whose class was not known, or a C3 one", name, got)
		}

		cancel()
	}
}
