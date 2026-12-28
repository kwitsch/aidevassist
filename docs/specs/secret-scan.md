# Spec: secret scan in the process

As of: 2026-12-27 · Status: implemented (`services/aidevassist/internal/egress`) · Kind: internal · Step 1 of [external-programs.md](../external-programs.md)

Replaces the `gitleaks` process with the Go library Betterleaks v2 (`github.com/betterleaks/betterleaks/v2`, v2.0.3). What is scanned, when, and what a finding does stay the same. The implementation corrected the first version of this page in nine places; they are marked with (n).

## What it replaced

| Before                                                                                      | Now                                     |
| ------------------------------------------------------------------------------------------- | --------------------------------------- |
| a process per scan, about 1 s each                                                          | a call, a few milliseconds              |
| the payload went into an unlinked file in a private directory                               | it stays in memory                      |
| windows of 90,000 bytes with an overlap, a prefix of newlines, a special case for long keys | one fragment that holds the whole input |
| small decision texts waited and shared one run                                              | every text is scanned alone             |
| without the binary every external call was blocked                                          | the scanner is part of the daemon       |

It serves three callers: the egress check of a payload (`Gate.Check`), decision texts (`Gate.CheckText`) and the session records (`Gate.Scan`).

## Behavior

1. **One scanner per process.** `egress.SecretScanner` builds it once, when the daemon starts. If that fails, the log has the reason, every scan reports a failure and blocks, the daemon itself starts, and `doctor` shows the reason.
2. **Rules come from the binary only.** No file of a repository and no environment variable changes them. `config.LoadFile` is not used.
3. **Markers do not suppress a finding.** The scanner is built with `scan.WithAllowSignatures()` without arguments. A marker alone does not block; a secret next to one does.
4. **`Scanner.ScanSpans`, not `Scan` or `ScanString`** (1). `Scan` detects in goroutines of the library, where a panic would end the daemon. `ScanSpans` detects in the goroutine of its caller, takes a context and returns its errors. `ScanString` drops its error, so a failed scan would look clean. A test checks that `Scan` and `ScanSpans` agree.
5. **One fragment** (2). `ScanSpans` takes the whole input as one `sources.Fragment`; no source type is needed.
6. **Encoded secrets are found** (3). The decode depth is 5, the default of gitleaks 8.30.1. The default of the library is 0.
7. **Fail closed** (5). An error, a panic, a cancelled context and the limit of 30 s block with the reason `the secret scan failed`; a finding blocks with `the payload holds a secret`. The library looks at the context only between two rules, so the gate waits for the scan and for the context, whichever ends first. No reason, log line or audit line holds a value, a match, a fingerprint or the value of a panic.
8. **Off after a panic** (9). The library compiles an expression once; if that panics, the rule matches nothing from then on, without an error. After a recovered panic every scan of the process fails until the daemon restarts.
9. **Records one at a time.** The scanner runs at most `max(2, GOMAXPROCS)` scans at once. A record scan that was given up keeps its place until it has really ended, so large records never take the scans of payloads and decisions.
10. **No network** (6). Only `config`, `scan` and `sources` may be imported, and only in `internal/egress`; `depguard` allows exactly these packages.

## Rules

Betterleaks has 506 rules, gitleaks 8.30.1 has 222. Every id of gitleaks has a rule, and none needs a second value or a word elsewhere in the text that gitleaks does not need. Twenty-two rules of gitleaks are added for that (corrections 4 and 8 of the nine), with the ids `gitleaks-<id>`, the expressions, descriptions and keywords unchanged (MIT, named in the source) and the entropy as a filter:

| Reason                                                 | Rules                                                                                                                                                                                                                                                 |
| ------------------------------------------------------ | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| missing: nine                                          | `adobe-client-id`, `bittrex-secret-key`, `cloudflare-api-key`, `datadog-access-token`, `etsy-access-token`, `flutterwave-public-key`, `jfrog-api-key`, `jfrog-identity-token`, `lob-pub-api-key`                                                      |
| reported only together with another value or word: ten | `alibaba-access-key-id`, `algolia-api-key`, `alibaba-secret-key`, `artifactory-api-key`, `artifactory-reference-token`, `azure-ad-client-secret`, `clickhouse-cloud-api-secret-key`, `planetscale-api-token`, `twilio-api-key`, `vault-service-token` |
| known with fewer formats: three                        | `atlassian-api-token`, `flyio-access-token`, `sourcegraph-access-token`                                                                                                                                                                               |

The rule `generic-credential-uri` is stricter than gitleaks: a password in a URL is a finding, except on hosts such as `example.com`. It stays on. The test values of this repository are put together at run time, and a test scans every Go file of the module.

### Accepted differences

Five ids of gitleaks have a rule in the library that never reports, because it is bound to a file name and the scanner gets no path: `freemius-secret-key`, `hashicorp-tf-password`, `kubernetes-secret-yaml`, `nuget-config-password` and `pkcs12-file`. gitleaks 8.30.1 binds the same five to a path and got its input without one, so nothing changed. A test fails when this list changes. Two rules that only the library has are bound to a file name as well (`coveralls-repo-token-coveralls-yml`, `nx-cloud-access-token-nx-json`).

Measured with the sample generator of gitleaks 8.30.1 (19,104 samples of 215 rules in assignments, 1,690 bare tokens of 115 rules in a sentence), the library misses samples of 21 rules. Fifteen of them are among the rules above. Six are accepted, because no real secret is known to be lost: `asana-client-id` (an id with a low entropy), `discord-client-secret` (samples of digits only), `dropbox-api-token` (2 of 78 samples), `jwt` (samples whose header does not start with `eyJ`), `harness-api-key` (the middle part must be hexadecimal) and `grafana-cloud-api-token` (shorter than 40 characters). In a text that holds the word `sourcegraph`, any 40 hexadecimal digits are a finding, a commit hash too, as with gitleaks.

## Configuration

| Key                    | Change                                                    |
| ---------------------- | --------------------------------------------------------- |
| `explore.bin.gitleaks` | removed                                                   |
| `egress.gitleaks`      | renamed to `egress.scan_secrets` (strict, default `true`) |

The daemon does not start while a removed key is in `config.toml`. `install.sh` removes it after a question, or without one with `--yes`; otherwise `aidevassist config unset <key>` does. The default applies after that: whoever had set `egress.gitleaks = false` gets `true` back, which is the stricter value. The release notes consist of the titles of the pull requests (7), so the title names the new key and the description explains the reset.

## Measurements

Taken with a throwaway program over `ScanSpans` with decode depth 5 on a machine with four cores, with the default rules of the library.

| What                               | Result                                                      |
| ---------------------------------- | ----------------------------------------------------------- |
| building the scanner               | 0.11 s, once                                                |
| first scan of 3 KB, later ones     | 39 ms, about 1 ms                                           |
| 1 MB                               | 0.72 s                                                      |
| 8 MB                               | 9 s                                                         |
| 65 MB, the largest possible record | not finished in 30 s: an error, and the record is withheld  |
| daemon binary, static              | 13.95 MB on `main`, 19.98 MB with the scanner (6.0 MB more) |

A record that does not finish in 30 s is withheld as `scan_failed`. The first scan compiles expressions within the time of its caller; with a very short `decide.timeout_ms` on a slow machine the call is blocked, never let through.

## Updates

A new version of the library can narrow a rule or block more. The tests hold the 222 ids and a sample per own rule. Dependabot proposes updates, but does not merge them; a person looks at the changed rules, above all for rules that newly need a second value or a word elsewhere. A rule that blocks ordinary code is reported to the owner, not switched off on the quiet.
