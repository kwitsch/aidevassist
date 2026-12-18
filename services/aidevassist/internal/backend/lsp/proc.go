package lsp

import (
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

// start runs cmd in its own process group, to be ended with the daemon: SIGTERM if the daemon dies.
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
