package proc

import (
	"os/exec"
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

func TestStartReportsMissingBinary(t *testing.T) {
	if err := Start(exec.Command("/nonexistent/bin")); err == nil {
		t.Fatal("want an error for a missing binary")
	}
}
