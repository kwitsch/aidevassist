package egress

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/obs"
)

// fixedTrust answers every trust question the same way.
type fixedTrust struct {
	ok  bool
	err error
}

func (f fixedTrust) Trusted(string, string) (bool, error) { return f.ok, f.err }

// effWith is an effective configuration of the repository home whose loop.backend has value and
// source; sha is the project file's hash.
func effWith(home, source string, value any, sha string) *api.EffectiveConfig {
	return &api.EffectiveConfig{
		Home:       home,
		CommonDir:  home + "/.git",
		FileSHA256: sha,
		Entries:    []api.ConfigEntry{{Key: "loop.backend", Value: value, Source: source, Class: "policy"}},
	}
}

func TestPolicy(t *testing.T) {
	trusted := fixedTrust{ok: true}

	cases := []struct {
		name string
		gate Gate
		eff  *api.EffectiveConfig
		want Decision
	}{
		{"daemon external", Gate{DaemonBackend: BackendExternal, RequireTrust: true}, effWith("/r", api.SourceDaemon, BackendExternal, ""), Decision{BackendExternal, api.SourceDaemon}},
		{"daemon and project external", Gate{DaemonBackend: BackendExternal, RequireTrust: true, Trust: fixedTrust{}}, effWith("/r", api.SourceProject, BackendExternal, "abc"), Decision{BackendExternal, api.SourceDaemon}},
		{"project trusted", Gate{DaemonBackend: BackendClaudeP, RequireTrust: true, Trust: trusted}, effWith("/r", api.SourceProject, BackendExternal, "abc"), Decision{BackendExternal, api.SourceProject}},
		{"project not trusted", Gate{DaemonBackend: BackendClaudeP, RequireTrust: true, Trust: fixedTrust{}}, effWith("/r", api.SourceProject, BackendExternal, "abc"), Decision{BackendClaudeP, api.SourceProjectUntrusted}},
		{"trust store error", Gate{DaemonBackend: BackendClaudeP, RequireTrust: true, Trust: fixedTrust{ok: true, err: errors.New("unreadable")}}, effWith("/r", api.SourceProject, BackendExternal, "abc"), Decision{BackendClaudeP, api.SourceProjectUntrusted}},
		{"no file hash", Gate{DaemonBackend: BackendClaudeP, RequireTrust: true, Trust: trusted}, effWith("/r", api.SourceProject, BackendExternal, ""), Decision{BackendClaudeP, api.SourceProjectUntrusted}},
		{"no trust store", Gate{DaemonBackend: BackendClaudeP, RequireTrust: true}, effWith("/r", api.SourceProject, BackendExternal, "abc"), Decision{BackendClaudeP, api.SourceProjectUntrusted}},
		{"require_trust off", Gate{DaemonBackend: BackendClaudeP, RequireTrust: false, Trust: fixedTrust{}}, effWith("/r", api.SourceProject, BackendExternal, "abc"), Decision{BackendExternal, api.SourceProject}},
		{"untrusted label", Gate{DaemonBackend: BackendClaudeP, RequireTrust: true, Trust: trusted}, effWith("/r", api.SourceProjectUntrusted, BackendClaudeP, "abc"), Decision{BackendClaudeP, api.SourceProjectUntrusted}},
		{"untrusted label external", Gate{DaemonBackend: BackendClaudeP, RequireTrust: true, Trust: trusted}, effWith("/r", api.SourceProjectUntrusted, BackendExternal, "abc"), Decision{BackendClaudeP, api.SourceProjectUntrusted}},
		{"daemon claude_p", Gate{DaemonBackend: BackendClaudeP, RequireTrust: true}, effWith("/r", api.SourceDaemon, BackendClaudeP, ""), Decision{BackendClaudeP, api.SourceDaemon}},
		{"default", Gate{DaemonBackend: BackendClaudeP, RequireTrust: true}, effWith("/r", api.SourceDefault, BackendClaudeP, ""), Decision{BackendClaudeP, api.SourceDefault}},
		{"no entry", Gate{DaemonBackend: BackendExternal}, &api.EffectiveConfig{Home: "/r"}, Decision{BackendClaudeP, api.SourceDefault}},
		{"no configuration", Gate{DaemonBackend: BackendExternal}, nil, Decision{BackendClaudeP, api.SourceDefault}},
		{"daemon route", Gate{DaemonBackend: BackendRoute, RequireTrust: true}, effWith("/r", api.SourceDaemon, BackendRoute, ""), Decision{BackendRoute, api.SourceDaemon}},
		{"project route over daemon external", Gate{DaemonBackend: BackendExternal, RequireTrust: true, Trust: fixedTrust{}}, effWith("/r", api.SourceProject, BackendRoute, "abc"), Decision{BackendRoute, api.SourceProject}},
		{"daemon route kept over an untrusted project", Gate{DaemonBackend: BackendRoute, RequireTrust: true, Trust: trusted}, effWith("/r", api.SourceProjectUntrusted, BackendRoute, "abc"), Decision{BackendRoute, api.SourceProjectUntrusted}},
		{"daemon route, project external trusted", Gate{DaemonBackend: BackendRoute, RequireTrust: true, Trust: trusted}, effWith("/r", api.SourceProject, BackendExternal, "abc"), Decision{BackendExternal, api.SourceProject}},
		{"daemon route, project external not trusted", Gate{DaemonBackend: BackendRoute, RequireTrust: true, Trust: fixedTrust{}}, effWith("/r", api.SourceProject, BackendExternal, "abc"), Decision{BackendRoute, api.SourceProjectUntrusted}},
		{"daemon route, trust store error", Gate{DaemonBackend: BackendRoute, RequireTrust: true, Trust: fixedTrust{ok: true, err: errors.New("unreadable")}}, effWith("/r", api.SourceProject, BackendExternal, "abc"), Decision{BackendRoute, api.SourceProjectUntrusted}},
		{"daemon route, require_trust off", Gate{DaemonBackend: BackendRoute, Trust: fixedTrust{}}, effWith("/r", api.SourceProject, BackendExternal, "abc"), Decision{BackendExternal, api.SourceProject}},
		{"daemon route, project claude_p", Gate{DaemonBackend: BackendRoute, RequireTrust: true, Trust: fixedTrust{}}, effWith("/r", api.SourceProject, BackendClaudeP, "abc"), Decision{BackendClaudeP, api.SourceProject}},
		{"daemon opencode", Gate{DaemonBackend: BackendOpencode, RequireTrust: true}, effWith("/r", api.SourceDaemon, BackendOpencode, ""), Decision{BackendOpencode, api.SourceDaemon}},
		{"daemon and project opencode", Gate{DaemonBackend: BackendOpencode, RequireTrust: true, Trust: fixedTrust{}}, effWith("/r", api.SourceProject, BackendOpencode, "abc"), Decision{BackendOpencode, api.SourceDaemon}},
		{"project opencode trusted", Gate{DaemonBackend: BackendClaudeP, RequireTrust: true, Trust: trusted}, effWith("/r", api.SourceProject, BackendOpencode, "abc"), Decision{BackendOpencode, api.SourceProject}},
		{"project opencode, require_trust off", Gate{DaemonBackend: BackendClaudeP, Trust: fixedTrust{}}, effWith("/r", api.SourceProject, BackendOpencode, "abc"), Decision{BackendOpencode, api.SourceProject}},
		{"project opencode not trusted", Gate{DaemonBackend: BackendClaudeP, RequireTrust: true, Trust: fixedTrust{}}, effWith("/r", api.SourceProject, BackendOpencode, "abc"), Decision{BackendClaudeP, api.SourceProjectUntrusted}},
		{"daemon external, project opencode not trusted", Gate{DaemonBackend: BackendExternal, RequireTrust: true, Trust: fixedTrust{}}, effWith("/r", api.SourceProject, BackendOpencode, "abc"), Decision{BackendClaudeP, api.SourceProjectUntrusted}},
		{"daemon opencode, project external trusted", Gate{DaemonBackend: BackendOpencode, RequireTrust: true, Trust: trusted}, effWith("/r", api.SourceProject, BackendExternal, "abc"), Decision{BackendExternal, api.SourceProject}},
		{"daemon opencode, project external not trusted", Gate{DaemonBackend: BackendOpencode, RequireTrust: true, Trust: fixedTrust{}}, effWith("/r", api.SourceProject, BackendExternal, "abc"), Decision{BackendOpencode, api.SourceProjectUntrusted}},
		{"daemon route, project opencode not trusted", Gate{DaemonBackend: BackendRoute, RequireTrust: true, Trust: fixedTrust{}}, effWith("/r", api.SourceProject, BackendOpencode, "abc"), Decision{BackendRoute, api.SourceProjectUntrusted}},
		{"daemon opencode, project claude_p", Gate{DaemonBackend: BackendOpencode, RequireTrust: true, Trust: fixedTrust{}}, effWith("/r", api.SourceProject, BackendClaudeP, "abc"), Decision{BackendClaudeP, api.SourceProject}},
		{"daemon opencode, project route", Gate{DaemonBackend: BackendOpencode, RequireTrust: true, Trust: fixedTrust{}}, effWith("/r", api.SourceProject, BackendRoute, "abc"), Decision{BackendRoute, api.SourceProject}},
		{"daemon opencode kept over an untrusted project", Gate{DaemonBackend: BackendOpencode, RequireTrust: true, Trust: fixedTrust{}}, effWith("/r", api.SourceProjectUntrusted, BackendOpencode, "abc"), Decision{BackendOpencode, api.SourceProjectUntrusted}},
		{"untrusted label opencode", Gate{DaemonBackend: BackendClaudeP, RequireTrust: true, Trust: trusted}, effWith("/r", api.SourceProjectUntrusted, BackendOpencode, "abc"), Decision{BackendClaudeP, api.SourceProjectUntrusted}},
		{"opencode as a default", Gate{DaemonBackend: BackendOpencode}, effWith("/r", api.SourceDefault, BackendOpencode, ""), Decision{BackendClaudeP, api.SourceDefault}},
		{"a value that is no string", Gate{DaemonBackend: BackendOpencode}, effWith("/r", api.SourceDaemon, 3, ""), Decision{BackendClaudeP, api.SourceDaemon}},
	}

	for i := range cases {
		c := &cases[i]

		t.Run(c.name, func(t *testing.T) {
			if got := c.gate.Policy(c.eff); got != c.want {
				t.Errorf("Policy = %+v, want %+v", got, c.want)
			}
		})
	}
}

func TestGateBlockedError(t *testing.T) {
	b := &Blocked{Check: "origin", Reason: "invalid path: ../x"}

	if got := b.Error(); got != "egress blocked by origin: invalid path: ../x" {
		t.Errorf("Error() = %q", got)
	}

	var err error = b

	var target *Blocked
	if !errors.As(err, &target) || target.Check != "origin" {
		t.Errorf("errors.As(%v) = %+v", err, target)
	}
}

// A key no project can set needs neither an entry nor trust.
func TestPolicyOfAFixedBackend(t *testing.T) {
	for _, backend := range []string{BackendExternal, BackendClaudeP} {
		g := Gate{DaemonBackend: backend, Fixed: true, RequireTrust: true}
		if got := g.Policy(effWith("/r", api.SourceProject, BackendExternal, "abc")); got != (Decision{backend, api.SourceDaemon}) {
			t.Errorf("Policy = %+v, want %s from the daemon", got, backend)
		}
	}
}

// The route backend sends nothing: the gate blocks it as policy and writes no audit line.
func TestGateCheckBlocksRoute(t *testing.T) {
	audit := filepath.Join(t.TempDir(), "egress.jsonl")
	g := &Gate{DaemonBackend: BackendRoute, RequireTrust: true, Audit: obs.Open(audit)}

	_, err := g.Check(context.Background(), effWith(t.TempDir(), api.SourceDaemon, BackendRoute, ""), Payload{Text: "x"})

	var blocked *Blocked
	if !errors.As(err, &blocked) || blocked.Check != "policy" {
		t.Fatalf("Check error = %v, want a policy block", err)
	}

	if _, err := os.Stat(audit); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("audit: %v, want no audit file", err)
	}
}

// An opencode child never passes Gate.Check: its runner and the callers check classes and secrets. So the
// gate blocks the backend as policy.
func TestGateCheckBlocksOpencode(t *testing.T) {
	g := &Gate{DaemonBackend: BackendOpencode, RequireTrust: true}

	_, err := g.Check(context.Background(), effWith(t.TempDir(), api.SourceDaemon, BackendOpencode, ""), Payload{Text: "x"})

	var blocked *Blocked
	if !errors.As(err, &blocked) || blocked.Check != "policy" {
		t.Errorf("Check error = %v, want a policy block", err)
	}
}
