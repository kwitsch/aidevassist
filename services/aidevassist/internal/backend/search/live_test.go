package search

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/gittest"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/nofollow"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/proc"
)

// liveRG returns the ripgrep binary to compare with.
func liveRG(t *testing.T) string {
	t.Helper()

	bin := os.Getenv("AIDEVASSIST_LIVE_RG")
	if bin == "" {
		t.Skip("AIDEVASSIST_LIVE_RG names no ripgrep binary")
	}

	return bin
}

// rgHits asks ripgrep with the flags that the daemon used before this package.
func rgHits(t *testing.T, bin string, q Query) []Hit {
	t.Helper()

	args := []string{"--json", "--no-config", "--sort", "path", "--smart-case", "--max-filesize", "2M", "--fixed-strings"}
	if q.Word {
		args = append(args, "--word-regexp")
	}

	for _, g := range q.Globs {
		args = append(args, "--glob", g)
	}

	cmd := exec.Command(bin, append(args, "--regexp", q.Pattern, "--", ".")...)
	cmd.Dir, cmd.Env = q.Root, proc.Env("LC_ALL=C")

	out, err := cmd.Output()

	// 1 says that nothing matched.
	if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.ExitCode() != 1 {
		t.Fatalf("%q, globs %q: %v: %s", q.Pattern, q.Globs, err, exit.Stderr)
	} else if err != nil && !ok {
		t.Fatal(err)
	}

	var hits []Hit

	for dec := json.NewDecoder(bytes.NewReader(out)); dec.More(); {
		var event struct {
			Type string `json:"type"`
			Data struct {
				Path struct {
					Text string `json:"text"`
				} `json:"path"`
				LineNumber int `json:"line_number"`
			} `json:"data"`
		}

		if err := dec.Decode(&event); err != nil {
			t.Fatal(err)
		}

		if event.Type == "match" && event.Data.Path.Text != "" {
			hits = append(hits, Hit{Path: filepath.Clean(event.Data.Path.Text), Line: event.Data.LineNumber})
		}
	}

	return hits
}

// agree compares the hits of both sides without those that leaveOut names.
func agree(t *testing.T, bin string, q Query, leaveOut func(Hit) bool) {
	t.Helper()

	q.Limit = maxScan

	res, err := s.Search(context.Background(), q)
	if err != nil {
		t.Fatalf("%q, globs %q: %v", q.Pattern, q.Globs, err)
	}

	ours, theirs := res.Hits, rgHits(t, bin, q)

	if res.Total == maxScan {
		end := ours[len(ours)-1]
		theirs = slices.DeleteFunc(theirs, func(h Hit) bool {
			order := comparePaths(h.Path, end.Path)

			return order > 0 || order == 0 && h.Line > end.Line
		})
	}

	ours, theirs = slices.DeleteFunc(ours, leaveOut), slices.DeleteFunc(theirs, leaveOut)
	if slices.Equal(ours, theirs) {
		return
	}

	first := 0
	for first < min(len(ours), len(theirs)) && ours[first] == theirs[first] {
		first++
	}

	t.Errorf("%q, word %v, globs %q: %d hits, ripgrep %d; from the first difference on: %v, ripgrep %v",
		q.Pattern, q.Word, q.Globs, len(ours), len(theirs), ours[first:min(first+3, len(ours))], theirs[first:min(first+3, len(theirs))])
}

// evenly picks at most n elements of list in equal steps.
func evenly(list []string, n int) []string {
	if len(list) <= n {
		return list
	}

	out := make([]string, n)
	for i := range out {
		out[i] = list[i*len(list)/n]
	}

	return out
}

// livePatterns draws 200 patterns from the texts: identifiers, lower-case words, punctuation and letters
// outside ASCII. The same texts give the same patterns.
func livePatterns(t *testing.T, texts []string) []string {
	t.Helper()

	var all, identifiers []string

	for i, kind := range []string{
		`[A-Za-z_][A-Za-z0-9_]{3,}`, `\b[a-z]{2,8}\b`, `\w?[^\w\s]{1,3}\w`, `[\w ]{0,6}[^\x00-\x7f]+\w{0,6}`,
	} {
		re, seen := regexp.MustCompile(kind), map[string]bool{}

		for _, text := range texts {
			for _, match := range re.FindAllString(text, -1) {
				seen[match] = true
			}
		}

		var unique []string
		for match := range seen {
			unique = append(unique, match)
		}

		slices.Sort(unique)

		if i == 0 {
			identifiers = unique
		}

		all = append(all, evenly(unique, 50)...)
	}

	// Kinds with fewer than 50 patterns are filled up with identifiers.
	for _, pattern := range identifiers {
		if len(all) == 200 {
			break
		}

		if !slices.Contains(all, pattern) {
			all = append(all, pattern)
		}
	}

	if len(all) != 200 {
		t.Fatalf("%d patterns, want 200", len(all))
	}

	return all
}

// repositoryTexts returns the root of this repository and the texts of its tracked files.
func repositoryTexts(t *testing.T) (root string, texts []string) {
	t.Helper()

	root = gittest.Run(t, ".", "rev-parse", "--show-toplevel")

	for name := range strings.SplitSeq(gittest.Run(t, root, "ls-files", "-z"), "\x00") {
		raw, err := os.ReadFile(filepath.Join(root, name))
		if err == nil && len(raw) <= nofollow.MaxSize && utf8.Valid(raw) && !bytes.Contains(raw, []byte{0}) {
			texts = append(texts, string(raw))
		}
	}

	return root, texts
}

func hiddenPath(rel string) bool { return strings.HasPrefix(rel, ".") || strings.Contains(rel, "/.") }

func TestAgreesWithRipgrepOnThisRepository(t *testing.T) {
	bin := liveRG(t)
	root, texts := repositoryTexts(t)

	gittest.Isolate(t)

	ignored := map[string]bool{}

	for _, kind := range []string{"--cached", "--others"} {
		for name := range strings.SplitSeq(gittest.Run(t, root, "ls-files", "-z", "--ignored", kind, "--exclude-standard"), "\x00") {
			ignored[name] = true
		}
	}

	globs := [][]string{
		{"*.go"}, {"!*.md"}, {"services/**"}, {"*.{ts,go}", "!**/*_test.go"}, {"docs/*"}, {"/install/**", "*.yml"},
		{"**/test/**"}, {"[a-m]*.go"}, {"!docs", "docs/explore.md"}, {"*.md", "!/docs/**"},
	}

	for i, pattern := range livePatterns(t, texts) {
		for _, word := range []bool{false, true} {
			agree(t, bin, Query{Root: root, Pattern: pattern, Word: word}, func(h Hit) bool { return ignored[h.Path] })
			agree(t, bin, Query{Root: root, Pattern: pattern, Word: word, Globs: globs[i%len(globs)]},
				func(h Hit) bool { return ignored[h.Path] || hiddenPath(h.Path) })
		}
	}
}

// synthetic builds a repository with every special case. Files outside differs behave as in ripgrep.
func synthetic(t *testing.T, texts []string) string {
	t.Helper()
	gittest.Isolate(t)

	outer, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	put(t, outer, ".ignore", "above.txt\n")

	root := filepath.Join(outer, "root")
	gittest.Run(t, outer, "init", "-q", "-b", "main", root)

	// Lines of this repository, so that the patterns drawn from it have hits, and hard ones for case and words.
	lines := evenly(strings.Split(strings.Join(texts, "\n"), "\n"), 3000)
	hard := "K k \u212a\nS s \u017f\nß \u1e9e ss SS\nı i I İ\nÄ ä Äpfel\nfoo\xff bar\n\xfffoo\nneedle-z -z\na$foo $foo\nfoo( foo(x\naaa aa\nfoo\u0301 foo\u203fx\nneedle\n"

	for i, name := range []string{
		"a/x.txt", "a/deep/er/y.go", "a-b/x.txt", "a.go", "crlf.txt", "é.txt", "m.txt", "with space.txt", "z/1.txt", "z-1.txt",
		"nest/keep.txt", "nest/three.tmp", "nest/sub/keep.go", "nest/inner/b.txt", "nest/inner/c.ig", "loose/keep.txt",
		// Ignored or hidden, with names that no positive glob of the comparison matches:
		".hidden.ig", ".dir/x.ig", "rule.skip", "both.skip2", "nest/a.ig", "nest/tail ", "nest/one.tmp", "nest/top.tmp", "nest/d/x.tmp", "loose/a.ig",
	} {
		text := strings.Join(lines[i*100:(i+1)*100], "\n") + "\n" + hard
		if name == "crlf.txt" {
			text = strings.ReplaceAll(text, "\n", "\r\n")
		}

		put(t, root, name, text)
	}

	put(t, root, "limit.txt", "needle\n"+strings.Repeat("x", nofollow.MaxSize-7))
	put(t, root, "large.txt", "needle\n"+strings.Repeat("x", nofollow.MaxSize-6))
	put(t, root, "binary.txt", "\x00needle\n")
	link(t, "a/x.txt", filepath.Join(root, "link.txt"))
	link(t, "a", filepath.Join(root, "dirlink"))

	put(t, root, ".ignore", "# comment\n*.skip\n!*.skip2\n")
	put(t, root, ".rgignore", "*.skip2\n")
	put(t, root, "nest/.gitignore", "# comment\n*.ig   \ntail\\ \n!\n{one,two}.tmp\n/top.tmp\nd/\n")
	put(t, root, "loose/.gitignore", "*.ig\n")
	put(t, root, "nest/inner/.gitignore", "nothing\n")

	put(t, root, "differs/.gitignore", "*.log\n!.shown.txt\nback.txt\n")
	put(t, root, "differs/.ignore", "gen.go\n!back.txt\n")

	for _, name := range []string{
		"tracked.log", "local.log", ".shown.txt", "back.txt", "gen.go", ".hid/w.yml", "above.txt", "é.go", "nested/a.txt", ".wt/a.txt", "a.js",
	} {
		put(t, root, "differs/"+name, "needle\n")
	}

	put(t, root, "differs/late.txt", "needle\n"+strings.Repeat("filler\n", 200_000)+"\x00")
	put(t, root, "differs/utf16.txt", "\xff\xfen\x00e\x00e\x00d\x00l\x00e\x00\n\x00")

	for _, dir := range []string{"nest/inner", "nest", "loose", "differs/nested", "differs/.wt"} {
		gittest.Run(t, root, "init", "-q", filepath.Join(root, dir))
		gittest.CommitAll(t, filepath.Join(root, dir), "nested")
	}

	// loose stays unknown to the parent.
	gittest.Run(t, root, "add", "-f", "differs/tracked.log")
	gittest.Run(t, root, "add", "-A", "--", ".", ":(exclude)loose")
	gittest.Run(t, root, "commit", "-q", "-m", "init")

	put(t, root, "differs/nested/.git/info/exclude", "excluded.txt\n")
	put(t, root, "differs/nested/excluded.txt", "needle\n")

	return root
}

func TestAgreesWithRipgrepOnASyntheticRepository(t *testing.T) {
	bin := liveRG(t)
	_, texts := repositoryTexts(t)
	root := synthetic(t, texts)

	patterns := slices.Concat(livePatterns(t, texts), []string{
		"k", "s", "ß", "ss", "ı", "i", "ä", "Ä", "foo", "-z", "$foo", "foo(", "aa", "needle", "Needle",
	})
	globs := [][]string{
		{"*.txt"}, {"!*.txt"}, {"a/**"}, {"{a,a-b}/*"}, {"!a"}, {"nest/*.txt"}, {"[a-m]*.txt"}, {"**/*.go"}, {"#none", "!"}, {"*.txt  "},
	}

	for i, pattern := range patterns {
		for _, word := range []bool{false, true} {
			for _, set := range [][]string{nil, globs[i%len(globs)]} {
				agree(t, bin, Query{Root: root, Pattern: pattern, Word: word, Globs: set}, func(h Hit) bool { return strings.HasPrefix(h.Path, "differs/") })
			}
		}
	}
}

// Every difference that the spec names, on both sides. One that is not in this table is a defect or belongs
// into docs/specs/text-search.md.
func TestNamedDifferencesFromRipgrep(t *testing.T) {
	bin := liveRG(t)
	_, texts := repositoryTexts(t)
	root := synthetic(t, texts)

	for _, c := range []struct {
		name, file   string
		globs        []string
		ours, theirs bool
	}{
		{"tracked although ignored", "differs/tracked.log", nil, true, false},
		{"ignored, named by a scope", "differs/local.log", []string{"*.log"}, false, true},
		{"below a hidden directory", "differs/.hid/w.yml", []string{"differs/.hid/**"}, true, false},
		{"named in .ignore and by a scope", "differs/gen.go", []string{"**/gen.go"}, false, true},
		{"a late NUL byte", "differs/late.txt", nil, false, true},
		{"UTF-16", "differs/utf16.txt", nil, false, true},
		{"hidden, re-included by .gitignore", "differs/.shown.txt", nil, false, true},
		{"ignored by git, re-included by .ignore", "differs/back.txt", nil, false, true},
		{"an .ignore above the root", "differs/above.txt", nil, true, false},
		{"info/exclude of a nested repository", "differs/nested/excluded.txt", nil, true, false},
		{"a hidden nested repository", "differs/.wt/a.txt", []string{"**"}, false, true},
		{"an empty alternative", "differs/a.js", []string{"differs/*.js{,x}"}, true, false},
		{"? and a character outside ASCII", "differs/é.go", []string{"differs/?.go"}, true, false},
	} {
		q := Query{Root: root, Pattern: "needle", Globs: c.globs, Limit: maxScan}
		holds := func(hits []Hit) bool {
			return slices.ContainsFunc(hits, func(h Hit) bool { return h.Path == c.file })
		}

		res, err := s.Search(context.Background(), q)
		if err != nil {
			t.Fatal(err)
		}

		if got := holds(res.Hits); got != c.ours {
			t.Errorf("%s: found %v, want %v", c.name, got, c.ours)
		}

		if got := holds(rgHits(t, bin, q)); got != c.theirs {
			t.Errorf("%s: ripgrep found %v, want %v", c.name, got, c.theirs)
		}
	}

	// A scope reaches .git in ripgrep.
	q := Query{Root: root, Pattern: "repositoryformatversion", Globs: []string{"**"}, Limit: maxScan}
	if res, err := s.Search(context.Background(), q); err != nil || res.Total != 0 || len(rgHits(t, bin, q)) == 0 {
		t.Errorf(".git/config: %s, %v", fmt.Sprint(res.Hits), err)
	}
}
