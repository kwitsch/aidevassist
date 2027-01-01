# Tool `advise`

A second opinion from a stronger model at the decision points of a session. It replaces the advisor of Claude Code, which turns off on 2027-01-05 (UTC) for subscriptions and Console accounts. It is a functional replacement, not an identical one: an MCP tool receives only what the calling model writes, so the caller asks a question instead of calling without arguments.

## Switch it on

The tool is off by default, because every consult costs quota on a strong model. While it is off, sessions do not see it.

```bash
aidevassist config set advise.mode brief # or full
systemctl --user reload aidevassist.service
```

Then start a new session: Claude Code learns the tools of a server when a session starts. It needs the plugin from version 0.2.0 on for the parts that depend on the session: the subagent rule, the model rule and level `full`.

## What a call looks like

`stage` (`plan`, `stuck` or `verify`) and `question` are required; `context`, `files`, `diff` and `root` are optional. The server instructions tell the model when to call and how to treat the advice. The answer is always one of these, never a tool error for a consult that did not work out:

| `status`      | Meaning                                                                                                                                                                                                                 |
| ------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `ok`          | `verdict` (`proceed`, `adjust`, `stop`) and `advice`, at most `advise.max_advice_bytes`; the file at `path` holds question and complete advice (when it cannot be written, `advice` is complete and there is no `path`) |
| `refused`     | a rule said no and no model ran: `off`, `limit`, `busy`, `subagent`, `not_stronger`, `nested`                                                                                                                           |
| `unavailable` | the consult failed: `timeout`, `child`, `upstream`, `egress`, `empty`                                                                                                                                                   |

Invalid input, a foreign root and the like stay errors, as for the other tools. `aidevassist cli advise` takes the same JSON from a shell.

## Levels

|                                         | `brief`                                                                                                                                                       | `full`                                                                         |
| --------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------ |
| The reviewer sees                       | the question, the context and, with `diff`, git status and the diff; it reads the repository itself (`Read`, `Grep`, `Glob`; opencode only `read` and `glob`) | the whole conversation, as a fork of the session; it has no tools              |
| Needs                                   | nothing                                                                                                                                                       | the session reference of the plugin                                            |
| Cost                                    | bounded by the input and the budget                                                                                                                           | the whole conversation is read uncached at the reviewer's rates, on every call |
| Measured (small task, Sonnet asks Opus) | 14 s, $0.10                                                                                                                                                   | 11 s, $0.29                                                                    |

`full` can be far more expensive than the example. In a test, a session of two lines already had a conversation of 300,000 tokens, because the tool lists of many connectors are part of it. Start with `brief`.

`full` falls back to `brief`, with a note, when there is no session reference, the call comes from a subagent, or the fork fails with time left. The daemon never parses a transcript: it checks that the path is a transcript of this user, waits until the file stopped growing and hands it to `claude -p --resume <path> --fork-session`. The session itself stays unchanged, and the fork leaves no file. The turn that asked shows as interrupted in the fork, so the question must state the current intent.

## Rules

- **Reviewer above caller.** `advise.claude_p.model = "auto"` asks Opus for Haiku and Sonnet, and Fable for Opus. Fable has no stronger Claude model, so its calls are refused, unless `advise.backend` is `external` or `opencode_run`. A fixed model must belong to a stronger family than the caller's. Without the plugin the caller's model is unknown; the call runs with a note.
- **Main session only**, unless `advise.subagents` is true. Users of the built-in advisor reported that most of its calls came from subagents.
- **`advise.max_calls` per session** (4), one at a time. A failed consult counts, because it cost something. The counters live in memory: they start again when the daemon does, and after a day.
- **Two minutes.** Claude Code moves a longer tool call to the background, which would defeat the purpose, so a consult ends after `advise.timeout_ms` (110 s, at most 115 s). It has child slots of its own and does not wait for concept lenses or loops.
- **A repeated call** with the same tool use id gets the stored answer. Only a finished consult is stored: a call whose caller went away before the answer, and a `busy` refusal, are consulted when they come again.
- **All keys are strict.** A cloned repository cannot switch the tool on or raise its limits.
- **Secret files stay out.** A file of the class C3 in `files` is refused with `bad_request`, and C3 files are left out of git status and the diff for every reviewer, see [data classes](daemon.md#data-classes).

The rules rest on what the plugin's hook reports. The fields arrive as tool arguments and are not authenticated: without the plugin a model could fill them in itself. They keep mistakes out, not an attacker with the rights of the user.

In an opencode session there is no such hook. The wrapper empties these fields, and the calls are counted by the session that opencode sends with every tool call. Subagents of opencode are not recognized, and a call that is sent again is consulted again.

## External reviewer

`advise.backend = "external"` sends the question, the context, the files and the diff to `llm.url` with `advise.external.model` (else the first of `llm.models`). While advise is on with this backend, `llm.url` must be set: `config check`, the status of the daemon and `doctor` list it as missing. It never gets the conversation: level `full` answers with `brief` there. Everything passes the egress checks of [daemon.md](daemon.md#generative-loops-and-egress), the question and context included. A consult over 1 MiB (prompt plus files), or naming a file that is missing or cannot be read as a regular file, sends nothing and is `unavailable` with `egress`. A consult whose prompt is too long for the judge (its state holds at most 100000 bytes) passes the egress checks, is not sent and goes to the Claude reviewer, with a note naming `instructions_too_long`. A block ends the consult; a failed or rejected answer goes once to a Claude reviewer, with a note. Files of the [data class](daemon.md#data-classes) C2 block an external consult when they are named (`egress`, check `class`) and are left out of its git status and diff. On another working tree (`root`) the files are read from that tree, like the diff.

The secret scan knows the formats of common keys and tokens. An invented AWS secret key was found as an assignment on its own line and inside a sentence ("is this key fine: ..."), but a value that no rule matches passes. Do not rely on it for text you write.

## opencode as reviewer

`advise.backend = "opencode_run"` asks `advise.opencode_run.model` through `opencode run`, and `advise.fallback = "opencode_run"` lets it step in for a failed external model in place of Claude. The model has no default, and it is not compared with the caller's: the choice is yours. opencode cannot fork a session, so level `full` answers with `brief` and a note. `advise.opencode_run.max_turns` and `advise.opencode_run.max_budget_usd` bound a consult. When the reviewer fails, the answer is `unavailable`; no other reviewer steps in.

The reviewer counts as a recipient outside this machine and Claude. A named C2 file, or a secret in the question, the context or the uncut diff, starts no child: the answer is `unavailable` with `egress` and a note with the check. C2 files are left out of git status and the diff and are denied to the reviewer's `read`. What the child may do and what opencode stores: [daemon.md](daemon.md#opencode-children).

## How the pieces fit

1. The plugin's `PreToolUse` hook runs `aidevassist hook advise`. It drops the reference fields the model wrote, sets the real ones (`session_id`, `transcript_path`, `agent_id`, `caller_model`, `tool_use_id`) and allows the call. It never blocks: on any problem it prints nothing.
2. The MCP server forwards the call with the session's scope to `POST /v1/delegate/advise`.
3. `internal/advise` applies the rules and starts the reviewer. The child loads no settings, plugins, hooks or MCP servers.
4. The daemon writes the out file below `.git/aidevassist/out/` and one line to `~/.local/state/aidevassist/advise.jsonl`: session, stage, status, verdict, level, model, the caller's model, time and the cost of the reviewer, but no question, advice or file name (unless `debug.collect` is on, see [Session data](daemon.md#session-data)).

`aidevassist doctor` shows the setup without asking a model.

## Checked with Claude Code 2.1.357

- A hook may rewrite the input of a plugin's MCP tool, and its `allow` is enough; a forged `session_id` was replaced.
- The hook names the caller's model, and `agent_id` inside a subagent.
- Forking works during the running call, from another directory, without tools and without a session file; the original transcript stayed the same byte for byte.
- The answer lists the cost per model, so the reviewer's own cost can be told from that of the conversation.

## Open

- Whether advice pays off with current models is not proven. The journal has the data: consults per stage, verdicts, cost. Compare after some weeks of use.
- `$.model.complete({from})` of the mods API would come closer to the built-in advisor, but it runs outside the daemon and its limits.
