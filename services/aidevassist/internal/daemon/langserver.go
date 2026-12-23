package daemon

import (
	"os"
	"path/filepath"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
)

// ServerCommand is the process of a language server. Env holds the entries the child needs on top of
// PATH and HOME.
type ServerCommand struct {
	Bin       string
	Args, Env []string
}

// LanguageServer returns the command that serves lang on stdio, or, with version, the same command
// printing its version for `aidevassist lsp warm`. Both use the same packages, so that warming
// fills the cache the daemon starts from: the npx cache, and Go's build cache for `go run`.
func LanguageServer(cfg *config.Config, lang lsp.Language, version bool) ServerCommand {
	pick := func(serve, print string) string {
		if version {
			return print
		}

		return serve
	}

	switch lang {
	case lsp.Go:
		bin := cfg.String("explore.bin.go")

		// go run builds the package on first use. gopls itself calls go, so its directory goes on PATH.
		return ServerCommand{Bin: bin, Args: []string{"run", cfg.String("explore.lsp.go.package"), pick("serve", "version")}, Env: pathWith(bin)}
	case lsp.Shell:
		return npx(cfg, []string{cfg.String("explore.lsp.shell.package")}, "bash-language-server", pick("start", "--version"))
	default:
		packages := []string{cfg.String("explore.lsp.typescript.typescript_package"), cfg.String("explore.lsp.typescript.package")}

		return npx(cfg, packages, "typescript-language-server", pick("--stdio", "--version"))
	}
}

// npx runs command from packages with arg.
func npx(cfg *config.Config, packages []string, command, arg string) ServerCommand {
	// --yes: no install prompt without a terminal. --package=<v> as one token: a value starting with
	// "-" cannot become an npx flag. "--": arg goes to the language server, not to npx.
	args := []string{"--yes"}
	for _, p := range packages {
		args = append(args, "--package="+p)
	}

	// The package scripts start with `#!/usr/bin/env node`; the unit's PATH may not contain node.
	return ServerCommand{Bin: cfg.String("explore.bin.npx"), Args: append(args, "--", command, arg), Env: pathWith(cfg.String("explore.bin.node"))}
}

// pathWith puts the directory of an absolute binary in front of PATH; a bare name needs nothing.
func pathWith(bin string) []string {
	if !filepath.IsAbs(bin) {
		return nil
	}

	path := filepath.Dir(bin)
	if old := os.Getenv("PATH"); old != "" {
		path += string(os.PathListSeparator) + old
	}

	return []string{"PATH=" + path}
}

// languageServerSpec is the pool's process for a language and root.
func languageServerSpec(cfg *config.Config, lang lsp.Language, root string) lsp.Spec {
	cmd := LanguageServer(cfg, lang, false)
	spec := lsp.Spec{Bin: cmd.Bin, Args: cmd.Args, Env: cmd.Env, Root: root, MaxOpenDocs: int(cfg.Int("explore.lsp.max_open_documents"))}

	switch lang {
	case lsp.Go:
		spec.Label = cfg.String("explore.lsp.go.package")
	case lsp.Shell:
		spec.Label = cfg.String("explore.lsp.shell.package")
		// Only locations are asked for: no linting of every opened file.
		spec.Env = append(spec.Env, "SHELLCHECK_PATH=")
	case lsp.TypeScript:
		opts := map[string]any{"maxTsServerMemory": cfg.Int("explore.lsp.typescript.max_tsserver_memory_mb")}
		spec.Label = "tsserver: not found, the language server's own lookup applies"

		if tsserver, why := resolveTSServer(cfg.String("explore.lsp.typescript.tsserver_path"), root); tsserver != "" {
			opts["path"], spec.Label = tsserver, "tsserver: "+tsserver+" ("+why+")"
		}

		spec.InitOptions = map[string]any{"tsserver": opts}
	}

	return spec
}
