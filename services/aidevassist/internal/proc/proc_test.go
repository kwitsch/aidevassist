package proc

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"
)

func TestStartPutsChildInItsOwnGroupAndKillGroupEndsIt(t *testing.T) {
	cmd := exec.Command("sleep", "30")
	if err := Start(cmd); err != nil {
		t.Fatal(err)
	}

	pgid, err := syscall.Getpgid(cmd.Process.Pid)
	if err != nil || pgid != cmd.Process.Pid {
		t.Fatalf("pgid = %d, %v; want the child's own pid %d", pgid, err, cmd.Process.Pid)
	}

	exited := make(chan struct{})

	go func() { _ = cmd.Wait(); close(exited) }()

	KillGroup(cmd, exited, time.Second)

	select {
	case <-exited:
	default:
		t.Fatal("child still running after KillGroup")
	}
}

func TestEndGroupWaitsForTheWholeGroup(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "done")
	cmd := exec.Command("bash", "-c", `bash -c 'trap "sleep 0.5; echo > $0; exit" TERM; echo ready; while :; do sleep 0.05; done' "$0" && true`, marker)

	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}

	if err := Start(cmd); err != nil {
		t.Fatal(err)
	}

	if _, err := out.Read(make([]byte, 6)); err != nil {
		t.Fatal(err)
	}

	exited := make(chan struct{})

	go func() { _ = cmd.Wait(); close(exited) }()

	EndGroup(cmd, exited, 8*time.Second)

	if _, err := os.Stat(marker); err != nil {
		t.Errorf("the child was killed while it cleaned up: %v", err)
	}
}

func TestStartReportsMissingBinary(t *testing.T) {
	if err := Start(exec.Command("/nonexistent/bin")); err == nil {
		t.Fatal("want an error for a missing binary")
	}
}

// A command of Command starts and runs on after its context has ended: only its owner ends it.
func TestCommandDoesNotEndWithItsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	cmd := Command(ctx, "sleep", "30")
	if err := Start(cmd); err != nil {
		t.Fatal(err)
	}

	exited := make(chan struct{})

	go func() { _ = cmd.Wait(); close(exited) }()

	select {
	case <-exited:
		t.Fatal("the command ended with its context")
	case <-time.After(100 * time.Millisecond):
	}

	KillGroup(cmd, exited, time.Second)
}

// The environment of a child is fixed: variables of the caller, such as GIT_DIR, must not reach it.
func TestEnvIsPathAndHomeThenExtra(t *testing.T) {
	t.Setenv("PATH", "/usr/bin:/bin")
	t.Setenv("HOME", "/home/someone")
	t.Setenv("GIT_DIR", "/elsewhere")

	want := []string{"PATH=/usr/bin:/bin", "HOME=/home/someone", "LC_ALL=C", "A=b"}
	if got := Env("LC_ALL=C", "A=b"); !slices.Equal(got, want) {
		t.Errorf("Env = %q, want %q", got, want)
	}

	if got := Env(); !slices.Equal(got, want[:2]) {
		t.Errorf("Env() = %q, want %q", got, want[:2])
	}
}

func TestWaitReturnsTheExitOfTheCommand(t *testing.T) {
	cmd := exec.Command("sh", "-c", "exit 0")
	if err := Start(cmd); err != nil {
		t.Fatal(err)
	}

	if err := Wait(context.Background(), cmd, time.Second); err != nil {
		t.Errorf("exit 0: err = %v", err)
	}

	cmd = exec.Command("sh", "-c", "exit 3")
	if err := Start(cmd); err != nil {
		t.Fatal(err)
	}

	err := Wait(context.Background(), cmd, time.Second)
	if exit, ok := errors.AsType[*exec.ExitError](err); !ok || exit.ExitCode() != 3 {
		t.Errorf("exit 3: err = %v, want an exit error with code 3", err)
	}
}

func TestWaitEndsTheGroupWhenItsContextEnds(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	// The child ignores SIGTERM, so only the SIGKILL after the grace ends it.
	cmd := exec.Command("sh", "-c", `trap "" TERM; sleep 30 & wait`)
	if err := Start(cmd); err != nil {
		t.Fatal(err)
	}

	start := time.Now()

	if err := Wait(ctx, cmd, 100*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want context.DeadlineExceeded", err)
	}

	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("Wait took %s", took)
	}

	if cmd.ProcessState == nil {
		t.Error("the command was not waited for")
	}

	// The grandchild is killed too; its new parent reaps it a moment later.
	for end := time.Now().Add(5 * time.Second); syscall.Kill(-cmd.Process.Pid, 0) == nil; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the process group is still there")
		}
	}
}
