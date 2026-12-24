package proc

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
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
