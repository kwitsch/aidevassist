package daemon

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
)

// decideScript is a claude stand-in for decision children: it logs its marker and working
// directory, then answers every hit line h<i> of the prompt with q<i>: 0.05 when the line names
// noise, else 0.95.
const decideScript = `#!/bin/sh
echo "child=$AIDEVASSIST_DECIDE_CHILD cwd=$(pwd)" >> LOG
awk '
BEGIN { printf "{\"is_error\":false,\"result\":\"\",\"structured_output\":{\"answers\":{"; n = 0 }
/^h[0-9]+: / {
	id = substr($1, 2, length($1) - 2)
	s = ($0 ~ /noise/) ? 0.05 : 0.95
	if (n++) printf ","
	printf "\"q%s\":{\"type\":\"noul\",\"noul\":%s}", id, s
}
END { printf "}}}" }
'
`

func fakeDecideClaude(t *testing.T) (bin, log string) {
	t.Helper()

	dir := t.TempDir()
	bin, log = filepath.Join(dir, "claude"), filepath.Join(dir, "log")

	if err := os.WriteFile(bin, []byte(strings.ReplaceAll(decideScript, "LOG", log)), 0o755); err != nil {
		t.Fatal(err)
	}

	return bin, log
}

// decideConfig selects the claude_p backend with a generous decision deadline, so a slow CI
// machine under -race does not time out the stand-in.
func decideConfig(url, bin string) string {
	return fmt.Sprintf("[decide]\nbackend = \"claude_p\"\nurl = %q\ntimeout_ms = 30000\n[explore.bin]\nclaude = %q\n", url, bin)
}

func TestExploreDecidesThroughClaude(t *testing.T) {
	var calls atomic.Int32

	srv := fakeD1(t, &calls)
	defer srv.Close()

	bin, logf := fakeDecideClaude(t)
	in := start(t, decideConfig(srv.URL, bin))

	l := exploreOK(t, in, request(d1Repo(t), "", api.Lens{ID: "n", Kind: api.KindText, Query: "needle"})).Lenses[0]

	if !l.Filtered || len(l.Evidence) != 1 || l.Evidence[0].Path != "keep.txt" || l.Evidence[0].P != 0.9994 {
		t.Fatalf("lens = %+v, want only keep.txt with p 0.9994", l)
	}

	if calls.Load() != 0 {
		t.Errorf("%d requests to decide.url, want none", calls.Load())
	}

	raw, err := os.ReadFile(logf)
	if err != nil || !strings.Contains(string(raw), "child=1 ") || !strings.Contains(string(raw), "aidevassist-decide-") {
		t.Errorf("child log = %q (%v)", raw, err)
	}

	var st api.Status
	if code := in.get(t, "/v1/status", nil, &st); code != http.StatusOK || st.D1.Requests != 1 {
		t.Errorf("status d1 = %+v (%d), want 1 request", st.D1, code)
	}
}

func TestExploreDecisionChildStartsNoClaude(t *testing.T) {
	var calls atomic.Int32

	srv := fakeD1(t, &calls)
	defer srv.Close()

	bin, logf := fakeDecideClaude(t)
	in := start(t, decideConfig(srv.URL, bin))
	req := request(d1Repo(t), "", api.Lens{ID: "n", Kind: api.KindText, Query: "needle"})
	req.Scope.DecideChild = true

	l := exploreOK(t, in, req).Lenses[0]

	if l.Filtered || len(l.Evidence) != 2 || !strings.Contains(strings.Join(l.Gaps, "|"), "decision requests from a decision child are refused") {
		t.Fatalf("lens = %+v, want both hits unfiltered and the refusal gap", l)
	}

	if _, err := os.Stat(logf); err == nil {
		t.Error("a decision child was started for a decision child")
	}

	if calls.Load() != 0 {
		t.Errorf("%d requests to decide.url, want none", calls.Load())
	}
}
