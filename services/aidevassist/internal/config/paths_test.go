package config

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultPathAndStateDirFollowXDG(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "/xdg/config")
	t.Setenv("XDG_STATE_HOME", "/xdg/state")

	if got, err := DefaultPath(); err != nil || got != "/xdg/config/aidevassist/config.toml" {
		t.Errorf("DefaultPath() = %q, %v", got, err)
	}

	if got, err := StateDir(); err != nil || got != "/xdg/state/aidevassist" {
		t.Errorf("StateDir() = %q, %v", got, err)
	}
}

func TestDefaultPathFallsBackToHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	// A relative XDG value is ignored, as the XDG specification says.
	t.Setenv("XDG_CONFIG_HOME", "relative")
	t.Setenv("XDG_STATE_HOME", "")

	if got, _ := DefaultPath(); got != filepath.Join(home, ".config", "aidevassist", "config.toml") {
		t.Errorf("DefaultPath() = %q", got)
	}

	if got, _ := StateDir(); got != filepath.Join(home, ".local", "state", "aidevassist") {
		t.Errorf("StateDir() = %q", got)
	}
}

func TestDefaultsAreEmptyAndPathless(t *testing.T) {
	c := Defaults()
	if c.Path() != "" || c.IsSet("explore.max_lenses") {
		t.Errorf("Defaults() = path %q, set %v", c.Path(), c.IsSet("explore.max_lenses"))
	}
}

func TestLoadedConfigKnowsItsPath(t *testing.T) {
	path := write(t, "[explore]\nmax_lenses = 5\n")

	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}

	if c.Path() != path || !c.IsSet("explore.max_lenses") {
		t.Errorf("path %q, set %v", c.Path(), c.IsSet("explore.max_lenses"))
	}
}

func TestIsExternal(t *testing.T) {
	k := Key{External: []string{"external"}}

	if !k.IsExternal("external") || k.IsExternal("claude_p") || k.IsExternal(int64(1)) {
		t.Error("IsExternal must be true only for a listed string")
	}
}

func TestClamp(t *testing.T) {
	k := Key{Min: 10, Max: 20}

	cases := []struct {
		in      any
		want    any
		changed bool
	}{
		{int64(5), int64(10), true},
		{int64(25), int64(20), true},
		{int64(15), int64(15), false},
		{"text", "text", false},
	}

	for _, c := range cases {
		if got, changed := Clamp(k, c.in); got != c.want || changed != c.changed {
			t.Errorf("Clamp(%v) = %v, %v; want %v, %v", c.in, got, changed, c.want, c.changed)
		}
	}

	// A key without bounds never changes.
	if got, changed := Clamp(Key{}, int64(99)); got != int64(99) || changed {
		t.Errorf("unbounded Clamp = %v, %v", got, changed)
	}
}

func TestFormat(t *testing.T) {
	cases := map[string]any{
		"text": "text", "42": int64(42), "0.5": 0.5, "true": true, "a,b": []string{"a", "b"}, "7": 7,
	}

	for want, in := range cases {
		if got := Format(in); got != want {
			t.Errorf("Format(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestRgLimitKey(t *testing.T) {
	k, ok := Lookup("explore.limits.rg")
	if !ok || k.Class != Strict || k.Default != int64(4) || k.Min != 1 || k.Max != 32 {
		t.Errorf("explore.limits.rg = %+v, %v; want a strict key, default 4, range 1..32", k, ok)
	}

	if err := InRange(k, int64(0)); err == nil {
		t.Error("0 must be refused")
	}
}

func TestLanguageServerKeys(t *testing.T) {
	cases := map[string]struct{ def, lo, hi int64 }{
		"explore.limits.lsp_instances":                  {6, 1, 16},
		"explore.lsp.typescript.max_tsserver_memory_mb": {4096, 256, 65536},
		"explore.lsp.cold_start_timeout_ms":             {60000, 1000, 600000},
		"explore.lsp.idle_shutdown_ms":                  {600000, 1000, 86400000},
		"explore.lsp.max_open_documents":                {64, 1, 1024},
	}

	for name, want := range cases {
		k, ok := Lookup(name)
		if !ok || k.Class != Strict || k.Default != want.def || k.Min != want.lo || k.Max != want.hi {
			t.Errorf("%s = %+v, %v; want a strict key, default %d, range %d..%d", name, k, ok, want.def, want.lo, want.hi)
		}
	}
}

func TestTSServerPathKeyDefaultsToAutomatic(t *testing.T) {
	k, ok := Lookup("explore.lsp.typescript.tsserver_path")
	if !ok || k.Class != Strict || k.Default != "" {
		t.Errorf("key = %+v, %v; want a strict key with an empty default (automatic)", k, ok)
	}
}

func TestCBMKeys(t *testing.T) {
	ints := map[string]struct{ def, lo, hi int64 }{
		"explore.cbm.max_output_tokens": {1500, 100, 20000},
		"explore.cbm.idle_shutdown_ms":  {600000, 1000, 86400000},
	}

	for name, want := range ints {
		k, ok := Lookup(name)
		if !ok || k.Class != Strict || k.Default != want.def || k.Min != want.lo || k.Max != want.hi {
			t.Errorf("%s = %+v, %v; want a strict key, default %d, range %d..%d", name, k, ok, want.def, want.lo, want.hi)
		}
	}

	if k, ok := Lookup("explore.cbm.reindex_on_stale"); !ok || k.Class != Strict || k.Kind != KindBool || k.Default != true {
		t.Errorf("reindex_on_stale = %+v, %v; want a strict bool, default true", k, ok)
	}

	k, ok := Lookup("explore.cbm.mode")
	if !ok || k.Class != Strict || k.Default != "mcp" || len(k.Enum) != 2 {
		t.Fatalf("mode = %+v, %v; want a strict enum, default mcp", k, ok)
	}

	if err := InRange(k, "ssh"); err == nil && len(k.Enum) == 2 {
		// the enum is enforced by the loader, not by InRange; only check the declared values
		if k.Enum[0] != "mcp" || k.Enum[1] != "cli" {
			t.Errorf("enum = %v", k.Enum)
		}
	}
}

func TestLimitKeys(t *testing.T) {
	want := map[string]struct{ def, lo, hi int64 }{
		"explore.limits.lenses_per_call": {4, 1, 12},
		"explore.limits.lenses_global":   {8, 1, 64},
		"explore.limits.calls_per_conn":  {2, 1, 16},
		"explore.limits.d1":              {8, 1, 64},
	}

	for name, w := range want {
		k, ok := Lookup(name)
		if !ok || k.Class != Strict || k.Kind != KindInt || k.Default != w.def || k.Min != w.lo || k.Max != w.hi {
			t.Errorf("%s = %+v, %v; want a strict int, default %d, range %d..%d", name, k, ok, w.def, w.lo, w.hi)
		}
	}
}

func TestClaudePBudgetKey(t *testing.T) {
	k, ok := Lookup("loop.claude_p.max_budget_usd")
	if !ok || k.Class != Strict || k.Kind != KindFloat || k.Default != 0.25 {
		t.Fatalf("key = %+v, %v", k, ok)
	}

	if _, err := Load(write(t, "[loop.claude_p]\nmax_budget_usd = 0\n")); err == nil {
		t.Error("a zero budget must be refused")
	}
}

func TestConceptTimeoutKey(t *testing.T) {
	k, ok := Lookup("explore.concept.timeout_ms")
	if !ok || k.Class != Strict || k.Kind != KindInt || k.Default != int64(90000) || k.Min != 5000 || k.Max != 600000 {
		t.Fatalf("key = %+v, %v", k, ok)
	}
}

func TestTokenFileKeysAreOptionalStrictPaths(t *testing.T) {
	for _, name := range []string{"llm.token_file", "decide.token_file"} {
		k, ok := Lookup(name)
		if !ok || k.Class != Strict || k.Default != "" || k.Required {
			t.Fatalf("%s = %+v, %v", name, k, ok)
		}
	}

	if _, err := Load(write(t, "[decide]\ntoken_file = \"rel\"\n")); err == nil {
		t.Error("a relative decide.token_file must be refused")
	}

	if cfg, err := Load(write(t, "")); err != nil || len(cfg.Missing()) > 0 && strings.Contains(names(cfg.Missing()), "token_file") {
		t.Errorf("token files must not be required: %v", err)
	}

	if _, err := Load(write(t, "[llm]\ntoken_file = \"relative/token\"\n")); err == nil {
		t.Error("a relative path must be refused")
	}

	if _, err := Load(write(t, "[llm]\ntoken_file = \"/home/u/.config/aidevassist/llm-token\"\n")); err != nil {
		t.Errorf("an absolute path is valid: %v", err)
	}
}

func TestNPXLaunchKeys(t *testing.T) {
	cases := map[string]string{
		"explore.bin.npx":                           "npx",
		"explore.lsp.typescript.package":            "typescript-language-server@6",
		"explore.lsp.typescript.typescript_package": "typescript@5",
	}

	for name, def := range cases {
		k, ok := Lookup(name)
		if !ok || k.Class != Strict || k.Kind != KindString || k.Default != def || len(k.External) != 0 {
			t.Errorf("%s = %+v, %v; want a strict string key with default %q and no external values", name, k, ok, def)
		}
	}
}

func TestTSLSKeyIsRemoved(t *testing.T) {
	if k, ok := Lookup("explore.bin.tsls"); ok {
		t.Errorf("explore.bin.tsls = %+v; the key was replaced by explore.bin.npx", k)
	}
}
