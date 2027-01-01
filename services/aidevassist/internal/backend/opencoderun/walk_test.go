package opencoderun

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/child"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/nofollow"
)

// tree is a new directory with the entries: a value that starts with "-> " is the target of a link,
// any other one the content of a file.
func tree(t *testing.T, entries map[string]string) string {
	t.Helper()

	root := t.TempDir()

	for name, content := range entries {
		at := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
			t.Fatal(err)
		}

		var err error
		if target, link := strings.CutPrefix(content, "-> "); link {
			err = os.Symlink(target, at)
		} else {
			err = os.WriteFile(at, []byte(content), 0o600)
		}

		if err != nil {
			t.Fatal(err)
		}
	}

	return root
}

// denied returns the resources of the read deny rules of the child, in their order.
func (f fake) denied(t *testing.T) []string {
	t.Helper()

	var out []string

	for _, p := range f.agent(t).Permissions {
		if p.Action == "read" && p.Effect == "deny" {
			out = append(out, p.Resource)
		}
	}

	return out
}

// below returns what denies the paths and everything below them.
func below(paths ...string) []string {
	var out []string
	for _, p := range paths {
		out = append(out, p, p+"/**")
	}

	return out
}

// generate runs a reading child in root and returns what it must not read.
func generate(t *testing.T, root string, deny ...string) []string {
	t.Helper()

	f := answering(t, "x")
	if _, err := runner(f).Generate(context.Background(), root, "x", deny); err != nil {
		t.Fatal(err)
	}

	return f.denied(t)
}

// refused fails unless a reading child in root is refused before it starts, and returns why.
func refused(t *testing.T, root string) error {
	t.Helper()

	f := answering(t, "x")

	_, err := runner(f).Generate(context.Background(), root, "x", nil)
	if err == nil || f.ran() || errors.Is(err, child.ErrSlotWait) {
		t.Fatalf("err = %v, ran %v", err, f.ran())
	}

	return err
}

func limit(t *testing.T, n int) {
	t.Helper()

	old := entryLimit
	entryLimit = n

	t.Cleanup(func() { entryLimit = old })
}

func TestEveryLinkIsDenied(t *testing.T) {
	root := tree(t, map[string]string{
		"docs/notes.md":      "-> ../../outside/cred.txt",
		"dirlink":            "-> ../outside",
		"broken":             "-> nowhere",
		"inside":             "-> docs",
		"file":               "-> plain.txt",
		"node_modules/p/dep": "-> ../../docs",
		".git/hooks/link":    "-> ../../docs",
		"sub/.git/link":      "-> ../../docs",
		"plain.txt":          "x",
	})
	want := below("broken", "dirlink", "docs/notes.md", "file", "inside", "node_modules/p/dep")

	f := answering(t, "x")
	if _, err := runner(f).Generate(context.Background(), root, "x", nil); err != nil {
		t.Fatal(err)
	}

	if got := f.denied(t); !slices.Equal(got, want) {
		t.Errorf("Generate: %q, want %q", got, want)
	}

	f = answering(t, `{"findings":[]}`)
	if _, err := runner(f).Ask(context.Background(), root, "t", "q", []string{"secrets"}); err != nil {
		t.Fatal(err)
	}

	if got := f.denied(t); !slices.Equal(got, append(below("secrets"), want...)) {
		t.Errorf("Ask: %q", got)
	}

	f = answering(t, "x")
	if _, err := runner(f).Consult(context.Background(), child.Consult{Dir: root, MaxTurns: 2, Schema: []byte("{}")}); err != nil {
		t.Fatal(err)
	}

	if got := f.denied(t); !slices.Equal(got, want) {
		t.Errorf("Consult: %q, want %q", got, want)
	}

	// The root may be a link: it is where the child runs.
	if got := generate(t, filepath.Join(tree(t, map[string]string{"root": "-> " + root}), "root")); !slices.Equal(got, want) {
		t.Errorf("linked root: %q, want %q", got, want)
	}
}

// opencode adds the instruction files of the directories above a file that a child reads, whatever
// the read rules say about them.
func TestAnInstructionFileThatIsNotForTheChildDeniesItsDirectory(t *testing.T) {
	root := tree(t, map[string]string{
		"AGENTS.md":          "root",
		"CLAUDE.md":          "-> AGENTS.md",
		"a/AGENTS.md":        "confidential",
		"b/AGENTS.md":        "ordinary",
		"b/CLAUDE.md":        "ordinary",
		"c/agents.MD":        "-> ../b/AGENTS.md",
		"d/Claude.md":        "-> nowhere",
		"conf/sub/CLAUDE.md": "under a denied directory",
		"e/AGENTS.md/x":      "a directory of that name",
		"f/notes.md":         "x",
	})
	deny := []string{"a/AGENTS.md", "conf"}

	want := append(denyResources(deny), below("CLAUDE.md", "a", "c", "c/agents.MD", "conf/sub", "d", "d/Claude.md")...)
	if got := generate(t, root, deny...); !slices.Equal(got, want) {
		t.Errorf("denied = %q, want %q", got, want)
	}

	// The one in the root is not loaded, so it does not close the root.
	if got := generate(t, tree(t, map[string]string{"AGENTS.md": "x"}), "AGENTS.md"); !slices.Equal(got, below("AGENTS.md")) {
		t.Errorf("root: %q", got)
	}
}

// opencode expands ~ and $HOME at the start of a read resource, and replaces {env:...} and
// {file:...} in the text of a configuration file. A name or a pattern must not change its rule by that.
func TestNamesCannotWeakenARule(t *testing.T) {
	root := tree(t, map[string]string{
		"~/l":        "-> x",
		"$HOME":      "-> x",
		"$HOMEr":     "-> x",
		"a*?b":       "-> x",
		"bad\xffend": "-> x",
		"{env:HOME}": "-> x",
		"{file:x}":   "-> x",
	})

	f := answering(t, "x")
	if _, err := runner(f).Generate(context.Background(), root, "x", []string{"~", "$HOME/keys"}); err != nil {
		t.Fatal(err)
	}

	want := append([]string{"?", "?/**", "?HOME/keys", "?HOME/keys/**"},
		below("?HOME", "$HOMEr", "a*?b", "bad*end", "{env:HOME}", "{file:x}", "?/l")...)
	if got := f.denied(t); !slices.Equal(got, want) {
		t.Errorf("denied = %q, want %q", got, want)
	}

	raw := f.file(t, "config")
	if strings.Contains(raw, "{env:") || strings.Contains(raw, "{file:") {
		t.Errorf("config = %s", raw)
	}

	system := `keep {env:HOME} and \{file:/etc/hostname} as they are`

	f = answering(t, "{}")
	if _, err := runner(f).Structured(context.Background(), system, "u", []byte("{}")); err != nil {
		t.Fatal(err)
	}

	var cfg fileConfig
	if err := json.Unmarshal([]byte(f.file(t, "config")), &cfg); err != nil || cfg.Agents["aidevassist"].System != system || strings.Contains(f.file(t, "config"), "{env:") {
		t.Errorf("config = %s, %v", f.file(t, "config"), err)
	}
}

func TestADirectoryThatCannotBeOpenedIsDenied(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root opens every directory")
	}

	root := tree(t, map[string]string{"locked/link": "-> x", "open/link": "-> x"})
	locked := filepath.Join(root, "locked")

	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })

	if got, want := generate(t, root), below("locked", "open/link"); !slices.Equal(got, want) {
		t.Errorf("denied = %q, want %q", got, want)
	}
}

// failing makes every open of the directory name fail with err.
func failing(t *testing.T, name string, err error) {
	t.Helper()

	old := nofollow.Openat
	nofollow.Openat = func(fd int, path string, flags int, mode uint32) (int, error) {
		if path == name {
			return -1, err
		}

		return old(fd, path, flags, mode)
	}

	t.Cleanup(func() { nofollow.Openat = old })
}

func TestTheWalkFailsClosed(t *testing.T) {
	root := tree(t, map[string]string{"sub/link": "-> x"})

	for name, err := range map[string]error{"no handle": syscall.EMFILE, "broken": syscall.EIO, "replaced": syscall.ENOTDIR} {
		t.Run(name, func(t *testing.T) {
			failing(t, "sub", err)

			if got := refused(t, root); !errors.Is(got, err) {
				t.Errorf("err = %v, want %v", got, err)
			}
		})
	}

	t.Run("vanished", func(t *testing.T) {
		failing(t, "sub", syscall.ENOENT)

		if got := generate(t, root); len(got) != 0 {
			t.Errorf("denied = %q", got)
		}
	})

	t.Run("the root is no directory", func(t *testing.T) {
		_ = refused(t, filepath.Join(tree(t, map[string]string{"file": "x"}), "file"))
	})

	t.Run("the root cannot be listed", func(t *testing.T) {
		failing(t, ".", syscall.EACCES)
		_ = refused(t, root)
	})
}

// after is a context that ends after n looks at it.
type after struct {
	context.Context
	n int
}

func (a *after) Err() error {
	if a.n--; a.n < 0 {
		return context.Canceled
	}

	return nil
}

func TestTheWalkObeysTheContext(t *testing.T) {
	entries := map[string]string{}
	for i := range 20 {
		entries[strconv.Itoa(i)+"/link"] = "-> x"
	}

	ctx := &after{Context: context.Background(), n: 5}
	if paths, err := unsafePaths(ctx, tree(t, entries), nil); !errors.Is(err, context.Canceled) || paths != nil || ctx.n < -2 {
		t.Errorf("paths %q, err %v, %d looks left", paths, err, ctx.n)
	}
}

func TestATreeOverTheEntryLimitIsRefused(t *testing.T) {
	limit(t, 3)

	if got := generate(t, tree(t, map[string]string{"a/b": "x", "c": "x"})); len(got) != 0 {
		t.Errorf("denied = %q", got)
	}

	err := refused(t, tree(t, map[string]string{"a/b": "x", "c": "x", "d": "x"}))
	if want := "opencode: checking the working tree for the child: it holds more than 3 entries, too many to look for links"; err.Error() != want {
		t.Errorf("err = %v", err)
	}
}

func TestStructuredDoesNotWalk(t *testing.T) {
	limit(t, -1) // every walk fails, also one of an empty directory

	if _, err := runner(answering(t, "{}")).Structured(context.Background(), "s", "u", []byte("{}")); err != nil {
		t.Errorf("Structured: %v", err)
	}

	_ = refused(t, t.TempDir())
}

// The walk runs once the slot is held: as little time as possible lies between it and the child.
func TestNoWalkWithoutASlot(t *testing.T) {
	limit(t, -1)

	r := runner(answering(t, "x"))

	release, err := r.Limit.Acquire(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	if _, err := r.Generate(ctx, t.TempDir(), "x", nil); !errors.Is(err, child.ErrSlotWait) {
		t.Errorf("err = %v", err)
	}
}
