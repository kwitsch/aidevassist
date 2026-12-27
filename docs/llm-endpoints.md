# LLM endpoints: observed behavior

What real endpoints do that the API references do not say, measured on 2026-12-23 with the daemon, the CLI and an MCP session. The setup was one small local decision model behind `/v1/systemone`, a local embedding model, and an OpenAI-compatible gateway that spreads one model alias over several cloud providers. Times depend on that hardware; read them as orders of magnitude. The rules the daemon follows are in [daemon.md](daemon.md).

## Decision model (`decide.url`, System One)

- **A score is the most likely level.** The endpoint answers `score` with a whole number and puts the detail into `probabilities`. Sorting by it ties items that differ clearly, so the daemon uses the expected level.
- **A score needs 2 to 10 levels.** A choice works with a single option and with 255.
- **An unknown model name is a `400`**, not a `404`.
- **Time grows with the state, and faster than linearly.** Budget `decide.timeout_ms` by the size of the text:

  | Request                            | Time          |
  | ---------------------------------- | ------------- |
  | one question, one sentence         | 0.05 to 0.3 s |
  | eight score questions, short items | 1 s           |
  | 64 score questions, short items    | 5 to 9 s      |
  | one question, 8 kB of text         | 2 s           |
  | one question, 30 kB of text        | 16 s          |
  | one question, 60 kB of text        | over 50 s     |

  `gate`, `judge` and the judge of external answers accept far more text than such a model answers in time. Cut the text before you ask.
- **A request that timed out keeps the server busy.** After the 60 kB request was given up, even one-line questions waited or timed out for a while. A cooldown after a timeout is therefore right, and retrying a timeout is not.
- **Ask for one property per question.** Several questions about the same state in one request cost little. A question that joins several conditions with "and" gets a middling probability for good texts. "Does it have this defect?" separates more clearly than "Is it complete and correct?". Some properties do not separate at all: five wordings of the question whether a diff changes behavior left a behavior change between 0.27 and 0.47, or a comment change at 0.43 to 0.63. The gate catalog therefore has no entry `change-needs-tests`.
- **The secret scan of a remote endpoint costs next to nothing.** With an active `decide.egress` a check of 3 KB, the size of an explore filter request, took 39 ms for the first scan after the start and about 1 ms for later ones; 1 MB took 0.7 s (development machine with four cores). Until the scan moved into the daemon a check took 0.7 s, because a process started for each.
- **Do not ask what the state does not show.** A judge that sees the answer but not the source files cannot confirm correctness. It also recognizes a text that breaks off only sometimes; use `finish_reason` for that.

## Chat models (`llm.url`, OpenAI-compatible)

- **`finish_reason: "length"` comes with content.** The text looks normal and just stops.
- **Reasoning counts against `max_tokens`.** The reasoning text arrives separately in `reasoning_content`. With a small limit the reasoning can use it up: one gateway answered `502` ("reasoning only, no content") after a minute. Leave `llm.max_tokens` at 0 or set it to several thousand.
- **Gateways refuse parallel requests at once.** With a few slots in use the next request gets `429` within milliseconds, so a short wait and a retry are enough.
- **`502` can mean one failed provider.** The gateway tries several itself first, so such an answer may take a minute. The next attempt may reach another provider.
- **A gateway may answer equal prompts from a cache.** The second answer comes at once and is identical, also when the first one was useless. Repeated runs then look perfectly stable. For measurements put something different into every prompt.
- **Structured answers are often slightly broken.** Of 14 plans that should be one JSON object, 2 lacked the last brace or had one bad entry. Read the parts one by one instead of the whole.
- **An alias hides who answers.** `model` in the answer repeats the alias (`auto`), so the audit line names the alias and not the provider.
- **The address does not tell where data goes.** A gateway in the local network can pass prompts to cloud providers. `llm.url` is treated as external whatever its address is. Requests to `decide.url` are scanned for secrets and audited unless its host is a loopback address; set `decide.egress = "on"` when a gateway on this machine forwards them.
- **Input limits differ by provider.** A file of 130 kB was refused with `413`.

## Embeddings (`embed.url`)

`explore.plan.mode = "local"` uses them to find the files a task is about.

- The input limit is the server's physical batch size (2048 tokens here), not the context size in the model list. A longer input is a `400`.
- 100 short texts in one request took 1.5 s. An empty string is accepted, an empty list is refused.
- Cosine similarities lie close together: 0.74 for the matching function and 0.58 to 0.64 for unrelated text. Rank by them; do not use a fixed threshold. Ranking 70 to 90 described source files took 0.4 s and put half of the changed ones among the first four.
- Check that a model name leads to the model it names. Two names returned the same vectors (cosine 0.9999 or more).

## Testing against a real endpoint

- Use a scratch configuration through `XDG_CONFIG_HOME` and `XDG_STATE_HOME` and a daemon in the foreground (see [daemon.md](daemon.md)). Setting `explore.bin.claude` to `/bin/false` shows every fallback without paying for one.
- Never put the address or a token of a private endpoint into this repository, a commit or a pull request.
- A model list can contain paid models. Name the model explicitly.
- To compare judge questions, collect real answers, damage copies of them (refusal, promise, cut, placeholder, other task) and count what each rule accepts. Check the chosen rule on answers that were not used to choose it.
- The live test of the gate catalog runs in `services/aidevassist` with `AIDEVASSIST_LIVE_DECIDE_URL` set to the endpoint: `go test -count=1 ./internal/gates -run TestLiveCatalog -v`. It keeps the address out of its errors.
- The race detector does not run on kernels with 47-bit user addresses (Raspberry Pi OS: `ThreadSanitizer: unsupported VMA range`). Run `go test ./...` there and leave `-race` to CI.
