package egress

import (
	"errors"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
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
