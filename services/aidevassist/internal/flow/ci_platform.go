package flow

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/proc"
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

// The states of a job.
const (
	statePassed  = "passed"
	stateFailed  = "failed"
	stateRunning = "running"
	stateSkipped = "skipped"
)

var (
	repoPath   = regexp.MustCompile(`\A[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)+\z`)
	scpRemote  = regexp.MustCompile(`\A(?:[^@:/]+@)?([A-Za-z0-9][A-Za-z0-9.-]*):(.+)\z`)
	actionsRun = regexp.MustCompile(`/actions/runs/([0-9]+)`)
)

// CIJob is one check of the head commit. Only a failed one has more than name and state.
type CIJob struct {
	Name    string   `json:"name"`
	State   string   `json:"state"` // passed, failed, running, skipped
	RerunID string   `json:"rerunId,omitempty"`
	Reason  string   `json:"reason,omitempty"`
	Log     string   `json:"log,omitempty"`
	Cause   string   `json:"cause,omitempty"`
	P       *float64 `json:"p,omitempty"`

	run     string // workflow run or pipeline the job belongs to
	logPath string // REST path of its log; empty: it has none
}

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

	path = strings.TrimSuffix(strings.TrimRight(strings.TrimPrefix(path, "/"), "/"), ".git")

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

	cmd := proc.Command(ctx, r.bin, append([]string{"api", "--hostname=" + r.host}, args...)...)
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

// checks lists every check of the commit head; it never returns a nil list without an error.
func (r ciRepo) checks(ctx context.Context, head string) ([]CIJob, error) {
	if r.platform == platformGitHub {
		return r.githubChecks(ctx, head)
	}

	return r.gitlabChecks(ctx, head)
}

// withRun adds an entry for a run or pipeline whose state its jobs do not show: jobs that wait for
// another job may not exist yet, and a run can fail without any job.
func withRun(jobs []CIJob, run CIJob) []CIJob {
	var found, shown bool

	for _, j := range jobs {
		if j.run == run.run {
			found = true
			shown = shown || j.State == run.State
		}
	}

	if !found || (!shown && (run.State == stateRunning || run.State == stateFailed)) {
		return append(jobs, run)
	}

	return jobs
}

type githubRuns struct {
	Runs []struct {
		ID         int64  `json:"id"`
		Name       string `json:"name"`
		HeadSHA    string `json:"head_sha"`
		Status     string `json:"status"`
		Conclusion string `json:"conclusion"`
	} `json:"workflow_runs"`
}

type githubCheckRuns struct {
	CheckRuns []githubCheckRun `json:"check_runs"`
}

type githubCheckRun struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	HeadSHA    string `json:"head_sha"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	DetailsURL string `json:"details_url"`
	App        struct {
		Slug string `json:"slug"`
	} `json:"app"`
	Output struct {
		Title string `json:"title"`
	} `json:"output"`
}

type githubStatuses struct {
	Statuses []struct {
		Context     string `json:"context"`
		State       string `json:"state"`
		Description string `json:"description"`
	} `json:"statuses"`
}

type githubPull struct {
	URL   string `json:"html_url"`
	State string `json:"state"`
	Head  struct {
		SHA string `json:"sha"`
		Ref string `json:"ref"`
	} `json:"head"`
}

func githubState(status, conclusion string) string {
	if status != "completed" {
		return stateRunning
	}

	switch conclusion {
	case "success", "neutral":
		return statePassed
	case "skipped":
		return stateSkipped
	default:
		return stateFailed
	}
}

func commitState(state string) string {
	switch state {
	case "success":
		return statePassed
	case "pending":
		return stateRunning
	default:
		return stateFailed
	}
}

func (r ciRepo) githubChecks(ctx context.Context, head string) ([]CIJob, error) {
	base := "repos/" + r.path + "/"

	// The runs come first: when a run is finished in this answer, all of its check runs exist in the next.
	runs, err := pages[githubRuns](ctx, r, base+"actions/runs?head_sha="+head+"&per_page=100")
	if err != nil {
		return nil, err
	}

	checkRuns, err := pages[githubCheckRuns](ctx, r, base+"commits/"+head+"/check-runs?per_page=100")
	if err != nil {
		return nil, err
	}

	// The combined state of this answer is pending for a commit without statuses, so it is not read.
	statuses, err := pages[githubStatuses](ctx, r, base+"commits/"+head+"/status?per_page=100")
	if err != nil {
		return nil, err
	}

	jobs := []CIJob{}

	for _, page := range checkRuns {
		for _, c := range page.CheckRuns {
			if c.HeadSHA == head {
				jobs = append(jobs, c.job(base))
			}
		}
	}

	for _, page := range runs {
		for _, run := range page.Runs {
			if run.HeadSHA != head {
				continue
			}

			id := strconv.FormatInt(run.ID, 10)

			job := CIJob{Name: cmp.Or(run.Name, "workflow run "+id), State: githubState(run.Status, run.Conclusion), run: id}
			if job.State == stateFailed {
				job.RerunID, job.Reason = id, oneLine(run.Conclusion, maxMessage)
			}

			jobs = withRun(jobs, job)
		}
	}

	for _, page := range statuses {
		for _, s := range page.Statuses {
			job := CIJob{Name: s.Context, State: commitState(s.State)}
			if job.State == stateFailed {
				job.Reason = oneLine(cmp.Or(s.Description, s.State), maxMessage)
			}

			jobs = append(jobs, job)
		}
	}

	return jobs, nil
}

// job converts a check run. One of the app github-actions is a job of a workflow run and has the id
// of that job; only these can be run again and have a log.
func (c githubCheckRun) job(base string) CIJob {
	job := CIJob{Name: c.Name, State: githubState(c.Status, c.Conclusion)}

	actions := c.App.Slug == "github-actions"
	if m := actionsRun.FindStringSubmatch(c.DetailsURL); actions && m != nil {
		job.run = m[1]
	}

	if job.State != stateFailed {
		return job
	}

	job.Reason = oneLine(cmp.Or(c.Output.Title, c.Conclusion), maxMessage)

	if actions {
		job.RerunID = job.run
		job.logPath = fmt.Sprintf("%sactions/jobs/%d/logs", base, c.ID)
	}

	return job
}

type gitlabPipeline struct {
	ID     int64  `json:"id"`
	SHA    string `json:"sha"`
	Ref    string `json:"ref"`
	Status string `json:"status"`
}

type gitlabJob struct {
	ID            int64  `json:"id"`
	Name          string `json:"name"`
	Status        string `json:"status"`
	AllowFailure  bool   `json:"allow_failure"`
	FailureReason string `json:"failure_reason"`
}

type gitlabMerge struct {
	URL    string `json:"web_url"`
	State  string `json:"state"`
	SHA    string `json:"sha"`
	Branch string `json:"source_branch"`
}

// gitlabState maps the status of a job, or that of a pipeline, which has no allow_failure.
func gitlabState(status string, allowFailure bool) string {
	switch status {
	case "success":
		return statePassed
	case "skipped":
		return stateSkipped
	case "failed", "canceled":
		if allowFailure {
			return stateSkipped
		}

		return stateFailed
	case "canceling":
		return stateFailed
	case "manual":
		if allowFailure {
			return stateSkipped
		}
	}

	return stateRunning
}

func (r ciRepo) gitlabChecks(ctx context.Context, head string) ([]CIJob, error) {
	base := "projects/" + url.PathEscape(r.path) + "/"

	answer, err := pages[[]gitlabPipeline](ctx, r, base+"pipelines?sha="+head+"&per_page=100")
	if err != nil {
		return nil, err
	}

	var (
		pipelines = slices.DeleteFunc(slices.Concat(answer...), func(p gitlabPipeline) bool { return p.SHA != head })
		newest    = map[string]int64{} // per ref: a new pipeline replaces the older one
		jobs      = []CIJob{}
	)

	for _, p := range pipelines {
		newest[p.Ref] = max(newest[p.Ref], p.ID)
	}

	for _, p := range pipelines {
		if newest[p.Ref] != p.ID {
			continue
		}

		delete(newest, p.Ref) // a page that shifted may list it twice

		id := strconv.FormatInt(p.ID, 10)

		list, err := pages[[]gitlabJob](ctx, r, base+"pipelines/"+id+"/jobs?per_page=100")
		if err != nil {
			return nil, err
		}

		for _, j := range slices.Concat(list...) {
			job := CIJob{Name: j.Name, State: gitlabState(j.Status, j.AllowFailure), run: id}
			if job.State == stateFailed {
				job.RerunID = strconv.FormatInt(j.ID, 10)
				job.Reason = oneLine(cmp.Or(j.FailureReason, j.Status), maxMessage)
				job.logPath = base + "jobs/" + job.RerunID + "/trace"
			}

			jobs = append(jobs, job)
		}

		pipeline := CIJob{Name: "pipeline " + id, State: gitlabState(p.Status, false), run: id}
		if pipeline.State == stateFailed {
			pipeline.Reason = oneLine(p.Status, maxMessage)
		}

		jobs = withRun(jobs, pipeline)
	}

	return jobs, nil
}

// request returns the URL of the pull or merge request of the branch whose head is this commit, an
// open one first. It is empty when there is none.
func (r ciRepo) request(ctx context.Context, head, branch string) (url string, err error) {
	if r.platform == platformGitHub {
		return r.githubRequest(ctx, head, branch)
	}

	return r.gitlabRequest(ctx, head, branch)
}

func (r ciRepo) githubRequest(ctx context.Context, head, branch string) (string, error) {
	answer, err := pages[[]githubPull](ctx, r, "repos/"+r.path+"/commits/"+head+"/pulls?per_page=100")
	if err != nil {
		return "", err
	}

	found := ""

	for _, p := range slices.Concat(answer...) {
		if p.Head.SHA != head || p.Head.Ref != branch {
			continue
		}

		if p.State == "open" {
			return p.URL, nil
		}

		found = cmp.Or(found, p.URL)
	}

	return found, nil
}

func (r ciRepo) gitlabRequest(ctx context.Context, head, branch string) (string, error) {
	answer, err := pages[[]gitlabMerge](ctx, r, "projects/"+url.PathEscape(r.path)+"/repository/commits/"+head+"/merge_requests?per_page=100")
	if err != nil {
		return "", err
	}

	found := ""

	for _, m := range slices.Concat(answer...) {
		if m.SHA != head || m.Branch != branch {
			continue
		}

		if m.State == "opened" {
			return m.URL, nil
		}

		found = cmp.Or(found, m.URL)
	}

	return found, nil
}
