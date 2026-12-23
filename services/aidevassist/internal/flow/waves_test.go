package flow

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestAssignWaves(t *testing.T) {
	task := func(id int, files, consumes, produces []string) Task {
		return Task{ID: id, Files: files, Consumes: consumes, Produces: produces}
	}
	names := func(s ...string) []string { return s }

	cases := []struct {
		name       string
		tasks      []Task
		waves      [][]int
		serialized []string // a part of the detail of every finding, in order
	}{
		{"no tasks", nil, [][]int{}, nil},
		{"independent", []Task{task(1, names("a"), nil, nil), task(2, names("b"), nil, nil)}, [][]int{{1, 2}}, nil},
		{"shared file", []Task{task(1, names("a", "b"), nil, nil), task(2, names("b"), nil, nil)}, [][]int{{1}, {2}}, nil},
		{"consume and produce", []Task{task(1, names("a"), nil, names("X")), task(2, names("b"), names("X"), nil)}, [][]int{{1}, {2}}, nil},
		{
			"no files", []Task{task(1, names("a"), nil, nil), task(2, names("b"), nil, nil), task(3, nil, nil, nil), task(4, names("c"), nil, nil)},
			[][]int{{1, 2, 4}, {3}},
			names("task 3 waits for all earlier tasks: it has no files"),
		},
		{
			"name nobody produces", []Task{task(1, names("a"), nil, nil), task(2, names("a"), nil, nil), task(3, names("b"), names("X"), nil)},
			[][]int{{1}, {2}, {3}},
			names(`task 3 waits for all earlier tasks: no earlier task produces "X"`),
		},
		{
			"name only a later task produces", []Task{task(1, names("a"), nil, nil), task(2, names("b"), names("X"), nil), task(3, names("c"), nil, names("X"))},
			[][]int{{1, 3}, {2}},
			names(`no earlier task produces "X"`),
		},
		{"own name does not count", []Task{task(1, names("a"), names("X"), names("X"))}, [][]int{{1}}, names(`task 1 waits`)},
		{
			"both reasons give one finding", []Task{task(1, nil, names("X", "Y"), nil)},
			[][]int{{1}},
			names(`it has no files; no earlier task produces "X", "Y"`),
		},
		{"line note", []Task{task(1, names("a.go (lines 1-20)"), nil, nil), task(2, names(" a.go"), nil, nil)}, [][]int{{1}, {2}}, nil},
		{
			"chain over three waves",
			[]Task{task(1, names("a"), nil, names("X")), task(2, names("b"), names("X"), names("Y")), task(3, names("c"), names("Y"), nil), task(4, names("b"), nil, nil), task(5, names("a"), nil, nil)},
			[][]int{{1}, {2, 5}, {3, 4}},
			nil,
		},
		{
			"the highest producer counts",
			[]Task{task(1, names("a"), nil, nil), task(2, names("a"), nil, names("X")), task(3, names("b"), nil, names("X")), task(4, names("c"), names("X"), nil)},
			[][]int{{1, 3}, {2}, {4}},
			nil,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			waves, findings := assignWaves(c.tasks, 7)

			if !reflect.DeepEqual(waves, c.waves) {
				t.Errorf("waves = %v, want %v", waves, c.waves)
			}

			for _, task := range c.tasks {
				if task.Wave < 1 || task.Wave > len(waves) || !slices.Contains(waves[task.Wave-1], task.ID) {
					t.Errorf("task %d has wave %d, waves are %v", task.ID, task.Wave, waves)
				}
			}

			if len(findings) != len(c.serialized) {
				t.Fatalf("findings = %+v, want %d", findings, len(c.serialized))
			}

			for i, f := range findings {
				if f.Severity != "minor" || f.Check != "serialized" || f.Line != 7 || !strings.Contains(f.Detail, c.serialized[i]) {
					t.Errorf("finding = %+v, want a minor one on line 7 with %q", f, c.serialized[i])
				}
			}
		})
	}
}

func TestNormalizeFile(t *testing.T) {
	cases := map[string]string{
		"a.go":                  "a.go",
		" a.go ":                "a.go",
		"a.go (lines 10-20)":    "a.go",
		"a.go(new) ":            "a.go",
		"a (b).go":              "a (b).go",
		"a.go (x) (lines 1-2)":  "a.go (x)",
		"dir (old)/a.go (test)": "dir (old)/a.go",
	}

	for in, want := range cases {
		if got := normalizeFile(in); got != want {
			t.Errorf("normalizeFile(%q) = %q, want %q", in, got, want)
		}
	}
}
