# Spec: secret scan in the process

As of: 2026-12-27 · Status: planned · Kind: internal (`services/aidevassist/internal/egress`) · Step 1 of [external-programs.md](../external-programs.md)

Replaces the `gitleaks` process with the Go library Betterleaks v2 (`github.com/betterleaks/betterleaks/v2`, looked at: v2.0.3). What is scanned, when, and what a finding does stay the same.

## What it replaces

| Today                                                                                       | Afterwards                              |
| ------------------------------------------------------------------------------------------- | --------------------------------------- |
| a process per scan, about 1 s each                                                          | a call, a few milliseconds              |
| the payload goes into an unlinked file in a private directory                               | it stays in memory                      |
| windows of 90,000 bytes with an overlap, a prefix of newlines, a special case for long keys | one fragment that holds the whole input |
| small decision texts wait and share one run (`scanQueue`)                                   | every text is scanned alone             |
| without the binary every external call is blocked                                           | the scanner is part of the daemon       |

It serves three callers, and all of them move in this step: the egress check of a payload (`Gate.Check`), decision texts (`Gate.CheckText`) and the session records (`Gate.Scan`).

## Behavior

1. **One scanner per daemon.** `config.Default()` and `scan.New` run when the daemon starts, not at the first call. If either fails, every scan reports a failure and blocks; the daemon itself starts, and `doctor` shows the reason.
2. **Rules come from the binary only.** No file of a repository and no environment variable changes them. `config.LoadFile` is not used.
3. **Markers do not suppress a finding.** By default the library skips lines with `betterleaks:allow` or `gitleaks:allow`; in a trial a GitHub token with such a comment passed. The scanner is built with `scan.WithAllowSignatures()` without arguments, which switches that off. `checkMarker` is then unnecessary and goes: a marker alone no longer blocks, a secret next to one still does.
4. **Use `Scanner.Scan`, never `ScanString`.** `ScanString` takes no context and drops its error: a failed scan returns no findings and looks clean. `Scan(ctx, source, handler)` returns the error.
5. **One fragment.** The source is an own type that yields the whole input as a single `sources.Fragment`. The reader of the library splits its input, which brings back secrets on a cut.
6. **Fail closed.** An error, a panic in the library, a cancelled context and the limit of 30 s block with the reason `the secret scan failed`. A finding blocks with `the payload holds a secret`. No reason, log line or audit line holds a value, a match or a fingerprint.
7. **No network.** Only `config`, `scan` and `sources` are imported. `depguard` forbids the packages that ask a provider (`analyze`, `pipeline` and every package below `sources/`), and allows Betterleaks in `internal/egress` only.

## Rules

By id, Betterleaks has 506 rules and gitleaks 8.30.1 has 222. Nine ids of gitleaks are missing:

| gitleaks                                                                                                                      | Action                                                                                                                                                                                                 |
| ----------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `cloudflare-api-key`, `datadog-access-token`, `etsy-access-token`                                                             | seem to have successors (`cloudflare-api-key.1` and `.2`, `datadog-api-key` and `datadog-application-key`, `etsy-open-api-key`); a test with a sample of each confirms it, otherwise the rule is added |
| `jfrog-api-key`, `jfrog-identity-token`, `bittrex-secret-key`, `adobe-client-id`, `flutterwave-public-key`, `lob-pub-api-key` | added as own rules, with the expressions of gitleaks (MIT, named in the source)                                                                                                                        |

The rule `generic-credential-uri` is new: a password in a URL is a finding. In 1 MB of this repository's Go code it reports 7 places, all test values such as `user:secret@host`; gitleaks reports none. The values are assembled at run time, like `liveToken` in `live_test.go`, so that work on this repository is not blocked by its own tests.

## Configuration

| Key                    | Change                                                    |
| ---------------------- | --------------------------------------------------------- |
| `explore.bin.gitleaks` | removed                                                   |
| `egress.gitleaks`      | renamed to `egress.scan_secrets` (strict, default `true`) |

Whoever had set `egress.gitleaks = false` gets the default back, which is the stricter value. The release text says so.

## Tests

- **First, before any code is removed:** the cases of `live_test.go` become ordinary tests, because no binary is needed any more: a token, markers in every spelling, binary signatures at the start, a key behind 64 KiB, a key across every former window end, a key longer than the former overlap, a text of 1 MB.
- A cancelled context, an expired limit, a source that fails and a panic each block.
- A `.gitleaks.toml`, a `.betterleaks.toml`, their ignore files and the variables `GITLEAKS_CONFIG` and `BETTERLEAKS_CONFIG` change nothing.
- One sample per gitleaks rule in the table above.
- Eight texts at once: each gets its own result, also under `-race`.
- A test reads every output of a blocked call (reason, log, audit) and looks for the secret.

## Live test

A foreground daemon without `gitleaks` in its `PATH`, a mock for `llm.url` and a real stdio MCP session: `summarize` of a clean file is sent; of a file with a generated token, with and without `gitleaks:allow`, it is blocked; `gate` with a token against a remote `decide.url` is blocked; the audit has a line for each. The time of the scan is noted in the pull request.

## Open questions

1. **Size.** The library brings its dependencies along; the spike grew by about 10 MB. If the daemon grows by more than 12 MB, look for what is linked without need before merging.
2. **False positives.** Count the findings in the files of the 40 cases of the explore training set before and after. A rule that blocks ordinary code is reported to the owner, not switched off on the quiet.
