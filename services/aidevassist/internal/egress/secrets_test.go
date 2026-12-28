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
