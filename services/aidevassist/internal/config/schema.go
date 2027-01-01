// Package config holds the daemon configuration: its schema with a class per key, the loader for
// ~/.config/aidevassist/config.toml and the writer behind `aidevassist config set`.
package config

import (
	"errors"
	"fmt"
	"math"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/dataclass"
)

// Class says who may set a key.
type Class string

const (
	// Strict keys come from the daemon configuration only. A project file that sets one is an error.
	Strict Class = "strict"
	// Policy keys decide where data may go. A project may set them; loosening needs trust.
	Policy Class = "policy"
	// Tuning keys are budgets and timeouts. A project may set them within the daemon's bounds.
	Tuning Class = "tuning"
	// Restrict keys only narrow what is allowed. A project adds to the daemon's list and cannot
	// remove from it.
	Restrict Class = "restrict"
)

// Kind is the value type of a key.
type Kind int

// Value types. Loaded values are string, int64, float64, bool or []string.
const (
	KindString Kind = iota
	KindInt
	KindFloat
	KindBool
	KindStrings
)

// Key describes one configuration key.
type Key struct {
	Name    string
	Class   Class
	Kind    Kind
	Default any
	// Enum lists the allowed values of a string key or the allowed elements of a list key.
	Enum []string
	// Min and Max bound an integer key, inclusive. Both zero means unbounded.
	Min, Max int64
	// Required keys must be set explicitly while `Config.needs` says they are needed; `config check` reports them with Prompt.
	Required bool
	Prompt   string
	// External lists the values that send data to a recipient other than this machine and Claude.
	// A project that selects one of them needs trust.
	External []string

	check func(any) error
}

// IsExternal reports whether value activates a recipient outside this machine and Claude.
func (k Key) IsExternal(value any) bool {
	s, ok := value.(string)

	return ok && slices.Contains(k.External, s)
}

const (
	backendClaudeP  = "claude_p"
	backendExternal = "external"
	backendOpencode = "opencode_run"
	backendRoute    = "route"
	backendTypesafe = "typesafe"
	// planLocal is the mode of explore.plan.mode that plans with embed.url.
	planLocal = "local"
)

var schema = []Key{
	{Name: "decide.backend", Class: Strict, Default: backendTypesafe, Enum: []string{backendTypesafe, backendClaudeP, backendOpencode}},
	{Name: "decide.url", Class: Strict, Default: "http://127.0.0.1:8080", Required: true, Prompt: "Decision model endpoint (SystemOne base URL)", check: checked(checkURL)},
	{Name: "decide.model", Class: Strict, Default: "jev-latest", check: checked(checkNonEmpty)},
	{Name: "decide.token_file", Class: Strict, Default: "", check: checked(checkAbsPathOrEmpty)},
	{Name: "decide.timeout_ms", Class: Strict, Kind: KindInt, Default: int64(15000), Min: 100, Max: 60000},
	{Name: "decide.fallback", Class: Strict, Default: "off", Enum: []string{"off", backendClaudeP, backendOpencode}},
	{Name: "decide.claude_p.model", Class: Strict, Default: "claude-haiku-5-5", check: checked(checkNonEmpty)},
	{Name: "decide.opencode_run.model", Class: Strict, Default: "", Prompt: "opencode model for decisions (provider/model)", check: checked(checkModel)},
	{Name: "decide.egress", Class: Strict, Default: "auto", Enum: []string{"auto", "on", "off"}},
	{Name: "embed.url", Class: Strict, Default: "http://127.0.0.1:8081/v1", Prompt: "Embedding endpoint (needed for explore.plan.mode = local)", check: checked(checkURL)},
	{Name: "embed.model", Class: Strict, Default: "nomic-embed-text-v1.5", check: checked(checkNonEmpty)},
	{Name: "llm.url", Class: Strict, Default: "http://127.0.0.1:3001", Prompt: "External LLM endpoint (needed for loop.backend = external or advise.backend = external)", check: checked(checkURL)},
	{Name: "llm.token_file", Class: Strict, Default: "", check: checked(checkAbsPathOrEmpty)},
	{Name: "llm.max_tokens", Class: Strict, Kind: KindInt, Default: int64(0), Min: 0, Max: 1000000},
	{Name: "llm.models", Class: Strict, Kind: KindStrings, Default: []string{}},
	{Name: "llm.strict_public_remote", Class: Strict, Kind: KindBool, Default: false},
	{Name: "opencode_run.config_dir", Class: Strict, Default: "", check: checked(checkAbsPathOrEmpty)},
	{Name: "loop.backend", Class: Policy, Default: backendClaudeP, Enum: []string{backendClaudeP, backendExternal, backendRoute, backendOpencode}, External: []string{backendExternal, backendOpencode}},
	{Name: "loop.fallback", Class: Strict, Default: backendClaudeP, Enum: []string{backendClaudeP, backendOpencode}},
	{Name: "loop.project_may_set", Class: Strict, Kind: KindStrings, Default: []string{backendClaudeP, backendExternal, backendRoute}, Enum: []string{backendClaudeP, backendExternal, backendRoute, backendOpencode}},
	{Name: "loop.claude_p.model", Class: Strict, Default: "haiku"},
	{Name: "loop.claude_p.max_budget_usd", Class: Strict, Kind: KindFloat, Default: 0.25, check: checked(checkBudget)},
	{Name: "loop.claude_p.max_children", Class: Strict, Kind: KindInt, Default: int64(2), Min: 1, Max: 16},
	{Name: "loop.opencode_run.model", Class: Strict, Default: "", Prompt: "opencode model for generative work, plans and concept lenses (provider/model)", check: checked(checkModel)},
	{Name: "loop.opencode_run.max_budget_usd", Class: Strict, Kind: KindFloat, Default: 0.25, check: checked(checkBudget)},
	{Name: "loop.opencode_run.max_children", Class: Strict, Kind: KindInt, Default: int64(2), Min: 1, Max: 16},
	{Name: "advise.mode", Class: Strict, Default: "off", Enum: []string{"off", "brief", "full"}},
	{Name: "advise.backend", Class: Strict, Default: backendClaudeP, Enum: []string{backendClaudeP, backendExternal, backendOpencode}},
	{Name: "advise.fallback", Class: Strict, Default: backendClaudeP, Enum: []string{backendClaudeP, backendOpencode}},
	{Name: "advise.max_calls", Class: Strict, Kind: KindInt, Default: int64(4), Min: 1, Max: 100},
	{Name: "advise.subagents", Class: Strict, Kind: KindBool, Default: false},
	{Name: "advise.timeout_ms", Class: Strict, Kind: KindInt, Default: int64(110000), Min: 10000, Max: 115000},
	{Name: "advise.max_advice_bytes", Class: Strict, Kind: KindInt, Default: int64(8000), Min: 500, Max: 40000},
	{Name: "advise.brief.diff_bytes", Class: Strict, Kind: KindInt, Default: int64(60000), Min: 1000, Max: 400000},
	{Name: "advise.full.config_dir", Class: Strict, Default: "", check: checked(checkAbsPathOrEmpty)},
	{Name: "advise.full.settle_ms", Class: Strict, Kind: KindInt, Default: int64(2000), Min: 0, Max: 10000},
	{Name: "advise.claude_p.model", Class: Strict, Default: "auto", check: checked(checkNonEmpty)},
	{Name: "advise.claude_p.effort", Class: Strict, Default: "medium", Enum: []string{"low", "medium", "high", "xhigh", "max"}},
	{Name: "advise.claude_p.max_turns", Class: Strict, Kind: KindInt, Default: int64(12), Min: 1, Max: 50},
	{Name: "advise.claude_p.max_budget_usd", Class: Strict, Kind: KindFloat, Default: 3.0, check: checked(checkBudget)},
	{Name: "advise.opencode_run.model", Class: Strict, Default: "", Prompt: "opencode model for advise (provider/model)", check: checked(checkModel)},
	{Name: "advise.opencode_run.max_turns", Class: Strict, Kind: KindInt, Default: int64(12), Min: 1, Max: 50},
	{Name: "advise.opencode_run.max_budget_usd", Class: Strict, Kind: KindFloat, Default: 3.0, check: checked(checkBudget)},
	{Name: "advise.external.model", Class: Strict, Default: ""},
	{Name: "advise.external.reasoning_effort", Class: Strict, Default: "low", Enum: []string{"low", "medium", "high"}},
	{Name: "advise.external.max_tokens", Class: Strict, Kind: KindInt, Default: int64(0), Min: 0, Max: 1000000},
	{Name: "egress.tracked_only", Class: Strict, Kind: KindBool, Default: true},
	{Name: "egress.scan_secrets", Class: Strict, Kind: KindBool, Default: true},
	{Name: "data_classes.c2", Class: Restrict, Kind: KindStrings, Default: []string{}, check: checked(checkPatterns)},
	{Name: "data_classes.c3", Class: Restrict, Kind: KindStrings, Default: []string{"**/.env*", "**/*.pem", "**/*.key", "**/*.p12", "**/*.pfx", "**/id_rsa*", "**/id_dsa*", "**/id_ecdsa*", "**/id_ed25519*"}, check: checked(checkPatterns)},
	{Name: "project.file", Class: Strict, Default: ".aidevassist.toml", check: checked(checkFileName)},
	{Name: "project.require_trust", Class: Strict, Kind: KindBool, Default: true},
	{Name: "build.docs_dir", Class: Policy, Default: "", check: checked(checkDocsDir)},
	{Name: "gates.accept", Class: Strict, Kind: KindFloat, Default: 0.85, check: checked(checkUnitInterval)},
	{Name: "gates.reject", Class: Strict, Kind: KindFloat, Default: 0.35, check: checked(checkUnitInterval)},
	{Name: "daemon.idle_exit_ms", Class: Strict, Kind: KindInt, Default: int64(1800000), Min: 0, Max: 86400000},
	{Name: "daemon.drain_timeout_ms", Class: Strict, Kind: KindInt, Default: int64(30000), Min: 1000, Max: 35000},
	{Name: "debug.collect", Class: Strict, Kind: KindBool, Default: false},
	{Name: "debug.max_mb", Class: Strict, Kind: KindInt, Default: int64(100), Min: 1, Max: 10000},
	{Name: "debug.keep_days", Class: Strict, Kind: KindInt, Default: int64(30), Min: 1, Max: 365},
	{Name: "explore.max_lenses", Class: Strict, Kind: KindInt, Default: int64(12), Min: 1, Max: 12},
	{Name: "explore.tokens_per_lens", Class: Tuning, Kind: KindInt, Default: int64(300), Min: 50, Max: 2000},
	{Name: "explore.evidence_per_lens", Class: Tuning, Kind: KindInt, Default: int64(8), Min: 1, Max: 32},
	{Name: "explore.timeout_ms", Class: Tuning, Kind: KindInt, Default: int64(20000), Min: 1000, Max: 120000},
	{Name: "explore.limits.search", Class: Strict, Kind: KindInt, Default: int64(4), Min: 1, Max: 32},
	{Name: "explore.limits.lenses_per_call", Class: Strict, Kind: KindInt, Default: int64(4), Min: 1, Max: 12},
	{Name: "explore.limits.lenses_global", Class: Strict, Kind: KindInt, Default: int64(8), Min: 1, Max: 64},
	{Name: "explore.limits.calls_per_conn", Class: Strict, Kind: KindInt, Default: int64(2), Min: 1, Max: 16},
	{Name: "explore.limits.d1", Class: Strict, Kind: KindInt, Default: int64(8), Min: 1, Max: 64},
	{Name: "explore.limits.lsp_instances", Class: Strict, Kind: KindInt, Default: int64(6), Min: 1, Max: 16},
	{Name: "explore.lsp.typescript.package", Class: Strict, Default: "typescript@7", check: checked(checkNonEmpty)},
	{Name: "explore.lsp.cold_start_timeout_ms", Class: Strict, Kind: KindInt, Default: int64(60000), Min: 1000, Max: 600000},
	{Name: "explore.lsp.idle_shutdown_ms", Class: Strict, Kind: KindInt, Default: int64(600000), Min: 1000, Max: 86400000},
	{Name: "explore.lsp.max_open_documents", Class: Strict, Kind: KindInt, Default: int64(64), Min: 1, Max: 1024},
	{Name: "explore.lsp.go.package", Class: Strict, Default: "golang.org/x/tools/gopls@v0.25.0", check: checked(checkNonEmpty)},
	{Name: "explore.plan.mode", Class: Policy, Default: backendClaudeP, Enum: []string{backendClaudeP, planLocal, "off", backendOpencode}, External: []string{planLocal, backendOpencode}},
	{Name: "explore.concept.mode", Class: Policy, Default: "off", Enum: []string{"off", backendClaudeP, backendOpencode}, External: []string{backendOpencode}},
	{Name: "explore.concept.timeout_ms", Class: Strict, Kind: KindInt, Default: int64(90000), Min: 5000, Max: 600000},
	{Name: "explore.cbm.mode", Class: Strict, Default: "mcp", Enum: []string{"mcp", "cli"}},
	{Name: "explore.cbm.max_output_tokens", Class: Strict, Kind: KindInt, Default: int64(1500), Min: 100, Max: 20000},
	{Name: "explore.cbm.reindex_on_stale", Class: Strict, Kind: KindBool, Default: true},
	{Name: "explore.cbm.index_timeout_ms", Class: Strict, Kind: KindInt, Default: int64(120000), Min: 1000, Max: 900000},
	{Name: "explore.cbm.idle_shutdown_ms", Class: Strict, Kind: KindInt, Default: int64(600000), Min: 1000, Max: 86400000},

	{Name: "explore.bin.git", Class: Strict, Default: "git", check: checked(checkCommand)},
	{Name: "explore.bin.cbm", Class: Strict, Default: "codebase-memory-mcp", check: checked(checkCommand)},
	{Name: "explore.bin.npx", Class: Strict, Default: "npx", check: checked(checkCommand)},
	{Name: "explore.bin.node", Class: Strict, Default: "node", check: checked(checkCommand)},
	{Name: "explore.bin.go", Class: Strict, Default: "go", check: checked(checkCommand)},
	{Name: "explore.bin.claude", Class: Strict, Default: "claude", check: checked(checkCommand)},
	{Name: "explore.bin.opencode", Class: Strict, Default: "opencode", check: checked(checkCommand)},
}

var byName = func() map[string]Key {
	m := make(map[string]Key, len(schema))
	for _, k := range schema {
		m[k.Name] = k
	}

	return m
}()

// Keys returns the schema in its documented order.
func Keys() []Key {
	return append([]Key(nil), schema...)
}

// Lookup returns the key with the given dotted name.
func Lookup(name string) (Key, bool) {
	k, ok := byName[name]

	return k, ok
}

// Coerce converts a decoded TOML value to the key's type and checks its enum and format.
// It does not check integer bounds; see InRange and Clamp.
func Coerce(k Key, raw any) (any, error) {
	if _, ok := raw.(twice); ok {
		return nil, errors.New("defined more than once, in the quoted and in the nested form")
	}

	v, err := convert(k, raw)
	if err != nil {
		return nil, err
	}

	if k.check != nil {
		if err := k.check(v); err != nil {
			return nil, err
		}
	}

	return v, nil
}

func convert(k Key, raw any) (any, error) {
	switch k.Kind {
	case KindString:
		s, ok := raw.(string)
		if !ok {
			return nil, fmt.Errorf("expected a string, got %T", raw)
		}

		return s, checkEnum(k, s)
	case KindInt:
		switch n := raw.(type) {
		case int64:
			return n, nil
		case int:
			return int64(n), nil
		}

		return nil, fmt.Errorf("expected an integer, got %T", raw)
	case KindFloat:
		switch n := raw.(type) {
		case float64:
			return n, nil
		case int64:
			return float64(n), nil
		}

		return nil, fmt.Errorf("expected a number, got %T", raw)
	case KindBool:
		b, ok := raw.(bool)
		if !ok {
			return nil, fmt.Errorf("expected true or false, got %T", raw)
		}

		return b, nil
	case KindStrings:
		return convertStrings(k, raw)
	}

	return nil, fmt.Errorf("unsupported kind %d", k.Kind)
}

func convertStrings(k Key, raw any) (any, error) {
	var items []any

	switch list := raw.(type) {
	case []any:
		items = list
	case []string:
		for _, s := range list {
			items = append(items, s)
		}
	default:
		return nil, fmt.Errorf("expected a list of strings, got %T", raw)
	}

	out := make([]string, 0, len(items))

	for _, item := range items {
		s, ok := item.(string)
		if !ok {
			return nil, fmt.Errorf("expected a list of strings, got an element of type %T", item)
		}

		if err := checkEnum(k, s); err != nil {
			return nil, err
		}

		out = append(out, s)
	}

	return out, nil
}

func checkEnum(k Key, s string) error {
	if len(k.Enum) > 0 && !slices.Contains(k.Enum, s) {
		return fmt.Errorf("%q is not one of %s", s, strings.Join(k.Enum, ", "))
	}

	return nil
}

// InRange reports an integer value outside the key's bounds.
func InRange(k Key, v any) error {
	n, ok := v.(int64)
	if !ok || (k.Min == 0 && k.Max == 0) || (n >= k.Min && n <= k.Max) {
		return nil
	}

	return fmt.Errorf("%d is outside %d..%d", n, k.Min, k.Max)
}

// Clamp limits an integer value to the key's bounds and reports whether it changed.
func Clamp(k Key, v any) (any, bool) {
	n, ok := v.(int64)
	if !ok || InRange(k, v) == nil {
		return v, false
	}

	return min(max(n, k.Min), k.Max), true
}

// ParseValue converts a command-line string to the key's type. Lists are comma-separated.
func ParseValue(k Key, s string) (any, error) {
	switch k.Kind {
	case KindInt:
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("expected an integer, got %q", s)
		}

		return n, nil
	case KindFloat:
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return nil, fmt.Errorf("expected a number, got %q", s)
		}

		return f, nil
	case KindBool:
		b, err := strconv.ParseBool(s)
		if err != nil {
			return nil, fmt.Errorf("expected true or false, got %q", s)
		}

		return b, nil
	case KindStrings:
		out := []string{}

		for part := range strings.SplitSeq(s, ",") {
			if part = strings.TrimSpace(part); part != "" {
				out = append(out, part)
			}
		}

		return out, nil
	}

	return s, nil
}

// Format renders a value for tab-separated output.
func Format(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	case []string:
		return strings.Join(x, ",")
	}

	return fmt.Sprint(v)
}

// checked adapts the check of a T to Key.check. convert has given the value the type of the key's
// kind by then, so a check that wants another type is a mistake in the schema.
func checked[T any](check func(T) error) func(any) error {
	return func(v any) error {
		x, ok := v.(T)
		if !ok {
			return fmt.Errorf("the check wants %T, got %T", x, v)
		}

		return check(x)
	}
}

// checkURL accepts an http or https address with a host. The error does not quote the value: it may
// hold credentials (user:secret@host).
func checkURL(s string) error {
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("not an http(s) URL")
	}

	return nil
}

// checkCommand accepts the name of a command, which is looked up in PATH, or an absolute path. exec
// resolves a relative path with a slash against the working directory of the child: the explored
// repository.
func checkCommand(s string) error {
	if strings.TrimSpace(s) == "" || (!filepath.IsAbs(s) && strings.Contains(s, "/")) {
		return errors.New("must be a command name or an absolute path")
	}

	return nil
}

// checkAbsPathOrEmpty accepts an empty value or an absolute path. The error does not quote the value: it may be a
// token pasted in place of the path of its file.
func checkAbsPathOrEmpty(p string) error {
	if p != "" && !filepath.IsAbs(p) {
		return errors.New("not an absolute path")
	}

	return nil
}

func checkFileName(name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		return fmt.Errorf("%q is not a plain file name", name)
	}

	return nil
}

// docsDirElement is one element of build.docs_dir. It does not start with "-", so that no command
// reads it as an option.
var docsDirElement = regexp.MustCompile(`^[A-Za-z0-9._][A-Za-z0-9._-]*$`)

// checkDocsDir accepts an empty value or a directory relative to the repository root that stays in
// the tree and out of .git. The error does not quote the value: it may come from a project file.
func checkDocsDir(s string) error {
	if s == "" {
		return nil
	}

	invalid := errors.New("must be empty or a directory relative to the repository root: " +
		"at most 128 characters A-Z a-z 0-9 . _ - and /, no element that is ., .. or .git or starts with -")

	if len(s) > 128 {
		return invalid
	}

	for element := range strings.SplitSeq(s, "/") {
		if !docsDirElement.MatchString(element) || element == "." || element == ".." || strings.EqualFold(element, ".git") {
			return invalid
		}
	}

	return nil
}

// opencodeModel is a model of opencode: provider/model, optionally with a variant. It does not start
// with "-", so that opencode cannot read it as an option.
var opencodeModel = regexp.MustCompile(`^[A-Za-z0-9_][^\s/#]*/[^\s#]+(#[^\s#]+)?$`)

// checkModel accepts an empty value, which Missing reports when the model is needed.
func checkModel(s string) error {
	if s != "" && (!opencodeModel.MatchString(s) || strings.ContainsFunc(s, unicode.IsControl)) {
		return errors.New("must be provider/model or provider/model#variant")
	}

	return nil
}

// checkNonEmpty rejects an empty or blank string.
func checkNonEmpty(s string) error {
	if strings.TrimSpace(s) == "" {
		return errors.New("must not be empty")
	}

	return nil
}

// checkUnitInterval and checkBudget refuse a NaN by name: every comparison with it is false, so it
// would pass the range. The range itself refuses the infinities.
func checkUnitInterval(f float64) error {
	if math.IsNaN(f) || f < 0 || f > 1 {
		return errors.New("must be between 0 and 1")
	}

	return nil
}

func checkBudget(f float64) error {
	if math.IsNaN(f) || f <= 0 || f > 20 {
		return errors.New("must be above 0 and at most 20")
	}

	return nil
}

// checkPatterns checks the patterns of a data class.
func checkPatterns(patterns []string) error {
	for _, pattern := range patterns {
		if err := dataclass.Check(pattern); err != nil {
			return fmt.Errorf("pattern %q: %w", pattern, err)
		}
	}

	return nil
}
