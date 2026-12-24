package lens

import (
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
)

const (
	// maxCompanions bounds the companion evidence of one lens.
	maxCompanions = 6
	// maxCompanionSources is the number of evidence files that bring companions.
	maxCompanionSources = 8
	backendFS           = "fs"
)

// companions returns the sibling test of each source file of the evidence: a change to a source
// file usually touches its test, and a text search does not find it by name. Manifests and agent
// documents are not companions. Existing evidence is not repeated. With a focus only its files bring
// their test.
func companions(root string, focus map[string]bool, evs []api.Evidence) []api.Evidence {
	have := map[string]bool{}
	sources := []string{}

	for _, ev := range evs {
		if !have[ev.Path] {
			have[ev.Path] = true

			if len(sources) < maxCompanionSources && filepath.IsLocal(ev.Path) && (len(focus) == 0 || focus[ev.Path]) {
				sources = append(sources, ev.Path)
			}
		}
	}

	var out []api.Evidence

	add := func(rel, note string) {
		if len(out) >= maxCompanions || have[rel] || !regularFile(root, rel) {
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

	return out
}

// textHits are the evidence of a plain text search; language server and code graph answers are
// exact and bring no companions.
func textHits(evs []api.Evidence) []api.Evidence {
	var out []api.Evidence

	for _, ev := range evs {
		if ev.Via == backendRG {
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

// isTest is true for a file named by the test convention of its language. In any other file the
// same words say nothing: test_helpers.go, openapi.spec.yaml and test_plan.md are no tests.
func isTest(p string) bool {
	ext := path.Ext(p)
	name := strings.TrimSuffix(path.Base(p), ext)

	switch ext {
	case ".go":
		return strings.HasSuffix(name, "_test")
	case ".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs":
		return strings.HasSuffix(name, ".test") || strings.HasSuffix(name, ".spec")
	case ".py":
		return strings.HasPrefix(name, "test_")
	}

	return false
}

// regularFile is true for a plain file inside the root; a symlink never counts.
func regularFile(root, rel string) bool {
	if !filepath.IsLocal(rel) {
		return false
	}

	info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(rel)))

	return err == nil && info.Mode().IsRegular()
}
