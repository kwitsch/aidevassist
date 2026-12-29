package daemon

import (
	"path/filepath"
	"reflect"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/gittest"
)

// Shell files need no server process: npx is missing here.
func TestShellFilesAreAnsweredWithoutAServer(t *testing.T) {
	repo := repoWithCommit(t)
	writeFile(t, filepath.Join(repo, "lib.sh"), "check() { :; }\n")
	writeFile(t, filepath.Join(repo, "main.sh"), ". ./lib.sh\nrun() {\n  check\n}\nrun\n")
	gittest.CommitAll(t, repo, "shell")

	in := start(t, "[explore.bin]\nnpx = \"/nonexistent/npx\"\n")
	at := &api.Pos{Path: "main.sh", Line: 3}

	out := exploreOK(t, in, request(repo, "",
		api.Lens{ID: "outline", Kind: api.KindOutline, Query: "q", At: &api.Pos{Path: "main.sh", Line: 1}},
		api.Lens{ID: "definition", Kind: api.KindDefinition, Query: "q", At: at},
		api.Lens{ID: "callers", Kind: api.KindCallers, Query: "q", At: at}))

	want := []api.Evidence{
		{Path: "main.sh", Line: 2, EndLine: 4, Symbol: "run", Role: "symbol", Via: "lsp"},
		{Path: "lib.sh", Line: 1, Role: "definition", Via: "lsp"},
		{Path: "main.sh", Line: 2, Symbol: "run", Role: "caller", Via: "lsp", Hop: 1},
	}

	for i, l := range out.Lenses {
		if l.Status != api.LensResolved || !reflect.DeepEqual(l.Evidence, want[i:i+1]) {
			t.Errorf("%s: %+v, want %+v", l.ID, l, want[i])
		}
	}

	if !out.Daemon.Warm {
		t.Error("the first call is not warm")
	}

	var status api.Status

	in.get(t, "/v1/status", nil, &status)

	if status.LSPStarts != 0 || len(status.LSP) != 0 {
		t.Errorf("%d starts, servers %+v; want none", status.LSPStarts, status.LSP)
	}
}
