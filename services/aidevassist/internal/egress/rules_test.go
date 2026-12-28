package egress

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/betterleaks/betterleaks/v2/config"
	"github.com/betterleaks/betterleaks/v2/scan"
	"github.com/betterleaks/betterleaks/v2/sources"
)

const ownPrefix = "gitleaks-"

// Alphabets for cycle. None holds the letters in their order: the library drops such a value.
const (
	sixteen = "0123456789abcdef"
	lowered = "q7w2e9r4t1y6u3i8o5p0a"
	mingled = "aB3dE5fG7hJ9kL1mN2pQ4rS6tU8vW0xY"
	eight   = "abcd1234"
)

// cycle is n characters of alphabet in turn. Over whole turns the entropy is the logarithm to base 2
// of the length of alphabet.
func cycle(alphabet string, n int) string {
	return strings.Repeat(alphabet, n/len(alphabet)+1)[:n]
}

func assign(name, value string) string { return name + ` = "` + value + `"` }

// ownSamples are texts by the id of gitleaks, one for each format. None holds a second value or a
// word that gitleaks does not need.
func ownSamples() map[string][]string {
	atlassian := cycle(lowered, 20) + cycle(sixteen[10:], 4)

	return map[string][]string{
		"adobe-client-id":                 {assign("adobe", cycle(sixteen, 32))},
		"bittrex-secret-key":              {assign("bittrex", cycle(lowered, 32))},
		"cloudflare-api-key":              {assign("cloudflare", cycle(eight, 40))},
		"datadog-access-token":            {assign("datadog", cycle(eight, 40))},
		"etsy-access-token":               {assign("etsy", cycle(lowered, 24))},
		"flutterwave-public-key":          {"FLWPUBK" + "_TEST-" + cycle(sixteen, 32) + "-X"},
		"jfrog-api-key":                   {assign("jfrog", cycle(lowered, 73))},
		"jfrog-identity-token":            {assign("artifactory", cycle(lowered, 64))},
		"lob-pub-api-key":                 {assign("lob", "test"+"_pub_"+cycle(sixteen, 31))},
		"alibaba-access-key-id":           {"LT" + "AI" + cycle(lowered, 20)},
		"algolia-api-key":                 {assign("algolia", cycle(lowered, 32))},
		"alibaba-secret-key":              {assign("alibaba", cycle(lowered, 30))},
		"artifactory-api-key":             {"AK" + "Cp" + cycle(mingled, 69)},
		"artifactory-reference-token":     {"cmV" + "md" + cycle(mingled, 59)},
		"azure-ad-client-secret":          {"aB3" + "4Q~" + cycle(mingled, 31)},
		"clickhouse-cloud-api-secret-key": {"4b" + "1d" + cycle(mingled, 38)},
		"planetscale-api-token":           {"pscale" + "_tkn_" + cycle(mingled, 43)},
		"twilio-api-key":                  {"S" + "K" + cycle(sixteen, 32)},
		"vault-service-token":             {"s" + "." + cycle(mingled, 24)},
		"atlassian-api-token":             {assign("atlassian", atlassian), assign("confluence", atlassian), assign("jira", atlassian)},
		"flyio-access-token": {
			"fo1" + "_" + cycle(mingled, 43), "fm1a" + "_" + cycle(mingled, 100),
			"fm1r" + "_" + cycle(mingled, 100), "fm2" + "_" + cycle(mingled, 100),
		},
		"sourcegraph-access-token": {"sourcegraph uses " + cycle(sixteen, 40)},
	}
}

// scannerWith has only the given rules, so that no other rule can answer for them.
func scannerWith(t *testing.T, rules ...config.Rule) *scan.Scanner {
	t.Helper()

	s, err := scan.New(&config.Config{Rules: rules}, scannerOptions()...)
	if err != nil {
		t.Fatal(err)
	}

	return s
}

// ownRule is the own rule for an id of gitleaks.
func ownRule(t *testing.T, id string) config.Rule {
	t.Helper()

	for _, rule := range ownRules() {
		if rule.ID == ownPrefix+id {
			return rule
		}
	}

	t.Fatalf("no own rule for %s", id)

	return config.Rule{}
}

func TestOwnRules(t *testing.T) {
	rules, samples := ownRules(), ownSamples()

	if len(rules) != 22 || len(samples) != 22 {
		t.Errorf("%d rules and samples for %d, want 22 each", len(rules), len(samples))
	}

	for _, rule := range rules {
		id, ok := strings.CutPrefix(rule.ID, ownPrefix)
		if !ok || len(samples[id]) == 0 {
			t.Errorf("%s: a prefix %v, %d samples", rule.ID, ok, len(samples[id]))
		}

		if rule.Description == "" || len(rule.Keywords) == 0 || rule.ValidateExpr != "" || rule.AnalyzeExpr != "" || rule.RevokeExpr != "" {
			t.Errorf("%s is incomplete or asks a provider", rule.ID)
		}

		for _, keyword := range rule.Keywords {
			if keyword != strings.ToLower(keyword) {
				t.Errorf("%s: the keyword %s is not in lower case", rule.ID, keyword)
			}
		}
	}
}

func TestEveryOwnRuleFindsItsSamples(t *testing.T) {
	full := mustScanner(t)

	for id, texts := range ownSamples() {
		t.Run(id, func(t *testing.T) {
			alone := libraryScan(scannerWith(t, ownRule(t, id)))

			for _, text := range texts {
				wantFound(t, alone, text, true)
				wantFound(t, full, text, true)
			}
		})
	}
}

// The reason why these six rules were added although the library has a rule of the same or a similar
// name. A rule of the library that needs a second value would miss the sample anyway, so it runs
// without its components.
func TestTheRuleOfTheLibraryMissesTheSamples(t *testing.T) {
	cfg, err := config.Default()
	if err != nil {
		t.Fatal(err)
	}

	samples := ownSamples()

	for id, similar := range map[string]string{
		"cloudflare-api-key":       "cloudflare-api-key.1",
		"datadog-access-token":     "datadog-application-key",
		"etsy-access-token":        "etsy-open-api-key",
		"atlassian-api-token":      "atlassian-api-token",
		"flyio-access-token":       "flyio-access-token",
		"sourcegraph-access-token": "sourcegraph-access-token",
	} {
		t.Run(id, func(t *testing.T) {
			rule, ok := cfg.Rule(similar)
			if !ok {
				t.Fatalf("the library has no rule %s", similar)
			}

			rule.Components, rule.SkipReport = nil, false

			for _, text := range samples[id] {
				wantFound(t, libraryScan(scannerWith(t, rule)), text, false)
			}
		})
	}
}

func TestTheFiltersOfOwnRules(t *testing.T) {
	// gitleaks allows a Vault token of letters only, and drops an entropy at the limit.
	letters := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return -1
		}

		return r
	}, mingled)

	wantFound(t, libraryScan(scannerWith(t, ownRule(t, "vault-service-token"))), "s."+cycle(letters, 24), false)
	wantFound(t, libraryScan(scannerWith(t, ownRule(t, "cloudflare-api-key"))), assign("cloudflare", cycle("ab12", 40)), false)
}

// oneText is a source with a single fragment.
type oneText string

func (s oneText) Fragments(_ context.Context, yield sources.FragmentsFunc) error {
	return yield(sources.Fragment{Raw: string(s)}, nil)
}

func TestScanAndScanSpansAgree(t *testing.T) {
	cfg, err := secretRules()
	if err != nil {
		t.Fatal(err)
	}

	s, err := scan.New(cfg, scannerOptions()...)
	if err != nil {
		t.Fatal(err)
	}

	texts := []string{"Summarize the package.", "token = " + liveToken}
	for _, samples := range ownSamples() {
		texts = append(texts, samples...)
	}

	for i, text := range texts {
		summary, err := s.Scan(context.Background(), oneText(text), nil)
		if err != nil {
			t.Fatal(err)
		}

		if found, err := libraryScan(s)(context.Background(), text); err != nil || found != (summary.Findings > 0) {
			t.Errorf("text %d: ScanSpans %v (%v), Scan %d findings", i, found, err, summary.Findings)
		}
	}
}

func TestEveryExpressionCompiles(t *testing.T) {
	cfg, err := secretRules()
	if err != nil {
		t.Fatal(err)
	}

	if _, err := scan.New(cfg, append(scannerOptions(), scan.WithPrecompile())...); err != nil {
		t.Error(err)
	}
}

// pathBound are the ids of gitleaks whose rule in the library reports only in a file of a certain
// name. The scanner gets no path, so these never report. gitleaks 8.30.1 binds the same ones to a
// path and got its input without one.
var pathBound = []string{
	"freemius-secret-key", "hashicorp-tf-password", "kubernetes-secret-yaml", "nuget-config-password", "pkcs12-file",
}

// Every id of gitleaks 8.30.1 has an own rule, or a rule of the library that reports alone and,
// but for those of pathBound, without a path. This also guards updates of the library.
func TestEveryIDOfGitleaksIsCovered(t *testing.T) {
	raw, err := os.ReadFile("testdata/gitleaks-8.30.1-ids.txt")
	if err != nil {
		t.Fatal(err)
	}

	ids := strings.Fields(string(raw))
	if len(ids) != 222 {
		t.Fatalf("%d ids, want 222", len(ids))
	}

	cfg, err := secretRules()
	if err != nil {
		t.Fatal(err)
	}

	var bound []string

	for _, id := range ids {
		if _, ok := cfg.Rule(ownPrefix + id); ok {
			continue
		}

		rule, ok := cfg.Rule(id)
		needsAnother := slices.ContainsFunc(rule.Components, func(c config.Component) bool { return !c.Optional })

		if !ok || rule.SkipReport || needsAnother {
			t.Errorf("%s: in the library %v, skipReport %v, needs a second value %v", id, ok, rule.SkipReport, needsAnother)
		}

		if rule.Path != "" {
			bound = append(bound, id)
		}
	}

	slices.Sort(bound)

	if !slices.Equal(bound, pathBound) {
		t.Errorf("rules bound to a path: %v, want %v", bound, pathBound)
	}
}
