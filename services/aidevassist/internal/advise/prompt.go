package advise

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
)

//go:embed reviewer.md
var reviewerText string

// schema is the answer format of a Claude reviewer.
var schema = []byte(`{"type":"object","properties":{"verdict":{"type":"string","enum":["proceed","adjust","stop"]},"advice":{"type":"string"}},"required":["verdict","advice"],"additionalProperties":false}`)

var stages = map[string]string{
	api.StagePlan:   "The author is about to commit to an approach. Check whether it reaches the goal, what it overlooks, and whether a simpler way exists. Name the first step if it is not obvious.",
	api.StageStuck:  "The author is stuck or about to change direction. Look for the cause, not the symptom. Name the assumption that is most likely wrong and the cheapest check that would settle it.",
	api.StageVerify: "The author is about to call the task done. Compare the result with what was asked. Look for missing parts, untested claims, broken neighbors and leftovers.",
}

var sources = map[string]string{
	api.LevelFull:   "The conversation above is the author's session. You are not its author any more: do not continue the task and do not call its tools. The author's newest step may be missing or show as interrupted; the question below states the current intent.",
	api.LevelBrief:  "You are in the author's repository and can read it (Read, Grep, Glob). You do not see the author's conversation. Read the files named below and what else decides the question, not more.",
	backendExternal: "You see only what is below: the question, the context and the content of the named files.",
}

// prompt is the message to the reviewer. changes is git status and the diff, or empty.
func prompt(in api.AdviseInput, source, changes string) string {
	var b strings.Builder

	b.WriteString(strings.TrimSpace(reviewerText) + "\n\n" + sources[source] + "\n\n" + stages[in.Stage] + "\n")

	if source == backendExternal {
		b.WriteString("\nStart with one line `VERDICT: proceed`, `VERDICT: adjust` or `VERDICT: stop`, then the advice.\n")
	}

	section := func(name, text string) {
		if text = strings.TrimSpace(text); text != "" {
			fmt.Fprintf(&b, "\n<%s>\n%s\n</%s>\n", name, text, name)
		}
	}

	section("question", in.Question)
	section("context", in.Context)

	if source != backendExternal {
		section("files", strings.Join(in.Files, "\n"))
	}

	section("changes", changes)

	return b.String()
}

// structured reads an answer that follows schema.
func structured(raw json.RawMessage) (verdict, advice string, ok bool) {
	var out struct{ Verdict, Advice string }

	if len(raw) == 0 || json.Unmarshal(raw, &out) != nil {
		return "", "", false
	}

	return out.Verdict, strings.TrimSpace(out.Advice), true
}

// splitVerdict reads an answer in prose: an optional first line "VERDICT: <word>", then the advice.
func splitVerdict(text string) (verdict, advice string) {
	text = strings.TrimSpace(text)
	first, rest, _ := strings.Cut(text, "\n")

	word, found := strings.CutPrefix(strings.ToLower(strings.Trim(first, "*# \t\r")), "verdict:")
	if !found {
		return "", text
	}

	switch word = strings.Trim(word, "*` .\t"); word {
	case "proceed", "adjust", "stop":
		return word, strings.TrimSpace(rest)
	}

	return "", text
}

// cutMiddle keeps 60 % of limit from the start and 40 % from the end of s.
func cutMiddle(s string, limit int) (string, bool) {
	if len(s) <= limit {
		return s, false
	}

	head, tail := limit*6/10, limit*4/10

	return strings.ToValidUTF8(s[:head], "") + fmt.Sprintf("\n[... %d bytes cut ...]\n", len(s)-head-tail) + strings.ToValidUTF8(s[len(s)-tail:], ""), true
}
