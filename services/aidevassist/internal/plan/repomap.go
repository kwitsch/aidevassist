package plan

import (
	"io"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/dataclass"
)

const (
	maxNames   = 14
	maxSummary = 140
	// maxSource is how much of a file is read for its names.
	maxSource = 512 << 10
	// maxText is how much of a file the lexical ranking reads.
	maxText = 200_000
)

// File is one line of the repository map.
type File struct {
	Path string
	// Summary is the first sentence of the comment the file starts with.
	Summary string
	// Names are the top-level declarations.
	Names []string
	// Confidential is true for a file of class C2: a remote endpoint gets its path only.
	Confidential bool
	// text is the start of the file for the lexical ranking. It is never part of the map line and
	// reaches no endpoint; it is empty for a file the local planner cannot outline.
	text string
}

func (f File) String() string {
	parts := []string{f.Path}

	if f.Summary != "" {
		parts = append(parts, f.Summary)
	}

	if len(f.Names) > 0 {
		names := f.Names
		if len(names) > maxNames {
			names = append(slices.Clone(names[:maxNames]), "…")
		}

		parts = append(parts, strings.Join(names, " "))
	}

	return strings.Join(parts, " | ")
}

// row is the map line for an endpoint: of a confidential file a remote one gets the path only.
func (f File) row(remote bool) string {
	if remote && f.Confidential {
		return f.Path
	}

	return f.String()
}

// companion matches the tests, documents and manifests the map leaves out. Of these, explore adds
// only the test next to a file that a text search hits, in a plan with outlines only next to an
// outlined one; a lens has to ask for the others.
var companion = regexp.MustCompile(`(^|/)(AGENTS|CLAUDE|README|LICENSE)(\.md)?$|\.(md|markdown|txt|lock|sum|svg|png|ico|snap)$|_test\.go$|\.(test|spec)\.\w+$|\.bats$|(^|/)(test|tests|testdata|__tests__)/|(^|/)(package\.json|package-lock\.json|go\.mod|pnpm-lock\.yaml|pnpm-workspace\.yaml)$`)

// declarations find the top-level names of Go, TypeScript, JavaScript, Python, Rust and shell.
var declarations = regexp.MustCompile(`(?m)^(?:` +
	`func (?:\([^)]*\) )?(\w+)` +
	`|(?:export )?(?:default )?(?:declare )?(?:abstract )?(?:async )?(?:type|var|const|let|function\*?|class|interface|enum|def|struct|trait) (\w+)` +
	`|(?:pub(?:\([^)]*\))? )?(?:async )?(?:fn|struct|enum|trait) (\w+)` +
	`|(\w+)\(\) ?\{)`)

// comment matches one line of a leading comment in the common styles.
var comment = regexp.MustCompile(`^\s*(?://+!?|/?\*+|#|--|""")\s?(.*?)(?:\*/|""")?\s*$`)

var sentence = regexp.MustCompile(`^.*?[.:](\s|$)`)

// describe reads the map entry of every source file among files below root. A file that cannot be
// read, a symlink included, is listed by its path. A C3 file is neither read nor listed.
func describe(root *os.Root, files []string, rules dataclass.Rules) []File {
	var out []File

	for _, name := range files {
		class, _ := rules.Of(name)
		if class == dataclass.C3 || companion.MatchString(name) {
			continue
		}

		f := File{Path: name, Confidential: class == dataclass.C2}
		if source, ok := read(root, name); ok {
			f.Summary, f.Names = summary(source), names(source)

			if outlined(name) {
				f.text = source[:min(len(source), maxText)]
			}
		}

		out = append(out, f)
	}

	return out
}

func read(root *os.Root, name string) (string, bool) {
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}

	f, err := root.Open(name)
	if err != nil {
		return "", false
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, maxSource))
	if err != nil || strings.ContainsRune(string(data[:min(len(data), 1024)]), 0) {
		return "", false
	}

	return string(data), true
}

func names(source string) []string {
	var out []string

	for _, m := range declarations.FindAllStringSubmatch(source, -1) {
		for _, name := range m[1:] {
			if name != "" && !slices.Contains(out, name) {
				out = append(out, name)
			}
		}
	}

	return out
}

func summary(source string) string {
	var words []string

	for row := range strings.SplitSeq(source, "\n") {
		if len(words) == 0 && (strings.TrimSpace(row) == "" || strings.HasPrefix(row, "#!")) {
			continue
		}

		m := comment.FindStringSubmatch(row)
		if m == nil || (m[1] == "" && len(words) > 0) {
			break
		}

		if m[1] != "" {
			words = append(words, m[1])
		}
	}

	text := strings.TrimSpace(strings.Join(words, " "))
	if first := strings.TrimSpace(sentence.FindString(text)); first != "" {
		text = first
	}

	if len(text) > maxSummary {
		text = strings.ToValidUTF8(text[:maxSummary], "") + "…"
	}

	return text
}

// outlined reports whether an outline of the file can show anything: explore lists declarations of
// code and the structure of configuration files.
func outlined(name string) bool {
	switch path.Ext(name) {
	case ".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs", ".go", ".py", ".rs", ".sh", ".bash", ".yml", ".yaml", ".toml":
		return true
	}

	return false
}
