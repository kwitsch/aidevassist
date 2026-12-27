# Spec: secret scan in the process

Built from the accepted design (`design.md` next to this file). It implements step 1 of `docs/external-programs.md`. Go paths without a prefix are relative to `services/aidevassist/`. "The library" is Betterleaks v2; "gitleaks" is gitleaks 8.30.1, the source of the rules that are taken over.

## Global constraints

- Module: `github.com/betterleaks/betterleaks/v2` at exactly `v2.0.3`.
- Packages of the library that this repository imports: only `config`, `scan` and `sources`, and only in `internal/egress`, tests included.
- Library calls that are not used: `config.LoadFile`, `Scanner.Scan` outside tests, `Scanner.ScanString` anywhere.
- Decode depth: `5`.
- Worker limit: `max(2, runtime.GOMAXPROCS(0))`.
- Limit of one scan, waiting included: `30 * time.Second`.
- Record scans at the same time: `1`, counted until the scan has really ended.
- Reason of a finding: `the payload holds a secret`.
- Reason of every other result that is not clean: `the secret scan failed`.
- `Check` of both blocks: `secrets`.
- Configuration key: `egress.scan_secrets`, class `Strict`, bool, default `true`.
- Removed configuration keys: `egress.gitleaks`, `explore.bin.gitleaks`. No alias, no migration.
- Own rules: `22`, each with the id `gitleaks-<id of gitleaks>`.
- No reason, log line, audit line or error holds a value, a match or a fingerprint of a finding, or the value of a panic.
- No rule of the library is switched off; `generic-credential-uri` stays on.
- The binary stays static (`CGO_ENABLED=0`) and grows by at most `12 MB` against `main`.
- Tests are written before the logic they test.
- Secret-shaped test values are put together at run time; none stands literally in a file.
- All text, code and commits are in English.
- One pull request. No file below `plugins/` changes.
- Steps 2 to 5 of `docs/external-programs.md` are not touched.
- `docs/build/**` of earlier tasks and `development/explore-training/results/**` are not changed.

## 1. Interfaces of `internal/egress`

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
	// all other exported fields stay as they are; Gitleaks and scans are gone
}
```

`Gate.Check`, `Gate.CheckText`, `Gate.Scan`, `Gate.Sent`, `ErrSecret`, `Blocked`, `WithCaller`, the audit entry and `record.ScanFunc` keep their signatures and formats.

| File                                                              | Change                                                                |
| ----------------------------------------------------------------- | --------------------------------------------------------------------- |
| `internal/egress/scanner.go`                                      | new: `ScanFunc`, `SecretScanner`, `stopAfterPanic`, `OneAtATime`      |
| `internal/egress/rules.go`                                        | new: the 22 own rules                                                 |
| `internal/egress/secrets.go`                                      | new: `(*Gate).scanSecrets`                                            |
| `internal/egress/text.go`                                         | only `WithCaller`, `caller`, `callerKey` and `CheckText` stay         |
| `internal/egress/scan.go`                                         | `Scan` no longer calls `checkMarker`                                  |
| `internal/egress/check.go`                                        | `checks` calls only `scanSecrets`, and only when `ScanSecrets` is set |
| `internal/egress/egress.go`                                       | the fields `Gitleaks` and `scans` are replaced as shown above         |
| `internal/egress/gitleaks.go`, `gitleaks_test.go`, `live_test.go` | removed                                                               |

## 2. The scanner

1. `SecretScanner` builds the scanner at its first call and returns the same result from then on (`sync.OnceValues`).
2. The rules are those of `config.Default()` with the own rules appended.
3. `scan.New` gets exactly these options: `scan.WithAllowSignatures()` without arguments, `scan.WithMaxDecodeDepth(5)` and `scan.WithWorkers(max(2, runtime.GOMAXPROCS(0)))`. There is no logger, no precompiling, no minimum confidence, no limit on the number of matches and no ignored fingerprint.
4. If `config.Default` or `scan.New` fails, `SecretScanner` returns a nil function and the error.
5. The function calls `Scanner.ScanSpans` with one `sources.Fragment` that has only `Raw` set, to the whole text. `found` is true when at least one span comes back. An error of `ScanSpans` is returned.
6. No file of a repository, no file of the working directory and no environment variable changes the rules or the result.
7. A marker such as `gitleaks:allow` or `betterleaks:allow` neither suppresses a finding nor is one.

### After a panic

`stopAfterPanic(scan ScanFunc) ScanFunc` wraps the library call inside `SecretScanner`. One state, "on" or "off", belongs to the returned function; it starts "on" and never goes back from "off".

1. In the state "off" the function returns an error without calling `scan`.
2. A panic of `scan` is recovered. The state becomes "off" and the function returns an error.
3. When `scan` returned a clean result, but the state is "off" by then, the function returns an error.
4. The panic writes one log line. It holds the type of the panic value and says that the scanner stays off until the daemon restarts. It does not hold the value.

Because `SecretScanner` returns the same function to everyone, the state applies to all gates, all configurations and the records of the process. Only a new process brings the scanner back.

### `OneAtATime`

1. A call waits until no other call of the same returned function runs. If its context ends first, it returns the error of the context and `scan` is not called.
2. The place is free again when `scan` has returned, also when the caller no longer waits for it.

## 3. A scan of the gate

`(*Gate).scanSecrets(ctx context.Context, text string, files []File) *Blocked`:

1. With a nil `Scanner` the result is the failure block.
2. The scanned input is the text and then the data of every file in their order, joined with one newline between them. Without files it is the text.
3. The scanner gets a context derived from `ctx` with the limit of 30 s.
4. The scanner runs in a goroutine of its own. `scanSecrets` returns when the scanner has a result or when the context ends, whichever is first, also when the scanner ignores its context. The goroutine never blocks on handing over its result.
5. `found` gives the block with the reason of a finding. An error or the end of the context gives the failure block; the error is logged. A clean result gives nil.
6. A finding is not logged, and nothing names the rule.

Callers:

- `Check` scans the text and the files when `ScanSecrets` is set, at the same place in its order as today.
- `CheckText` always scans, whatever `ScanSecrets` says, and writes one audit line. Every text is scanned alone; there is no queue and no shared run.
- `Scan` always scans and writes no audit line. A finding is `ErrSecret`; a failure is an error that does not match `ErrSecret`.

## 4. Own rules

Each rule takes the expression, the description and the keywords of the rule with the same id in `config/gitleaks.toml` of gitleaks 8.30.1. Keywords are in lower case. `rules.go` names this source and its MIT licence. Validate, analyze and revoke expressions stay empty.

`config.Rule` has no entropy field. An entropy of N in gitleaks becomes the filter `entropy(finding["secret"]) <= N`.

| Id of gitleaks                    | Why                         | Entropy |
| --------------------------------- | --------------------------- | ------- |
| `adobe-client-id`                 | missing                     | 2       |
| `bittrex-secret-key`              | missing                     | none    |
| `cloudflare-api-key`              | missing                     | 2       |
| `datadog-access-token`            | missing                     | none    |
| `etsy-access-token`               | missing                     | 3       |
| `flutterwave-public-key`          | missing                     | 2       |
| `jfrog-api-key`                   | missing                     | none    |
| `jfrog-identity-token`            | missing                     | none    |
| `lob-pub-api-key`                 | missing                     | none    |
| `alibaba-access-key-id`           | `skipReport` in the library | 2       |
| `algolia-api-key`                 | needs a second value        | none    |
| `alibaba-secret-key`              | needs a second value        | 2       |
| `artifactory-api-key`             | needs a second value        | 4.5     |
| `artifactory-reference-token`     | needs a second value        | 4.5     |
| `azure-ad-client-secret`          | needs a second value        | 3       |
| `clickhouse-cloud-api-secret-key` | needs a second value        | 3       |
| `planetscale-api-token`           | needs a second value        | 3       |
| `twilio-api-key`                  | needs a word elsewhere      | 3       |
| `vault-service-token`             | needs a word elsewhere      | 3.5     |
| `atlassian-api-token`             | lacks a format              | 3.5     |
| `flyio-access-token`              | lacks formats               | 4       |
| `sourcegraph-access-token`        | lacks a format              | 3       |

- `vault-service-token` is the only one with an allowlist of its own. Its expression `s\.[A-Za-z]{24}` is added to the filter with `|| matchesAny(finding["secret"], ...)`.
- The global allowlist of gitleaks is not taken over; the global filter of the library applies to own rules too.
- The rules of the library with the same or a similar id stay.

Goal of the list: every id of gitleaks 8.30.1 is covered, and no id needs a second value or a word elsewhere in the text that gitleaks 8.30.1 does not need. The own Sourcegraph rule keeps the keyword condition of gitleaks.

## 5. Daemon

1. `New` in `internal/daemon/server.go` gets the scanner once. `newLoadedConfig`, `newLoop` and `newAdvisor` take it as an argument and set it as `Gate.Scanner` of every gate they build. A reload uses the same scanner.
2. If building fails, `New` writes one log line with the reason and goes on with a nil scanner. The daemon starts, and every check that needs a scan blocks.
3. `recordScan` in `internal/daemon/record.go` takes a `ScanFunc` instead of a path. `New` calls it once with `egress.OneAtATime(scanner)`; `configureRecorder` passes the result on at the start and at every reload. Records are scanned whatever `egress.scan_secrets` says.
4. `scanText` and its size bound in `internal/record/scan.go` do not change.
5. `Options` gets the unexported field `newScanner func() (egress.ScanFunc, error)`. Nil means `egress.SecretScanner`.
6. `ScanSecrets` of the loop gate comes from `egress.scan_secrets`.

## 6. Configuration and `doctor`

- `internal/config/schema.go`: `explore.bin.gitleaks` is removed; `egress.gitleaks` is replaced by `egress.scan_secrets`.
- `internal/doctor/doctor.go`: `gitleaks` leaves `binaries`. A new check with the name `secret scan` is `ok` with the detail `built in, the rules load` when `egress.SecretScanner()` succeeds, otherwise `fail` with its error as the detail. The function of the check takes the constructor as an argument.
- The detail of an active `decide.egress` reads `active (decide.egress = <mode>): requests to decide.url are scanned for secrets and audited`.

## 7. Installer, pins and CI

- `install/install.sh`: `PIN_GITLEAKS_VERSION`, `PIN_GITLEAKS_SHA256_AMD64` and `PIN_GITLEAKS_SHA256_ARM64` go, and gitleaks goes from `TOOLS`, `CONFIG_TOOL_KEYS`, `CONFIG_PATH_KEYS`, `pin_version` and `tool_source`.
- The level `optional` goes: its description, its branches in `check_tools` and `fetch_tools`, and the function `tool_level`. For the remaining tools a refused plan, a failed download, an archive that cannot be unpacked and unexpected content end the run with exit 2, as today.
- `--uninstall --purge` removes a `gitleaks` that stands in `installed-tools.tsv`, and leaves one that does not. An upgrade leaves the logged copy and its line in place.
- An upgrade with one of the two removed keys in the configuration removes them after a question or with `--yes`, and ends with exit 3 without a terminal and without `--yes`. The code for this exists and does not change.
- gitleaks goes from `.github/scripts/pin-update.sh`, `.github/scripts/pin-pr.sh`, `.github/scripts/install-e2e.sh`, the matrix of `.github/workflows/pin-update.yml`, `development/scripts/test/pin-update.test.ts` and `development/scripts/test/support/curl.sh`.
- `.github/workflows/dependabot-automerge.yml`: the merge step runs only if the update is not a major one and `!contains(steps.meta.outputs.dependency-names, 'github.com/betterleaks/betterleaks')`. A comment gives the reason: a person looks at the changed rules.
- `.github/dependabot.yml` does not change. `.github/AGENTS.md` gets one line about this exception next to the one on pin pull requests.

## 8. Import rules

In the `depguard` settings of `.golangci.yml`:

- For all files outside `internal/egress` the prefix `github.com/betterleaks/betterleaks` is denied.
- For the files of `internal/egress` a list with `list-mode: lax` denies the same prefix and allows exactly `github.com/betterleaks/betterleaks/v2/config$`, `github.com/betterleaks/betterleaks/v2/scan$` and `github.com/betterleaks/betterleaks/v2/sources$`.

## 9. Error handling

| Case                                                                            | Result                                                                                              |
| ------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------- |
| building the scanner fails                                                      | one log line at the start; every scan fails; `doctor` shows the reason                              |
| the library returns an error                                                    | failure block; the error is logged                                                                  |
| panic during a scan                                                             | failure block for this and every later scan of the process; one log line with the type of the value |
| context cancelled, the limit of the caller or the 30 s over, also while waiting | failure block                                                                                       |
| a finding                                                                       | finding block; nothing logged                                                                       |
| a failed record scan                                                            | the record is written with `withheld: "scan_failed"`                                                |
| a finding in a record                                                           | the record is written with `withheld: "secret"`                                                     |
| fatal error of the Go runtime                                                   | the process ends before anything is sent; the socket starts the daemon again                        |

No configuration turns a failure into a pass.

## 10. Tests

The first commit adds the library, `SecretScanner` and the tests of the real scanner while the gitleaks code still exists. The switch and the removal follow.

### `internal/egress`, real scanner

- Found: a GitHub token alone, in a sentence and in base64; a token next to `gitleaks:allow` and `betterleaks:allow` in lower, upper and mixed case; a token behind each binary signature that `TestLiveGitleaksBinaryPrefixes` uses today; an armored private key block behind 64 KiB, with and without a blank line; a token and a key block across each end of the former windows of 90,000 bytes; a key block of 12,000 bytes; a token at the end of 1 MiB.
- Clean: each marker alone; a key header without a footer; 1 MiB without a token.
- Files `.gitleaks.toml`, `.betterleaks.toml`, `.gitleaksignore` and `.betterleaksignore` in the working directory that allow everything, together with the variables `GITLEAKS_CONFIG` and `BETTERLEAKS_CONFIG`, change no result.
- Eight texts at once, one of them with a token: each gets its own result.
- No Go file of the module has a finding. This test is skipped with `-short`.

### `internal/egress`, rules

- One sample per own rule, without a second value and without a word that gitleaks does not need, is found by a scanner that has only this rule and by the full scanner.
- For `cloudflare-api-key`, `datadog-access-token` and `etsy-access-token` a sample that the own rule finds and the similar rule of the library alone misses: 40 characters with an entropy of about 3 for the first two, 24 characters without a colon for the third.
- For the three rules that lack formats one sample per format that the own rule finds and the rule of the library alone misses: 24 characters next to each of `atlassian`, `confluence` and `jira`; the prefixes `fo1_`, `fm1a_`, `fm1r_` and `fm2_` without `FlyV1`; 40 hexadecimal digits in a text with `sourcegraph`.
- A Vault token `s.` with letters only is not found by the own rule.
- `Scanner.Scan`, with a source that the test defines, and `Scanner.ScanSpans` agree on every sample.
- A scanner with all rules builds with `scan.WithPrecompile`.
- `internal/egress/testdata` holds the 222 ids of gitleaks 8.30.1. For each there is an own rule `gitleaks-<id>` or a rule `<id>` of the library with `SkipReport` false and no component that is not optional.

### `internal/egress`, gate and wrappers with a fake `ScanFunc`

- An error, a nil scanner, a cancelled context, an expired limit and a scanner that ignores its context each give the failure block.
- The deadline that the scanner sees is at most 30 s away.
- The input is the text and the files, joined with a newline.
- `ScanSecrets = false`: `Check` never calls the scanner, `CheckText` and `Scan` do.
- `Check` and `CheckText` write one audit line each, `Scan` none.
- A fake that panics once, wrapped by `stopAfterPanic` and shared by two gates: the first call is blocked; then a clean text is blocked in both gates and through `Check`, `CheckText` and `Scan`, and the fake is not called again.
- A scan that ends clean after another one has panicked gives an error.
- `OneAtATime`: while a call that ignores its context runs, a second call fails with its own context and does not reach the fake; after the first has ended, a call works again; a call of the function without the wrapper is not held; nil stays nil.
- After a block for a finding, and after a panic whose value is the token, the token stands in no reason, no log line and no audit line.

### Other packages

- `internal/daemon`: `decideScanner`, `slowDaemon`, `newLoopEnv` and the test of a missing scanner use a fake through `Options.newScanner`. It finds `AKIA_FAKE_SECRET`, counts its calls, fails on demand or waits. `start` keeps its signature; a second helper takes the scanner.
- `internal/daemon`: with a constructor that fails, the daemon starts and a checked decision is blocked. One test with the real scanner sends a generated token to `gate` and gets 502 with the reason of a finding.
- `internal/loop`: the fixture sets `Gate.Scanner` to a fake; the case of a marker alone is removed.
- `internal/config`, `internal/configui`, `cmd/aidevassist`: the tests use `egress.scan_secrets`. The search test of `internal/configui/model_test.go` uses a term that matches exactly two keys.
- `internal/doctor`: the check `secret scan` in both states and the new text of `decide.egress`.
- The URLs with a password in `internal/config/config_test.go`, `internal/configui/edit_test.go` and `internal/flow/ci_test.go` are put together at run time. Addresses on `example.com` stay.
- `install/test/install.bats`: the tests of the optional level are removed or use `rg`; there are 9 pins; an upgrade with both old keys and `--yes` removes them; `--uninstall --purge` removes a logged `gitleaks` and leaves one that is not logged.

### Live test

A foreground daemon without `gitleaks` in its `PATH`, a mock for `llm.url` and a real stdio MCP session:

1. `summarize` of a clean file is sent.
2. `summarize` of a file with a generated token is blocked: without a marker, with `gitleaks:allow` and with the token in base64.
3. `gate` with a token against a remote `decide.url` is blocked.
4. The audit has a line for each call.
5. The new installer runs over an installation of the previous release that has `gitleaks` in `installed-tools.tsv` and both removed keys in its configuration.

## 11. Documentation

- `docs/daemon.md`: the example messages; `decide.egress` without shared runs and their extra time; step 7 of the egress checks; the audit paragraph; "Decision requests"; "Content protection and its limits"; what happens after a panic and that `systemctl --user restart aidevassist.service` brings the scanner back.
- `docs/explore.md`: the binaries, the sample configuration and the keys of other sections.
- `docs/explore-training.md`, `docs/local-stack.md`: `gitleaks` is no longer needed.
- `docs/llm-endpoints.md`: the new measured times.
- `docs/advise.md`: the stated gap of the scan is tried again, and the sentence says what the new scan does.
- `docs/specs/secret-scan.md`: status implemented; corrected in the nine places of the design; the measured numbers.
- `docs/external-programs.md`: step 1 done; `gitleaks` is no longer among the started programs; decision 2 is confirmed; decision 1 stays open.
- `docs/handover.md`: row 1 is done; the decision that is left is the one on the graph; the notes on the local `gitleaks` binary, `AIDEVASSIST_LIVE_GITLEAKS`, the stub in the live-test recipe, the flaky queue test and the pipe size are removed or corrected; the standing decision on pull requests names Dependabot updates of Betterleaks as a second exception from auto-merge.

## 12. Acceptance criteria

1. In `services/aidevassist`: `go vet ./...`, `go test -race ./...` and `golangci-lint run` pass.
2. `shellcheck install/install.sh`, `bats install/test`, `pnpm lint` and `pnpm -r test` pass.
3. `git grep -niE 'PIN_GITLEAKS|explore\.bin\.gitleaks|egress\.gitleaks|AIDEVASSIST_LIVE_GITLEAKS'` has matches only in `docs/specs/secret-scan.md`, `docs/external-programs.md`, `docs/build/**` and the upgrade test in `install/test/install.bats`.
4. `git grep -il gitleaks -- install/install.sh .github development/scripts units plugins` has no match.
5. `aidevassist config set egress.gitleaks true` and `aidevassist config set explore.bin.gitleaks x` fail with `unknown key`; `aidevassist config show` lists `egress.scan_secrets` with `true`.
6. `go list -deps ./cmd/aidevassist` has no package with `go-git`, `mholt/archives`, `go-re2` or `wazero` in its path, and neither `analyze` nor `pipeline` of the library.
7. `go list -f '{{.ImportPath}} {{.Imports}} {{.TestImports}} {{.XTestImports}}' ./...` shows imports of the library only for `internal/egress`, and there only `config`, `scan` and `sources`.
8. The pull request says that a wrong import inside and one outside `internal/egress` were each reported by `golangci-lint`.
9. The binary, built with the flags of the release, is at most 12 MB larger than the one of `main`; both sizes stand in the pull request. Above the limit the pull request is not merged before it is clear what is linked without need.
10. The live test passes; the pull request says what it did and showed.
11. The pull request states, for the final rule list: the time to build the scanner, of the first and a later scan of 3 KB, and of 1 MB, 8 MB and 65 MB; the memory of the daemon after a scan; and the findings before and after in the files of the 40 cases of the explore training set. A rule that blocks ordinary code is reported to the owner.
12. The merge step of `.github/workflows/dependabot-automerge.yml` names `github.com/betterleaks/betterleaks` in its condition, and `.github/dependabot.yml` is unchanged.
13. `git diff --stat origin/main...HEAD -- plugins` is empty.
14. The title of the pull request names `egress.scan_secrets`; its description says that a former `egress.gitleaks = false` falls back to `true`.

## 13. Known limits

- **Difference to gitleaks.** Measured with the sample generator of gitleaks 8.30.1: 19,104 samples of 215 rules in assignments and 1,690 bare tokens of 115 rules in a sentence, all found by gitleaks itself, scanned with the default rules of the library at decode depth 5. The library misses samples of 21 rules.
  - Fifteen of them are own rules: `adobe-client-id`, `algolia-api-key`, `alibaba-access-key-id`, `artifactory-api-key`, `artifactory-reference-token`, `azure-ad-client-secret`, `clickhouse-cloud-api-secret-key`, `flutterwave-public-key`, `flyio-access-token`, `jfrog-identity-token`, `lob-pub-api-key`, `planetscale-api-token`, `sourcegraph-access-token`, `twilio-api-key`, `vault-service-token`. The other seven own rules come from the comparison of the rule files.
  - Six are accepted, because no real secret is known to be lost: `asana-client-id` (an id with a low entropy), `discord-client-secret` (samples of digits only, entropy below 3.5), `dropbox-api-token` (2 of 78 samples, entropy below 3), `jwt` (samples whose header does not start with `eyJ`), `harness-api-key` (the middle part must be hexadecimal), `grafana-cloud-api-token` (shorter than 40 characters).
  - Not covered: seven rules of gitleaks without such samples, and formats that the generator does not produce.
- **Commit hashes.** In a text that holds the word `sourcegraph`, any 40 hexadecimal digits are a finding, as today.
- **Large records.** A record scan that takes longer than 30 s is withheld, and records behind it wait or are withheld until it has ended. A scan of 65 MB ended after 51 s in the measurement.
- **First scan.** It compiles expressions within the time of its caller; with a very short `decide.timeout_ms` on a slow machine the call is blocked, never let through.
- **`doctor`** does not show that the scanner of a running daemon is off after a panic; the log of the daemon does.
