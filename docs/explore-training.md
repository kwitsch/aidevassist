# Training scenario for explore

`explore` is meant to replace the first part of the taskflow design workflow (`build-task`): a scout reads the task and picks 1 to 4 lenses, one explorer agent per lens writes a report, and the designer works from those reports. This scenario measures how close a candidate comes to that, for a planner that runs through `claude -p` and for one that runs through the external endpoint. The code is in `development/explore-training/`.

## What is measured

A case is a merged pull request of this repository: a task text in the words of a user, and the commit before the change. What the change really touched is the solution.

| Item      | Definition                                                                                                                                                         |
| --------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| core      | changed source files that existed before; without tests, documents and manifests, because naming the same documents for every task would score without any insight |
| targets   | the functions, types and variables the change edited in those files                                                                                                |
| precision | share of the found files that were changed (tests and documents count as correct)                                                                                  |
| total     | 0.7 × F2 of core recall and precision, plus 0.3 × share of the targets that were named or pointed at. A run that fails scores 0                                    |
| train     | 9 cases to work with                                                                                                                                               |
| holdout   | 5 cases to check a finished candidate once. Do not look at them while training                                                                                     |

Every case is checked out into a repository of its own that holds only the base commit and its ancestors. The agents cannot read outside of it.

| Arm                           | What it does                                                                                                   |
| ----------------------------- | -------------------------------------------------------------------------------------------------------------- |
| `reference`                   | scout and explorers with the prompts and the model of the workflow (taskflow 4.0.3)                            |
| `claude_p`                    | a planner without tools turns the task and the file list into lenses; the real daemon runs them                |
| `external`                    | the same through the external endpoint, with the request and retries of the daemon's client                    |
| `oracle`                      | outlines of exactly the changed files: the most a plan can reach with today's `explore`                        |
| `frequent`, `words`, `random` | controls without insight: the files changed most often in the other cases, the words of the task, random files |

The arm `tool` calls `explore` with the task alone, as a session does; `explore.plan.mode` in the `config` of the candidate picks the planner. The arms `claude_p` and `external` plan in the harness, to try prompts without building the daemon; both read the prompt of the daemon, `services/aidevassist/internal/plan/planner.md`.

## Results

2026-12-23, `explore` with the language servers for Go, shell and TypeScript, planner model haiku or the gateway's `auto`, all 14 cases. The rows are in `development/explore-training/results/baseline.json`.

| Arm                        | Runs | Total | Core recall | Precision | Targets | Files | Answer (tokens) | Claude tokens | USD   | Seconds |
| -------------------------- | ---- | ----- | ----------- | --------- | ------- | ----- | --------------- | ------------- | ----- | ------- |
| `oracle` (8 hits per lens) | 1    | 0.81  | 1.00        | 1.00      | 0.36    | 4.6   | 1,300           | 0             | 0     | 2.5     |
| `reference`                | 1    | 0.75  | 1.00        | 0.29      | 0.99    | 33.7  | 13,000          | 1,690,000     | 0.121 | 101     |
| `claude_p`                 | 3    | 0.73  | 0.90        | 0.45      | 0.79    | 12.8  | 5,700           | 12,000        | 0.002 | 12      |
| `external`                 | 3    | 0.59  | 0.76        | 0.37      | 0.67    | 15.0  | 5,000           | 0             | 0     | 16      |
| `frequent`                 | 1    | 0.32  | 0.55        | 0.20      | 0.22    | 11.9  | 3,400           | 0             | 0     | 4       |
| `words`                    | 1    | 0.24  | 0.40        | 0.22      | 0.07    | 22.4  | 2,300           | 0             | 0     | 7       |
| `random`                   | 1    | 0.08  | 0.13        | 0.07      | 0.01    | 11.6  | 2,600           | 0             | 0     | 5       |

- `claude_p` reaches the total of the workflow with under 1 percent of its Claude tokens in an eighth of the time. It gets there differently: the workflow finds every source file among many others, `claude_p` misses one in ten and names far fewer that do not matter.
- `external` is well above the controls and costs no Claude tokens, but misses one source file in four and varies more, because the gateway picks another model each time.

### Round 1

The first candidate (file names only, 8 hits per lens) had 0.43 with `claude_p` and 0.33 with `external`.

| Change                                                                              | `claude_p` on train   | `external` on train |
| ----------------------------------------------------------------------------------- | --------------------- | ------------------- |
| 32 instead of 8 hits per lens, 1200 instead of 300 tokens                           | better, +0.09         | not measured alone  |
| the same and a new planner prompt                                                   | undecided, +0.01 more | not measured alone  |
| the same and a repository map: per file its first comment and the names it declares | better, +0.19 more    | not measured alone  |
| all three against the first candidate                                               | better, +0.29         | better, +0.29       |
| a second round that sees what the first one found                                   | undecided, -0.01      | undecided, +0.01    |

| Holdout, measured once | Before | After | Reference |
| ---------------------- | ------ | ----- | --------- |
| `claude_p`             | 0.47   | 0.77  | 0.78      |
| `external`             | 0.33   | 0.54  | 0.78      |

- **The map is what counts.** File names do not say that `d1` is the client of the decision model. The map costs no model call and about 2,300 tokens for 200 files.
- The second round doubles tokens and time for nothing and is off. `prompts/follow-up.md` keeps its prompt; `followUp` in a candidate turns it on.
- The holdout has now been used once. After more rounds it needs new cases to stay a fair check.
- The candidate lives in `candidate.json`. Calls with lenses of their own keep the defaults of 8 hits and 300 tokens per lens.

### The tool plans itself

Since the plan moved into the daemon (`explore.plan.mode`, see [explore.md](explore.md)), a call needs only the task. All 14 cases, rows in `results/tool-claude_p.json` and `results/tool-local.json`:

| Planner                | Runs | Total       | Train | Holdout | Core recall | Precision | Seconds | Claude                      |
| ---------------------- | ---- | ----------- | ----- | ------- | ----------- | --------- | ------- | --------------------------- |
| workflow (`reference`) | 1    | 0.75        | 0.73  | 0.78    | 1.00        | 0.29      | 101     | 1,690,000 tokens            |
| `tool`, `claude_p`     | 3    | 0.72 ± 0.02 | 0.69  | 0.76    | 0.91        | 0.42      | 11      | one short call, not counted |
| `tool`, `local`        | 1    | 0.51        | 0.54  | 0.47    | 0.70        | 0.27      | 8       | none                        |

- The daemon reaches what the harness promised.
- `local` uses only the embedding and the decision endpoint. It is clearly better than the controls (0.32) and close to the external planner, without a model that writes text. It finds the place of a behavior well and the layers around it badly.
- `local` was put together on the train cases: the embedding alone, two wordings of the question and the number of files were compared there. The holdout had been used once before for the other planners.

## Does the scenario tell good from bad?

Measured with the first candidate.

| Check                                                                          | Result                                       |
| ------------------------------------------------------------------------------ | -------------------------------------------- |
| Controls are ordered as expected                                               | oracle > reference > planners > random       |
| A planner without the file list (should be worse)                              | worse, -0.125 (90 % interval -0.19 to -0.06) |
| More evidence per lens: 32 instead of 8, budget 1200 tokens (should be better) | better, +0.089 (0.05 to 0.13)                |
| The same candidate against itself, three pairs of single runs                  | undecided, differences up to 0.04            |
| An explorer tries to read another case                                         | denied                                       |

Because equal candidates differ by up to 0.04, `compare` only calls a difference of at least 0.05 whose interval leaves out 0.

## Training

```bash
(cd services/aidevassist && CGO_ENABLED=0 go build -o /tmp/aidevassist ./cmd/aidevassist)
export AIDEVASSIST_TRAIN_DECIDE_URL=http://127.0.0.1:8080   # without it, claude -p decides
export AIDEVASSIST_TRAIN_EMBED_URL=http://127.0.0.1:8081/v1   # for explore.plan.mode = local
export AIDEVASSIST_TRAIN_LLM_URL=http://127.0.0.1:3001 AIDEVASSIST_TRAIN_LLM_MODEL=auto   # for external
cd development/explore-training
node src/main.ts run --arm claude_p,external --runs 3 --bin /tmp/aidevassist --work /tmp/training --out /tmp/new.json --candidate /tmp/candidate.json
node src/main.ts compare results/baseline.json /tmp/new.json --arm external
```

A run against a decision endpoint that is not on a loopback address needs `gitleaks` on the `PATH` of the daemon, or the setting `decide.egress = "off"`.

1. Copy `candidate.json` and change one thing: the planner prompt, what the planner sees (`files`), the effort, `maxLenses`, the budget of the call, or daemon settings under `config` (dotted keys such as `explore.evidence_per_lens`).
2. Run the arm you train on `train` with 3 runs and compare it with the best candidate so far. Keep the change only when the verdict is `better`.
3. A change of `explore` itself is measured the same way: build the binary and pass it with `--bin`.
4. At the end run both arms once on `--split holdout`. A candidate that wins on `train` and loses there has learned the cases, not the task.
5. Store the rows of an accepted candidate as the new baseline.

The planner prompt must not name anything of this repository; a test checks its folders. Tasks must not name a file; a test checks that too.

## Limits

- All cases come from one repository, mostly Go. A second repository would show whether a prompt has learned this one. A case needs only an id, two commits and a task text.
- The solution is what one change touched. A useful place the change left alone counts as wrong, so precision is a lower bound, for the reference as well.
- The scenario scores places, not explanations. The reports of the workflow also describe patterns, constraints and pitfalls, and `explore` returns none of that. Whether a designer works as well from places alone is not measured.
- The task texts were written after the fact from the pull requests.
