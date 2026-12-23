package daemon

import (
	"os"
	"path/filepath"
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
