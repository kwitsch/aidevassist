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

// secretRules are the default rules of the library and the own ones. No file is read.
func secretRules() (*config.Config, error) {
	cfg, err := config.Default()
	if err != nil {
		return nil, fmt.Errorf("load the secret rules: %w", err)
	}

	cfg.Rules = append(cfg.Rules, ownRules()...)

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
// A scan next to the panicking one can still end clean before off is set; that window is accepted,
// because TestEveryExpressionCompiles compiles every expression.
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
