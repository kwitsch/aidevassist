package claudep

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/sched"
)

// fake writes a stand-in for the claude binary: a shell script that records how it was started
// and prints body.
func fake(t *testing.T, body string) (bin, log string) {
	t.Helper()

	dir := t.TempDir()
	log = filepath.Join(dir, "log")
	bin = filepath.Join(dir, "claude")
	script := "#!/bin/sh\n{ echo \"cwd=$(pwd)\"; echo \"depth=$EXPLORE_DEPTH\"; echo \"args=$*\"; echo \"stdin=$(cat)\"; } > " + log + "\n" + body + "\n"

	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	return bin, log
}

func runner(bin string) *Runner {
	return &Runner{Bin: bin, Model: "haiku", BudgetUSD: 0.25, Limit: sched.New(2), Grace: 200 * time.Millisecond}
}

const answer = `{"type":"result","is_error":false,"result":"{\"findings\":[{\"path\":\"a/b.go\",\"line\":12,\"role\":\"entry\",\"symbol\":\"Run\"},{\"path\":\"c.go\",\"line\":3}]}"}`

func TestAskStartsClaudeInRootWithDepthAndParsesFindings(t *testing.T) {
	root := t.TempDir()
	bin, logf := fake(t, "cat <<'EOF'\n"+answer+"\nEOF")

	got, err := runner(bin).Ask(context.Background(), root, "find the login path", "where is login handled", nil)
	if err != nil {
		t.Fatal(err)
	}

	if len(got) != 2 || got[0].Path != "a/b.go" || got[0].Line != 12 || got[0].Symbol != "Run" || got[1].Path != "c.go" {
		t.Fatalf("findings = %+v", got)
	}

	raw, _ := os.ReadFile(logf)
	log := string(raw)

	resolved, _ := filepath.EvalSymlinks(root)

	for _, want := range []string{"cwd=" + resolved, "depth=1", "-p", "--model haiku", "--output-format json", "--no-session-persistence", "--max-budget-usd 0.25", "task: find the login path", "question: where is login handled"} {
		if !strings.Contains(log, want) {
			t.Errorf("log lacks %q:\n%s", want, log)
		}
	}

	if strings.Contains(log, "find the login path") && strings.Contains(strings.SplitN(log, "stdin=", 2)[0], "find the login path") {
		t.Errorf("task text must go through stdin, not the command line:\n%s", log)
	}
}

func TestAskToleratesProseAroundJSON(t *testing.T) {
	bin, _ := fake(t, `printf '%s' '{"result":"Here you go:\n{\"findings\":[{\"path\":\"x.go\",\"line\":1}]}\nDone."}'`)

	got, err := runner(bin).Ask(context.Background(), t.TempDir(), "t", "q", nil)
	if err != nil || len(got) != 1 || got[0].Path != "x.go" {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestAskErrors(t *testing.T) {
	cases := map[string]string{
		"not json":     `echo nonsense`,
		"is_error":     `echo '{"is_error":true,"result":"rate limited"}'`,
		"no findings":  `echo '{"result":"I could not tell."}'`,
		"exit status":  `echo '{"result":"{}"}'; exit 3`,
		"empty answer": `true`,
	}

	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			bin, _ := fake(t, body)

			if _, err := runner(bin).Ask(context.Background(), t.TempDir(), "t", "q", nil); err == nil {
				t.Fatal("want an error")
			}
		})
	}
}

// Ask words an error that claude reported like Generate, Structured and Consult do.
func TestAskNamesTheErrorClaudeReported(t *testing.T) {
	bin, _ := fake(t, `echo '{"is_error":true,"result":"rate limited"}'`)

	_, err := runner(bin).Ask(context.Background(), t.TempDir(), "t", "q", nil)
	if err == nil || err.Error() != "claude reported an error: rate limited" {
		t.Fatalf("err = %v, want the reported error after one colon", err)
	}
}

func TestAskMissingBinary(t *testing.T) {
	if _, err := runner("/nonexistent/claude").Ask(context.Background(), t.TempDir(), "t", "q", nil); err == nil {
		t.Fatal("want an error")
	}
}

func TestAskStopsChildOnTimeout(t *testing.T) {
	bin, _ := fake(t, "sleep 30")
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)

	defer cancel()

	start := time.Now()
	_, err := runner(bin).Ask(ctx, t.TempDir(), "t", "q", nil)

	if err == nil || time.Since(start) > 3*time.Second {
		t.Fatalf("err = %v after %v", err, time.Since(start))
	}
}

func TestLimitSharesChildren(t *testing.T) {
	// One slot: the second ask waits for the first and gives up with its context.
	bin, _ := fake(t, "sleep 0.5; echo '"+strings.ReplaceAll(answer, "'", "")+"'")
	r := runner(bin)
	r.Limit = sched.New(1)

	var wg sync.WaitGroup

	errs := make([]error, 2)

	for i := range errs {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			defer cancel()

			_, errs[i] = r.Ask(ctx, t.TempDir(), "t", "q", nil)
		})
	}

	wg.Wait()

	if errs[0] == nil && errs[1] == nil {
		t.Fatal("both asks ran at once with one slot")
	}
}

func TestPromptNamesNoTools(t *testing.T) {
	p := prompt("task", "question")

	if !strings.Contains(p, "findings") || !strings.Contains(p, "Never quote source") {
		t.Fatalf("prompt = %q", p)
	}
}

// run adds its own variable to a copy: a caller's slice with room to spare stays as it was.
func TestRunLeavesTheCallersEnvironmentAlone(t *testing.T) {
	bin, _ := fake(t, "true")

	env := make([]string, 1, 4)
	env[0] = "PATH=" + os.Getenv("PATH")

	if _, err := runner(bin).run(context.Background(), t.TempDir(), env, nil, ""); err != nil {
		t.Fatal(err)
	}

	if spare := env[:2][1]; spare != "" {
		t.Errorf("run wrote %q behind the caller's environment", spare)
	}
}

// A call that never got a child slot says nothing about claude: callers must be able to tell it
// from a child that failed.
func TestWaitForASlotIsToldApartFromAFailedChild(t *testing.T) {
	bin, log := fake(t, "exit 1")
	r := runner(bin)
	r.Limit = sched.New(1)

	release, err := r.Limit.Acquire(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	_, err = r.Ask(ctx, t.TempDir(), "t", "q", nil)
	if !errors.Is(err, ErrSlotWait) || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("no free slot: err = %v, want ErrSlotWait with the deadline", err)
	}

	if _, statErr := os.Stat(log); statErr == nil {
		t.Error("a child was started without a slot")
	}

	release()

	if _, err = r.Ask(context.Background(), t.TempDir(), "t", "q", nil); err == nil || errors.Is(err, ErrSlotWait) {
		t.Errorf("failed child: err = %v, want an error that is not ErrSlotWait", err)
	}
}

// A descendant that keeps the output pipes open must not hold the answer of a child that has exited.
func TestRunDoesNotWaitForDescendantsThatKeepThePipes(t *testing.T) {
	bin, _ := fake(t, "sleep 6 &\necho '"+strings.ReplaceAll(answer, "'", "")+"'")

	start := time.Now()

	got, err := runner(bin).Ask(context.Background(), t.TempDir(), "t", "q", nil)
	if err != nil || len(got) != 2 {
		t.Fatalf("findings %v, err %v: want the answer of the child that exited cleanly", got, err)
	}

	if took := time.Since(start); took > 4*time.Second {
		t.Errorf("the answer took %v: the call waited for a descendant of the child", took)
	}
}
