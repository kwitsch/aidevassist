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
// names none. Neither the anchor nor a backend opens such a file on behalf of the lens. The error is that of
// the context, when it was over before the class was known.
func namedSecret(ctx context.Context, p Params, l api.Lens) (string, error) {
	name, ok := "", false

	switch {
	case Resolve(l) == api.KindOutline:
		name, ok = anchor.OutlineFile(l)
	case l.At != nil:
		name, ok = l.At.Path, true
	}

	if !ok {
		return "", nil
	}

	p.tree = nil // the verdict is for now only: the file can become a link before a backend or the lens reads it

	class, pattern, err := p.classOf(ctx, name)
	if err != nil || class != dataclass.C3 {
		return "", err
	}

	return dataclass.Refusal(name, class, pattern), nil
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
	pattern string // of the first one, "" when it leads over too many links
	err     error  // the end of the context: it came before the class of a result was known
}

// classOf returns the class of the path of a result (relative to the root), C3 with its pattern or C1. The path
// counts as reported and as resolved: a backend can report a file under a link to it. A repository decides
// how many results, directories and patterns there are, so the context is looked at in between. Its error says
// that the class is not known, which counts as C3; a class that was found in time stays known.
func (p Params) classOf(ctx context.Context, rel string) (class dataclass.Class, pattern string, err error) {
	tree := p.tree
	if tree == nil {
		tree = secretTree(p)
	}

	class, pattern = tree.OfUntil(rel, func() bool {
		err = ctx.Err()

		return err != nil
	})

	return class, pattern, err
}

// secretTree classifies the results of one lens. A result in a C2 file is shown, so only C3 counts.
func secretTree(p Params) *dataclass.Tree {
	return dataclass.Rules{C3: p.Classes.C3}.Below(p.Root)
}

// drop reports whether the result in rel (relative to the root) must not be shown. It counts a C3 one, and sets h.err
// for one whose class is not known in time: the answer it belongs to then goes as a whole.
func (h *hidden) drop(ctx context.Context, p Params, rel string) bool {
	class, pattern, err := p.classOf(ctx, rel)
	if err != nil {
		h.err = err

		return true
	}

	if class != dataclass.C3 {
		return false
	}

	if h.n == 0 {
		h.pattern = pattern
	}

	h.n++

	return true
}

// tooLate is the result of a lens whose only answer came so late that the class of a result in it is not known: an
// error, and no part of the answer.
func tooLate(res api.LensResult, p Params, err error) api.LensResult {
	res.Status, res.Evidence = api.LensError, []api.Evidence{}
	res.Gaps = append(res.Gaps, clip(reason(err, p.Timeout)))

	return res
}

// gap returns "<n> results in C3 files were dropped (pattern <pattern>)", "" for none.
func (h *hidden) gap() string {
	if h.n == 0 {
		return ""
	}

	return fmt.Sprintf("%d results in C3 files were dropped (%s)", h.n, h.why())
}

// why says what made the first one C3.
func (h *hidden) why() string {
	if h.pattern == "" {
		return dataclass.TooManyLinks
	}

	return "pattern " + h.pattern
}

// secretHits counts the graph hits of a trace in C3 files. A hit outside the root is not one of
// them: finishEvidence drops and counts it.
func secretHits(ctx context.Context, p Params, hits []cbm.Hit) hidden {
	var secret hidden

	for _, hit := range hits {
		if rel, err := filepath.Rel(p.Root, hit.Path); err == nil && filepath.IsLocal(rel) {
			secret.drop(ctx, p, rel)
		}
	}

	return secret
}
