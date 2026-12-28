package projcfg

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// listingLimit ends a listing that hangs, long after every bound of a test.
const listingLimit = 20 * time.Second

// lowerListingRoom sets the bound of the names for one test.
func lowerListingRoom(t *testing.T, to int) {
	t.Helper()

	before := listingRoom
	listingRoom = to

	t.Cleanup(func() { listingRoom = before })
}

// readPID returns the process id that a script wrote.
func readPID(t *testing.T, file string) int {
	t.Helper()

	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}

	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}

	return pid
}

// cancelOnceWritten ends a context a moment after a script has written its process id.
func cancelOnceWritten(ctx context.Context, cancel context.CancelFunc, file string) {
	for ctx.Err() == nil {
		time.Sleep(50 * time.Millisecond)

		if info, err := os.Stat(file); err == nil && info.Size() > 0 {
			time.Sleep(50 * time.Millisecond)
			cancel()
		}
	}
}

// eventually waits for a state that other processes and goroutines reach soon after a listing.
func eventually(t *testing.T, what string, reached func() bool) {
	t.Helper()

	for end := time.Now().Add(5 * time.Second); !reached(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Errorf("%s", what)

			return
		}
	}
}

// Whatever git does, the listing ends soon, and neither a process nor a goroutine stays behind.
func TestNothingOfAListingStaysBehind(t *testing.T) {
	const names = `printf 'a.txt\0last'; `

	for name, c := range map[string]struct {
		script string
		cancel bool   // the context ends while git runs
		want   string // the error
	}{
		"writes without end": {
			script: "yes n | tr '\\n' '\\0'\nexec sleep 30",
			want:   "git ls-files: too many names",
		},
		"writes one name without end": {
			script: "yes n | tr -d '\\n'\nexec sleep 30",
			cancel: true, want: "git ls-files: context canceled",
		},
		"writes messages without end": {
			script: "yes n >&2\nexec sleep 30",
			cancel: true, want: "git ls-files: context canceled",
		},
		"does not end": {
			script: names + "sleep 30",
			cancel: true, want: "git ls-files: context canceled",
		},
		// It cannot be told from a list whose rest was not read in time.
		"a child holds the pipes": {
			script: names + "sleep 30 &",
			want:   "git ls-files: the output was cut off",
		},
		"a child holds no pipe": {script: names + "sleep 30 >/dev/null 2>&1 &"},
		"a child holds the pipes after a failure": {
			script: "echo 'fatal: first' >&2; sleep 30 &\nexit 128",
			want:   "git ls-files: exit status 128: fatal: first",
		},
	} {
		t.Run(name, func(t *testing.T) {
			lowerListingRoom(t, 1<<20)

			ctx, cancel := context.WithTimeout(context.Background(), listingLimit)
			defer cancel()

			pid := filepath.Join(t.TempDir(), "pid")
			before := runtime.NumGoroutine()
			start := time.Now()

			if c.cancel {
				go cancelOnceWritten(ctx, cancel, pid)
			}

			files, repos, err := fakeGit(t, "trap '' TERM PIPE\necho $$ >'"+pid+"'\n"+c.script).Listing(ctx, t.TempDir())

			if took := time.Since(start); took > listingLimit/2 {
				t.Errorf("the listing took %s", took)
			}

			switch {
			case c.want == "":
				if err != nil || !slices.Equal(files, []string{"a.txt", "last"}) || repos != nil {
					t.Errorf("Listing = %q, %q, %v; want both names", files, repos, err)
				}
			case err == nil || err.Error() != c.want || files != nil || repos != nil || errors.Is(err, context.Canceled) != c.cancel:
				t.Errorf("Listing = %d files, %d repositories, %v; want %q", len(files), len(repos), err, c.want)
			}

			group := readPID(t, pid)
			t.Cleanup(func() { _ = syscall.Kill(-group, syscall.SIGKILL) })

			eventually(t, "a process stayed behind", func() bool { return errors.Is(syscall.Kill(-group, 0), syscall.ESRCH) })
			eventually(t, "a goroutine stayed behind", func() bool { return runtime.NumGoroutine() <= before })
		})
	}
}

// A process that leaves the group of git cannot be ended with it, but it holds nobody back. Whether the
// list is complete is not known then, so it is an error and never a part of the names.
func TestAProcessOutsideTheGroupDoesNotHoldAListing(t *testing.T) {
	pid := filepath.Join(t.TempDir(), "pid")
	g := fakeGit(t, "setsid sleep 60 &\necho $! >'"+pid+"'\nprintf 'a.txt\\0last'")

	ctx, cancel := context.WithTimeout(context.Background(), listingLimit)
	defer cancel()

	before := runtime.NumGoroutine()

	files, _, err := g.Listing(ctx, t.TempDir())

	t.Cleanup(func() { _ = syscall.Kill(readPID(t, pid), syscall.SIGKILL) })

	if err == nil || err.Error() != "git ls-files: the output was cut off" || files != nil {
		t.Errorf("Listing = %q, %v; want an error and no names", files, err)
	}

	eventually(t, "a goroutine stayed behind", func() bool { return runtime.NumGoroutine() <= before })
}

func TestTheNamesOfAListingAreBounded(t *testing.T) {
	const hash = "0123456789012345678901234567890123456789"

	long := strings.Repeat("l", 4096)
	out := filepath.Join(t.TempDir(), "out")

	// Of the names of 4,097 bytes and more none is kept or counted.
	entries := []string{
		"100644 " + hash + " 0\ttracked", "160000 " + hash + " 0\tsub", "nested/", "new", long, "100644 " + hash + " 0\t" + long, long + "/",
		long + "l", "100644 " + hash + " 0\t" + long + "l", long + "l/", strings.Repeat("x", 1<<20), "last",
	}
	if err := os.WriteFile(out, []byte(strings.Join(entries, "\x00")), 0o600); err != nil {
		t.Fatal(err)
	}

	wantFiles, wantRepos := []string{"tracked", "new", long, long, "last"}, []string{"sub", "nested", long}

	room := 0
	for _, name := range slices.Concat(wantFiles, wantRepos) {
		room += len(name) + 16
	}

	g := fakeGit(t, "exec cat '"+out+"'")

	lowerListingRoom(t, room)

	files, repos, err := g.Listing(context.Background(), t.TempDir())
	if err != nil || !slices.Equal(files, wantFiles) || !slices.Equal(repos, wantRepos) {
		t.Errorf("at the bound: %d files, %d repositories, %v; want %d and %d", len(files), len(repos), err, len(wantFiles), len(wantRepos))
	}

	listingRoom = room - 1

	if files, repos, err = g.Listing(context.Background(), t.TempDir()); err == nil || err.Error() != "git ls-files: too many names" || files != nil || repos != nil {
		t.Errorf("beyond the bound: %d files, %d repositories, %v; want too many names", len(files), len(repos), err)
	}
}

func TestTheMessageOfAListingIsBounded(t *testing.T) {
	_, _, err := fakeGit(t, "head -c 1000000 /dev/zero | tr '\\0' x >&2; exit 128").Listing(context.Background(), t.TempDir())
	if err == nil || !strings.HasPrefix(err.Error(), "git ls-files: exit status 128: xxx") || len(err.Error()) > 5000 {
		t.Errorf("err = %.100v, want the start of the message", err)
	}
}

// The output comes in pieces that end anywhere.
func TestAListingInPieces(t *testing.T) {
	const output = "160000 0123456789012345678901234567890123456789 0\tsub\x00a b\x00\x00nested/\x00tab\tname\x00last"

	for size := 1; size <= len(output); size++ {
		names := &nameList{room: 1000}

		for piece := range slices.Chunk([]byte(output), size) {
			if n, err := names.Write(piece); n != len(piece) || err != nil {
				t.Fatalf("Write = %d, %v", n, err)
			}
		}

		if err := names.end(); err != nil {
			t.Fatal(err)
		}

		if !slices.Equal(names.files, []string{"a b", "tab\tname", "last"}) || !slices.Equal(names.repos, []string{"sub", "nested"}) {
			t.Errorf("pieces of %d bytes: %q, %q", size, names.files, names.repos)
		}
	}
}

// Of an entry that never ends nothing piles up.
func TestALongEntryIsNotKept(t *testing.T) {
	names := &nameList{room: 1000}

	for range 1000 {
		if _, err := names.Write(bytes.Repeat([]byte("x"), 1000)); err != nil {
			t.Fatal(err)
		}
	}

	if cap(names.entry) > 4*entryLimit {
		t.Errorf("%d bytes are held", cap(names.entry))
	}
}
