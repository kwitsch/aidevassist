package projcfg

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/proc"
)

const (
	// nameLimit is the length of the longest name of a listing. The search looks at no longer path.
	nameLimit = 4096
	// entryLimit is the length of the longest entry with such a name: "<mode> <hash> <stage>\t<name>" with
	// a hash of SHA-256. It has room for the slash of a repository too.
	entryLimit = 6 + 1 + 64 + 1 + 1 + 1 + nameLimit
	// nameCost is what a name takes in memory besides its bytes.
	nameCost = 16
	// messageLimit bounds what is kept of stderr.
	messageLimit = 4096
	// listingGrace is short: git ls-files writes nothing that it would have to clean up.
	listingGrace = 100 * time.Millisecond
)

// listingRoom bounds the names of one listing, which are in memory, each with its cost. Only tests
// change it.
var listingRoom = 128 << 20

var (
	errTooManyNames = errors.New("too many names")
	errCutOff       = errors.New("the output was cut off")
)

// Listing returns the files below dir that git does not ignore, tracked or not, and the directories
// of submodules and nested repositories, all relative to dir. A symbolic link and a tracked file
// that was deleted are among the files, and an unmerged file is there once per stage. A name of more
// than nameLimit bytes is left out. Only ctx limits the time of the call, and listingRoom its memory.
func (g ExecGit) Listing(ctx context.Context, dir string) (files, repos []string, err error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, listingError(ctx, err, "")
	}

	run, stop := context.WithCancel(ctx)
	defer stop()

	names := &nameList{room: listingRoom, stop: stop}

	var message head

	cmd := proc.Command(ctx, g.Bin, "-C", dir, "-c", "core.fsmonitor=false", "ls-files", "-z", "--stage", "--cached", "--others", "--exclude-standard")
	// A listing starts nothing: no fetch of a missing object, no transport and no program of core.fsmonitor.
	cmd.Env = proc.Env("LC_ALL=C", "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=")
	cmd.Stdout, cmd.Stderr = names, &message
	// A descendant that keeps the pipes open must not hold Wait back for longer once git has exited.
	cmd.WaitDelay = time.Second

	if err := proc.Start(cmd); err != nil {
		return nil, nil, listingError(ctx, err, "")
	}

	err = proc.Wait(run, cmd, listingGrace)

	// A descendant can outlive a git that ended by itself.
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)

	switch {
	case err == nil:
		err = names.end() // the last entry can lack its NUL
	case errors.Is(err, exec.ErrWaitDelay):
		// git exited cleanly, but its output was not read to the end in time: something else holds the pipe,
		// or this process stood still. A part of the list must not look like the whole one.
		err = errCutOff
	}

	if names.room < 0 {
		err = errTooManyNames // and not how git ended after that
	}

	if err != nil {
		return nil, nil, listingError(ctx, err, message.kept.String())
	}

	return names.files, names.repos, nil
}

// listingError is short, because a gap has little room: the cause and the first line of stderr, not the
// command line.
func listingError(ctx context.Context, err error, message string) error {
	if stopped := ctx.Err(); stopped != nil {
		return fmt.Errorf("git ls-files: %w", stopped)
	}

	if _, ok := errors.AsType[*exec.ExitError](err); ok {
		if line, _, _ := strings.Cut(strings.TrimSpace(message), "\n"); line != "" {
			return fmt.Errorf("git ls-files: %w: %s", err, line)
		}
	}

	return fmt.Errorf("git ls-files: %w", err)
}

// nameList takes the output of git ls-files -z --stage and keeps the names only. It never holds more
// than one entry besides them.
type nameList struct {
	files, repos []string

	room  int    // the bytes that further names may take, below 0 after one too many
	stop  func() // ends git after that
	entry []byte // the start of an entry whose NUL has not come
	long  bool   // the entry is longer than entryLimit, and its rest is dropped
}

// Write implements io.Writer. Its error ends the reading.
func (l *nameList) Write(p []byte) (int, error) {
	size := len(p)

	for {
		part, rest, whole := bytes.Cut(p, []byte{0})

		if l.long = l.long || len(l.entry)+len(part) > entryLimit; !l.long {
			l.entry = append(l.entry, part...)
		}

		if !whole {
			return size, nil
		}

		if err := l.end(); err != nil {
			l.stop()

			return 0, err
		}

		p = rest
	}
}

// end adds the entry that was read, if there is one, and makes room for the next.
func (l *nameList) end() error {
	entry, long := l.entry, l.long
	l.entry, l.long = l.entry[:0], false

	if long || len(entry) == 0 {
		return nil
	}

	mode, name, tracked := stageEntry(entry)
	repo := tracked && string(mode) == gitlink

	if !tracked {
		name, repo = bytes.CutSuffix(entry, []byte("/"))
	}

	if len(name) > nameLimit {
		return nil
	}

	if l.room -= len(name) + nameCost; l.room < 0 {
		return errTooManyNames
	}

	// The string is a copy, so that a name does not keep its entry in memory.
	if repo {
		l.repos = append(l.repos, string(name))
	} else {
		l.files = append(l.files, string(name))
	}

	return nil
}

// gitlink is the mode of a submodule in the index.
const gitlink = "160000"

// stageEntry reads "<mode> <hash> <stage>\t<name>", the form of a tracked entry; ok is false for any
// other one, which is the name of something untracked.
func stageEntry(entry []byte) (mode, name []byte, ok bool) {
	info, name, ok := bytes.Cut(entry, []byte("\t"))
	mode, rest, _ := bytes.Cut(info, []byte(" "))
	hash, stage, _ := bytes.Cut(rest, []byte(" "))

	ok = ok && len(mode) == 6 && len(bytes.Trim(mode, "01234567")) == 0 &&
		(len(hash) == 40 || len(hash) == 64) && len(bytes.Trim(hash, "0123456789abcdef")) == 0 &&
		len(stage) == 1 && len(bytes.Trim(stage, "0123")) == 0

	return mode, name, ok
}

// head keeps the first messageLimit bytes and drops the rest. The buffer is not embedded: with its
// ReadFrom a reader would go around Write.
type head struct{ kept bytes.Buffer }

func (h *head) Write(p []byte) (int, error) {
	h.kept.Write(p[:min(messageLimit-h.kept.Len(), len(p))])

	return len(p), nil
}
