// Package egress runs the checks of every call that sends repository data to a recipient other
// than this machine and Claude (spec §5.2): policy, origin, data class, payload size, secrets, public
// remote and audit. Every check fails closed. The gate reads the payload files itself and returns
// exactly the bytes it cleared. Texts for a remote decision endpoint pass CheckText: secrets and audit.
package egress

import (
	"log"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/obs"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/projcfg"
)

// Backends of a generative loop (loop.backend). route runs none: the controlling session does the
// work. opencode runs an opencode child, which is an external recipient whatever model it uses.
const (
	BackendClaudeP  = "claude_p"
	BackendExternal = "external"
	BackendOpencode = "opencode_run"
	BackendRoute    = "route"
)

// Gate runs the checks of spec §5.2 before every outside call. It is built per loaded configuration.
type Gate struct {
	// Git runs git with Bin = explore.bin.git.
	Git projcfg.ExecGit
	// Scanner looks for secrets. Nil fails every scan.
	Scanner ScanFunc
	// TrackedOnly is egress.tracked_only.
	TrackedOnly bool
	// ScanSecrets is egress.scan_secrets.
	ScanSecrets bool
	// StrictPublicRemote is llm.strict_public_remote.
	StrictPublicRemote bool
	// DaemonBackend is loop.backend of the daemon configuration.
	DaemonBackend string
	// Fixed is for a backend key no project file can set (advise.backend): DaemonBackend decides.
	Fixed bool
	// RequireTrust is project.require_trust.
	RequireTrust bool
	// Trust is the trust store.
	Trust projcfg.Trust
	// Audit is the egress audit. Nil blocks every call that would be allowed (check "audit").
	Audit *obs.Log
	// Model is recorded in the audit: the first entry of llm.models, "" when it is empty.
	Model string
}

// Decision is the backend that applies to one call and the source recorded for it.
type Decision struct {
	Backend string // BackendClaudeP, BackendExternal, BackendOpencode or BackendRoute
	Source  string // an api.Source* value
}

// Payload is what a caller wants to send.
type Payload struct {
	// Text holds caller-written instructions; it is scanned for secrets but has no origin check.
	Text string
	// Files are paths relative to the repository root; the gate reads their content itself.
	Files []string
}

// File is one cleared file.
type File struct {
	Path string
	Data []byte
}

// Cleared is exactly what passed every check; a caller sends these bytes and nothing else.
type Cleared struct {
	Text  string
	Files []File
	// Bytes is len(Text) plus the length of every file's Data.
	Bytes int
	// entry is the audit line of the allowed call, the base of its "sent" line.
	entry auditEntry
}

// Blocked is a failed or erroring check. Reason never contains payload text, file content,
// secrets, remote URLs or tool output.
type Blocked struct{ Check, Reason string }

func (b *Blocked) Error() string { return "egress blocked by " + b.Check + ": " + b.Reason }

// Policy returns the backend of one call. External and opencode_run apply under the same rule: the
// effective loop.backend comes from the daemon, or from a project file while the daemon itself
// runs that backend, project.require_trust is off, or the trust store approves the file's hash
// now. The source label alone is never enough. Route applies from any source. A project's external
// or opencode_run that is not approved keeps a daemon route or opencode_run; otherwise it falls back
// to claude_p.
func (g *Gate) Policy(eff *api.EffectiveConfig) Decision {
	if g.Fixed {
		return Decision{g.DaemonBackend, api.SourceDaemon}
	}

	if eff == nil {
		return Decision{BackendClaudeP, api.SourceDefault}
	}

	e, ok := eff.Entry("loop.backend")
	if !ok {
		return Decision{BackendClaudeP, api.SourceDefault}
	}

	// A value that is no string is no recipient: it is claude_p.
	value, _ := e.Value.(string)

	switch {
	case value == BackendRoute:
		return Decision{BackendRoute, e.Source}
	case value != BackendExternal && value != BackendOpencode:
		return Decision{BackendClaudeP, e.Source}
	case e.Source == api.SourceDaemon:
		return Decision{value, api.SourceDaemon}
	case e.Source == api.SourceProject:
		return g.projectPolicy(eff, value)
	case e.Source == api.SourceProjectUntrusted && value == BackendOpencode && g.DaemonBackend == BackendOpencode:
		// The entry holds the daemon's value while the one of the project file is not approved.
		return Decision{BackendOpencode, api.SourceProjectUntrusted}
	}

	return Decision{BackendClaudeP, e.Source}
}

// projectPolicy is the backend for a value of a project file that sends data to a recipient other
// than this machine and Claude.
func (g *Gate) projectPolicy(eff *api.EffectiveConfig, value string) Decision {
	switch {
	case g.DaemonBackend == value:
		return Decision{value, api.SourceDaemon}
	case !g.RequireTrust || g.trusted(eff):
		return Decision{value, api.SourceProject}
	case g.DaemonBackend == BackendOpencode || g.DaemonBackend == BackendRoute:
		return Decision{g.DaemonBackend, api.SourceProjectUntrusted}
	}

	return Decision{BackendClaudeP, api.SourceProjectUntrusted}
}

// trusted asks the trust store whether the project file's current hash is approved. A missing
// hash, a missing store or a store error counts as no approval.
func (g *Gate) trusted(eff *api.EffectiveConfig) bool {
	if eff.FileSHA256 == "" || g.Trust == nil {
		return false
	}

	ok, err := g.Trust.Trusted(eff.CommonDir, eff.FileSHA256)
	if err != nil {
		log.Printf("egress: trust store: %v", err)

		return false
	}

	return ok
}
