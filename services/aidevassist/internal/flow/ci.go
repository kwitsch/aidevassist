package flow

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/projcfg"
)

const (
	defaultWaitMs   = 270_000
	maxWaitMs       = 570_000
	defaultLogLines = 50
	maxLogLines     = 200
	maxJobLog       = 16_000 // bytes of log per job

	// errorMarker starts the message of a failed step in a log of GitHub Actions.
	errorMarker = "##[error]"
)

// The states of a result besides those of a job.
const (
	statusNone    = "none"
	statusError   = "error"
	statusBlocked = "blocked"
)

// Answers that prove nothing alone: each needs a second one of the same kind after ciLimits.gap.
const (
	kindEmpty   = "empty"
	kindSkipped = "only skipped"
)

// plainRemote matches a remote's name that is safe to print. A URL, a path or user info never matches.
var plainRemote = regexp.MustCompile(`\A[A-Za-z0-9_][A-Za-z0-9_.-]*\z`)

// CIInput is the input of ci.
type CIInput struct {
	Branch   string `json:"branch"`
	WaitMs   *int64 `json:"wait_ms"`   // nil: 270 000; 0 polls once
	Platform string `json:"platform"`  // github, gitlab; empty: from the remote's URL
	Classify *bool  `json:"classify"`  // nil: true
	LogLines *int   `json:"log_lines"` // nil: 50
}

// CIResult is the output of ci. Jobs is never null.
type CIResult struct {
	Status   string  `json:"status"` // passed, failed, running, none, error, blocked
	Head     string  `json:"head"`
	Platform string  `json:"platform"`
	URL      string  `json:"url"` // pull or merge request
	WaitedMs int64   `json:"waitedMs"`
	Polls    int     `json:"polls"`
	Jobs     []CIJob `json:"jobs"`
	Detail   string  `json:"detail"`
}

// Check reports input a caller has to correct; nothing has run.
func (in CIInput) Check() error {
	switch {
	case in.Branch == "":
		return errors.New("branch is required")
	case strings.HasPrefix(in.Branch, "-"):
		return fmt.Errorf(`branch must not start with "-", got %q`, in.Branch)
	case in.Platform != "" && in.Platform != platformGitHub && in.Platform != platformGitLab:
		return fmt.Errorf("platform must be github or gitlab, got %q", in.Platform)
	case in.WaitMs != nil && (*in.WaitMs < 0 || *in.WaitMs > maxWaitMs):
		return fmt.Errorf("wait_ms must be from 0 to %d, got %d", maxWaitMs, *in.WaitMs)
	case in.LogLines != nil && (*in.LogLines < 1 || *in.LogLines > maxLogLines):
		return fmt.Errorf("log_lines must be from 1 to %d, got %d", maxLogLines, *in.LogLines)
	}

	return nil
}

// Decide asks the daemon one question; it is only called with classify.
type Decide func(ctx context.Context, in api.DecideInput) (*api.DecideOutput, error)

// CI waits for the CI of the pushed head commit of a branch of the checkout that contains dir. It
// only reads. An error means that there is no result: no checkout, no git, or ctx ended.
func CI(ctx context.Context, dir string, in CIInput, decide Decide) (*CIResult, error) {
	return ci(ctx, dir, in, decide, ciLimits{
		interval: 30 * time.Second,
		gap:      90 * time.Second,
		call:     30 * time.Second,
		finish:   2 * time.Minute,
		total:    595 * time.Second, // under the ten minutes of the Bash tool
		grace:    5 * time.Second,
	})
}

// ciRun is the state of one ci call.
type ciRun struct {
	in     CIInput
	lim    ciLimits
	start  time.Time
	repo   ciRepo
	result *CIResult
	notes  []string // joined to the detail
}

func (r *ciRun) note(format string, args ...any) {
	r.notes = append(r.notes, fmt.Sprintf(format, args...))
}

func ci(ctx context.Context, dir string, in CIInput, decide Decide, lim ciLimits) (*CIResult, error) {
	r := &ciRun{in: in, lim: lim, start: time.Now(), result: &CIResult{Jobs: []CIJob{}}}

	// When work ends and ctx does not, the running call has failed; the end of ctx is an interruption.
	work, cancel := context.WithDeadline(ctx, r.start.Add(lim.total))
	defer cancel()

	root, err := projcfg.ExecGit{Bin: "git"}.Toplevel(work, dir)

	switch {
	case ctx.Err() != nil: // a lookup that was cut off looks like a missing repository
		return nil, errInterrupted
	case err != nil:
		return nil, err
	}

	if status, detail := r.locate(work, root); status != "" {
		r.result.Status = status
		r.note("%s", detail)
	} else if r.poll(work) {
		r.finish(work, decide)
	}

	if ctx.Err() != nil {
		return nil, errInterrupted
	}

	r.result.Detail = strings.Join(r.notes, "; ")

	return r.result, nil
}

// remoteLabel words the remote of a branch in a detail. The value may be a URL with a password, so
// only a plain name is quoted.
func remoteLabel(value string) string {
	if plainRemote.MatchString(value) {
		return fmt.Sprintf("the remote %q", value)
	}

	return "the remote of the branch"
}

// gitFailure words a failed git call without its message, which quotes the URL of the remote.
func gitFailure(sub string, err error) string {
	if code := exitCode(err); code >= 0 {
		return fmt.Sprintf("git %s: exit %d", sub, code)
	}

	return fmt.Sprintf("git %s: timed out or could not run", sub)
}

func firstLine(text string) string {
	line, _, _ := strings.Cut(text, "\n")

	return line
}

// locate finds the head commit, checks that it is pushed, and sets r.repo. A status ends the call.
func (r *ciRun) locate(ctx context.Context, root string) (status, detail string) {
	ref := "refs/heads/" + r.in.Branch // the full name keeps a tag or remote branch out

	out, err := git(ctx, root, "", "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	head := firstLine(out)

	switch {
	case exitCode(err) == 1:
		return statusBlocked, fmt.Sprintf("the branch %q does not exist here", r.in.Branch)
	case err != nil:
		return statusError, "the head of the branch cannot be read (" + gitFailure("rev-parse", err) + ")"
	case !commitPattern.MatchString(head):
		return statusError, "the head of the branch is no commit id"
	}

	r.result.Head = head

	remote, url, status, detail := findRemote(ctx, root, r.in.Branch)
	if status != "" {
		return status, detail
	}

	label := remoteLabel(remote)

	out, err = git(ctx, root, "", "ls-remote", remote, ref)
	if err != nil {
		return statusError, label + " cannot be read (" + gitFailure("ls-remote", err) + ")"
	}

	// The argument is a pattern: a longer ref that ends the same matches too.
	pushed := ""

	for line := range strings.SplitSeq(out, "\n") {
		if commit, name, _ := strings.Cut(line, "\t"); name == ref {
			pushed = commit
		}
	}

	switch pushed {
	case head:
		return r.choose(root, label, url)
	case "":
		return statusBlocked, fmt.Sprintf("not pushed: %s has no branch %q", label, r.in.Branch)
	default:
		return statusBlocked, fmt.Sprintf("not pushed: %s has another commit on %q", label, r.in.Branch)
	}
}

// findRemote returns the remote of the branch as configured and its URL. As git allows, the
// configured value may be a URL itself.
func findRemote(ctx context.Context, root, branch string) (remote, url, status, detail string) {
	out, err := git(ctx, root, "", "config", "--get", "branch."+branch+".remote")
	if err != nil && exitCode(err) != 1 {
		return "", "", statusError, "the remote of the branch cannot be read (" + gitFailure("config", err) + ")"
	}

	remote = strings.TrimSuffix(out, "\n")
	if remote == "" || remote == "." {
		remote = "origin"
	}

	if strings.HasPrefix(remote, "-") { // git would read it as an option
		return "", "", statusError, "the configured remote of the branch cannot be used"
	}

	out, err = git(ctx, root, "", "remote", "get-url", remote)
	if exitCode(err) == 2 { // no remote of that name
		if plainRemote.MatchString(remote) {
			return "", "", statusBlocked, fmt.Sprintf("not pushed: there is no remote %q", remote)
		}

		// Applies insteadOf and contacts nothing.
		out, err = git(ctx, root, "", "ls-remote", "--get-url", remote)
	}

	if err != nil {
		return "", "", statusError, "the URL of " + remoteLabel(remote) + " cannot be read (" + gitFailure("remote", err) + ")"
	}

	return remote, firstLine(out), "", ""
}

// choose sets the platform, its CLI and the repository.
func (r *ciRun) choose(root, label, url string) (status, detail string) {
	noRepository := "the URL of " + label + " names no repository"

	host, path, ok := parseRemote(url)
	if !ok {
		return statusError, noRepository
	}

	platform := r.in.Platform
	if platform == "" {
		switch host {
		case "github.com":
			platform = platformGitHub
		case "gitlab.com":
			platform = platformGitLab
		default:
			return statusError, "the host of " + label + " is neither github.com nor gitlab.com; name the platform"
		}
	}

	r.result.Platform = platform

	bin := "glab"
	if platform == platformGitHub {
		bin = "gh"

		if strings.Count(path, "/") != 1 {
			return statusError, noRepository
		}
	}

	if _, err := exec.LookPath(bin); err != nil {
		return statusError, bin + " was not found: " + err.Error()
	}

	r.repo = ciRepo{platform: platform, bin: bin, host: host, path: path, dir: root, lim: r.lim}

	return "", ""
}

// overall is the state of one answer, or the kind of an answer that proves nothing alone.
func overall(jobs []CIJob) string {
	count := map[string]int{}
	for _, j := range jobs {
		count[j.State]++
	}

	switch {
	case len(jobs) == 0:
		return kindEmpty
	case count[stateFailed] > 0:
		return stateFailed
	case count[stateRunning] > 0:
		return stateRunning
	case count[stateSkipped] == len(jobs):
		return kindSkipped
	default:
		return statePassed
	}
}

// poll asks the platform until the state is final, the wait is over or ctx ends, and sets the status.
// It reports whether there was a good answer and no login error ended the wait.
func (r *ciRun) poll(ctx context.Context) bool {
	wait := defaultWaitMs * time.Millisecond
	if r.in.WaitMs != nil {
		wait = time.Duration(*r.in.WaitMs) * time.Millisecond
	}

	var (
		answered bool
		failed   int
		last     string    // message of the last failed poll
		login    error     // it does not go away
		kind     string    // remembered answer that proves nothing alone
		first    time.Time // when it was asked for
	)

	for {
		r.result.Polls++
		asked := time.Now()

		jobs, err := r.repo.checks(ctx, r.result.Head)

		switch {
		case isLogin(err):
			r.result.Status, login = statusError, err
		case err != nil:
			failed++
			last = err.Error()
		default:
			answered, r.result.Jobs = true, jobs

			switch state := overall(jobs); {
			case state == statePassed || state == stateFailed:
				r.result.Status = state
			case state == stateRunning:
				kind = ""
			case state != kind:
				kind, first = state, asked
			case asked.Sub(first) >= r.lim.gap:
				r.result.Status = statePassed
				if state == kindEmpty {
					r.result.Status = statusNone
				}
			}
		}

		left := wait - time.Since(r.start)
		if r.result.Status != "" || left <= 0 || !pause(ctx, min(r.lim.interval, left)) {
			break
		}
	}

	r.result.WaitedMs = time.Since(r.start).Milliseconds()

	if failed > 0 {
		r.note("%d of %d polls failed, the last with: %s", failed, r.result.Polls, last)
	}

	switch {
	case login != nil:
		r.note("%s is not logged in: %v", r.repo.bin, login)

		return false
	case r.result.Status == statusNone:
		r.note("no checks on %s/%s; required checks were not read", r.repo.host, r.repo.path)
	case r.result.Status != "":
	case !answered:
		r.result.Status = statusError
	default:
		r.result.Status = stateRunning

		if len(r.result.Jobs) == 0 {
			r.note("no checks seen yet; none needs two answers at least 90 s apart")
		}
	}

	return answered
}

// pause waits for d and reports whether ctx is still open.
func pause(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// finish adds the pull request, and logs and causes of the failed jobs. A failure here is a note; the
// status never changes.
func (r *ciRun) finish(ctx context.Context, decide Decide) {
	ctx, cancel := context.WithTimeout(ctx, r.lim.finish)
	defer cancel()

	url, err := r.repo.request(ctx, r.result.Head, r.in.Branch)
	if err != nil {
		r.note("the pull or merge request could not be read: %v", err)
	}

	r.result.URL = url
	r.readLogs(ctx)

	if r.in.Classify == nil || *r.in.Classify {
		r.findCauses(ctx, decide)
	}
}

func (r *ciRun) readLogs(ctx context.Context) {
	lines := defaultLogLines
	if r.in.LogLines != nil {
		lines = *r.in.LogLines
	}

	var (
		asked, failed int
		first         error
	)

	for i := range r.result.Jobs {
		job := &r.result.Jobs[i]
		if job.State != stateFailed || job.logPath == "" {
			continue
		}

		asked++

		text, err := r.repo.log(ctx, job.logPath)
		if err != nil {
			failed++
			first = cmp.Or(first, err)

			continue
		}

		log, reason := cutLog(text, r.repo.platform == platformGitHub, lines)

		job.Log = log
		if reason != "" {
			job.Reason = reason
		}
	}

	if failed > 0 {
		r.note("%d of %d logs could not be read, the first error: %v", failed, asked, first)
	}
}

// cutLog returns the last lines of a log, at most maxJobLog bytes. On GitHub the log ends with the
// last error, because cleanup steps follow it, and the reason is the text of that error.
func cutLog(text string, github bool, lines int) (log, reason string) {
	text = strings.ToValidUTF8(text, "\uFFFD")

	if i := strings.LastIndex(text, errorMarker); github && i >= 0 {
		end := i + len(errorMarker)
		line := firstLine(text[end:])
		text, reason = text[:end+len(line)], oneLine(line, maxMessage)
	}

	all := strings.Split(strings.TrimRight(text, "\r\n"), "\n")
	text = strings.Join(all[max(0, len(all)-lines):], "\n")

	if len(text) <= maxJobLog {
		return text, reason
	}

	// Begin at a line start when that keeps at least half of the limit, else at a whole character.
	from := len(text) - maxJobLog
	if i := strings.IndexByte(text[from-1:], '\n'); i >= 0 && len(text)-(from+i) >= maxJobLog/2 {
		from += i
	}

	for !utf8.RuneStart(text[from]) {
		from++
	}

	return text[from:], reason
}

// findCauses asks one question per failed job with a log; a name alone is no evidence.
func (r *ciRun) findCauses(ctx context.Context, decide Decide) {
	var (
		silent, failed int
		first          error
	)

	for i := range r.result.Jobs {
		job := &r.result.Jobs[i]
		if job.State != stateFailed {
			continue
		}

		if job.Log == "" {
			silent++

			continue
		}

		if err := job.findCause(ctx, decide); err != nil {
			failed++
			first = cmp.Or(first, err)
		}
	}

	if failed > 0 {
		r.note("%d questions about a cause failed, the first error: %s", failed, oneLine(first.Error(), maxMessage))
	}

	if silent > 0 {
		r.note("failed jobs without a log, not asked for a cause: %d", silent)
	}
}

func (j *CIJob) findCause(ctx context.Context, decide Decide) error {
	options := map[string]string{
		"flaky-infra": "the runner, the network, a timeout or a service that was down",
		"code-caused": "a test, the build, lint or types fail because of the change",
	}

	out, err := decide(ctx, api.DecideInput{
		State:        "Job: " + j.Name + "\n\nLog:\n" + j.Log,
		Type:         "choice",
		Instructions: "Why did this CI job fail?",
		Options:      options,
	})
	if err != nil {
		return err
	}

	if out.Choice == nil || options[*out.Choice] == "" {
		return errors.New("the answer names no known cause")
	}

	p, ok := out.Probabilities[*out.Choice]
	if !ok {
		return errors.New("the answer has no probability")
	}

	j.Cause, j.P = *out.Choice, &p

	return nil
}
