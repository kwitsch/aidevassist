package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
)

// fakeClaude is a claude stand-in that records its environment and answers one finding.
func fakeClaude(t *testing.T) (bin, log string) {
	t.Helper()

	dir := t.TempDir()
	bin, log = filepath.Join(dir, "claude"), filepath.Join(dir, "log")
	answer := `{"result":"{\"findings\":[{\"path\":\"keep.txt\",\"line\":1,\"role\":\"entry\"}]}"}`
	script := "#!/bin/sh\necho \"depth=$EXPLORE_DEPTH cwd=$(pwd)\" >> " + log + "\ncat >/dev/null\nprintf '%s' '" + answer + "'\n"

	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	return bin, log
}

func conceptConfig(bin, mode string) string {
	return fmt.Sprintf("[explore.concept]\nmode = %q\n[explore.bin]\nclaude = %q\n", mode, bin)
}

func conceptLens() api.Lens {
	return api.Lens{ID: "c", Kind: api.KindConcept, Query: "where is it kept"}
}

func TestConceptLensRunsClaudeWithDepth(t *testing.T) {
	bin, logf := fakeClaude(t)
	in := start(t, conceptConfig(bin, "claude_p"))
	repo := d1Repo(t)

	l := exploreOK(t, in, request(repo, "", conceptLens())).Lenses[0]

	if l.Status != api.LensResolved || len(l.Evidence) != 1 || l.Evidence[0].Via != "claude_p" {
		t.Fatalf("lens = %+v", l)
	}

	raw, _ := os.ReadFile(logf)
	if !strings.Contains(string(raw), "depth=1") {
		t.Fatalf("child log = %q", raw)
	}
}

func TestConceptLensOffByDefault(t *testing.T) {
	bin, logf := fakeClaude(t)
	in := start(t, conceptConfig(bin, "off"))

	l := exploreOK(t, in, request(d1Repo(t), "", conceptLens())).Lenses[0]

	if l.Status != api.LensUnresolved {
		t.Fatalf("lens = %+v", l)
	}

	if _, err := os.Stat(logf); err == nil {
		t.Fatal("claude was started with the mode off")
	}
}

func TestConceptModeFromProjectFile(t *testing.T) {
	bin, _ := fakeClaude(t)
	in := start(t, conceptConfig(bin, "off"))
	repo := d1Repo(t)
	writeFile(t, filepath.Join(repo, ".aidevassist.toml"), "[explore.concept]\nmode = \"claude_p\"\n")

	if l := exploreOK(t, in, request(repo, "", conceptLens())).Lenses[0]; l.Status != api.LensResolved {
		t.Fatalf("lens = %+v", l)
	}
}

func TestConceptRecursionGuardUsesScopeDepth(t *testing.T) {
	bin, logf := fakeClaude(t)
	in := start(t, conceptConfig(bin, "claude_p"))
	req := request(d1Repo(t), "", conceptLens())
	req.Scope.Depth = 1

	l := exploreOK(t, in, req).Lenses[0]

	if l.Status != api.LensUnresolved || !strings.Contains(strings.Join(l.Gaps, " "), "nested") {
		t.Fatalf("lens = %+v", l)
	}

	if _, err := os.Stat(logf); err == nil {
		t.Fatal("claude was started at depth 1")
	}
}
