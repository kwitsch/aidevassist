# Design: secret scan in the process

Step 1 of `docs/external-programs.md`, from the accepted specification `docs/specs/secret-scan.md` ("the spec" below). Library: `github.com/betterleaks/betterleaks/v2` v2.0.3. Go paths without a prefix are relative to `services/aidevassist/`; "library file" means a file of the Betterleaks module.

## Goal

- `Gate.Check`, `Gate.CheckText` and `Gate.Scan` look for secrets with a Go library instead of a `gitleaks` process. What is scanned, when, and what a finding does stay the same.
- `gitleaks` leaves the configuration, the installer, the pins, `doctor`, CI, the tests and the documentation.
- Every rule id of gitleaks 8.30.1 is covered, and no id needs a second value or a word elsewhere in the text that gitleaks 8.30.1 does not need. Encoded secrets are still found. The stricter rules stay on, passwords in URLs included (confirmed by the owner).

## Non-goals

- Steps 2 to 5 of `docs/external-programs.md`.
- A migration path or an alias for `egress.gitleaks` and `explore.bin.gitleaks`.
- Switching rules off, a rule list in the configuration, or naming the rule in a block reason.
- Closing the six accepted differences between rules that both tools have under the same id (see [Risks](#risks)).
- Rewriting history: `docs/build/**` and `development/explore-training/results/**` keep their mentions of gitleaks.

## Where the library or the code contradicts the spec

| #   | Spec                                                                                                | Found                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                             | Consequence                                                                                                                                                                                                                                                                     |
| --- | --------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| 1   | Behavior 4: use `Scanner.Scan`; behavior 6: a panic in the library blocks                           | `Scan` runs the source and the detection in goroutines of the library (library file `scan/scanner.go`, `run`). A panic there cannot be recovered by us: it ends the daemon and every call in flight                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                               | Use `Scanner.ScanSpans` (library file `scan/spans.go`). It runs the same detection in the goroutine of the caller, takes a context, returns its errors and `ctx.Err()`, and releases its worker slot with `defer`. A panic can be recovered there. `ScanString` stays forbidden |
| 2   | Behavior 5: an own source type yields one fragment                                                  | `ScanSpans` takes one `sources.Fragment` directly                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                 | No source type in the production code. "A source that fails" becomes "a scanner that returns an error" in the tests                                                                                                                                                             |
| 3   | not mentioned                                                                                       | gitleaks 8.30.1 decodes recursively up to depth 5 by default (`cmd/root.go`; its README still says 0), and the daemon runs it with that default. `scan.New` defaults to 0                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                         | `scan.WithMaxDecodeDepth(5)`. Without it an encoded token (base64, hex, percent, unicode escapes) that blocks today would pass                                                                                                                                                  |
| 4   | Rules: `cloudflare-api-key`, `datadog-access-token` and `etsy-access-token` seem to have successors | None covers its rule. `etsy-open-api-key` needs 24 characters, a colon and 10 to 64 more, the gitleaks rule 24 characters alone. `cloudflare-api-key.1` drops an entropy below 3.5 and a token ratio of 2.5 or more, `datadog-application-key` an entropy below 3.5; gitleaks drops an entropy of 2 or less, or nothing                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                           | All three gitleaks rules are added, as the spec asks when a successor is not confirmed: nine missing rules instead of six                                                                                                                                                       |
| 5   | Behavior 6: a cancelled context and the limit block                                                 | The library looks at the context only between two rules                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                           | The gate waits for the scan in a `select` with the context, so a slow rule does not hold the caller                                                                                                                                                                             |
| 6   | Behavior 7: `depguard` forbids `analyze`, `pipeline` and everything below `sources/`                | `depguard` can allow exact packages                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                               | Stricter: only `config`, `scan` and `sources` are importable, and only in `internal/egress`. It covers our imports; `scan` itself imports further packages of the library                                                                                                       |
| 7   | Configuration: "the release text says so"                                                           | `.github/workflows/binary-release.yml` generates the notes from the titles of the pull requests                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                   | The title of the pull request names the renamed key, its description explains the reset to the default                                                                                                                                                                          |
| 8   | Rules: an id that exists in the library is covered                                                  | Thirteen ids exist, but cover less. Ten no longer report alone: `alibaba-access-key-id` has `skipReport`. `algolia-api-key`, `alibaba-secret-key`, `artifactory-api-key`, `artifactory-reference-token`, `azure-ad-client-secret`, `clickhouse-cloud-api-secret-key` and `planetscale-api-token` need a second value nearby (a component that is not optional). `twilio-api-key` and `vault-service-token` have a keyword that is no part of the match: a key `SK...` counts only when `twilio` stands in the text, a token `s....` only with `vault` or `hvs.`. Three report alone, but lack formats of gitleaks: `atlassian-api-token` 24 characters next to `atlassian`, `confluence` or `jira`; `flyio-access-token` the tokens `fo1_`, `fm1a_`, `fm1r_` and `fm2_` without `FlyV1` in front; `sourcegraph-access-token` 40 hexadecimal digits without `sgp_` | The thirteen gitleaks rules are added too: twenty-two own rules                                                                                                                                                                                                                 |
| 9   | Behavior 1: one scanner per daemon                                                                  | The library compiles expressions in a `sync.Once` (library file `regexp/regexp.go`). If that panics, the expression is empty from then on, without an error: the rule finds nothing any more                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                      | After a recovered panic the scanner is off for the rest of the process and every scan fails                                                                                                                                                                                     |

`docs/specs/secret-scan.md` is corrected in these places in the same pull request.

## Approach

### Components

| File                                                              | Content                                                                                                                                                                                                    |
| ----------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `internal/egress/scanner.go` (new)                                | `ScanFunc`, `SecretScanner` (builds the library scanner), `stopAfterPanic`, `OneAtATime`                                                                                                                   |
| `internal/egress/rules.go` (new)                                  | the twenty-two rules taken from gitleaks 8.30.1                                                                                                                                                            |
| `internal/egress/secrets.go` (new)                                | `(*Gate).scanSecrets`: joins the input, sets the limit, waits for the scan, makes the `*Blocked`                                                                                                           |
| `internal/egress/text.go`                                         | keeps `WithCaller`, `caller`, `callerKey` and `CheckText`; the queue goes (`scanQueue`, `scanJob`, `scanShared`, `runScans`, `runScan`, `runContext`, `scanEach`, `sharedFiles`, `next` and the constants) |
| `internal/egress/scan.go`                                         | `ErrSecret`, `Scan` without `checkMarker`                                                                                                                                                                  |
| `internal/egress/check.go`                                        | `checks` calls only `scanSecrets` when `ScanSecrets` is set                                                                                                                                                |
| `internal/egress/egress.go`                                       | `Gate.Gitleaks` becomes `Gate.Scanner`; the field `scans` goes                                                                                                                                             |
| `internal/egress/gitleaks.go`, `gitleaks_test.go`, `live_test.go` | removed                                                                                                                                                                                                    |

### Interfaces

```go
// ScanFunc looks for secrets in text. An error is a failed scan.
type ScanFunc func(ctx context.Context, text string) (found bool, err error)

// SecretScanner returns the scanner of this process. It is built once; the rules come from the
// binary only. After a panic every further call fails until the process ends.
func SecretScanner() (ScanFunc, error)

// OneAtATime lets one call of scan run at a time. The next one may start when the call has really
// ended, not when its caller gave up. Nil stays nil.
func OneAtATime(scan ScanFunc) ScanFunc

type Gate struct {
	// Scanner looks for secrets. Nil fails every scan.
	Scanner ScanFunc
	// ScanSecrets is egress.scan_secrets.
	ScanSecrets bool
	// the other fields are unchanged, Gitleaks and scans are gone
}
```

`Check`, `CheckText`, `Scan`, `ErrSecret`, `Blocked`, the audit entry and `record.ScanFunc` keep their signatures and formats.

### Building the scanner

`SecretScanner` memoizes with `sync.OnceValues`:

1. `config.Default()`, then the own rules are appended to `Rules`. `scan.New` validates the whole list, duplicate ids included.
2. `scan.New` with `scan.WithAllowSignatures()` (no marker suppresses a finding), `scan.WithMaxDecodeDepth(5)` and `scan.WithWorkers(max(2, runtime.GOMAXPROCS(0)))`.
3. No `scan.WithLogger`: a filter error that the library logs can quote the candidate. No `scan.WithPrecompile`: the rule expressions compile at first use, so a daemon that never scans does not pay for them; the filters always compile in `scan.New`. No minimum confidence.
4. `scan.WithMaxSpanMatches` stays unset, so the number of matches is unlimited. The 30 s bound the work. A limit would fail closed (`ErrSpanMatchLimit`), so it would add no safety and only block texts with many harmless candidates.

`scan.New` checks the rules in goroutines of the library. A panic there would end the process, but its input is constant, so the test that builds the scanner covers it.

The returned function calls `ScanSpans(ctx, sources.Fragment{Raw: text})` and reports `len(spans) > 0`. The fragment has no attributes: without a path no rule and no filter behaves differently because of a file name.

`ScanSpans` and `Scan` give the same verdict: a value that `ScanSpans` leaves out is covered by one it reports. The difference is a filter that fails: `Scan` keeps the finding, `ScanSpans` returns an error without the value. Both block. A test compares the two for every rule sample.

### After a panic

`stopAfterPanic(scan ScanFunc) ScanFunc` wraps the library call inside `SecretScanner`, so its state is shared by every gate, every configuration and the records:

1. If the state is "off", it returns an error at once.
2. It calls the scan and recovers a panic: the state becomes "off", the panic becomes an error. One log line names the type of the panic value, never the value, and says that the scanner stays off until the daemon restarts.
3. A clean result counts only if the state is still "on" after the scan. This catches a scan that ran next to the one with the panic.

It recovers with a restart of the daemon: `systemctl --user restart aidevassist.service`, or by itself with the next start after an idle exit. The daemon does not end itself, because calls that need no scan go on working. `docs/daemon.md` describes this.

A scan could still end clean in the instant between the panic in another one and the change of the state. For the compiling of expressions this cannot happen in practice: they are constant, and a test compiles all of them.

### One scan

`scanSecrets(ctx, text, files) *Blocked`:

1. A nil `Scanner` is a failure.
2. The input is the text and the content of every file, joined with a newline as today. Without files it is the text itself, without a copy.
3. The context gets the limit of 30 s. It covers the wait for a worker slot.
4. The scanner runs in a goroutine of the gate, which sends the result into a channel with room for one. The gate waits for the result or for the context. An abandoned scan has the same context and ends when its current rule is done.
5. A finding gives `the payload holds a secret`, everything else that is not a clean result gives `the secret scan failed`, both with `Check` `secrets`.

### Parallel scans

Today `scanQueue` lets one run at a time start and joins small texts, because a process costs about a second; `maxWindowScans` bounds the windows. Both reasons are gone. The bound is now the worker limit of the one scanner: each scan takes one slot for its whole time, over all gates, all tools and the records. The number is `GOMAXPROCS`, because a scan only computes, and at least 2. Records take at most one slot (see below), so at least one is always left for payloads and decisions. A text that waits longer than its context allows is blocked. No text shares a run, so no text gets the verdict of another one.

### Records

`recordScan` in `internal/daemon/record.go` takes the scanner of the daemon and still ignores `egress.scan_secrets`. The size bound stays where it is: `scanText` in `internal/record/scan.go` allows four times the captured bytes plus 1 MiB, with `MaxCaptured` = 16 MiB that is at most 65 MiB in one fragment. The largest ones do not finish in 30 s and are withheld as `scan_failed`.

Such an abandoned scan still holds its worker slot: with 65 MB it ended only after 51 s. The writer in `internal/record/writer.go` scans one record after the other, but goes on after 30 s, so several abandoned scans could overlap and take every slot; on a slower machine more of them. Payloads and decisions would then be blocked without a reason of their own.

The remedy is one record scan at a time, counted until it has really ended: `New` builds the scan of the records once as `recordScan(egress.OneAtATime(scanner))`, and a reload keeps it. The next record waits for the place within its own 30 s and is withheld when they are over. This holds on every machine, whatever a scan takes there. A size bound for records would have to be guessed for the slowest machine, and it would withhold records that a faster one can scan.

Payloads and decisions need no such rule: they hold at most about 1 MiB, which takes less than a second.

### Measurements

Taken with a throwaway program over `ScanSpans` with decode depth 5 on a machine with four cores.

| What                                        | Result                                                           |
| ------------------------------------------- | ---------------------------------------------------------------- |
| building the scanner                        | 0.11 s                                                           |
| first scan of 3 KB, later ones              | 39 ms, about 1 ms                                                |
| 1 MB                                        | 0.73 s                                                           |
| 8 MB                                        | 12 s                                                             |
| 65 MB                                       | an error after 30 s; the abandoned scan held its slot until 51 s |
| 1 MB with a limit of 100 ms                 | `context deadline exceeded`                                      |
| a token next to a marker; a token in base64 | both found                                                       |
| linked packages                             | no go-git, archives, go-re2 or wazero                            |

### Daemon

- `Daemon` gets a field for the scanner and one for the scan of the records. `New` builds both once; `newLoadedConfig`, `newLoop` and `newAdvisor` get the scanner as an argument, and `configureRecorder` passes the record scan on, so a reload keeps both.
- If building fails, `New` logs the reason and goes on with a nil scanner: the daemon starts, and every check that needs a scan blocks.
- `Options` gets the unexported field `newScanner func() (egress.ScanFunc, error)`; nil means `egress.SecretScanner`. Only tests in `internal/daemon` can set it.

### Doctor

`gitleaks` leaves the list `binaries`. A new check `secret scan` calls `egress.SecretScanner()`: `ok` with `built in, the rules load`, or `fail` with the reason. It is a function that takes the constructor, so that a test can make it fail. It says nothing about a running daemon whose scanner is off after a panic; the log of the daemon does. The text of `checkDecideEgress` says `scanned for secrets and audited`.

### Configuration

In `internal/config/schema.go`, `explore.bin.gitleaks` is removed and `egress.gitleaks` becomes `egress.scan_secrets` (`Strict`, bool, default `true`).

### Own rules

`config.Rule` values in Go with the expressions, descriptions and keywords (lower case) of gitleaks 8.30.1; the file names the source and its MIT licence. `config.Rule` has no entropy field, so the entropy becomes `entropy(finding["secret"]) <= N` in `FilterExpr`, with `<=` as in gitleaks. No provider expression is taken over or written.

Every own rule has the id `gitleaks-<id of gitleaks>`. `scan.New` refuses duplicate ids, and thirteen of the ids exist in the library; the prefix for all of them also keeps a later library version from colliding.

| Id of gitleaks                                                                                           | Why                         | Filter                                  |
| -------------------------------------------------------------------------------------------------------- | --------------------------- | --------------------------------------- |
| `adobe-client-id`, `cloudflare-api-key`, `flutterwave-public-key`                                        | missing                     | entropy <= 2                            |
| `etsy-access-token`                                                                                      | missing                     | entropy <= 3                            |
| `bittrex-secret-key`, `datadog-access-token`, `jfrog-api-key`, `jfrog-identity-token`, `lob-pub-api-key` | missing                     | none                                    |
| `alibaba-access-key-id`                                                                                  | `skipReport` in the library | entropy <= 2                            |
| `algolia-api-key`                                                                                        | needs a second value        | none                                    |
| `alibaba-secret-key`                                                                                     | needs a second value        | entropy <= 2                            |
| `artifactory-api-key`, `artifactory-reference-token`                                                     | needs a second value        | entropy <= 4.5                          |
| `azure-ad-client-secret`, `clickhouse-cloud-api-secret-key`, `planetscale-api-token`                     | needs a second value        | entropy <= 3                            |
| `twilio-api-key`                                                                                         | needs a word elsewhere      | entropy <= 3                            |
| `vault-service-token`                                                                                    | needs a word elsewhere      | entropy <= 3.5, and the allowlist below |
| `atlassian-api-token`                                                                                    | lacks a format              | entropy <= 3.5                          |
| `flyio-access-token`                                                                                     | lacks formats               | entropy <= 4                            |
| `sourcegraph-access-token`                                                                               | lacks a format              | entropy <= 3                            |

The list comes from comparing the two rule files (`skipReport`, components that are not optional, keywords, and some expressions); the measurement under [Risks](#risks) checks it with samples. The rules of the library stay next to the own ones.

**Allowlists.** Of the twenty-two rules only `vault-service-token` has an allowlist of its own in gitleaks: the expression `s\.[A-Za-z]{24}`, a token of letters only. It becomes `matchesAny(finding["secret"], ...)` in the filter, as the library does it in its own rule. The global allowlist of gitleaks is not taken over: the global filter of the library has the same purpose and applies to own rules too.

**Paths.** Rules that need a file path, such as `kubernetes-secret-yaml`, never match here, because the fragment has no path; that is the same today, where gitleaks reads its standard input.

### Installer, pins, CI

- `install/install.sh`: the three `PIN_GITLEAKS_*` lines and the rows and cases in `TOOLS`, `CONFIG_TOOL_KEYS`, `CONFIG_PATH_KEYS`, `pin_version` and `tool_source` go.
- gitleaks was the only tool of the level `optional`. The level goes with it: its branches in `check_tools` and `fetch_tools` and the function `tool_level`. A failed download, archive or refused plan of a remaining tool ends the run, as it does today for them.
- `--uninstall --purge` needs no change: `logged_paths` reads every line of `installed-tools.tsv`, whatever `TOOLS` holds. An upgrade leaves the old copy and its log line in place and says nothing about it.
- An old configuration with one of the two keys is found by `config check`; `configure_repair` removes them after a question or with `--yes`, and exits 3 without a terminal. No change needed.
- `.github/scripts/pin-update.sh` (case and usage), `pin-pr.sh` (usage), `.github/workflows/pin-update.yml` (matrix), `.github/scripts/install-e2e.sh` (expected rows and files), `development/scripts/test/pin-update.test.ts` and `development/scripts/test/support/curl.sh`.
- `.github/workflows/dependabot-automerge.yml` merges every update that is not a major one by itself. Its merge step gets the further condition `!contains(steps.meta.outputs.dependency-names, 'github.com/betterleaks/betterleaks')`, with a comment that gives the reason. `.github/dependabot.yml` stays: Dependabot still opens the pull request. `.github/AGENTS.md` gets a line next to the one on pin pull requests.
- Searched without a match: `plugins/` (so no version bump of the plugin), `.github/workflows/pr.yml`, `.github/workflows/pins.yml`, `units/`.

### Import rules

In `.golangci.yml`, `depguard`:

- outside `internal/egress`: the prefix `github.com/betterleaks/betterleaks` is denied;
- in `internal/egress`, mode `lax`: the same prefix is denied and `config$`, `scan$` and `sources$` of `v2` are allowed. An exact entry wins over a shorter prefix.

### Test values in this repository

The URLs with a password in `internal/config/config_test.go`, `internal/configui/edit_test.go` and `internal/flow/ci_test.go` are put together at run time, in the way of `liveToken`. Addresses on `example.com` are ignored by the rule and stay.

### Documentation

- `docs/daemon.md`: the example messages, `decide.egress` (no more shared runs and extra time), step 7 of the egress checks, the audit paragraph, "Decision requests", "Content protection and its limits".
- `docs/explore.md` (binaries, sample configuration, keys of other sections), `docs/explore-training.md`, `docs/local-stack.md`, `docs/llm-endpoints.md` (new measured times), `docs/advise.md` (the stated gap of the scan is tried again and the sentence says what the new scan does).
- `docs/specs/secret-scan.md`: status implemented, corrected as listed above, measured numbers.
- `docs/external-programs.md`: step 1 done, `gitleaks` no longer among the started programs, decision 2 confirmed. Decision 1 stays open.
- `docs/handover.md`: row 1 done; the row "Confirm two decisions" keeps only the graph; the notes on the local `gitleaks` binary, `AIDEVASSIST_LIVE_GITLEAKS`, the stub in the live-test recipe, the flaky queue test and the pipe size are removed or corrected. The standing decision on pull requests names a second exception next to the pins: Dependabot updates of Betterleaks are not merged automatically; a person looks at the changed rules, above all for rules that newly need a second value or a word elsewhere.

## Rejected alternatives

| Alternative                                                  | Reason                                                                                                                                  |
| ------------------------------------------------------------ | --------------------------------------------------------------------------------------------------------------------------------------- |
| `Scanner.Scan` with an own source, as the spec has it        | a panic ends the daemon, and nothing of ours can stop that                                                                              |
| A child process of our own binary for the scan               | it would contain a panic too, but brings back the process per scan                                                                      |
| gitleaks v8 as a library                                     | the owner decided for Betterleaks                                                                                                       |
| Own rules as embedded TOML with `extend.useDefault`          | `ParseTOML` validates the list, and `scan.New` does it again: all expressions are parsed twice at every start                           |
| An interface instead of `ScanFunc`                           | one method and one real implementation; `record.ScanFunc` is a function type too                                                        |
| A scanner per gate or per configuration                      | four gates exist per configuration and are rebuilt at a reload; the scanner is immutable and safe for concurrent use                    |
| Keeping the queue or an own semaphore for all scans          | the scanner already limits its workers; only the records need a rule of their own                                                       |
| A size bound for records, or a second scanner for them       | the bound depends on the speed of the machine; a second scanner doubles the time and memory of building it                              |
| Building a new scanner after a panic                         | the same input can cause the same panic again, and other shared state of the library (tokenizer, word list, caches) would stay as it is |
| `doctor` asks the daemon through a new field of `api.Status` | the rules are part of the binary, so the CLI gets the same result; `health` already shows the build of the daemon                       |
| Keeping the installer level `optional`                       | no tool uses it, so no test could cover it                                                                                              |

## Error handling

| Case                                                | Result                                                                                                                                                                         |
| --------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| building the scanner fails                          | one log line at the start, every scan fails, `doctor` shows the reason                                                                                                         |
| the library returns an error                        | `the secret scan failed`, the error is logged; it names a rule at most, never a value                                                                                          |
| panic during a scan                                 | `the secret scan failed`, for this and every later scan until the daemon restarts; the log holds the type of the panic value, not the value, as in `internal/record/writer.go` |
| context cancelled, `decide.timeout_ms` or 30 s over | `the secret scan failed`; also while waiting for a slot                                                                                                                        |
| a finding                                           | `the payload holds a secret`; not logged, no rule named                                                                                                                        |
| fatal error of the Go runtime (memory, stack)       | the daemon ends before anything is sent; systemd starts it again with the next connection                                                                                      |

`ErrSecret` for records and the 502 of the delegate tools follow from the same two reasons. No configuration turns a failure into a pass.

## Tests

Tests come first. The first commit adds the library, `SecretScanner` and its tests while the gitleaks code is still there; the switch and the removal follow.

- **Real scanner, `internal/egress`:** token alone, in a sentence and in base64; markers `gitleaks:allow` and `betterleaks:allow` in several spellings next to a token (blocked) and alone (clean); the binary signatures of `TestLiveGitleaksBinaryPrefixes`; a key behind 64 KiB with and without a blank line; a token and a key across each former window end; a key of 12,000 bytes; a header without a footer (clean); 1 MiB with a token at the end and without one.
- **Rules:** one sample per own rule, without its second value or its word, against a scanner that has only this rule, so that `generic-api-key` cannot answer for it, and against the full scanner. For the three presumed successors a sample that the gitleaks rule accepts and the successor alone misses (24 characters without a colon; 40 characters with an entropy of about 3); it records why the rule was added. For the three rules that lack formats one sample per format, which the own rule finds and the library rule alone misses: 24 characters next to each of `atlassian`, `confluence` and `jira`; `fo1_`, `fm1a_`, `fm1r_` and `fm2_` without `FlyV1`; 40 hexadecimal digits in a text with `sourcegraph`. A Vault token of letters only is clean. `Scan` with a small source in the test and `ScanSpans` agree on every sample. All expressions compile (`scan.WithPrecompile`).
- **Ids:** a list of the 222 ids of gitleaks 8.30.1 in `testdata`. Each has an own rule `gitleaks-<id>` or a rule of the library without `SkipReport` and without a component that is not optional. This also guards updates by Dependabot. It does not see a keyword that is no part of the match, a narrower expression or a stricter filter; the samples cover the five known cases of the first two kinds.
- **Isolation:** `.gitleaks.toml`, `.betterleaks.toml`, `.gitleaksignore` and `.betterleaksignore` in the working directory and the variables `GITLEAKS_CONFIG` and `BETTERLEAKS_CONFIG` change nothing.
- **After a panic:** a fake that panics once, wrapped by `stopAfterPanic`, in two gates: the first call is blocked, then a clean text is blocked in both, in `CheckText` and in `Scan`, without a further call of the fake. A scan that runs while another one panics does not end clean.
- **One record at a time:** a fake that ignores its context: the second call of `OneAtATime` waits, fails with its own context, and works again when the first has ended; a call past `OneAtATime` is not held.
- **Gate with a fake `ScanFunc`:** error, nil scanner, cancelled context, expired limit, a scanner that ignores its context; the deadline it gets is at most 30 s away; the joined input; `ScanSecrets = false` never calls it; one audit line each.
- **Leaks:** a blocked call with a token: reason, log and audit do not hold it. The same for a panic whose value is the token.
- **Eight texts at once**, one with a token: each gets its own result, under `-race`.
- **Repository:** no Go file of the module has a finding; left out with `-short`.
- **Daemon:** `decideScanner`, `slowDaemon`, `newLoopEnv` and the test of a missing scanner in `internal/daemon` use a fake through `Options.newScanner` that finds `AKIA_FAKE_SECRET`, counts its runs, fails on demand or waits. `start` keeps its signature and gets a sibling that takes the scanner. A constructor that fails: the daemon starts and blocks. One test without a fake sends a generated token to `gate`.
- **Loop:** the fixture in `internal/loop/loop_test.go` sets `Gate.Scanner` to a fake; the case of a marker alone goes.
- **Configuration, `doctor`:** the renamed key in `config_test.go`, `config_edit_test.go`, `edit_test.go`, `model_test.go`; the search test uses another term with two matches. `doctor` shows the new check, also when it fails.
- **Installer (`bats`):** the tests of the optional level go or use `rg`; 9 pins instead of 12; an upgrade with both old keys and `--yes` removes them; `--uninstall --purge` removes a logged `gitleaks`; one that is not logged stays.
- **Live test:** as in the spec, plus a base64 token, and the installer over an installation of the previous release with `gitleaks` in its log and both keys in its configuration.

## Acceptance criteria

1. In `services/aidevassist`: `go vet ./...`, `go test -race ./...` and `golangci-lint run` pass; `shellcheck install/install.sh`, `bats install/test`, `pnpm lint` and `pnpm -r test` pass.
2. `git grep -niE 'PIN_GITLEAKS|explore\.bin\.gitleaks|egress\.gitleaks|AIDEVASSIST_LIVE_GITLEAKS'` has matches only in `docs/specs/secret-scan.md`, `docs/external-programs.md`, `docs/build/**` and the upgrade test in `install/test/install.bats`. `git grep -il gitleaks -- install/install.sh .github development/scripts units plugins` has none.
3. `aidevassist config set egress.gitleaks true` and `aidevassist config set explore.bin.gitleaks x` fail with `unknown key`; `egress.scan_secrets` is listed with the default `true`.
4. `go list -deps ./cmd/aidevassist` has no package with `go-git`, `mholt/archives`, `go-re2` or `wazero`, and of Betterleaks neither `analyze` nor `pipeline`.
5. `go list -f '{{.ImportPath}} {{.Imports}} {{.TestImports}} {{.XTestImports}}' ./...` shows imports of Betterleaks only for `internal/egress`, and there only `config`, `scan` and `sources`. The `depguard` rules are tried once with a wrong import on each side; the pull request says so.
6. The binary built like a release is at most 12 MB larger than the one of `main`; both sizes are in the pull request.
7. A daemon without `gitleaks` in its `PATH` passes the live test.
8. The pull request states the measured times again for the final rule list, the memory of the daemon after a scan, and the findings before and after in the files of the 40 training cases.
9. The merge step of `.github/workflows/dependabot-automerge.yml` names `github.com/betterleaks/betterleaks` in its condition; `.github/dependabot.yml` has no `ignore` for it.

## Risks

- **False positives.** The library has 506 rules, among them `generic-password`. A rule that blocks ordinary code is reported to the owner, not switched off.
- **Same id, other rule.** Measured with the sample generator of gitleaks 8.30.1: 19,104 samples of 215 rules in assignments and 1,690 bare tokens of 115 rules in a sentence, all found by gitleaks itself, were scanned with the default rules of the library at decode depth 5, without the own rules. The library misses samples of 21 rules:
  - Fifteen of them are among the twenty-two own rules. Missed in assignments: `adobe-client-id`, `algolia-api-key`, `azure-ad-client-secret`, `flutterwave-public-key`, `flyio-access-token`, `jfrog-identity-token`, `lob-pub-api-key`, `sourcegraph-access-token`. Missed as bare tokens: `alibaba-access-key-id`, `artifactory-api-key`, `artifactory-reference-token`, `azure-ad-client-secret`, `clickhouse-cloud-api-secret-key`, `flutterwave-public-key`, `flyio-access-token`, `planetscale-api-token`, `twilio-api-key`, `vault-service-token`. The other seven own rules come from the comparison of the rule files.
  - Six are accepted differences, because no real secret is known to be lost: `asana-client-id` (an id with a low entropy), `discord-client-secret` (samples of digits only, entropy below 3.5), `dropbox-api-token` (2 of 78 samples, entropy below 3), `jwt` (samples whose header does not start with `eyJ`), `harness-api-key` (the middle part must be hexadecimal) and `grafana-cloud-api-token` (shorter than 40 characters).
  - Not covered: seven rules of gitleaks without such samples, and formats that the generator does not produce.
- **Commit hashes next to `sourcegraph`.** The own rule reports any 40 hexadecimal digits in a text that holds this word, a commit hash too. This is the behavior of today.
- **Library updates.** A new version can narrow a rule or block more. The tests hold the known ids and samples, and a person merges the update.
- **A panic** switches off everything that needs a scan until a restart. This is the price for never passing a text with a scanner in an unknown state.
- **First scan.** It compiles the expressions it needs and loads the tokenizer within the time of its caller, and `decide.timeout_ms` may be as low as 100 ms. It took 39 ms on a fast machine; on a slow one such a call may be blocked, not let through.
- **Size and memory.** The library brings an expression language, a tokenizer with about 100,000 entries that is loaded with the first candidate that needs it, and its rules. Criterion 6 is a stop: look for what is linked without need before merging.
- **Test time.** Under `-race` the large inputs and the check of the module are slow. One scanner per process keeps `daemon.New` cheap in tests.
- **Dependencies.** `go mod tidy` raises `golang.org/x/sync` and `golang.org/x/sys` to what the library requires.
- **An abandoned scan** keeps its worker slot until its current rule has ended. For a very large record that takes tens of seconds, on one slot; the records behind it wait or are withheld.

## Decisions

1. `ScanSpans` instead of `Scan`, because only there a panic can block (deviations 1 and 2).
2. Decode depth 5, the value that runs today.
3. Twenty-two gitleaks rules are added under ids with the prefix `gitleaks-`: nine that are missing (deviation 4), ten that no longer report alone in the library and three that lack formats there (deviation 8). A secret that blocks today must not pass where a known gap can be closed with a rule; six measured differences are accepted, because no real secret is known to be lost.
4. One scanner per process, built at the start of the daemon, rule expressions compiled at first use.
5. Worker limit `max(2, GOMAXPROCS)`; no queue.
6. One record scan at a time, counted until it has really ended; no additional size limit. What does not finish in 30 s is withheld.
7. `doctor` builds the scanner itself.
8. The installer level `optional` is removed.
9. A marker alone no longer blocks (from the spec).
10. The reasons are `the payload holds a secret` and `the secret scan failed`; the separate reason for a scan that did not finish in time goes (from the spec).
11. The pull request changes no file of a plugin.
12. Dependabot goes on proposing updates of Betterleaks, but `.github/workflows/dependabot-automerge.yml` no longer merges them by itself. A person reviews and merges them, like the pins of the tools until now.
13. After a panic the scanner stays off until the daemon restarts (deviation 9).
14. No limit on the number of matches; the 30 s bound a scan.

## Open questions

None. The spec, the owner's confirmation and the code answer everything that changes the design. The two open points of the spec, size and false positives, are measurements with a rule for what follows (criteria 6 and 8).
