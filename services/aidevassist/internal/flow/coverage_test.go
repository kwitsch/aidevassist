package flow

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestParseReport(t *testing.T) {
	cases := []struct {
		name, text, kind string // no kind: malformed
		want             map[string][]span
	}{
		{"lcov", "TN:\nSF:a.ts\nFN:1,f\nDA:1,2\nDA:3,0,checksum\nend_of_record\nSF:b.ts\r\nend_of_record\r\n", "lcov",
			map[string][]span{"a.ts": {{1, 1, true}, {3, 3, false}}, "b.ts": {}}},
		{"lcov, two records of a file", "SF:a\nDA:1,0\nend_of_record\nSF:a\nDA:1,1\nend_of_record\n", "lcov",
			map[string][]span{"a": {{1, 1, false}, {1, 1, true}}}},
		{"lcov, counts beyond an integer", "SF:a\nDA:1,18446744073709551615\nDA:2,-18446744073709551615\nDA:3,-1\nend_of_record\n", "lcov",
			map[string][]span{"a": {{1, 1, true}, {2, 2, false}, {3, 3, false}}}},
		{"go", "\nmode: set\nm/a.go:3.10,5.2 2 1\nm/a.go:7.1,7.9 1 0\nm/a.go:8.1,9.1 0 0\nm/b.go:1.1,2.1 0 0\n", "go",
			map[string][]span{"m/a.go": {{3, 5, true}, {7, 7, false}}, "m/b.go": {}}},
		{"go without blocks", "mode: atomic\n", "go", map[string][]span{}},
		{"empty", "\n", "", nil},
		{"another format", "<coverage/>\n", "", nil},
		{"lcov without an end", "SF:a\nDA:1,1\n", "", nil},
		{"lcov record in a record", "SF:a\nSF:b\nend_of_record\n", "", nil},
		{"lcov line outside a record", "DA:1,1\nSF:a\nend_of_record\n", "", nil},
		{"lcov bad line", "SF:a\nDA:x,1\nend_of_record\n", "", nil},
		{"lcov bad count", "SF:a\nDA:1\nend_of_record\n", "", nil},
		{"lcov count not a number", "SF:a\nDA:1,x\nend_of_record\n", "", nil},
		{"lcov without a name", "SF:\nend_of_record\n", "", nil},
		{"go bad line", "mode: set\nnonsense\n", "", nil},
		{"go reversed block", "mode: set\na.go:5.1,3.1 1 1\n", "", nil},
		{"go number too large", "mode: set\na.go:1.1,99999999999999999999.1 1 1\n", "", nil},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			kind, got, err := parseReport(c.text)
			if (err != nil) != (c.kind == "") {
				t.Fatalf("kind = %q, err = %v", kind, err)
			}

			if err == nil && (kind != c.kind || !reflect.DeepEqual(got, c.want)) {
				t.Errorf("kind = %q, spans = %v, want %q, %v", kind, got, c.kind, c.want)
			}
		})
	}
}

func TestReadCoverage(t *testing.T) {
	cases := []struct {
		name, report, text string
		files              []string // further files of the checkout
		changed            map[string][]int
		want               []FileCoverage
		unreported         []string
	}{
		{
			"lcov, lines inside and outside of the report", "lcov.info", "SF:a.ts\nDA:1,1\nDA:2,1\nDA:3,0\nDA:9,0\nend_of_record\n", nil,
			map[string][]int{"a.ts": {2, 3, 4}, "b.ts": {1}},
			[]FileCoverage{{"a.ts", 2, 1, 50}},
			[]string{"b.ts"},
		},
		{
			"file without changed code", "lcov.info", "SF:a.ts\nDA:9,0\nend_of_record\n", nil,
			map[string][]int{"a.ts": {1}},
			[]FileCoverage{{"a.ts", 0, 0, 100}},
			[]string{},
		},
		{
			"percent is rounded down", "lcov.info", "SF:a.ts\nDA:1,1\nDA:2,1\nDA:3,0\nend_of_record\n", nil,
			map[string][]int{"a.ts": {1, 2, 3}},
			[]FileCoverage{{"a.ts", 3, 2, 66}},
			[]string{},
		},
		{
			"a line ran in one record", "lcov.info", "SF:a.ts\nDA:1,1\nend_of_record\nSF:a.ts\nDA:1,0\nend_of_record\n", nil,
			map[string][]int{"a.ts": {1}},
			[]FileCoverage{{"a.ts", 1, 1, 100}},
			[]string{},
		},
		{
			"lcov of a package, nearest directory wins", "pkg/coverage/lcov.info", "SF:src/a.ts\nDA:1,1\nend_of_record\n", []string{"src/a.ts", "pkg/src/a.ts"},
			map[string][]int{"pkg/src/a.ts": {1}, "src/a.ts": {1}},
			[]FileCoverage{{"pkg/src/a.ts", 1, 1, 100}},
			[]string{"src/a.ts"},
		},
		{
			"lcov with absolute names", "lcov.info", "SF:{root}/src/a.ts\nDA:1,1\nend_of_record\nSF:/elsewhere/b.ts\nDA:1,1\nend_of_record\nSF:../b.ts\nend_of_record\n", []string{"src/a.ts"},
			map[string][]int{"src/a.ts": {1}, "b.ts": {1}},
			[]FileCoverage{{"src/a.ts", 1, 1, 100}},
			[]string{"b.ts"},
		},
		{
			"go, nested modules", "cover.out",
			"mode: set\nexample.com/m/a.go:1.1,3.2 1 1\nexample.com/m/a.go:3.2,5.1 1 0\nexample.com/n/p/b.go:1.1,2.2 1 0\n", nil,
			map[string][]int{"a.go": {2, 3, 4, 9}, "sub/p/b.go": {2}, "doc.md": {1}},
			[]FileCoverage{{"a.go", 3, 2, 66}, {"sub/p/b.go", 1, 0, 0}},
			[]string{"doc.md"},
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			writeFile(t, root, "go.mod", "// a comment\nmodule example.com/m // the module\n\ngo 1.26\n")
			writeFile(t, root, "sub/go.mod", "module \"example.com/n\"\n")
			writeFile(t, root, c.report, strings.ReplaceAll(c.text, "{root}", root))

			changed := map[string]bool{}

			for name := range c.changed {
				changed[name] = true

				writeFile(t, root, name, "x\n")
			}

			for _, name := range c.files {
				writeFile(t, root, name, "x\n")
			}

			got := readCoverage(root, c.report, nil, sortedKeys(changed), c.changed)
			if got.Report == "none" || !reflect.DeepEqual(got.Files, c.want) || !reflect.DeepEqual(got.Unreported, c.unreported) {
				t.Errorf("coverage = %+v, want %v and %v", got, c.want, c.unreported)
			}
		})
	}
}

func TestReadCoverageWithoutAReport(t *testing.T) {
	const report = "SF:a\nDA:1,0\nend_of_record\n"

	root := t.TempDir()
	outside := t.TempDir()
	writeFile(t, outside, "lcov.info", report)
	writeFile(t, root, "old", report)
	writeFile(t, root, "bad", "nonsense\n")
	writeFile(t, root, "dir/x", "")

	if err := os.Symlink(filepath.Join(outside, "lcov.info"), filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}

	large, err := os.Create(filepath.Join(root, "large"))
	if err != nil {
		t.Fatal(err)
	}

	if err := large.Truncate(maxReportBytes + 1); err != nil {
		t.Fatal(err)
	}

	large.Close()

	if statReport(root, "missing") != nil {
		t.Error("a missing report has no file info")
	}

	for name, want := range map[string]string{
		"": "no coverage_report", "missing": "no such file", "old": "did not write", "bad": "neither", "dir": "not a regular file", "link": "escapes", "large": "larger than 64 MiB",
	} {
		got := readCoverage(root, name, statReport(root, name), []string{"a"}, map[string][]int{"a": {1}})
		if name == "bad" || name == "large" {
			got = readCoverage(root, name, nil, []string{"a"}, map[string][]int{"a": {1}})
		}

		if got.Report != "none" || !strings.Contains(got.Note, want) || got.Files == nil || len(got.Files) != 0 || got.Unreported == nil || len(got.Unreported) != 0 {
			t.Errorf("%q: coverage = %+v, want a note with %q", name, got, want)
		}
	}

	before := statReport(root, "old")
	writeFile(t, root, "old", "SF:a\nDA:1,1\nDA:2,1\nend_of_record\n")

	if got := readCoverage(root, "old", before, nil, nil); got.Report != "lcov" {
		t.Errorf("a rewritten report: coverage = %+v", got)
	}
}

func TestLowCoverage(t *testing.T) {
	c := &CoverageResult{Files: []FileCoverage{{"at", 5, 4, 80}, {"below", 12, 7, 58}, {"none", 0, 0, 100}, {"zero", 1, 0, 0}}}

	want := []Failure{
		{Check: "coverage", File: "below", Detail: "58 % of 12 changed lines ran, 80 % are needed"},
		{Check: "coverage", File: "zero", Detail: "0 % of 1 changed lines ran, 80 % are needed"},
	}

	if got := lowCoverage(c, 80); !reflect.DeepEqual(got, want) {
		t.Errorf("failures = %+v, want %+v", got, want)
	}

	if got := lowCoverage(c, 0); len(got) != 0 {
		t.Errorf("min_percent 0: failures = %+v", got)
	}
}
