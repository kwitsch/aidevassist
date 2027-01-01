package child

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/record/recordtest"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/sched"
)

func script(t *testing.T, body string) string {
	t.Helper()

	bin := filepath.Join(t.TempDir(), "bin")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	return bin
}

func process(bin string, out *bytes.Buffer) Process {
	return Process{Name: "opencode", Bin: bin, Env: os.Environ(), Stdin: "the prompt", Stdout: out, Limit: sched.New(1), Grace: 200 * time.Millisecond}
}

func TestRunGivesTheChildItsInput(t *testing.T) {
	var out bytes.Buffer

	p := process(script(t, `echo "$(pwd) $1 $MARK $(cat)"`), &out)
	p.Dir, p.Args, p.Env = t.TempDir(), []string{"arg"}, append(p.Env, "MARK=m")

	dir, err := filepath.EvalSymlinks(p.Dir)
	if err != nil {
		t.Fatal(err)
	}

	if err := Run(context.Background(), p); err != nil || out.String() != dir+" arg m the prompt\n" {
		t.Errorf("out = %q, err = %v", out.String(), err)
	}
}

func TestRunErrors(t *testing.T) {
	for name, c := range map[string]struct{ bin, want string }{
		"start": {"/nonexistent/opencode", "starting opencode: "},
		"exit":  {script(t, "echo 'two  words' >&2; exit 3"), "opencode: exit status 3: two words"},
	} {
		err := Run(context.Background(), process(c.bin, &bytes.Buffer{}))
		if err == nil || !strings.HasPrefix(err.Error(), c.want) || errors.Is(err, ErrSlotWait) {
			t.Errorf("%s: err = %v, want %q", name, err, c.want)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	if err := Run(ctx, process(script(t, "exec sleep 30"), &bytes.Buffer{})); err != context.DeadlineExceeded { //nolint:errorlint // the error of the context itself is the contract
		t.Errorf("deadline: err = %v", err)
	}
}

func TestTheWaitForASlotHasAnErrorOfItsOwn(t *testing.T) {
	p := process("/nonexistent/opencode", &bytes.Buffer{})

	release, err := p.Limit.Acquire(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	err = Run(ctx, p)
	if !errors.Is(err, ErrSlotWait) || !errors.Is(err, context.DeadlineExceeded) || err.Error() != "waiting for a opencode child: context deadline exceeded" {
		t.Errorf("err = %v", err)
	}
}

func TestPrepareRunsBeforeTheStart(t *testing.T) {
	dir := t.TempDir()

	var out bytes.Buffer

	p := process(script(t, "cat prepared"), &out)
	p.Dir = dir
	p.Prepare = func(context.Context) error { return os.WriteFile(filepath.Join(dir, "prepared"), []byte("yes"), 0o600) }

	if err := Run(context.Background(), p); err != nil || out.String() != "yes" {
		t.Errorf("out = %q, err = %v", out.String(), err)
	}

	failed := errors.New("not prepared")
	p = process("/nonexistent/opencode", &out)
	p.Prepare = func(context.Context) error { return failed }

	// Its error is the result, no process starts, and the slot is free again.
	for range 2 {
		if err := Run(context.Background(), p); err != failed { //nolint:errorlint // the error of Prepare as it is
			t.Errorf("err = %v", err)
		}
	}
}

func TestStep(t *testing.T) {
	got := recordtest.Run(t, func(ctx context.Context) {
		Step(ctx, []string{"run"}, "in", "out", 5*time.Millisecond, errors.New("broken"))
	}).Kind("child")

	if len(got) != 1 || got[0]["stdin"] != "in" || got[0]["stdout"] != "out" || got[0]["error"] != "broken" || got[0]["ms"] != float64(5) {
		t.Errorf("steps = %v", got)
	}
}

func TestFindings(t *testing.T) {
	got, err := Findings("opencode", "Here:\n{\"findings\":[{\"path\":\"a.go\",\"line\":3}]}\nDone.")
	if err != nil || len(got) != 1 || got[0].Path != "a.go" || got[0].Line != 3 {
		t.Errorf("findings = %+v, %v", got, err)
	}

	for _, answer := range []string{"", "no object", "{}", "}{"} {
		if _, err := Findings("opencode", answer); err == nil || err.Error() != "opencode's answer holds no findings object" {
			t.Errorf("%q: err = %v", answer, err)
		}
	}
}

func TestConceptPromptNamesTheTools(t *testing.T) {
	p := ConceptPrompt("Read and Glob", "the task", "the question")

	for _, want := range []string{"Use Read and Glob. Never quote source", "findings", "task: the task\n", "question: the question\n"} {
		if !strings.Contains(p, want) {
			t.Errorf("the prompt lacks %q: %s", want, p)
		}
	}
}

func TestTailAndLimited(t *testing.T) {
	if got := Tail(" a\n b "); got != ": a b" {
		t.Errorf("Tail = %q", got)
	}

	if got := Tail(strings.Repeat("x", 200)); got != ": "+strings.Repeat("x", 120) {
		t.Errorf("Tail of a long text = %q", got)
	}

	var l Limited

	if n, err := l.Write(make([]byte, MaxOutput+5)); n != MaxOutput+5 || err != nil || l.Len() != 1048576 {
		t.Errorf("Write = %d, %v; %d bytes kept", n, err, l.Len())
	}
}

// os/exec copies the pipes with io.Copy, which bypasses Write when the writer has a ReadFrom.
func TestRunCutsTheOutputOfAChild(t *testing.T) {
	var out Limited

	flood := fmt.Sprintf("head -c %d /dev/zero | tr '\\0' x", MaxOutput+100000)
	p := process(script(t, flood+"; "+flood+" >&2"), nil)
	p.Stdout = &out

	if err := Run(context.Background(), p); err != nil || out.Len() != MaxOutput {
		t.Errorf("%d bytes kept, want %d; err = %v", out.Len(), MaxOutput, err)
	}
}
