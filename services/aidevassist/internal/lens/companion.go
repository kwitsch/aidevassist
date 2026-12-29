package lens

import (
	"context"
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

// companions returns the sibling test of each source file of the evidence: a change to a source
// file usually touches its test, and a text search does not find it by name. Manifests and agent
// documents are not companions. Existing evidence is not repeated. With a focus only its files bring
// their test. A companion in a C3 file is left out like every other result there. The error says that one was
// left out because its class was not known within the time of a lens.
func companions(ctx context.Context, p Params, evs []api.Evidence) ([]api.Evidence, error) {
	root, focus := p.Root, p.Focus

	ctx, cancel := context.WithTimeout(ctx, p.Timeout)
	defer cancel()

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

	var (
		out   []api.Evidence
		ended error
	)

	add := func(rel, note string) {
		if len(out) >= maxCompanions || have[rel] || !regularFile(root, rel) {
			return
		}

		class, _, err := p.classOf(ctx, rel)
		if err != nil {
			ended = err
		}

		if class == dataclass.C3 {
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

	return out, ended
}

// textHits are the evidence of a plain text search or of a scan for declaration lines; language
// server and code graph answers are exact and bring no companions.
func textHits(evs []api.Evidence) []api.Evidence {
	var out []api.Evidence

	for _, ev := range evs {
		if ev.Via == backendText || ev.Via == backendFS {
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

// regularFile is true for a plain file inside the root; a symlink never counts.
func regularFile(root, rel string) bool {
	if !filepath.IsLocal(rel) {
		return false
	}

	info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(rel)))

	return err == nil && info.Mode().IsRegular()
}
