package daemon

import (
	"context"
	"os"
	"path/filepath"
	"slices"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/projcfg"
)

// ServerCommand is the process of a language server. Serve, when not nil, makes Bin with Args a
// command that only prints the path of the server program, which then runs with Serve (see
// lsp.Spec). Env holds the entries the child needs on top of PATH and HOME.
type ServerCommand struct {
	Bin              string
	Args, Serve, Env []string
}

// LanguageServer returns the command that serves lang on stdio, or, with version, the command
// that prints the server's version for `aidevassist lsp warm`. Both use the same packages, so that warming
// fills the cache the daemon starts from: the npx cache, and Go's build cache for `go run`.
func LanguageServer(cfg *config.Config, lang lsp.Language, version bool) ServerCommand {
	switch lang {
	case lsp.Go:
		bin, arg := cfg.String("explore.bin.go"), "serve"
		if version {
			arg = "version"
		}

		// go run builds the package on first use. gopls itself calls go, so its directory goes on PATH.
		return ServerCommand{Bin: bin, Args: []string{"run", cfg.String("explore.lsp.go.package"), arg}, Env: pathWith(bin)}
	case lsp.Shell:
		cmd := npx(cfg, cfg.String("explore.lsp.shell.package"), "bash-language-server", "command -v bash-language-server", []string{"start"}, version)
		// Only locations are asked for: no linting of every opened file.
		cmd.Env = append(cmd.Env, "SHELLCHECK_PATH=")

		return cmd
	default:
		return npx(cfg, cfg.String("explore.lsp.typescript.package"), "tsc", findTSC, []string{"--lsp", "--stdio"}, version)
	}
}

// findTSC prints the native compiler of a TypeScript 7 package. The tsc npm puts on PATH is a node
// script that would stay as a parent of it.
const findTSC = `ls "$(dirname "$(command -v tsc)")"/../@typescript/typescript-linux-*/lib/tsc`

// npx runs find, a shell command that prints the path of the server program in pkg, which then
// serves with args; with version it prints the version of command. npx does not start the server
// itself: it would stay as a parent, with more than 100 MiB. It takes a cached package without
// asking the registry, because without network that question hangs for minutes; only the version
// command, which `aidevassist lsp warm` runs, looks for newer versions.
func npx(cfg *config.Config, pkg, command, find string, args []string, version bool) ServerCommand {
	// The package scripts start with `#!/usr/bin/env node`; the unit's PATH may not contain node.
	cmd := ServerCommand{Bin: cfg.String("explore.bin.npx"), Env: pathWith(cfg.String("explore.bin.node"))}

	// --yes: no install prompt without a terminal. --package=<v> as one token: a value starting with
	// "-" cannot become an npx flag. "--": the argument goes to the language server, not to npx.
	if version {
		cmd.Args = []string{"--yes", "--package=" + pkg, "--", command, "--version"}
	} else {
		cmd.Args, cmd.Serve = []string{"--yes", "--prefer-offline", "--package=" + pkg, "-c", find}, args
	}

	return cmd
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
	spec := lsp.Spec{Bin: cmd.Bin, Args: cmd.Args, Serve: cmd.Serve, Env: cmd.Env, Root: root, MaxOpenDocs: int(cfg.Int("explore.lsp.max_open_documents"))}

	git := projcfg.ExecGit{Bin: cfg.String("explore.bin.git")}
	spec.Files = func(ctx context.Context) ([]string, error) {
		names, err := git.Worktree(ctx, root)

		return slices.DeleteFunc(names, func(n string) bool { return !lsp.Watched(lang, n) }), err
	}

	switch lang {
	case lsp.Go:
		spec.Label = cfg.String("explore.lsp.go.package")
	case lsp.Shell:
		spec.Label = cfg.String("explore.lsp.shell.package")
		// It has no handler for file events.
		spec.OpenChanged = true
	case lsp.TypeScript:
		spec.Label = cfg.String("explore.lsp.typescript.package")
		// Without this the server runs npm to download type packages for plain JavaScript.
		spec.InitOptions = map[string]any{"userPreferences": map[string]any{"disableAutomaticTypeAcquisition": true}}
	}

	return spec
}
