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

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/cbm"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/graph"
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

// A walk that failed or ended early is fast, so its time cannot show that the walk is fast enough.
func TestTheVerdictOfTheTimeTable(t *testing.T) {
	for name, c := range map[string]struct {
		walk       time.Duration
		incomplete []string
		want       string
	}{
		"faster":                    {1 * time.Millisecond, nil, "held"},
		"as fast":                   {2 * time.Millisecond, nil, "held"},
		"slower":                    {3 * time.Millisecond, nil, "missed"},
		"faster, not all complete":  {1 * time.Millisecond, []string{"f: failed"}, "not judged"},
		"as fast, not all complete": {2 * time.Millisecond, []string{"f: failed"}, "not judged"},
		"slower, not all complete":  {3 * time.Millisecond, []string{"f: failed"}, "missed"},
	} {
		theirs := []time.Duration{2 * time.Millisecond}
		times := [2][]time.Duration{ofWalk: {c.walk}, ofCBM: theirs}
		g := &group{q: questions[0], first: times, repeated: times, incomplete: c.incomplete}

		got := (&compared{lang: lsp.Go}).timeTable([]*group{g})
		if !strings.HasSuffix(got, fmt.Sprintf("| %d | %s |", len(c.incomplete), c.want)) {
			t.Errorf("%s: %s\nwant the verdict %q", name, got, c.want)
		}
	}
}
