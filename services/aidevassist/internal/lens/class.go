package lens

import (
	"context"
	"fmt"
	"path/filepath"
	"sync/atomic"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/anchor"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/cbm"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/search"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/dataclass"
)

// namedSecret says why a lens is refused that names a C3 file, itself or through a link, "" when it
// names none. Neither the anchor nor a backend opens such a file on behalf of the lens.
func namedSecret(p Params, l api.Lens) string {
	name, ok := "", false

	switch {
	case Resolve(l) == api.KindOutline:
		name, ok = anchor.OutlineFile(l)
	case l.At != nil:
		name, ok = l.At.Path, true
	}

	if !ok {
		return ""
	}

	return p.Classes.RefuseNamed(p.Root, dataclass.C3, name)
}

// openSearch keeps a search away from C3 files: it never opens or counts one. The scope of the lens
// cannot undo that.
type openSearch struct {
	Searcher
	secret []string
}

// Search implements Searcher.
func (s openSearch) Search(ctx context.Context, q search.Query) (search.Result, error) {
	rules := dataclass.Rules{C3: s.secret}

	// A project can add patterns without trust. Once the time of the search is over, every path counts as
	// C3, and the search fails with the error of its context, also when it has not seen the end itself.
	var ended atomic.Bool

	over := func() bool {
		if ctx.Err() == nil {
			return false
		}

		ended.Store(true)

		return true
	}

	q.Exclude = func(rel string) bool {
		class, _ := rules.OfUntil(rel, over)

		return class == dataclass.C3
	}

	res, err := s.Searcher.Search(ctx, q)
	if err == nil && ended.Load() {
		return search.Result{}, ctx.Err()
	}

	return res, err
}

// withoutSecrets returns an Env whose searches leave out the patterns; e is shared and stays as it is.
func (e *Env) withoutSecrets(secret []string) *Env {
	if len(secret) == 0 {
		return e
	}

	open := *e
	open.Search = openSearch{Searcher: e.Search, secret: secret}

	return &open
}

// lowerBoundGap says why a truncated graph answer with C3 hits does not report the graph's total.
const lowerBoundGap = "the total is a lower bound: files of graph results beyond the limit were not checked"

// hidden counts the results of a lens that lie in C3 files.
type hidden struct {
	n       int
	pattern string // of the first one
}

// verdict is the class of one path and its pattern.
type verdict struct {
	class   dataclass.Class
	pattern string
}

// resultClass classifies the path of a result (relative to the root) as reported and as resolved:
// a backend can report a file under a link to it. Each path is resolved once per lens.
func (p Params) resultClass(rel string) (dataclass.Class, string) {
	if len(p.Classes.C3) == 0 {
		return p.Classes.Of(rel)
	}

	v, ok := p.verdicts[rel]
	if !ok {
		v.class, v.pattern = p.Classes.OfResolved(p.Root, rel)

		if p.verdicts != nil {
			p.verdicts[rel] = v
		}
	}

	return v.class, v.pattern
}

// drop reports whether the result in rel (relative to the root) is C3, and counts it.
func (h *hidden) drop(p Params, rel string) bool {
	class, pattern := p.resultClass(rel)
	if class != dataclass.C3 {
		return false
	}

	if h.n == 0 {
		h.pattern = pattern
	}

	h.n++

	return true
}

// gap returns "<n> results in C3 files were dropped (pattern <pattern>)", "" for none.
func (h *hidden) gap() string {
	if h.n == 0 {
		return ""
	}

	return fmt.Sprintf("%d results in C3 files were dropped (pattern %s)", h.n, h.pattern)
}

// secretHits counts the graph hits of a trace in C3 files. A hit outside the root is not one of
// them: finishEvidence drops and counts it.
func secretHits(p Params, hits []cbm.Hit) hidden {
	var secret hidden

	for _, hit := range hits {
		if rel, err := filepath.Rel(p.Root, hit.Path); err == nil && filepath.IsLocal(rel) {
			secret.drop(p, rel)
		}
	}

	return secret
}
