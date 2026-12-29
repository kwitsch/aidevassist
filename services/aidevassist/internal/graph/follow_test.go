package graph

import (
	"context"
	"slices"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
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
