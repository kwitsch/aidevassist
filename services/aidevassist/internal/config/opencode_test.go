package config

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func loaded(t *testing.T, toml string) *Config {
	t.Helper()

	cfg, err := Load(write(t, toml))
	if err != nil {
		t.Fatal(err)
	}

	return cfg
}

func TestOpencodeKeys(t *testing.T) {
	for name, want := range map[string]any{
		"explore.bin.opencode": "opencode", "opencode_run.config_dir": "", "decide.opencode_run.model": "",
		"loop.opencode_run.model": "", "loop.opencode_run.max_budget_usd": 0.25, "loop.opencode_run.max_children": int64(2),
		"advise.opencode_run.model": "", "advise.opencode_run.max_turns": int64(12), "advise.opencode_run.max_budget_usd": 3.0,
		"loop.fallback": "claude_p", "advise.fallback": "claude_p",
	} {
		k, ok := Lookup(name)
		if !ok || k.Class != Strict || k.Default != want {
			t.Errorf("%s = %+v, %v; want a strict key with the default %v", name, k, ok, want)
		}
	}

	for name, bounds := range map[string][2]int64{"loop.opencode_run.max_children": {1, 16}, "advise.opencode_run.max_turns": {1, 50}} {
		if k, _ := Lookup(name); k.Min != bounds[0] || k.Max != bounds[1] {
			t.Errorf("%s: %d..%d, want %v", name, k.Min, k.Max, bounds)
		}
	}

	for name, want := range map[string]string{
		"decide.backend": "typesafe,claude_p,opencode_run", "decide.fallback": "off,claude_p,opencode_run",
		"loop.backend": "claude_p,external,route,opencode_run", "loop.project_may_set": "claude_p,external,route,opencode_run",
		"loop.fallback": "claude_p,opencode_run", "advise.backend": "claude_p,external,opencode_run", "advise.fallback": "claude_p,opencode_run",
		"explore.plan.mode": "claude_p,local,off,opencode_run", "explore.concept.mode": "off,claude_p,opencode_run",
	} {
		if k, _ := Lookup(name); strings.Join(k.Enum, ",") != want {
			t.Errorf("enum of %s = %v, want %s", name, k.Enum, want)
		}
	}
}

func TestOpencodeModelValues(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")

	for _, value := range []string{"", "acme/fast", "acme/team/fast", "a_b-1.c/x#high", "_x/y"} {
		if err := Set(path, "loop.opencode_run.model", value); err != nil {
			t.Errorf("Set %q: %v", value, err)
		}
	}

	for _, value := range []string{"fast", "/fast", "acme/", "-m/fast", ".x/y", "acme/fa st", "acme/fast#", "acme/fast#a#b", "a#b/c", "acme/fast\x00", "acme/fast\n"} {
		if err := Set(path, "loop.opencode_run.model", value); err == nil || !strings.Contains(err.Error(), "must be provider/model or provider/model#variant") {
			t.Errorf("Set %q = %v", value, err)
		}
	}
}

func TestSelecting(t *testing.T) {
	for name, c := range map[string]struct{ toml, claude, opencode string }{
		"defaults": {"", "loop.backend,explore.plan.mode", ""},
		"all opencode": {"[decide]\nbackend = \"opencode_run\"\n[loop]\nbackend = \"opencode_run\"\n[advise]\nmode = \"brief\"\nbackend = \"opencode_run\"\n[explore.plan]\nmode = \"opencode_run\"\n[explore.concept]\nmode = \"opencode_run\"\n",
			"", "decide.backend,loop.backend,advise.backend,explore.plan.mode,explore.concept.mode"},
		"active fallbacks": {"[decide]\nfallback = \"opencode_run\"\n[loop]\nbackend = \"external\"\nfallback = \"opencode_run\"\n[advise]\nmode = \"full\"\nbackend = \"external\"\nfallback = \"opencode_run\"\n[explore.plan]\nmode = \"off\"\n",
			"", "decide.fallback,loop.fallback,advise.fallback"},
		"claude fallbacks": {"[decide]\nfallback = \"claude_p\"\n[loop]\nbackend = \"external\"\n[advise]\nmode = \"brief\"\nbackend = \"external\"\n[explore.plan]\nmode = \"off\"\n",
			"decide.fallback,loop.fallback,advise.fallback", ""},
		"inactive fallbacks": {"[decide]\nbackend = \"claude_p\"\nfallback = \"opencode_run\"\n[loop]\nbackend = \"route\"\nfallback = \"opencode_run\"\n[advise]\nbackend = \"opencode_run\"\nfallback = \"opencode_run\"\n[explore.plan]\nmode = \"off\"\n",
			"decide.backend", ""},
		"the reverse": {"[decide]\nbackend = \"opencode_run\"\nfallback = \"claude_p\"\n[loop]\nbackend = \"route\"\n[explore.plan]\nmode = \"off\"\n", "", "decide.backend"},
	} {
		cfg := loaded(t, c.toml)
		if got := strings.Join(cfg.Selecting("claude_p"), ","); got != c.claude {
			t.Errorf("%s: claude_p = %q, want %q", name, got, c.claude)
		}

		if got := strings.Join(cfg.Selecting("opencode_run"), ","); got != c.opencode {
			t.Errorf("%s: opencode_run = %q, want %q", name, got, c.opencode)
		}
	}
}

func TestMissingOpencodeModels(t *testing.T) {
	const url = "[decide]\nurl = \"http://d:1\"\n"

	for name, c := range map[string]struct{ toml, want string }{
		"nothing selected": {url, ""},
		"decide":           {"[decide]\nbackend = \"opencode_run\"\n", "decide.opencode_run.model"},
		"loop":             {url + "[loop]\nbackend = \"opencode_run\"\n", "loop.opencode_run.model"},
		"plan":             {url + "[explore.plan]\nmode = \"opencode_run\"\n", "loop.opencode_run.model"},
		"concept":          {url + "[explore.concept]\nmode = \"opencode_run\"\n", "loop.opencode_run.model"},
		"advise":           {url + "[advise]\nmode = \"brief\"\nbackend = \"opencode_run\"\n", "advise.opencode_run.model"},
		"advise off":       {url + "[advise]\nbackend = \"opencode_run\"\n", ""},
		"set to nothing":   {url + "[loop]\nbackend = \"opencode_run\"\n[loop.opencode_run]\nmodel = \"\"\n", "loop.opencode_run.model"},
		"set":              {url + "[loop]\nbackend = \"opencode_run\"\n[loop.opencode_run]\nmodel = \"a/b\"\n", ""},
	} {
		if got := names(loaded(t, c.toml).Missing()); got != c.want {
			t.Errorf("%s: missing = %q, want %q", name, got, c.want)
		}
	}

	for name, purpose := range map[string]string{"decide": "decisions", "loop": "generative work, plans and concept lenses", "advise": "advise"} {
		if k, _ := Lookup(name + ".opencode_run.model"); k.Prompt != "opencode model for "+purpose+" (provider/model)" {
			t.Errorf("%s: prompt = %q", name, k.Prompt)
		}
	}
}

func TestDecideExternal(t *testing.T) {
	const near, far = "url = \"http://127.0.0.1:1\"\n", "url = \"http://192.0.2.1:1\"\n"

	for _, c := range []struct {
		toml string
		want bool
	}{
		{near, false},
		{far, true},
		{near + "backend = \"opencode_run\"\n", true},
		{near + "fallback = \"opencode_run\"\n", true},
		{near + "fallback = \"claude_p\"\n", false},
		{far + "backend = \"claude_p\"\nfallback = \"opencode_run\"\n", false},
		{far + "backend = \"opencode_run\"\nfallback = \"claude_p\"\n", true},
	} {
		if got := loaded(t, "[decide]\n"+c.toml).DecideExternal(); got != c.want {
			t.Errorf("%q: DecideExternal = %v", c.toml, got)
		}
	}

	if cfg := loaded(t, "[decide]\n"+far+"backend = \"opencode_run\"\n"); cfg.DecideRemote() || cfg.DecideEgress() {
		t.Error("decide.url counts although opencode answers")
	}
}

func TestOpencodeBudgetsAreChecked(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")

	for _, key := range []string{"loop.opencode_run.max_budget_usd", "advise.opencode_run.max_budget_usd"} {
		for _, value := range []string{"0", "21", "nan"} {
			if err := Set(path, key, value); err == nil {
				t.Errorf("Set(%s, %s) succeeded", key, value)
			}
		}
	}

	if err := Set(path, "opencode_run.config_dir", "rel"); err == nil {
		t.Error("a relative config_dir was accepted")
	}

	if got := Defaults().Strings("loop.project_may_set"); slices.Contains(got, "opencode_run") {
		t.Errorf("default loop.project_may_set = %v", got)
	}
}

// opencode_run sends data to a model of the project's choice, a recipient outside this machine and
// Claude: every policy key that can select it needs trust, whatever model is set.
func TestOpencodeIsExternal(t *testing.T) {
	for _, name := range []string{"loop.backend", "explore.plan.mode", "explore.concept.mode"} {
		if k, _ := Lookup(name); !k.IsExternal("opencode_run") || k.IsExternal("claude_p") {
			t.Errorf("%s: external values %v", name, k.External)
		}
	}
}
