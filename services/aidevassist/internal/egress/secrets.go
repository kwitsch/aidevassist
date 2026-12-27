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
