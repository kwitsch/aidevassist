package flow

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/projcfg"
)

const (
	gitIdentity = "-c user.name=t -c user.email=t@example.com -c commit.gpgsign=false"
	// gitCommit starts a commit in a script of a test.
	gitCommit = "git " + gitIdentity + " commit -q "
)

func writeFile(t *testing.T, root, name, content string) {
	t.Helper()

	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, root, name string) string {
	t.Helper()

	data, err := os.ReadFile(filepath.Join(root, name))
	if err != nil {
		t.Fatal(err)
	}

	return string(data)
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()

	cmd := exec.Command("git", slices.Concat([]string{"-C", dir}, strings.Fields(gitIdentity), args)...)
	cmd.Env = gitEnv()

	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}

	return strings.TrimSpace(string(out))
}

// newRepo returns a repository on the branch main with one commit that holds files.
func newRepo(t *testing.T, files map[string]string) string {
	t.Helper()

	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	runGit(t, root, "init", "-q", "-b", "main")

	for name, content := range files {
		writeFile(t, root, name, content)
	}

	runGit(t, root, "add", "-A")
	runGit(t, root, "commit", "-q", "-m", "start")

	return root
}

func shell(t *testing.T, dir, script string) {
	t.Helper()

	cmd := exec.Command("bash", "-ec", script)
	cmd.Dir, cmd.Env = dir, gitEnv()

	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", script, err, out)
	}
}

// startTree is the tree as a run sees it right before its first command.
func startTree(t *testing.T, root string) *tree {
	t.Helper()

	tr := &tree{
		root: root, head: runGit(t, root, "rev-parse", "HEAD"), branch: "main",
		strayDir: filepath.Join(t.TempDir(), "stray"),
		restored: map[string]bool{}, stray: map[string]bool{},
	}
	if err := tr.remember(context.Background()); err != nil {
		t.Fatal(err)
	}

	return tr
}

func checkClean(t *testing.T, root string) {
	t.Helper()

	if out := runGit(t, root, "status", "--porcelain"); out != "" {
		t.Errorf("status = %q, want a clean tree", out)
	}
}

func checkList(t *testing.T, name string, got, want []string) {
	t.Helper()

	if !slices.Equal(got, want) {
		t.Errorf("%s = %q, want %q", name, got, want)
	}
}

func TestClean(t *testing.T) {
	files := map[string]string{
		".gitignore": ".env\ncache/\nout/\n", ".gitattributes": "# none\n",
		"a.txt": "a\n", "d/b.txt": "b\n", "s p": "s\n", "q'\"q": "q\n", "n\nl": "n\n", "*": "star\n",
	}

	cases := []struct {
		name, script    string
		restored, stray []string
	}{
		{"nothing", "true", nil, nil},
		{"modified", "echo x >> a.txt", []string{"a.txt"}, nil},
		{"deleted with its directory", "rm -r d", []string{"d/b.txt"}, nil},
		{"staged", "echo x >> a.txt; git add a.txt", []string{"a.txt"}, nil},
		{"staged and modified again", "echo x >> a.txt; git add a.txt; echo y >> a.txt", []string{"a.txt"}, nil},
		{"git rm", "git rm -q a.txt", []string{"a.txt"}, nil},
		{"git rm --cached", "git rm -q --cached a.txt", []string{"a.txt"}, nil},
		{"git add of a new file", "echo n > n; git add n", nil, []string{"n"}},
		{"intent to add", "echo n > n; git add -N n", nil, []string{"n"}},
		{"new file in a new directory", "mkdir -p new/x; echo n > new/x/n", nil, []string{"new/x/n"}},
		{"names", "for f in 's p' \"q'\\\"q\" $'n\\nl' '*'; do echo x >> \"$f\"; echo n > \"$f.new\"; done",
			[]string{"*", "n\nl", "q'\"q", "s p"}, []string{"*.new", "n\nl.new", "q'\"q.new", "s p.new"}},
		{"file replaced by a directory", "rm a.txt; mkdir a.txt; echo x > a.txt/x", []string{"a.txt"}, []string{"a.txt/x"}},
		{"file replaced by a staged directory", "rm a.txt; mkdir a.txt; echo x > a.txt/x; git add -A", []string{"a.txt"}, []string{"a.txt/x"}},
		{"directory replaced by a file", "rm -r d; echo x > d", []string{"d/b.txt"}, []string{"d"}},
		{"directory replaced by a staged file", "rm -r d; echo x > d; git add -A", []string{"d/b.txt"}, []string{"d"}},
		{"nested repository", "git init -q -b main nested; cd nested; echo x > f; git add f; " + gitCommit + "-m x", nil, []string{"nested/"}},
		{"new ignored file", "echo x > cache/new; rm cache/new", nil, nil},

		{"rules emptied", ": > .gitignore", []string{".gitignore"}, nil},
		{"rules deleted", "rm .gitignore", []string{".gitignore"}, nil},
		{"rules removed from git", "git rm -q -f .gitignore", []string{".gitignore"}, nil},
		{"rules emptied and a new file", ": > .gitignore; echo n > n", []string{".gitignore"}, []string{"n"}},
		{"rules extended to hide a file", "echo gen/ >> .gitignore; mkdir gen; echo g > gen/g", []string{".gitignore"}, []string{"gen/g"}},
		{"new rules that hide a file", "mkdir -p sub/gen; echo gen/ > sub/.gitignore; echo g > sub/gen/g", nil, []string{"sub/.gitignore", "sub/gen/g"}},
		{"new rules below new rules", "mkdir -p sub/gen; echo gen/ > sub/.gitignore; echo g > sub/gen/.gitignore; echo g > sub/gen/g",
			nil, []string{"sub/.gitignore", "sub/gen/.gitignore", "sub/gen/g"}},
		{"new rules that reveal a file", "mkdir sub; echo x > sub/.env; echo '!.env' > sub/.gitignore", nil, []string{"sub/.gitignore"}},
		{"new rules that ignore themselves", "mkdir c2; echo '*' > c2/.gitignore; echo x > c2/x", nil, nil},
		{"changed attributes", "echo '* text eol=crlf' > .gitattributes; echo x >> .gitignore; echo x >> a.txt",
			[]string{".gitattributes", ".gitignore", "a.txt"}, nil},
		{"new attributes", "echo '* text eol=crlf' > d/.gitattributes; echo x >> d/b.txt", []string{"d/b.txt"}, []string{"d/.gitattributes"}},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := newRepo(t, files)
			writeFile(t, root, ".env", "secret\n")
			writeFile(t, root, "cache/x", "cached\n")

			tr := startTree(t, root)
			shell(t, root, c.script)

			restored, moved, err := tr.clean(context.Background())
			if err != nil || moved {
				t.Fatalf("moved = %v, err = %v", moved, err)
			}

			checkList(t, "restored by this command", restored, c.restored)
			checkList(t, "restored", sortedKeys(tr.restored), c.restored)
			checkList(t, "stray", sortedKeys(tr.stray), c.stray)
			checkClean(t, root)

			for name, content := range files {
				if got := readFile(t, root, name); got != content {
					t.Errorf("%q = %q, want %q", name, got, content)
				}
			}

			if readFile(t, root, ".env") != "secret\n" || readFile(t, root, "cache/x") != "cached\n" {
				t.Error("an ignored file changed")
			}

			for _, name := range c.stray {
				if _, err := os.Lstat(filepath.Join(tr.strayDir, name)); err != nil {
					t.Errorf("the stray file is gone: %v", err)
				}
			}
		})
	}
}

func TestCleanKeepsWhatWasIgnoredBefore(t *testing.T) {
	cases := []struct {
		name, setup, script string
		user                []string // ignored files of the user
		stray               []string
	}{
		{"a rule file that ignores itself", "mkdir notes; echo '*' > notes/.gitignore; echo n > notes/n.txt",
			"rm notes/.gitignore", []string{"notes/n.txt"}, nil},
		{"another excludes file", "git config core.excludesFile .myignore; echo s > .env",
			": > .myignore; echo n > new", []string{".env"}, []string{"new"}},
		{"rules that reveal a rule file", "mkdir -p sub/cache; echo '*' > sub/cache/.gitignore; echo c > sub/cache/c",
			"echo '!cache/' > sub/.gitignore", []string{"sub/cache/.gitignore", "sub/cache/c"}, []string{"sub/.gitignore"}},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := newRepo(t, map[string]string{".gitignore": "cache/\n", ".myignore": ".env\n", "a": "a\n"})
			shell(t, root, c.setup)

			tr := startTree(t, root)
			shell(t, root, c.script)

			// The second round is the next command of the run.
			for range 2 {
				if _, moved, err := tr.clean(context.Background()); err != nil || moved {
					t.Fatalf("moved = %v, err = %v", moved, err)
				}

				if err := tr.remember(context.Background()); err != nil {
					t.Fatal(err)
				}
			}

			for _, name := range c.user {
				if _, err := os.Lstat(filepath.Join(root, name)); err != nil {
					t.Errorf("the user's file is gone: %v", err)
				}
			}

			checkList(t, "stray", sortedKeys(tr.stray), c.stray)
		})
	}
}

func TestCleanMovesWhatStandsInTheWayOfARuleFile(t *testing.T) {
	for name, c := range map[string]struct{ script, stray, at string }{
		"a file for its directory":     {"rm -r sub; echo precious > sub", "sub", "sub"},
		"a hidden file":                {"rm -r sub; echo precious > sub; echo sub >> .gitignore", "sub", "sub"},
		"a directory in its own place": {"rm sub/.gitignore; mkdir sub/.gitignore; echo precious > sub/.gitignore/f", "sub/.gitignore", "sub/.gitignore/f"},
	} {
		t.Run(name, func(t *testing.T) {
			root := newRepo(t, map[string]string{".gitignore": "out/\n", "sub/.gitignore": "tmp/\n"})
			tr := startTree(t, root)
			shell(t, root, c.script)

			if _, _, err := tr.clean(context.Background()); err != nil {
				t.Fatal(err)
			}

			checkList(t, "stray", sortedKeys(tr.stray), []string{c.stray})
			checkClean(t, root)

			if got := readFile(t, tr.strayDir, c.at); got != "precious\n" {
				t.Errorf("stray = %q", got)
			}
		})
	}
}

func TestCleanCatchesUpWithALateWriter(t *testing.T) {
	root := newRepo(t, map[string]string{"a": "a\n"})
	// The filter runs while a is restored, after the new files were moved.
	shell(t, root, "git config filter.late.smudge 'echo l > late; cat'; echo 'a filter=late' > .git/info/attributes")

	tr := startTree(t, root)
	shell(t, root, "echo x >> a")

	if _, _, err := tr.clean(context.Background()); err != nil {
		t.Fatal(err)
	}

	checkList(t, "stray", sortedKeys(tr.stray), []string{"late"})
	checkClean(t, root)
}

func TestMoveAllSkipsAVanishedFile(t *testing.T) {
	tr := startTree(t, newRepo(t, map[string]string{"a": "a\n"}))
	writeFile(t, tr.strayDir, "gone", "earlier\n")

	if err := tr.moveAll(context.Background(), []string{"gone"}); err != nil {
		t.Fatal(err)
	}

	checkList(t, "stray", sortedKeys(tr.stray), nil)

	if got := readFile(t, tr.strayDir, "gone"); got != "earlier\n" {
		t.Errorf("the earlier stray = %q", got)
	}
}

func TestCanceledRestoreLeavesNoLock(t *testing.T) {
	root := newRepo(t, map[string]string{"a": "a\n"})
	shell(t, root, "git config filter.slow.smudge 'sleep 20; cat'; echo 'a filter=slow' > .git/info/attributes; echo x >> a")

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if _, err := git(ctx, root, "", "restore", "--worktree", "--source=HEAD", "--", "a"); err == nil {
		t.Fatal("want an error")
	}

	if _, err := os.Lstat(filepath.Join(root, ".git", "index.lock")); err == nil {
		t.Error("the index is still locked")
	}
}

func TestCleanReplacesEarlierStrays(t *testing.T) {
	root := newRepo(t, map[string]string{"a": "a\n"})
	tr := startTree(t, root)

	for _, script := range []string{"echo 1 > n", "echo 2 > n", "mkdir n; echo 3 > n/f", "echo 4 > n"} {
		shell(t, root, script)

		if _, _, err := tr.clean(context.Background()); err != nil {
			t.Fatalf("%s: %v", script, err)
		}
	}

	if got := readFile(t, tr.strayDir, "n"); got != "4\n" {
		t.Errorf("stray = %q, want the last content", got)
	}

	checkList(t, "stray", sortedKeys(tr.stray), []string{"n", "n/f"})
}

// git lists no directory, so cleaning removes the ones it empties: the next command starts in the
// tree the first one saw.
func TestCleanRemovesTheDirectoriesItEmpties(t *testing.T) {
	root := newRepo(t, map[string]string{"a": "a\n", "d/b": "b\n", ".gitignore": ".env\n"})
	tr := startTree(t, root)
	shell(t, root, "mkdir -p gen/sub/deep kept/sub; echo g > gen/sub/deep/g; echo n > d/n; echo k > kept/sub/k; echo s > kept/.env")

	if _, _, err := tr.clean(context.Background()); err != nil {
		t.Fatal(err)
	}

	checkList(t, "stray", sortedKeys(tr.stray), []string{"d/n", "gen/sub/deep/g", "kept/sub/k"})
	checkClean(t, root)

	for _, gone := range []string{"gen", "kept/sub"} {
		if exists(filepath.Join(root, gone)) {
			t.Errorf("the empty directory %q is still there", gone)
		}
	}

	if readFile(t, root, "d/b") != "b\n" || readFile(t, root, "kept/.env") != "s\n" {
		t.Error("a directory that still holds a file must stay")
	}
}

func TestCleanLeavesAMovedHeadAlone(t *testing.T) {
	for name, script := range map[string]string{
		"commit":        "echo x >> a; " + gitCommit + "-a -m x; echo y >> a",
		"branch switch": "git switch -q -c other; echo y >> a",
		"detached":      "git switch -q --detach; echo y >> a",
		"merge without a commit": "git branch other; git switch -q other; echo o > o; git add o; " + gitCommit + "-m o; " +
			"git switch -q main; git " + gitIdentity + " merge -q --no-commit --no-ff other; echo y >> a",
		"cherry-pick left open": "git rev-parse HEAD > \"$(git rev-parse --git-path CHERRY_PICK_HEAD)\"; echo y >> a",
		"revert left open":      "git rev-parse HEAD > \"$(git rev-parse --git-path REVERT_HEAD)\"; echo y >> a",
	} {
		t.Run(name, func(t *testing.T) {
			root := newRepo(t, map[string]string{"a": "a\n"})
			tr := startTree(t, root)
			shell(t, root, script)

			before := readFile(t, root, "a")

			restored, moved, err := tr.clean(context.Background())
			if err != nil || !moved || len(restored) != 0 {
				t.Fatalf("restored = %q, moved = %v, err = %v", restored, moved, err)
			}

			if got := readFile(t, root, "a"); got != before {
				t.Errorf("a = %q, want it untouched", got)
			}
		})
	}
}

func TestCleanReportsWhatItCannotRestore(t *testing.T) {
	root := newRepo(t, map[string]string{"a": "a\n"})
	shell(t, root, "git init -q -b main mod; cd mod; echo a > f; git add f; "+gitCommit+"-m x")
	shell(t, root, "git add mod; "+gitCommit+"-m mod")

	tr := startTree(t, root)
	shell(t, root, "echo b > mod/f")

	if _, _, err := tr.clean(context.Background()); err == nil {
		t.Error("a modified submodule must be an error")
	}
}

func TestRestoreTakesNamesLiterally(t *testing.T) {
	root := newRepo(t, map[string]string{"*": "s\n", "a": "a\n"})
	tr := startTree(t, root)
	shell(t, root, "echo x >> '*'; echo x >> a")

	if err := tr.restore(context.Background(), "--worktree", []string{"*"}); err != nil {
		t.Fatal(err)
	}

	if readFile(t, root, "*") != "s\n" || readFile(t, root, "a") != "a\nx\n" {
		t.Error("only the file named * may be restored")
	}
}

func TestIgnored(t *testing.T) {
	root := newRepo(t, map[string]string{".gitignore": "out/\n"})

	check := func(t *testing.T) {
		t.Helper()

		for name, want := range map[string]bool{"out/x.json": true, "out/": true, "x.json": false, "stray/": false} {
			if got, err := ignored(context.Background(), root, root+"/"+name); err != nil || got != want {
				t.Errorf("%s: ignored = %v, err = %v, want %v", name, got, err, want)
			}
		}
	}

	check(t)

	if _, err := ignored(context.Background(), root, "/outside/x"); err == nil || exitCode(err) != 128 {
		t.Errorf("a path outside: err = %v, want exit code 128", err)
	}

	t.Setenv("GIT_LITERAL_PATHSPECS", "1")
	t.Setenv("GIT_DIR", "/missing")
	check(t)
}

func TestGitSays(t *testing.T) {
	root := newRepo(t, map[string]string{"a": "a\n"})
	first := runGit(t, root, "rev-parse", "HEAD")
	shell(t, root, gitCommit+"--allow-empty -m second")

	for name, c := range map[string]struct {
		ancestor, of string
		want         bool
	}{
		"yes": {first, "HEAD", true},
		"no":  {"HEAD", first, false},
	} {
		if got, err := gitSays(context.Background(), root, "merge-base", "--is-ancestor", c.ancestor, c.of); err != nil || got != c.want {
			t.Errorf("%s: answer = %v, err = %v, want %v", name, got, err, c.want)
		}
	}

	if got, err := gitSays(context.Background(), root, "merge-base", "--is-ancestor", "missing", "HEAD"); got || exitCode(err) != 128 {
		t.Errorf("an unknown commit: answer = %v, err = %v, want the error with exit code 128", got, err)
	}
}

func TestToplevel(t *testing.T) {
	root := newRepo(t, map[string]string{"sub/a": "a\n"})

	if got, err := toplevel(context.Background(), filepath.Join(root, "sub")); err != nil || got != root {
		t.Errorf("root = %q, err = %v, want %q", got, err, root)
	}

	if _, err := toplevel(context.Background(), filepath.Join(root, ".git")); !errors.Is(err, projcfg.ErrNotRepo) {
		t.Errorf("the git directory: err = %v, want %v", err, projcfg.ErrNotRepo)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// A lookup that was cut off looks like a missing repository.
	if got, err := toplevel(ctx, root); got != "" || !errors.Is(err, errInterrupted) {
		t.Errorf("an ended context: root = %q, err = %v, want %v", got, err, errInterrupted)
	}
}

// A lookup that the end of the context cut off is an interruption, not a failed git call.
func TestTreeStartInterrupted(t *testing.T) {
	root := newRepo(t, map[string]string{"a": "a\n"})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	tr := &tree{root: root}

	problem, err := tr.start(ctx, projcfg.ExecGit{Bin: "git"}, "main")
	if !errors.Is(err, errInterrupted) || problem != "" {
		t.Fatalf("problem = %q, err = %v, want errInterrupted", problem, err)
	}
}

func TestTreeStart(t *testing.T) {
	for name, c := range map[string]struct {
		script, branch, problem string
		head                    bool // the commit is recorded
	}{
		"clean":          {"true", "main", "", true},
		"another branch": {"true", "other", `the branch "main" is checked out, not "other"`, true},
		"detached HEAD":  {"git switch -q --detach", "main", `no branch is checked out, want "main"`, true},
		"modified file":  {"echo x >> a", "main", `the tree is not clean: 1 entries, the first is "a"`, true},
		"no commit":      {"git update-ref -d HEAD", "main", "the repository has no commit", false},
	} {
		t.Run(name, func(t *testing.T) {
			root := newRepo(t, map[string]string{"a": "a\n"})
			head := runGit(t, root, "rev-parse", "HEAD")
			shell(t, root, c.script)

			tr := &tree{root: root}

			problem, err := tr.start(context.Background(), projcfg.ExecGit{Bin: "git"}, c.branch)
			if err != nil || problem != c.problem {
				t.Fatalf("problem = %q, err = %v, want %q", problem, err, c.problem)
			}

			if got := tr.head == head; got != c.head {
				t.Errorf("head = %q, want the commit %s recorded: %v", tr.head, head, c.head)
			}

			if c.problem == "" && tr.branch != "main" {
				t.Errorf("branch = %q, want main recorded", tr.branch)
			}
		})
	}
}

func TestGitErrorsNameTheCommand(t *testing.T) {
	root := newRepo(t, map[string]string{"a": "a\n"})

	_, err := git(context.Background(), root, "", "restore", "--source="+strings.Repeat("f", 40), "--", "a")
	if err == nil || !strings.HasPrefix(err.Error(), "git restore: ") || len(err.Error()) > 500 {
		t.Errorf("err = %v", err)
	}
}

// unsetenv really removes a variable; the test restores the old value.
func unsetenv(t *testing.T, name string) {
	t.Helper()
	t.Setenv(name, "")

	if err := os.Unsetenv(name); err != nil {
		t.Fatal(err)
	}
}

// isolateGit keeps the settings and the git variables of the developer out of a test.
func isolateGit(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	for _, v := range os.Environ() {
		if name, _, _ := strings.Cut(v, "="); strings.HasPrefix(name, "GIT_") {
			unsetenv(t, name)
		}
	}
}

// mergeRepo is newRepo with an identity in the configuration of the repository: the options of
// runGit do not reach the command under test.
func mergeRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	isolateGit(t)

	root := newRepo(t, files)
	runGit(t, root, "config", "user.name", "m")
	runGit(t, root, "config", "user.email", "m@example.com")
	runGit(t, root, "config", "commit.gpgsign", "false")

	return root
}

func TestGitRunsHooksOnlyForAMerge(t *testing.T) {
	root := mergeRepo(t, map[string]string{"a": "a\n"})
	shell(t, root, "git switch -q -c other; echo o > o; git add o; "+gitCommit+"-m o; "+
		"git switch -q -c clash main; echo c > a; "+gitCommit+"-a -m c; "+
		"git switch -q main; echo m > a; "+gitCommit+"-a -m m")

	log := filepath.Join(t.TempDir(), "log")
	hooks := filepath.Join(root, ".git", "hooks")
	writeScript(t, hooks, "reference-transaction", "#!/bin/sh\ncat > /dev/null\necho x >> '"+log+"'\n")
	writeScript(t, hooks, "pre-merge-commit", "#!/bin/sh\necho x >> '"+log+"'\n")

	for _, c := range []struct {
		args  []string
		hooks bool
		fails bool
	}{
		{[]string{"branch", "x"}, false, false},
		{[]string{"branch", "-d", "--", "x"}, false, false},
		{[]string{"merge", "--no-ff", "--no-edit", "--", "other"}, true, false},
		{[]string{"merge", "--no-ff", "--no-edit", "--", "clash"}, true, true},
		{[]string{"merge", "--abort"}, false, false},
	} {
		if err := os.RemoveAll(log); err != nil {
			t.Fatal(err)
		}

		if _, err := git(context.Background(), root, "", c.args...); (err != nil) != c.fails {
			t.Errorf("git %v: err = %v, want an error: %v", c.args, err, c.fails)
		}

		if got := exists(log); got != c.hooks {
			t.Errorf("git %v: hooks ran = %v, want %v", c.args, got, c.hooks)
		}
	}

	checkClean(t, root)
}

func TestLocalBranches(t *testing.T) {
	root := newRepo(t, map[string]string{"a": "a\n"})
	runGit(t, root, "branch", "x/plain")
	runGit(t, root, "branch", "tagged")
	runGit(t, root, "tag", "tagged")

	got, err := localBranches(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}

	if want := map[string]string{"main": "main", "x/plain": "x/plain", "tagged": "heads/tagged"}; !reflect.DeepEqual(got, want) {
		t.Errorf("branches = %q, want %q", got, want)
	}

	if _, err := localBranches(context.Background(), filepath.Join(root, "missing")); err == nil {
		t.Error("a missing directory must be an error")
	}
}

func TestWorktrees(t *testing.T) {
	root := newRepo(t, map[string]string{"a": "a\n"})
	dir := resolvePath(t.TempDir())
	odd, detached := filepath.Join(dir, "a b\nc"), filepath.Join(dir, "detached")

	runGit(t, root, "worktree", "add", "-q", "-b", "x/odd", odd)
	runGit(t, root, "worktree", "add", "-q", "--detach", detached)

	got, err := worktrees(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}

	if want := map[string]string{root: "main", odd: "x/odd", detached: ""}; !reflect.DeepEqual(got, want) {
		t.Errorf("worktrees = %q, want %q", got, want)
	}

	if _, err := worktrees(context.Background(), filepath.Join(root, "missing")); err == nil {
		t.Error("a missing directory must be an error")
	}
}

func TestResolvePath(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}

	if got := resolvePath(link); got != dir {
		t.Errorf("link: %q, want %q", got, dir)
	}

	if got := resolvePath(dir + "/missing/../gone/"); got != filepath.Join(dir, "gone") {
		t.Errorf("missing: %q, want the cleaned path", got)
	}
}

func TestGitEnvironment(t *testing.T) {
	bin := t.TempDir()
	writeScript(t, bin, "git", "#!/bin/sh\nenv | grep '^GIT_' | sort\n")
	prependPath(t, bin)
	isolateGit(t)

	t.Setenv("GIT_DIR", "/missing")
	t.Setenv("GIT_TERMINAL_PROMPT", "1")
	t.Setenv("GIT_SSH_COMMAND", "ssh -x")

	for sub, want := range map[string]string{
		"ls-remote": "GIT_SSH_COMMAND=ssh -x\nGIT_TERMINAL_PROMPT=0\n",
		"status":    "",
	} {
		if got, err := git(context.Background(), bin, "", sub); err != nil || got != want {
			t.Errorf("%s: environment = %q, err = %v, want %q", sub, got, err, want)
		}
	}

	t.Setenv("GIT_ASKPASS", "/ask")
	t.Setenv("GIT_SSH", "/ssh")
	t.Setenv("GIT_SSH_VARIANT", "simple")

	want := "GIT_ASKPASS=/ask\nGIT_SSH=/ssh\nGIT_SSH_COMMAND=ssh -x\nGIT_SSH_VARIANT=simple\nGIT_TERMINAL_PROMPT=0\n"
	if got, err := git(context.Background(), bin, "", "ls-remote"); err != nil || got != want {
		t.Errorf("environment = %q, err = %v, want %q", got, err, want)
	}

	for _, name := range []string{"GIT_ASKPASS", "GIT_SSH", "GIT_SSH_VARIANT", "GIT_SSH_COMMAND"} {
		unsetenv(t, name)
	}

	config := []string{
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_GLOBAL=/global", "GIT_CONFIG_KEY_0=credential.helper",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_PARAMETERS='a.b=c'", "GIT_CONFIG_SYSTEM=/system", "GIT_CONFIG_VALUE_0=store",
	}
	network := []string{"GIT_PROXY_COMMAND=/proxy", "GIT_SSL_CAINFO=/ca"}
	identity := []string{
		"GIT_AUTHOR_DATE=2026-01-01T00:00:00Z", "GIT_AUTHOR_EMAIL=a@example.com", "GIT_AUTHOR_NAME=a",
		"GIT_COMMITTER_EMAIL=c@example.com", "GIT_COMMITTER_NAME=c",
	}

	for _, v := range slices.Concat(config, network, identity, []string{"GIT_CONFIG=/file"}) {
		name, value, _ := strings.Cut(v, "=")
		t.Setenv(name, value)
	}

	lines := func(vars ...string) string {
		slices.Sort(vars)

		return strings.Join(vars, "\n") + "\n"
	}

	for sub, want := range map[string]string{
		"ls-remote": lines(slices.Concat(config, network, []string{"GIT_TERMINAL_PROMPT=0"})...),
		"config":    lines(slices.Clone(config)...),
		"remote":    lines(slices.Clone(config)...),
		"merge":     lines(slices.Concat(config, identity)...),
		"status":    "",
	} {
		if got, err := git(context.Background(), bin, "", sub); err != nil || got != want {
			t.Errorf("%s: environment = %q, err = %v, want %q", sub, got, err, want)
		}
	}
}

func TestMoveAcross(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "-from/f", "x\n")

	if err := moveAcross(context.Background(), filepath.Join(dir, "-from"), filepath.Join(dir, "to")); err != nil {
		t.Fatal(err)
	}

	if got := readFile(t, dir, "to/f"); got != "x\n" {
		t.Errorf("f = %q", got)
	}

	if err := moveAcross(context.Background(), filepath.Join(dir, "missing"), filepath.Join(dir, "x")); err == nil {
		t.Error("a missing source must be an error")
	}
}

func TestChangedFilesAndLines(t *testing.T) {
	const ten = "1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n"

	root := newRepo(t, map[string]string{"a b": "1\n2\n3\n", "gone": "g\n", "old": ten, "same": "s\n", "last": "x"})
	base := runGit(t, root, "rev-parse", "HEAD")

	// A line that starts with "++ " looks like a file header in the diff.
	shell(t, root, `printf '1\n++ new\n3\n4\n' > 'a b'; rm gone; git mv old new; sed -i 's/^5$/five/' new
printf 'x\n' > "q\"é"; printf 'y' > last; printf 'n\n' > $'n\nl'; git add -A; `+gitCommit+`-m change`)
	head := runGit(t, root, "rev-parse", "HEAD")

	// Settings of the user must not change what is parsed.
	runGit(t, root, "config", "diff.noprefix", "true")
	runGit(t, root, "config", "color.ui", "always")

	files, err := changedFiles(context.Background(), root, base, head)
	if err != nil {
		t.Fatal(err)
	}

	checkList(t, "files", files, []string{"a b", "last", "n\nl", "new", "q\"é"})

	lines, err := changedLines(context.Background(), root, base, head)
	if err != nil {
		t.Fatal(err)
	}

	want := map[string][]int{"a b": {2, 4}, "last": {1}, "n\nl": {1}, "new": {5}, "q\"é": {1}}
	if !reflect.DeepEqual(lines, want) {
		t.Errorf("lines = %v, want %v", lines, want)
	}

	if files, err := changedFiles(context.Background(), root, head, head); err != nil || files == nil || len(files) != 0 {
		t.Errorf("no change: files = %#v, err = %v", files, err)
	}
}

// fakeGitDiff puts a git on PATH that prints diff, with the escapes of printf %b, whatever it is asked.
func fakeGitDiff(t *testing.T, diff string) string {
	t.Helper()

	bin := t.TempDir()
	writeScript(t, bin, "git", "#!/bin/sh\nprintf '%b' '"+diff+"'\n")
	prependPath(t, bin)

	return bin
}

// The cases of a broken diff are those of projcfg.ParseDiff; here a diff that git cannot have
// written must end the call, not count as "no changed lines".
func TestChangedLinesRefusesABrokenDiff(t *testing.T) {
	dir := fakeGitDiff(t, `--- a/a\n+++ b/a\n@@ -1 +2,2 @@\n-a\n+b\n+c\n`)

	lines, err := changedLines(context.Background(), dir, "base", "head")
	if want := map[string][]int{"a": {2, 3}}; err != nil || !reflect.DeepEqual(lines, want) {
		t.Fatalf("a sound diff: lines = %v, err = %v, want %v", lines, err, want)
	}

	for _, diff := range []string{
		`@@ -1 +1 @@\n-a\n+b\n`,
		`--- a/a\n+++ b/a\n@@ -1 +1,2 @@\n-a\n+b\n`,
		`--- a/a\n+++ b/a\n@@ -1 +1 @@\n a\n`,
	} {
		dir := fakeGitDiff(t, diff)

		lines, err := changedLines(context.Background(), dir, "base", "head")
		// The stand-in ran: the error is about what it printed.
		if _, failed := errors.AsType[*exec.ExitError](err); err == nil || failed || !strings.HasPrefix(err.Error(), "git diff: ") {
			t.Errorf("%q: lines = %v, err = %v, want an error about the diff", diff, lines, err)
		}
	}
}

// The terminal sends SIGINT to the foreground process group, which must not end a move half way.
func TestMoveAcrossOwnProcessGroup(t *testing.T) {
	bin, group := t.TempDir(), filepath.Join(t.TempDir(), "group")
	writeScript(t, bin, "mv", "#!/bin/sh\nps -o pgid= -p $$ > '"+group+"'\n")
	prependPath(t, bin)

	if err := moveAcross(context.Background(), "from", "to"); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(group)
	if err != nil {
		t.Fatal(err)
	}

	if got := strings.TrimSpace(string(data)); got == "" || got == strconv.Itoa(syscall.Getpgrp()) {
		t.Errorf("process group of mv = %q, want one of its own", got)
	}
}
