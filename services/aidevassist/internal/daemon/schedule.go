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

// tagConn is the server's ConnContext: it names the connection a request arrived on, which stands
// for the session of a request that names neither a session nor a process (see sessionKey).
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

// sessionIDKey and sessionPIDKey are the scheduler keys of a session that names itself; their types
// keep an id apart from a process id of the same digits.
type (
	sessionIDKey  string
	sessionPIDKey int
)

// sessionKey names the session of a request for the schedulers and counters: its session id, else
// the process id of its wrapper, else its connection. The connection alone does not stand for a
// session: a wrapper opens one per request that runs at the same time.
func sessionKey(ctx context.Context, scope api.Scope) any {
	switch {
	case scope.SessionID != "":
		return sessionIDKey(scope.SessionID)
	case scope.PID > 0:
		return sessionPIDKey(scope.PID)
	}

	return connOf(ctx)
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
		res.Kind = lens.Resolve(l)

		return res, lens.Stats{QueueMs: waited.Milliseconds()}
	}

	defer release()

	p.Timeout = left

	res, st := env.Run(ctx, p, l)
	st.QueueMs += waited.Milliseconds()

	return res, st
}

func d1Stats(c *d1.Client) api.D1Stats {
	s := c.Stats()

	return api.D1Stats{Requests: s.Requests, Failures: s.Failures, Hits: s.Hits, Misses: s.Misses}
}
