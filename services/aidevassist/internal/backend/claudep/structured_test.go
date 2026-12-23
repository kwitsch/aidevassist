package claudep

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/sched"
)

// decideFake writes a claude stand-in for decision runs into its own directory: it records every
// argument on its own line (file args), its working directory, the number of entries there, the
// decision marker and CLAUDECODE (file log), and its stdin (file stdin), then runs body.
func decideFake(t *testing.T, body string) (bin, dir string) {
	t.Helper()

	dir = t.TempDir()
	bin = filepath.Join(dir, "claude")
	script := "#!/bin/sh\n" +
		"for a in \"$@\"; do printf 'arg=%s\\n' \"$a\"; done > " + filepath.Join(dir, "args") + "\n" +
		"{ echo \"cwd=$(pwd)\"; echo \"entries=$(ls -A | wc -l | tr -d ' ')\"; echo \"child=$AIDEVASSIST_DECIDE_CHILD\"; echo \"claudecode=${CLAUDECODE-unset}\"; } > " + filepath.Join(dir, "log") + "\n" +
		"cat > " + filepath.Join(dir, "stdin") + "\n" +
		body + "\n"

	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	return bin, dir
}

// decideArgs returns the arguments the stand-in was started with.
func decideArgs(t *testing.T, dir string) []string {
	t.Helper()

	raw, err := os.ReadFile(filepath.Join(dir, "args"))
	if err != nil {
		t.Fatal(err)
	}

	var out []string

	for line := range strings.SplitSeq(strings.TrimSuffix(string(raw), "\n"), "\n") {
		out = append(out, strings.TrimPrefix(line, "arg="))
	}

	return out
}

// logValue returns the value of key=value in the stand-in's log.
func logValue(t *testing.T, dir, key string) string {
	t.Helper()

	raw, err := os.ReadFile(filepath.Join(dir, "log"))
	if err != nil {
		t.Fatal(err)
	}

	for line := range strings.SplitSeq(string(raw), "\n") {
		if v, ok := strings.CutPrefix(line, key+"="); ok {
			return v
		}
	}

	t.Fatalf("log lacks %s:\n%s", key, raw)

	return ""
}

// waitFile waits until path exists.
func waitFile(t *testing.T, path string) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)

	for {
		if _, err := os.Stat(path); err == nil {
			return
		}

		if time.Now().After(deadline) {
			t.Fatalf("%s never appeared", path)
		}

		time.Sleep(10 * time.Millisecond)
	}
}

const decided = `{"type":"result","is_error":false,"result":"","structured_output":{"answers":{"q0":{"type":"noul","noul":0.9}}}}`

func TestStructuredRunsAnIsolatedChild(t *testing.T) {
	if EnvDecideChild != "AIDEVASSIST_DECIDE_CHILD" {
		t.Fatalf("EnvDecideChild = %q", EnvDecideChild)
	}

	t.Setenv("CLAUDECODE", "1")

	bin, dir := decideFake(t, "cat <<'EOF'\n"+decided+"\nEOF")

	got, err := runner(bin).Structured(context.Background(), "sys", "Text:\nhello", []byte(`{"type":"object"}`))
	if err != nil {
		t.Fatal(err)
	}

	if string(got) != `{"answers":{"q0":{"type":"noul","noul":0.9}}}` {
		t.Errorf("structured output = %s", got)
	}

	want := []string{"-p", "--output-format", "json", "--json-schema", `{"type":"object"}`, "--system-prompt", "sys",
		"--no-session-persistence", "--strict-mcp-config", "--setting-sources=", "--tools=",
		"--model", "haiku", "--max-budget-usd", "0.25"}
	if args := decideArgs(t, dir); !slices.Equal(args, want) {
		t.Errorf("argv = %q\nwant   %q", args, want)
	}

	cwd := logValue(t, dir, "cwd")
	if !strings.HasPrefix(filepath.Base(cwd), "aidevassist-decide-") {
		t.Errorf("cwd = %s, want a fresh aidevassist-decide- directory", cwd)
	}

	if n := logValue(t, dir, "entries"); n != "0" {
		t.Errorf("cwd held %s entries, want an empty directory", n)
	}

	if _, err := os.Stat(cwd); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("cwd %s still exists after the run (%v)", cwd, err)
	}

	if v := logValue(t, dir, "child"); v != "1" {
		t.Errorf("AIDEVASSIST_DECIDE_CHILD = %q, want 1", v)
	}

	if v := logValue(t, dir, "claudecode"); v != "unset" {
		t.Errorf("CLAUDECODE = %q, want it removed", v)
	}

	stdin, err := os.ReadFile(filepath.Join(dir, "stdin"))
	if err != nil || string(stdin) != "Text:\nhello" {
		t.Errorf("stdin = %q (%v), want the user prompt", stdin, err)
	}
}

func TestStructuredWithoutModelAndBudget(t *testing.T) {
	bin, dir := decideFake(t, "cat <<'EOF'\n"+decided+"\nEOF")
	r := &Runner{Bin: bin, Limit: sched.New(1), Grace: 200 * time.Millisecond}

	if _, err := r.Structured(context.Background(), "sys", "u", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}

	want := []string{"-p", "--output-format", "json", "--json-schema", `{}`, "--system-prompt", "sys",
		"--no-session-persistence", "--strict-mcp-config", "--setting-sources=", "--tools="}
	if args := decideArgs(t, dir); !slices.Equal(args, want) {
		t.Errorf("argv = %q\nwant   %q", args, want)
	}
}

func TestStructuredEnvelopeErrors(t *testing.T) {
	cases := map[string]struct{ body, want string }{
		"not json":    {`echo nonsense`, "claude answered something other than JSON"},
		"is_error":    {`echo '{"is_error":true,"result":"rate limited"}'`, "claude reported an error: rate limited"},
		"missing":     {`echo '{"is_error":false,"result":"done"}'`, "claude's answer holds no structured_output"},
		"null":        {`echo '{"is_error":false,"structured_output":null}'`, "claude's answer holds no structured_output"},
		"exit status": {`echo '{"structured_output":{}}'; exit 3`, "claude: exit status 3"},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			bin, _ := decideFake(t, c.body)

			_, err := runner(bin).Structured(context.Background(), "sys", "u", []byte(`{}`))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
}

func TestStructuredKillsTheChildAtTheDeadline(t *testing.T) {
	bin, dir := decideFake(t, `echo "pid=$$" >> "$(dirname "$0")/log"; exec sleep 30`)

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()

	start := time.Now()

	_, err := runner(bin).Structured(ctx, "sys", "u", []byte(`{}`))
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 3*time.Second {
		t.Fatalf("err = %v after %v, want a deadline error", err, time.Since(start))
	}

	pid, _ := strconv.Atoi(logValue(t, dir, "pid"))
	if pid <= 0 {
		t.Fatal("the child logged no pid")
	}

	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("child %d still runs (%v)", pid, err)
	}

	if _, err := os.Stat(logValue(t, dir, "cwd")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("temporary directory left behind (%v)", err)
	}
}

func TestStructuredWithoutTemporaryDirectoryStartsNoChild(t *testing.T) {
	bin, dir := decideFake(t, "cat <<'EOF'\n"+decided+"\nEOF")
	missing := filepath.Join(t.TempDir(), "missing")
	t.Setenv("TMPDIR", missing)

	_, err := runner(bin).Structured(context.Background(), "sys", "u", []byte(`{}`))
	if err == nil || !strings.HasPrefix(err.Error(), "temporary directory: ") {
		t.Fatalf("err = %v, want a temporary directory error", err)
	}

	if _, err := os.Stat(filepath.Join(dir, "args")); err == nil {
		t.Fatal("a child was started without a working directory")
	}
}

func TestAskAndStructuredShareTheSlots(t *testing.T) {
	limit := sched.New(1)

	askBin, askLog := fake(t, "sleep 1; cat <<'EOF'\n"+answer+"\nEOF")
	decideBin, dir := decideFake(t, "cat <<'EOF'\n"+decided+"\nEOF")
	asker := &Runner{Bin: askBin, Limit: limit, Grace: 200 * time.Millisecond}
	decider := &Runner{Bin: decideBin, Limit: limit, Grace: 200 * time.Millisecond}

	root := t.TempDir()
	done := make(chan error, 1)

	go func() {
		_, err := asker.Ask(context.Background(), root, "t", "q", nil)
		done <- err
	}()

	waitFile(t, askLog)

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()

	_, err := decider.Structured(ctx, "sys", "u", []byte(`{}`))
	if err == nil || !strings.Contains(err.Error(), "waiting for a claude child") {
		t.Fatalf("err = %v, want to wait for the slot the ask holds", err)
	}

	if _, err := os.Stat(filepath.Join(dir, "args")); err == nil {
		t.Fatal("the decision child ran while the ask held the only slot")
	}

	if err := <-done; err != nil {
		t.Fatalf("ask: %v", err)
	}
}
