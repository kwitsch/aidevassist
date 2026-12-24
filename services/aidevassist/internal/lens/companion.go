package lens

import (
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/dataclass"
)

const (
	// maxCompanions bounds the companion evidence of one lens.
	maxCompanions = 6
	// maxCompanionSources is the number of evidence files that bring companions.
	maxCompanionSources = 8
	backendFS           = "fs"
)

var (
	manifestNames = []string{"package.json", "go.mod", "pyproject.toml", "Cargo.toml"}
	docNames      = []string{"CLAUDE.md", "AGENTS.md"}
)

// companions returns the files that usually change with the files of the evidence: the sibling
// test of a source file, then the manifest and the agent docs of the package that owns it. A
// change touches them as often as the hit itself, and a text search cannot find them by name.
// Existing evidence is not repeated; tests come before owners so that the cap keeps breadth.
// A companion in a C3 file is left out like every other result there.
func companions(p Params, evs []api.Evidence) []api.Evidence {
	root := p.Root

	have := map[string]bool{}
	sources := []string{}

	for _, ev := range evs {
		if !have[ev.Path] {
			have[ev.Path] = true

			if len(sources) < maxCompanionSources && filepath.IsLocal(ev.Path) {
				sources = append(sources, ev.Path)
			}
		}
	}

	var out []api.Evidence

	add := func(rel, note string) {
		if len(out) >= maxCompanions || have[rel] || !regularFile(root, rel) {
			return
		}

		if class, _ := p.resultClass(rel); class == dataclass.C3 {
			return
		}

		have[rel] = true
		out = append(out, api.Evidence{Path: rel, Role: "companion", Via: backendFS, Note: note})
	}

	for _, src := range sources {
		if test := testSibling(src); test != "" {
			add(test, "test of "+src)
		}
	}

	for _, src := range sources {
		if isTest(src) {
			continue
		}

		dir, ok := ownerDir(root, src)
		if !ok {
			continue
		}

		for _, name := range append(manifestNames, docNames...) {
			add(path.Join(dir, name), "owner of "+src)
		}
	}

	return out
}

// textHits are the evidence of a plain text search or of a scan for declaration lines; language
// server and code graph answers are exact and bring no companions.
func textHits(evs []api.Evidence) []api.Evidence {
	var out []api.Evidence

	for _, ev := range evs {
		if ev.Via == backendRG || ev.Via == backendFS {
			out = append(out, ev)
		}
	}

	return out
}

// testSibling names the test file next to a source file, or "" when src is a test or has no such convention.
func testSibling(src string) string {
	if isTest(src) {
		return ""
	}

	ext := path.Ext(src)
	base := strings.TrimSuffix(src, ext)

	switch ext {
	case ".go":
		return base + "_test.go"
	case ".ts", ".tsx", ".js", ".jsx", ".mjs", ".mts":
		return base + ".test" + ext
	case ".py":
		return path.Join(path.Dir(src), "test_"+path.Base(src))
	}

	return ""
}

func isTest(p string) bool {
	b := path.Base(p)

	return strings.HasSuffix(b, "_test.go") || strings.Contains(b, ".test.") || strings.Contains(b, ".spec.") || strings.HasPrefix(b, "test_")
}

// ownerDir is the nearest directory above src, up to the root, that holds a manifest.
func ownerDir(root, src string) (string, bool) {
	for dir := path.Dir(src); ; dir = path.Dir(dir) {
		for _, name := range manifestNames {
			if regularFile(root, path.Join(dir, name)) {
				return dir, true
			}
		}

		if dir == "." || dir == "/" {
			return "", false
		}
	}
}

// regularFile is true for a plain file inside the root; a symlink never counts.
func regularFile(root, rel string) bool {
	if !filepath.IsLocal(rel) {
		return false
	}

	info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(rel)))

	return err == nil && info.Mode().IsRegular()
}
