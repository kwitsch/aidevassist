package cbm

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// GitStamper derives a Stamp from git: the HEAD commit and the modified and untracked files.
// Outside a repository the stamp is constant: nothing can tell that the tree changed.
type GitStamper struct{ Bin string }

// Stamp implements Stamper.
func (g GitStamper) Stamp(ctx context.Context, root string) (Stamp, error) {
	head, err := g.run(ctx, root, "rev-parse", "HEAD")
	if err != nil {
		return Stamp{Key: "nogit"}, nil //nolint:nilerr // not a repository, or no commit yet
	}

	st := Stamp{}

	if ct, err := g.run(ctx, root, "log", "-1", "--format=%ct"); err == nil {
		if sec, perr := strconv.ParseInt(strings.TrimSpace(ct), 10, 64); perr == nil {
			st.Newest = time.Unix(sec, 0)
		}
	}

	status, err := g.run(ctx, root, "status", "--porcelain=v1", "-z", "--untracked-files=normal")
	if err != nil {
		return Stamp{}, fmt.Errorf("git status: %w", err)
	}

	h := sha256.New()
	h.Write([]byte(strings.TrimSpace(head)))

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

func (g GitStamper) run(ctx context.Context, root string, args ...string) (string, error) {
	var out bytes.Buffer

	cmd := exec.CommandContext(ctx, g.Bin, append([]string{"-C", root}, args...)...)
	cmd.Stdout = &out

	if err := cmd.Run(); err != nil {
		return "", err
	}

	return out.String(), nil
}
