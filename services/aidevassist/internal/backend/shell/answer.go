package shell

import (
	"context"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
)

// symbolLimit bounds the symbols of one outline. Only tests change it.
var symbolLimit = 20_000

// Symbol kinds of the language server protocol.
const (
	kindFunction = 12
	kindVariable = 13
)

// DocumentSymbols returns the outline of a file: its functions and global declarations, parents before
// children.
func (h *Handle) DocumentSymbols(ctx context.Context, path string) (out []lsp.Symbol, err error) {
	defer done(ctx, &out, &err)

	rel, ok := h.relative(path)
	if !ok {
		return nil, &Error{"cannot read " + rel + " for the shell index"}
	}

	f, err := h.one(ctx, rel)
	if err != nil {
		return nil, err
	}

	if len(f.symbols) > symbolLimit {
		return nil, &Error{"more than 20000 symbols in " + rel}
	}

	out = make([]lsp.Symbol, 0, len(f.symbols))
	work := steps{ctx: ctx}

	for _, s := range f.symbols {
		if work.over() {
			return nil, work.err
		}

		k := kindFunction
		if s.fn == none {
			k = kindVariable
		}

		out = append(out, lsp.Symbol{
			Name: f.names[s.name], Kind: k, Line: int(s.first), EndLine: int(s.last),
			SelLine: int(s.line), SelChar: int(s.char), Depth: int(s.depth),
		})
	}

	return out, nil
}
