package lens

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/shell"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/dataclass"
)

// languages serves one lens: it sends every request to the language server of the file it is about
// and starts or borrows that server on first use. A lens that names only a symbol can so end in any
// language. It is not safe for concurrent use.
type languages struct {
	prov    Provider
	root    string
	exclude shell.Exclude // of the C3 patterns of the call, nil without one

	held    map[lsp.Language]heldServer
	release []func()
	cold    bool
}

type heldServer struct {
	lang Server
	err  error
}

// server returns the language server of path. The error says why there is none; it is remembered, so
// that a lens waits for a failing server only once.
func (m *languages) server(ctx context.Context, path string) (Server, error) {
	lang, ok := lsp.LanguageOf(path)
	if !ok {
		return nil, noServer(path)
	}

	if h, ok := m.held[lang]; ok {
		return h.lang, h.err
	}

	h := heldServer{}

	if lang == lsp.TypeScript && !hasTSProject(m.root) {
		h.err = errors.New("no TypeScript project at the root (tsconfig.json, jsconfig.json or package.json)")
	} else {
		srv, release, warm, err := m.prov.Acquire(ctx, lang, m.root, m.exclude)
		h.lang, h.err = srv, err

		if err == nil {
			m.release = append(m.release, release)
			m.cold = m.cold || !warm
		}
	}

	if m.held == nil {
		m.held = map[lsp.Language]heldServer{}
	}

	m.held[lang] = h

	return h.lang, h.err
}

// used reports whether a language server took part.
func (m *languages) used() bool { return len(m.release) > 0 }

func (m *languages) close() {
	for _, release := range m.release {
		release()
	}
}

// DocumentSymbols implements anchor.Language.
func (m *languages) DocumentSymbols(ctx context.Context, path string) ([]lsp.Symbol, error) {
	srv, err := m.server(ctx, path)
	if err != nil {
		return nil, err
	}

	return srv.DocumentSymbols(ctx, path)
}

// noServer is the cause of a fallback for a file no language server reads.
func noServer(path string) error {
	ext := filepath.Ext(path)
	if ext == "" {
		ext = filepath.Base(path)
	}

	return fmt.Errorf("no language server for %s files", ext)
}

// unsupported says why no server of path can answer kind, nil when one can.
func unsupported(path string, kind api.Kind) error {
	if lang, _ := lsp.LanguageOf(path); lang == lsp.Shell && kind == api.KindImplementations {
		return fmt.Errorf("the shell index cannot answer %s", kind)
	}

	return nil
}

// secretFiles names the C3 files of a call, nil without a pattern. A project can add patterns without trust:
// once the context is over, every file counts as C3.
func secretFiles(classes dataclass.Rules) shell.Exclude {
	if len(classes.C3) == 0 {
		return nil
	}

	rules := dataclass.Rules{C3: classes.C3}

	return func(ctx context.Context, rel string) bool {
		class, _ := rules.OfUntil(rel, func() bool { return ctx.Err() != nil })

		return class == dataclass.C3
	}
}

// serverTime is the part of a lens timeout the language server may use. The rest is kept for the
// text search that answers when the server is still starting or loading.
func serverTime(timeout time.Duration) time.Duration {
	return timeout - min(timeout/4, 2*time.Second)
}
