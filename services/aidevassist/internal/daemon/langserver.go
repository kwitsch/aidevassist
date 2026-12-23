package daemon

import (
	"os"
	"path/filepath"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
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
		return npx(cfg, []string{cfg.String("explore.lsp.shell.package")}, "bash-language-server", "start", version)
	default:
		packages := []string{cfg.String("explore.lsp.typescript.typescript_package"), cfg.String("explore.lsp.typescript.package")}

		return npx(cfg, packages, "typescript-language-server", "--stdio", version)
	}
}

// npx finds command in packages and serves with arg, or prints its version. To serve, npx only
// prints the path of command: it would otherwise stay as a parent of the server, with more than
// 100 MiB. It takes a cached package without asking the registry, because without network that
// question hangs for minutes; only the version command, which `aidevassist lsp warm` runs, looks for
// newer versions.
func npx(cfg *config.Config, packages []string, command, arg string, version bool) ServerCommand {
	// --yes: no install prompt without a terminal. --package=<v> as one token: a value starting with
	// "-" cannot become an npx flag.
	args := []string{"--yes"}
	if !version {
		args = append(args, "--prefer-offline")
	}

	for _, p := range packages {
		args = append(args, "--package="+p)
	}

	// The package scripts start with `#!/usr/bin/env node`; the unit's PATH may not contain node.
	cmd := ServerCommand{Bin: cfg.String("explore.bin.npx"), Env: pathWith(cfg.String("explore.bin.node"))}

	if version {
		// "--": the argument goes to the language server, not to npx.
		cmd.Args = append(args, "--", command, "--version")
	} else {
		cmd.Args, cmd.Serve = append(args, "-c", "command -v "+command), []string{arg}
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

		// Without this tsserver downloads type packages for plain JavaScript on its own, in a process
		// of its own.
		spec.InitOptions = map[string]any{"tsserver": opts, "disableAutomaticTypingAcquisition": true}
	}

	return spec
}
