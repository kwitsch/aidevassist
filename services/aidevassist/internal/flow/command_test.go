package flow

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

var testLimits = limits{grace: 300 * time.Millisecond, output: 1 << 20, command: 100_000}

// waitForFile returns the trimmed content of path once it is there, or "" after a deadline.
func waitForFile(path string) string {
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if data, err := os.ReadFile(path); err == nil && bytes.HasSuffix(data, []byte("\n")) {
			return strings.TrimSpace(string(data))
		}
	}

	return ""
}

// checkGone fails when the process still runs after a deadline. A zombie counts as gone.
func checkGone(t *testing.T, pid string) {
	t.Helper()

	if pid == "" {
		t.Fatal("the command wrote no process id")
	}

	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		data, err := os.ReadFile(filepath.Join("/proc", pid, "stat"))
		if err != nil {
			return
		}

		if i := bytes.LastIndexByte(data, ')'); i >= 0 && bytes.HasPrefix(data[i:], []byte(") Z")) {
			return
		}
	}

	t.Errorf("process %s is still alive", pid)
}

func TestRunCommand(t *testing.T) {
	cases := []struct {
		name, command string
		exit          int
		evidence      string // after the line of the command
		tail          string
	}{
		{"one stream", "echo out; echo err >&2; echo end", 0, "out\nerr\nend\nexit=0\n", "out\nerr\nend\n"},
		{"failure without a line break", "printf x; exit 3", 3, "x\nexit=3\n", "x"},
		{"no output", "exit 1", 1, "exit=1\n", ""},
		{"death by signal", "kill -KILL $$", 137, "exit=137\n", ""},
		{"no stdin", "cat; echo done", 0, "done\nexit=0\n", "done\n"},
		{"unknown program", "missing-program-x 2>/dev/null", 127, "exit=127\n", ""},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var evidence bytes.Buffer

			res, err := runCommand(context.Background(), "bash", t.TempDir(), c.command, time.Minute, testLimits, &evidence)
			if err != nil || res.err != nil || res.exit == nil || *res.exit != c.exit || res.timedOut || res.interrupted {
				t.Fatalf("result = %+v, err = %v, want exit code %d", res, err, c.exit)
			}

			if want := "$ " + c.command + "\n" + c.evidence; evidence.String() != want {
				t.Errorf("evidence = %q, want %q", evidence.String(), want)
			}

			if res.tail != c.tail {
				t.Errorf("tail = %q, want %q", res.tail, c.tail)
			}
		})
	}
}

// Parameters are data: the shell does not read them as text of the command, and $0 stays the shell.
func TestRunCommandPassesParameters(t *testing.T) {
	var evidence bytes.Buffer

	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatal(err)
	}

	const command = `printf '[%s]' "$0" "$#" "$@"`

	res, err := runCommand(context.Background(), bash, t.TempDir(), command, time.Minute, testLimits, &evidence, "a b", ";id", "$(id)", "q'q")
	if err != nil || res.exit == nil || *res.exit != 0 {
		t.Fatalf("result = %+v, err = %v", res, err)
	}

	want := "$ " + command + "\n# \"$@\": 'a b' ';id' '$(id)' 'q'\\''q'\n[" + bash + "][4][a b][;id][$(id)][q'q]\nexit=0\n"
	if evidence.String() != want {
		t.Errorf("evidence = %q, want %q", evidence.String(), want)
	}

	evidence.Reset()

	if _, err := runCommand(context.Background(), bash, t.TempDir(), command, time.Minute, testLimits, &evidence); err != nil {
		t.Fatal(err)
	}

	if want := "$ " + command + "\n[" + bash + "][0]\nexit=0\n"; evidence.String() != want {
		t.Errorf("without parameters: evidence = %q, want %q", evidence.String(), want)
	}
}

func TestRunCommandUsesTheRoot(t *testing.T) {
	root := t.TempDir()

	if _, err := runCommand(context.Background(), "bash", root, "echo x > here", time.Minute, testLimits, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(root, "here")); err != nil {
		t.Error(err)
	}
}

func TestRunCommandCapsTheOutput(t *testing.T) {
	var evidence bytes.Buffer

	lim := testLimits
	lim.output = 10

	res, err := runCommand(context.Background(), "bash", t.TempDir(), "printf abcdefgh; printf ijKLMNO", time.Minute, lim, &evidence)
	if err != nil || res.tail != "abcdefghijKLMNO" {
		t.Errorf("tail = %q, err = %v", res.tail, err)
	}

	if !strings.HasSuffix(evidence.String(), "\nabcdefghij\n[5 bytes dropped]\nexit=0\n") {
		t.Errorf("evidence = %q", evidence.String())
	}

	res, err = runCommand(context.Background(), "bash", t.TempDir(), "head -c 9000 /dev/zero | tr '\\0' a; echo END", time.Minute, lim, &bytes.Buffer{})
	if err != nil || len(res.tail) != maxTail || !strings.HasSuffix(res.tail, "aEND\n") {
		t.Errorf("tail has %d bytes, err = %v", len(res.tail), err)
	}
}

func TestOutputTailStartsWithAWholeCharacter(t *testing.T) {
	o := &output{w: &bytes.Buffer{}, limit: 1}

	if n, err := o.Write([]byte(strings.Repeat("ä", maxTail))); n != 2*maxTail || err != nil {
		t.Errorf("n = %d, err = %v", n, err)
	}

	if _, err := o.Write([]byte("x")); err != nil {
		t.Error(err)
	}

	if got := o.text(); !strings.HasPrefix(got, "ä") || !strings.HasSuffix(got, "äx") || len(got) > maxTail {
		t.Errorf("tail has %d bytes and starts with %q", len(got), got[:2])
	}
}

func TestOutputKeepsALongerTail(t *testing.T) {
	o := &output{w: io.Discard, tail: 3 * maxTail}

	// One byte more than whole characters, so that the kept end begins inside of one.
	for _, text := range []string{strings.Repeat("ä", 2*maxTail), "x"} {
		if n, err := o.Write([]byte(text)); n != len(text) || err != nil {
			t.Errorf("n = %d, err = %v", n, err)
		}
	}

	if got := o.text(); len(got) != 3*maxTail-1 || !strings.HasPrefix(got, "ä") || !strings.HasSuffix(got, "äx") {
		t.Errorf("tail has %d bytes, want %d that start with a whole character", len(got), 3*maxTail-1)
	}
}

// The end of a stream many times longer than the tail is the same for every size of the writes, and
// no more than twice the tail is held on the way.
func TestOutputKeepsTheEndOfALongStream(t *testing.T) {
	const size = 64

	for name, stream := range map[string]string{
		"cut at a character":     strings.Repeat("0123456789", 500) + "END",
		"cut inside a character": strings.Repeat("ä", 2500) + "x",
	} {
		want := stream[len(stream)-size:]
		for !utf8.RuneStart(want[0]) {
			want = want[1:]
		}

		for _, chunk := range []int{1, 7, size - 1, size, size + 1, 2*size + 1, 1000, len(stream)} {
			o := &output{w: io.Discard, tail: size}

			for rest := []byte(stream); len(rest) > 0; {
				n := min(chunk, len(rest))

				if written, err := o.Write(rest[:n]); written != n || err != nil {
					t.Fatalf("%s, writes of %d bytes: n = %d, err = %v", name, chunk, written, err)
				}

				if len(o.end) > 2*size {
					t.Fatalf("%s, writes of %d bytes: %d bytes are held, want at most %d", name, chunk, len(o.end), 2*size)
				}

				rest = rest[n:]
			}

			if got := o.text(); got != want {
				t.Errorf("%s, writes of %d bytes: tail = %q, want %q", name, chunk, got, want)
			}
		}
	}
}

func TestWaitKeepsAStderrOfTheCaller(t *testing.T) {
	const script = "echo out; echo err >&2"

	var stdout, stderr, merged bytes.Buffer

	cmd := exec.Command("sh", "-c", script)
	cmd.Stderr = &stderr

	if res := wait(context.Background(), cmd, &stdout, time.Minute, testLimits.grace); res.exit == nil || *res.exit != 0 {
		t.Fatalf("result = %+v, want exit code 0", res)
	}

	if stdout.String() != "out\n" || stderr.String() != "err\n" {
		t.Errorf("stdout = %q, stderr = %q, want them apart", stdout.String(), stderr.String())
	}

	if res := wait(context.Background(), exec.Command("sh", "-c", script), &merged, time.Minute, testLimits.grace); res.exit == nil || *res.exit != 0 {
		t.Fatalf("result = %+v, want exit code 0", res)
	}

	if merged.String() != "out\nerr\n" {
		t.Errorf("output = %q, want one stream", merged.String())
	}
}

func TestRunCommandTimeout(t *testing.T) {
	for name, command := range map[string]string{
		"grandchild":      "sleep 60 & echo $! > pid; wait",
		"ignores SIGTERM": "trap '' TERM; echo $$ > pid; while :; do sleep 0.05; done",
	} {
		t.Run(name, func(t *testing.T) {
			var evidence bytes.Buffer

			root := t.TempDir()

			res, err := runCommand(context.Background(), "bash", root, command, 2*time.Second, testLimits, &evidence)
			if err != nil || !res.timedOut || res.exit != nil || res.interrupted {
				t.Errorf("result = %+v, err = %v", res, err)
			}

			if !strings.HasSuffix(evidence.String(), "\nexit=timeout\n") {
				t.Errorf("evidence = %q", evidence.String())
			}

			checkGone(t, waitForFile(filepath.Join(root, "pid")))
		})
	}
}

// A child gets the whole grace to clean up, also when bash itself ends at once.
func TestRunCommandGivesChildrenTheGrace(t *testing.T) {
	root := t.TempDir()
	lim := testLimits
	lim.grace = 8 * time.Second

	command := `bash -c 'trap "sleep 1.5; echo cleaned; echo x > done; exit" TERM; echo $$ > pid; while :; do sleep 0.05; done' && true`

	var evidence bytes.Buffer

	res, err := runCommand(context.Background(), "bash", root, command, 2*time.Second, lim, &evidence)
	if err != nil || !res.timedOut {
		t.Fatalf("result = %+v, err = %v", res, err)
	}

	if _, err := os.Stat(filepath.Join(root, "done")); err != nil {
		t.Errorf("the child was killed while it cleaned up: %v", err)
	}

	if !strings.HasSuffix(evidence.String(), "cleaned\nexit=timeout\n") {
		t.Errorf("evidence = %q", evidence.String())
	}

	checkGone(t, waitForFile(filepath.Join(root, "pid")))
}

// bash does not wait for a process substitution; what it still writes must not be lost.
func TestRunCommandKeepsOutputOfProcessSubstitutions(t *testing.T) {
	var evidence bytes.Buffer

	command := "echo hi > >(sleep 0.2; sed s/^/x/)"

	res, err := runCommand(context.Background(), "bash", t.TempDir(), command, time.Minute, testLimits, &evidence)
	if err != nil || res.exit == nil || *res.exit != 0 {
		t.Fatalf("result = %+v, err = %v, want a pass", res, err)
	}

	if want := "$ " + command + "\nxhi\nexit=0\n"; evidence.String() != want || res.tail != "xhi\n" {
		t.Errorf("evidence = %q, tail = %q", evidence.String(), res.tail)
	}
}

func TestRunCommandEndsLeftoverChildren(t *testing.T) {
	root := t.TempDir()

	res, err := runCommand(context.Background(), "bash", root, "sleep 60 & echo $! > pid", time.Minute, testLimits, &bytes.Buffer{})
	if err != nil || res.exit == nil || *res.exit != 0 {
		t.Errorf("result = %+v, err = %v, want a pass", res, err)
	}

	checkGone(t, waitForFile(filepath.Join(root, "pid")))
}

func TestRunCommandInterrupted(t *testing.T) {
	var evidence bytes.Buffer

	root := t.TempDir()
	pid := filepath.Join(root, "pid")

	res, err := runCommand(endAt(t, pid), "bash", root, "echo $$ > pid; sleep 60", time.Minute, testLimits, &evidence)
	if err != nil || !res.interrupted || res.timedOut || res.exit != nil {
		t.Errorf("result = %+v, err = %v", res, err)
	}

	if !strings.HasSuffix(evidence.String(), "\nexit=interrupted\n") {
		t.Errorf("evidence = %q", evidence.String())
	}

	checkGone(t, waitForFile(pid))
}

func TestRunCommandNotStarted(t *testing.T) {
	var evidence bytes.Buffer

	res, err := runCommand(context.Background(), "/missing/bash", t.TempDir(), "true", time.Minute, testLimits, &evidence)
	if err != nil || res.err == nil || res.exit != nil {
		t.Errorf("result = %+v, err = %v", res, err)
	}

	if evidence.String() != "$ true\nexit=not started\n" {
		t.Errorf("evidence = %q", evidence.String())
	}
}

// fullDisk takes the first write only.
type fullDisk struct{ writes int }

func (f *fullDisk) Write(p []byte) (int, error) {
	if f.writes++; f.writes > 1 {
		return 0, errors.New("disk full")
	}

	return len(p), nil
}

func TestRunCommandReportsEvidenceErrors(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "marker")

	_, err := runCommand(context.Background(), "bash", t.TempDir(), "echo x; echo x > "+marker, time.Minute, testLimits, &fullDisk{})
	if err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Errorf("err = %v", err)
	}

	if _, err := os.Stat(marker); err != nil {
		t.Error("the command must run to its end")
	}

	if _, err := runCommand(context.Background(), "bash", t.TempDir(), "true", time.Minute, testLimits, &fullDisk{writes: 1}); err == nil {
		t.Error("a line that cannot be written must be an error")
	}
}
