package egress

import (
	"context"
	"errors"
)

// ErrSecret is the result of Scan for a text with a secret or with the inline marker that would hide
// one from gitleaks.
var ErrSecret = errors.New("the text holds a secret")

// Scan looks for secrets in a text that stays on this machine. It returns nil for a clean text, an
// error matching ErrSecret for a finding and another error when the scan failed. Unlike CheckText it
// writes no audit line, because nothing leaves.
func (g *Gate) Scan(ctx context.Context, text string) error {
	if g.checkMarker(text, nil) != nil {
		return ErrSecret
	}

	b := g.scanSecrets(ctx, text, nil)

	switch {
	case b == nil:
		return nil
	case b.Reason == reasonSecret:
		return ErrSecret
	default:
		return b
	}
}
