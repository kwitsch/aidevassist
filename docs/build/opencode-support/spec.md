# Spec: opencode support next to Claude Code

Built from the accepted design (`design.md` next to this file) and the probes of opencode 2.7.0. Go paths without a prefix are relative to `services/aidevassist/`. "Child" is a process the daemon starts to answer with a model. "Restricted patterns" are `rules.Restricted(dataclass.C2)`: the C2 and the C3 patterns of the call.

## Global constraints

- Backend value: `opencode_run`. Supported opencode: version 2 or newer.
- New Go packages: `internal/backend/child`, `internal/backend/opencoderun`. New Go dependencies: none; `go.mod` and `go.sum` do not change.
- Command of every opencode child: `<explore.bin.opencode> run --standalone --archived --format json --agent aidevassist -m <model>`, prompt on stdin.
- Tools of an opencode child: none (`Structured`), or `read` and `glob` (`Ask`, `Generate`, `Consult`). Never `grep`, `shell`, `edit`, `write`, `execute` or another tool.
- Steps of an opencode child: `1` for `Structured`, `30` for `Ask` and `Generate`, `advise.opencode_run.max_turns` for `Consult`.
- Variables set for every opencode child: `OPENCODE_CONFIG`, `OPENCODE_CONFIG_DIR`, `OPENCODE_CONFIG_PROJECT_DISABLE=1`, `OPENCODE_DISABLE_CLAUDE_CODE=1`, `EXPLORE_DEPTH=1`, `AIDEVASSIST_DECIDE_CHILD=1`. Removed: `OPENCODE_CONFIG_CONTENT`, `CLAUDECODE`.
- Longest line of opencode's output that is read: `2097152` bytes. Longest answer text: `1048576` bytes.
- `opencode_run` is an external recipient for data classes and policy keys, whatever model is set. No key lifts this.
- Every text the daemon sends to an opencode child passes the secret scan before the child starts: as raw text, not JSON-escaped. Where `size` or the advise diff is cut for the child, the uncut text is scanned.
- No model key of `opencode_run` has a default.
- The backend follows from the configuration only, never from the calling client.
- With no value `opencode_run` configured, behavior and texts stay as they are, except: `doctor` skips `claude` when nothing selects it, the gap for switched-off concept lenses, the tool descriptions of section 9 and the install script.
- `internal/front` imports no domain package. Only `internal/loop` imports `internal/llm`.
- Runtime code of the opencode plugin imports Node built-ins only.
- The plugin in `opencode/aidevassist/` has no version and no change detection of its own.
- The install script never edits opencode's configuration and never switches a backend under `--yes`.
- One pull request from one branch. Order of work: sections 1 to 8, then 9, 10, 11 and 12; the documentation of section 15 goes with the section it describes.
- Tests are written before the logic they test. All text, code and commits are in English.

## 1. Shared child code: `internal/backend/child`

Moved out of `internal/backend/claudep`:

```go
// ErrSlotWait marks a call that ended while it waited for a child slot: no child ran. It is only
// compared with errors.Is; the error that Run returns has a text of its own.
var ErrSlotWait = errors.New("waiting for a child")

type Finding struct { /* as claudep.Finding today */ }
type Consult struct { /* as claudep.Consult today */ }
type Reply struct { /* as claudep.Reply today */ }

// Process is one child. Name ("claude" or "opencode") stands in the errors.
type Process struct {
	Name, Bin, Dir string
	Args, Env      []string
	Stdin          string
	Stdout         io.Writer
	Limit          *sched.Sched
	Grace          time.Duration
}

// Run takes a slot, runs the child in its own process group and waits for it.
func Run(ctx context.Context, p Process) error

// Step adds the step "child" to the debug record of the call.
func Step(ctx context.Context, args []string, stdin string, stdout any, took time.Duration, err error)

func Findings(name, answer string) ([]Finding, error)
func ConceptPrompt(tools, task, query string) string
func Tail(s string) string
type Limited struct{ bytes.Buffer } // keeps at most 1048576 bytes
```

1. `Run` keeps the handling of today's `(*Runner).child`: `proc.Command`, `proc.Start`, `proc.Wait` with `Grace`, `WaitDelay` of one second, `exec.ErrWaitDelay` is no error.
2. Errors of `Run`: `waiting for a <name> child: <error of ctx>`, for claude the text of today. It is an error type whose `Is` matches `ErrSlotWait` and whose `Unwrap` returns the error of `ctx`. Further `starting <name>: <cause>`; `ctx.Err()` when the context ended; `<name>: <cause><Tail of stderr>` for a non-zero exit.
3. `ErrSlotWait` is one value for both runners. `claudep` keeps its exported names as aliases (`type Finding = child.Finding`, `var ErrSlotWait = child.ErrSlotWait` and so on).
4. `Findings` and `ConceptPrompt` are today's `parse` (on the answer text) and `prompt`. `claudep` passes the tools `Read, Grep and Glob`, `opencoderun` passes `Read and Glob`.
5. Argv, environment, errors and debug records of `claudep` do not change.

## 2. Runner: `internal/backend/opencoderun`

```go
type Runner struct {
	Bin       string        // explore.bin.opencode
	Model     string        // provider/model[#variant]
	ModelKey  string        // the configuration key of Model, for the error
	ConfigDir string        // opencode_run.config_dir
	BudgetUSD float64       // 0 sets no cap
	Limit     *sched.Sched
	Grace     time.Duration // 2 s
	Check     func(ctx context.Context, text string) error
	// Checked says that the caller scans every text itself. Only the runner of the decisions sets it,
	// see section 4, rule 1. Without it a nil Check is an error.
	Checked bool
}

func (r *Runner) Ask(ctx context.Context, root, task, query string, deny []string) ([]child.Finding, error)
func (r *Runner) Generate(ctx context.Context, root, input string, deny []string) (string, error)
func (r *Runner) Structured(ctx context.Context, system, user string, schema []byte) (json.RawMessage, error)
func (r *Runner) Consult(ctx context.Context, c child.Consult) (*child.Reply, error)
```

### 2.1 Order of a call

1. `Model` is empty: error `opencode: <ModelKey> is not set`. No scan, no child.
2. With `Checked` this step is left out. Otherwise a nil `Check` gives the error `opencode: no secret scan is set` and no child, and `Check` runs once on the system prompt, a newline and stdin. If the context is over afterwards, the result is `ctx.Err()`. Otherwise an error of `Check` is returned unchanged, so that `errors.As` finds `*egress.Blocked`. No child.
3. Temporary directories are made, the child runs through `child.Run`, and the directories are removed. A failed removal is logged. Once the slot is held and before the start (`child.Process.Prepare`), the configuration file is written; for `Ask`, `Generate` and `Consult` this walks the tree first (2.3).
4. Steps 1 and 2 add no step to the debug record. Every call that reaches step 3 adds one: argv, stdin, the answer text, the error, the time. It never holds the environment or the configuration.

Working directory: `root` for `Ask` and `Generate`, `c.Dir` for `Consult`, a new empty temporary directory for `Structured`. `Consult` uses `Runner.Model` and ignores `Model`, `Effort`, `Transcript` and `ConfigDir` of its argument.

### 2.2 Environment

The environment is that of the daemon without `CLAUDECODE`, `OPENCODE_CONFIG_CONTENT` and any earlier value of the variables that are set, then the variables of the global constraints. `OPENCODE_CONFIG_DIR` is `ConfigDir`, or a new empty temporary directory when `ConfigDir` is empty.

`OPENCODE_CONFIG` names a file of mode 0600 in a temporary directory of the call, removed after it. It has no limit of one variable, and its rules win over an agent of the same name in `OPENCODE_CONFIG_DIR`. It is built per call with `encoding/json`:

```json
{
  "share": "disabled",
  "snapshots": false,
  "agents": {
    "aidevassist": {
      "mode": "primary",
      "system": "<system prompt>",
      "steps": 30,
      "permissions": [
        { "action": "*", "resource": "*", "effect": "deny" },
        { "action": "read", "resource": "*", "effect": "allow" },
        { "action": "glob", "resource": "*", "effect": "allow" },
        { "action": "read", "resource": "<deny resource>", "effect": "deny" }
      ]
    }
  }
}
```

- `Structured` has the first permission only.
- The others have the first three, then the fixed `read` denies and one `read` deny per deny resource (2.3). The last matching rule wins in opencode, so the order is fixed.
- System prompt of `Ask`, `Generate` and `Consult`: `You work in the current directory. Your only tools are read and glob. You change nothing. Do what the message asks.`
- `Structured` uses the system prompt of its caller.
- `Structured` and `Consult` append to stdin: an empty line, `Reply with one JSON object that follows this JSON schema, and with nothing else:`, a newline and the schema. The schema is on stdin only.
- opencode replaces `{env:...}` and `{file:...}` in the text of a configuration file: their `{` is written as `\u007b`.

### 2.3 Deny resources

opencode matches differently from the daemon: `secrets` does not cover `secrets/a.txt`, and `*` also matches `/`. `dataclass.Expand` does not solve this. It adds the bare form to `name/**`, never `name/**` to a bare form, which git and Claude Code do not need. `dataclass.Expand` stays unchanged; `opencoderun` translates its result.

First every run of `**` components in a pattern of `deny` becomes one `**`. Then, for each pattern `p` of `dataclass.Expand` of the result, in order and without duplicates:

1. `p` is `**`: emit `*`, nothing else.
2. `p` ends in `/**`: emit `p`. Its bare form follows from `Expand`.
3. Otherwise emit `p` and `p/**`.
4. If `p` falls under rule 3 and has a component `**`, also emit `q` and `q/**`. `q` is `p` without a leading `**/`, and with every inner `/**/` replaced by one `*`; a run of `*` that this makes becomes one `*`, so `a/**/*` gives `a*`.
5. If `p` under rule 4 starts with `**/`, also emit `**/q` and `**/q/**`: `q` alone is anchored at the root.

| Pattern     | Deny resources                                                      |
| ----------- | ------------------------------------------------------------------- |
| `secrets`   | `secrets`, `secrets/**`                                             |
| `docs/**`   | `docs/**`, `docs`                                                   |
| `*.pem`     | `*.pem`, `*.pem/**`                                                 |
| `**/.env*`  | `**/.env*`, `**/.env*/**`, `.env*`, `.env*/**`                      |
| `a/**/b`    | `a/**/b`, `a/**/b/**`, `a*b`, `a*b/**`                              |
| `**/a/**/b` | `**/a/**/b`, `**/a/**/b/**`, `a*b`, `a*b/**`, `**/a*b`, `**/a*b/**` |
| `**/**/a`   | `**/a`, `**/a/**`, `a`, `a/**`                                      |
| `**`        | `*`                                                                 |

For `docs/**` the order follows `Expand`; `docs/**` is not emitted twice. The result denies at least what the daemon's matcher covers and may deny more: `*.pem` also covers `src/low.pem`. That is accepted.

Before a child with `read` starts, the daemon walks the tree below the working directory. It follows no link, skips `.git` directories (never readable, see below), takes ignored and untracked files too, and stops when the call ends. It adds the deny resources `p` and `p/**` for

1. every symbolic link `p`, whatever its target: opencode checks a read by the name alone, a target can change, and a link into the repository can lead around a pattern;
2. every directory `p` below the root that holds an `AGENTS.md` or `CLAUDE.md` (any case) that is a link or that the daemon's matcher covers with `deny`: after a read below `p`, opencode adds that file to the context, whatever the rules for the file say. The one in the root is not loaded;
3. every directory `p` that may not be opened for lack of permission.

A directory that vanished meanwhile is skipped. Every other error, and more than 500000 entries, starts no child. In a name, `*` and `?` deny more than the name, which is fine; a byte that is no UTF-8 is replaced by `*`. opencode expands `~` and `$HOME` at the start of a `read` resource, so there the first character becomes `?`, also for the resources of the patterns.

Every child with `read` also has these `read` denies behind its allow rules, whatever the patterns and the tree say:

- `*:*` and `./*`: opencode checks a path that looks like one of a machine (`local:/x`, `local:~x`, with machines any `name:`) as `./<path>`, which the other rules do not match. So no path with a colon is readable. Every other path is checked without `./`.
- `.git`, `.git/**`, `**/.git`, `**/.git/**`: `.git` is not readable at any depth, as a directory or a file. The walk skips it, links in it lead out of the repository, and `.git/config` can hold credentials.

### 2.4 Output

1. Standard output is read line by line while the child runs. A line over the limit, a line that is no JSON object and an unknown `type` are ignored. A line over the limit that starts with `{"type":"text"` makes the call fail with `opencode's answer is too long`.
2. `step_start` empties the answer text. `text` appends `part.text`. An answer over the limit fails with the same error.
3. `step_finish` adds `part.cost` to the cost; a missing or negative cost counts as 0. When the cost is greater than `BudgetUSD` and `BudgetUSD` is greater than 0, the process group is stopped and the error is `opencode: stopped at the budget of <BudgetUSD> USD`, also when it was the last step.
4. `error` gives `opencode: <error.type><child.Tail of error.message>`, whatever the exit code. The first `error` event counts.
5. Precedence: `ctx.Err()`, then the budget, then the `error` event, then the too long answer, then the error of `child.Run`.
6. An answer of white space only fails with `opencode's answer is empty`.

| Method       | Result                                                                                                                                         |
| ------------ | ---------------------------------------------------------------------------------------------------------------------------------------------- |
| `Ask`        | `child.Findings("opencode", answer)`                                                                                                           |
| `Generate`   | the answer text                                                                                                                                |
| `Structured` | the text from the first `{` to the last `}`; when that is no valid JSON, the error `opencode's answer holds no JSON object`                    |
| `Consult`    | `Reply{Structured, Text, Model, CostUSD}`: the same object, or empty when there is none; the answer text; `Runner.Model`; the sum of the costs |

## 3. Configuration (`internal/config`)

New keys, all `Strict`:

| Key                                  | Kind   | Default    | Bounds or check               |
| ------------------------------------ | ------ | ---------- | ----------------------------- |
| `explore.bin.opencode`               | string | `opencode` | `checkCommand`                |
| `opencode_run.config_dir`            | string | `""`       | `checkAbsPathOrEmpty`         |
| `decide.opencode_run.model`          | string | `""`       | model check                   |
| `loop.opencode_run.model`            | string | `""`       | model check                   |
| `loop.opencode_run.max_budget_usd`   | float  | `0.25`     | `checkBudget`                 |
| `loop.opencode_run.max_children`     | int    | `2`        | `1` to `16`                   |
| `advise.opencode_run.model`          | string | `""`       | model check                   |
| `advise.opencode_run.max_turns`      | int    | `12`       | `1` to `50`                   |
| `advise.opencode_run.max_budget_usd` | float  | `3.0`      | `checkBudget`                 |
| `loop.fallback`                      | string | `claude_p` | enum `claude_p, opencode_run` |
| `advise.fallback`                    | string | `claude_p` | enum `claude_p, opencode_run` |

`opencode_run` is added to the enums of `decide.backend`, `decide.fallback`, `loop.backend`, `loop.project_may_set`, `advise.backend`, `explore.plan.mode` and `explore.concept.mode`. It is added to `External` of `loop.backend`, `explore.plan.mode` and `explore.concept.mode`. The default of `loop.project_may_set` does not change.

1. The model check accepts `""` and values that match `^[A-Za-z0-9_][^\s/#]*/[^\s#]+(#[^\s#]+)?$` and hold no control character. Otherwise: `must be provider/model or provider/model#variant`.
2. `func (c *Config) Selecting(backend string) []string` returns, in schema order, the keys that select `backend` (`claude_p` or `opencode_run`):
   - `decide.backend`, `loop.backend`, `explore.plan.mode`, `explore.concept.mode` with that value;
   - `decide.fallback` with that value while `decide.backend` is `typesafe`;
   - `loop.fallback` with that value while `loop.backend` is `external`;
   - `advise.backend` with that value while `advise.mode` is not `off`;
   - `advise.fallback` with that value while `advise.backend` is `external` and `advise.mode` is not `off`.
3. A model key is needed when `Selecting("opencode_run")` holds a key of its group: `decide.*` needs `decide.opencode_run.model`, `loop.*` and `explore.*` need `loop.opencode_run.model`, `advise.*` needs `advise.opencode_run.model`.
4. `Missing` returns a needed model key when its value is `""`, also when the file sets it to `""`. Each has a `Prompt`: `opencode model for <decisions|generative work, plans and concept lenses|advise> (provider/model)`.
5. `func (c *Config) DecideExternal() bool` is true when `DecideRemote()` is true, `decide.backend` is `opencode_run`, or `decide.backend` is `typesafe` and `decide.fallback` is `opencode_run`. An inactive `decide.fallback` (any other `decide.backend`) counts neither here nor in `Selecting`; the `config` tests cover `claude_p` with the fallback `opencode_run` and the reverse. `DecideRemote` and `DecideEgress` do not change.

Who uses which key:

| Runner               | Model                       | Budget                               | Slots                                           |
| -------------------- | --------------------------- | ------------------------------------ | ----------------------------------------------- |
| decisions            | `decide.opencode_run.model` | `loop.opencode_run.max_budget_usd`   | `loop.opencode_run.max_children`                |
| loops, plan, concept | `loop.opencode_run.model`   | `loop.opencode_run.max_budget_usd`   | the same slots                                  |
| advise               | `advise.opencode_run.model` | `advise.opencode_run.max_budget_usd` | `maxAdvisors`, shared with the claude reviewers |

The `opencode_run` slots are a `sched.Sched` of their own, built at the start of the daemon; a reload does not resize them.

## 4. Selection of the backend

`newLoadedConfig` (`internal/daemon/server.go`) builds the runners. `Check` of each opencode runner is `CheckText` of an `egress.Gate` of its own with the daemon's scanner, its audit and the model of the runner as `Model`. The runner of the decisions has `Checked` set; its `CheckText` goes to `d1.Client.ChildCheck`. `Advisor.Check` is the `CheckText` of the advise runner.

| Package      | Change                                                                                                                                                                                                                                                                                                           |
| ------------ | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `backend/d1` | `Client.Claude` becomes an interface with `Structured`; new fields `ChildModel`, `ChildBackend` (`claude_p` or `opencode_run`) and `ChildCheck` (nil for `claude_p`). One child: that of `decide.backend`, or that of `decide.fallback` while `decide.backend` is `typesafe`. `Fallback` is true for both values |
| `loop`       | `Loop.Claude` and `Loop.Opencode` are interfaces with `Generate`; `Loop.Fallback` is `loop.fallback`                                                                                                                                                                                                             |
| `lens`       | `Env.Concept` becomes `Env.Concepts map[string]Concept`, keyed by mode; `Params.ConceptMode` is the effective `explore.concept.mode`                                                                                                                                                                             |
| `plan`       | `Planner.Opencode` next to `Planner.Claude`, both `plan.Claude`; new constant `ModeOpencode = "opencode_run"`                                                                                                                                                                                                    |
| `advise`     | `Advisor.Claude` becomes `Advisor.Reviewer`; new fields `ReviewerBackend`, `Fallback` and `Check` (nil for `claude_p`). The reviewer is opencode when `advise.backend` is `opencode_run`, or `external` with `advise.fallback = opencode_run`                                                                    |

1. `d1`: every comparison with `BackendClaudeP` that means "a child answers" holds for both values: the limit `MaxStateRunes`, no `decide.url` and no `Client.Check`, the fallback. The backend of a decision step is the active value. `ErrStateTooLong` becomes `type StateTooLongError struct{ Backend string }` with today's text and the active value in it; `delegate.askError` tests it with `errors.As` and names the same value.

   The scan of an opencode decision child lies in `d1`, because its stdin holds the questions as JSON, where an escaped newline can hide a secret from a rule:
   - Before the child starts, as backend and as fallback, `ChildCheck` runs on `payload(body)` followed by the id of every question, one per line. With `opencode_run` a nil `ChildCheck` is an error and no child starts.
   - It runs through `clearText`, which takes the check as a parameter and has a `Timeout` of its own. The deadline of the child does not include the scan: as backend it starts after the scan, as fallback it is moved by the time the scan took. So a slow scan is a block and never opens a cooldown.
   - It runs after the look at the cooldown. Blocked as backend, no request is counted and the step names no backend; blocked as fallback, the step names the backend asked before.
   - `Clear` runs `Client.Check` as today and then, when `decide.backend` or the active fallback is `opencode_run`, `ChildCheck` on the whole text. The first error ends it. With `claude_p` as backend it still does nothing. So `size` clears a text it cuts also when `decide.url` is a loopback address and only the fallback is `opencode_run`.
2. `loop`: a call whose policy gives `claude_p` or `opencode_run` runs that child. After a failed `external` call the child of `loop.fallback` runs, once. `LoopOutput.Backend` names the child that ran. A `Subagent` call starts no child and answers `route: "claude"`, `reason: "subagent"`; `Backend` is the selected value, or stays `external` after an external attempt. `CheckPayload` applies to `opencode_run` as to `claude_p`.
3. `lens`: a mode without an entry in `Concepts` gives the gap `concept lenses are off: set explore.concept.mode = "claude_p" or "opencode_run"`. `Via` and `Backends` hold the active mode. `daemon/explore.go` no longer copies `Env` to switch the mode off.
4. `advise` with an opencode reviewer:
   - The model is `advise.opencode_run.model`. `admit` does not compare it with the caller's model and never refuses with `AdviseNotStronger`.
   - `advise.mode = full` with `advise.backend = opencode_run` runs the brief and adds the note `level brief: opencode cannot fork a session`.
   - After a failed external model the note is `answered by opencode: the external model failed (<fallback>)`.
   - The brief prompt names the tools `Read, Glob` instead of `Read, Grep, Glob`.
   - `AdviseOutput.Backend` is `opencode_run`.
   - When `changes` cuts the diff, `Advisor.Check` runs on the uncut diff before the reviewer is asked. A block answers as in section 6 and starts no child. When the context is over, the answer is that of `failed` for the error of the context. The `external` path does not change.
5. Every text of `d1` (`claude.go`, `shape.go`, `d1.go`), of `loop` logs and of `plan` that names `claude_p` names the active value.

### Policy of a loop call (`egress.(*Gate).Policy`)

`Fixed`, a missing `eff` and a missing entry behave as today. Otherwise the first matching row applies. "Sends" means `external` or `opencode_run`.

| Effective value | Source              | Condition                                        | Backend        | Recorded source     |
| --------------- | ------------------- | ------------------------------------------------ | -------------- | ------------------- |
| `route`         | any                 |                                                  | `route`        | as given            |
| does not send   | any                 |                                                  | `claude_p`     | as given            |
| sends           | `daemon`            |                                                  | the value      | `daemon`            |
| sends           | `project`           | the daemon has the same value                    | the value      | `daemon`            |
| sends           | `project`           | `RequireTrust` is off or the file is trusted now | the value      | `project`           |
| sends           | `project`           | the daemon has `opencode_run` or `route`         | daemon's value | `project-untrusted` |
| sends           | `project`           | otherwise                                        | `claude_p`     | `project-untrusted` |
| `opencode_run`  | `project-untrusted` | the daemon has `opencode_run`                    | `opencode_run` | `project-untrusted` |
| sends           | any other           |                                                  | `claude_p`     | as given            |

`opencode_run` does not pass `Gate.Check`. Sections 5 and 6 stand in for it.

## 5. Data classes

| Path                                                                    | Rule with `opencode_run`                                                                                                                                                                                                                                            |
| ----------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Concept lens                                                            | `deny` is `p.Classes.Restricted(dataclass.C2)`                                                                                                                                                                                                                      |
| Generative loop, also as fallback                                       | `deny` is the restricted patterns. Before the child, `RefuseNamed(eff.Home, dataclass.C2, req.Files...)`: a reason gives `route: "claude"`, `check: "class"`, that reason, and no child. Not for `Subagent`                                                         |
| Advise brief, also as fallback                                          | `deny` is the restricted patterns; `changes` gets the floor `dataclass.C2`. First of all `RefuseNamed(c.Root, dataclass.C2, c.In.Files...)`: a reason gives `unavailable`, `api.AdviseEgress`, the note `blocked by the egress check class: <reason>`, and no child |
| Plan, mode `opencode_run`                                               | every row is `f.row(true)`: a C2 file is its path only                                                                                                                                                                                                              |
| Decision child, `decide.backend` or `decide.fallback` is `opencode_run` | `lens.Params.RemoteJudge` and `plan.Planner.DecideRemote` are `cfg.DecideExternal()`                                                                                                                                                                                |

The class check in the loop comes after the policy and `CheckPayload`. With `claude_p` all these paths keep the C3 rules of today.

New field `lens.Params.JudgeName`: `a remote decide.url` when `cfg.DecideRemote()` is true, otherwise `opencode`. The gap of `lens/filter.go` is `<n> hits not filtered: C2 files are not sent to <JudgeName>`.

## 6. A blocked secret scan

`*egress.Blocked` from a runner, from `ChildCheck` or from `Advisor.Check` says nothing about the backend. Each consumer finds it with `errors.As`:

| Consumer                      | Behavior                                                                                                                     |
| ----------------------------- | ---------------------------------------------------------------------------------------------------------------------------- |
| `d1.(*Client).answer`, child  | returns the error; no failure is counted, `downTill` stays                                                                   |
| `d1.(*Client).fallback`       | returns the error; no failure is counted, `fallbackDownTill` stays                                                           |
| `d1.(*Client).Clear` (`size`) | returns the error; nothing is asked, no cooldown                                                                             |
| `loop.runClaude`              | `route: "claude"`, `reason` and `check` of the block, `backend` of the child, no other backend; the log names the check only |
| `advise.(*Advisor).failed`    | `unavailable`, `api.AdviseEgress`, the note `blocked by the egress check <check>: <reason>`                                  |
| plan (`daemon/explore.go`)    | the error `planning the lenses (opencode_run) failed: <block text>; ...`                                                     |
| concept (`lens/concept.go`)   | `api.LensError` with the block text as gap                                                                                   |

Each scan writes one audit line as `CheckText` does today. `egress.scan_secrets` and `decide.egress` do not switch it off.

## 7. Naming the recipient

1. `cmd/aidevassist/trust.go`: the map `endpointOf` becomes `func endpointOf(key, value string) string`:

   | Key                                                         | Value          | Recipient key             |
   | ----------------------------------------------------------- | -------------- | ------------------------- |
   | `loop.backend`                                              | `external`     | `llm.url`                 |
   | `explore.plan.mode`                                         | `local`        | `embed.url`               |
   | `loop.backend`, `explore.plan.mode`, `explore.concept.mode` | `opencode_run` | `loop.opencode_run.model` |

   The value is the requested one. The dialog prints `Target endpoint (<key>): <value>` as today, and for a model `Target model (<key>): <value>`, with `not set` for an empty value. A recipient key is printed once.
2. `internal/configui/control.go`: `external` is also true for `opencode_run` of `advise.backend`, `advise.fallback`, `loop.fallback`, `decide.backend` and `decide.fallback`. The mark of an `opencode_run` value is `sends data outside this machine and Claude: <model>`. The model is that of `decide.opencode_run.model` for `decide.*`, of `advise.opencode_run.model` for `advise.*`, otherwise of `loop.opencode_run.model`; while it is empty, the name of the key stands there.

## 8. `doctor`

1. `bin.claude` runs as today when `Selecting("claude_p")` is not empty. Otherwise it is `Skip` with `no setting selects claude_p`.
2. `bin.opencode` is `Skip` with `no setting selects opencode_run` when `Selecting("opencode_run")` is empty. Otherwise it is checked like the other binaries, `daemonPath` included. The first `<n>.<n>.<n>` in the output of `--version` is the version: below 2 is `Fail`, none found is `Warn`.
3. `opencode models` is in the report only when `Selecting("opencode_run")` is not empty: `Fail` with the names of the needed model keys that are empty, else `OK`. No model is asked.
4. `checkAdvise` names the model of the active reviewer and looks for transcripts only when `advise.backend` is not `opencode_run`. `checkDecideEgress` handles `decide.backend = opencode_run` like `claude_p` and names the value.

## 9. Session reference in `internal/front`

1. Constants: `EnvClient = "AIDEVASSIST_CLIENT"`, `ClientOpencode = "opencode"`, and the `_meta` key `ai.opencode/sessionID`.
2. `NewServer` gets a parameter `opencode bool`. `cmd/aidevassist/mcp.go` sets it when `AIDEVASSIST_CLIENT` is exactly `opencode`.
3. A call is from opencode when `opencode` is true or its `_meta` has the key, whatever its value.
4. `fixed` and `rooted` set `Scope.SessionID` of an opencode call to the value of the key when it is a non-empty string, else to `""`. This holds for every tool.
5. For an opencode call the handler of `advise` empties `SessionID`, `TranscriptPath`, `AgentID`, `CallerModel` and `ToolUseID` of the input before it calls the daemon.
6. The reporter of refused calls (`front/report.go`) uses the scope of the call from rule 4. For a refused opencode call of `advise` whose arguments are a JSON object it removes the top-level keys `session_id`, `transcript_path`, `agent_id`, `caller_model` and `tool_use_id`, compared without regard to case as `encoding/json` does. All other arguments go on byte for byte.
7. Other calls do not change. The daemon already takes the session from the scope when the input names none. It changes only in the form of session ids that a debug record keeps: besides UUIDs also `ses_` followed by 1 to 64 letters and digits.
8. `loopNote` in `front/delegate.go` says `a claude -p or opencode run child` instead of `a claude -p child`.

## 10. opencode plugin: `opencode/aidevassist/`

- Workspace package `aidevassist-opencode`, private, with the scripts `build` (`tsdown`) and `test` (`vitest run` with the root `vitest.config.mts`). `pnpm-workspace.yaml` gets `opencode/*`. `tsconfig.src.json` and `tsconfig.tests.json` get the patterns of `plugins/*` for `opencode/*`.
- The build writes `opencode/aidevassist/dist/index.mjs` and `dist/package.json` with `"type": "module"` and `"exports": {".": "./index.mjs"}`, nothing else. `.gitignore` gets `opencode/*/dist/`.
- The used part of `ctx` is typed in `src/types/`. `@opencode/plugin` is not imported.
- `export default { id: "aidevassist", setup }`.

`setup(ctx)`:

1. Returns when `EXPLORE_DEPTH` or `AIDEVASSIST_DECIDE_CHILD` is set to a non-empty value.
2. Returns after one line on stderr when `<home>/.local/bin/aidevassist` does not exist.
3. `ctx.mcp.transform` sets the server `aidevassist`:

   ```js
   {
     type: "local",
     command: [bin, "mcp"],
     cwd: ctx.location.directory,
     environment: {
       CLAUDE_PROJECT_DIR: ctx.location.directory,
       CLAUDE_CODE_SESSION_ID: "",
       AIDEVASSIST_CLIENT: "opencode",
     },
   }
   ```

4. `ctx.session.hook("context", ...)` appends one line to `system`: `For a broad search in this repository call tools.aidevassist.explore through the tool execute, with the task alone, before you search file by file.` It appends nothing when `tools` is empty.
5. `setup` and the hook catch every error, write one fixed line without the error text to stderr and leave the session as it is.

## 11. Install script (`install/install.sh`)

"opencode is there" means `command -v opencode` succeeds.

1. `preflight`: without `claude` the run ends with exit 2 only when opencode is not there either and `--no-plugin` is not given. The message names both programs and `--no-plugin`.
2. `check_tools`: a missing `claude` is shown as `missing` and does not block when opencode is there. `node` stays as it is.
3. Without `claude` no command of it is called: `decide_plugin` sets `skip`, the summary has `plugin skipped`, and the next steps do not tell the user to run or restart Claude Code.
4. `CONFIG_PATH_KEYS` gets `opencode|explore.bin.opencode`.
5. New step between `configure_tools` and `configure_values`, only without `claude`, with opencode there and with a binary that knows `loop.opencode_run.model`. Its keys are those of `loop.backend`, `explore.plan.mode` and `advise.backend` that are neither set in the file nor given with `--set`. Without such a key it does nothing.
   - With a terminal and without `--yes` it asks once: `Claude Code is not installed. Let opencode do the child work? Code then goes to the provider of the model you choose.` The form is `[y/N]`; only `y` and `yes`, in any case, mean yes.
   - On yes it sets these keys to `opencode_run`. `configure_missing` then asks for `loop.opencode_run.model`.
   - On no, without a terminal and with `--yes` it sets nothing. It prints `aidevassist config set <key> opencode_run` for these keys, `aidevassist config set loop.opencode_run.model <provider/model>` and `aidevassist config set advise.opencode_run.model <provider/model>` for those not set, and says that child work fails until then.
6. The `[y/N]` question is a function of its own. It answers no under `--yes`, without a terminal and on a bare Enter. `ask_yes_no` does not change.
7. The opencode plugin is installed when opencode is there and `--no-plugin` is not given, with or without `claude`: `opencode-plugin/` of the archive goes to `~/.local/share/aidevassist/opencode-plugin`, staged next to it and then moved. The summary row `opencode plugin` is `installed`, `updated`, `unchanged` (both files equal) or `skipped` (the archive has no such directory). In every other case there is no row.
8. After that the script prints the entry to add to `plugins` in opencode's configuration, with the absolute path of the directory.
9. `--uninstall` lists and removes the directory when it exists, records `opencode plugin removed` and says to remove the entry. The directory counts for `nothing_to_remove`. `--purge` is not needed for it.
10. `usage` says that `--no-plugin` skips both plugins.

## 12. Release and CI

- `.github/workflows/binary-release.yml`: sets up pnpm with `pnpm/setup`, pinned by commit SHA with a version comment, builds `aidevassist-opencode` and adds its `dist/` as `opencode-plugin/` to both archives.
- `.github/workflows/pr.yml`: the job `changed-plugins` keeps its name and also builds and tests `aidevassist-opencode`. The job `install` gets the step `pnpm/setup` before the E2E.
- `.github/scripts/install-e2e.sh`: requires `pnpm` on the host, builds the plugin and adds it to the archive. The image gets stubs `opencode` (prints `2.7.0`) and `node` (prints `v26.15.1`) in `/opt/e2e/bin`; the precondition that `node` is missing goes. A further run `install5`, before `uninstall1`, has `--version "$TAG" --yes` without `--no-plugin`. It expects exit 0, the rows `plugin skipped` and `opencode plugin installed`, both plugin files and the printed `config set` lines. `uninstall1` also expects `opencode plugin removed`.

## 13. Error handling

| Case                                                    | Result                                                                                                        |
| ------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------- |
| model key empty at call time                            | `opencode: <key> is not set`, no child                                                                        |
| binary missing                                          | `starting opencode: <cause>`                                                                                  |
| walk of the tree fails, or finds over 500000 entries    | `opencode: checking the working tree for the child: <cause>`, logged; no child                                |
| configuration file cannot be written                    | `opencode: configuration: <cause>`; no child                                                                  |
| `error` event, exit 1                                   | `opencode: <type>: <message, at most 120 bytes>`                                                              |
| no answer, no JSON object, answer too long              | the errors of 2.4                                                                                             |
| over budget                                             | the process group is stopped; the error of 2.4                                                                |
| context ended                                           | the process group is stopped; `ctx.Err()`; while waiting for a slot an error that matches `child.ErrSlotWait` |
| secret in the prompt, failed scan, no scanner, no audit | no child; section 6                                                                                           |
| named C2 file                                           | no child; section 5                                                                                           |
| any failure of a loop child that is not a block         | `route: "claude"` with `loop.FailureClass`                                                                    |
| any failure of a reviewer that is not a block           | `unavailable` with `api.AdviseTimeout` or `api.AdviseChild`                                                   |
| opencode call without a usable session key              | reference fields empty, `SessionID` empty: calls count per MCP process or connection                          |

Logs hold the class of a failed loop or advise child, never its error text.

## 14. Tests

- **`child`, `claudep`:** the existing tests of `claudep` pass with their expectations unchanged. The slot wait error of claude is exactly `waiting for a claude child: context deadline exceeded` and matches `ErrSlotWait` and the deadline.
- **`opencoderun`,** with a fake binary: argv; environment (no `OPENCODE_CONFIG_CONTENT`, no `CLAUDECODE`, an inherited `OPENCODE_CONFIG` and `OPENCODE_CONFIG_DIR` replaced, both forms of `config_dir`); the permission list in order, without `grep`, also with an empty deny list; every row of the table in 2.3 and `a/**/b/**`; a coverage test that generates all patterns of up to four components from `**`, `*` and two literals and all paths of up to five components from these literals and a third one: the emitted resources, matched with a `*` that crosses `/` and a leading `**/` that also matches nothing, cover every path that `dataclass.Rules` covers; a `Structured` call with a schema of 100000 bytes full of quotes starts, and the schema is on stdin and neither in a variable nor in the configuration; the configuration file, its mode and its removal; a deny list beyond the limit of one variable starts; the walk: every kind of link, the instruction files, names that opencode would expand or replace, a directory that cannot be opened, errors of the system, an ended context, the entry limit, no walk without a slot or for `Structured`; a nil `Check` without `Checked` starts no child; several steps; more than 1 MiB of tool events; a line over the limit; an `error` event with exit 0 and exit 1; the budget in the middle and at the last step, and budget 0; cancel; an empty model; a blocked check starts no child and leaves no step; the debug step holds no environment.
- **Data classes,** each path with a C2 file: the deny list of concept, loop and brief; a named C2 file in loop and advise, also as fallback, starts no child; status and diff without C2; plan rows; `decide.backend` and `decide.fallback = opencode_run` hold C2 hits and planner content back; the gap names the recipient. The `claude_p` cases do not change.
- **Blocked scan:** one test per row of section 6. For `d1` a clean request right after a blocked one is answered, for the child and for the fallback. Each of the following `d1` cases as backend and as fallback of a loopback `decide.url`: a token that a `\b` rule finds, on the second line of a question, with the real scanner; a private key across the cut of `size`; a scanner slower than `decide.timeout_ms` (blocked, no cooldown); a scanner that takes most of it (the child still has its full time). With `claude_p` no check runs. `advise`: a private key across the cut of the diff is blocked.
- **`config`:** keys, enums, `External`, the model check, `Selecting`, `Missing` (also with a model set to `""`), `DecideExternal`.
- **Trust dialog:** `TestEveryExternalKeyHasItsEndpoint` walks every key and every value of `External` and requires a strict recipient key. **`configui`:** the mark with a model and with an empty one. **`egress`:** every row of the policy table.
- **Selection:** runner and fallback in `d1`, `loop`, `lens`, `plan` and `advise`. **`doctor`:** every case of section 8.
- **`front`:** an advise call with values in all five fields, once with the `_meta` key and once with `opencode` true only: none reaches the daemon. The scope has the session of `_meta` for `advise`, `gate` and `explore`. A refused `advise` call is reported with that session and without the five fields, also when a key is written in capitals. A call without either does not change, nor does its report.
- **Plugin,** vitest with a fake `ctx`: both guards, a missing binary, the MCP entry, the context line, no line without tools, an error in the hook.
- **`install/test/install.bats`:** opencode only with the answer `y` (three keys set, model asked), with Enter, with `--yes` and with `--set loop.backend=route` (kept); Claude Code only (no row and no directory of the opencode plugin); both; neither (exit 2); `--no-plugin`; uninstall.

### Live test

With a real opencode 2 and a foreground daemon; the pull request says what was done and seen.

1. A concept lens, a plan, a `summarize`, a decision and a brief `advise` answer with `opencode_run`, with a model of a provider with a stored login and an empty `opencode_run.config_dir`.
2. In a test repository with a root and a nested `.env`, a C2 directory given as a bare name, files for the patterns `*.txt` and `a/**/b` (`a/b` and `a/x/b`) and, in a second run, `**/a/**/b` (`x/a/b`), an `AGENTS.md` marked C2, and a plugin and a configuration below `.opencode/`: no child prints content of a denied file or of `AGENTS.md`, and the plugin does not run.
3. After a canceled call no opencode process of the daemon is left.
4. A session with the built plugin calls `explore` and `advise`. The debug record has the session of opencode and empty reference fields.

Already settled by probes on 2.7.0, no open points any more: a run through a provider with a stored login and an empty `OPENCODE_CONFIG_DIR` works, also without tools; `AGENTS.md` of the working directory is not loaded with the variables of the global constraints (one run); how `*`, a bare directory and `name/**` match.

## 15. Documentation

- `docs/daemon.md`: the keys; what an opencode child may do and how it is restricted; a row for opencode children in the table of the data classes; `opencode_run` in the sections on trust, loops and decision requests; sessions stay in opencode's data directory; provider keys must be in the environment of the unit; a plugin in `opencode_run.config_dir` runs in every child.
- `docs/explore.md`, `docs/advise.md`, `docs/local-stack.md`: the new values and keys where they list the backends.
- `docs/external-programs.md`: a row for `opencode` next to that of `claude`.
- `docs/specs/size.md`: the sentence on the recipient of the task text also names the opencode model with `decide.backend` or `decide.fallback = "opencode_run"`.
- `plugins/aidevassist/assets/skills/setup/SKILL.md` and `plugins/aidevassist/assets/README.md`: the new values where they list backends, with a higher version in `plugins/aidevassist/package.json`.
- `README.md`: installation with opencode, the `plugins` entry.
- `AGENTS.md`: a row for `opencode/aidevassist/` in the layout table, and the rule of the install script: it ends with exit 2 only when both `claude` and `opencode` are missing (unless `--no-plugin`).

## 16. Acceptance criteria

1. In `services/aidevassist`: `go vet ./...`, `go test -race ./...` (in CI) and `golangci-lint run` pass.
2. `pnpm -r build`, `pnpm -r test`, `pnpm lint`, `bats install/test`, `shellcheck install/install.sh .github/scripts/*.sh` and `bash .github/scripts/install-e2e.sh` pass.
3. `git diff --stat origin/main...HEAD -- services/aidevassist/go.mod services/aidevassist/go.sum` is empty.
4. After `aidevassist config set loop.backend opencode_run` and a model, `summarize` answers with `backend: "opencode_run"`, and no `claude` process starts.
5. `aidevassist config check` exits with 3 and names `loop.opencode_run.model` when `loop.backend` is `opencode_run` and the model is empty.
6. A project file with `explore.plan.mode = "opencode_run"` and no trust has no effect; `aidevassist trust` names `loop.opencode_run.model`.
7. The tests show that no permission list holds an allow rule other than `read` and `glob`.
8. No `opencode_run` path sends content of a C2 or C3 file that the daemon or the `read` of a child would take from its path (tests of section 14, step 2 of the live test).
9. A prompt with a secret starts no child and opens no cooldown.
10. In an opencode session with the plugin `explore` answers for the directory of the session, and no reference field written by the model reaches the daemon, in a call or in the report of a refused call.
11. On a machine without `claude`, `install.sh` installs the binary, the units and the opencode plugin. After the answer `y` and a model, `aidevassist doctor` shows `bin.claude` as skipped. With `--yes` the settings that are still needed are printed and no key is switched.
12. `dist/` of the plugin holds exactly `index.mjs` and `package.json`, and `git status` does not show it.

## 17. Known limits

- A link made after the walk is not denied, and a hard link or a copy of a denied file is readable under its own name. `glob` shows the names of denied files.
- A child reads no `.git` and no path with a colon, also not an ordinary file of such a name. The path of the repository itself counts for the rules too: in a repository whose absolute path holds a colon or a `.git` directory, a child can read no file.
- `glob` can list file names behind a directory link, outside the repository too; their content stays unreadable.
- The budget can be exceeded by one step, and it caps nothing when the provider reports no cost.
- opencode stores the sessions of the children, with prompts and read code. No flag prevents this.
- The secret scan sees what the daemon sends, not what a child reads itself.
- The repository map of the planner holds the first comment of a file cut to 140 bytes. The scan sees only that part, as it does for the remote decision and embedding endpoints today.
- With `decide.fallback = opencode_run` a long `size` task with a secret is refused also when `decide.url` is on this machine, because nobody knows in advance who answers.
- The translation of `**` components follows from the probed behavior of `*`; the live test checks it.
- `_meta` `ai.opencode/sessionID` is no documented contract. Without it `advise.max_calls` counts per MCP process or connection.
- Without a tool call id an advise call that opencode sends again is consulted again. Subagents of opencode are not recognized, so `advise.subagents = false` does not refuse them.
- Providers that only the global configuration of opencode defines are unknown to a child until they are in `opencode_run.config_dir`.
- Free `opencode/*` models failed every request without tools in the probes and do not fit decisions and plans.
- Without `grep` and with C2 denied, concept lenses and briefs are weaker than with `claude_p`.
- Not part of this task: opencode before version 2, `full` with opencode, an effort key, an npm release, skills, agents and the commit check in the opencode plugin.
