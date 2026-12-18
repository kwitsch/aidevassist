package daemon

import (
	"os"
	"os/exec"
	"path/filepath"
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
