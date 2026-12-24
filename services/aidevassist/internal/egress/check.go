package egress

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/dataclass"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/projcfg"
)

var errNoAudit = errors.New("no egress audit is configured")

// auditEntry is one line of the egress audit. It never holds payload text, file content, secrets,
// remote URLs, answers or tool output.
type auditEntry struct {
	Time string `json:"ts"`
	// Tool is set for decision texts (CheckText) and names the tool that asked.
	Tool        string `json:"tool,omitempty"`
	Repo        string `json:"repo"`
	Model       string `json:"model"`
	Bytes       int    `json:"bytes"`
	Files       int    `json:"files"`
	Source      string `json:"source"`
	TrustSHA256 string `json:"trustSha256,omitempty"`
	Verdict     string `json:"verdict"`
	Check       string `json:"check,omitempty"`
	// Result is the outcome of a "sent" line: accepted, rejected, judge_failed or llm_failed.
	Result string `json:"result,omitempty"`
}

// Check runs every check of one outside call in this order: policy, origin (paths), data class,
// origin (tracked), payload size of the text, origin (reads, with the file sizes), secrets,
// strict_public_remote, audit. It returns the cleared payload or a *Blocked error. Every failure and every error blocks; nothing
// falls back to another backend. Blocks after the policy step are audited too.
func (g *Gate) Check(ctx context.Context, eff *api.EffectiveConfig, p Payload) (*Cleared, error) {
	d := g.Policy(eff)
	if eff == nil || d.Backend != BackendExternal {
		return nil, &Blocked{Check: "policy", Reason: "effective loop.backend is not external with source daemon or a trusted project file"}
	}

	entry := auditEntry{Repo: eff.Home, Model: g.Model, Files: len(p.Files), Source: d.Source}
	if d.Source == api.SourceProject {
		entry.TrustSHA256 = eff.FileSHA256
	}

	cleared, blocked := g.checks(ctx, eff, p, &entry)
	if blocked = g.conclude(entry, blocked); blocked != nil {
		return nil, blocked
	}

	cleared.entry = entry

	return cleared, nil
}

// conclude writes the audit line of a finished check and returns the block that applies: the given
// one, or one of its own when the line of a cleared call cannot be written.
func (g *Gate) conclude(entry auditEntry, blocked *Blocked) *Blocked {
	if blocked != nil {
		entry.Verdict, entry.Check = "blocked", blocked.Check
		if err := g.writeAudit(entry); err != nil {
			log.Printf("egress: audit of a blocked call: %v", err)
		}

		return blocked
	}

	entry.Verdict = "allowed"
	if err := g.writeAudit(entry); err != nil {
		log.Printf("egress: audit: %v", err)

		return &Blocked{Check: "audit", Reason: "the egress audit could not be written"}
	}

	return nil
}

// Sent records the outcome of a cleared call: a second audit line like the allowed one, with the
// verdict "sent", the model that answered (or the requested one when no answer came) and result
// (accepted, rejected, judge_failed or llm_failed).
func (g *Gate) Sent(c *Cleared, model, result string) error {
	e := c.entry
	e.Verdict, e.Model, e.Result = "sent", model, result

	return g.writeAudit(e)
}

// checks runs the steps between policy and audit and records the payload bytes read so far.
func (g *Gate) checks(ctx context.Context, eff *api.EffectiveConfig, p Payload, entry *auditEntry) (*Cleared, *Blocked) {
	home := eff.Home
	if home == "" {
		return nil, &Blocked{Check: "origin", Reason: "no repository"}
	}

	if b := checkPaths(p.Files); b != nil {
		return nil, b
	}

	// A path is enough to decide: neither git nor the file is touched before.
	if reason := projcfg.Rules(eff).Refuse(dataclass.C2, p.Files...); reason != "" {
		return nil, &Blocked{Check: "class", Reason: reason}
	}

	if b := g.checkTracked(ctx, home, p.Files); b != nil {
		return nil, b
	}

	if len(p.Text) > maxPayload {
		return nil, &Blocked{Check: "payload", Reason: reasonTooLarge}
	}

	files, total, b := readFiles(home, p.Files, len(p.Text))
	entry.Bytes = total

	if b != nil {
		return nil, b
	}

	if g.ScanSecrets {
		if b := g.checkMarker(p.Text, files); b != nil {
			return nil, b
		}

		if b := g.scanSecrets(ctx, p.Text, files); b != nil {
			return nil, b
		}
	}

	if g.StrictPublicRemote {
		if b := g.checkRemotes(ctx, home); b != nil {
			return nil, b
		}
	}

	return &Cleared{Text: p.Text, Files: files, Bytes: total}, nil
}

// checkRemotes blocks a repository with any configured remote: whether a remote is public cannot
// be decided offline. The reason names the first remote, never its URL.
func (g *Gate) checkRemotes(ctx context.Context, home string) *Blocked {
	names, err := g.Git.Remotes(ctx, home)
	if err != nil {
		log.Printf("egress: %v", err)

		return &Blocked{Check: "strict_public_remote", Reason: "git remote failed"}
	}

	if len(names) > 0 {
		return &Blocked{Check: "strict_public_remote", Reason: fmt.Sprintf(
			"remote %s may be public; with llm.strict_public_remote = true every configured remote blocks because publicity cannot be decided offline", names[0])}
	}

	return nil
}

func (g *Gate) writeAudit(e auditEntry) error {
	if g.Audit == nil {
		return errNoAudit
	}

	e.Time = time.Now().UTC().Format(time.RFC3339)

	return g.Audit.Write(e)
}
