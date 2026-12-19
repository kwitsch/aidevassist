package daemon

import (
	"os"
	"os/exec"
	"path/filepath"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
)

// resolveTSServer picks the tsserver.js a language server uses for a root and says where it came from.
// The typescript-language-server package does not bring TypeScript itself.
//
//  1. explore.lsp.typescript.tsserver_path, if set (returned as is, even if it does not exist: the
//     operator asked for it, and the start error says so);
//  2. the root's own node_modules/typescript, so the project's TypeScript version is used;
//  3. a typescript package installed next to the language server's package.
//
// An empty path means none was found.
func resolveTSServer(configured, root, tslsBin string) (path, why string) {
	if configured != "" {
		return configured, "configured"
	}

	local := filepath.Join(root, "node_modules", "typescript", "lib", "tsserver.js")
	if isFile(local) {
		return local, "project node_modules"
	}

	bin := tslsBin
	if !filepath.IsAbs(bin) {
		found, err := exec.LookPath(bin)
		if err != nil {
			return "", ""
		}

		bin = found
	}

	real, err := filepath.EvalSymlinks(bin)
	if err != nil {
		return "", ""
	}

	// .../node_modules/typescript-language-server/lib/cli.mjs -> .../node_modules/typescript
	for dir := filepath.Dir(real); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if filepath.Base(dir) == "node_modules" {
			break
		}

		if candidate := filepath.Join(dir, "..", "typescript", "lib", "tsserver.js"); filepath.Base(dir) == "typescript-language-server" && isFile(candidate) {
			return filepath.Clean(candidate), "next to the language server"
		}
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
		env = []string{"PATH=" + filepath.Dir(node) + string(os.PathListSeparator) + os.Getenv("PATH")}
	}

	return bin, args, env
}
