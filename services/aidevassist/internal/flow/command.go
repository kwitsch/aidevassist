package flow

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/proc"
)

// maxTail is the size of the end of the output a failure carries.
const maxTail = 4000

// limits are the bounds of a run no caller can change; tests use smaller ones.
type limits struct {
	grace   time.Duration // between SIGTERM and SIGKILL
	output  int           // bytes of output per command in the evidence file
	command int           // bytes of a format command and the file names of one run
}

// output writes the first bytes of a command's output to w, counts the rest and keeps the end. It
// never refuses a write, so that the command runs to its end; err holds the first error of w.
type output struct {
	w       io.Writer
	limit   int
	tail    int // bytes of the end that are kept; 0: maxTail
	kept    int
	last    byte // last byte kept
	dropped int64
	end     []byte
	err     error
}

func (o *output) Write(p []byte) (int, error) {
	keep := p[:min(len(p), o.limit-o.kept)]
	o.kept += len(keep)
	o.dropped += int64(len(p) - len(keep))

	if len(keep) > 0 {
		o.last = keep[len(keep)-1]

		if o.err == nil {
			_, o.err = o.w.Write(keep)
		}
	}

	// The end is cut back once it holds twice what is kept: a cut at every write would copy the whole
	// end for each piece of a long stream.
	o.end = append(o.end, p...)
	if size := cmp.Or(o.tail, maxTail); len(o.end) > 2*size {
		o.end = append(o.end[:0], o.end[len(o.end)-size:]...)
	}

	return len(p), nil
}

// text returns the end of the output without the rest of a character that was cut in two.
func (o *output) text() string {
	end := o.end

	if size := cmp.Or(o.tail, maxTail); len(end) >= size {
		end = end[len(end)-size:]

		for i := 0; i < utf8.UTFMax-1 && !utf8.RuneStart(end[0]); i++ {
			end = end[1:]
		}
	}

	return string(end)
}

// commandResult is what became of one command.
type commandResult struct {
	exit        *int // nil when the command did not end by itself
	timedOut    bool
	interrupted bool
	ms          int64
	tail        string
	err         error // why the command could not be started
}

// shellQuote quotes arg as one word of a shell.
func shellQuote(arg string) string {
	return "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
}

// runCommand runs command with bash in root, in a process group of its own, and writes it with its
// output and exit code to evidence. args are its positional parameters: data that the shell never
// reads as text of the command. Whatever is left of the group ends with the command, so that nothing
// changes the tree later. An error means that evidence could not be written.
func runCommand(
	ctx context.Context, bash, root, command string, timeout time.Duration, lim limits, evidence io.Writer, args ...string,
) (commandResult, error) {
	var line strings.Builder

	fmt.Fprintf(&line, "$ %s\n", command)

	if len(args) > 0 {
		line.WriteString(`# "$@":`)

		for _, arg := range args {
			line.WriteString(" " + shellQuote(arg))
		}

		line.WriteString("\n")
	}

	if _, err := io.WriteString(evidence, line.String()); err != nil {
		return commandResult{}, fmt.Errorf("write the evidence file: %w", err)
	}

	out := &output{w: evidence, limit: lim.output}

	// The word after the command is $0: the shell, as it is in a call without parameters.
	cmd := proc.Command(ctx, bash, append([]string{"-c", command, bash}, args...)...)
	cmd.Dir = root

	started := time.Now()
	res := wait(ctx, cmd, out, timeout, lim.grace)
	res.ms = time.Since(started).Milliseconds()
	res.tail = out.text()

	end := "not started"

	switch {
	case res.interrupted:
		end = "interrupted"
	case res.timedOut:
		end = "timeout"
	case res.exit != nil:
		end = strconv.Itoa(*res.exit)
	}

	note := ""
	if out.kept > 0 && out.last != '\n' {
		note = "\n"
	}

	if out.dropped > 0 {
		note += fmt.Sprintf("[%d bytes dropped]\n", out.dropped)
	}

	err := out.err
	if err == nil {
		_, err = fmt.Fprintf(evidence, "%sexit=%s\n", note, end)
	}

	if err != nil {
		return res, fmt.Errorf("write the evidence file: %w", err)
	}

	return res, nil
}

// wait starts cmd with its output going to out, and returns when its process group has ended. stderr
// goes to out too, unless the caller set cmd.Stderr.
func wait(ctx context.Context, cmd *exec.Cmd, out io.Writer, timeout, grace time.Duration) commandResult {
	var res commandResult

	// A pipe of its own: exec would close its pipe a moment after bash ends, and a child that is still
	// cleaning up would die of SIGPIPE.
	pr, pw, err := os.Pipe()
	if err != nil {
		res.err = err

		return res
	}

	defer func() { _ = pr.Close() }()

	cmd.Stdout = pw
	if cmd.Stderr == nil {
		cmd.Stderr = pw
	}

	res.err = proc.Start(cmd)
	_ = pw.Close() // the child has its own copy

	if res.err != nil {
		return res
	}

	copied := make(chan struct{})

	// The only error is that of the deferred or the early Close; out takes every write.
	go func() { _, _ = io.Copy(out, pr); close(copied) }()

	var (
		exited  = make(chan struct{})
		waitErr error
	)

	go func() { waitErr = cmd.Wait(); close(exited) }()

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case <-exited:
	case <-timer.C:
		res.timedOut = true
	case <-ctx.Done():
		res.interrupted = true
	}

	// Both return after exited.
	if res.timedOut || res.interrupted {
		proc.EndGroup(cmd, exited, grace)
	} else {
		// bash does not wait for a process substitution, which may still be writing.
		select {
		case <-copied:
		case <-time.After(time.Second):
		}

		proc.KillGroup(cmd, exited, grace)
	}

	// A process that left the group may keep the pipe open; it must not hold the run back.
	select {
	case <-copied:
	case <-time.After(time.Second):
		_ = pr.Close()
		<-copied
	}

	if res.timedOut || res.interrupted {
		return res
	}

	// The state, not the error of Wait, is the verdict: Wait fails for every exit code but 0.
	if cmd.ProcessState == nil {
		res.err = errors.Join(errors.New("the command has no exit status"), waitErr)

		return res
	}

	code := exitStatus(cmd.ProcessState)
	res.exit = &code

	return res
}

// exitStatus reports a death by signal as a shell does: 128 + signal.
func exitStatus(state *os.ProcessState) int {
	if ws, ok := state.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}

	return state.ExitCode()
}
