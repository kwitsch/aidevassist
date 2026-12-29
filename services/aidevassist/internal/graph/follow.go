package graph

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
)

// verdict says whether a walk goes on from an entry, as far as the entry itself tells.
type verdict int

const (
	ends   verdict = iota // nothing calls it, or it lies outside
	goTest                // a Go test function: only the test runner calls it
	open                  // Query.Follow decides
)

// judge looks at an entry. rel is its path relative to the root.
func (q *Query) judge(c lsp.Call) (rel string, v verdict) {
	rel, ok := q.relative(c.Path)
	if !ok || slices.Contains(strings.Split(filepath.Dir(rel), string(filepath.Separator)), "node_modules") {
		return rel, ends
	}

	switch c.Kind {
	case lsp.KindFile, lsp.KindModule, lsp.KindNamespace, lsp.KindPackage:
		return rel, ends
	case lsp.KindVariable:
		// The initializer of a package variable: its callers would be all uses of the variable.
		if strings.HasSuffix(rel, ".go") {
			return rel, ends
		}
	}

	if q.Dir == In && strings.HasSuffix(rel, "_test.go") && isGoTest(c.Name) {
		return rel, goTest
	}

	return rel, open
}

// isGoTest reports whether the test runner of Go takes a function with this name for a test.
func isGoTest(name string) bool {
	for _, prefix := range []string{"Test", "Benchmark", "Fuzz", "Example"} {
		if rest, ok := strings.CutPrefix(name, prefix); ok {
			next, _ := utf8.DecodeRuneInString(rest)

			return rest == "" || !unicode.IsLower(next)
		}
	}

	return false
}

// pick returns the hits of the last hop that are asked for the next one, in their order, and counts the tests. When
// the context ends it returns none: the picked ones are unasked then, and with them those that only Follow could
// have refused.
func (w *walk) pick(ctx context.Context, hop int, hits []Hit) []lsp.Call {
	var (
		picked []lsp.Call
		ended  error
	)

	for _, hit := range hits {
		rel, v := w.q.judge(hit.Call)
		if v == goTest {
			w.res.Tests++
		}

		if v != open || w.starts[symbolOf(hit.Call)] {
			continue
		}

		if ended == nil && w.q.Follow != nil {
			var follow bool

			if ended = ctx.Err(); ended == nil {
				follow = w.q.Follow(ctx, rel)
				ended = ctx.Err()
			}

			if ended == nil && !follow {
				continue
			}
		}

		picked = append(picked, hit.Call)
	}

	if ended != nil {
		w.end(ended, hop, len(picked))

		return nil
	}

	return picked
}
