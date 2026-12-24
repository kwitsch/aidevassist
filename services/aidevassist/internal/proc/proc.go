// Package proc starts child processes so that they end with the daemon.
package proc

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"syscall"
	"time"
)

// jobs are run on one OS thread that never exits. Pdeathsig fires when the thread that started the
// child exits, and a goroutine may run on a thread that the runtime retires.
var jobs = func() chan func() {
	jobs := make(chan func())

	go func() {
		runtime.LockOSThread()

		for job := range jobs {
			job()
		}
	}()

	return jobs
}()

// Env is the whole environment of a child: PATH and HOME of this process, then extra. No other
// variable of this process reaches the child, so GIT_DIR and its like cannot redirect it.
func Env(extra ...string) []string {
	return append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}, extra...)
}

// Command returns a command for Start that has the values of ctx and does not end with it. Its
// owner ends it with KillGroup or EndGroup, which signal the whole process group and leave it a
// grace; exec.CommandContext with ctx itself would kill the child alone, at once.
func Command(ctx context.Context, name string, args ...string) *exec.Cmd {
	return exec.CommandContext(context.WithoutCancel(ctx), name, args...)
}

// Start runs cmd in its own process group, from the thread that never exits, to be ended with the
// daemon: Pdeathsig sends it SIGTERM if the daemon dies.
func Start(cmd *exec.Cmd) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGTERM}

	errc := make(chan error, 1)
	jobs <- func() { errc <- cmd.Start() }

	return <-errc
}

// Wait waits for a started cmd and returns the error of cmd.Wait. When ctx ends first it ends the
// process group with KillGroup and returns ctx.Err().
func Wait(ctx context.Context, cmd *exec.Cmd, grace time.Duration) error {
	var (
		exited = make(chan struct{})
		err    error
	)

	go func() { err = cmd.Wait(); close(exited) }()

	select {
	case <-exited:
		return err
	case <-ctx.Done():
		KillGroup(cmd, exited, grace)

		return ctx.Err()
	}
}

// KillGroup ends the process group of a started cmd: SIGTERM, then SIGKILL after grace.
func KillGroup(cmd *exec.Cmd, exited <-chan struct{}, grace time.Duration) {
	pgid := cmd.Process.Pid

	_ = syscall.Kill(-pgid, syscall.SIGTERM)

	select {
	case <-exited:
	case <-time.After(grace):
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		<-exited
	}

	// Children that ignored SIGTERM and outlived their parent.
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
}

// EndGroup ends the process group of a started cmd and gives every process of it the grace: SIGTERM,
// then SIGKILL once the group is still not empty after grace. KillGroup waits for cmd only.
func EndGroup(cmd *exec.Cmd, exited <-chan struct{}, grace time.Duration) {
	pgid := cmd.Process.Pid

	_ = syscall.Kill(-pgid, syscall.SIGTERM)

	for deadline := time.Now().Add(grace); syscall.Kill(-pgid, 0) == nil && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
	}

	_ = syscall.Kill(-pgid, syscall.SIGKILL)
	<-exited
}
