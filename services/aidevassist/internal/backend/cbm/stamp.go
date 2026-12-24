package cbm

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/proc"
)

// GitStamper derives a Stamp from git: the HEAD commit and the modified and untracked files.
// Outside a repository the stamp is constant: nothing can tell that the tree changed.
type GitStamper struct{ Bin string }

// Stamp implements Stamper.
func (g GitStamper) Stamp(ctx context.Context, root string) (Stamp, error) {
	// --no-show-signature: with log.showSignature git prints the signature check before the format line.
	commit, logErr := g.run(ctx, root, "log", "-1", "--no-show-signature", "--format=%H %ct")
	if logErr != nil && !isExit(logErr) {
		return Stamp{}, fmt.Errorf("git log: %w", logErr)
	}

	// A git that ran and failed has no HEAD commit to name: the root is no repository, or the
	// repository has no commit yet. The status tells the two apart.
	commit = strings.TrimSpace(commit)
	head, ct, _ := strings.Cut(commit[strings.LastIndexByte(commit, '\n')+1:], " ")

	st := Stamp{}

	if sec, perr := strconv.ParseInt(ct, 10, 64); perr == nil {
		st.Newest = time.Unix(sec, 0)
	}

	// --no-optional-locks: reading the state must not take the lock of the index. Every untracked file
	// is listed: a new directory as one entry would keep its mtime when a file inside is rewritten.
	status, err := g.run(ctx, root, "--no-optional-locks", "status", "--porcelain=v1", "-z", "--untracked-files=all")
	if err != nil {
		if logErr != nil && isExit(err) {
			return Stamp{Key: "nogit"}, nil
		}

		return Stamp{}, fmt.Errorf("git status: %w", err)
	}

	h := sha256.New()
	h.Write([]byte(head))

	parts := strings.Split(status, "\x00")
	for i := 0; i < len(parts); i++ {
		e := parts[i]
		if len(e) < 4 {
			continue
		}

		if e[0] == 'R' || e[0] == 'C' || e[1] == 'R' || e[1] == 'C' {
			i++ // the origin of a rename follows as its own entry
		}

		path := e[3:]

		mt := int64(0)

		if fi, err := os.Lstat(filepath.Join(root, path)); err == nil {
			mt = fi.ModTime().UnixNano()
			if fi.ModTime().After(st.Newest) {
				st.Newest = fi.ModTime()
			}
		}

		fmt.Fprintf(h, "\x00%s\x00%d", e, mt)
	}

	st.Key = hex.EncodeToString(h.Sum(nil))[:16]

	return st, nil
}

// run returns what git prints. The error is an *exec.ExitError when git ran and failed, the error
// of ctx when that ended, and the start error otherwise.
func (g GitStamper) run(ctx context.Context, root string, args ...string) (string, error) {
	var out bytes.Buffer

	cmd := exec.CommandContext(ctx, g.Bin, append([]string{"-C", root}, args...)...)
	cmd.Stdout = &out
	// PATH and HOME only: GIT_DIR and its like of the daemon's environment must not redirect git.
	cmd.Env = proc.Env("LC_ALL=C")

	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}

		return "", err
	}

	return out.String(), nil
}

func isExit(err error) bool {
	_, ok := errors.AsType[*exec.ExitError](err)

	return ok
}
