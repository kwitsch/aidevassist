# Local endpoints

The daemon can use three optional HTTP endpoints: a decision model, an embedding model and an OpenAI-compatible chat model. This page says what needs which, what each must answer, and how to start and wire them. Observed behavior is in [llm-endpoints.md](llm-endpoints.md), the rules of the daemon in [daemon.md](daemon.md). A command under a **Not verified** line or `# Not verified` comment was not run; every other command was run on 2026-12-24, where only the base URL, token path and model name may be replaced.

## What needs which endpoint

| Feature                                                                                          | Needs                                                                                                                                                                                                   | If it is not there                                                                                                                                                                                              |
| ------------------------------------------------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| definition, references, outline, implementations, callers, callees, `impact` lenses of `explore` | no endpoint                                                                                                                                                                                             | (not affected)                                                                                                                                                                                                  |
| filtering of `text` and `symbol` hits in `explore` calls that name their lenses                  | decision backend                                                                                                                                                                                        | hits stay unfiltered, gap `not filtered: ...`                                                                                                                                                                   |
| `gate`, `rank`, `judge`, `size`, `/v1/decide`                                                    | decision backend                                                                                                                                                                                        | error `upstream`                                                                                                                                                                                                |
| `triage`                                                                                         | no endpoint                                                                                                                                                                                             | (not affected)                                                                                                                                                                                                  |
| `explore` without lenses, `explore.plan.mode = claude_p` (default)                               | Claude; above 800 source files also embeddings                                                                                                                                                          | above 800 files the call fails with `upstream`; name the lenses                                                                                                                                                 |
| `explore` without lenses, `explore.plan.mode = opencode_run`                                     | opencode 2 and `loop.opencode_run.model`; above 800 source files also embeddings                                                                                                                        | the call fails with `upstream`                                                                                                                                                                                  |
| `explore` without lenses, `explore.plan.mode = local`                                            | embeddings; the decision backend improves the ranking                                                                                                                                                   | the call fails with `upstream`                                                                                                                                                                                  |
| `summarize`, `draft`, `run_task`                                                                 | nothing with `loop.backend = claude_p` (default); with `opencode_run`: opencode 2 and its model; with `external`: chat, `llm.models` and the decision backend (judge)                                   | a failed or unjudged external answer is handled by the child of `loop.fallback`, Claude by default                                                                                                              |
| `advise` (off by default)                                                                        | nothing with `advise.backend = claude_p`; with `opencode_run`: opencode 2 and its model; with `external`: chat, a model name (`advise.external.model` or `llm.models`) and the decision backend (judge) | a failed, unjudged or rejected external answer goes once to the reviewer of `advise.fallback`, Claude by default; a failed `opencode_run` reviewer, a missing model name or an egress block gives `unavailable` |

"Decision backend" means `decide.backend`: `typesafe` (default) is the decision endpoint `decide.url`, `claude_p` is one `claude -p` child per decision, `opencode_run` is one `opencode run` child per decision (`decide.opencode_run.model`). Without any endpoint:

```bash
aidevassist config set decide.backend claude_p
aidevassist config set decide.timeout_ms 30000
```

With opencode: `aidevassist config set decide.backend opencode_run` and `aidevassist config set decide.opencode_run.model <provider/model>`. The free `opencode/*` models refused requests without tools when they were tried and do not fit decisions and plans.

These decisions then use Claude quota. With the untouched default `typesafe` and nothing listening, `explore` still answers (hits of named lenses stay unfiltered; those of planned lenses are never filtered), `gate`, `rank`, `judge` and `size` fail, and `aidevassist config check` reports `missing decide.url` until it is set explicitly, although it has a default. `advise.mode` stays `off` by default.

## Wire contracts

### Decision model

- `POST <decide.url>/v1/systemone` (a trailing `/v1` of `decide.url` is removed first), `Content-Type: application/json`; `Authorization: Bearer <token>` only with `decide.token_file`.
- Request: `{"model": <decide.model, default "jev-latest">, "state": "<text>", "questions": {"<id>": {"type", "instructions", "criteria"}}}`. `criteria`: none for `noul`; for `choice` an object mapping option name to description (1 to 255 options, the description may be empty); for `score` an array of 2 to 10 levels, lowest first.
- Answer: status 200, `{"model": <non-empty>, "answers": {"<id>": ...}}` with exactly the asked ids, each with the asked `type`: `noul` has `noul` (0..1); `choice` has `choice` (an asked option name) and `confidence` (0..1), `probabilities` optional in general (but the `size` tool needs it with an entry for every option and otherwise fails with `upstream`); `score` has `score` (0 to levels-1) and `confidence` (0..1), `probabilities` keyed `"0"`, `"1"`, ... optional (when every level has one, the daemon uses their mean). One bad answer fails the whole request. Other top-level fields are ignored.
- Failures: a status with `{"error": {"message"}}`; 400, 413 and 422 refuse that request only; every other failure pauses the endpoint for 15 s. Redirects are not followed.

```bash
curl -sS http://127.0.0.1:8080/v1/systemone -H 'Content-Type: application/json' \
  -d '{"model":"jev-latest","state":"The sky is blue.","questions":{"a":{"type":"noul","instructions":"Is the text about the sky?"},"b":{"type":"choice","instructions":"Which color does the text name?","criteria":{"blue":"","red":""}},"c":{"type":"score","instructions":"How clear is the text?","criteria":["unclear","mostly clear","clear"]}}}'
# expected shape (values differ): {"model":"...","answers":{"a":{"type":"noul","noul":0.9},"b":{"type":"choice","choice":"blue","confidence":0.9,"probabilities":{"blue":0.9,"red":0.1}},"c":{"type":"score","score":2,"confidence":0.8,"probabilities":{"0":0.05,"1":0.15,"2":0.8}}}}
```

### Embeddings

- `POST <embed.url without a trailing /v1>/v1/embeddings`, body `{"model": <embed.model, default "nomic-embed-text-v1.5">, "input": ["...", ...]}`, at most 64 texts per request, each cut at 4000 bytes (the server must accept that length in one batch). No `Authorization` header, ever: the endpoint must not require a token.
- Answer: status 200, `{"data":[{"index":0,"embedding":[...]}]}`, one non-empty vector per text, all of the same length; without `index` the order of the answer counts. No retry; the whole call (all batches) has 30 s. Redirects are not followed: a redirect is a failed status.

```bash
curl -sS http://127.0.0.1:8081/v1/embeddings -H 'Content-Type: application/json' \
  -d '{"model":"nomic-embed-text-v1.5","input":["search_query: ping","search_document: pong"]}'
# expected: two entries in "data" with vectors of equal length
```

### Chat

- `POST <llm.url>/v1/chat/completions` (`llm.url` with or without `/v1`), body `{"model": <first of llm.models>, "messages": [{"role":"user","content":"..."}], "reasoning_effort": "low"}`, plus `max_tokens` only when `llm.max_tokens` is above 0. The server must accept `reasoning_effort` (it may ignore it). `Authorization: Bearer <token>` only with `llm.token_file`. `advise` may name `advise.external.model` and `advise.external.reasoning_effort` instead.
- Answer: status 200, `{"model": "...", "choices":[{"finish_reason":"stop","message":{"content":"..."}}]}`. `finish_reason` `length` or `content_filter` and an empty `content` are failures (reasoning text in another field does not count). 429, 502, 503 and 504 are retried twice (after 2 and 10 s); 3 minutes for all attempts; redirects are not followed. The daemon does not call `GET /v1/models`.

```bash
curl -sS http://127.0.0.1:3001/v1/chat/completions -H 'Content-Type: application/json' \
  -d '{"model":"local-chat","reasoning_effort":"low","messages":[{"role":"user","content":"Reply with the single word pong."}]}'
# expected: choices[0].finish_reason is "stop" and choices[0].message.content is not empty
```

With a token, create the token file first ([Token files](#token-files)), then keep the token off the command line (same form for the decision curl, with `decide.token`), **Not verified**:

```bash
printf 'Authorization: Bearer %s\n' "$(cat "${XDG_CONFIG_HOME:-$HOME/.config}/aidevassist/llm.token")" |
  curl -sS -H @- http://127.0.0.1:3001/v1/chat/completions -H 'Content-Type: application/json' \
    -d '{"model":"local-chat","reasoning_effort":"low","messages":[{"role":"user","content":"Reply with the single word pong."}]}'
```

## Run the public parts

All three endpoints can run on public parts: the stock llama.cpp server and models from Hugging Face. The decision model is [`LiquidAI/d1-3B-GGUF`](https://huggingface.co/LiquidAI/d1-3B-GGUF) (its own license, read it before commercial use).

The three server lines below were run on 2026-12-24 with the llama.cpp release `b13678` on a Raspberry Pi 5 without Docker, bound to 127.0.0.1. The three curl checks without a token passed, as did `gate`, `rank` and `explore` with `explore.plan.mode = local`, without Claude. The container setup around them is **Not verified** (Docker was not available). Save it as `compose.yaml` outside your repositories, then `docker compose up -d`; the first start downloads about 4 GB of models.

```yaml
services:
  decision:
    image: ghcr.io/ggml-org/llama.cpp:server
    command: "-hf LiquidAI/d1-3B-GGUF:Q8_0 --no-mmproj --alias jev-latest --host 0.0.0.0 --port 8080"
    environment: {LLAMA_CACHE: /models}
    ports: ["127.0.0.1:8080:8080"]
    volumes: ["models:/models"]
    restart: unless-stopped
  embeddings:
    image: ghcr.io/ggml-org/llama.cpp:server
    command: "-hf nomic-ai/nomic-embed-text-v1.5-GGUF:Q8_0 --alias nomic-embed-text-v1.5 --embeddings --pooling mean --batch-size 2048 --ubatch-size 2048 --host 0.0.0.0 --port 8080"
    environment: {LLAMA_CACHE: /models}
    ports: ["127.0.0.1:8081:8080"]
    volumes: ["models:/models"]
    restart: unless-stopped
  chat:
    image: ghcr.io/ggml-org/llama.cpp:server
    command: "-hf ggml-org/gemma-3-1b-it-GGUF --alias local-chat --ctx-size 8192 --host 0.0.0.0 --port 8080"
    environment: {LLAMA_CACHE: /models}
    ports: ["127.0.0.1:3001:8080"]
    volumes: ["models:/models"]
    restart: unless-stopped
volumes:
  models:
```

- **Speed:** the decision model reads the whole text on every call. The Pi managed about 20 tokens per second: the curl check above took 6 s, one question about a text of 1200 tokens 58 s. There the ranking of the `local` planner and the judge of `summarize` ran into `decide.timeout_ms` (default 15 s, at most 60 s): the plan is then ranked by similarity and by the words of the task, and `summarize` fell back to Claude. For these two use a GPU or a faster machine.
- **Embedding time:** every `explore` call without lenses embeds all source files again when it uses embeddings. All batches together have a fixed 30 s that no configuration key changes; past that the call fails with `upstream`. Then name the lenses or use a faster embedding server.
- **Chat model:** this small one only proves the wiring. Use a stronger one for real work (the judge rejects weak answers and Claude takes over) and raise `--ctx-size` for larger files.
- **Network:** `--host 0.0.0.0` is inside the container; the `127.0.0.1:` prefix of `ports` keeps the service on loopback. The ports equal the defaults of `decide.url`, `embed.url` and `llm.url`, the aliases the defaults of `decide.model` and `embed.model` and the `llm.models` value below.

## Configure and verify

Set only what you run. Another model name goes into `decide.model` or `embed.model`. `embed.url` alone is enough for large repositories with the `claude_p` planner, within the time limit under **Embedding time** above. `local` still asks the decision backend for opinions, so with `decide.backend = claude_p` it is not free of Claude.

```bash
aidevassist config set decide.backend typesafe               # decision endpoint
aidevassist config set decide.url http://127.0.0.1:8080
```

```bash
aidevassist config set embed.url http://127.0.0.1:8081/v1    # embeddings
aidevassist config set explore.plan.mode local               # optional: plan lenses with the endpoints, not with Claude
```

```bash
aidevassist config set llm.url http://127.0.0.1:3001         # chat
aidevassist config set llm.models local-chat
aidevassist config set loop.backend external
```

### Token files

Only for an endpoint that requires a token; skip otherwise (the compose example needs none; embeddings support no token). The commands keep an existing token. Write the token into the file before you set the key, and before any `cli` check.

```bash
dir="${XDG_CONFIG_HOME:-$HOME/.config}/aidevassist"          # decision endpoint
mkdir -p "$dir" && (umask 077; touch "$dir/decide.token") && chmod 600 "$dir/decide.token"
# now write the token into that file with an editor, then:
aidevassist config set decide.token_file "$dir/decide.token"
```

```bash
dir="${XDG_CONFIG_HOME:-$HOME/.config}/aidevassist"          # chat endpoint
mkdir -p "$dir" && (umask 077; touch "$dir/llm.token") && chmod 600 "$dir/llm.token"
# now write the token into that file with an editor, then:
aidevassist config set llm.token_file "$dir/llm.token"
```

Apply the changes, **Not verified**:

```bash
systemctl --user reload aidevassist.service
```

```bash
aidevassist config check   # prints nothing and exits 0 when nothing is missing or invalid
aidevassist doctor         # daemon, binaries and the decide.egress state
```

`doctor` does not verify the endpoints and sends no decision request. The curl and `cli` checks remain the proof. Logs and a daemon that does not start are covered in [daemon.md](daemon.md#start-and-stop) and [daemon.md](daemon.md#configuration). Run one `cli` check per endpoint inside a git repository:

```bash
echo '{"question":"Is the text about the sky?","text":"The sky is blue."}' | aidevassist cli gate
echo '{"task":"find where the configuration is loaded"}' | aidevassist cli explore
echo '{"instructions":"say what this file is for","files":["README.md"]}' | aidevassist cli summarize
```

- `gate`: an answer with `verdict`, `p` and `model`; an error `upstream` names what failed.
- `explore` (needs `explore.plan.mode = local`): the answer's `plan` has mode `local`; `upstream` means the embedding endpoint failed.
- `summarize` (needs `loop.backend = external`; it sends the file, which git must track, to `llm.url`): success is `backend` `external`, no `route` field, no `fallback` field, `judge.verdict` `accept` and a `path` (the file that holds the answer).
  - `route: claude` means the call returned no answer and Claude is to do the work. With `check`, the egress check of that name blocked (`reason` says why); `reason: no_model` means `llm.models` is empty. Without a `fallback` field, nothing was sent in either case.
  - `fallback` says why the external answer was not used: `llm_failed` the chat endpoint, `judge_failed` the decision backend, `judge_rejected` a weak answer. The child of `loop.fallback` (`claude -p` by default) then answers (it costs quota), unless the output also has `route: claude`: the egress check of a remote `decide.url` blocked the judge (no child is started), or the child failed too.

## Security

- Bind endpoints to 127.0.0.1. The example has no authentication: every local user and process can call it. A project file cannot set any endpoint or token key (all are `strict`).
- Tokens only in files: `decide.token_file`, `llm.token_file`, absolute path, mode 600 (the daemon refuses group or other access, and an empty file), read on every request. No token goes into a configuration value or onto a command line ([Token files](#token-files)).
- `decide.egress`: `auto` (default) scans requests for secrets and audits them unless the host of `decide.url` is `localhost`, in 127.0.0.0/8 or `::1`; set `on` when a local service forwards requests to another machine; `off` never checks. No effect with `claude_p` and `opencode_run`; an opencode child is always scanned. See [decision requests](daemon.md#decision-requests).
- `llm.url` is treated as external whatever its address: it receives file contents and passes the egress checks ([egress](daemon.md#generative-loops-and-egress)).
- `embed.url` passes no egress check and leaves no audit line: it receives the task text and, per source file, path, first comment sentence and declared names. Keep it on loopback; a redirect is not followed.
- Files listed in `data_classes.c3` reach no endpoint. Files in `data_classes.c2` reach no remote `decide.url` or `embed.url` except a path in a planner row, and no `llm.url`; a lens name taken from such a file can still reach a remote `decide.url`. See [data classes](daemon.md#data-classes).
