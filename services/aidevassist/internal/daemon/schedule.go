package daemon

import (
	"context"
	"net"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/d1"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/lens"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/sched"
)

type connKey struct{}

// tagConn is the server's ConnContext: it names the connection a request arrived on, so that the
// schedulers can be fair per connection (one connection is one session wrapper).
func tagConn(ctx context.Context, c net.Conn) context.Context {
	return context.WithValue(ctx, connKey{}, c)
}

// connOf returns the connection of a request, or a shared key for a request without one.
func connOf(ctx context.Context) any {
	if c := ctx.Value(connKey{}); c != nil {
		return c
	}

	return connKey{}
}

// acquireLens waits for a global lens slot. The wait comes off the lens timeout: it returns the
// time that is left. If the timeout runs out while waiting, the error says so.
func acquireLens(ctx context.Context, g *sched.Sched, conn any, timeout time.Duration) (release func(), waited, left time.Duration, err error) {
	wctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	start := time.Now()
	release, err = g.Acquire(wctx, conn)
	waited = time.Since(start)

	return release, waited, timeout - waited, err
}

// runLens runs one lens once a global slot is free.
func (d *Daemon) runLens(ctx context.Context, env *lens.Env, conn any, p lens.Params, l api.Lens) (api.LensResult, lens.Stats) {
	release, waited, left, err := acquireLens(ctx, d.lenses, conn, p.Timeout)
	if err != nil {
		res := invalidResult(l, "gave up waiting for a lens slot")
		res.Kind = lensKind(l)

		return res, lens.Stats{QueueMs: waited.Milliseconds()}
	}

	defer release()

	p.Timeout = left

	res, st := env.Run(ctx, p, l)
	st.QueueMs += waited.Milliseconds()

	return res, st
}

func lensKind(l api.Lens) api.Kind {
	if l.Kind == api.KindAuto {
		if l.Symbol != "" {
			return api.KindSymbol
		}

		return api.KindText
	}

	return l.Kind
}

func d1Stats(c *d1.Client) api.D1Stats {
	s := c.Stats()

	return api.D1Stats{Requests: s.Requests, Failures: s.Failures, Hits: s.Hits, Misses: s.Misses}
}
