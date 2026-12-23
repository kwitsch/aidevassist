package flow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	platformGitHub = "github"
	platformGitLab = "gitlab"

	escapeFlag = "--allow-escape-sequences"

	maxAnswer  = 8 << 20   // bytes of one list answer; a larger one is an error, never a cut list
	maxStderr  = 4000      // bytes kept from the start of stderr
	maxMessage = 300       // bytes of a message or reason
	maxLogEnd  = 256 << 10 // bytes kept from the end of a job's log
)

var (
	repoPath  = regexp.MustCompile(`\A[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)+\z`)
	scpRemote = regexp.MustCompile(`\A(?:[^@:/]+@)?([A-Za-z0-9][A-Za-z0-9.-]*):(.+)\z`)
)

// ciLimits are the bounds no caller can change; tests use smaller ones.
type ciLimits struct {
	interval time.Duration // between polls
	gap      time.Duration // between the two answers that prove none, or passed with only skipped entries
	call     time.Duration // for one gh or glab call
	finish   time.Duration // for the pull request, logs and causes after the wait
	total    time.Duration // for the whole call
	grace    time.Duration // between SIGTERM and SIGKILL
}

// ciRepo is the repository on its platform and the CLI that reads it.
type ciRepo struct {
	platform, bin string // github and gh, or gitlab and glab
	host, path    string // github.com, owner/repo
	dir           string // working directory of the calls: the checkout root
	lim           ciLimits
}

// parseRemote returns the host and the repository path of a remote URL. It never returns the URL
// itself, which may hold a password.
func parseRemote(raw string) (host, path string, ok bool) {
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil || !slices.Contains([]string{"https", "http", "ssh", "git"}, u.Scheme) {
			return "", "", false
		}

		host, path = u.Hostname(), u.Path
	} else if m := scpRemote.FindStringSubmatch(raw); m != nil {
		host, path = m[1], m[2]
	}

	path = strings.TrimSuffix(strings.TrimPrefix(path, "/"), ".git")

	// A segment . or .. would address another API path.
	dots := func(segment string) bool { return segment == "." || segment == ".." }
	if host == "" || !repoPath.MatchString(path) || slices.ContainsFunc(strings.Split(path, "/"), dots) {
		return "", "", false
	}

	return strings.ToLower(host), path, true
}

// oneLine joins the words of text and keeps at most limit bytes, without half a character.
func oneLine(text string, limit int) string {
	text = strings.Join(strings.Fields(strings.ToValidUTF8(text, "\uFFFD")), " ")
	if len(text) <= limit {
		return text
	}

	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}

	return text[:limit]
}

// apiError is a failed call. The marks come from the whole captured stderr, not from the message.
type apiError struct {
	message     string
	login       bool // not logged in: it does not go away
	unknownFlag bool // an older gh without escapeFlag
}

func (e *apiError) Error() string { return e.message }

func isLogin(err error) bool {
	var failed *apiError

	return errors.As(err, &failed) && failed.login
}

// call runs one read-only API request and writes the body to out.
func (r ciRepo) call(ctx context.Context, out io.Writer, args ...string) error {
	failed := func(reason string) *apiError { return &apiError{message: r.bin + " api: " + reason} }

	if ctx.Err() != nil {
		return failed("the time limit was reached")
	}

	// The start of stderr: an older gh prints its long usage text behind the line that matters.
	var head bytes.Buffer

	cmd := exec.Command(r.bin, append([]string{"api", "--hostname=" + r.host}, args...)...)
	cmd.Dir = r.dir
	cmd.Env = append(os.Environ(), "NO_COLOR=1", "CLICOLOR_FORCE=0", "GH_FORCE_TTY=", "GH_PROMPT_DISABLED=1")
	cmd.Stderr = &output{w: &head, limit: maxStderr}
	cmd.WaitDelay = r.lim.grace // for a process that left the group and holds stderr

	res := wait(ctx, cmd, out, r.lim.call, r.lim.grace)

	switch {
	case res.err != nil:
		return failed(res.err.Error())
	case res.timedOut:
		return failed(fmt.Sprintf("timed out after %g s", r.lim.call.Seconds()))
	case res.interrupted:
		return failed("the time limit was reached")
	case *res.exit == 0:
		return nil
	}

	text := head.String()

	err := failed(strings.TrimSuffix(fmt.Sprintf("exit %d: %s", *res.exit, oneLine(text, maxMessage)), ": "))
	err.login = (r.platform == platformGitHub && *res.exit == 4) || strings.Contains(text, "HTTP 401")
	err.unknownFlag = strings.Contains(text, "unknown flag: "+escapeFlag)

	return err
}

// pages decodes every JSON document of a paginated answer: --paginate prints one per page.
func pages[T any](ctx context.Context, r ciRepo, path string) ([]T, error) {
	var (
		body bytes.Buffer
		docs []T
	)

	out := &output{w: &body, limit: maxAnswer}
	if err := r.call(ctx, out, "--paginate", path); err != nil {
		return nil, err
	}

	if out.dropped > 0 {
		return nil, fmt.Errorf("%s api: the answer is larger than 8 MiB", r.bin)
	}

	for dec := json.NewDecoder(&body); ; {
		var doc T

		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			return nil, fmt.Errorf("%s api: the answer is not valid JSON: %w", r.bin, err)
		}

		docs = append(docs, doc)
	}

	if len(docs) == 0 {
		return nil, fmt.Errorf("%s api: the answer is empty", r.bin)
	}

	return docs, nil
}

// log returns the end of a job's log as the platform sent it. gh refuses a log with terminal escape
// sequences without escapeFlag; an older gh does not know the flag and is asked again without it.
func (r ciRepo) log(ctx context.Context, path string) (string, error) {
	args := []string{path}
	if r.platform == platformGitHub {
		args = []string{escapeFlag, path}
	}

	out := &output{w: io.Discard, tail: maxLogEnd}
	err := r.call(ctx, out, args...)

	var failed *apiError
	if errors.As(err, &failed) && failed.unknownFlag {
		out = &output{w: io.Discard, tail: maxLogEnd}
		err = r.call(ctx, out, path)
	}

	if err != nil {
		return "", err
	}

	return out.text(), nil
}
