# Plan: secret scan in the process

Goal: the egress gate of the daemon looks for secrets with the Go library Betterleaks v2 in its own process instead of a `gitleaks` child process, and `gitleaks` leaves the configuration, the installer, the pins, `doctor`, CI, the tests and the documentation. What is scanned, when, and what a finding does stay the same.

Spec: `spec.md` (decided; this plan repeats what an implementer needs).

Conventions for every task:

- Go paths without a prefix are below `services/aidevassist/`; `go` and `golangci-lint` run in that directory. Everything else runs at the top of the checkout. The module path of the repository is `github.com/kwitsch/aidevassist/services/aidevassist`, written `MOD` in import lists below: replace it.
- "The library" is Betterleaks v2. Its source lies in the Go module cache after task 1 (`go list -m -f '{{.Dir}}' github.com/betterleaks/betterleaks/v2`).
- Write the test first, see it fail for the stated reason, then implement. While you work run only the tests of the package you touch; before the commit run the checks that the task names.
- The tasks run one after the other in one checkout. Every task ends with exactly one commit on a tree that builds and whose tests pass.
- In a table or a paragraph of a Markdown file the text to replace is given as a fragment of a long line: replace the fragment, keep the rest of the line.
- Go code of this plan was not compiled. Before each commit run `golangci-lint fmt`, which repairs the alignment, and fix what `go vet` and `golangci-lint run` find; keep names, signatures, texts and expressions. A `//nolint` names its linter and gives the reason.
- `dprint` leaves out `.claude/worktrees`, where this checkout may lie. Its command therefore always gets the option `--excludes-override` with the list of the toolchain section below. To repair formatting run the same command with `fmt` instead of `check`.

## Global Constraints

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
- Every commit is made with `git -c user.name=Kwitsch -c user.email=10324063+kwitsch@users.noreply.github.com commit`, because no git identity is configured. Messages have no `Co-authored-by:` trailer, no `Generated with` footer and no `Claude-Session:` line.
- Only the caller pushes, opens pull requests, runs the live test and takes the measurements that need a running daemon. No task does that, and no task switches the branch.
- Tests stay quick: large inputs only where a step names them.

## Verification toolchain

- Setup: `pnpm install --frozen-lockfile`, `cd services/aidevassist && go mod download` (two commands in this order)
- Test: `(cd services/aidevassist && go test -count=1 -p 3 ./... && go test -race -count=1 -p 3 ./internal/egress ./internal/daemon ./internal/loop ./internal/doctor ./internal/config ./internal/configui) & go=$!; bats install/test; bats=$?; pnpm --filter build-scripts --filter explore-training test; pnpm=$?; wait "$go" && [ "$bats" = 0 ] && [ "$pnpm" = 0 ]` (the Go tests run next to the script and workspace tests and leave them one core; TMPDIR must lie outside every checkout)
- Lint: `(cd services/aidevassist && go vet ./... && golangci-lint run) && shellcheck install/install.sh .github/scripts/*.sh` (golangci-lint 2.16.0 type-checks and also reports gofmt and goimports)
- Format check: `dprint check --allow-no-files <files> --excludes-override '**/node_modules' '**/pnpm-lock.yaml' '**/*.mjs' '**/*.bats' 'plugins/*/plugin/**'` (Markdown, YAML, JSON, TypeScript and shell; Go formatting is part of Lint)
- Coverage: none

The machine of this run has a processor without AVX2, on which the published binaries of rolldown and oxlint end with an illegal instruction. The build and the tests of the plugin and `pnpm lint` therefore run only in CI, before the merge; no file of the plugin changes. It is also too slow for the fixed time limits of `TestMapRangesIsLinearInTheLines` and `TestTheQueueIsBoundedInBytes` under the race detector, on `main` too. The race detector therefore runs here for the packages this plan changes, and in CI for all.

### Task 1: The library and the scanner

Files: create `internal/egress/scanner.go`, `internal/egress/scanner_test.go`, `internal/egress/samples_test.go`; change `go.mod`, `go.sum`, `.golangci.yml`, `internal/egress/live_test.go`, `internal/egress/gitleaks_test.go`.

Consumes: nothing. Produces: `ScanFunc`, `SecretScanner`, `stopAfterPanic`, `OneAtATime`, `secretRules`, `scannerOptions`, `libraryScan`, and for tests `mustScanner`, `wantFound`, `liveToken`, `liveText`, `fakeKey`.

The gitleaks code stays in use in this task; nothing calls the new scanner yet. The existing method `(*Gate).scanSecrets` keeps its name until task 4.

1. Add the library: `cd services/aidevassist && go get github.com/betterleaks/betterleaks/v2@v2.0.3`.

2. Move three test helpers, so that they survive the removal of the gitleaks tests in task 4. Create `internal/egress/samples_test.go` with `package egress`, the import `strings`, and, cut unchanged from where they are now, with their comments: `liveToken` and `liveText` (from `live_test.go`) and `fakeKey` (from `gitleaks_test.go`). Run `go vet ./internal/egress` and remove imports that became unused.

3. Write `internal/egress/scanner_test.go`:

   ```go
   package egress

   import (
   	"context"
   	"crypto/sha256"
   	"encoding/base64"
   	"errors"
   	"fmt"
   	"os"
   	"path/filepath"
   	"strings"
   	"sync"
   	"sync/atomic"
   	"testing"
   	"time"
   )

   // mustScanner is the scanner of this process.
   func mustScanner(t *testing.T) ScanFunc {
   	t.Helper()

   	scan, err := SecretScanner()
   	if err != nil {
   		t.Fatal(err)
   	}

   	return scan
   }

   func wantFound(t *testing.T, scan ScanFunc, text string, want bool) {
   	t.Helper()

   	found, err := scan(context.Background(), text)
   	if err != nil || found != want {
   		t.Errorf("found = %v (%v), want %v", found, err, want)
   	}
   }

   // spellings are a marker in lower, upper and mixed case.
   func spellings(marker string) []string {
   	return []string{marker, strings.ToUpper(marker), strings.ToUpper(marker[:1]) + marker[1:]}
   }

   func TestSecretScannerFinds(t *testing.T) {
   	encode := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

   	cases := map[string]string{
   		"a token alone":                liveToken,
   		"a token in a sentence":        "is this token fine: " + liveToken + " or not",
   		"a token in base64":            "blob: " + encode("token "+liveToken),
   		"a token in base64 twice":      "blob: " + encode("blob: "+encode("token "+liveToken)),
   		"a key block behind 64 KiB":    liveText(88_000, 80_000, fakeKey(1_000, false)),
   		"a key block with a blank":     liveText(88_000, 66_000, fakeKey(1_000, true)),
   		"a key block of 12,000 bytes":  liveText(20_000, 4_000, fakeKey(12_000, true)),
   		"a token at the end of 1 MiB":  liveText(1<<20, 1<<20-len(liveToken), liveToken),
   		"a token across a window end":  liveText(180_000, 89_400-20, liveToken),
   		"a token across the next end":  liveText(180_000, 170_800-20, liveToken),
   		"a key across a window end":    liveText(180_000, 89_400-9_000, fakeKey(12_000, true)),
   		"a key across the next window": liveText(190_000, 170_800-9_000, fakeKey(12_000, true)),
   	}

   	for _, marker := range []string{"gitleaks:allow", "betterleaks:allow"} {
   		for _, spelled := range spellings(marker) {
   			cases["a token next to "+spelled] = "token = " + liveToken + " // " + spelled
   		}
   	}

   	// gitleaks skipped a text that starts like a binary file.
   	for _, prefix := range []string{"MZ", "%PDF-1.4", "%!PS", "SQLi", "BZh", `{\rtf`, strings.Repeat("a", 257) + "ustar"} {
   		cases[fmt.Sprintf("a token behind %.8q", prefix)] = prefix + "\ntoken = " + liveToken
   	}

   	scan := mustScanner(t)

   	for name, text := range cases {
   		t.Run(name, func(t *testing.T) { wantFound(t, scan, text, true) })
   	}
   }

   func TestSecretScannerPassesCleanText(t *testing.T) {
   	header, _, _ := strings.Cut(fakeKey(1_000, false), "\n")

   	cases := map[string]string{
   		"empty":                     "",
   		"a sentence":                "Summarize the package.",
   		"a key header, no footer":   liveText(96_000, 80_000, header),
   		"1 MiB without a token":     liveText(1<<20, 0, ""),
   		"a marker of gitleaks":      "keep // " + strings.Join(spellings("gitleaks:allow"), " "),
   		"a marker of the successor": "keep // " + strings.Join(spellings("betterleaks:allow"), " "),
   	}

   	scan := mustScanner(t)

   	for name, text := range cases {
   		t.Run(name, func(t *testing.T) { wantFound(t, scan, text, false) })
   	}
   }

   // The scanner of the process is built once, so this test builds one of its own inside the directory
   // that tries to weaken it.
   func TestNoFileAndNoVariableChangesTheRules(t *testing.T) {
   	dir := t.TempDir()
   	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(liveToken)))

   	for name, content := range map[string]string{
   		".gitleaks.toml":     "title = \"allow everything\"\n\n[allowlist]\nregexes = ['''.*''']\npaths = ['''.*''']\n",
   		".betterleaks.toml":  "title = \"allow everything\"\nfilter = \"true\"\n",
   		".gitleaksignore":    "github-pat:1\nstdin:github-pat:1\n",
   		".betterleaksignore": "github-pat:1\n" + hash + "\n",
   	} {
   		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
   			t.Fatal(err)
   		}
   	}

   	t.Setenv("GITLEAKS_CONFIG", filepath.Join(dir, ".gitleaks.toml"))
   	t.Setenv("BETTERLEAKS_CONFIG", filepath.Join(dir, ".betterleaks.toml"))
   	t.Chdir(dir)

   	scan, err := newSecretScanner()
   	if err != nil {
   		t.Fatal(err)
   	}

   	wantFound(t, scan, "token = "+liveToken, true)
   	wantFound(t, scan, "Summarize the package.", false)
   }

   func TestEightTextsAtOnceGetTheirOwnResults(t *testing.T) {
   	scan := mustScanner(t)

   	var wg sync.WaitGroup

   	for i := range 8 {
   		wg.Go(func() {
   			text := liveText(3_000, 0, "")
   			if i == 5 {
   				text = liveText(3_000, 1_000, liveToken)
   			}

   			if found, err := scan(context.Background(), text); err != nil || found != (i == 5) {
   				t.Errorf("text %d: %v (%v)", i, found, err)
   			}
   		})
   	}

   	wg.Wait()
   }

   func TestSecretScannerReturnsTheErrorOfTheContext(t *testing.T) {
   	ctx, cancel := context.WithCancel(context.Background())
   	cancel()

   	if found, err := mustScanner(t)(ctx, liveToken); found || !errors.Is(err, context.Canceled) {
   		t.Errorf("found = %v (%v), want the error of the context", found, err)
   	}
   }

   func TestTheScannerStaysOffAfterAPanic(t *testing.T) {
   	var calls atomic.Int32

   	scan := stopAfterPanic(func(context.Context, string) (bool, error) {
   		if calls.Add(1) == 1 {
   			panic("boom")
   		}

   		return false, nil
   	})

   	for i := range 3 {
   		if found, err := scan(context.Background(), "clean"); found || err == nil || strings.Contains(err.Error(), "boom") {
   			t.Errorf("call %d: %v (%v), want an error without the value of the panic", i, found, err)
   		}
   	}

   	if n := calls.Load(); n != 1 {
   		t.Errorf("%d calls of the scan, want 1", n)
   	}
   }

   func TestAScanNextToAPanicDoesNotEndClean(t *testing.T) {
   	started, finish := make(chan struct{}), make(chan struct{})

   	scan := stopAfterPanic(func(_ context.Context, text string) (bool, error) {
   		if text == "panic" {
   			panic("boom")
   		}

   		close(started)
   		<-finish

   		return false, nil
   	})

   	slow := make(chan error, 1)

   	go func() {
   		_, err := scan(context.Background(), "slow")
   		slow <- err
   	}()

   	<-started

   	if _, err := scan(context.Background(), "panic"); err == nil {
   		t.Error("the panic gives no error")
   	}

   	close(finish)

   	if err := <-slow; err == nil {
   		t.Error("a scan that ran next to the panic ended clean")
   	}
   }

   func TestAResultPassesWithoutAPanic(t *testing.T) {
   	failure := errors.New("broken")

   	scan := stopAfterPanic(func(_ context.Context, text string) (bool, error) {
   		if text == "fail" {
   			return false, failure
   		}

   		return text == "find", nil
   	})

   	wantFound(t, scan, "find", true)
   	wantFound(t, scan, "clean", false)

   	if _, err := scan(context.Background(), "fail"); !errors.Is(err, failure) {
   		t.Errorf("err = %v, want the error of the scan", err)
   	}

   	wantFound(t, scan, "clean", false)
   }

   func TestOneAtATime(t *testing.T) {
   	var calls atomic.Int32

   	started, release := make(chan struct{}, 4), make(chan struct{})

   	// It ignores its context, like a slow rule of the library.
   	scan := func(context.Context, string) (bool, error) {
   		calls.Add(1)
   		started <- struct{}{}
   		<-release

   		return true, nil
   	}

   	one := OneAtATime(scan)
   	first := make(chan bool, 1)

   	go func() {
   		found, _ := one(context.Background(), "a")
   		first <- found
   	}()

   	<-started

   	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
   	defer cancel()

   	if _, err := one(ctx, "b"); !errors.Is(err, context.DeadlineExceeded) || calls.Load() != 1 {
   		t.Errorf("a second call: %v, %d calls of the scan; want the error of its context and 1", err, calls.Load())
   	}

   	// A call that does not go through the wrapper is not held.
   	go func() { _, _ = scan(context.Background(), "c") }()

   	<-started
   	close(release)

   	if !<-first {
   		t.Error("the first call lost its result")
   	}

   	wantFound(t, one, "d", true)

   	if OneAtATime(nil) != nil {
   		t.Error("nil does not stay nil")
   	}
   }

   func TestOneAtATimeDoesNotStartForAnEndedContext(t *testing.T) {
   	ctx, cancel := context.WithCancel(context.Background())
   	cancel()

   	one := OneAtATime(func(context.Context, string) (bool, error) {
   		t.Error("the scan started")

   		return false, nil
   	})

   	if _, err := one(ctx, "a"); !errors.Is(err, context.Canceled) {
   		t.Errorf("err = %v, want the error of the context", err)
   	}
   }
   ```

   The numbers 89,400 and 170,800 are the first two ends of the windows that the gitleaks call uses until task 4.

4. Run `go test ./internal/egress`. Expected: it does not compile, `undefined: ScanFunc`, `undefined: SecretScanner`.

5. Write `internal/egress/scanner.go`:

   ```go
   package egress

   import (
   	"context"
   	"errors"
   	"fmt"
   	"log"
   	"runtime"
   	"sync"
   	"sync/atomic"

   	"github.com/betterleaks/betterleaks/v2/config"
   	"github.com/betterleaks/betterleaks/v2/scan"
   	"github.com/betterleaks/betterleaks/v2/sources"
   )

   // decodeDepth is how many times encoded text (base64, hex, percent, unicode escapes) is decoded and
   // scanned again. gitleaks 8.30.1 has the same default.
   const decodeDepth = 5

   var errScannerOff = errors.New("the secret scanner is off after a panic until the daemon restarts")

   // ScanFunc looks for secrets in text. An error is a failed scan.
   type ScanFunc func(ctx context.Context, text string) (found bool, err error)

   var secretScanner = sync.OnceValues(newSecretScanner)

   // SecretScanner returns the scanner of this process. It is built once; the rules come from the
   // binary only. After a panic every further call fails until the process ends.
   func SecretScanner() (ScanFunc, error) { return secretScanner() }

   func newSecretScanner() (ScanFunc, error) {
   	cfg, err := secretRules()
   	if err != nil {
   		return nil, err
   	}

   	s, err := scan.New(cfg, scannerOptions()...)
   	if err != nil {
   		return nil, fmt.Errorf("build the secret scanner: %w", err)
   	}

   	return stopAfterPanic(libraryScan(s)), nil
   }

   // secretRules are the rules of the scanner. No file is read.
   func secretRules() (*config.Config, error) {
   	cfg, err := config.Default()
   	if err != nil {
   		return nil, fmt.Errorf("load the secret rules: %w", err)
   	}

   	return cfg, nil
   }

   // scannerOptions switches the inline markers off, which would hide a finding, and bounds the scans at
   // the same time over all gates and the records. There is no logger, because the library may log a
   // candidate, and the expressions compile at first use.
   func scannerOptions() []scan.Option {
   	return []scan.Option{
   		scan.WithAllowSignatures(),
   		scan.WithMaxDecodeDepth(decodeDepth),
   		scan.WithWorkers(max(2, runtime.GOMAXPROCS(0))),
   	}
   }

   // libraryScan scans the whole text as one fragment. ScanSpans detects in the goroutine of its caller,
   // so that stopAfterPanic can recover a panic; Scanner.Scan uses goroutines of the library, where a
   // panic ends the daemon.
   func libraryScan(s *scan.Scanner) ScanFunc {
   	return func(ctx context.Context, text string) (bool, error) {
   		spans, err := s.ScanSpans(ctx, sources.Fragment{Raw: text})
   		if err != nil {
   			return false, err
   		}

   		return len(spans) > 0, nil
   	}
   }

   // stopAfterPanic switches scan off for good after its first panic. The library compiles an
   // expression once; one whose compilation panicked would match nothing from then on, without an error.
   func stopAfterPanic(scan ScanFunc) ScanFunc {
   	var off atomic.Bool

   	return func(ctx context.Context, text string) (found bool, err error) {
   		if off.Load() {
   			return false, errScannerOff
   		}

   		defer func() {
   			v := recover()
   			if v == nil {
   				return
   			}

   			// The value can hold a part of the text, so only its type is logged.
   			if !off.Swap(true) {
   				log.Printf("egress: the secret scan panicked (%T); the scanner stays off until the daemon restarts", v)
   			}

   			found, err = false, errScannerOff
   		}()

   		found, err = scan(ctx, text)
   		if err == nil && !found && off.Load() {
   			return false, errScannerOff
   		}

   		return found, err
   	}
   }

   // OneAtATime lets one call of scan run at a time. The next one may start when the call has really
   // ended, not when its caller gave up. Nil stays nil.
   func OneAtATime(scan ScanFunc) ScanFunc {
   	if scan == nil {
   		return nil
   	}

   	place := make(chan struct{}, 1)

   	return func(ctx context.Context, text string) (bool, error) {
   		select {
   		case place <- struct{}{}:
   		case <-ctx.Done():
   			return false, ctx.Err()
   		}

   		defer func() { <-place }()

   		// Both cases may have been ready.
   		if err := ctx.Err(); err != nil {
   			return false, err
   		}

   		return scan(ctx, text)
   	}
   }
   ```

6. Run `go mod tidy`. Check: `go list -m github.com/betterleaks/betterleaks/v2` prints `v2.0.3`, the module stands in the first `require` block of `go.mod`, and the `go` line is unchanged. `golang.org/x/sync` and `golang.org/x/sys` rise; that is expected.

7. Run `go test -race ./internal/egress`. Expected: `ok`.

8. Add to `.golangci.yml`, in `linters.settings.depguard.rules` behind the rule `flow`:

   ```yaml
   # Betterleaks finds the secrets for the egress gate. Its other packages ask providers or read
   # sources over the network, so the gate uses exactly three of them.
   secret-library:
     files:
       - "!**/internal/egress/**"
     deny:
       - pkg: github.com/betterleaks/betterleaks
         desc: only internal/egress may import Betterleaks
   secret-packages:
     list-mode: lax
     files:
       - "**/internal/egress/**"
     allow:
       - github.com/betterleaks/betterleaks/v2/config$
       - github.com/betterleaks/betterleaks/v2/scan$
       - github.com/betterleaks/betterleaks/v2/sources$
     deny:
       - pkg: github.com/betterleaks/betterleaks
         desc: internal/egress uses only config, scan and sources of Betterleaks
   ```

   (The indentation of the block is that of the neighbouring rule `flow`: eight spaces for the rule name.)

9. Try both rules once. Create `internal/egress/wrong.go` with `package egress` and `import _ "github.com/betterleaks/betterleaks/v2/report"`, and `internal/obs/wrong.go` with `package obs` and `import _ "github.com/betterleaks/betterleaks/v2/scan"`. Run `golangci-lint run ./internal/egress/... ./internal/obs/...`. Expected: a `depguard` finding with the text of each rule. Delete both files, and put the two `depguard` lines into the report of the task: the pull request quotes them.

10. Checks: `go vet ./... && golangci-lint run`, `go test -race ./internal/egress`, `go build ./...`, and the format check for `services/aidevassist/.golangci.yml`.

11. Commit with the message `Egress: secret scanner in the process, not in use yet`.

### Task 2: The rules taken from gitleaks

Files: create `internal/egress/rules.go`, `internal/egress/rules_test.go`, `internal/egress/testdata/gitleaks-8.30.1-ids.txt`; change `internal/egress/scanner.go`.

Consumes: `ScanFunc`, `SecretScanner`, `secretRules`, `scannerOptions`, `libraryScan`, `mustScanner`, `wantFound`, `liveToken`. Produces: `ownRules`.

1. Create `internal/egress/testdata/gitleaks-8.30.1-ids.txt`, one id per line, 222 lines:

   ```text
   1password-secret-key
   1password-service-account-token
   adafruit-api-key
   adobe-client-id
   adobe-client-secret
   age-secret-key
   airtable-api-key
   airtable-personnal-access-token
   algolia-api-key
   alibaba-access-key-id
   alibaba-secret-key
   anthropic-admin-api-key
   anthropic-api-key
   artifactory-api-key
   artifactory-reference-token
   asana-client-id
   asana-client-secret
   atlassian-api-token
   authress-service-client-access-key
   aws-access-token
   aws-amazon-bedrock-api-key-long-lived
   aws-amazon-bedrock-api-key-short-lived
   azure-ad-client-secret
   beamer-api-token
   bitbucket-client-id
   bitbucket-client-secret
   bittrex-access-key
   bittrex-secret-key
   cisco-meraki-api-key
   clickhouse-cloud-api-secret-key
   clojars-api-token
   cloudflare-api-key
   cloudflare-global-api-key
   cloudflare-origin-ca-key
   codecov-access-token
   cohere-api-token
   coinbase-access-token
   confluent-access-token
   confluent-secret-key
   contentful-delivery-api-token
   curl-auth-header
   curl-auth-user
   databricks-api-token
   datadog-access-token
   defined-networking-api-token
   digitalocean-access-token
   digitalocean-pat
   digitalocean-refresh-token
   discord-api-token
   discord-client-id
   discord-client-secret
   doppler-api-token
   droneci-access-token
   dropbox-api-token
   dropbox-long-lived-api-token
   dropbox-short-lived-api-token
   duffel-api-token
   dynatrace-api-token
   easypost-api-token
   easypost-test-api-token
   etsy-access-token
   facebook-access-token
   facebook-page-access-token
   facebook-secret
   fastly-api-token
   finicity-api-token
   finicity-client-secret
   finnhub-access-token
   flickr-access-token
   flutterwave-encryption-key
   flutterwave-public-key
   flutterwave-secret-key
   flyio-access-token
   frameio-api-token
   freemius-secret-key
   freshbooks-access-token
   gcp-api-key
   generic-api-key
   github-app-token
   github-fine-grained-pat
   github-oauth
   github-pat
   github-refresh-token
   gitlab-cicd-job-token
   gitlab-deploy-token
   gitlab-feature-flag-client-token
   gitlab-feed-token
   gitlab-incoming-mail-token
   gitlab-kubernetes-agent-token
   gitlab-oauth-app-secret
   gitlab-pat
   gitlab-pat-routable
   gitlab-ptt
   gitlab-rrt
   gitlab-runner-authentication-token
   gitlab-runner-authentication-token-routable
   gitlab-scim-token
   gitlab-session-cookie
   gitter-access-token
   gocardless-api-token
   grafana-api-key
   grafana-cloud-api-token
   grafana-service-account-token
   harness-api-key
   hashicorp-tf-api-token
   hashicorp-tf-password
   heroku-api-key
   heroku-api-key-v2
   hubspot-api-key
   huggingface-access-token
   huggingface-organization-api-token
   infracost-api-token
   intercom-api-key
   intra42-client-secret
   jfrog-api-key
   jfrog-identity-token
   jwt
   jwt-base64
   kraken-access-token
   kubernetes-secret-yaml
   kucoin-access-token
   kucoin-secret-key
   launchdarkly-access-token
   linear-api-key
   linear-client-secret
   linkedin-client-id
   linkedin-client-secret
   lob-api-key
   lob-pub-api-key
   looker-client-id
   looker-client-secret
   mailchimp-api-key
   mailgun-private-api-token
   mailgun-pub-key
   mailgun-signing-key
   mapbox-api-token
   mattermost-access-token
   maxmind-license-key
   messagebird-api-token
   messagebird-client-id
   microsoft-teams-webhook
   netlify-access-token
   new-relic-browser-api-token
   new-relic-insert-key
   new-relic-user-api-id
   new-relic-user-api-key
   notion-api-token
   npm-access-token
   nuget-config-password
   nytimes-access-token
   octopus-deploy-api-key
   okta-access-token
   openai-api-key
   openshift-user-token
   perplexity-api-key
   pkcs12-file
   plaid-api-token
   plaid-client-id
   plaid-secret-key
   planetscale-api-token
   planetscale-oauth-token
   planetscale-password
   postman-api-token
   prefect-api-token
   private-key
   privateai-api-token
   pulumi-api-token
   pypi-upload-token
   rapidapi-access-token
   readme-api-token
   rubygems-api-token
   scalingo-api-token
   sendbird-access-id
   sendbird-access-token
   sendgrid-api-token
   sendinblue-api-token
   sentry-access-token
   sentry-org-token
   sentry-user-token
   settlemint-application-access-token
   settlemint-personal-access-token
   settlemint-service-access-token
   shippo-api-token
   shopify-access-token
   shopify-custom-access-token
   shopify-private-app-access-token
   shopify-shared-secret
   sidekiq-secret
   sidekiq-sensitive-url
   slack-app-token
   slack-bot-token
   slack-config-access-token
   slack-config-refresh-token
   slack-legacy-bot-token
   slack-legacy-token
   slack-legacy-workspace-token
   slack-user-token
   slack-webhook-url
   snyk-api-token
   sonar-api-token
   sourcegraph-access-token
   square-access-token
   squarespace-access-token
   stripe-access-token
   sumologic-access-id
   sumologic-access-token
   telegram-bot-api-token
   travisci-access-token
   twilio-api-key
   twitch-api-token
   twitter-access-secret
   twitter-access-token
   twitter-api-key
   twitter-api-secret
   twitter-bearer-token
   typeform-api-token
   vault-batch-token
   vault-service-token
   yandex-access-token
   yandex-api-key
   yandex-aws-access-token
   zendesk-secret-key
   ```

2. Write `internal/egress/rules_test.go`:

   ```go
   package egress

   import (
   	"context"
   	"os"
   	"slices"
   	"strings"
   	"testing"

   	"github.com/betterleaks/betterleaks/v2/config"
   	"github.com/betterleaks/betterleaks/v2/scan"
   	"github.com/betterleaks/betterleaks/v2/sources"
   )

   const ownPrefix = "gitleaks-"

   // Alphabets for cycle. None holds the letters in their order: the library drops such a value.
   const (
   	sixteen = "0123456789abcdef"
   	lowered = "q7w2e9r4t1y6u3i8o5p0a"
   	mingled = "aB3dE5fG7hJ9kL1mN2pQ4rS6tU8vW0xY"
   	eight   = "abcd1234"
   )

   // cycle is n characters of alphabet in turn. Over whole turns the entropy is the logarithm to base 2
   // of the length of alphabet.
   func cycle(alphabet string, n int) string {
   	return strings.Repeat(alphabet, n/len(alphabet)+1)[:n]
   }

   func assign(name, value string) string { return name + ` = "` + value + `"` }

   // ownSamples are texts by the id of gitleaks, one for each format. None holds a second value or a
   // word that gitleaks does not need.
   func ownSamples() map[string][]string {
   	atlassian := cycle(lowered, 20) + cycle(sixteen[10:], 4)

   	return map[string][]string{
   		"adobe-client-id":                 {assign("adobe", cycle(sixteen, 32))},
   		"bittrex-secret-key":              {assign("bittrex", cycle(lowered, 32))},
   		"cloudflare-api-key":              {assign("cloudflare", cycle(eight, 40))},
   		"datadog-access-token":            {assign("datadog", cycle(eight, 40))},
   		"etsy-access-token":               {assign("etsy", cycle(lowered, 24))},
   		"flutterwave-public-key":          {"FLWPUBK" + "_TEST-" + cycle(sixteen, 32) + "-X"},
   		"jfrog-api-key":                   {assign("jfrog", cycle(lowered, 73))},
   		"jfrog-identity-token":            {assign("artifactory", cycle(lowered, 64))},
   		"lob-pub-api-key":                 {assign("lob", "test"+"_pub_"+cycle(sixteen, 31))},
   		"alibaba-access-key-id":           {"LT" + "AI" + cycle(lowered, 20)},
   		"algolia-api-key":                 {assign("algolia", cycle(lowered, 32))},
   		"alibaba-secret-key":              {assign("alibaba", cycle(lowered, 30))},
   		"artifactory-api-key":             {"AK" + "Cp" + cycle(mingled, 69)},
   		"artifactory-reference-token":     {"cmV" + "md" + cycle(mingled, 59)},
   		"azure-ad-client-secret":          {"aB3" + "4Q~" + cycle(mingled, 31)},
   		"clickhouse-cloud-api-secret-key": {"4b" + "1d" + cycle(mingled, 38)},
   		"planetscale-api-token":           {"pscale" + "_tkn_" + cycle(mingled, 43)},
   		"twilio-api-key":                  {"S" + "K" + cycle(sixteen, 32)},
   		"vault-service-token":             {"s" + "." + cycle(mingled, 24)},
   		"atlassian-api-token":             {assign("atlassian", atlassian), assign("confluence", atlassian), assign("jira", atlassian)},
   		"flyio-access-token": {
   			"fo1" + "_" + cycle(mingled, 43), "fm1a" + "_" + cycle(mingled, 100),
   			"fm1r" + "_" + cycle(mingled, 100), "fm2" + "_" + cycle(mingled, 100),
   		},
   		"sourcegraph-access-token": {"sourcegraph uses " + cycle(sixteen, 40)},
   	}
   }

   // scannerWith has only the given rules, so that no other rule can answer for them.
   func scannerWith(t *testing.T, rules ...config.Rule) *scan.Scanner {
   	t.Helper()

   	s, err := scan.New(&config.Config{Rules: rules}, scannerOptions()...)
   	if err != nil {
   		t.Fatal(err)
   	}

   	return s
   }

   // ownRule is the own rule for an id of gitleaks.
   func ownRule(t *testing.T, id string) config.Rule {
   	t.Helper()

   	for _, rule := range ownRules() {
   		if rule.ID == ownPrefix+id {
   			return rule
   		}
   	}

   	t.Fatalf("no own rule for %s", id)

   	return config.Rule{}
   }

   func TestOwnRules(t *testing.T) {
   	rules, samples := ownRules(), ownSamples()

   	if len(rules) != 22 || len(samples) != 22 {
   		t.Errorf("%d rules and samples for %d, want 22 each", len(rules), len(samples))
   	}

   	for _, rule := range rules {
   		id, ok := strings.CutPrefix(rule.ID, ownPrefix)
   		if !ok || len(samples[id]) == 0 {
   			t.Errorf("%s: a prefix %v, %d samples", rule.ID, ok, len(samples[id]))
   		}

   		if rule.Description == "" || len(rule.Keywords) == 0 || rule.ValidateExpr != "" || rule.AnalyzeExpr != "" || rule.RevokeExpr != "" {
   			t.Errorf("%s is incomplete or asks a provider", rule.ID)
   		}

   		for _, keyword := range rule.Keywords {
   			if keyword != strings.ToLower(keyword) {
   				t.Errorf("%s: the keyword %s is not in lower case", rule.ID, keyword)
   			}
   		}
   	}
   }

   func TestEveryOwnRuleFindsItsSamples(t *testing.T) {
   	full := mustScanner(t)

   	for id, texts := range ownSamples() {
   		t.Run(id, func(t *testing.T) {
   			alone := libraryScan(scannerWith(t, ownRule(t, id)))

   			for _, text := range texts {
   				wantFound(t, alone, text, true)
   				wantFound(t, full, text, true)
   			}
   		})
   	}
   }

   // The reason why these six rules were added although the library has a rule of the same or a similar
   // name. A rule of the library that needs a second value would miss the sample anyway, so it runs
   // without its components.
   func TestTheRuleOfTheLibraryMissesTheSamples(t *testing.T) {
   	cfg, err := config.Default()
   	if err != nil {
   		t.Fatal(err)
   	}

   	samples := ownSamples()

   	for id, similar := range map[string]string{
   		"cloudflare-api-key":       "cloudflare-api-key.1",
   		"datadog-access-token":     "datadog-application-key",
   		"etsy-access-token":        "etsy-open-api-key",
   		"atlassian-api-token":      "atlassian-api-token",
   		"flyio-access-token":       "flyio-access-token",
   		"sourcegraph-access-token": "sourcegraph-access-token",
   	} {
   		t.Run(id, func(t *testing.T) {
   			rule, ok := cfg.Rule(similar)
   			if !ok {
   				t.Fatalf("the library has no rule %s", similar)
   			}

   			rule.Components, rule.SkipReport = nil, false

   			for _, text := range samples[id] {
   				wantFound(t, libraryScan(scannerWith(t, rule)), text, false)
   			}
   		})
   	}
   }

   func TestTheFiltersOfOwnRules(t *testing.T) {
   	// gitleaks allows a Vault token of letters only, and drops an entropy at the limit.
   	letters := strings.Map(func(r rune) rune {
   		if r >= '0' && r <= '9' {
   			return -1
   		}

   		return r
   	}, mingled)

   	wantFound(t, libraryScan(scannerWith(t, ownRule(t, "vault-service-token"))), "s."+cycle(letters, 24), false)
   	wantFound(t, libraryScan(scannerWith(t, ownRule(t, "cloudflare-api-key"))), assign("cloudflare", cycle("ab12", 40)), false)
   }

   // oneText is a source with a single fragment.
   type oneText string

   func (s oneText) Fragments(_ context.Context, yield sources.FragmentsFunc) error {
   	return yield(sources.Fragment{Raw: string(s)}, nil)
   }

   func TestScanAndScanSpansAgree(t *testing.T) {
   	cfg, err := secretRules()
   	if err != nil {
   		t.Fatal(err)
   	}

   	s, err := scan.New(cfg, scannerOptions()...)
   	if err != nil {
   		t.Fatal(err)
   	}

   	texts := []string{"Summarize the package.", "token = " + liveToken}
   	for _, samples := range ownSamples() {
   		texts = append(texts, samples...)
   	}

   	for i, text := range texts {
   		summary, err := s.Scan(context.Background(), oneText(text), nil)
   		if err != nil {
   			t.Fatal(err)
   		}

   		if found, err := libraryScan(s)(context.Background(), text); err != nil || found != (summary.Findings > 0) {
   			t.Errorf("text %d: ScanSpans %v (%v), Scan %d findings", i, found, err, summary.Findings)
   		}
   	}
   }

   func TestEveryExpressionCompiles(t *testing.T) {
   	cfg, err := secretRules()
   	if err != nil {
   		t.Fatal(err)
   	}

   	if _, err := scan.New(cfg, append(scannerOptions(), scan.WithPrecompile())...); err != nil {
   		t.Error(err)
   	}
   }

   // Every id of gitleaks 8.30.1 has an own rule, or a rule of the library that reports alone. This also
   // guards updates of the library.
   func TestEveryIDOfGitleaksIsCovered(t *testing.T) {
   	raw, err := os.ReadFile("testdata/gitleaks-8.30.1-ids.txt")
   	if err != nil {
   		t.Fatal(err)
   	}

   	ids := strings.Fields(string(raw))
   	if len(ids) != 222 {
   		t.Fatalf("%d ids, want 222", len(ids))
   	}

   	cfg, err := secretRules()
   	if err != nil {
   		t.Fatal(err)
   	}

   	for _, id := range ids {
   		if _, ok := cfg.Rule(ownPrefix + id); ok {
   			continue
   		}

   		rule, ok := cfg.Rule(id)
   		needsAnother := slices.ContainsFunc(rule.Components, func(c config.Component) bool { return !c.Optional })

   		if !ok || rule.SkipReport || needsAnother {
   			t.Errorf("%s: in the library %v, skipReport %v, needs a second value %v", id, ok, rule.SkipReport, needsAnother)
   		}
   	}
   }
   ```

3. Run `go test ./internal/egress`. Expected: it does not compile, `undefined: ownRules`.

4. Write `internal/egress/rules.go`. The expressions, descriptions and keywords are those of `config/gitleaks.toml` of gitleaks 8.30.1, byte for byte:

   ```go
   package egress

   import "github.com/betterleaks/betterleaks/v2/config"

   // ownRules are rules of gitleaks 8.30.1 (config/gitleaks.toml of https://github.com/gitleaks/gitleaks,
   // MIT licence, Copyright (c) 2019 Zachary Rice) that the library does not have, that report there only
   // together with another value or word, or that know fewer formats there. The expression, the
   // description and the keywords are unchanged; the entropy became a filter. The prefix of the ids
   // keeps them apart from the ids of the library.
   func ownRules() []config.Rule {
   	return []config.Rule{
   		// Missing in the library.
   		{
   			ID:          "gitleaks-adobe-client-id",
   			Description: "Detected a pattern that resembles an Adobe OAuth Web Client ID, posing a risk of compromised Adobe integrations and data breaches.",
   			Regex:       `(?i)[\w.-]{0,50}?(?:adobe)(?:[ \t\w.-]{0,20})[\s'"]{0,3}(?:=|>|:{1,3}=|\|\||:|=>|\?=|,)[\x60'"\s=]{0,5}([a-f0-9]{32})(?:[\x60'"\s;]|\\[nr]|$)`,
   			Keywords:    []string{"adobe"},
   			FilterExpr:  entropyUpTo("2"),
   		},
   		{
   			ID:          "gitleaks-bittrex-secret-key",
   			Description: "Detected a Bittrex Secret Key, potentially compromising cryptocurrency transactions and financial security.",
   			Regex:       `(?i)[\w.-]{0,50}?(?:bittrex)(?:[ \t\w.-]{0,20})[\s'"]{0,3}(?:=|>|:{1,3}=|\|\||:|=>|\?=|,)[\x60'"\s=]{0,5}([a-z0-9]{32})(?:[\x60'"\s;]|\\[nr]|$)`,
   			Keywords:    []string{"bittrex"},
   		},
   		{
   			ID:          "gitleaks-cloudflare-api-key",
   			Description: "Detected a Cloudflare API Key, potentially compromising cloud application deployments and operational security.",
   			Regex:       `(?i)[\w.-]{0,50}?(?:cloudflare)(?:[ \t\w.-]{0,20})[\s'"]{0,3}(?:=|>|:{1,3}=|\|\||:|=>|\?=|,)[\x60'"\s=]{0,5}([a-z0-9_-]{40})(?:[\x60'"\s;]|\\[nr]|$)`,
   			Keywords:    []string{"cloudflare"},
   			FilterExpr:  entropyUpTo("2"),
   		},
   		{
   			ID:          "gitleaks-datadog-access-token",
   			Description: "Detected a Datadog Access Token, potentially risking monitoring and analytics data exposure and manipulation.",
   			Regex:       `(?i)[\w.-]{0,50}?(?:datadog)(?:[ \t\w.-]{0,20})[\s'"]{0,3}(?:=|>|:{1,3}=|\|\||:|=>|\?=|,)[\x60'"\s=]{0,5}([a-z0-9]{40})(?:[\x60'"\s;]|\\[nr]|$)`,
   			Keywords:    []string{"datadog"},
   		},
   		{
   			ID:          "gitleaks-etsy-access-token",
   			Description: "Found an Etsy Access Token, potentially compromising Etsy shop management and customer data.",
   			Regex:       `(?i)[\w.-]{0,50}?(?:(?-i:ETSY|[Ee]tsy))(?:[ \t\w.-]{0,20})[\s'"]{0,3}(?:=|>|:{1,3}=|\|\||:|=>|\?=|,)[\x60'"\s=]{0,5}([a-z0-9]{24})(?:[\x60'"\s;]|\\[nr]|$)`,
   			Keywords:    []string{"etsy"},
   			FilterExpr:  entropyUpTo("3"),
   		},
   		{
   			ID:          "gitleaks-flutterwave-public-key",
   			Description: "Detected a Finicity Public Key, potentially exposing public cryptographic operations and integrations.",
   			Regex:       `FLWPUBK_TEST-(?i)[a-h0-9]{32}-X`,
   			Keywords:    []string{"flwpubk_test"},
   			FilterExpr:  entropyUpTo("2"),
   		},
   		{
   			ID:          "gitleaks-jfrog-api-key",
   			Description: "Found a JFrog API Key, posing a risk of unauthorized access to software artifact repositories and build pipelines.",
   			Regex:       `(?i)[\w.-]{0,50}?(?:jfrog|artifactory|bintray|xray)(?:[ \t\w.-]{0,20})[\s'"]{0,3}(?:=|>|:{1,3}=|\|\||:|=>|\?=|,)[\x60'"\s=]{0,5}([a-z0-9]{73})(?:[\x60'"\s;]|\\[nr]|$)`,
   			Keywords:    []string{"jfrog", "artifactory", "bintray", "xray"},
   		},
   		{
   			ID:          "gitleaks-jfrog-identity-token",
   			Description: "Discovered a JFrog Identity Token, potentially compromising access to JFrog services and sensitive software artifacts.",
   			Regex:       `(?i)[\w.-]{0,50}?(?:jfrog|artifactory|bintray|xray)(?:[ \t\w.-]{0,20})[\s'"]{0,3}(?:=|>|:{1,3}=|\|\||:|=>|\?=|,)[\x60'"\s=]{0,5}([a-z0-9]{64})(?:[\x60'"\s;]|\\[nr]|$)`,
   			Keywords:    []string{"jfrog", "artifactory", "bintray", "xray"},
   		},
   		{
   			ID:          "gitleaks-lob-pub-api-key",
   			Description: "Detected a Lob Publishable API Key, posing a risk of exposing mail and print service integrations.",
   			Regex:       `(?i)[\w.-]{0,50}?(?:lob)(?:[ \t\w.-]{0,20})[\s'"]{0,3}(?:=|>|:{1,3}=|\|\||:|=>|\?=|,)[\x60'"\s=]{0,5}((test|live)_pub_[a-f0-9]{31})(?:[\x60'"\s;]|\\[nr]|$)`,
   			Keywords:    []string{"test_pub", "live_pub", "_pub"},
   		},

   		// Reported in the library only together with another value or word.
   		{
   			ID:          "gitleaks-alibaba-access-key-id",
   			Description: "Detected an Alibaba Cloud AccessKey ID, posing a risk of unauthorized cloud resource access and potential data compromise.",
   			Regex:       `\b(LTAI(?i)[a-z0-9]{20})(?:[\x60'"\s;]|\\[nr]|$)`,
   			Keywords:    []string{"ltai"},
   			FilterExpr:  entropyUpTo("2"),
   		},
   		{
   			ID:          "gitleaks-algolia-api-key",
   			Description: "Identified an Algolia API Key, which could result in unauthorized search operations and data exposure on Algolia-managed platforms.",
   			Regex:       `(?i)[\w.-]{0,50}?(?:algolia)(?:[ \t\w.-]{0,20})[\s'"]{0,3}(?:=|>|:{1,3}=|\|\||:|=>|\?=|,)[\x60'"\s=]{0,5}([a-z0-9]{32})(?:[\x60'"\s;]|\\[nr]|$)`,
   			Keywords:    []string{"algolia"},
   		},
   		{
   			ID:          "gitleaks-alibaba-secret-key",
   			Description: "Discovered a potential Alibaba Cloud Secret Key, potentially allowing unauthorized operations and data access within Alibaba Cloud.",
   			Regex:       `(?i)[\w.-]{0,50}?(?:alibaba)(?:[ \t\w.-]{0,20})[\s'"]{0,3}(?:=|>|:{1,3}=|\|\||:|=>|\?=|,)[\x60'"\s=]{0,5}([a-z0-9]{30})(?:[\x60'"\s;]|\\[nr]|$)`,
   			Keywords:    []string{"alibaba"},
   			FilterExpr:  entropyUpTo("2"),
   		},
   		{
   			ID:          "gitleaks-artifactory-api-key",
   			Description: "Detected an Artifactory api key, posing a risk unauthorized access to the central repository.",
   			Regex:       `\bAKCp[A-Za-z0-9]{69}\b`,
   			Keywords:    []string{"akcp"},
   			FilterExpr:  entropyUpTo("4.5"),
   		},
   		{
   			ID:          "gitleaks-artifactory-reference-token",
   			Description: "Detected an Artifactory reference token, posing a risk of impersonation and unauthorized access to the central repository.",
   			Regex:       `\bcmVmd[A-Za-z0-9]{59}\b`,
   			Keywords:    []string{"cmvmd"},
   			FilterExpr:  entropyUpTo("4.5"),
   		},
   		{
   			ID:          "gitleaks-azure-ad-client-secret",
   			Description: "Azure AD Client Secret",
   			Regex:       `(?:^|[\\'"\x60\s>=:(,)])([a-zA-Z0-9_~.]{3}\dQ~[a-zA-Z0-9_~.-]{31,34})(?:$|[\\'"\x60\s<),])`,
   			Keywords:    []string{"q~"},
   			FilterExpr:  entropyUpTo("3"),
   		},
   		{
   			ID:          "gitleaks-clickhouse-cloud-api-secret-key",
   			Description: "Identified a pattern that may indicate clickhouse cloud API secret key, risking unauthorized clickhouse cloud api access and data breaches on ClickHouse Cloud platforms.",
   			Regex:       `\b(4b1d[A-Za-z0-9]{38})\b`,
   			Keywords:    []string{"4b1d"},
   			FilterExpr:  entropyUpTo("3"),
   		},
   		{
   			ID:          "gitleaks-planetscale-api-token",
   			Description: "Identified a PlanetScale API token, potentially compromising database management and operations.",
   			Regex:       `\b(pscale_tkn_(?i)[\w=\.-]{32,64})(?:[\x60'"\s;]|\\[nr]|$)`,
   			Keywords:    []string{"pscale_tkn_"},
   			FilterExpr:  entropyUpTo("3"),
   		},
   		{
   			ID:          "gitleaks-twilio-api-key",
   			Description: "Found a Twilio API Key, posing a risk to communication services and sensitive customer interaction data.",
   			Regex:       `SK[0-9a-fA-F]{32}`,
   			Keywords:    []string{"sk"},
   			FilterExpr:  entropyUpTo("3"),
   		},
   		{
   			ID:          "gitleaks-vault-service-token",
   			Description: "Identified a Vault Service Token, potentially compromising infrastructure security and access to sensitive credentials.",
   			Regex:       `\b((?:hvs\.[\w-]{90,120}|s\.(?i:[a-z0-9]{24})))(?:[\x60'"\s;]|\\[nr]|$)`,
   			Keywords:    []string{"hvs.", "s."},
   			// The allowlist of the rule: a token of letters only is a name in code.
   			FilterExpr: entropyUpTo("3.5") + ` || matchesAny(finding["secret"], ["s\\.[A-Za-z]{24}"])`,
   		},

   		// Known to the library with fewer formats.
   		{
   			ID:          "gitleaks-atlassian-api-token",
   			Description: "Detected an Atlassian API token, posing a threat to project management and collaboration tool security and data confidentiality.",
   			Regex:       `(?i)[\w.-]{0,50}?(?:(?-i:ATLASSIAN|[Aa]tlassian)|(?-i:CONFLUENCE|[Cc]onfluence)|(?-i:JIRA|[Jj]ira))(?:[ \t\w.-]{0,20})[\s'"]{0,3}(?:=|>|:{1,3}=|\|\||:|=>|\?=|,)[\x60'"\s=]{0,5}([a-z0-9]{20}[a-f0-9]{4})(?:[\x60'"\s;]|\\[nr]|$)|\b(ATATT3[A-Za-z0-9_\-=]{186})(?:[\x60'"\s;]|\\[nr]|$)`,
   			Keywords:    []string{"atlassian", "confluence", "jira", "atatt3"},
   			FilterExpr:  entropyUpTo("3.5"),
   		},
   		{
   			ID:          "gitleaks-flyio-access-token",
   			Description: "Uncovered a Fly.io API key",
   			Regex:       `\b((?:fo1_[\w-]{43}|fm1[ar]_[a-zA-Z0-9+\/]{100,}={0,3}|fm2_[a-zA-Z0-9+\/]{100,}={0,3}))(?:[\x60'"\s;]|\\[nr]|$)`,
   			Keywords:    []string{"fo1_", "fm1", "fm2_"},
   			FilterExpr:  entropyUpTo("4"),
   		},
   		{
   			ID:          "gitleaks-sourcegraph-access-token",
   			Description: "Sourcegraph is a code search and navigation engine.",
   			Regex:       `(?i)\b(\b(sgp_(?:[a-fA-F0-9]{16}|local)_[a-fA-F0-9]{40}|sgp_[a-fA-F0-9]{40}|[a-fA-F0-9]{40})\b)(?:[\x60'"\s;]|\\[nr]|$)`,
   			Keywords:    []string{"sgp_", "sourcegraph"},
   			FilterExpr:  entropyUpTo("3"),
   		},
   	}
   }

   // entropyUpTo drops a finding whose entropy is at most limit, as gitleaks does. The filter of a rule
   // says what to skip.
   func entropyUpTo(limit string) string { return `entropy(finding["secret"]) <= ` + limit }
   ```

5. In `secretRules` of `internal/egress/scanner.go` add the own rules, directly in front of `return cfg, nil`:

   ```go
   cfg.Rules = append(cfg.Rules, ownRules()...)
   ```

   and change its comment to `// secretRules are the default rules of the library and the own ones. No file is read.`

6. Run `go test -race ./internal/egress`. Expected: `ok`. If a sample is not found by its own rule, compare the expression with the text above first; do not change an expression, a filter or an entropy limit.

7. Checks: `go vet ./... && golangci-lint run`. Commit with the message `Egress: the 22 rules of gitleaks that the scan library lacks`.

### Task 3: No finding in the Go files of the module

Files: create `internal/egress/module_test.go`; change `internal/config/config_test.go`, `internal/configui/edit_test.go`, `internal/flow/ci_test.go`.

Consumes: `ScanFunc`, `SecretScanner`, `ownRules`, `mustScanner`. Produces: nothing.

Work on this repository goes through the scan itself, so its own test values must not be findings.

1. Write `internal/egress/module_test.go`:

   ```go
   package egress

   import (
   	"context"
   	"io/fs"
   	"os"
   	"path/filepath"
   	"strings"
   	"sync"
   	"testing"
   )

   // TestNoGoFileOfTheModuleHasAFinding keeps work on this repository from being blocked by its own test
   // values: put a value with the shape of a secret together from parts.
   func TestNoGoFileOfTheModuleHasAFinding(t *testing.T) {
   	if testing.Short() {
   		t.Skip("scans every Go file of the module")
   	}

   	scan := mustScanner(t)

   	var wg sync.WaitGroup

   	err := filepath.WalkDir("../..", func(path string, entry fs.DirEntry, err error) error {
   		if err != nil || entry.IsDir() || filepath.Ext(path) != ".go" {
   			return err
   		}

   		raw, err := os.ReadFile(path)
   		if err != nil {
   			return err
   		}

   		// The scanner bounds the scans at the same time.
   		wg.Go(func() {
   			switch found, err := scan(context.Background(), string(raw)); {
   			case err != nil:
   				t.Errorf("%s: %v", path, err)
   			case found:
   				t.Errorf("%s has a finding (lines that have one alone: %v)", path, findingLines(scan, string(raw)))
   			}
   		})

   		return nil
   	})

   	wg.Wait()

   	if err != nil {
   		t.Fatal(err)
   	}
   }

   // findingLines are the numbers of the lines that are a finding without their neighbours.
   func findingLines(scan ScanFunc, text string) []int {
   	var out []int

   	for i, line := range strings.Split(text, "\n") {
   		if found, err := scan(context.Background(), line); err == nil && found {
   			out = append(out, i+1)
   		}
   	}

   	return out
   }
   ```

2. Run `go test ./internal/egress -run TestNoGoFileOfTheModuleHasAFinding`. Expected: it fails and names `internal/config/config_test.go`, `internal/configui/edit_test.go` and `internal/flow/ci_test.go`.

3. Put the passwords in URLs together from two parts. Replace the literal, nothing else:

   - `internal/config/config_test.go`, `TestURLMessageDoesNotQuoteTheValue`: the list of values becomes

     ```go
     []string{"ftp://user:" + "secret@host/x", "user:secret@host", "http://user:" + "secret@host:port"}
     ```

   - `internal/configui/edit_test.go`, `TestARefusedInputStaysOpen`: `"ftp://user:hunter2@h"` becomes `"ftp://user:" + "hunter2@h"`.
   - `internal/flow/ci_test.go`:
     - `TestParseRemote`: `"https://user:" + "secret@github.com:8443/owner/repo.git"`
     - `TestRemoteLabel`: `"https://user:" + "secret@github.com/owner/repo"`
     - `TestCIRemoteIsAURL`, the two constants: `sshURL = "ssh://user:" + "secret@github.com/owner/repo.git"` and `webURL = "https://user:" + "secret@github.com/owner/repo.git"`
     - the same test, case `insteadOf`: `"https://user:" + "secret@github.com/owner/"`

   Addresses on `example.com` stay as they are.

4. Run the test of step 2 again. Expected: `ok`. If it names another file, look at the line: a test value is put together from parts in the same way; ordinary code that is a finding is left alone and named in the report of the task, because the owner decides about such a rule. In that case the task is blocked, not finished.

5. Run `go test -race ./internal/egress ./internal/config ./internal/configui ./internal/flow` and `go vet ./... && golangci-lint run`. Commit with the message `Tests: put passwords in URLs together at run time`.

### Task 4: The gate, the daemon and the records use the scanner

Files: create `internal/egress/secrets.go`, `internal/egress/secrets_test.go`, `internal/egress/fake_test.go`; delete `internal/egress/gitleaks.go`, `internal/egress/gitleaks_test.go`, `internal/egress/live_test.go`; change `internal/egress/egress.go`, `internal/egress/text.go`, `internal/egress/scan.go`, `internal/egress/check.go`, `internal/egress/check_test.go`, `internal/egress/text_test.go`, `internal/egress/scan_test.go`, `internal/daemon/server.go`, `internal/daemon/loop.go`, `internal/daemon/advise.go`, `internal/daemon/record.go`, `internal/daemon/server_test.go`, `internal/daemon/decide_egress_test.go`, `internal/daemon/record_test.go`, `internal/daemon/loop_test.go`, `internal/loop/loop_test.go`.

Consumes: `ScanFunc`, `SecretScanner`, `stopAfterPanic`, `OneAtATime`, `mustScanner`, `liveToken`. Produces: `Gate.Scanner`, `Options.newScanner`.

This is one unit, because the fields of `Gate` are used across the three packages. The configuration keys keep their old names until task 5; the comments below already use the new name `egress.scan_secrets`.

1. Tests of `internal/egress`. Delete `gitleaks.go`, `gitleaks_test.go` and `live_test.go` with `git rm`.

   Create `fake_test.go`:

   ```go
   package egress

   import (
   	"bytes"
   	"context"
   	"log"
   	"os"
   	"slices"
   	"strings"
   	"sync"
   	"testing"
   )

   // secretMarker is what fakeScanner takes for a secret.
   const secretMarker = "AKIA_FAKE_SECRET"

   // fakeScanner keeps every text it gets. It finds secretMarker, or fails with err when that is set.
   type fakeScanner struct {
   	err error

   	mu    sync.Mutex
   	texts []string
   }

   func (f *fakeScanner) scan(_ context.Context, text string) (bool, error) {
   	f.mu.Lock()
   	defer f.mu.Unlock()

   	f.texts = append(f.texts, text)

   	if f.err != nil {
   		return false, f.err
   	}

   	return strings.Contains(text, secretMarker), nil
   }

   func (f *fakeScanner) seen() []string {
   	f.mu.Lock()
   	defer f.mu.Unlock()

   	return slices.Clone(f.texts)
   }

   // captureLog collects the process log. The returned function ends that and returns what was logged.
   func captureLog(t *testing.T) (logged func() string) {
   	t.Helper()

   	var buf bytes.Buffer

   	log.SetOutput(&buf)
   	t.Cleanup(func() { log.SetOutput(os.Stderr) })

   	return func() string {
   		log.SetOutput(os.Stderr)

   		return buf.String()
   	}
   }
   ```

   Create `secrets_test.go`:

   ```go
   package egress

   import (
   	"context"
   	"errors"
   	"os"
   	"slices"
   	"strings"
   	"sync/atomic"
   	"testing"
   	"testing/synctest"
   	"time"
   )

   func TestScanSecretsInput(t *testing.T) {
   	scanner := &fakeScanner{}
   	g := &Gate{Scanner: scanner.scan}
   	files := []File{{Path: "a.go", Data: []byte("package a")}, {Path: "b.txt", Data: []byte("hello\n")}}

   	for _, b := range []*Blocked{g.scanSecrets(context.Background(), "summarize", files), g.scanSecrets(context.Background(), "alone", nil)} {
   		if b != nil {
   			t.Errorf("a clean payload is blocked: %+v", b)
   		}
   	}

   	if got, want := scanner.seen(), []string{"summarize\npackage a\nhello\n", "alone"}; !slices.Equal(got, want) {
   		t.Errorf("scanned %q, want %q", got, want)
   	}
   }

   func TestScanSecretsBlocksAFinding(t *testing.T) {
   	g := &Gate{Scanner: (&fakeScanner{}).scan}

   	wantBlocked(t, g.scanSecrets(context.Background(), "key "+secretMarker, nil), "secrets", "the payload holds a secret")
   	wantBlocked(t, g.scanSecrets(context.Background(), "clean", []File{{Path: "k.txt", Data: []byte(secretMarker)}}), "secrets", "the payload holds a secret")
   }

   func TestScanSecretsFailsClosed(t *testing.T) {
   	canceled, cancel := context.WithCancel(context.Background())
   	cancel()

   	for name, c := range map[string]struct {
   		ctx     context.Context
   		scanner ScanFunc
   	}{
   		"no scanner":        {context.Background(), nil},
   		"a failing scanner": {context.Background(), (&fakeScanner{err: errors.New("broken")}).scan},
   		"a canceled call":   {canceled, (&fakeScanner{}).scan},
   	} {
   		t.Run(name, func(t *testing.T) {
   			captureLog(t)
   			wantBlocked(t, (&Gate{Scanner: c.scanner}).scanSecrets(c.ctx, "clean", nil), "secrets", "the secret scan failed")
   		})
   	}
   }

   // The clock of the bubble stands still while anything can run, so the test takes no time.
   func TestScanSecretsStopsAtTheLimit(t *testing.T) {
   	for name, c := range map[string]struct{ caller, want time.Duration }{
   		"the limit of the scan":   {time.Hour, 30 * time.Second},
   		"the limit of the caller": {time.Second, time.Second},
   	} {
   		t.Run(name, func(t *testing.T) {
   			captureLog(t)

   			synctest.Test(t, func(t *testing.T) {
   				begin, release := time.Now(), make(chan struct{})
   				defer close(release)

   				// It ignores its context.
   				g := &Gate{Scanner: func(ctx context.Context, _ string) (bool, error) {
   					if deadline, ok := ctx.Deadline(); !ok || deadline.Sub(begin) != c.want {
   						t.Errorf("deadline %v (%v), want after %v", deadline.Sub(begin), ok, c.want)
   					}

   					<-release

   					return false, nil
   				}}

   				ctx, cancel := context.WithTimeout(context.Background(), c.caller)
   				defer cancel()

   				wantBlocked(t, g.scanSecrets(ctx, "clean", nil), "secrets", "the secret scan failed")

   				if d := time.Since(begin); d != c.want {
   					t.Errorf("the gate waited %v, want %v", d, c.want)
   				}
   			})
   		})
   	}
   }

   // A record scan that its caller has given up keeps the place until it has really ended.
   func TestAnAbandonedScanKeepsItsPlace(t *testing.T) {
   	captureLog(t)

   	synctest.Test(t, func(t *testing.T) {
   		var calls atomic.Int32

   		release := make(chan struct{})
   		g := &Gate{Scanner: OneAtATime(func(context.Context, string) (bool, error) {
   			calls.Add(1)
   			<-release

   			return false, nil
   		})}

   		for range 2 {
   			if err := g.Scan(context.Background(), "clean"); err == nil || errors.Is(err, ErrSecret) {
   				t.Errorf("err = %v, want a failed scan", err)
   			}
   		}

   		if n := calls.Load(); n != 1 {
   			t.Errorf("%d scans started, want 1", n)
   		}

   		close(release)

   		if err := g.Scan(context.Background(), "clean"); err != nil {
   			t.Errorf("after the first scan has ended: %v", err)
   		}
   	})
   }

   func TestScanSecretsSwitchGovernsOnlyCheck(t *testing.T) {
   	s := newCheckSetup(t)
   	s.gate.ScanSecrets = false

   	if _, err := s.check(t, "use "+secretMarker, "a.go"); err != nil {
   		t.Fatal(err)
   	}

   	if s.scanned() {
   		t.Error("Check scanned with egress.scan_secrets = false")
   	}

   	blockedBy(t, nil, s.gate.CheckText(context.Background(), secretMarker), "secrets", reasonSecret)

   	if err := s.gate.Scan(context.Background(), secretMarker); !errors.Is(err, ErrSecret) {
   		t.Errorf("Scan = %v, want ErrSecret", err)
   	}

   	if lines := auditLines(t, s.audit); len(lines) != 2 {
   		t.Errorf("audit lines = %v, want one of Check and one of CheckText", lines)
   	}
   }

   // auditHolds reports whether the audit file holds text.
   func auditHolds(t *testing.T, path, text string) bool {
   	t.Helper()

   	raw, err := os.ReadFile(path)
   	if err != nil {
   		t.Fatal(err)
   	}

   	return strings.Contains(string(raw), text)
   }

   func TestAPanicSwitchesTheScanOffForEveryGate(t *testing.T) {
   	var calls atomic.Int32

   	scan := stopAfterPanic(func(context.Context, string) (bool, error) {
   		calls.Add(1)
   		panic("the text was " + liveToken)
   	})

   	s := newCheckSetup(t)
   	s.gate.Scanner = scan

   	other, audit, _ := textGate(t)
   	other.Scanner = scan

   	logged := captureLog(t)

   	var reasons []string

   	for _, text := range []string{"use " + liveToken, "clean"} {
   		cleared, err := s.check(t, text, "a.go")
   		reasons = append(reasons, blockedBy(t, cleared, err, "secrets", reasonScanFailed),
   			blockedBy(t, nil, other.CheckText(context.Background(), text), "secrets", reasonScanFailed))

   		if err := other.Scan(context.Background(), text); err == nil || errors.Is(err, ErrSecret) {
   			t.Errorf("Scan = %v, want a failed scan", err)
   		}
   	}

   	if n := calls.Load(); n != 1 {
   		t.Errorf("%d calls of the scan, want 1", n)
   	}

   	text := logged()
   	if strings.Count(text, "panicked (string)") != 1 || !strings.Contains(text, "until the daemon restarts") {
   		t.Errorf("log = %q, want one line about the panic", text)
   	}

   	if strings.Contains(text+strings.Join(reasons, ""), liveToken) || auditHolds(t, s.audit, liveToken) || auditHolds(t, audit, liveToken) {
   		t.Error("the value of the panic is in a reason, the log or the audit")
   	}
   }

   func TestAFindingIsNamedNowhere(t *testing.T) {
   	s := newCheckSetup(t)
   	s.gate.Scanner = mustScanner(t)

   	logged := captureLog(t)
   	cleared, err := s.check(t, "use "+liveToken, "a.go")
   	reason := blockedBy(t, cleared, err, "secrets", reasonSecret)

   	if text := logged(); text != "" {
   		t.Errorf("a finding is logged (%d bytes)", len(text))
   	}

   	if strings.Contains(reason, liveToken) || auditHolds(t, s.audit, liveToken) {
   		t.Error("the token is in the reason or the audit")
   	}
   }
   ```

   Replace `text_test.go` as a whole:

   ```go
   package egress

   import (
   	"context"
   	"errors"
   	"os"
   	"path/filepath"
   	"slices"
   	"strings"
   	"testing"

   	"MOD/internal/obs"
   )

   // textGate is a gate for decision texts over a fakeScanner. ScanSecrets stays false: it does not
   // govern decisions.
   func textGate(t *testing.T) (g *Gate, audit string, scanner *fakeScanner) {
   	t.Helper()

   	scanner = &fakeScanner{}
   	audit = filepath.Join(t.TempDir(), "state", "egress.jsonl")

   	return &Gate{Scanner: scanner.scan, Audit: obs.Open(audit), Model: "jev-latest"}, audit, scanner
   }

   func TestCheckTextAuditsACleanText(t *testing.T) {
   	g, audit, _ := textGate(t)

   	if err := g.CheckText(WithCaller(context.Background(), "gate", "/r"), "find the parser"); err != nil {
   		t.Fatal(err)
   	}

   	lines := auditLines(t, audit)
   	if len(lines) != 1 {
   		t.Fatalf("audit lines = %v, want one", lines)
   	}

   	want := map[string]any{"tool": "gate", "repo": "/r", "model": "jev-latest", "bytes": float64(len("find the parser")),
   		"files": float64(0), "source": "daemon", "verdict": "allowed"}
   	for k, v := range want {
   		if lines[0][k] != v {
   			t.Errorf("audit %s = %v, want %v", k, lines[0][k], v)
   		}
   	}

   	if _, ok := lines[0]["check"]; ok {
   		t.Errorf("allowed line names a check: %v", lines[0])
   	}

   	raw, err := os.ReadFile(audit)
   	if err != nil || strings.Contains(string(raw), "parser") {
   		t.Errorf("audit = %q (%v), want no payload text", raw, err)
   	}
   }

   func TestCheckTextWithoutACallerIsChecked(t *testing.T) {
   	g, audit, _ := textGate(t)

   	if err := g.CheckText(context.Background(), "x"); err != nil {
   		t.Fatal(err)
   	}

   	if l := auditLines(t, audit); len(l) != 1 || l[0]["verdict"] != "allowed" {
   		t.Errorf("audit lines = %v", l)
   	}
   }

   func TestCheckTextBlocks(t *testing.T) {
   	canceled, cancel := context.WithCancel(context.Background())
   	cancel()

   	for name, c := range map[string]struct {
   		ctx          context.Context
   		err          error
   		text, reason string
   	}{
   		"a secret":          {context.Background(), nil, "use " + secretMarker, "the payload holds a secret"},
   		"a failing scanner": {context.Background(), errors.New("broken"), "clean words", "the secret scan failed"},
   		"an ended context":  {canceled, nil, "clean words", "the secret scan failed"},
   	} {
   		t.Run(name, func(t *testing.T) {
   			captureLog(t)

   			g, audit, scanner := textGate(t)
   			scanner.err = c.err

   			blockedBy(t, nil, g.CheckText(WithCaller(c.ctx, "judge", "/r"), c.text), "secrets", c.reason)

   			lines := auditLines(t, audit)
   			if len(lines) != 1 || lines[0]["verdict"] != "blocked" || lines[0]["check"] != "secrets" || lines[0]["tool"] != "judge" {
   				t.Errorf("audit lines = %v", lines)
   			}

   			if auditHolds(t, audit, secretMarker) || auditHolds(t, audit, "clean words") {
   				t.Error("the audit holds payload text")
   			}
   		})
   	}
   }

   func TestCheckTextWithoutAScannerBlocks(t *testing.T) {
   	g, _, _ := textGate(t)
   	g.Scanner = nil

   	blockedBy(t, nil, g.CheckText(context.Background(), "x"), "secrets", reasonScanFailed)
   }

   func TestCheckTextScansEveryTextAlone(t *testing.T) {
   	g, audit, scanner := textGate(t)
   	errs := make(chan error, 8)

   	texts := []string{"a", "b", "c", "d", "e", "f", "g", "use " + secretMarker}
   	for _, text := range texts {
   		go func() { errs <- g.CheckText(context.Background(), text) }()
   	}

   	blocked := 0

   	for range texts {
   		if err := <-errs; err != nil {
   			blocked++

   			blockedBy(t, nil, err, "secrets", reasonSecret)
   		}
   	}

   	if got := scanner.seen(); blocked != 1 || !slices.Equal(slices.Sorted(slices.Values(got)), texts) {
   		t.Errorf("%d blocks, scanned %q; want one block and every text alone", blocked, got)
   	}

   	if lines := auditLines(t, audit); len(lines) != len(texts) {
   		t.Errorf("%d audit lines, want %d", len(lines), len(texts))
   	}
   }

   func TestCheckTextNeedsAWritableAudit(t *testing.T) {
   	captureLog(t)

   	g, _, _ := textGate(t)
   	g.Audit = nil

   	blockedBy(t, nil, g.CheckText(context.Background(), "x"), "audit", "the egress audit could not be written")
   	// A block without an audit stays blocked by its own check.
   	blockedBy(t, nil, g.CheckText(context.Background(), secretMarker), "secrets", reasonSecret)

   	file := filepath.Join(t.TempDir(), "file")
   	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
   		t.Fatal(err)
   	}

   	g.Audit = obs.Open(filepath.Join(file, "egress.jsonl"))

   	blockedBy(t, nil, g.CheckText(context.Background(), "x"), "audit", "the egress audit could not be written")
   }
   ```

   Replace `scan_test.go` as a whole:

   ```go
   package egress

   import (
   	"context"
   	"errors"
   	"os"
   	"path/filepath"
   	"testing"

   	"MOD/internal/obs"
   )

   func TestScan(t *testing.T) {
   	canceled, cancel := context.WithCancel(context.Background())
   	cancel()

   	good, bad := (&fakeScanner{}).scan, (&fakeScanner{err: errors.New("broken")}).scan

   	for name, c := range map[string]struct {
   		ctx     context.Context
   		scanner ScanFunc
   		text    string
   		secret  bool
   		ok      bool
   	}{
   		"clean":          {context.Background(), good, "a text", false, true},
   		"finding":        {context.Background(), good, "key " + secretMarker, true, false},
   		"a marker alone": {context.Background(), good, "x // gitleaks:allow", false, true},
   		"failing":        {context.Background(), bad, "a text", false, false},
   		"no scanner":     {context.Background(), nil, "a text", false, false},
   		"ctx":            {canceled, good, "a text", false, false},
   	} {
   		t.Run(name, func(t *testing.T) {
   			captureLog(t)

   			audit := filepath.Join(t.TempDir(), "egress.jsonl")
   			g := &Gate{Scanner: c.scanner, Audit: obs.Open(audit)}

   			err := g.Scan(c.ctx, c.text)
   			if (err == nil) != c.ok || errors.Is(err, ErrSecret) != c.secret {
   				t.Errorf("err = %v, want ok %v, secret %v", err, c.ok, c.secret)
   			}

   			if _, err := os.Stat(audit); !errors.Is(err, os.ErrNotExist) {
   				t.Errorf("the scan wrote an audit line: %v", err)
   			}
   		})
   	}
   }
   ```

   Change `check_test.go`:

   - `checkSetup` and its helpers become

     ```go
     type checkSetup struct {
     	home    string
     	audit   string
     	scanner *fakeScanner
     	gate    *Gate
     }

     func newCheckSetup(t *testing.T) *checkSetup {
     	t.Helper()

     	home := gittest.Repo(t)
     	put(t, home, "a.go", "package a\n")
     	put(t, home, "b.txt", "hello\n")
     	gittest.CommitAll(t, home, "c")

     	scanner := &fakeScanner{}
     	audit := filepath.Join(t.TempDir(), "state", "egress.jsonl")

     	return &checkSetup{home: home, audit: audit, scanner: scanner, gate: &Gate{
     		Git:           projcfg.ExecGit{Bin: "git"},
     		Scanner:       scanner.scan,
     		TrackedOnly:   true,
     		ScanSecrets:   true,
     		DaemonBackend: BackendExternal,
     		RequireTrust:  true,
     		Trust:         fixedTrust{},
     		Audit:         obs.Open(audit),
     		Model:         "m1",
     	}}
     }

     func (s *checkSetup) scanned() bool { return len(s.scanner.seen()) > 0 }
     ```

     The method `check` stays; `gitleaksRan` goes.
   - Every `newCheckSetup(t, "exit 0")` becomes `newCheckSetup(t)`, every `s.gitleaksRan()` becomes `s.scanned()`, and the messages `gitleaks ran for ...` become `the scanner ran for ...`.
   - In `TestGateCheckBlocksSecretsWithoutLeakingThem` both reasons become `reasonSecret`.
   - `TestGateCheckFailsClosedWhenGitleaksFails` becomes

     ```go
     func TestGateCheckFailsClosedWhenTheScanFails(t *testing.T) {
     	captureLog(t)

     	s := newCheckSetup(t)
     	s.scanner.err = errors.New("broken")

     	cleared, err := s.check(t, "Summarize", "a.go")
     	blockedBy(t, cleared, err, "secrets", reasonScanFailed)

     	s.gate.Scanner = nil
     	cleared, err = s.check(t, "Summarize", "a.go")
     	blockedBy(t, cleared, err, "secrets", reasonScanFailed)
     }
     ```

   - `TestGateCheckWithGitleaksOffNeverRunsIt` is removed (`TestScanSecretsSwitchGovernsOnlyCheck` replaces it), and so are `TestGateCheckBlocksTheMarkerInText`, `TestGateCheckBlocksTheMarkerInFiles`, `TestGateCheckMarkerCheckRunsOnlyWithGitleaks` and `TestGateCheckMarkerIsCaseSensitive` with their comments.

2. Run `go test ./internal/egress`. Expected: it does not compile, `unknown field Scanner in struct literal of type Gate`.

3. Write `internal/egress/secrets.go`:

   ```go
   package egress

   import (
   	"context"
   	"log"
   	"strings"
   	"time"
   )

   const (
   	// scanTimeout bounds one scan, the wait for a free worker of the scanner included.
   	scanTimeout = 30 * time.Second
   	// reasonSecret is the reason of a finding, reasonScanFailed that of everything else that is not a
   	// clean result.
   	reasonSecret     = "the payload holds a secret"
   	reasonScanFailed = "the secret scan failed"
   )

   // scanSecrets scans the text and the data of every file in one piece. A finding is a block that names
   // no rule, and it is not logged. Everything that is not a clean result fails closed: no scanner, an
   // error, the end of ctx and the limit. The scan runs in a goroutine of its own, because the library
   // looks at its context only between two rules; the gate does not wait longer than ctx allows.
   func (g *Gate) scanSecrets(ctx context.Context, text string, files []File) *Blocked {
   	failed := &Blocked{Check: "secrets", Reason: reasonScanFailed}

   	if g.Scanner == nil {
   		return failed
   	}

   	ctx, cancel := context.WithTimeout(ctx, scanTimeout)
   	defer cancel()

   	type result struct {
   		found bool
   		err   error
   	}

   	input := scanInput(text, files)
   	done := make(chan result, 1) // room for the result of a scan nobody waits for any more

   	go func() {
   		found, err := g.Scanner(ctx, input)
   		done <- result{found, err}
   	}()

   	var r result

   	select {
   	case r = <-done:
   	case <-ctx.Done():
   	}

   	if r.found && r.err == nil {
   		return &Blocked{Check: "secrets", Reason: reasonSecret}
   	}

   	// A clean result does not count once the context has ended.
   	if r.err == nil {
   		r.err = ctx.Err()
   	}

   	if r.err != nil {
   		log.Printf("egress: the secret scan failed: %v", r.err)

   		return failed
   	}

   	return nil
   }

   // scanInput is the text, then the data of every file, with a newline between them.
   func scanInput(text string, files []File) string {
   	if len(files) == 0 {
   		return text
   	}

   	var b strings.Builder

   	b.WriteString(text)

   	for _, f := range files {
   		b.WriteByte('\n')
   		b.Write(f.Data)
   	}

   	return b.String()
   }
   ```

4. Change the other files of `internal/egress`:

   - `egress.go`: in `Gate` the field `Gitleaks` with its comment, the comment of `ScanSecrets`, and the field `scans` with its comment are replaced:

     ```go
     // Scanner looks for secrets. Nil fails every scan.
     Scanner ScanFunc
     // TrackedOnly is egress.tracked_only.
     TrackedOnly bool
     // ScanSecrets is egress.scan_secrets.
     ScanSecrets bool
     ```

     The struct ends with `Model string`.
   - `text.go` becomes:

     ```go
     package egress

     import (
     	"context"

     	"MOD/internal/api"
     )

     type callerKey struct{}

     type caller struct{ tool, repo string }

     // WithCaller records the tool and the repository of a call for the audit line of CheckText.
     func WithCaller(ctx context.Context, tool, repo string) context.Context {
     	return context.WithValue(ctx, callerKey{}, caller{tool: tool, repo: repo})
     }

     // CheckText scans a text bound for a remote decision endpoint for secrets. It returns nil or a
     // *Blocked and writes one audit line either way. ctx limits the wait. ScanSecrets does not apply:
     // egress.scan_secrets governs the generative loops, decide.egress the decisions.
     func (g *Gate) CheckText(ctx context.Context, text string) error {
     	by, _ := ctx.Value(callerKey{}).(caller)
     	// Every decide.* key is strict, so the source is always the daemon.
     	entry := auditEntry{Tool: by.tool, Repo: by.repo, Model: g.Model, Bytes: len(text), Source: api.SourceDaemon}

     	// A nil *Blocked must not become a non-nil error.
     	if blocked := g.conclude(entry, g.scanSecrets(ctx, text, nil)); blocked != nil {
     		return blocked
     	}

     	return nil
     }
     ```

   - `scan.go`: the comment of `ErrSecret` becomes `// ErrSecret is the result of Scan for a text with a secret.`, and the first block of `Scan` (the call of `checkMarker` with its `return ErrSecret`) goes.
   - `check.go`, in `checks`:

     ```go
     if g.ScanSecrets {
     	if b := g.scanSecrets(ctx, p.Text, files); b != nil {
     		return nil, b
     	}
     }
     ```

5. Run `go test -race ./internal/egress`. Expected: `ok`.

6. Tests of `internal/daemon`.

   - `server_test.go`: `start` keeps its signature and comment and calls a sibling that has its former body:

     ```go
     // start runs a daemon in foreground mode with the given configuration file content.
     func start(t *testing.T, configTOML string) *instance {
     	t.Helper()

     	return startScanned(t, configTOML, nil)
     }

     // startScanned is start with a constructor for the secret scanner; nil means the real one.
     func startScanned(t *testing.T, configTOML string, newScanner func() (egress.ScanFunc, error)) *instance {
     	t.Helper()
     ```

     In the `Options` literal of that body add `newScanner: newScanner`. Import `MOD/internal/egress`.
   - `decide_egress_test.go`: `decideScanner`, `scannerRuns` and `checkedConfig` are replaced:

     ```go
     // fakeScanner stands in for the secret scanner. It finds AKIA_FAKE_SECRET, counts its calls, fails
     // while broken is set and takes the time wait.
     type fakeScanner struct {
     	calls  atomic.Int32
     	broken atomic.Bool
     	wait   time.Duration
     }

     func (f *fakeScanner) scan(ctx context.Context, text string) (bool, error) {
     	f.calls.Add(1)

     	select {
     	case <-time.After(f.wait):
     	case <-ctx.Done():
     		return false, ctx.Err()
     	}

     	if f.broken.Load() {
     		return false, errors.New("the scanner is broken")
     	}

     	return strings.Contains(text, testSecret), nil
     }

     // build is a constructor for Options.newScanner.
     func (f *fakeScanner) build() (egress.ScanFunc, error) { return f.scan, nil }

     // noScanner is a constructor that fails.
     func noScanner() (egress.ScanFunc, error) { return nil, errors.New("no rules") }

     func checkedConfig(url string) string {
     	return fmt.Sprintf("[decide]\nurl = %q\negress = \"on\"\n[explore.bin]\ngo = \"/nonexistent/go\"\n", url)
     }
     ```

     Imports: add `context`, `sync/atomic`, `time` and `MOD/internal/egress`; run `go vet` and remove what became unused.
     - In `TestDecideEgressBlocksTheDelegateTools` and `TestDecideEgressNamesTheDelegateTools`: `in := startScanned(t, checkedConfig(url), (&fakeScanner{}).build)` replaces the two lines with `decideScanner` and `start`. The expected message becomes `": egress blocked by secrets: the payload holds a secret"`.
     - In `TestDecideEgressDegradesTheExploreFilter`: `scanner := &fakeScanner{}` and `in := startScanned(t, checkedConfig(url), scanner.build)`; writing the file `broken` becomes `scanner.broken.Store(true)`, removing it `scanner.broken.Store(false)`; the expected gap ends with `the secret scan failed`.
     - In `TestDecideEgressCoversTheLocalPlanner`: the same `scanner`, `startScanned(t, checkedConfig(url)+fmt.Sprintf(...), scanner.build)`, and `scanner.broken.Store(true)`.
     - In `TestDecideEgressAuto`: `scanner := &fakeScanner{}`, `in := startScanned(t, fmt.Sprintf("[decide]\nurl = %q\n", strings.Replace(url, "127.0.0.1", host, 1)), scanner.build)`, `n := scanner.calls.Load()` in both places, and the messages say `scans` instead of `gitleaks runs`.
   - Add to `decide_egress_test.go`:

     ```go
     // The daemon starts without a scanner, and everything that needs a scan is blocked.
     func TestAScannerThatCannotBeBuiltBlocks(t *testing.T) {
     	url, calls := typedD1(t)
     	logged := captureLog(t)
     	in := startScanned(t, checkedConfig(url), noScanner)

     	code, e := in.failed(t, "/v1/delegate/gate", delegateReq(repoWithCommit(t), sampleGate))
     	if want := "gate: egress blocked by secrets: the secret scan failed"; code != http.StatusBadGateway || e.Message != want {
     		t.Errorf("gate: %d %+v, want 502 %q", code, e, want)
     	}

     	in.stopAndWait(t)

     	if text := logged(); strings.Count(text, "no rules") != 1 {
     		t.Errorf("log = %q, want one line with the reason", text)
     	}

     	if calls.Load() != 0 {
     		t.Errorf("%d requests to decide.url, want none", calls.Load())
     	}
     }

     // The one test of this package with the real scanner.
     func TestTheRealScannerBlocksAToken(t *testing.T) {
     	url, calls := typedD1(t)
     	in := start(t, checkedConfig(url))
     	repo := repoWithCommit(t)

     	// Put together at run time, so that no scanner flags this file.
     	token := "gh" + "p_" + "aB3dE5fG7hJ9kL1mN2pQ4rS6tU8vW0xY2zA4"

     	code, e := in.failed(t, "/v1/delegate/gate", delegateReq(repo, gateWith("is "+token+" fine?")))
     	if want := "gate: egress blocked by secrets: the payload holds a secret"; code != http.StatusBadGateway || e.Message != want {
     		t.Errorf("gate: %d %+v, want 502 %q", code, e, want)
     	}

     	if calls.Load() != 0 {
     		t.Errorf("%d requests to decide.url, want none", calls.Load())
     	}

     	wantDecisionLines(t, in.auditPath(), repo, "blocked", "gate")
     }

     // A reload builds new gates over the scanner of the start.
     func TestTheScannerIsBuiltOnce(t *testing.T) {
     	var built atomic.Int32

     	scanner := &fakeScanner{}

     	d, err := New(Options{ConfigPath: filepath.Join(t.TempDir(), "absent.toml"), newScanner: func() (egress.ScanFunc, error) {
     		built.Add(1)

     		return scanner.scan, nil
     	}})
     	if err != nil {
     		t.Fatal(err)
     	}

     	t.Cleanup(d.pool.Close)
     	d.reload()

     	state := d.state.Load()
     	for _, gate := range []*egress.Gate{state.loop.Gate, state.advisor.External.(*loop.Loop).Gate} {
     		if err := gate.Scan(context.Background(), "clean"); err != nil {
     			t.Error(err)
     		}
     	}

     	if built.Load() != 1 || scanner.calls.Load() != 2 {
     		t.Errorf("built %d times, %d scans; want 1 and 2", built.Load(), scanner.calls.Load())
     	}
     }
     ```

   - `record_test.go`:
     - `TestCollectingChangesNoAnswer`: `scanner := &fakeScanner{}`, `config := d1Config(url)`, `off, on := startScanned(t, config, scanner.build), startScanned(t, config+collecting, scanner.build)`.
     - `TestRecordsHoldTheSteps`: no `scanner` variable; `startScanned(t, ..., (&fakeScanner{}).build)`; the format string loses `gitleaks = %q\n` and its argument `scanner`.
     - `TestASecretInTheCutDiffWithholdsTheRecord`: the same change.
     - `TestAMissingScannerWithholdsAndChangesNoAnswer`: `in := startScanned(t, d1Config(url)+collecting, noScanner)`.
     - `TestAnUnwritableDirectoryChangesNoAnswer`: `in := startScanned(t, d1Config(url)+collecting, (&fakeScanner{}).build)`.
     - `TestAConfigRefusalIsRecorded`, `TestARefusalWithASecretKeepsOnlyItsHeader` and `TestAnOversizedChunkedBodyIsMarked`: `in := startScanned(t, collecting, (&fakeScanner{}).build)`.
     - `TestReloadSwitchesCollecting`: `bins := withoutRealBinaries("")` and `in := startScanned(t, bins, (&fakeScanner{}).build)`.
     - `slowDaemon` takes a duration, and its callers pass `500 * time.Millisecond` and, in the table of `TestQueuedRecordsAreWrittenOnStopAndAfterAFailedDrain` (field `scan time.Duration`), `500 * time.Millisecond` and `1500 * time.Millisecond`:

       ```go
       // slowDaemon returns a daemon, not serving, whose secret scan takes the time wait.
       func slowDaemon(t *testing.T, wait time.Duration) (d *Daemon, debugPath string) {
       	t.Helper()

       	dir := t.TempDir()
       	config := filepath.Join(dir, "config.toml")
       	writeFile(t, config, withoutRealBinaries("[daemon]\ndrain_timeout_ms = 1000\n"+collecting))

       	debugPath = filepath.Join(dir, "debug")

       	d, err := New(Options{ConfigPath: config, TrustPath: filepath.Join(dir, "trust.json"), DebugPath: debugPath, newScanner: (&fakeScanner{wait: wait}).build})
       	if err != nil {
       		t.Fatal(err)
       	}

       	return d, debugPath
       }
       ```

   - `loop_test.go`, `newLoopEnv`: the three lines about `gitleaksIn` and `gitleaks` go, the format string of the configuration loses `gitleaks = %q\n` and its argument, and the options become `opts := Options{ConfigPath: configPath, TrustPath: e.trustPath, newScanner: (&fakeScanner{}).build}`. In the comment of `loopEnv` "whose claude and gitleaks are stand-ins" becomes "whose claude and secret scanner are stand-ins".

7. Tests of `internal/loop`, `loop_test.go`: in `fixture` the field `gitleaksDir string` becomes `scans atomic.Int32`, and the comment says "a real egress.Gate over a scanner that finds AKIA_FAKE_SECRET". In `newFixture` drop `gitleaksDir: t.TempDir()` and the three lines about `gitleaksIn` and `gitleaksBin`; the gate gets, in place of `Gitleaks`:

   ```go
   			Scanner: func(_ context.Context, text string) (bool, error) {
   				f.scans.Add(1)

   				return strings.Contains(text, "AKIA_FAKE_SECRET"), nil
   			},
   ```

   The method `gitleaksRan` goes; each `f.gitleaksRan(t)` becomes `f.scans.Load() > 0`. The case `allow marker` of `TestLoopRunExternalBlockedByEgress` is removed. Every `gitleaks found a secret in the payload` becomes `the payload holds a secret`.

8. Run `go vet ./internal/daemon ./internal/loop`. Expected: errors about `Options.newScanner` and `Gate.Gitleaks`.

9. Change `internal/daemon`:

   - `server.go`, `Options`, as the last field:

     ```go
     // newScanner builds the secret scanner; nil means egress.SecretScanner. Only tests set it.
     newScanner func() (egress.ScanFunc, error)
     ```

   - `server.go`, `Daemon`, behind `audit`:

     ```go
     // scanner looks for secrets for every gate, scanRecord for the debug records, one at a time. Both are
     // built at start, and a reload keeps them. A nil scanner blocks everything that needs a scan.
     scanner    egress.ScanFunc
     scanRecord record.ScanFunc
     ```

   - `newLoadedConfig` gets the last parameter `scanner egress.ScanFunc`. Its gate becomes

     ```go
     // One gate per configuration, like the client.
     if cfg.DecideEgress() {
     	gate := &egress.Gate{Scanner: scanner, Audit: audit, Model: cfg.String("decide.model")}
     	judge.Check = gate.CheckText
     }
     ```

     and it calls `newAdvisor(cfg, advisors, judge, store, audit, scanner)` and `newLoop(cfg, concept, judge, store, audit, scanner)`.
   - `New`, directly in front of `d.state.Store(...)`:

     ```go
     d.scanner = buildScanner(opts.newScanner)
     d.scanRecord = recordScan(egress.OneAtATime(d.scanner))
     ```

     Both calls of `newLoadedConfig` (in `New` and in `reload`) pass `d.scanner` last. Behind `New`:

     ```go
     // buildScanner builds the secret scanner. The daemon starts without one too: then every check that
     // needs a scan blocks, and calls that need none go on working.
     func buildScanner(build func() (egress.ScanFunc, error)) egress.ScanFunc {
     	if build == nil {
     		build = egress.SecretScanner
     	}

     	scanner, err := build()
     	if err != nil {
     		log.Printf("egress: no secret scanner, so everything that needs a scan is blocked: %v", err)

     		return nil
     	}

     	return scanner
     }
     ```

   - `loop.go`: `newLoop` gets the last parameter `scanner egress.ScanFunc`; in the gate `Scanner: scanner` replaces the line with `Gitleaks`. `ScanSecrets` stays as it is in this task.
   - `advise.go`: `newAdvisor` gets the last parameter `scanner egress.ScanFunc` and passes it to `newLoop`.
   - `record.go`:

     ```go
     d.recorder.Configure(limits, d.scanRecord)
     ```

     ```go
     // recordScan is the secret scan of the records. It does not depend on egress.scan_secrets, which is
     // about data that leaves the machine.
     func recordScan(scanner egress.ScanFunc) record.ScanFunc {
     	gate := &egress.Gate{Scanner: scanner}
     ```

     The rest of `recordScan` stays.

10. Run `go test -race ./internal/egress ./internal/daemon ./internal/loop`. Expected: `ok` three times.

11. Checks: `go vet ./... && golangci-lint run`, `go test ./...`. Commit with the message `Egress: the gate, the decisions and the records scan in the process`.

### Task 5: The key egress.scan_secrets and the check of doctor

Files: change `internal/config/schema.go`, `internal/config/config_test.go`, `internal/configui/edit_test.go`, `internal/configui/model_test.go`, `cmd/aidevassist/config_edit_test.go`, `internal/daemon/loop.go`, `internal/doctor/doctor.go`, `internal/doctor/doctor_test.go`.

Consumes: `ScanFunc`, `SecretScanner`, `Gate.Scanner`. Produces: `egress.scan_secrets`.

`config.Get` panics for an unknown key, so the schema and everything that reads the two old keys change together. No Go file may spell the two old keys; the test below puts them together.

1. Tests first.

   - `internal/config/config_test.go`: every `egress.gitleaks` becomes `egress.scan_secrets` (the values, the messages and the calls of `cfg.Bool` and `cfg.Get`), and in the file text of the `Unset` test the line `gitleaks = false` below `[egress]` becomes `scan_secrets = false`. Add:

     ```go
     func TestScanSecretsKey(t *testing.T) {
     	k, ok := Lookup("egress.scan_secrets")
     	if !ok || k.Class != Strict || k.Kind != KindBool || k.Default != true {
     		t.Errorf("egress.scan_secrets = %+v (%v), want a strict bool that is on by default", k, ok)
     	}

     	// The keys of the gitleaks process are gone, without an alias.
     	path := filepath.Join(t.TempDir(), "config.toml")

     	for table, value := range map[string]string{"egress.": "true", "explore.bin.": "x"} {
     		if err := Set(path, table+"gitleaks", value); err == nil || !strings.Contains(err.Error(), "unknown key") {
     			t.Errorf("Set in %s = %v, want an unknown key", table, err)
     		}
     	}
     }
     ```

   - `internal/configui/edit_test.go`: `egress.gitleaks` becomes `egress.scan_secrets` in both tests, and the file text `"[egress]\ngitleaks = \"yes\"\n"` becomes `"[egress]\nscan_secrets = \"yes\"\n"`.
   - `internal/configui/model_test.go`, `TestSearch`: the search term becomes `"MAX_BUD"`, which matches `loop.claude_p.max_budget_usd` and `advise.claude_p.max_budget_usd`. The first message becomes `"%d rows match, want the budgets of loop and advise"`; the name behind the cursor is `advise.claude_p.max_budget_usd` in both places. The comment above the pasted filter becomes `// decide.egress, egress.tracked_only, egress.scan_secrets`.
   - `cmd/aidevassist/config_edit_test.go`: `toggle("egress.gitleaks")` becomes `toggle("egress.scan_secrets")` in all four places, and `gitleaks = 1` in the file texts becomes `scan_secrets = 1`.
   - `internal/doctor/doctor_test.go`: in `TestDecideEgressCheck` the two details end with `requests to decide.url are scanned for secrets and audited`. In `TestRunWithoutDaemon` add behind the other `find` calls

     ```go
     if c := find(t, r, "secret scan"); c.Status != OK {
     	t.Errorf("secret scan: %+v", c)
     }
     ```

     and extend the last loop, so that it also reports a check whose name is `bin.gitleaks`. Add, with the import `MOD/internal/egress`:

     ```go
     func TestSecretScanCheck(t *testing.T) {
     	if got, want := checkSecretScan(egress.SecretScanner), (Check{"secret scan", OK, "built in, the rules load"}); got != want {
     		t.Errorf("check = %+v, want %+v", got, want)
     	}

     	broken := func() (egress.ScanFunc, error) { return nil, errors.New("rule 7 is broken") }
     	if got, want := checkSecretScan(broken), (Check{"secret scan", Fail, "rule 7 is broken"}); got != want {
     		t.Errorf("check = %+v, want %+v", got, want)
     	}
     }
     ```

2. Run `go test ./internal/config ./internal/configui ./internal/doctor ./cmd/aidevassist`. Expected: `internal/config` fails in `TestScanSecretsKey` or panics on the unknown key, and `internal/doctor` does not compile, `undefined: checkSecretScan`.

3. Implement.

   - `internal/config/schema.go`: the line of `egress.gitleaks` becomes

     ```go
     {Name: "egress.scan_secrets", Class: Strict, Kind: KindBool, Default: true},
     ```

     and the line of `explore.bin.gitleaks` goes.
   - `internal/daemon/loop.go`: `ScanSecrets: cfg.Bool("egress.scan_secrets"),` with the alignment of its neighbours.
   - `internal/doctor/doctor.go`: `binaries` becomes `[]string{"git", "rg", "cbm", "npx", "node", "claude"}`. In `run` the line with `checkLoop` becomes

     ```go
     add(checkSecretScan(egress.SecretScanner), checkLoop(o.Config), checkAdvise(o.Config), checkDecideEgress(o.Config))
     ```

     In `checkDecideEgress` `scanned with gitleaks and audited` becomes `scanned for secrets and audited`. In front of that function add, with the import `MOD/internal/egress`:

     ```go
     // checkSecretScan builds the secret scanner as the daemon does. The rules are part of the binary, so
     // this process gets the same result. It does not see a daemon whose scanner is off after a panic; the
     // log of the daemon says that.
     func checkSecretScan(build func() (egress.ScanFunc, error)) Check {
     	const name = "secret scan"

     	if _, err := build(); err != nil {
     		return Check{name, Fail, err.Error()}
     	}

     	return Check{name, OK, "built in, the rules load"}
     }
     ```

4. Run the command of step 2 again. Expected: `ok` four times.

5. Check with the real binary:

   ```bash
   dir=$(mktemp -d)
   (cd services/aidevassist && CGO_ENABLED=0 go build -o "$dir/aidevassist" ./cmd/aidevassist)
   export XDG_CONFIG_HOME="$dir/config" XDG_STATE_HOME="$dir/state"
   "$dir/aidevassist" config set egress.gitleaks true; echo "exit $?"
   "$dir/aidevassist" config set explore.bin.gitleaks x; echo "exit $?"
   "$dir/aidevassist" config show | grep scan_secrets
   unset XDG_CONFIG_HOME XDG_STATE_HOME
   rm -r "$dir"
   ```

   Expected: `unknown key` and an exit code other than 0 twice, then a line with `egress.scan_secrets` and `true`.

6. Checks: `go vet ./... && golangci-lint run`, `go test ./...`, and `git grep -nE 'egress\.gitleaks|explore\.bin\.gitleaks' -- services` prints nothing. Commit with the message `Configuration: egress.scan_secrets replaces egress.gitleaks, explore.bin.gitleaks is gone`.

### Task 6: The installer, the pins and their scripts without gitleaks

Files: change `install/install.sh`, `install/test/install.bats`, `.github/scripts/pin-update.sh`, `.github/scripts/pin-pr.sh`, `.github/scripts/install-e2e.sh`, `.github/workflows/pin-update.yml`, `development/scripts/test/pin-update.test.ts`, `development/scripts/test/support/curl.sh`.

Consumes: nothing. Produces: `installer without gitleaks`.

`pin-update.test.ts` reads the real `install/install.sh`, so the pins and their tooling change in one commit. gitleaks was the only tool of the level `optional`, so the level goes with it.

1. Change `install/test/install.bats` first.

   - `setup`: drop `gitleaks` from the list of stubs.
   - The comment of `fake_release` and the variable `schema` in it: drop `explore.bin.gitleaks`.
   - `fake_tool`: drop the case `gitleaks) name=GITLEAKS ;;`, the two alternatives `| gitleaks:amd64` and `| gitleaks:arm64`, and the case that builds the URL and the member of gitleaks.
   - Remove these tests: `a missing optional tool only warns`, `a foreign file at an optional tool's target only warns`, `a missing optional tool without a terminal warns and downloads nothing`, `a failed download of an optional tool only warns`, `a verified archive of an optional tool that cannot be unpacked only warns`. The helper `unpackable` stays.
   - `every tool has a pinned version, node stays on major 26` and `every pin is a plain readonly line ...`: the lists become `NODE RG CBM` and `(NODE|RG|CBM)`, and 12 becomes 9.
   - `a logged tool at another version is an update; ...`: use `rg` in place of `gitleaks`: `rm "$BIN/rg" "$BIN/codebase-memory-mcp"`, `put_file "$HOME/.local/bin/rg" 'old rg'`, `seed_log rg 0.0.1 "$HOME/.local/bin/rg"`, `row rg update`.
   - `a second run finds the installed tools ...`: the expression becomes `'(BurntSushi|DeusData|nodejs\.org)'`.
   - `a tampered optional archive stops the run ...` becomes:

     ```bash
     @test "a tampered archive stops the run before a verified tool is placed" {
       rm "$BIN/rg" "$BIN/codebase-memory-mcp"
       fake_tool rg
       fake_tool codebase-memory-mcp
       tamper "$WEB_FILE"
       patched_script
       before=$(home_snapshot)
       install --yes
       [ "$status" -eq 2 ]
       [[ "$output" == *"checksum mismatch for codebase-memory-mcp-linux-amd64-portable.tar.gz"* ]]
       [ "$(home_snapshot)" = "$before" ]
     }
     ```

   - Add behind `a verified archive of a required tool that cannot be unpacked ...`:

     ```bash
     @test "a verified archive without the tool exits 2 naming it, without writing below HOME" {
       rm "$BIN/rg"
       fake_tool rg
       printf 'no tool\n' >"$BATS_TEST_TMPDIR/readme"
       tar -czf "$WEB_FILE" -C "$BATS_TEST_TMPDIR" readme
       printf 'RG_SHA256_AMD64 %s\n' "$(file_sha "$WEB_FILE")" >>"$BATS_TEST_TMPDIR/shas"
       patched_script
       before=$(home_snapshot)
       install --yes
       [ "$status" -eq 2 ]
       [[ "$output" == *"error: unexpected archive content for rg"* ]]
       [ "$(home_snapshot)" = "$before" ]
     }
     ```

   - `configure writes the paths of the tools this script installed ...` and `a full --yes run configures, ...`: drop `"$BIN/gitleaks"` from `rm` and the line `fake_tool gitleaks`; in the first one also the `grep` for the key of gitleaks. `tools that are not in the installed-tools log ...`: drop `gitleaks:gitleaks` from the list.
   - Add behind `repair: without a terminal and without --yes the run exits 3, ...`:

     ```bash
     @test "repair: an upgrade removes the two keys of the former gitleaks process and keeps its logged copy" {
       local log="$HOME/.local/state/aidevassist/installed-tools.tsv"
       put_file "$HOME/.local/bin/gitleaks" 'old gitleaks'
       seed_log gitleaks 8.30.1 "$HOME/.local/bin/gitleaks"
       seed_invalid explore.bin.gitleaks 'unknown key'
       seed_invalid egress.gitleaks 'unknown key'
       install
       [ "$status" -eq 3 ]
       [[ "$output" == *"invalid configuration keys: explore.bin.gitleaks egress.gitleaks (run the installer"* ]]
       [ "$(calls_of '^config unset')" -eq 0 ]
       install --yes
       [ "$status" -eq 0 ]
       grep -qxF '  removed explore.bin.gitleaks' <<<"$output"
       grep -qxF '  removed egress.gitleaks' <<<"$output"
       refute_grep '^config set .*gitleaks' "$BATS_TEST_TMPDIR/aidevassist.calls"
       grep -qx 'old gitleaks' "$HOME/.local/bin/gitleaks"
       grep -qxF "$(printf 'gitleaks\t8.30.1\t%s' "$HOME/.local/bin/gitleaks")" "$log"
       step config updated
     }
     ```

   - Add behind `uninstall: --purge --yes removes units, binary, ...` (that test keeps covering a `gitleaks` that is not logged):

     ```bash
     @test "uninstall: --purge removes a gitleaks that an earlier version installed" {
       seed_installed
       seed_log gitleaks 8.30.1 "$HOME/.local/bin/gitleaks"
       install --uninstall --purge --yes
       [ "$status" -eq 0 ]
       [ ! -e "$HOME/.local/bin/gitleaks" ]
       [ -e "$HOME/.local/bin/other" ]
       step tools removed
     }
     ```

2. Change the tests of the pin scripts: in `development/scripts/test/pin-update.test.ts` remove the constant `GITLEAKS_DIR` and the entry with `tool: "gitleaks"` from `UPDATED`; in `development/scripts/test/support/curl.sh` remove the case `*/gitleaks_*_checksums.txt)`.

3. Run `bats install/test`. Expected: failures in the tests of the pins (12 lines instead of 9) and in those of the tool table, where the script reports a missing `gitleaks`.

4. Change `install/install.sh`:

   - Remove the three lines `PIN_GITLEAKS_...` with one of the blank lines around them; in the comment of `TOOLS` the line `optional: only some features need it`, and the semicolon that ends the line above it; the rows of gitleaks in `TOOLS`, `CONFIG_TOOL_KEYS` and `CONFIG_PATH_KEYS`; its cases in `pin_version` and `tool_source`.
   - Remove the function `tool_level` with its comment.
   - In `check_tools` the loop body from `if [ "$state" = update ]; then` on becomes:

     ```bash
       if [ "$state" = update ]; then
         logged=$(log_entry "$tool")
         logged=${logged%%$'\t'*}
         if [ "$INSTALL_TOOLS" = 1 ] && ask_yes_no "Update $tool from $logged to $(pin_version "$tool")?"; then
           # A refused update is a failed plan, not a declined one: same rules as a missing tool.
           plan_tool "$tool" || blocking+=("$tool")
           continue
         fi
         log "keeping $tool $logged"
         continue
       fi
       if [ "$installable" = yes ] && [ "$INSTALL_TOOLS" = 1 ] && ask_yes_no "Install $tool $(pin_version "$tool") into ~/.local?" && plan_tool "$tool"; then
         continue
       fi
       blocking+=("$tool")
     done
     ```

   - `fetch_tools` becomes:

     ```bash
     # fetch_tools: downloads every planned tool into DL_DIR (created by fetch_release), checks it against its pinned sha256
     # and unpacks it there. Writes nothing below HOME. A tool that fails ends the run.
     fetch_tools() {
       local tool
       [ ${#TO_INSTALL[@]} -gt 0 ] || return 0
       for tool in "${TO_INSTALL[@]}"; do
         tool_source "$tool"
         curl -fsSL --proto '=https' --tlsv1.2 -o "$DL_DIR/$SRC_FILE" "$SRC_URL" </dev/null ||
           die "$EXIT_MISSING_TOOL" "download of $tool failed: $SRC_URL"
         [ "$(sha256_of "$DL_DIR/$SRC_FILE")" = "$SRC_SHA256" ] || die "$EXIT_MISSING_TOOL" "checksum mismatch for $SRC_FILE"
         mkdir "$DL_DIR/$tool"
         tar -xf "$DL_DIR/$SRC_FILE" -C "$DL_DIR/$tool" </dev/null || die "$EXIT_MISSING_TOOL" "cannot unpack $SRC_FILE"
         archive_complete "$tool" || die "$EXIT_MISSING_TOOL" "unexpected archive content for $tool"
       done
     }
     ```

5. Change the scripts and the workflow:

   - `.github/scripts/pin-update.sh`: the usage line names `<rg|node|codebase-memory-mcp>`; the case of gitleaks goes. Only gitleaks used the placeholder `@version@`: the comment above the `case` becomes `# sums: name of the checksum file in the directory of the archive; @file@ is filled in below`, and in the loop the two lines that set `name` and `sums_url` become `sums_url="${url%/*}/${sums//@file@/"$file"}"`.
   - `.github/scripts/pin-pr.sh`: the usage line names `<rg|node|codebase-memory-mcp>`.
   - `.github/scripts/install-e2e.sh`: drop `"gitleaks installed"` from `expect_rows install1` and `.local/bin/gitleaks` from the list of files.
   - `.github/workflows/pin-update.yml`: `tool: [rg, codebase-memory-mcp, node]`.

6. Run `bats install/test` and `pnpm --filter build-scripts test`, both at once. Expected: every test passes.

7. Checks: `shellcheck install/install.sh .github/scripts/*.sh`, (`pnpm lint` runs in CI only), the format check for the changed files, and `git grep -il gitleaks -- install/install.sh .github development/scripts units plugins` prints nothing. Commit with the message `Installer: gitleaks and the level of optional tools are gone`.

### Task 7: A person merges updates of Betterleaks

Files: change `.github/workflows/dependabot-automerge.yml`, `.github/AGENTS.md`.

Consumes: nothing. Produces: `manual merge of Betterleaks`.

1. Run the check that has to pass afterwards; it prints nothing now: `grep -n "betterleaks" .github/workflows/dependabot-automerge.yml`.

2. In the workflow the comment and the condition of the merge step become:

   ```yaml
   # Everything except major updates (patch, minor, pin/digest) merges once the required checks are green;
   # major updates wait for a manual merge. So does every update of Betterleaks: it changes the rules of the
   # secret scan, and a person looks for rules that newly need a second value or a word elsewhere.
   - if: steps.meta.outputs.update-type != 'version-update:semver-major' && !contains(steps.meta.outputs.dependency-names, 'github.com/betterleaks/betterleaks')
   ```

3. In `.github/AGENTS.md` add a top-level bullet directly behind the sub-bullets of `pin-update.yml`, that is behind "A new installable tool needs a row in `pin-update.sh` ...":

   ```markdown
   - `dependabot-automerge.yml` merges Dependabot updates that are not major ones. Exception: updates of `github.com/betterleaks/betterleaks`, the library of the secret scan, wait for a person, who looks at the changed rules, above all for rules that newly need a second value or a word elsewhere.
   ```

4. Check: the `grep` of step 1 prints the condition; `git diff --stat -- .github/dependabot.yml` prints nothing; the format check for both files passes (it also parses the YAML). There is no unit test for a workflow file; the condition runs for the first time with the next Dependabot pull request.

5. Commit with the message `CI: Dependabot updates of Betterleaks wait for a person`.

### Task 8: Documentation and the acceptance checks

Files: change `docs/daemon.md`, `docs/explore.md`, `docs/explore-training.md`, `docs/local-stack.md`, `docs/llm-endpoints.md`, `docs/advise.md`, `docs/specs/secret-scan.md`, `docs/external-programs.md`, `docs/handover.md`.

Consumes: `ownRules`, `Gate.Scanner`, `Options.newScanner`, `egress.scan_secrets`, `installer without gitleaks`, `manual merge of Betterleaks`. Produces: nothing.

No behavior changes, so the checks are the commands at the end.

1. `docs/daemon.md`:

   - The comment behind `aidevassist doctor`: `# checks binaries, socket, daemon, the secret rules, the language server caches and the CBM contract`.
   - `egress blocked by secrets: gitleaks failed` becomes `egress blocked by secrets: the secret scan failed`.
   - `egress blocked by secrets: gitleaks found a secret in the payload` becomes `egress blocked by secrets: the payload holds a secret`.
   - In the paragraph that starts with "`decide.egress` says whether requests": `egress.gitleaks` becomes `egress.scan_secrets`, and everything from "One gitleaks run takes about 0.7 s" to the end of the paragraph becomes: "The scan itself takes milliseconds; a request that waits for a free scan longer than this limit is blocked with `the secret scan failed`."
   - Step 7 of the egress checks becomes:

     ```markdown
     7. `secrets` (with `egress.scan_secrets`, default true): the daemon scans the text and every file, joined with a newline, in one piece and in its own process. The scanner is the Go library Betterleaks with its default rules and 22 rules of gitleaks 8.30.1. It decodes base64, hex, percent and unicode escapes and scans the result again, up to five times. The rules are part of the binary: no file of a repository (`.gitleaks.toml`, `.betterleaks.toml` or their ignore files) and no environment variable changes them. An inline marker such as `gitleaks:allow` hides no finding and is none itself. A password in a URL is a finding, except on hosts such as `example.com`. A finding blocks with `the payload holds a secret`; nothing names the rule. Everything else that is not a clean result blocks with `the secret scan failed`: an error of the scanner, the end of the call, and the limit of 30 s, which includes the wait for a free scan. As many scans run at once as Go uses processors, at least two, over all tools and records. Tracked means that the path is in the index, not that the content is committed: the bytes scanned and sent are the working-tree content, uncommitted edits included.
     ```

   - Behind the paragraph that starts with "An audit line holds" add:

     ```markdown
     After a panic in the scan library the scanner stays off until the daemon restarts, because the library may have lost a rule: everything that needs a scan is blocked with `the secret scan failed`, and calls that need none go on working. The log has one line about it, with the type of the panic and without its value. `systemctl --user restart aidevassist.service` brings the scanner back, and so does the next start after an idle exit. `doctor` builds a scanner of its own and does not show this state. When the scanner cannot be built at the start, the daemon runs without it and blocks in the same way; `doctor` then shows the reason.
     ```

     In the paragraph itself `gitleaks output` becomes `matches of the secret scan`.
   - "Decision requests", step 1 becomes: "1. `secrets`: the state, the instructions and the criteria of the request are scanned as they are, before JSON escaping, with the scan of step 7 above, whatever `egress.scan_secrets` says. A finding, a failed scan and a scan that does not finish within `decide.timeout_ms` all block."
   - The paragraph that starts with "Requests that arrive while gitleaks runs" becomes: "Every request is scanned alone, also when several arrive at once, so none gets the verdict of another. On a machine with four cores 3 KB take about a millisecond and 1 MB takes less than a second; the first scan after the start takes some 40 ms, because it compiles the rules it needs."
   - "Content protection and its limits": the paragraph that starts with "Before a record is written" becomes:

     ```markdown
     Before a record is written, all of it is scanned for secrets with the scan of the [egress checks](#generative-loops-and-egress), uncut, also when `egress.scan_secrets` is false. A finding gives `withheld: "secret"`; a failed scan gives `withheld: "scan_failed"`. One record is scanned at a time, so that records never take the scans of calls. A scan that takes longer than 30 s is given up, and the records behind it wait for its real end within 30 s of their own or are withheld too. Content whose decoded form grows beyond four times its size plus 1 MiB is not scanned and is withheld as `scan_failed` too. The limits:
     ```

2. `docs/explore.md`: `explore.bin.{git,rg,cbm,npx,node,claude,gitleaks}` loses `,gitleaks`; the line `gitleaks = "gitleaks"` of the sample configuration goes; in the row "Keys of other sections" drop the key of the gitleaks binary with its comma; in the description of `aidevassist doctor` "for the seven configured binaries" becomes "for the six configured binaries", and in front of "`advise` (how the tool is set up)" add "`secret scan` (whether the built-in rules load), ".

3. `docs/explore-training.md`: the sentence that starts with "A run against a decision endpoint that is not on a loopback address needs `gitleaks`" becomes: "A run against a decision endpoint that is not on a loopback address passes the egress check of the daemon (`decide.egress`), which needs no further program."

4. `docs/local-stack.md`: "(needs `loop.backend = external` and `gitleaks`; it sends" becomes "(needs `loop.backend = external`; it sends", and "scans with `gitleaks` and audits requests" becomes "scans requests for secrets and audits them".

5. `docs/llm-endpoints.md`: the bullet that starts with "**The secret scan of a remote endpoint" becomes: "- **The secret scan of a remote endpoint costs next to nothing.** With an active `decide.egress` a check of 3 KB, the size of an explore filter request, took 39 ms for the first scan after the start and about 1 ms for later ones; 1 MB took 0.7 s (development machine with four cores). Until the scan moved into the daemon a check took 0.7 s, because a process started for each."

6. `docs/advise.md`: try the stated gap again. Put this into a temporary file `services/aidevassist/internal/egress/trial_test.go`, run `go test ./internal/egress -run TestTrial -v` in `services/aidevassist`, and delete the file:

   ```go
   package egress

   import "testing"

   func TestTrial(t *testing.T) {
   	key := cycle("wJ4lrX9tFk/K7MdE0bPq+Rf2CyZ6", 40)

   	for name, text := range map[string]string{"assignment": "aws_secret_access_key = " + key, "sentence": "is this key fine: " + key} {
   		found, err := mustScanner(t)(t.Context(), text)
   		t.Log(name, found, err)
   	}
   }
   ```

   The paragraph that starts with "The secret scan is gitleaks" becomes the text for the result:

   - assignment `true`, sentence `false`: "The secret scan knows the formats of common keys and tokens, and it has gaps: an invented AWS secret key was found as an assignment on its own line, but not inside a sentence ("is this key fine: ..."). Do not rely on it for text you write."
   - both `true`: "The secret scan knows the formats of common keys and tokens. An invented AWS secret key was found as an assignment on its own line and inside a sentence ("is this key fine: ..."), but a value without a known format and without a telling name next to it can pass. Do not rely on it for text you write."
   - assignment `false`: "The secret scan knows the formats of common keys and tokens, and it has gaps: an invented AWS secret key was not found as an assignment on its own line. Do not rely on it for text you write."

   Name the result in the report of the task.

7. Replace `docs/specs/secret-scan.md` as a whole:

   ```markdown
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

   Betterleaks has 506 rules, gitleaks 8.30.1 has 222. Every id of gitleaks is covered, and none needs a second value or a word elsewhere in the text that gitleaks does not need. Twenty-two rules of gitleaks are added for that, with the ids `gitleaks-<id>`, the expressions, descriptions and keywords unchanged (MIT, named in the source) and the entropy as a filter:

   | Reason                                                       | Rules                                                                                                                                                                                                                                                  |
   | ------------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
   | missing (4)                                                  | `adobe-client-id`, `bittrex-secret-key`, `cloudflare-api-key`, `datadog-access-token`, `etsy-access-token`, `flutterwave-public-key`, `jfrog-api-key`, `jfrog-identity-token`, `lob-pub-api-key`                                                       |
   | reported only together with another value or word (8)        | `alibaba-access-key-id`, `algolia-api-key`, `alibaba-secret-key`, `artifactory-api-key`, `artifactory-reference-token`, `azure-ad-client-secret`, `clickhouse-cloud-api-secret-key`, `planetscale-api-token`, `twilio-api-key`, `vault-service-token` |
   | known with fewer formats (8)                                 | `atlassian-api-token`, `flyio-access-token`, `sourcegraph-access-token`                                                                                                                                                                                |

   The rule `generic-credential-uri` is stricter than gitleaks: a password in a URL is a finding, except on hosts such as `example.com`. It stays on. The test values of this repository are put together at run time, and a test scans every Go file of the module.

   ### Accepted differences

   Measured with the sample generator of gitleaks 8.30.1 (19,104 samples of 215 rules in assignments, 1,690 bare tokens of 115 rules in a sentence), the library misses samples of 21 rules. Fifteen of them are among the rules above. Six are accepted, because no real secret is known to be lost: `asana-client-id` (an id with a low entropy), `discord-client-secret` (samples of digits only), `dropbox-api-token` (2 of 78 samples), `jwt` (samples whose header does not start with `eyJ`), `harness-api-key` (the middle part must be hexadecimal) and `grafana-cloud-api-token` (shorter than 40 characters). In a text that holds the word `sourcegraph`, any 40 hexadecimal digits are a finding, a commit hash too, as with gitleaks.

   ## Configuration

   | Key                    | Change                                                    |
   | ---------------------- | --------------------------------------------------------- |
   | `explore.bin.gitleaks` | removed                                                   |
   | `egress.gitleaks`      | renamed to `egress.scan_secrets` (strict, default `true`) |

   Whoever had set `egress.gitleaks = false` gets the default back, which is the stricter value. The release notes consist of the titles of the pull requests (7), so the title names the new key and the description explains the reset.

   ## Measurements

   Taken with a throwaway program over `ScanSpans` with decode depth 5 on a machine with four cores, with the default rules of the library.

   | What                                | Result                                                             |
   | ----------------------------------- | ------------------------------------------------------------------ |
   | building the scanner                | 0.11 s, once                                                       |
   | first scan of 3 KB, later ones      | 39 ms, about 1 ms                                                  |
   | 1 MB                                | 0.73 s                                                             |
   | 8 MB                                | 12 s                                                               |
   | 65 MB, the largest possible record  | an error after 30 s; the scan that was given up ended after 51 s   |

   A record that does not finish in 30 s is withheld as `scan_failed`. The first scan compiles expressions within the time of its caller; with a very short `decide.timeout_ms` on a slow machine the call is blocked, never let through.

   ## Updates

   A new version of the library can narrow a rule or block more. The tests hold the 222 ids and a sample per own rule. Dependabot proposes updates, but does not merge them; a person looks at the changed rules, above all for rules that newly need a second value or a word elsewhere. A rule that blocks ordinary code is reported to the owner, not switched off on the quiet.
   ```

8. `docs/external-programs.md`:

   - The line "As of": `Status: planned, nothing implemented` becomes `Status: step 1 implemented, the others planned`.
   - The first sentence of the paragraph below it becomes "The binary started `gitleaks`, `rg`, `codebase-memory-mcp` (CBM), `bash-language-server` and `mv` for work that a Go library or a small package can do in the process; since step 1 it no longer starts `gitleaks`."
   - Row 1 of the table: the replacement becomes `the Go library Betterleaks v2 (done)`.
   - "Decisions to confirm": the first line becomes "The owner has confirmed the second one; the first is open. The specs are written for the proposal." Decision 2 becomes "2. **The new secret rules are stricter.** Betterleaks also reports passwords in URLs. Confirmed by the owner on 2026-12-27: the rule stays on."

9. `docs/handover.md`:

   - Below the last bullet of "Since then, by release" add: "- After `v0.6.0`: the secret scan runs in the daemon with the library Betterleaks instead of a `gitleaks` process, the key `egress.scan_secrets` replaces the one named after gitleaks, and the installer no longer installs `gitleaks` ([spec](specs/secret-scan.md))."
   - The row "Confirm two decisions" becomes: item "Confirm a decision", done when "the owner has said yes or no to losing the graph for languages without a server ([decisions](external-programs.md#decisions-to-confirm))".
   - Row 1: item "Secret scan in the process, without `gitleaks`", done when "done: [secret-scan](specs/secret-scan.md) is implemented and `gitleaks` is gone from the installer, the pins and `doctor`".
   - "Standing decisions", bullet "PRs": "Exception: pin pull requests" becomes "Two exceptions: pin pull requests", and at the end of the bullet add " Dependabot updates of Betterleaks, the library of the secret scan, are not merged automatically either (`dependabot-automerge.yml` leaves them out); a person looks at the changed rules."
   - Bullet "Local tools": "`jq` and `bats` for the script and installer tests, and a real `gitleaks` 8.30.1 binary. They are" becomes "and `jq` and `bats` for the script and installer tests. They are"; the last sentence, about the real gitleaks tests, goes.
   - Bullet "Live-test recipe": "with `explore.bin.claude` and `explore.bin.gitleaks` pointing at stub scripts" becomes "with `explore.bin.claude` pointing at a stub script", and at the end of the bullet add " The secret scan needs no stub: put a token together at run time to see a block."
   - Bullet "Flaky tests": the second sentence, about `TestCheckTextGivingUpFailsNobodyElse`, goes.
   - The bullet "Pipes on the Raspberry Pi are 256 KiB" goes.

10. Format the changed pages: `dprint fmt docs/daemon.md docs/explore.md docs/explore-training.md docs/local-stack.md docs/llm-endpoints.md docs/advise.md docs/specs/secret-scan.md docs/external-programs.md docs/handover.md --excludes-override '**/node_modules' '**/pnpm-lock.yaml' '**/*.mjs' '**/*.bats' 'plugins/*/plugin/**'`. It aligns the tables. Then run the same with `check`. Expected: no output about a file.

11. Acceptance checks. Run each and compare:

    ```bash
    git grep -lniE 'PIN_GITLEAKS|explore\.bin\.gitleaks|egress\.gitleaks|AIDEVASSIST_LIVE_GITLEAKS'
    ```

    Only `docs/specs/secret-scan.md`, `docs/external-programs.md`, files below `docs/build/` and `install/test/install.bats` may be listed.

    ```bash
    git grep -il gitleaks -- install/install.sh .github development/scripts units plugins
    git diff --stat "$(git merge-base origin/main HEAD)" -- plugins .github/dependabot.yml
    cd services/aidevassist
    go list -deps ./cmd/aidevassist | grep -E 'go-git|mholt/archives|go-re2|wazero|betterleaks/v2/(analyze|pipeline)'
    go list -f '{{.ImportPath}} {{.Imports}} {{.TestImports}} {{.XTestImports}}' ./... | grep betterleaks
    ```

    Expected: the first three print nothing. The last one prints only the line of `internal/egress`, with `config`, `scan` and `sources` of the library and no other package of it. If `go list -deps` prints a package, name it in the report: the task is blocked until it is clear what links it.

12. Commit with the message `Docs: the secret scan runs in the process`.

## Left to the caller

These criteria of the spec need a push, a running daemon or a comparison with `main`, so no task covers them:

- The live test, including the installer over an installation of the previous release.
- The size of the binary, built as a release, against `main` (at most 12 MB more), the measured times and the memory for the final rule list, and the findings in the files of the 40 training cases before and after.
- The pull request: a title that names `egress.scan_secrets`; a description that says that a former `egress.gitleaks = false` falls back to `true`, quotes the two `depguard` findings of task 1, and holds the live test and the measurements.

## Machine-readable tasks

```json
[
  {
    "id": 1,
    "title": "The library and the scanner",
    "files": [
      "services/aidevassist/go.mod",
      "services/aidevassist/go.sum",
      "services/aidevassist/.golangci.yml",
      "services/aidevassist/internal/egress/scanner.go",
      "services/aidevassist/internal/egress/scanner_test.go",
      "services/aidevassist/internal/egress/samples_test.go",
      "services/aidevassist/internal/egress/live_test.go",
      "services/aidevassist/internal/egress/gitleaks_test.go"
    ],
    "consumes": [],
    "produces": ["ScanFunc", "SecretScanner", "stopAfterPanic", "OneAtATime", "secretRules", "scannerOptions", "libraryScan", "mustScanner", "wantFound", "liveToken", "liveText", "fakeKey"],
    "complexity": "complex"
  },
  {
    "id": 2,
    "title": "The rules taken from gitleaks",
    "files": [
      "services/aidevassist/internal/egress/rules.go",
      "services/aidevassist/internal/egress/rules_test.go",
      "services/aidevassist/internal/egress/testdata/gitleaks-8.30.1-ids.txt",
      "services/aidevassist/internal/egress/scanner.go"
    ],
    "consumes": ["ScanFunc", "SecretScanner", "secretRules", "scannerOptions", "libraryScan", "mustScanner", "wantFound", "liveToken"],
    "produces": ["ownRules"],
    "complexity": "standard"
  },
  {
    "id": 3,
    "title": "No finding in the Go files of the module",
    "files": [
      "services/aidevassist/internal/egress/module_test.go",
      "services/aidevassist/internal/config/config_test.go",
      "services/aidevassist/internal/configui/edit_test.go",
      "services/aidevassist/internal/flow/ci_test.go"
    ],
    "consumes": ["ScanFunc", "SecretScanner", "ownRules", "mustScanner"],
    "produces": [],
    "complexity": "trivial"
  },
  {
    "id": 4,
    "title": "The gate, the daemon and the records use the scanner",
    "files": [
      "services/aidevassist/internal/egress/secrets.go",
      "services/aidevassist/internal/egress/secrets_test.go",
      "services/aidevassist/internal/egress/fake_test.go",
      "services/aidevassist/internal/egress/gitleaks.go",
      "services/aidevassist/internal/egress/gitleaks_test.go",
      "services/aidevassist/internal/egress/live_test.go",
      "services/aidevassist/internal/egress/egress.go",
      "services/aidevassist/internal/egress/text.go",
      "services/aidevassist/internal/egress/scan.go",
      "services/aidevassist/internal/egress/check.go",
      "services/aidevassist/internal/egress/check_test.go",
      "services/aidevassist/internal/egress/text_test.go",
      "services/aidevassist/internal/egress/scan_test.go",
      "services/aidevassist/internal/daemon/server.go",
      "services/aidevassist/internal/daemon/loop.go",
      "services/aidevassist/internal/daemon/advise.go",
      "services/aidevassist/internal/daemon/record.go",
      "services/aidevassist/internal/daemon/server_test.go",
      "services/aidevassist/internal/daemon/decide_egress_test.go",
      "services/aidevassist/internal/daemon/record_test.go",
      "services/aidevassist/internal/daemon/loop_test.go",
      "services/aidevassist/internal/loop/loop_test.go"
    ],
    "consumes": ["ScanFunc", "SecretScanner", "stopAfterPanic", "OneAtATime", "mustScanner", "liveToken"],
    "produces": ["Gate.Scanner", "Options.newScanner"],
    "complexity": "complex"
  },
  {
    "id": 5,
    "title": "The key egress.scan_secrets and the check of doctor",
    "files": [
      "services/aidevassist/internal/config/schema.go",
      "services/aidevassist/internal/config/config_test.go",
      "services/aidevassist/internal/configui/edit_test.go",
      "services/aidevassist/internal/configui/model_test.go",
      "services/aidevassist/cmd/aidevassist/config_edit_test.go",
      "services/aidevassist/internal/daemon/loop.go",
      "services/aidevassist/internal/doctor/doctor.go",
      "services/aidevassist/internal/doctor/doctor_test.go"
    ],
    "consumes": ["ScanFunc", "SecretScanner", "Gate.Scanner"],
    "produces": ["egress.scan_secrets"],
    "complexity": "standard"
  },
  {
    "id": 6,
    "title": "The installer, the pins and their scripts without gitleaks",
    "files": [
      "install/install.sh",
      "install/test/install.bats",
      ".github/scripts/pin-update.sh",
      ".github/scripts/pin-pr.sh",
      ".github/scripts/install-e2e.sh",
      ".github/workflows/pin-update.yml",
      "development/scripts/test/pin-update.test.ts",
      "development/scripts/test/support/curl.sh"
    ],
    "consumes": [],
    "produces": ["installer without gitleaks"],
    "complexity": "standard"
  },
  {
    "id": 7,
    "title": "A person merges updates of Betterleaks",
    "files": [".github/workflows/dependabot-automerge.yml", ".github/AGENTS.md"],
    "consumes": [],
    "produces": ["manual merge of Betterleaks"],
    "complexity": "trivial"
  },
  {
    "id": 8,
    "title": "Documentation and the acceptance checks",
    "files": [
      "docs/daemon.md",
      "docs/explore.md",
      "docs/explore-training.md",
      "docs/local-stack.md",
      "docs/llm-endpoints.md",
      "docs/advise.md",
      "docs/specs/secret-scan.md",
      "docs/external-programs.md",
      "docs/handover.md"
    ],
    "consumes": ["ownRules", "Gate.Scanner", "Options.newScanner", "egress.scan_secrets", "installer without gitleaks", "manual merge of Betterleaks"],
    "produces": [],
    "complexity": "standard"
  }
]
```
