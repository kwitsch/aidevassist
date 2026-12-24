// Package proc starts child processes so that they end with the daemon.
package proc

import (
	"context"
	"os/exec"
	"runtime"
	"syscall"
	"time"
)

// spawner starts child processes from one OS thread that never exits. Pdeathsig fires when the
// thread that started the child exits, and a goroutine may run on a thread that the runtime retires.
type spawner struct{ jobs chan func() }

var spawn = func() *spawner {
	s := &spawner{jobs: make(chan func())}

	go func() {
		runtime.LockOSThread()

		for job := range s.jobs {
			job()
		}
	}()

	return s
}()

// Start runs cmd in its own process group, to be ended with the daemon: SIGTERM if the daemon dies.
func (s *spawner) start(cmd *exec.Cmd) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGTERM}

	errc := make(chan error, 1)
	s.jobs <- func() { errc <- cmd.Start() }

	return <-errc
}

// killGroup ends the process group of cmd: SIGTERM, then SIGKILL after grace.
func killGroup(cmd *exec.Cmd, exited <-chan struct{}, grace time.Duration) {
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

// Command returns a command for Start that has the values of ctx and does not end with it. Its
// owner ends it with KillGroup or EndGroup, which signal the whole process group and leave it a
// grace; exec.CommandContext with ctx itself would kill the child alone, at once.
func Command(ctx context.Context, name string, args ...string) *exec.Cmd {
	return exec.CommandContext(context.WithoutCancel(ctx), name, args...)
}

// Start runs cmd in its own process group with Pdeathsig, from the thread that never exits.
func Start(cmd *exec.Cmd) error { return spawn.start(cmd) }

// KillGroup ends the process group of a started cmd: SIGTERM, then SIGKILL after grace.
func KillGroup(cmd *exec.Cmd, exited <-chan struct{}, grace time.Duration) {
	killGroup(cmd, exited, grace)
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
