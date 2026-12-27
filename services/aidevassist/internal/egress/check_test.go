package egress

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/gittest"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/obs"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/projcfg"
)

const reasonPolicy = "effective loop.backend is not external with source daemon or a trusted project file"

// checkSetup is a repository with the tracked files a.go and b.txt and a gate that allows the
// daemon's external backend with every check on except strict_public_remote.
type checkSetup struct {
	home     string
	audit    string
	gitleaks string // directory of the gitleaks stand-in
	gate     *Gate
}

func newCheckSetup(t *testing.T, gitleaksBody string) *checkSetup {
	t.Helper()

	home := gittest.Repo(t)
	put(t, home, "a.go", "package a\n")
	put(t, home, "b.txt", "hello\n")
	gittest.CommitAll(t, home, "c")

	bin, dir := fakeGitleaks(t, gitleaksBody)
	audit := filepath.Join(t.TempDir(), "state", "egress.jsonl")

	return &checkSetup{home: home, audit: audit, gitleaks: dir, gate: &Gate{
		Git:           projcfg.ExecGit{Bin: "git"},
		Gitleaks:      bin,
		TrackedOnly:   true,
		ScanSecrets:   true,
		DaemonBackend: BackendExternal,
		RequireTrust:  true,
		Trust:         fixedTrust{},
		Audit:         obs.Open(audit),
		Model:         "m1",
	}}
}

func (s *checkSetup) check(t *testing.T, text string, files ...string) (*Cleared, error) {
	t.Helper()

	return s.gate.Check(context.Background(), effWith(s.home, api.SourceDaemon, BackendExternal, ""), Payload{Text: text, Files: files})
}

func (s *checkSetup) gitleaksRan() bool {
	_, err := os.Stat(filepath.Join(s.gitleaks, "log"))

	return err == nil
}

// auditLines returns the decoded lines of the audit file; nil when it does not exist.
func auditLines(t *testing.T, path string) []map[string]any {
	t.Helper()

	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}

	if err != nil {
		t.Fatal(err)
	}

	var out []map[string]any

	for line := range strings.SplitSeq(strings.TrimSuffix(string(raw), "\n"), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("audit line %q: %v", line, err)
		}

		out = append(out, m)
	}

	return out
}

// blockedBy asserts that Check blocked with check and, unless reason is empty, reason. It returns
// the block's error message.
func blockedBy(t *testing.T, cleared *Cleared, err error, check, reason string) string {
	t.Helper()

	var b *Blocked
	if cleared != nil || !errors.As(err, &b) || b.Check != check || (reason != "" && b.Reason != reason) {
		t.Fatalf("Check = %+v, %v; want blocked by %s: %s", cleared, err, check, reason)
	}

	return b.Error()
}

func TestGateCheckClearsAndAuditsTheExactBytes(t *testing.T) {
	s := newCheckSetup(t, "exit 0")
	s.gate.DaemonBackend, s.gate.Trust = BackendClaudeP, fixedTrust{ok: true}
	eff := effWith(s.home, api.SourceProject, BackendExternal, "abc123")

	cleared, err := s.gate.Check(context.Background(), eff, Payload{Text: "Summarize", Files: []string{"a.go", "b.txt"}})
	if err != nil {
		t.Fatal(err)
	}

	if cleared.Text != "Summarize" || len(cleared.Files) != 2 ||
		cleared.Files[0].Path != "a.go" || string(cleared.Files[0].Data) != "package a\n" ||
		cleared.Files[1].Path != "b.txt" || string(cleared.Files[1].Data) != "hello\n" || cleared.Bytes != 25 {
		t.Fatalf("cleared = %+v", cleared)
	}

	lines := auditLines(t, s.audit)
	if len(lines) != 1 {
		t.Fatalf("audit lines = %v, want one", lines)
	}

	want := map[string]any{"repo": s.home, "model": "m1", "bytes": float64(25), "files": float64(2),
		"source": "project", "trustSha256": "abc123", "verdict": "allowed"}
	for k, v := range want {
		if lines[0][k] != v {
			t.Errorf("audit %s = %v, want %v", k, lines[0][k], v)
		}
	}

	if _, ok := lines[0]["check"]; ok {
		t.Errorf("allowed line names a check: %v", lines[0])
	}

	if ts, _ := lines[0]["ts"].(string); ts == "" {
		t.Errorf("audit line without ts: %v", lines[0])
	} else if _, err := time.Parse(time.RFC3339, ts); err != nil {
		t.Errorf("ts %q: %v", ts, err)
	}

	info, err := os.Stat(s.audit)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("audit file mode = %v (%v), want 0600", info, err)
	}
}

func TestGateCheckDaemonSourceRecordsNoTrustHash(t *testing.T) {
	s := newCheckSetup(t, "exit 0")

	if _, err := s.check(t, "Summarize", "a.go"); err != nil {
		t.Fatal(err)
	}

	l := auditLines(t, s.audit)[0]
	if l["source"] != "daemon" {
		t.Errorf("source = %v", l["source"])
	}

	if _, ok := l["trustSha256"]; ok {
		t.Errorf("daemon source records a trust hash: %v", l)
	}
}

func TestGateCheckPolicyBlocksWithoutAnAuditLine(t *testing.T) {
	s := newCheckSetup(t, "exit 0")
	s.gate.DaemonBackend = BackendClaudeP

	for name, eff := range map[string]*api.EffectiveConfig{
		"claude_p":  effWith(s.home, api.SourceDaemon, BackendClaudeP, ""),
		"untrusted": effWith(s.home, api.SourceProject, BackendExternal, "abc"),
		"none":      nil,
	} {
		t.Run(name, func(t *testing.T) {
			cleared, err := s.gate.Check(context.Background(), eff, Payload{Text: "x"})
			blockedBy(t, cleared, err, "policy", reasonPolicy)
		})
	}

	if lines := auditLines(t, s.audit); lines != nil {
		t.Errorf("policy blocks wrote audit lines: %v", lines)
	}

	if s.gitleaksRan() {
		t.Error("gitleaks ran for a policy block")
	}
}

func TestGateCheckBlocksAtOrigin(t *testing.T) {
	s := newCheckSetup(t, "exit 0")
	outside := t.TempDir()

	put(t, outside, "outside.txt", "outside\n")
	put(t, s.home, "dir/x.go", "package dir\n")
	mustSymlink(t, filepath.Join(outside, "outside.txt"), filepath.Join(s.home, "out.link"))
	mustSymlink(t, "secret.txt", filepath.Join(s.home, "in.link"))
	gittest.CommitAll(t, s.home, "c")
	put(t, s.home, "secret.txt", "inside only\n")
	put(t, s.home, "notes.txt", "untracked\n")

	// bytes is the audited byte count: 0 when the path check blocks before any read, and
	// len("Summarize") = 9 when the read of the file blocks.
	cases := []struct {
		name, path, reason string
		trackedOnly        bool
		bytes              float64
	}{
		{"untracked", "notes.txt", "not tracked by git: notes.txt", true, 0},
		{"parent", "../x", "invalid path: ../x", true, 0},
		{"absolute", "/etc/passwd", "invalid path: /etc/passwd", true, 0},
		{"unclean", "a/../b", "invalid path: a/../b", true, 0},
		{"symlink out of the repository", "out.link", "cannot read out.link as a regular file inside the repository", true, 9},
		{"symlink to an untracked file", "in.link", "cannot read in.link as a regular file inside the repository", true, 9},
		{"directory", "dir", "cannot read dir as a regular file inside the repository", false, 9},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s.gate.TrackedOnly = c.trackedOnly
			cleared, err := s.check(t, "Summarize", c.path)
			blockedBy(t, cleared, err, "origin", c.reason)
		})
	}

	lines := auditLines(t, s.audit)
	if len(lines) != len(cases) {
		t.Fatalf("audit lines = %d, want %d", len(lines), len(cases))
	}

	for i, l := range lines {
		if l["verdict"] != "blocked" || l["check"] != "origin" || l["bytes"] != cases[i].bytes {
			t.Errorf("audit line %d (%s) = %v", i, cases[i].name, l)
		}
	}

	if s.gitleaksRan() {
		t.Error("gitleaks ran for an origin block")
	}
}

func TestGateCheckWithoutRepositoryBlocks(t *testing.T) {
	s := newCheckSetup(t, "exit 0")

	cleared, err := s.gate.Check(context.Background(), effWith("", api.SourceDaemon, BackendExternal, ""), Payload{Text: "x"})
	blockedBy(t, cleared, err, "origin", "no repository")
}

func TestGateCheckBlocksAnOversizedPayload(t *testing.T) {
	s := newCheckSetup(t, "exit 0")

	cleared, err := s.check(t, strings.Repeat("x", maxPayload+1))
	blockedBy(t, cleared, err, "payload", reasonTooLarge)

	put(t, s.home, "big.txt", strings.Repeat("y", maxPayload-5))
	gittest.CommitAll(t, s.home, "c")

	cleared, err = s.check(t, "ten bytes!", "big.txt")
	blockedBy(t, cleared, err, "payload", reasonTooLarge)

	lines := auditLines(t, s.audit)
	if len(lines) != 2 || lines[0]["bytes"] != float64(0) || lines[1]["bytes"] != float64(10) || lines[1]["check"] != "payload" {
		t.Errorf("audit lines = %v", lines)
	}

	if s.gitleaksRan() {
		t.Error("gitleaks ran for an oversized payload")
	}
}

func TestGateCheckBlocksSecretsWithoutLeakingThem(t *testing.T) {
	s := newCheckSetup(t, "exit 0")
	put(t, s.home, "keys.txt", "aws = "+secretMarker+"\n")
	gittest.CommitAll(t, s.home, "c")

	cleared, err := s.check(t, "use "+secretMarker)
	inText := blockedBy(t, cleared, err, "secrets", "gitleaks found a secret in the payload")

	cleared, err = s.check(t, "Summarize", "keys.txt")
	inFile := blockedBy(t, cleared, err, "secrets", "gitleaks found a secret in the payload")

	raw, err := os.ReadFile(s.audit)
	if err != nil {
		t.Fatal(err)
	}

	for _, text := range []string{string(raw), inText, inFile} {
		if strings.Contains(text, secretMarker) || strings.Contains(text, "aws = ") || strings.Contains(text, "Summarize") {
			t.Errorf("payload leaked into %q", text)
		}
	}
}

func TestGateCheckFailsClosedWhenGitleaksFails(t *testing.T) {
	s := newCheckSetup(t, "exit 2")

	cleared, err := s.check(t, "Summarize", "a.go")
	blockedBy(t, cleared, err, "secrets", "gitleaks failed")

	s.gate.Gitleaks = "/nonexistent/gitleaks"
	cleared, err = s.check(t, "Summarize", "a.go")
	blockedBy(t, cleared, err, "secrets", "gitleaks failed")
}

func TestGateCheckWithGitleaksOffNeverRunsIt(t *testing.T) {
	s := newCheckSetup(t, "exit 0")
	s.gate.ScanSecrets = false

	if _, err := s.check(t, "use "+secretMarker, "a.go"); err != nil {
		t.Fatal(err)
	}

	if s.gitleaksRan() {
		t.Error("gitleaks ran with egress.gitleaks = false")
	}
}

func TestGateCheckWithTrackedOnlyOffAllowsAnUntrackedFile(t *testing.T) {
	s := newCheckSetup(t, "exit 0")
	put(t, s.home, "notes.txt", "draft\n")
	s.gate.TrackedOnly = false

	cleared, err := s.check(t, "Summarize", "notes.txt")
	if err != nil || len(cleared.Files) != 1 || string(cleared.Files[0].Data) != "draft\n" {
		t.Fatalf("Check = %+v, %v", cleared, err)
	}
}

func TestGateCheckStrictPublicRemote(t *testing.T) {
	s := newCheckSetup(t, "exit 0")
	s.gate.StrictPublicRemote = true

	if _, err := s.check(t, "Summarize", "a.go"); err != nil {
		t.Fatalf("without a remote: %v", err)
	}

	gittest.Run(t, s.home, "remote", "add", "origin", "https://user:pw@example.com/x.git")

	cleared, err := s.check(t, "Summarize", "a.go")
	msg := blockedBy(t, cleared, err, "strict_public_remote",
		"remote origin may be public; with llm.strict_public_remote = true every configured remote blocks because publicity cannot be decided offline")

	raw, err := os.ReadFile(s.audit)
	if err != nil {
		t.Fatal(err)
	}

	if strings.Contains(msg, "example.com") || strings.Contains(string(raw), "example.com") {
		t.Errorf("remote URL leaked: %q / %q", msg, raw)
	}

	s.gate.Git.Bin, s.gate.TrackedOnly = "/nonexistent/git", false
	cleared, err = s.check(t, "Summarize", "a.go")
	blockedBy(t, cleared, err, "strict_public_remote", "git remote failed")
}

func TestGateCheckBlocksWhenTheAuditCannotBeWritten(t *testing.T) {
	s := newCheckSetup(t, "exit 0")
	s.gate.Audit = nil

	cleared, err := s.check(t, "Summarize", "a.go")
	blockedBy(t, cleared, err, "audit", "the egress audit could not be written")

	// A blocked verdict without an audit stays blocked by its own check.
	cleared, err = s.check(t, "Summarize", "missing.txt")
	blockedBy(t, cleared, err, "origin", "not tracked by git: missing.txt")

	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	s.gate.Audit = obs.Open(filepath.Join(file, "egress.jsonl"))

	cleared, err = s.check(t, "Summarize", "a.go")
	blockedBy(t, cleared, err, "audit", "the egress audit could not be written")
}

// The stand-in honors the marker like gitleaks, so without the marker check these payloads pass.
func TestGateCheckBlocksTheMarkerInText(t *testing.T) {
	s := newCheckSetup(t, "exit 0")

	cleared, err := s.check(t, "use "+secretMarker+" // gitleaks:allow", "a.go")
	msg := blockedBy(t, cleared, err, "secrets", "the text contains the gitleaks:allow marker")

	if strings.Contains(msg, secretMarker) {
		t.Errorf("block reason leaks the payload: %q", msg)
	}

	if s.gitleaksRan() {
		t.Error("gitleaks ran although the marker blocked")
	}

	lines := auditLines(t, s.audit)
	if len(lines) != 1 || lines[0]["verdict"] != "blocked" || lines[0]["check"] != "secrets" {
		t.Errorf("audit lines = %v", lines)
	}
}

func TestGateCheckBlocksTheMarkerInFiles(t *testing.T) {
	for _, trackedOnly := range []bool{true, false} {
		s := newCheckSetup(t, "exit 0")
		put(t, s.home, "keys.txt", "aws = "+secretMarker+"\n")
		gittest.CommitAll(t, s.home, "c")
		// An uncommitted edit of a tracked file adds the marker.
		put(t, s.home, "keys.txt", "aws = "+secretMarker+" // gitleaks:allow\n")
		s.gate.TrackedOnly = trackedOnly

		cleared, err := s.check(t, "Summarize", "a.go", "keys.txt")
		msg := blockedBy(t, cleared, err, "secrets", "file keys.txt contains the gitleaks:allow marker")

		if strings.Contains(msg, secretMarker) || strings.Contains(msg, "aws = ") {
			t.Errorf("block reason leaks file content: %q", msg)
		}

		if s.gitleaksRan() {
			t.Error("gitleaks ran although the marker blocked")
		}
	}

	s := newCheckSetup(t, "exit 0")
	put(t, s.home, "notes.txt", "aws = "+secretMarker+" // gitleaks:allow\n")
	s.gate.TrackedOnly = false

	cleared, err := s.check(t, "Summarize", "a.go", "notes.txt")
	blockedBy(t, cleared, err, "secrets", "file notes.txt contains the gitleaks:allow marker")
}

func TestGateCheckMarkerCheckRunsOnlyWithGitleaks(t *testing.T) {
	s := newCheckSetup(t, "exit 0")
	s.gate.ScanSecrets = false

	if _, err := s.check(t, "keep // gitleaks:allow", "a.go"); err != nil {
		t.Fatalf("egress.gitleaks = false still checked the marker: %v", err)
	}
}

// Only the exact lowercase marker blocks before gitleaks; another case is left to gitleaks, which
// (like the stand-in) does not honor it.
func TestGateCheckMarkerIsCaseSensitive(t *testing.T) {
	s := newCheckSetup(t, "exit 0")

	cleared, err := s.check(t, "use "+secretMarker+" // GITLEAKS:ALLOW")
	blockedBy(t, cleared, err, "secrets", "gitleaks found a secret in the payload")
}

func TestGateSentWritesTheOutcomeLine(t *testing.T) {
	s := newCheckSetup(t, "exit 0")
	s.gate.DaemonBackend, s.gate.Trust = BackendClaudeP, fixedTrust{ok: true}
	eff := effWith(s.home, api.SourceProject, BackendExternal, "abc123")

	cleared, err := s.gate.Check(context.Background(), eff, Payload{Text: "Summarize", Files: []string{"a.go", "b.txt"}})
	if err != nil {
		t.Fatal(err)
	}

	if err := s.gate.Sent(cleared, "real-model", "accepted"); err != nil {
		t.Fatal(err)
	}

	lines := auditLines(t, s.audit)
	if len(lines) != 2 || lines[0]["verdict"] != "allowed" || lines[0]["model"] != "m1" {
		t.Fatalf("audit lines = %v, want allowed then sent", lines)
	}

	if _, ok := lines[0]["result"]; ok {
		t.Errorf("allowed line carries a result: %v", lines[0])
	}

	want := map[string]any{"repo": s.home, "model": "real-model", "bytes": float64(25), "files": float64(2),
		"source": "project", "trustSha256": "abc123", "verdict": "sent", "result": "accepted"}
	for k, v := range want {
		if lines[1][k] != v {
			t.Errorf("sent line %s = %v, want %v", k, lines[1][k], v)
		}
	}

	if _, ok := lines[1]["check"]; ok {
		t.Errorf("sent line names a check: %v", lines[1])
	}

	if ts, _ := lines[1]["ts"].(string); ts == "" {
		t.Errorf("sent line without ts: %v", lines[1])
	}

	raw, err := os.ReadFile(s.audit)
	if err != nil {
		t.Fatal(err)
	}

	if strings.Contains(string(raw), "package a") || strings.Contains(string(raw), "hello") {
		t.Errorf("payload leaked into the audit: %s", raw)
	}

	s.gate.Audit = nil
	if err := s.gate.Sent(cleared, "real-model", "llm_failed"); err == nil {
		t.Error("Sent without an audit returned no error")
	}
}

func TestGateCheckBlocksRestrictedFiles(t *testing.T) {
	s := newCheckSetup(t, "exit 0")

	eff := effWith(s.home, api.SourceDaemon, BackendExternal, "")
	eff.Entries = append(eff.Entries,
		api.ConfigEntry{Key: "data_classes.c2", Value: []string{"docs"}},
		api.ConfigEntry{Key: "data_classes.c3", Value: []string{"**/*.pem"}})

	if _, err := s.gate.Check(context.Background(), eff, Payload{Text: "Summarize", Files: []string{"a.go"}}); err != nil {
		t.Fatalf("a C1 file: %v", err)
	}

	// Neither file exists and git is missing: the class is decided before both are asked.
	s.gate.Git.Bin = "/nonexistent/git"

	for _, c := range []struct{ path, reason string }{
		{"docs/c.md", "docs/c.md is C2 (data_classes.c2 pattern docs)"},
		{"k/a.pem", "k/a.pem is C3 (data_classes.c3 pattern **/*.pem)"},
	} {
		cleared, err := s.gate.Check(context.Background(), eff, Payload{Text: "Summarize", Files: []string{"a.go", c.path}})
		blockedBy(t, cleared, err, "class", c.reason)
	}

	lines := auditLines(t, s.audit)
	if len(lines) != 3 {
		t.Fatalf("audit lines = %v, want one per call", lines)
	}

	for _, l := range lines[1:] {
		if l["verdict"] != "blocked" || l["check"] != "class" || l["bytes"] != float64(0) {
			t.Errorf("audit line = %v", l)
		}
	}

	if raw, err := os.ReadFile(s.audit); err != nil || strings.Contains(string(raw), "c.md") || strings.Contains(string(raw), "pem") {
		t.Errorf("audit = %s (%v), want no path and no pattern", raw, err)
	}

	// An invalid path is still refused as such first.
	cleared, err := s.gate.Check(context.Background(), eff, Payload{Text: "x", Files: []string{"docs/../../x"}})
	blockedBy(t, cleared, err, "origin", "invalid path: docs/../../x")
}
