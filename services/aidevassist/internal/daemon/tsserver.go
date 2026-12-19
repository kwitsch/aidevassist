package daemon

import (
	"os"
	"path/filepath"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
)

// resolveTSServer picks the tsserver.js a language server uses for a root and says where it came from.
// The typescript-language-server package does not bring TypeScript itself.
//
//  1. explore.lsp.typescript.tsserver_path, if set (returned as is, even if it does not exist: the
//     operator asked for it, and the start error says so);
//  2. the root's own node_modules/typescript, so the project's TypeScript version is used.
//
// An empty path means none was found; the language server's own lookup then finds the
// explore.lsp.typescript.typescript_package that npx installed next to it.
func resolveTSServer(configured, root string) (path, why string) {
	if configured != "" {
		return configured, "configured"
	}

	local := filepath.Join(root, "node_modules", "typescript", "lib", "tsserver.js")
	if isFile(local) {
		return local, "project node_modules"
	}

	return "", ""
}

func isFile(path string) bool {
	info, err := os.Stat(path)

	return err == nil && info.Mode().IsRegular()
}

// tsServerCommand is the executable the language server package provides; npx runs it from the
// packages it installed.
const tsServerCommand = "typescript-language-server"

// TypeScriptCommand returns the npx command that runs the TypeScript language server with arg
// ("--stdio" in the daemon, "--version" for `aidevassist lsp warm`) and the environment entries the
// child needs on top of PATH and HOME. Both callers build the same package set, so they share one
// entry in npx's cache.
func TypeScriptCommand(cfg *config.Config, arg string) (bin string, args, env []string) {
	bin = cfg.String("explore.bin.npx")
	// --yes: no install prompt without a terminal. --package=<v> as one token: a value starting with
	// "-" cannot become an npx flag. "--": arg goes to the language server, not to npx.
	args = []string{
		"--yes",
		"--package=" + cfg.String("explore.lsp.typescript.typescript_package"),
		"--package=" + cfg.String("explore.lsp.typescript.package"),
		"--",
		tsServerCommand,
		arg,
	}

	// The package scripts start with `#!/usr/bin/env node`; the unit's PATH may not contain node.
	if node := cfg.String("explore.bin.node"); filepath.IsAbs(node) {
		path := filepath.Dir(node)
		if old := os.Getenv("PATH"); old != "" {
			path += string(os.PathListSeparator) + old
		}

		env = []string{"PATH=" + path}
	}

	return bin, args, env
}
