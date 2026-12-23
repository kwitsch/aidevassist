package flow

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// testCI returns short limits with a gap no test reaches.
func testCI() ciLimits {
	return ciLimits{
		interval: time.Millisecond, gap: time.Hour, call: 20 * time.Second,
		finish: 20 * time.Second, total: time.Minute, grace: 300 * time.Millisecond,
	}
}

// fakeCLIScript plays gh or glab. It answers from files, chosen by the last argument (the REST path)
// and by how often that path was asked; the last answer repeats. For logs it behaves like the real gh,
// or like an older one when the file "old" exists. With the file "hang" it never answers.
const fakeCLIScript = `#!/bin/sh
dir='@dir@'
printf '%s\n' "$*" >> "$dir/calls"
for last in "$@"; do :; done

if [ -e "$dir/hang" ]; then
	echo $$ > "$dir/pid"
	exec sleep 60
fi

flag=
case " $* " in *' --allow-escape-sequences '*) flag=1 ;; esac

case "$last" in
*/logs)
	if [ -e "$dir/old" ] && [ -n "$flag" ]; then
		{
			echo 'unknown flag: --allow-escape-sequences'
			i=0
			while [ $i -lt 200 ]; do
				echo "  --option-$i string   a line of the usage text"
				i=$((i + 1))
			done
		} >&2
		exit 1
	fi
	if [ ! -e "$dir/old" ] && [ -z "$flag" ]; then
		echo 'the response contains terminal escape sequences; pass --allow-escape-sequences to output it anyway' >&2
		exit 1
	fi
	;;
esac

key=$(printf %s "$last" | tr -c 'A-Za-z0-9' _)
n=1
if [ -e "$dir/$key.n" ]; then n=$(($(cat "$dir/$key.n") + 1)); fi
echo $n > "$dir/$key.n"
while [ $n -gt 1 ] && [ ! -e "$dir/$key.$n.code" ]; do n=$((n - 1)); done

if [ ! -e "$dir/$key.$n.code" ]; then
	echo "no answer for $last" >&2
	exit 1
fi

cat "$dir/$key.$n.out"
cat "$dir/$key.$n.err" >&2
exit "$(cat "$dir/$key.$n.code")"
`

var notAlnum = regexp.MustCompile(`[^A-Za-z0-9]`)

type fakeAnswer struct {
	code           int
	stdout, stderr string
}

type fakeCLI struct {
	t   *testing.T
	dir string // state: answers, call log, modes
}

// writeScript writes an executable file and returns its path.
func writeScript(t *testing.T, dir, name, content string) string {
	t.Helper()
	writeFile(t, dir, name, content)

	path := filepath.Join(dir, name)
	if err := os.Chmod(path, 0o700); err != nil {
		t.Fatal(err)
	}

	return path
}

func prependPath(t *testing.T, dir string) {
	t.Helper()
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// newFakeCLI puts a stand-in for gh or glab in front of PATH.
func newFakeCLI(t *testing.T, name string) *fakeCLI {
	t.Helper()

	bin, dir := t.TempDir(), t.TempDir()
	writeScript(t, bin, name, strings.ReplaceAll(fakeCLIScript, "@dir@", dir))
	prependPath(t, bin)

	return &fakeCLI{t: t, dir: dir}
}

// answer sets the answers for one REST path, one per call.
func (f *fakeCLI) answer(path string, answers ...fakeAnswer) {
	f.t.Helper()

	key := notAlnum.ReplaceAllString(path, "_")
	for i, a := range answers {
		name := fmt.Sprintf("%s.%d.", key, i+1)
		writeFile(f.t, f.dir, name+"out", a.stdout)
		writeFile(f.t, f.dir, name+"err", a.stderr)
		writeFile(f.t, f.dir, name+"code", strconv.Itoa(a.code))
	}
}

// mode switches on "old" or "hang".
func (f *fakeCLI) mode(name string) {
	f.t.Helper()
	writeFile(f.t, f.dir, name, "")
}

// calls returns the argument lists of all calls so far.
func (f *fakeCLI) calls() []string {
	f.t.Helper()

	if !exists(filepath.Join(f.dir, "calls")) {
		return nil
	}

	return strings.Split(strings.TrimSuffix(readFile(f.t, f.dir, "calls"), "\n"), "\n")
}

func testRepo(t *testing.T, platform string) ciRepo {
	t.Helper()

	r := ciRepo{platform: platform, bin: "gh", host: "github.com", path: "owner/repo", dir: t.TempDir(), lim: testCI()}
	if platform == platformGitLab {
		r.bin, r.host = "glab", "gitlab.com"
	}

	return r
}

func TestParseRemote(t *testing.T) {
	for _, c := range []struct{ raw, host, path string }{
		{"https://github.com/owner/repo", "github.com", "owner/repo"},
		{"https://user:secret@github.com:8443/owner/repo.git", "github.com", "owner/repo"},
		{"http://git.example.com/owner/repo.git", "git.example.com", "owner/repo"},
		{"ssh://git@github.com:22/owner/repo.git", "github.com", "owner/repo"},
		{"git://github.com/owner/repo", "github.com", "owner/repo"},
		{"git@github.com:owner/repo.git", "github.com", "owner/repo"},
		{"github.com:/owner/repo.git", "github.com", "owner/repo"},
		{"git@GitHub.com:owner/repo", "github.com", "owner/repo"},
		{"git@gitlab.com:group/sub/repo.git", "gitlab.com", "group/sub/repo"},
		{"https://github.com/owner/a..b", "github.com", "owner/a..b"},
		{"https://github.com/owner/.github.git", "github.com", "owner/.github"},
	} {
		if host, path, ok := parseRemote(c.raw); !ok || host != c.host || path != c.path {
			t.Errorf("%s: host = %q, path = %q, ok = %v", c.raw, host, path, ok)
		}
	}

	for _, raw := range []string{
		"", "/srv/repo.git", "../owner/repo", "file:///srv/owner/repo", "https:///owner/repo",
		"https://github.com/repo", "git@github.com:repo.git",
		"https://github.com/owner/re po", "https://github.com/owner/repo%3Fx", "https://github.com/owner/repo/",
		"https://github.com/%zz/repo", "https://[broken/owner/repo",
		"https://github.com/../owner/repo", "https://github.com/owner/../repo", "https://github.com/owner/..",
		"https://github.com/./owner/repo", "https://github.com/owner/./repo", "https://github.com/owner/.",
		"https://github.com/%2e%2e/repo", "https://github.com/owner/%2E%2E/repo", "https://github.com/owner/%2e",
		"git@github.com:../repo", "git@github.com:owner/...git",
	} {
		if host, path, ok := parseRemote(raw); ok || host != "" || path != "" {
			t.Errorf("%q: host = %q, path = %q, ok = %v, want it refused", raw, host, path, ok)
		}
	}
}

func TestOneLine(t *testing.T) {
	for _, c := range []struct {
		text  string
		limit int
		want  string
	}{
		{" a\n\tb\r\n", 10, "a b"},
		{"abc", 3, "abc"},
		{"abcd", 3, "abc"},
		{"aää", 4, "aä"},
		{"a\xffb", 10, "a\uFFFDb"},
	} {
		if got := oneLine(c.text, c.limit); got != c.want {
			t.Errorf("%q: %q, want %q", c.text, got, c.want)
		}
	}
}

func TestCallFailures(t *testing.T) {
	long := "start " + strings.Repeat("word ", 2000)

	cases := []struct {
		name, platform string
		answer         fakeAnswer
		want           string
		login          bool
	}{
		{"one line", platformGitHub, fakeAnswer{1, "body", "bo\n om\n"}, "gh api: exit 1: bo om", false},
		{"no message", platformGitHub, fakeAnswer{3, "", ""}, "gh api: exit 3", false},
		{"start of a long message", platformGitHub, fakeAnswer{1, "", long}, "gh api: exit 1: " + long[:300], false},
		{"not logged in", platformGitHub, fakeAnswer{4, "", "log in"}, "gh api: exit 4: log in", true},
		{"exit 4 of glab", platformGitLab, fakeAnswer{4, "", "x"}, "glab api: exit 4: x", false},
		{"401 before a long text", platformGitLab, fakeAnswer{1, "", "HTTP 401 " + long}, "glab api: exit 1: " + ("HTTP 401 " + long)[:300], true},
		{"401 behind the message", platformGitHub, fakeAnswer{1, "", strings.Repeat("x", 1000) + " HTTP 401"}, "gh api: exit 1: " + strings.Repeat("x", 300), true},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := testRepo(t, c.platform)
			newFakeCLI(t, r.bin).answer("x", c.answer)

			err := r.call(context.Background(), &bytes.Buffer{}, "x")
			if err == nil || err.Error() != c.want || isLogin(err) != c.login {
				t.Errorf("err = %v, login = %v, want %q, %v", err, isLogin(err), c.want, c.login)
			}
		})
	}

	if isLogin(nil) || isLogin(errors.New("HTTP 401")) {
		t.Error("only a marked error is a login error")
	}
}

func TestCallEndsWithoutAnAnswer(t *testing.T) {
	r := testRepo(t, platformGitHub)
	f := newFakeCLI(t, "gh")
	f.mode("hang")

	r.lim.call = 500 * time.Millisecond
	if err := r.call(context.Background(), &bytes.Buffer{}, "x"); err == nil || err.Error() != "gh api: timed out after 0.5 s" {
		t.Errorf("err = %v, want the timeout", err)
	}

	before := len(f.calls())

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := r.call(ctx, &bytes.Buffer{}, "x"); err == nil || len(f.calls()) != before {
		t.Errorf("err = %v, calls = %q, want an error and no call after the end", err, f.calls())
	}

	r.bin = "/missing/gh"
	if err := r.call(context.Background(), &bytes.Buffer{}, "x"); err == nil || !strings.Contains(err.Error(), "no such file") {
		t.Errorf("err = %v, want the start error", err)
	}
}

func TestCallEnvironment(t *testing.T) {
	bin := t.TempDir()
	writeScript(t, bin, "gh", "#!/bin/sh\nprintf '%s|%s|%s|%s|%s' \"$NO_COLOR\" \"$CLICOLOR_FORCE\" \"$GH_FORCE_TTY\" \"$GH_PROMPT_DISABLED\" \"$KEPT\"\n")
	prependPath(t, bin)
	t.Setenv("CLICOLOR_FORCE", "1")
	t.Setenv("GH_FORCE_TTY", "120")
	t.Setenv("KEPT", "k")

	var out bytes.Buffer
	if err := testRepo(t, platformGitHub).call(context.Background(), &out, "x"); err != nil || out.String() != "1|0||1|k" {
		t.Errorf("environment = %q, err = %v", out.String(), err)
	}
}

// A process that left the group and holds stderr must not block the call.
func TestCallDoesNotWaitForAStrayStderr(t *testing.T) {
	bin := t.TempDir()
	pid := filepath.Join(t.TempDir(), "pid")
	writeScript(t, bin, "gh", "#!/bin/sh\nsetsid sh -c 'echo $$ > \""+pid+"\"; exec sleep 30' > /dev/null &\nwhile [ ! -s '"+pid+"' ]; do sleep 0.05; done\necho done\n")
	prependPath(t, bin)

	var out bytes.Buffer
	if err := testRepo(t, platformGitHub).call(context.Background(), &out, "x"); err != nil || out.String() != "done\n" {
		t.Errorf("out = %q, err = %v", out.String(), err)
	}

	n, err := strconv.Atoi(waitForFile(pid))
	if err != nil {
		t.Fatal(err)
	}

	// It still runs, so the call did not wait for it.
	if err := syscall.Kill(n, syscall.SIGKILL); err != nil {
		t.Errorf("the process has already ended: %v", err)
	}
}

func TestPages(t *testing.T) {
	type doc struct {
		N int `json:"n"`
	}

	r := testRepo(t, platformGitHub)
	f := newFakeCLI(t, "gh")
	f.answer("two", fakeAnswer{stdout: `{"n":1}{"n":2}` + "\n", stderr: "a warning\n"})
	f.answer("broken", fakeAnswer{stdout: `{"n":1}{"n":`})
	f.answer("empty", fakeAnswer{})
	f.answer("large", fakeAnswer{stdout: `{"n":1}` + strings.Repeat(" ", maxAnswer)})

	docs, err := pages[doc](context.Background(), r, "two")
	if err != nil || !slices.Equal(docs, []doc{{1}, {2}}) {
		t.Errorf("docs = %+v, err = %v", docs, err)
	}

	checkList(t, "calls", f.calls(), []string{"api --hostname=github.com --paginate two"})

	for path, want := range map[string]string{
		"broken": "gh api: the answer is not valid JSON", "empty": "gh api: the answer is empty",
		"large": "gh api: the answer is larger than 8 MiB", "unknown": "gh api: exit 1: no answer for unknown",
	} {
		if docs, err := pages[doc](context.Background(), r, path); err == nil || docs != nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%s: docs = %+v, err = %v, want %q", path, docs, err, want)
		}
	}
}

func TestLog(t *testing.T) {
	const (
		body  = "\x1b[31mred\x1b[0m\nend\n"
		with  = "api --hostname=github.com --allow-escape-sequences jobs/1/logs"
		plain = "api --hostname=github.com jobs/1/logs"
	)

	cases := []struct {
		name  string
		old   bool
		calls []string
	}{
		{"current gh", false, []string{with}},
		{"older gh", true, []string{with, plain}},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeCLI(t, "gh")
			f.answer("jobs/1/logs", fakeAnswer{stdout: body})

			if c.old {
				f.mode("old")
			}

			if got, err := testRepo(t, platformGitHub).log(context.Background(), "jobs/1/logs"); err != nil || got != body {
				t.Errorf("log = %q, err = %v", got, err)
			}

			checkList(t, "calls", f.calls(), c.calls)
		})
	}

	t.Run("another failure is not repeated", func(t *testing.T) {
		f := newFakeCLI(t, "gh")
		f.answer("jobs/1/logs", fakeAnswer{code: 1, stdout: "body", stderr: "gone"})

		if got, err := testRepo(t, platformGitHub).log(context.Background(), "jobs/1/logs"); err == nil || got != "" {
			t.Errorf("log = %q, err = %v, want an error", got, err)
		}

		checkList(t, "calls", f.calls(), []string{with})
	})

	t.Run("glab", func(t *testing.T) {
		f := newFakeCLI(t, "glab")
		f.answer("jobs/1/trace", fakeAnswer{stdout: body})

		if got, err := testRepo(t, platformGitLab).log(context.Background(), "jobs/1/trace"); err != nil || got != body {
			t.Errorf("log = %q, err = %v", got, err)
		}

		checkList(t, "calls", f.calls(), []string{"api --hostname=gitlab.com jobs/1/trace"})
	})

	t.Run("only the end is kept", func(t *testing.T) {
		f := newFakeCLI(t, "gh")
		f.answer("jobs/1/logs", fakeAnswer{stdout: strings.Repeat("a", maxLogEnd) + "END"})

		if got, err := testRepo(t, platformGitHub).log(context.Background(), "jobs/1/logs"); err != nil || len(got) != maxLogEnd || !strings.HasSuffix(got, "aEND") {
			t.Errorf("log has %d bytes, err = %v", len(got), err)
		}
	})
}
