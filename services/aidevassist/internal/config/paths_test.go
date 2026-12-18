package config

import (
	"path/filepath"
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
