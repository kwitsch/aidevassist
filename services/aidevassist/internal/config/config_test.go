package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, content string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	return path
}

func names(keys []Key) string {
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k.Name)
	}

	return strings.Join(out, ",")
}

func TestSchemaDefaultsAreValid(t *testing.T) {
	for _, k := range Keys() {
		v, err := Coerce(k, k.Default)
		if err == nil {
			err = InRange(k, v)
		}

		if err != nil {
			t.Errorf("%s: default %v is invalid: %v", k.Name, k.Default, err)
		}

		if k.Required && k.Prompt == "" {
			t.Errorf("%s: required key without a prompt", k.Name)
		}

		if len(k.External) > 0 && k.Class != Policy {
			t.Errorf("%s: only policy keys may have external values", k.Name)
		}
	}
}

func TestLoadMissingFileYieldsDefaults(t *testing.T) {
	cfg, err := Load(filepath.Join(t.TempDir(), "absent.toml"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if got := cfg.String("loop.backend"); got != "claude_p" {
		t.Errorf("loop.backend = %q, want claude_p", got)
	}

	if got := cfg.Source("s1.url"); got != SourceDefault {
		t.Errorf("source of s1.url = %q, want default", got)
	}

	if got := names(cfg.Missing()); got != "s1.url,embed.url" {
		t.Errorf("missing = %q, want s1.url,embed.url", got)
	}
}

func TestLoadReadsValues(t *testing.T) {
	cfg, err := Load(write(t, `
[s1]
url = "http://10.0.0.5:8080"
timeout_ms = 500

[embed]
url = "http://10.0.0.5:8081/v1"

[llm]
models = ["a", "b"]

[loop]
backend = "external"

[loop.claude_p]
max_children = 4

[gates]
accept = 1
`))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.String("s1.url") != "http://10.0.0.5:8080" || cfg.Int("s1.timeout_ms") != 500 || cfg.Int("loop.claude_p.max_children") != 4 {
		t.Errorf("values not read: %v %v %v", cfg.Get("s1.url"), cfg.Get("s1.timeout_ms"), cfg.Get("loop.claude_p.max_children"))
	}

	if got := cfg.Strings("llm.models"); len(got) != 2 || got[1] != "b" {
		t.Errorf("llm.models = %v", got)
	}

	if cfg.Float("gates.accept") != 1 || !cfg.Bool("egress.gitleaks") {
		t.Errorf("gates.accept = %v, egress.gitleaks = %v", cfg.Get("gates.accept"), cfg.Get("egress.gitleaks"))
	}

	if cfg.Source("s1.url") != SourceDaemon {
		t.Errorf("source of s1.url = %q, want daemon", cfg.Source("s1.url"))
	}

	// llm.url becomes required once the external backend is selected.
	if got := names(cfg.Missing()); got != "llm.url" {
		t.Errorf("missing = %q, want llm.url", got)
	}
}

func TestLoadRejectsInvalidKeys(t *testing.T) {
	cases := map[string]string{
		"unknown key":        "[s1]\nurls = \"x\"\n",
		"unknown table":      "[nope]\nx = 1\n",
		"wrong type":         "[s1]\ntimeout_ms = \"fast\"\n",
		"out of range":       "[s1]\ntimeout_ms = 5\n",
		"not in enum":        "[loop]\nbackend = \"cloud\"\n",
		"enum in list":       "[loop]\nproject_may_set = [\"cloud\"]\n",
		"not a url":          "[s1]\nurl = \"localhost:8080\"\n",
		"path as file name":  "[project]\nfile = \"../x.toml\"\n",
		"gate above one":     "[gates]\naccept = 1.5\n",
		"list with a number": "[llm]\nmodels = [1]\n",
	}

	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(write(t, content)); err == nil {
				t.Error("Load accepted the file")
			}
		})
	}

	if _, err := Load(write(t, "[s1\n")); err == nil {
		t.Error("Load accepted a TOML syntax error")
	}
}

func TestLoadLenientKeepsValidKeys(t *testing.T) {
	cfg, problems, err := LoadLenient(write(t, "[s1]\nurl = \"nope\"\n[embed]\nurl = \"http://e:1\"\n"))
	if err != nil {
		t.Fatalf("LoadLenient: %v", err)
	}

	if len(problems) != 1 || problems[0].Key != "s1.url" {
		t.Errorf("problems = %v, want one for s1.url", problems)
	}

	if !cfg.IsSet("embed.url") || cfg.IsSet("s1.url") {
		t.Errorf("embed.url set = %v, s1.url set = %v", cfg.IsSet("embed.url"), cfg.IsSet("s1.url"))
	}
}

func TestSetCreatesAndUpdatesTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "aidevassist", "config.toml")

	steps := [][2]string{
		{"s1.url", "http://s1:8080"},
		{"explore.bin.rg", "/home/u/.local/bin/rg"},
		{"loop.claude_p.max_children", "3"},
		{"llm.models", "m1, m2"},
		{"egress.gitleaks", "false"},
		{"s1.url", "http://s1:9090"},
	}

	for _, step := range steps {
		if err := Set(path, step[0], step[1]); err != nil {
			t.Fatalf("Set %s: %v", step[0], err)
		}
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("file mode = %o, want 600", perm)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load after Set: %v", err)
	}

	if cfg.String("s1.url") != "http://s1:9090" || cfg.String("explore.bin.rg") != "/home/u/.local/bin/rg" ||
		cfg.Int("loop.claude_p.max_children") != 3 || cfg.Bool("egress.gitleaks") || len(cfg.Strings("llm.models")) != 2 {
		data, _ := os.ReadFile(path)
		t.Errorf("values did not round-trip:\n%s", data)
	}
}

func TestSetRejectsInvalidInput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")

	cases := [][2]string{
		{"s1.urls", "http://x"},
		{"s1.url", "not a url"},
		{"s1.timeout_ms", "1"},
		{"s1.timeout_ms", "soon"},
		{"loop.backend", "cloud"},
		{"egress.gitleaks", "maybe"},
	}

	for _, c := range cases {
		if err := Set(path, c[0], c[1]); err == nil {
			t.Errorf("Set(%s, %s) succeeded", c[0], c[1])
		}
	}

	if _, err := os.Stat(path); err == nil {
		t.Error("a rejected value created the file")
	}
}

// llm.max_tokens is optional: 0 (the default) means the client sends no max_tokens.
func TestLLMMaxTokensIsOptional(t *testing.T) {
	cfg, err := Load(write(t, ""))
	if err != nil || cfg.Int("llm.max_tokens") != 0 {
		t.Fatalf("default: %v %v", cfg.Get("llm.max_tokens"), err)
	}

	cfg, err = Load(write(t, "[llm]\nmax_tokens = 4096\n"))
	if err != nil || cfg.Int("llm.max_tokens") != 4096 {
		t.Fatalf("set: %v %v", cfg.Get("llm.max_tokens"), err)
	}

	if _, err := Load(write(t, "[llm]\nmax_tokens = -1\n")); err == nil {
		t.Error("a negative max_tokens was accepted")
	}
}
