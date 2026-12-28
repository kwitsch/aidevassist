package flow

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/gittest"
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
		{"https://user:" + "secret@github.com:8443/owner/repo.git", "github.com", "owner/repo"},
		{"http://git.example.com/owner/repo.git", "git.example.com", "owner/repo"},
		{"ssh://git@github.com:22/owner/repo.git", "github.com", "owner/repo"},
		{"git://github.com/owner/repo", "github.com", "owner/repo"},
		{"git@github.com:owner/repo.git", "github.com", "owner/repo"},
		{"github.com:/owner/repo.git", "github.com", "owner/repo"},
		{"git@GitHub.com:owner/repo", "github.com", "owner/repo"},
		{"git@gitlab.com:group/sub/repo.git", "gitlab.com", "group/sub/repo"},
		{"https://github.com/owner/a..b", "github.com", "owner/a..b"},
		{"https://github.com/owner/.github.git", "github.com", "owner/.github"},
		{"https://github.com/owner/repo/", "github.com", "owner/repo"},
		{"https://github.com/owner/repo.git/", "github.com", "owner/repo"},
	} {
		if host, path, ok := parseRemote(c.raw); !ok || host != c.host || path != c.path {
			t.Errorf("%s: host = %q, path = %q, ok = %v", c.raw, host, path, ok)
		}
	}

	for _, raw := range []string{
		"", "/srv/repo.git", "../owner/repo", "file:///srv/owner/repo", "https:///owner/repo",
		"https://github.com/repo", "git@github.com:repo.git",
		"https://github.com/owner/re po", "https://github.com/owner/repo%3Fx",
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

const (
	testHead  = "1111111111111111111111111111111111111111"
	otherHead = "2222222222222222222222222222222222222222"
)

// ghPoll holds the entries of the three lists one poll reads. HEAD stands for the head commit. fail
// replaces the last of the three answers, so that all lists count the same number of polls.
type ghPoll struct {
	runs, checks, statuses string
	fail                   *fakeAnswer
}

// github sets the answers of a sequence of polls and an empty list of pull requests.
func (f *fakeCLI) github(head string, polls ...ghPoll) {
	f.t.Helper()

	var runs, checks, statuses []fakeAnswer

	list := func(key, entries string) fakeAnswer {
		return fakeAnswer{stdout: strings.ReplaceAll(`{"`+key+`":[`+entries+`]}`, "HEAD", head)}
	}

	for _, p := range polls {
		runs = append(runs, list("workflow_runs", p.runs))
		checks = append(checks, list("check_runs", p.checks))

		last := list("statuses", p.statuses)
		if p.fail != nil {
			last = *p.fail
		}

		statuses = append(statuses, last)
	}

	f.answer("repos/owner/repo/actions/runs?head_sha="+head+"&per_page=100", runs...)
	f.answer("repos/owner/repo/commits/"+head+"/check-runs?per_page=100", checks...)
	f.answer("repos/owner/repo/commits/"+head+"/status?per_page=100", statuses...)
	f.answer("repos/owner/repo/commits/"+head+"/pulls?per_page=100", fakeAnswer{stdout: "[]"})
}

func workflow(id int, status, conclusion string) string {
	return fmt.Sprintf(`{"id":%d,"name":"CI","head_sha":"HEAD","status":%q,"conclusion":%q}`, id, status, conclusion)
}

// action is a check run that is a job of the workflow run 7.
func action(id int, name, status, conclusion string) string {
	return fmt.Sprintf(`{"id":%d,"name":%q,"head_sha":"HEAD","status":%q,"conclusion":%q,"details_url":"https://github.com/owner/repo/actions/runs/7/job/%d","app":{"slug":"github-actions"},"output":{"title":null}}`,
		id, name, status, conclusion, id)
}

// external is a check run of another app.
func external(name, status, conclusion string) string {
	return fmt.Sprintf(`{"id":5,"name":%q,"head_sha":"HEAD","status":%q,"conclusion":%q,"details_url":"https://ci.example.com/actions/runs/3","app":{"slug":"other"},"output":{"title":null}}`,
		name, status, conclusion)
}

func commitStatus(name, state string) string {
	return fmt.Sprintf(`{"context":%q,"state":%q,"description":null}`, name, state)
}

func jobList(jobs []CIJob) string {
	parts := make([]string, 0, len(jobs))
	for _, j := range jobs {
		parts = append(parts, j.Name+"="+j.State)
	}

	return strings.Join(parts, " ")
}

func TestStates(t *testing.T) {
	for conclusion, want := range map[string]string{
		"success": "passed", "neutral": "passed", "skipped": "skipped",
		"failure": "failed", "timed_out": "failed", "cancelled": "failed", "action_required": "failed",
		"startup_failure": "failed", "stale": "failed", "new_one": "failed", "": "failed",
	} {
		if got := githubState("completed", conclusion); got != want {
			t.Errorf("conclusion %q: %s, want %s", conclusion, got, want)
		}
	}

	for _, status := range []string{"queued", "in_progress", "waiting", "requested", "pending", "new_one"} {
		if got := githubState(status, ""); got != "running" {
			t.Errorf("status %q: %s, want running", status, got)
		}
	}

	for state, want := range map[string]string{"success": "passed", "pending": "running", "failure": "failed", "error": "failed"} {
		if got := commitState(state); got != want {
			t.Errorf("commit status %q: %s, want %s", state, got, want)
		}
	}

	for _, c := range []struct {
		status string
		allow  bool
		want   string
	}{
		{"success", false, "passed"}, {"success", true, "passed"}, {"skipped", false, "skipped"},
		{"failed", true, "skipped"}, {"canceled", true, "skipped"}, {"manual", true, "skipped"},
		{"failed", false, "failed"}, {"canceled", false, "failed"}, {"canceling", false, "failed"}, {"canceling", true, "failed"},
		{"manual", false, "running"}, {"created", false, "running"}, {"pending", false, "running"}, {"running", true, "running"}, {"new_one", false, "running"},
	} {
		if got := gitlabState(c.status, c.allow); got != c.want {
			t.Errorf("job %q, allow_failure %v: %s, want %s", c.status, c.allow, got, c.want)
		}
	}
}

func TestGitHubChecks(t *testing.T) {
	cases := []struct {
		name string
		poll ghPoll
		want string
	}{
		{"nothing", ghPoll{}, ""},
		{"finished run", ghPoll{runs: workflow(7, "completed", "success"), checks: action(41, "test", "completed", "success")}, "test=passed"},
		{"run goes on after its jobs", ghPoll{runs: workflow(7, "in_progress", ""), checks: action(41, "test", "completed", "success")}, "test=passed CI=running"},
		{"run goes on with a job", ghPoll{runs: workflow(7, "in_progress", ""), checks: action(41, "test", "queued", "")}, "test=running"},
		{"failed run without jobs", ghPoll{runs: workflow(7, "completed", "startup_failure")}, "CI=failed"},
		{"failed run with passed jobs", ghPoll{runs: workflow(7, "completed", "failure"), checks: action(41, "test", "completed", "success")}, "test=passed CI=failed"},
		{"skipped run without jobs", ghPoll{runs: workflow(7, "completed", "skipped")}, "CI=skipped"},
		{"jobs of another run do not count", ghPoll{runs: workflow(8, "completed", "success"), checks: action(41, "test", "completed", "success")}, "test=passed CI=passed"},
		{"external check and commit status", ghPoll{checks: external("ext", "completed", "failure"), statuses: commitStatus("old", "pending")}, "ext=failed old=running"},
		{"older commit", ghPoll{
			runs:   strings.ReplaceAll(workflow(7, "completed", "failure"), "HEAD", otherHead),
			checks: strings.ReplaceAll(external("ext", "completed", "failure"), "HEAD", otherHead),
		}, ""},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeCLI(t, "gh")
			f.github(testHead, c.poll)

			jobs, err := testRepo(t, platformGitHub).checks(context.Background(), testHead)
			if err != nil || jobs == nil || jobList(jobs) != c.want {
				t.Errorf("jobs = %q (nil: %v), err = %v, want %q", jobList(jobs), jobs == nil, err, c.want)
			}

			if calls := f.calls(); len(calls) != 3 || !strings.Contains(calls[0], "/actions/runs?") {
				t.Errorf("calls = %q, want the runs first", calls)
			}
		})
	}
}

func TestGitHubFailedJobs(t *testing.T) {
	f := newFakeCLI(t, "gh")
	f.github(testHead, ghPoll{
		runs: workflow(7, "completed", "failure") + "," + workflow(8, "completed", "startup_failure"),
		checks: action(41, "test", "completed", "failure") + "," +
			strings.Replace(external("ext", "completed", "timed_out"), `"title":null`, `"title":"two\nlines"`, 1),
		statuses: commitStatus("a", "error") + "," + strings.Replace(commitStatus("b", "failure"), "null", `"it broke"`, 1),
	})

	jobs, err := testRepo(t, platformGitHub).checks(context.Background(), testHead)
	if err != nil {
		t.Fatal(err)
	}

	want := []CIJob{
		{Name: "test", State: "failed", RerunID: "7", Reason: "failure", run: "7", logPath: "repos/owner/repo/actions/jobs/41/logs"},
		{Name: "ext", State: "failed", Reason: "two lines"},
		{Name: "CI", State: "failed", RerunID: "8", Reason: "startup_failure", run: "8"},
		{Name: "a", State: "failed", Reason: "error"},
		{Name: "b", State: "failed", Reason: "it broke"},
	}
	if !reflect.DeepEqual(jobs, want) {
		t.Errorf("jobs = %+v, want %+v", jobs, want)
	}
}

func TestGitHubReadsEveryPage(t *testing.T) {
	f := newFakeCLI(t, "gh")
	f.github(testHead, ghPoll{})

	page := func(entry string) string {
		return strings.ReplaceAll(`{"check_runs":[`+entry+`]}`, "HEAD", testHead)
	}
	f.answer("repos/owner/repo/commits/"+testHead+"/check-runs?per_page=100",
		fakeAnswer{stdout: page(external("a", "completed", "success")) + page(external("b", "completed", "failure"))})

	if jobs, err := testRepo(t, platformGitHub).checks(context.Background(), testHead); err != nil || jobList(jobs) != "a=passed b=failed" {
		t.Errorf("jobs = %q, err = %v", jobList(jobs), err)
	}
}

func TestGitLabChecks(t *testing.T) {
	const base = "projects/owner%2Frepo/"

	pipeline := func(id int, sha, ref, status string) string {
		return fmt.Sprintf(`{"id":%d,"sha":%q,"ref":%q,"status":%q}`, id, sha, ref, status)
	}

	cases := []struct {
		name, pipelines string
		jobs            map[int]string // per pipeline; asking for another one fails
		want            []CIJob
	}{
		{"no pipeline", `[]`, nil, []CIJob{}},
		{"older commit", `[` + pipeline(1, otherHead, "x", "failed") + `]`, nil, []CIJob{}},
		{"failed job", `[` + pipeline(1, testHead, "x", "running") + `]`, map[int]string{
			1: `[{"id":11,"name":"test","status":"failed","allow_failure":false,"failure_reason":"script_failure"},
{"id":12,"name":"lint","status":"failed","allow_failure":true,"failure_reason":"script_failure"},
{"id":13,"name":"old","status":"canceled","allow_failure":false,"failure_reason":null}]`,
		}, []CIJob{
			{Name: "test", State: "failed", RerunID: "11", Reason: "script_failure", run: "1", logPath: base + "jobs/11/trace"},
			{Name: "lint", State: "skipped", run: "1"},
			{Name: "old", State: "failed", RerunID: "13", Reason: "canceled", run: "1", logPath: base + "jobs/13/trace"},
			{Name: "pipeline 1", State: "running", run: "1"},
		}},
		{"failed pipeline without jobs", `[` + pipeline(1, testHead, "x", "failed") + `]`, map[int]string{1: `[]`},
			[]CIJob{{Name: "pipeline 1", State: "failed", Reason: "failed", run: "1"}}},
		{"newest pipeline of a ref, on two pages", `[` + pipeline(3, testHead, "x", "success") + `,` + pipeline(2, testHead, "refs/merge-requests/1/head", "skipped") + `]
[` + pipeline(1, testHead, "x", "failed") + `]`, map[int]string{
			3: `[{"id":31,"name":"a","status":"success"}][{"id":32,"name":"b","status":"success"}]`, 2: `[]`,
		}, []CIJob{{Name: "a", State: "passed", run: "3"}, {Name: "b", State: "passed", run: "3"}, {Name: "pipeline 2", State: "skipped", run: "2"}}},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeCLI(t, "glab")
			f.answer(base+"pipelines?sha="+testHead+"&per_page=100", fakeAnswer{stdout: c.pipelines})

			for id, body := range c.jobs {
				f.answer(fmt.Sprintf("%spipelines/%d/jobs?per_page=100", base, id), fakeAnswer{stdout: body})
			}

			jobs, err := testRepo(t, platformGitLab).checks(context.Background(), testHead)
			if err != nil || !reflect.DeepEqual(jobs, c.want) {
				t.Errorf("jobs = %+v, err = %v, want %+v", jobs, err, c.want)
			}
		})
	}
}

func TestChecksReportFailures(t *testing.T) {
	newFakeCLI(t, "gh")
	newFakeCLI(t, "glab")

	for _, platform := range []string{platformGitHub, platformGitLab} {
		if jobs, err := testRepo(t, platform).checks(context.Background(), testHead); err == nil || jobs != nil {
			t.Errorf("%s: jobs = %+v, err = %v, want an error", platform, jobs, err)
		}
	}
}

func TestRequest(t *testing.T) {
	pull := func(n int, state, sha, ref string) string {
		return fmt.Sprintf(`{"html_url":"u%d","state":%q,"head":{"sha":%q,"ref":%q}}`, n, state, sha, ref)
	}
	merge := func(n int, state, sha, ref string) string {
		return fmt.Sprintf(`{"web_url":"u%d","state":%q,"sha":%q,"source_branch":%q}`, n, state, sha, ref)
	}

	cases := []struct{ name, platform, body, want string }{
		{"none", platformGitHub, `[]`, ""},
		{"another head or branch", platformGitHub, `[` + pull(1, "open", otherHead, "x") + `,` + pull(2, "open", testHead, "y") + `]`, ""},
		{"open one first", platformGitHub, `[` + pull(1, "closed", testHead, "x") + `][` + pull(2, "open", testHead, "x") + `]`, "u2"},
		{"closed one", platformGitHub, `[` + pull(1, "closed", testHead, "x") + `]`, "u1"},
		{"gitlab, another head or branch", platformGitLab, `[` + merge(1, "opened", otherHead, "x") + `,` + merge(2, "opened", testHead, "y") + `]`, ""},
		{"gitlab, open one first", platformGitLab, `[` + merge(1, "merged", testHead, "x") + `,` + merge(2, "opened", testHead, "x") + `]`, "u2"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := testRepo(t, c.platform)
			f := newFakeCLI(t, r.bin)
			f.answer("repos/owner/repo/commits/"+testHead+"/pulls?per_page=100", fakeAnswer{stdout: c.body})
			f.answer("projects/owner%2Frepo/repository/commits/"+testHead+"/merge_requests?per_page=100", fakeAnswer{stdout: c.body})

			if got, err := r.request(context.Background(), testHead, "x"); err != nil || got != c.want {
				t.Errorf("url = %q, err = %v, want %q", got, err, c.want)
			}
		})
	}
}

const githubRemote = "git@github.com:owner/repo.git"

// pushedRepo returns a checkout whose branch feature/x is pushed to the remote origin with this URL.
// ssh is a script that serves a local bare repository, so git talks to no host. The settings of the
// developer are out of reach: a GIT_SSH_COMMAND of the session would win over core.sshCommand.
func pushedRepo(t *testing.T, url string) (root, bare string) {
	t.Helper()
	gittest.Isolate(t)

	root = newRepo(t, map[string]string{"a": "a\n"})
	bare = filepath.Join(t.TempDir(), "remote.git")
	ssh := writeScript(t, t.TempDir(), "ssh", "#!/bin/sh\nexec git upload-pack '"+bare+"'\n")

	for _, args := range [][]string{
		{"switch", "-q", "-c", "feature/x"},
		{"init", "-q", "--bare", bare},
		{"push", "-q", bare, "feature/x"},
		{"remote", "add", "origin", url},
		{"config", "ssh.variant", "simple"},
		{"config", "core.sshCommand", ssh},
	} {
		gittest.Run(t, root, args...)
	}

	return root, bare
}

// ciInput polls once and asks for no cause.
func ciInput() CIInput {
	return CIInput{Branch: "feature/x", WaitMs: new(int64(0)), Classify: new(false)}
}

// callCI runs ci with a decision backend that fails.
func callCI(ctx context.Context, dir string, in CIInput, lim ciLimits) (*CIResult, error) {
	return ci(ctx, dir, in, func(context.Context, api.DecideInput) (*api.DecideOutput, error) {
		return nil, errors.New("no backend")
	}, lim)
}

// mustCI runs ci and checks what holds for every result.
func mustCI(t *testing.T, dir string, in CIInput, lim ciLimits) *CIResult {
	t.Helper()

	if err := in.Check(); err != nil {
		t.Fatal(err)
	}

	res, err := callCI(context.Background(), dir, in, lim)
	if err != nil {
		t.Fatal(err)
	}

	encodeCI(t, res)

	return res
}

// encodeCI returns the output of the command and checks that it has a list of jobs and no password.
func encodeCI(t *testing.T, res *CIResult) string {
	t.Helper()

	out, err := EncodeJSON(res)
	if err != nil {
		t.Fatal(err)
	}

	for _, part := range []string{`"jobs":null`, "secret", "user:", "://user"} {
		if strings.Contains(string(out), part) {
			t.Errorf("output = %s, must not contain %q", out, part)
		}
	}

	return string(out)
}

func TestCIInputCheck(t *testing.T) {
	cases := []struct {
		name string
		in   CIInput
		want string
	}{
		{"branch only", CIInput{Branch: "x"}, ""},
		{"no branch", CIInput{}, "branch is required"},
		{"leading dash", CIInput{Branch: "-x"}, `branch must not start with "-", got "-x"`},
		{"github", CIInput{Branch: "x", Platform: "github"}, ""},
		{"gitlab", CIInput{Branch: "x", Platform: "gitlab"}, ""},
		{"unknown platform", CIInput{Branch: "x", Platform: "GitHub"}, `platform must be github or gitlab, got "GitHub"`},
		{"wait -1", CIInput{Branch: "x", WaitMs: new(int64(-1))}, "wait_ms must be from 0 to 570000, got -1"},
		{"wait 0", CIInput{Branch: "x", WaitMs: new(int64(0))}, ""},
		{"longest wait", CIInput{Branch: "x", WaitMs: new(int64(570_000))}, ""},
		{"wait too long", CIInput{Branch: "x", WaitMs: new(int64(570_001))}, "wait_ms must be from 0 to 570000, got 570001"},
		{"0 lines", CIInput{Branch: "x", LogLines: new(0)}, "log_lines must be from 1 to 200, got 0"},
		{"1 line", CIInput{Branch: "x", LogLines: new(1)}, ""},
		{"200 lines", CIInput{Branch: "x", LogLines: new(200)}, ""},
		{"201 lines", CIInput{Branch: "x", LogLines: new(201)}, "log_lines must be from 1 to 200, got 201"},
	}

	for _, c := range cases {
		got := ""
		if err := c.in.Check(); err != nil {
			got = err.Error()
		}

		if got != c.want {
			t.Errorf("%s: err = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestRemoteLabel(t *testing.T) {
	for _, name := range []string{"origin", "up_stream-2.x", "_a"} {
		if got := remoteLabel(name); got != `the remote "`+name+`"` {
			t.Errorf("%s: %s", name, got)
		}
	}

	for _, value := range []string{"", "https://user:" + "secret@github.com/owner/repo", githubRemote, "/srv/repo", "../repo", "team/x", "-x", ".x", "a\n"} {
		if got := remoteLabel(value); got != "the remote of the branch" {
			t.Errorf("%q: %s", value, got)
		}
	}
}

// Every case ends before the first request.
func TestCIBlockedAndErrors(t *testing.T) {
	cases := []struct {
		name, url, status, detail string
		prepare                   func(t *testing.T, root, bare string, in *CIInput)
	}{
		{"no branch", githubRemote, "blocked", `the branch "nope" does not exist here`,
			func(_ *testing.T, _, _ string, in *CIInput) { in.Branch = "nope" }},
		{"a tag is no branch", githubRemote, "blocked", `the branch "v1" does not exist here`,
			func(t *testing.T, root, _ string, in *CIInput) {
				t.Helper()
				gittest.Run(t, root, "tag", "v1")
				in.Branch = "v1"
			}},
		{"no remote", githubRemote, "blocked", `not pushed: there is no remote "origin"`,
			func(t *testing.T, root, _ string, _ *CIInput) {
				t.Helper()
				gittest.Run(t, root, "remote", "remove", "origin")
			}},
		{"not pushed", githubRemote, "blocked", `not pushed: the remote "origin" has no branch "main"`,
			func(_ *testing.T, _, _ string, in *CIInput) { in.Branch = "main" }},
		{"older commit pushed", githubRemote, "blocked", `not pushed: the remote "origin" has another commit on "feature/x"`,
			func(t *testing.T, root, _ string, _ *CIInput) {
				t.Helper()
				shell(t, root, gitCommit+"--allow-empty -m x")
			}},
		{"a longer ref with the same end", githubRemote, "blocked", `not pushed: the remote "origin" has no branch "feature/x"`,
			func(t *testing.T, root, bare string, _ *CIInput) {
				t.Helper()

				gittest.Run(t, root, "push", "-q", bare, ":feature/x", "HEAD:refs/heads/y/refs/heads/feature/x")
			}},
		{"the remote fails", githubRemote, "error", `the remote "origin" cannot be read (git ls-remote: exit 128)`,
			func(t *testing.T, root, _ string, _ *CIInput) {
				t.Helper()
				gittest.Run(t, root, "config", "core.sshCommand", "false")
			}},
		{"unknown host", "git@git.example.com:owner/repo.git", "error", `the host of the remote "origin" is neither github.com nor gitlab.com; name the platform`, nil},
		{"no repository", "git@github.com:repo.git", "error", `the URL of the remote "origin" names no repository`, nil},
		{"too many segments for GitHub", "git@github.com:a/b/c.git", "error", `the URL of the remote "origin" names no repository`, nil},
		{"no CLI", githubRemote, "error", "gh was not found: ",
			func(t *testing.T, _, _ string, _ *CIInput) { t.Helper(); t.Setenv("PATH", onlyGit(t)) }},
		{"no CLI of the named platform", githubRemote, "error", "glab was not found: ",
			func(t *testing.T, _, _ string, in *CIInput) {
				t.Helper()
				t.Setenv("PATH", onlyGit(t))
				in.Platform = "gitlab"
			}},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeCLI(t, "gh")
			root, bare := pushedRepo(t, c.url)
			in := ciInput()

			if c.prepare != nil {
				c.prepare(t, root, bare, &in)
			}

			res := mustCI(t, root, in, testCI())
			if res.Status != c.status || !strings.HasPrefix(res.Detail, c.detail) || res.Polls != 0 || len(res.Jobs) != 0 {
				t.Errorf("result = %+v, want %s with %q", res, c.status, c.detail)
			}

			if calls := f.calls(); calls != nil {
				t.Errorf("calls = %q, want none", calls)
			}
		})
	}
}

func TestCIPlatformOfAnotherHost(t *testing.T) {
	root, _ := pushedRepo(t, "git@git.example.com:owner/repo.git")
	head := gittest.Run(t, root, "rev-parse", "HEAD")
	f := newFakeCLI(t, "gh")
	f.github(head, ghPoll{checks: external("a", "completed", "success")})

	in := ciInput()
	in.Platform = "github"

	if res := mustCI(t, root, in, testCI()); res.Status != "passed" || res.Platform != "github" || res.Head != head {
		t.Errorf("result = %+v", res)
	}

	for _, call := range f.calls() {
		if !strings.HasPrefix(call, "api --hostname=git.example.com ") {
			t.Errorf("call = %q, want the host of the remote", call)
		}
	}
}

func TestCIRemoteIsAURL(t *testing.T) {
	const (
		sshURL = "ssh://user:" + "secret@github.com/owner/repo.git"
		webURL = "https://user:" + "secret@github.com/owner/repo.git"
	)

	cases := []struct {
		name, value, status, detail string
		prepare                     func(t *testing.T, root string)
	}{
		{"pushed", sshURL, "passed", "", nil},
		{"insteadOf", webURL, "passed", "", func(t *testing.T, root string) {
			t.Helper()

			gittest.Run(t, root, "config", "url.git@github.com:owner/.insteadOf", "https://user:"+"secret@github.com/owner/")
		}},
		{"another commit", sshURL, "blocked", `not pushed: the remote of the branch has another commit on "feature/x"`,
			func(t *testing.T, root string) { t.Helper(); shell(t, root, gitCommit+"--allow-empty -m x") }},
		{"the remote fails", sshURL, "error", "the remote of the branch cannot be read (git ls-remote: exit 128)",
			func(t *testing.T, root string) {
				t.Helper()
				gittest.Run(t, root, "config", "core.sshCommand", "false")
			}},
		{"unknown host", "ssh://user:secret@git.example.com/owner/repo.git", "error",
			"the host of the remote of the branch is neither github.com nor gitlab.com; name the platform", nil},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root, _ := pushedRepo(t, githubRemote)
			gittest.Run(t, root, "remote", "remove", "origin")
			gittest.Run(t, root, "config", "branch.feature/x.remote", c.value)

			if c.prepare != nil {
				c.prepare(t, root)
			}

			newFakeCLI(t, "gh").github(gittest.Run(t, root, "rev-parse", "HEAD"), ghPoll{checks: external("a", "completed", "success")})

			if res := mustCI(t, root, ciInput(), testCI()); res.Status != c.status || res.Detail != c.detail {
				t.Errorf("result = %+v, want %s with %q", res, c.status, c.detail)
			}
		})
	}
}

func TestCIRemoteWithALeadingDash(t *testing.T) {
	root, _ := pushedRepo(t, githubRemote)
	marker := filepath.Join(t.TempDir(), "marker")
	config := readFile(t, root, ".git/config")
	writeFile(t, root, ".git/config", config+"[branch \"feature/x\"]\n\tremote = \"--upload-pack=touch "+marker+"\"\n")

	if res := mustCI(t, root, ciInput(), testCI()); res.Status != "error" || res.Detail != "the configured remote of the branch cannot be used" || exists(marker) {
		t.Errorf("result = %+v", res)
	}
}

func TestCIPollLoop(t *testing.T) {
	const (
		anyPolls = -1
		noChecks = "no checks seen yet; none needs two answers at least 90 s apart"
	)

	var (
		passing = external("a", "completed", "success")
		failing = external("b", "completed", "failure")
		waiting = external("c", "in_progress", "")
		skipped = external("s", "completed", "skipped")

		empty       = ghPoll{}
		good        = ghPoll{checks: passing}
		bad         = ghPoll{checks: failing + "," + waiting}
		running     = ghPoll{checks: waiting}
		onlySkipped = ghPoll{runs: workflow(9, "completed", "skipped"), checks: skipped}
		broken      = ghPoll{fail: &fakeAnswer{code: 1, stderr: "boom"}}
		loggedOut   = ghPoll{fail: &fakeAnswer{code: 4, stderr: "log in"}}
	)

	cases := []struct {
		name   string
		polls  []ghPoll
		gap    time.Duration
		wait   int64
		status string
		count  int
		jobs   string
		detail string
	}{
		{"passed", []ghPoll{good}, time.Hour, 60_000, "passed", 1, "a=passed", ""},
		{"running, then passed", []ghPoll{running, good}, time.Hour, 60_000, "passed", 2, "a=passed", ""},
		{"failed while others run", []ghPoll{bad}, time.Hour, 60_000, "failed", 1, "b=failed c=running", ""},
		{"0 polls once", []ghPoll{running}, time.Hour, 0, "running", 1, "c=running", ""},
		{"the wait ends", []ghPoll{running}, time.Hour, 1000, "running", anyPolls, "c=running", ""},

		{"one empty answer proves nothing", []ghPoll{empty}, 0, 0, "running", 1, "", noChecks},
		{"two empty answers", []ghPoll{empty}, time.Nanosecond, 60_000, "none", 2, "", "no checks on github.com/owner/repo; required checks were not read"},
		{"empty answers too close", []ghPoll{empty, empty, good}, time.Hour, 60_000, "passed", 3, "a=passed", ""},
		{"empty until the end", []ghPoll{empty}, time.Hour, 1500, "running", anyPolls, "", noChecks},

		{"one skipped answer proves nothing", []ghPoll{onlySkipped}, 0, 0, "running", 1, "s=skipped CI=skipped", ""},
		{"two skipped answers", []ghPoll{onlySkipped}, time.Nanosecond, 60_000, "passed", 2, "s=skipped CI=skipped", ""},
		{"skipped answers too close", []ghPoll{onlySkipped, onlySkipped, bad}, time.Hour, 60_000, "failed", 3, "b=failed c=running", ""},
		{"skipped until the end", []ghPoll{onlySkipped}, time.Hour, 1500, "running", anyPolls, "s=skipped CI=skipped", ""},
		{"the real jobs come second", []ghPoll{onlySkipped, {checks: skipped + "," + failing}}, time.Nanosecond, 60_000, "failed", 2, "s=skipped b=failed", ""},
		{"a running answer in between", []ghPoll{onlySkipped, running, onlySkipped}, time.Nanosecond, 60_000, "passed", 4, "s=skipped CI=skipped", ""},
		{"empty before skipped", []ghPoll{empty, onlySkipped}, time.Nanosecond, 60_000, "passed", 3, "s=skipped CI=skipped", ""},
		{"skipped next to passed", []ghPoll{{checks: skipped + "," + passing}}, time.Hour, 60_000, "passed", 1, "s=skipped a=passed", ""},

		{"a poll fails", []ghPoll{broken, good}, time.Hour, 60_000, "passed", 2, "a=passed", "1 of 2 polls failed, the last with: gh api: exit 1: boom"},
		{"every poll fails", []ghPoll{broken}, time.Hour, 0, "error", 1, "", "1 of 1 polls failed, the last with: gh api: exit 1: boom"},
		{"not logged in", []ghPoll{loggedOut}, time.Hour, 60_000, "error", 1, "", "gh is not logged in: gh api: exit 4: log in"},
		{"HTTP 401", []ghPoll{{fail: &fakeAnswer{code: 1, stderr: "gh: Bad credentials (HTTP 401)"}}}, time.Hour, 60_000, "error", 1, "",
			"gh is not logged in: gh api: exit 1: gh: Bad credentials (HTTP 401)"},
		{"logged out after an answer", []ghPoll{running, loggedOut}, time.Hour, 60_000, "error", 2, "c=running", "gh is not logged in: gh api: exit 4: log in"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root, _ := pushedRepo(t, githubRemote)
			newFakeCLI(t, "gh").github(gittest.Run(t, root, "rev-parse", "HEAD"), c.polls...)

			lim, in := testCI(), ciInput()
			lim.gap, in.WaitMs = c.gap, &c.wait

			res := mustCI(t, root, in, lim)
			if res.Status != c.status || jobList(res.Jobs) != c.jobs || res.Detail != c.detail {
				t.Errorf("status = %q, jobs = %q, detail = %q, want %q, %q, %q", res.Status, jobList(res.Jobs), res.Detail, c.status, c.jobs, c.detail)
			}

			if c.count != anyPolls && res.Polls != c.count {
				t.Errorf("polls = %d, want %d", res.Polls, c.count)
			}

			if c.count == anyPolls && res.WaitedMs < c.wait {
				t.Errorf("waited %d ms, want at least %d", res.WaitedMs, c.wait)
			}
		})
	}
}

func TestCIOutput(t *testing.T) {
	root, _ := pushedRepo(t, githubRemote)
	head := gittest.Run(t, root, "rev-parse", "HEAD")
	newFakeCLI(t, "gh").github(head, ghPoll{checks: external("a", "completed", "success") + "," + external("b", "completed", "failure")})

	// The command works from a directory below the root.
	writeFile(t, root, "sub/n", "n\n")

	res := mustCI(t, filepath.Join(root, "sub"), ciInput(), testCI())
	res.WaitedMs = 0

	want := `{"status":"failed","head":"` + head + `","platform":"github","url":"","waitedMs":0,"polls":1,` +
		`"jobs":[{"name":"a","state":"passed"},{"name":"b","state":"failed","reason":"failure"}],"detail":""}` + "\n"
	if got := encodeCI(t, res); got != want {
		t.Errorf("output = %s, want %s", got, want)
	}
}

func TestCINoCheckout(t *testing.T) {
	// git stops at this file instead of finding a repository above the temp directory.
	dir := t.TempDir()
	writeFile(t, dir, ".git", "gitdir: /missing\n")

	if res, err := callCI(context.Background(), dir, ciInput(), testCI()); err == nil || res != nil {
		t.Errorf("no checkout: result = %+v, err = %v, want an error", res, err)
	}

	t.Setenv("PATH", t.TempDir())

	if res, err := callCI(context.Background(), dir, ciInput(), testCI()); err == nil || res != nil {
		t.Errorf("no git: result = %+v, err = %v, want an error", res, err)
	}
}

func TestCIInterrupted(t *testing.T) {
	root, _ := pushedRepo(t, githubRemote)
	f := newFakeCLI(t, "gh")
	f.mode("hang")

	pid := filepath.Join(f.dir, "pid")
	ctx := endAt(t, pid)

	if res, err := callCI(ctx, root, ciInput(), testCI()); !errors.Is(err, errInterrupted) || res != nil {
		t.Errorf("result = %+v, err = %v", res, err)
	}

	checkGone(t, waitForFile(pid))

	if res, err := callCI(ctx, root, ciInput(), testCI()); !errors.Is(err, errInterrupted) || res != nil {
		t.Errorf("ended before the start: result = %+v, err = %v", res, err)
	}
}

// The limit of the whole call is a failed request, not an interruption.
func TestCITotalLimit(t *testing.T) {
	root, _ := pushedRepo(t, githubRemote)
	newFakeCLI(t, "gh").mode("hang")

	lim, in := testCI(), ciInput()
	lim.total, in.WaitMs = 2*time.Second, new(int64(60_000))

	if res := mustCI(t, root, in, lim); res.Status != "error" || res.Detail == "" {
		t.Errorf("result = %+v, want an error", res)
	}
}

func TestCIUsesTheRealLimits(t *testing.T) {
	root, _ := pushedRepo(t, githubRemote)
	in := ciInput()
	in.Branch = "main"

	if res, err := CI(context.Background(), root, in, nil); err != nil || res.Status != "blocked" {
		t.Errorf("result = %+v, err = %v", res, err)
	}
}

func TestCutLog(t *testing.T) {
	const marker = "##[error]"

	cases := []struct {
		name, text  string
		github      bool
		lines       int
		log, reason string
	}{
		{"empty", "", true, 50, "", ""},
		{"last lines", "1\n2\n3\n", false, 2, "2\n3", ""},
		{"fewer lines than wanted", "1\r\n2\r\n", false, 50, "1\r\n2", ""},
		{"behind the last error", "a\n" + marker + "one\nb\nT " + marker + " two  words\r\ncleanup\n", true, 2, "b\nT " + marker + " two  words", "two words"},
		{"the marker means nothing on GitLab", marker + "one\nb\n", false, 50, marker + "one\nb", ""},
		{"invalid UTF-8", "a\xffb\n", false, 50, "a\uFFFDb", ""},
		{"bytes, from the next line", strings.Repeat("a", 10) + "\n" + strings.Repeat("b", 15_990), false, 50, strings.Repeat("b", 15_990), ""},
		{"bytes, at a line start", "x\n" + strings.Repeat("b", 16_000), false, 50, strings.Repeat("b", 16_000), ""},
		{"bytes, inside a character of one line", strings.Repeat("ä", 8000) + "x", false, 50, strings.Repeat("ä", 7999) + "x", ""},
		{"bytes, a long line before the end", strings.Repeat("a", 20_000) + "\nerr", false, 50, strings.Repeat("a", 15_996) + "\nerr", ""},
		{"exactly the limit", strings.Repeat("a", 16_000), false, 50, strings.Repeat("a", 16_000), ""},
		{"long reason", marker + strings.Repeat("r", 400), true, 50, marker + strings.Repeat("r", 400), strings.Repeat("r", 300)},
	}

	for _, c := range cases {
		log, reason := cutLog(c.text, c.github, c.lines)
		if log != c.log || reason != c.reason {
			t.Errorf("%s: log = %.60q (%d bytes), reason = %.60q, want %.60q (%d bytes), %.60q", c.name, log, len(log), reason, c.log, len(c.log), c.reason)
		}
	}
}

// failedJob prepares a branch with a failed job 41 of the run 7 while the job lint still runs.
func failedJob(t *testing.T) (f *fakeCLI, root, head string) {
	t.Helper()

	root, _ = pushedRepo(t, githubRemote)
	head = gittest.Run(t, root, "rev-parse", "HEAD")
	f = newFakeCLI(t, "gh")
	f.github(head, ghPoll{
		runs:   workflow(7, "in_progress", ""),
		checks: action(41, "test", "completed", "failure") + "," + action(42, "lint", "in_progress", ""),
	})

	return f, root, head
}

const logPath41 = "repos/owner/repo/actions/jobs/41/logs"

func TestCIFinish(t *testing.T) {
	const (
		body = "start\n\x1b[31mred\x1b[0m\n##[error]Process completed with exit code 1.\ncleanup\n"
		log  = "start\n\x1b[31mred\x1b[0m\n##[error]Process completed with exit code 1."
	)

	for _, old := range []bool{false, true} {
		t.Run(fmt.Sprintf("older gh: %v", old), func(t *testing.T) {
			f, root, head := failedJob(t)
			f.answer(logPath41, fakeAnswer{stdout: body})
			f.answer("repos/owner/repo/commits/"+head+"/pulls?per_page=100", fakeAnswer{
				stdout: `[{"html_url":"https://github.com/owner/repo/pull/11","state":"open","head":{"sha":"` + otherHead + `","ref":"feature/x"}},` +
					`{"html_url":"https://github.com/owner/repo/pull/12","state":"open","head":{"sha":"` + head + `","ref":"feature/x"}}]`,
			})

			if old {
				f.mode("old")
			}

			var asked []api.DecideInput

			decide := func(_ context.Context, in api.DecideInput) (*api.DecideOutput, error) {
				asked = append(asked, in)

				return &api.DecideOutput{Choice: new("code-caused"), Probabilities: map[string]float64{"code-caused": 0.83, "flaky-infra": 0.17}}, nil
			}

			in := ciInput()
			in.Classify = nil // on by default

			res, err := ci(context.Background(), root, in, decide, testCI())
			if err != nil {
				t.Fatal(err)
			}

			want := []CIJob{
				{
					Name: "test", State: "failed", RerunID: "7", Reason: "Process completed with exit code 1.", Log: log,
					Cause: "code-caused", P: new(0.83), run: "7", logPath: logPath41,
				},
				{Name: "lint", State: "running", run: "7"},
			}
			if res.Status != "failed" || res.URL != "https://github.com/owner/repo/pull/12" || res.Detail != "" || !reflect.DeepEqual(res.Jobs, want) {
				t.Errorf("result = %+v, want jobs %+v", res, want)
			}

			question := []api.DecideInput{{
				State: "Job: test\n\nLog:\n" + log, Type: "choice", Instructions: "Why did this CI job fail?",
				Options: map[string]string{
					"flaky-infra": "the runner, the network, a timeout or a service that was down",
					"code-caused": "a test, the build, lint or types fail because of the change",
				},
			}}
			if !reflect.DeepEqual(asked, question) {
				t.Errorf("asked = %+v, want %+v", asked, question)
			}

			if out := encodeCI(t, res); !strings.Contains(out, `\u001b[31mred`) || strings.Contains(out, "\x1b") {
				t.Errorf("output = %q, want the escape character encoded", out)
			}

			for _, call := range f.calls() {
				if strings.Contains(call, "--allow-escape-sequences") && !strings.HasSuffix(call, "/logs") {
					t.Errorf("call = %q, only a log call gets the flag", call)
				}
			}
		})
	}
}

func TestCIFinishGitLab(t *testing.T) {
	const base = "projects/group%2Fsub%2Frepo/"

	root, _ := pushedRepo(t, "git@gitlab.com:group/sub/repo.git")
	head := gittest.Run(t, root, "rev-parse", "HEAD")
	f := newFakeCLI(t, "glab")
	f.answer(base+"pipelines?sha="+head+"&per_page=100", fakeAnswer{stdout: `[{"id":1,"sha":"` + head + `","ref":"feature/x","status":"failed"}]`})
	f.answer(base+"pipelines/1/jobs?per_page=100", fakeAnswer{stdout: `[{"id":11,"name":"test","status":"failed","failure_reason":"script_failure"}]`})
	f.answer(base+"repository/commits/"+head+"/merge_requests?per_page=100",
		fakeAnswer{stdout: `[{"web_url":"https://gitlab.com/group/sub/repo/-/merge_requests/3","state":"opened","sha":"` + head + `","source_branch":"feature/x"}]`})
	f.answer(base+"jobs/11/trace", fakeAnswer{stdout: "1\n2\n\x1b[31m3\n"})

	in := ciInput()
	in.LogLines = new(2)

	res := mustCI(t, root, in, testCI())
	if res.Status != "failed" || res.Platform != "gitlab" || res.URL != "https://gitlab.com/group/sub/repo/-/merge_requests/3" || res.Detail != "" ||
		len(res.Jobs) != 1 || res.Jobs[0].RerunID != "11" || res.Jobs[0].Reason != "script_failure" || res.Jobs[0].Log != "2\n\x1b[31m3" {
		t.Errorf("result = %+v", res)
	}

	for _, call := range f.calls() {
		if strings.Contains(call, "--allow-escape-sequences") {
			t.Errorf("call = %q, glab does not know the flag", call)
		}
	}
}

func TestCIFinishFailuresAreNotes(t *testing.T) {
	f, root, head := failedJob(t)
	f.answer(logPath41, fakeAnswer{code: 1, stderr: "gone"})
	f.answer("repos/owner/repo/commits/"+head+"/pulls?per_page=100", fakeAnswer{code: 1, stderr: "nope"})

	in := ciInput()
	in.Classify = new(true)

	res, err := ci(context.Background(), root, in, func(context.Context, api.DecideInput) (*api.DecideOutput, error) {
		t.Error("a job without a log must not be asked")

		return nil, errors.New("asked")
	}, testCI())
	if err != nil {
		t.Fatal(err)
	}

	want := "the pull or merge request could not be read: gh api: exit 1: nope; " +
		"1 of 1 logs could not be read, the first error: gh api: exit 1: gone; " +
		"failed jobs without a log, not asked for a cause: 1"
	if res.Status != "failed" || res.URL != "" || res.Detail != want || res.Jobs[0].Log != "" || res.Jobs[0].Reason != "failure" || res.Jobs[0].Cause != "" {
		t.Errorf("result = %+v, want the detail %q", res, want)
	}
}

func TestCICauseFailures(t *testing.T) {
	cases := []struct {
		name   string
		answer *api.DecideOutput
		err    error
		want   string
	}{
		{"backend fails", nil, errors.New("daemon\nnot reachable"), "daemon not reachable"},
		{"no choice", &api.DecideOutput{}, nil, "the answer names no known cause"},
		{"unknown choice", &api.DecideOutput{Choice: new("other"), Probabilities: map[string]float64{"other": 1}}, nil, "the answer names no known cause"},
		{"no probability", &api.DecideOutput{Choice: new("flaky-infra"), Probabilities: map[string]float64{"code-caused": 1}}, nil, "the answer has no probability"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f, root, _ := failedJob(t)
			f.answer(logPath41, fakeAnswer{stdout: "x\n"})

			in := ciInput()
			in.Classify = new(true)

			res, err := ci(context.Background(), root, in, func(context.Context, api.DecideInput) (*api.DecideOutput, error) { return c.answer, c.err }, testCI())
			if err != nil {
				t.Fatal(err)
			}

			if want := "1 questions about a cause failed, the first error: " + c.want; res.Status != "failed" || res.Detail != want {
				t.Errorf("status = %q, detail = %q, want %q", res.Status, res.Detail, want)
			}

			if out := encodeCI(t, res); strings.Contains(out, `"cause"`) || strings.Contains(out, `"p"`) || !strings.Contains(out, `"log":"x"`) {
				t.Errorf("output = %s, want the log without a cause", out)
			}
		})
	}
}

func TestCIWithoutClassify(t *testing.T) {
	f, root, _ := failedJob(t)
	f.answer(logPath41, fakeAnswer{stdout: "x\n"})

	res, err := ci(context.Background(), root, ciInput(), func(context.Context, api.DecideInput) (*api.DecideOutput, error) {
		t.Error("the backend was asked")

		return nil, errors.New("asked")
	}, testCI())
	if err != nil || res.Detail != "" || res.Jobs[0].Log != "x" {
		t.Errorf("result = %+v, err = %v", res, err)
	}
}

func TestCILoginErrorSkipsTheFinish(t *testing.T) {
	root, _ := pushedRepo(t, githubRemote)
	f := newFakeCLI(t, "gh")
	f.github(gittest.Run(t, root, "rev-parse", "HEAD"), ghPoll{checks: external("c", "in_progress", "")}, ghPoll{fail: &fakeAnswer{code: 4, stderr: "log in"}})

	in := ciInput()
	in.WaitMs, in.Classify = new(int64(60_000)), new(true)

	res, err := ci(context.Background(), root, in, func(context.Context, api.DecideInput) (*api.DecideOutput, error) {
		t.Error("the backend was asked")

		return nil, errors.New("asked")
	}, testCI())
	if err != nil || res.Status != "error" || res.Polls != 2 || jobList(res.Jobs) != "c=running" || !strings.Contains(res.Detail, "not logged in") {
		t.Errorf("result = %+v, err = %v", res, err)
	}

	for _, call := range f.calls() {
		if strings.Contains(call, "/pulls?") || strings.HasSuffix(call, "/logs") {
			t.Errorf("call = %q after a login error", call)
		}
	}
}
