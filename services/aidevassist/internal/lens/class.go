package lens

import (
	"context"
	"slices"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/anchor"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/rg"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/dataclass"
)

// namedSecret says why a lens is refused that names a C3 file, itself or through a link, "" when it
// names none. Neither the anchor nor a backend opens such a file on behalf of the lens.
func namedSecret(p Params, l api.Lens) string {
	name, ok := "", false

	switch {
	case resolve(l) == api.KindOutline:
		name, ok = anchor.OutlineFile(l)
	case l.At != nil:
		name, ok = l.At.Path, true
	}

	if !ok {
		return ""
	}

	return p.Classes.RefuseNamed(p.Root, dataclass.C3, name)
}

// openSearch keeps a search out of C3 files. The exclusions come last: in ripgrep the last glob wins.
type openSearch struct {
	Searcher
	secret []string
}

// Search implements Searcher. The leading slash anchors a pattern at the root.
func (s openSearch) Search(ctx context.Context, q rg.Query) (rg.Result, error) {
	q.Globs = slices.Clone(q.Globs)
	for _, pattern := range s.secret {
		q.Globs = append(q.Globs, "!/"+pattern)
	}

	return s.Searcher.Search(ctx, q)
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
