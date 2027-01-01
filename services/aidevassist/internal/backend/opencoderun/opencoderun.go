package opencoderun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/child"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/sched"
)

const (
	agentName = "aidevassist"
	// workSteps bounds the steps of Ask and Generate.
	workSteps    = 30
	workPrompt   = "You work in the current directory. Your only tools are read and glob. You change nothing. Do what the message asks."
	answerFormat = "Reply with one JSON object that follows this JSON schema, and with nothing else:"

	envConfig = "OPENCODE_CONFIG"
	envDir    = "OPENCODE_CONFIG_DIR"
	// envContent holds a configuration too; one of the daemon's environment is not for a child.
	envContent = "OPENCODE_CONFIG_CONTENT"
)

// Runner starts opencode children, at most Limit at a time over everything that shares the limit.
type Runner struct {
	// Bin is the absolute path of opencode, or a name found on PATH (explore.bin.opencode).
	Bin string
	// Model is provider/model[#variant], ModelKey its configuration key for the error.
	Model    string
	ModelKey string
	// ConfigDir is opencode_run.config_dir; empty gives every child a new empty directory.
	ConfigDir string
	// BudgetUSD caps the spend of one child; 0 sets no cap.
	BudgetUSD float64
	Limit     *sched.Sched
	// Grace is the time between SIGTERM and SIGKILL when a child must stop.
	Grace time.Duration
	// Check scans everything a child gets for secrets before it starts.
	Check func(ctx context.Context, text string) error
	// Checked says that the caller scans every text itself. Only the runner of the decisions sets it.
	// Without it a nil Check is an error.
	Checked bool
}

// permission is one rule of opencode; the last rule that matches wins.
type permission struct {
	Action   string `json:"action"`
	Resource string `json:"resource"`
	Effect   string `json:"effect"`
}

type agentConfig struct {
	Mode        string       `json:"mode"`
	System      string       `json:"system"`
	Steps       int          `json:"steps"`
	Permissions []permission `json:"permissions"`
}

type fileConfig struct {
	Share     string                 `json:"share"`
	Snapshots bool                   `json:"snapshots"`
	Agents    map[string]agentConfig `json:"agents"`
}

// call is one child. An empty dir is a new empty temporary directory.
type call struct {
	dir           string
	system, stdin string
	steps         int
	// reads allows read and glob in dir, except for what deny covers; without it the child has no tool.
	reads bool
	deny  []string
}

// unreadable is what no child reads, whatever the patterns and the tree say.
var unreadable = []string{
	// opencode checks a path that looks like one of a machine, like local:/x or local:~x, as ./<path>,
	// which the rules of the patterns and of the tree do not match. So no path with a colon is read;
	// ./* matches only that form, every other path is checked without ./.
	"*:*", "./*",
	// The walk skips .git: a link in it can lead out of the repository, and .git/config can hold
	// credentials.
	".git", ".git/**", "**/.git", "**/.git/**",
}

// permissions are the rules of the child. For a child that reads they depend on the tree as it is now.
func (c call) permissions(ctx context.Context) ([]permission, error) {
	rules := []permission{{"*", "*", "deny"}}
	if !c.reads {
		return rules, nil
	}

	rules = append(rules, permission{"read", "*", "allow"}, permission{"glob", "*", "allow"})

	paths, err := unsafePaths(ctx, c.dir, c.deny)
	if err != nil {
		return nil, err
	}

	resources := slices.Concat(unreadable, denyResources(c.deny))
	for _, p := range paths {
		// A * or ? in a name matches more than itself, so the rule denies more.
		resources = append(resources, p, p+"/**")
	}

	for _, resource := range resources {
		rules = append(rules, permission{"read", homeless(resource), "deny"})
	}

	return rules, nil
}

// homeStart is what opencode replaces with the home directory of the user at the start of a read resource.
var homeStart = regexp.MustCompile(`^(~|\$HOME)($|[/\\])`)

// homeless keeps a resource from being read as one below the home directory: ? matches its first character.
func homeless(resource string) string {
	if homeStart.MatchString(resource) {
		return "?" + resource[1:]
	}

	return resource
}

// substitutions hides what opencode would replace in the text of a configuration file, also inside a
// string, with a variable of its environment or the content of a file. Both occur in strings only.
var substitutions = strings.NewReplacer("{env:", `\u007benv:`, "{file:", `\u007bfile:`)

// writeConfig writes the configuration of one child to the file path.
func writeConfig(ctx context.Context, path string, c call) error {
	permissions, err := c.permissions(ctx)
	if err != nil {
		// A caller keeps only the class of a failed child; this says why none started, and holds no content.
		if ctx.Err() == nil {
			log.Print(err)
		}

		return err
	}

	content, err := json.Marshal(fileConfig{Share: "disabled", Agents: map[string]agentConfig{
		agentName: {Mode: "primary", System: c.system, Steps: c.steps, Permissions: permissions},
	}})
	if err == nil {
		err = os.WriteFile(path, []byte(substitutions.Replace(string(content))), 0o600)
	}

	if err != nil {
		return fmt.Errorf("opencode: configuration: %w", err)
	}

	return nil
}

// Ask runs one question with cwd = root and returns the findings. deny are patterns relative to root
// that the child must not read; .git, a path with a colon and a link below root are not readable
// either, see unreadable and unsafePaths. The wait for a child slot and the run share ctx.
func (r *Runner) Ask(ctx context.Context, root, task, query string, deny []string) ([]child.Finding, error) {
	answer, _, err := r.run(ctx, call{dir: root, system: workPrompt, stdin: child.ConceptPrompt("Read and Glob", task, query), steps: workSteps, reads: true, deny: deny})
	if err != nil {
		return nil, err
	}

	return child.Findings("opencode", answer)
}

// Generate runs one generative prompt with cwd = root and read-only tools and returns the answer
// text. deny is as for Ask.
func (r *Runner) Generate(ctx context.Context, root, input string, deny []string) (string, error) {
	answer, _, err := r.run(ctx, call{dir: root, system: workPrompt, stdin: input, steps: workSteps, reads: true, deny: deny})

	return answer, err
}

// Structured runs one answer in the shape of schema: no tools, cwd an empty temporary directory.
func (r *Runner) Structured(ctx context.Context, system, user string, schema []byte) (json.RawMessage, error) {
	answer, _, err := r.run(ctx, call{system: system, stdin: withSchema(user, schema), steps: 1})
	if err != nil {
		return nil, err
	}

	out := jsonObject(answer)
	if out == nil {
		return nil, errors.New("opencode's answer holds no JSON object")
	}

	return out, nil
}

// Consult asks a reviewer with read-only tools. The model is the runner's; Model, Effort, Transcript
// and ConfigDir of c are for claude.
func (r *Runner) Consult(ctx context.Context, c child.Consult) (*child.Reply, error) {
	answer, cost, err := r.run(ctx, call{dir: c.Dir, system: workPrompt, stdin: withSchema(c.Input, c.Schema), steps: c.MaxTurns, reads: true, deny: c.Deny})
	if err != nil {
		return nil, err
	}

	return &child.Reply{Structured: jsonObject(answer), Text: answer, Model: r.Model, CostUSD: cost}, nil
}

// withSchema puts the schema behind the input: opencode has no option for it, and it does not fit
// into an environment variable once it is escaped.
func withSchema(input string, schema []byte) string {
	return input + "\n\n" + answerFormat + "\n" + string(schema)
}

// jsonObject is the text from the first { to the last }, nil when that is no JSON.
func jsonObject(answer string) json.RawMessage {
	start, end := strings.Index(answer, "{"), strings.LastIndex(answer, "}")
	if start < 0 || end < start || !json.Valid([]byte(answer[start:end+1])) {
		return nil
	}

	return json.RawMessage(answer[start : end+1])
}

// run checks the input, runs the child and adds the step to the debug record of the call. A call that
// is refused before adds none.
func (r *Runner) run(ctx context.Context, c call) (answer string, cost float64, err error) {
	if r.Model == "" {
		return "", 0, errors.New("opencode: " + r.ModelKey + " is not set")
	}

	if err := r.clear(ctx, c.system+"\n"+c.stdin); err != nil {
		return "", 0, err
	}

	args := []string{"run", "--standalone", "--archived", "--format", "json", "--agent", agentName, "-m", r.Model}
	start := time.Now()
	out, err := r.start(ctx, c, args)

	child.Step(ctx, args, c.stdin, string(out.answer), time.Since(start), err)

	if err != nil {
		return "", 0, err
	}

	return string(out.answer), out.cost, nil
}

// clear runs the secret scan. A caller that gave up gets its own error instead of a block.
func (r *Runner) clear(ctx context.Context, text string) error {
	if r.Checked {
		return nil
	}

	if r.Check == nil {
		return errors.New("opencode: no secret scan is set")
	}

	err := r.Check(ctx, text)
	if ctx.Err() != nil {
		return ctx.Err()
	}

	return err
}

func (r *Runner) start(ctx context.Context, c call, args []string) (*events, error) {
	running, stop := context.WithCancel(ctx)
	defer stop()

	out := &events{budget: r.BudgetUSD, stop: stop}

	var temp tempDirs
	defer temp.remove()

	dir, err := temp.orNew(c.dir)
	if err != nil {
		return out, err
	}

	configDir, err := temp.orNew(r.ConfigDir)
	if err != nil {
		return out, err
	}

	// A directory of its own: configDir stays as it is, and dir is what the child reads.
	own, err := temp.orNew("")
	if err != nil {
		return out, err
	}

	config := filepath.Join(own, "config.json")
	c.dir = dir

	err = child.Run(running, child.Process{
		Name: "opencode", Bin: r.Bin, Dir: dir, Args: args, Env: environment(os.Environ(), config, configDir),
		Stdin: c.stdin, Stdout: out, Limit: r.Limit, Grace: r.Grace,
		// The rules come from the tree as it is once the child can start, not before a wait for a slot.
		Prepare: func(ctx context.Context) error { return writeConfig(ctx, config, c) },
	})

	return out, out.finish(ctx, err)
}

// environment is base without what would bring another configuration into the child, and with the
// variables of every opencode child.
func environment(base []string, config, configDir string) []string {
	set := []string{
		envConfig + "=" + config,
		envDir + "=" + configDir,
		"OPENCODE_CONFIG_PROJECT_DISABLE=1",
		"OPENCODE_DISABLE_CLAUDE_CODE=1",
		api.EnvDepth + "=1",
		api.EnvDecideChild + "=1",
	}

	drop := map[string]bool{envContent: true, "CLAUDECODE": true}

	for _, kv := range set {
		name, _, _ := strings.Cut(kv, "=")
		drop[name] = true
	}

	kept := slices.DeleteFunc(slices.Clone(base), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")

		return drop[name]
	})

	return append(kept, set...)
}

// tempDirs are the temporary directories of one call.
type tempDirs []string

// orNew returns dir, or a new empty directory when dir is empty.
func (t *tempDirs) orNew(dir string) (string, error) {
	if dir != "" {
		return dir, nil
	}

	dir, err := os.MkdirTemp("", "aidevassist-opencode-")
	if err != nil {
		return "", fmt.Errorf("temporary directory: %w", err)
	}

	*t = append(*t, dir)

	return dir, nil
}

func (t *tempDirs) remove() {
	for _, dir := range *t {
		if err := os.RemoveAll(dir); err != nil {
			log.Printf("opencode child: removing %s: %v", dir, err)
		}
	}
}
