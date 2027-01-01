package config

import (
	"os"
	"path/filepath"
	"slices"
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

func TestDecideKeysLeadTheSchema(t *testing.T) {
	want := []string{
		"decide.backend", "decide.url", "decide.model", "decide.token_file", "decide.timeout_ms",
		"decide.fallback", "decide.claude_p.model", "decide.opencode_run.model", "decide.egress", "embed.url",
	}

	keys := Keys()

	for i, name := range want {
		if keys[i].Name != name {
			t.Fatalf("key %d = %s, want %s", i, keys[i].Name, name)
		}

		if keys[i].Class != Strict {
			t.Errorf("%s: class %s, want strict", name, keys[i].Class)
		}
	}

	endpoint, _ := Lookup("decide.url")
	if !endpoint.Required || endpoint.Prompt != "Decision model endpoint (SystemOne base URL)" {
		t.Errorf("decide.url = %+v, want a required key with its prompt", endpoint)
	}

	timeout, _ := Lookup("decide.timeout_ms")
	if timeout.Kind != KindInt || timeout.Default != int64(15000) || timeout.Min != 100 || timeout.Max != 60000 {
		t.Errorf("decide.timeout_ms = %+v", timeout)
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

	if got := cfg.Source("decide.url"); got != SourceDefault {
		t.Errorf("source of decide.url = %q, want default", got)
	}

	defaults := map[string]string{
		"decide.backend":        "typesafe",
		"decide.url":            "http://127.0.0.1:8080",
		"decide.model":          "jev-latest",
		"decide.token_file":     "",
		"decide.fallback":       "off",
		"decide.claude_p.model": "claude-haiku-5-5",
		"decide.egress":         "auto",
	}

	for name, want := range defaults {
		if got := cfg.String(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}

	if got := cfg.Int("decide.timeout_ms"); got != 15000 {
		t.Errorf("decide.timeout_ms = %d, want 15000", got)
	}

	if got := names(cfg.Missing()); got != "decide.url" {
		t.Errorf("missing = %q, want decide.url", got)
	}
}

func TestMissingFollowsTheBackends(t *testing.T) {
	cases := map[string]struct{ file, want string }{
		"claude_p needs no decide.url":        {"[decide]\nbackend = \"claude_p\"\n", ""},
		"typesafe needs decide.url":           {"[decide]\nbackend = \"typesafe\"\n", "decide.url"},
		"the local plan mode needs embed.url": {"[decide]\nbackend = \"claude_p\"\n[explore.plan]\nmode = \"local\"\n", "embed.url"},
		"typesafe with decide.url set":        {"[decide]\nurl = \"http://d:1\"\n", ""},
		"external loop needs llm.url":         {"[decide]\nurl = \"http://d:1\"\nbackend = \"claude_p\"\n[loop]\nbackend = \"external\"\n", "llm.url"},
		"external advise needs llm.url":       {"[decide]\nurl = \"http://d:1\"\n[advise]\nmode = \"brief\"\nbackend = \"external\"\n", "llm.url"},
		"external advise that is off":         {"[decide]\nurl = \"http://d:1\"\n[advise]\nbackend = \"external\"\n", ""},
		"external advise with llm.url set":    {"[decide]\nurl = \"http://d:1\"\n[advise]\nmode = \"full\"\nbackend = \"external\"\n[llm]\nurl = \"http://l:1\"\n", ""},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			cfg, err := Load(write(t, c.file))
			if err != nil {
				t.Fatalf("Load: %v", err)
			}

			if got := names(cfg.Missing()); got != c.want {
				t.Errorf("missing = %q, want %q", got, c.want)
			}
		})
	}
}

func TestLoadReadsValues(t *testing.T) {
	cfg, err := Load(write(t, `
[decide]
url = "http://10.0.0.5:8080"
timeout_ms = 500
model = "jev-preview"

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

	if cfg.String("decide.url") != "http://10.0.0.5:8080" || cfg.Int("decide.timeout_ms") != 500 || cfg.Int("loop.claude_p.max_children") != 4 {
		t.Errorf("values not read: %v %v %v", cfg.Get("decide.url"), cfg.Get("decide.timeout_ms"), cfg.Get("loop.claude_p.max_children"))
	}

	if got := cfg.String("decide.model"); got != "jev-preview" {
		t.Errorf("decide.model = %q, want jev-preview", got)
	}

	if got := cfg.Strings("llm.models"); len(got) != 2 || got[1] != "b" {
		t.Errorf("llm.models = %v", got)
	}

	if cfg.Float("gates.accept") != 1 || !cfg.Bool("egress.scan_secrets") {
		t.Errorf("gates.accept = %v, egress.scan_secrets = %v", cfg.Get("gates.accept"), cfg.Get("egress.scan_secrets"))
	}

	if cfg.Source("decide.url") != SourceDaemon {
		t.Errorf("source of decide.url = %q, want daemon", cfg.Source("decide.url"))
	}

	// llm.url becomes required once the external backend is selected.
	if got := names(cfg.Missing()); got != "llm.url" {
		t.Errorf("missing = %q, want llm.url", got)
	}
}

func TestLoadRejectsInvalidKeys(t *testing.T) {
	cases := map[string]string{
		"unknown key":           "[decide]\nurls = \"x\"\n",
		"unknown table":         "[nope]\nx = 1\n",
		"wrong type":            "[decide]\ntimeout_ms = \"fast\"\n",
		"out of range":          "[decide]\ntimeout_ms = 5\n",
		"not in enum":           "[loop]\nbackend = \"cloud\"\n",
		"enum in list":          "[loop]\nproject_may_set = [\"cloud\"]\n",
		"not a url":             "[decide]\nurl = \"localhost:8080\"\n",
		"path as file name":     "[project]\nfile = \"../x.toml\"\n",
		"gate above one":        "[gates]\naccept = 1.5\n",
		"list with a number":    "[llm]\nmodels = [1]\n",
		"decide backend":        "[decide]\nbackend = \"bogus\"\n",
		"decide fallback":       "[decide]\nfallback = \"on\"\n",
		"empty decide model":    "[decide]\nmodel = \"\"\n",
		"blank decide model":    "[decide]\nmodel = \"  \"\n",
		"empty claude_p model":  "[decide.claude_p]\nmodel = \"\"\n",
		"relative decide token": "[decide]\ntoken_file = \"rel\"\n",
	}

	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(write(t, content)); err == nil {
				t.Error("Load accepted the file")
			}
		})
	}

	if _, err := Load(write(t, "[decide\n")); err == nil {
		t.Error("Load accepted a TOML syntax error")
	}
}

// The shell index replaced the server that this key named.
func TestTheKeyOfTheShellServerIsUnknown(t *testing.T) {
	if _, ok := Lookup("explore.lsp.shell.package"); ok {
		t.Error("explore.lsp.shell.package is still a key")
	}

	path := write(t, "[explore.lsp.shell]\npackage = \"x\"\n")
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "unknown key") {
		t.Errorf("Load = %v, want an unknown key", err)
	}
}

// The s1 section is gone without a migration: its keys are unknown keys.
func TestOldS1KeysAreUnknown(t *testing.T) {
	path := write(t, "[s1]\nurl = \"http://x:1\"\n")

	_, problems, err := LoadLenient(path)
	if err != nil {
		t.Fatalf("LoadLenient: %v", err)
	}

	if len(problems) != 1 || problems[0].Key != "s1.url" || problems[0].Err.Error() != "unknown key" {
		t.Errorf("problems = %v, want s1.url: unknown key", problems)
	}

	if _, err := Load(path); err == nil {
		t.Error("Load accepted an s1 key")
	}

	if err := Set(filepath.Join(t.TempDir(), "config.toml"), "s1.url", "http://x:1"); err == nil || !strings.Contains(err.Error(), "unknown key") {
		t.Errorf("Set s1.url: %v, want unknown key", err)
	}
}

func TestLoadLenientKeepsValidKeys(t *testing.T) {
	cfg, problems, err := LoadLenient(write(t, "[decide]\nurl = \"nope\"\n[embed]\nurl = \"http://e:1\"\n"))
	if err != nil {
		t.Fatalf("LoadLenient: %v", err)
	}

	if len(problems) != 1 || problems[0].Key != "decide.url" {
		t.Errorf("problems = %v, want one for decide.url", problems)
	}

	if !cfg.IsSet("embed.url") || cfg.IsSet("decide.url") {
		t.Errorf("embed.url set = %v, decide.url set = %v", cfg.IsSet("embed.url"), cfg.IsSet("decide.url"))
	}
}

func TestSetCreatesAndUpdatesTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "aidevassist", "config.toml")

	steps := [][2]string{
		{"decide.url", "http://d1:8080"},
		{"explore.bin.cbm", "/home/u/.local/bin/codebase-memory-mcp"},
		{"loop.claude_p.max_children", "3"},
		{"llm.models", "m1, m2"},
		{"egress.scan_secrets", "false"},
		{"decide.backend", "claude_p"},
		{"decide.model", "jev-preview"},
		{"decide.fallback", "claude_p"},
		{"decide.claude_p.model", "claude-sonnet"},
		{"decide.url", "http://d1:9090"},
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

	if cfg.String("decide.url") != "http://d1:9090" || cfg.String("explore.bin.cbm") != "/home/u/.local/bin/codebase-memory-mcp" ||
		cfg.Int("loop.claude_p.max_children") != 3 || cfg.Bool("egress.scan_secrets") || len(cfg.Strings("llm.models")) != 2 ||
		cfg.String("decide.backend") != "claude_p" || cfg.String("decide.model") != "jev-preview" ||
		cfg.String("decide.fallback") != "claude_p" || cfg.String("decide.claude_p.model") != "claude-sonnet" {
		data, _ := os.ReadFile(path)
		t.Errorf("values did not round-trip:\n%s", data)
	}
}

func TestSetRejectsInvalidInput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")

	cases := [][2]string{
		{"decide.urls", "http://x"},
		{"decide.url", "not a url"},
		{"decide.timeout_ms", "1"},
		{"decide.timeout_ms", "soon"},
		{"decide.backend", "bogus"},
		{"decide.fallback", "on"},
		{"decide.model", ""},
		{"decide.model", "  "},
		{"decide.claude_p.model", ""},
		{"loop.backend", "cloud"},
		{"egress.scan_secrets", "maybe"},
	}

	for _, c := range cases {
		if err := Set(path, c[0], c[1]); err == nil {
			t.Errorf("Set(%s, %q) succeeded", c[0], c[1])
		}
	}

	if _, err := os.Stat(path); err == nil {
		t.Error("a rejected value created the file")
	}
}

func TestDecideValueMessages(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")

	cases := map[[2]string]string{
		{"decide.backend", "bogus"}:      `"bogus" is not one of typesafe, claude_p, opencode_run`,
		{"decide.fallback", "bogus"}:     `"bogus" is not one of off, claude_p, opencode_run`,
		{"decide.egress", "maybe"}:       `"maybe" is not one of auto, on, off`,
		{"decide.model", ""}:             "must not be empty",
		{"decide.claude_p.model", "   "}: "must not be empty",
	}

	for in, want := range cases {
		if err := Set(path, in[0], in[1]); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Set(%s, %q) = %v, want %q", in[0], in[1], err, want)
		}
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

func TestDecideEgress(t *testing.T) {
	if Defaults().DecideEgress() {
		t.Error("the default configuration (loopback) is checked")
	}

	hosts := map[string]bool{
		"localhost":         false,
		"LOCALHOST":         false,
		"127.0.0.1":         false,
		"127.9.9.9":         false,
		"[::1]":             false,
		"0.0.0.0":           true,
		"192.0.2.1":         true,
		"decide.example":    true,
		"localhost.example": true,
		"127.0.0.1.example": true,
		"[2001:db8::1]":     true,
	}

	load := func(t *testing.T, backend, mode, host string) *Config {
		t.Helper()

		cfg, err := Load(write(t, "[decide]\nbackend = \""+backend+"\"\negress = \""+mode+"\"\nurl = \"http://"+host+":8080/v1\"\n"))
		if err != nil {
			t.Fatal(err)
		}

		return cfg
	}

	for host, remote := range hosts {
		t.Run(host, func(t *testing.T) {
			if got := load(t, "typesafe", "auto", host).DecideEgress(); got != remote {
				t.Errorf("auto = %v, want %v", got, remote)
			}

			if !load(t, "typesafe", "on", host).DecideEgress() {
				t.Error("on = false, want true")
			}

			if load(t, "typesafe", "off", host).DecideEgress() {
				t.Error("off = true, want false")
			}

			for _, mode := range []string{"auto", "on", "off"} {
				if load(t, "claude_p", mode, host).DecideEgress() {
					t.Errorf("claude_p with %s = true, want false", mode)
				}
			}
		})
	}
}

// What cannot be parsed is not known to be loopback, so it is checked.
func TestLoopbackOfABrokenURL(t *testing.T) {
	for _, raw := range []string{"http://[::1", "", "127.0.0.1:8080"} {
		if loopback(raw) {
			t.Errorf("loopback(%q) = true", raw)
		}
	}
}

func fileText(t *testing.T, path string) string {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	return string(data)
}

func TestUnsetKeepsEverythingElse(t *testing.T) {
	path := write(t, `
[decide]
url = "http://d:1"
timeout_ms = 1

[s1]
url = "http://x:1"

[llm]
models = ["a", "b"]
max_tokens = 4096

[gates]
accept = 0.9

[egress]
scan_secrets = false
`)

	if err := Unset(path, "s1.url"); err != nil {
		t.Fatalf("Unset: %v", err)
	}

	cfg, problems, err := LoadLenient(path)
	if err != nil {
		t.Fatalf("LoadLenient: %v", err)
	}

	if len(problems) != 1 || problems[0].Key != "decide.timeout_ms" {
		t.Errorf("problems = %v, want only decide.timeout_ms", problems)
	}

	if cfg.String("decide.url") != "http://d:1" || cfg.Int("llm.max_tokens") != 4096 || cfg.Float("gates.accept") != 0.9 ||
		cfg.Bool("egress.scan_secrets") || strings.Join(cfg.Strings("llm.models"), ",") != "a,b" {
		t.Errorf("a valid value changed:\n%s", fileText(t, path))
	}

	if text := fileText(t, path); strings.Contains(text, "s1") {
		t.Errorf("the emptied table is still there:\n%s", text)
	}
}

func TestScanSecretsKey(t *testing.T) {
	k, ok := Lookup("egress.scan_secrets")
	if !ok || k.Class != Strict || k.Kind != KindBool || k.Default != true {
		t.Errorf("egress.scan_secrets = %+v (%v), want a strict bool that is on by default", k, ok)
	}

	// The keys of the gitleaks process are gone, without an alias.
	path := filepath.Join(t.TempDir(), "config.toml")

	for table, value := range map[string]string{"egress.": "true", "explore.bin.": "x"} {
		if err := Set(path, table+"gitleaks", value); err == nil || !strings.Contains(err.Error(), "unknown key") {
			t.Errorf("Set in %s = %v, want an unknown key", table, err)
		}
	}
}

func TestUnsetRemovesTheQuotedAndTheNestedForm(t *testing.T) {
	path := write(t, "\"decide.url\" = \"nope\"\n[decide]\nurl = \"http://d:1\"\nmodel = \"m\"\n")

	if err := Unset(path, "decide.url"); err != nil {
		t.Fatalf("Unset: %v", err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.IsSet("decide.url") || cfg.String("decide.model") != "m" {
		t.Errorf("unexpected content:\n%s", fileText(t, path))
	}
}

func TestScalarInThePlaceOfATable(t *testing.T) {
	cases := []struct{ file, key, value, parent string }{
		{"decide = 5\n", "decide.url", "http://d:1", "decide"},
		{"[explore]\nbin = 5\n", "explore.bin.git", "/usr/bin/git", "explore.bin"},
	}

	for _, c := range cases {
		t.Run(c.parent, func(t *testing.T) {
			path := write(t, c.file)
			want := `"` + c.parent + `" in the existing file is not a table; remove it with: aidevassist config unset ` + c.parent

			if err := Set(path, c.key, c.value); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("Set = %v, want %q", err, want)
			}

			if err := Unset(path, c.parent); err != nil {
				t.Fatalf("Unset: %v", err)
			}

			if err := Set(path, c.key, c.value); err != nil {
				t.Fatalf("Set after Unset: %v", err)
			}

			if cfg, err := Load(path); err != nil || cfg.String(c.key) != c.value {
				t.Errorf("Load: %v\n%s", err, fileText(t, path))
			}
		})
	}
}

func TestUnsetOfAnAbsentKeyWritesNothing(t *testing.T) {
	const content = "# a comment\n[decide]\nurl = \"http://d:1\"\n"

	path := write(t, content)

	if err := Unset(path, "decide.model"); err == nil || err.Error() != "decide.model: not set in "+path {
		t.Errorf("Unset = %v", err)
	}

	if got := fileText(t, path); got != content {
		t.Errorf("the file changed:\n%s", got)
	}

	absent := filepath.Join(t.TempDir(), "dir", "config.toml")
	if err := Unset(absent, "decide.url"); err == nil {
		t.Error("Unset succeeded without a file")
	}

	if _, err := os.Stat(filepath.Dir(absent)); err == nil {
		t.Error("Unset created the directory")
	}

	broken := write(t, "[decide\n")
	if err := Unset(broken, "decide"); err == nil || fileText(t, broken) != "[decide\n" {
		t.Errorf("Unset on a syntax error = %v", err)
	}
}

func TestSetRepairsAnInvalidValue(t *testing.T) {
	path := write(t, "[decide]\ntimeout_ms = 1\n[s1]\nurl = \"http://x:1\"\n")

	if err := Set(path, "decide.timeout_ms", "15000"); err != nil {
		t.Fatalf("Set: %v", err)
	}

	_, problems, err := LoadLenient(path)
	if err != nil || len(problems) != 1 || problems[0].Key != "s1.url" {
		t.Errorf("problems = %v, %v, want only s1.url", problems, err)
	}
}

func TestSetReplacesAQuotedDuplicate(t *testing.T) {
	path := write(t, "\"decide.url\" = \"nope\"\n")

	if err := Set(path, "decide.url", "http://d:1"); err != nil {
		t.Fatalf("Set: %v", err)
	}

	if text := fileText(t, path); strings.Contains(text, `"decide.url"`) {
		t.Errorf("the quoted key is still there:\n%s", text)
	}

	if cfg, err := Load(path); err != nil || cfg.String("decide.url") != "http://d:1" {
		t.Errorf("Load: %v", err)
	}
}

// A key with control characters must not forge a line of the check output.
func TestUnknownKeyWithControlCharactersStaysOnOneLine(t *testing.T) {
	path := write(t, `"a\tb\nc" = 1`+"\n")

	_, problems, err := LoadLenient(path)
	if err != nil || len(problems) != 1 {
		t.Fatalf("LoadLenient: %v, %v", problems, err)
	}

	if problems[0].Key != `"a\tb\nc"` {
		t.Fatalf("key = %q, want the quoted form", problems[0].Key)
	}

	if err := Unset(path, problems[0].Key); err != nil {
		t.Errorf("Unset does not accept the reported form: %v", err)
	}

	if _, err := Load(path); err != nil {
		t.Errorf("Load after Unset: %v", err)
	}
}

// The route backend is the most restrictive one: valid for both keys, never external, and it needs
// no other key.
func TestLoopBackendRoute(t *testing.T) {
	cfg, err := Load(write(t, "[loop]\nbackend = \"route\"\nproject_may_set = [\"route\"]\n"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if got := cfg.String("loop.backend"); got != "route" {
		t.Errorf("loop.backend = %q, want route", got)
	}

	if got := cfg.Strings("loop.project_may_set"); !slices.Equal(got, []string{"route"}) {
		t.Errorf("loop.project_may_set = %v, want [route]", got)
	}

	// Only decide.url, whose backend is the default, is missing: route needs no key.
	if got := names(cfg.Missing()); got != "decide.url" {
		t.Errorf("missing = %q, want decide.url", got)
	}

	if got, want := Defaults().Strings("loop.project_may_set"), []string{"claude_p", "external", "route"}; !slices.Equal(got, want) {
		t.Errorf("default loop.project_may_set = %v, want %v", got, want)
	}

	if got := Defaults().String("loop.backend"); got != "claude_p" {
		t.Errorf("default loop.backend = %q, want claude_p", got)
	}

	backend, _ := Lookup("loop.backend")
	if backend.IsExternal("route") {
		t.Error("route is listed as external")
	}

	advise, _ := Lookup("advise.backend")
	if want := []string{"claude_p", "external", "opencode_run"}; !slices.Equal(advise.Enum, want) {
		t.Errorf("advise.backend enum = %v, want %v", advise.Enum, want)
	}
}

func TestDataClassKeys(t *testing.T) {
	cfg := Defaults()

	for name, want := range map[string][]string{
		"data_classes.c2": {},
		"data_classes.c3": {"**/.env*", "**/*.pem", "**/*.key", "**/*.p12", "**/*.pfx", "**/id_rsa*", "**/id_dsa*", "**/id_ecdsa*", "**/id_ed25519*"},
	} {
		k, ok := Lookup(name)
		if !ok || k.Class != Restrict || k.Kind != KindStrings {
			t.Fatalf("%s = %+v, %v; want a list key of class restrict", name, k, ok)
		}

		if got := cfg.Strings(name); !slices.Equal(got, want) {
			t.Errorf("default of %s = %q, want %q", name, got, want)
		}
	}

	path := filepath.Join(t.TempDir(), "config.toml")
	if err := Set(path, "data_classes.c3", "secrets, deploy/*.tfvars"); err != nil {
		t.Fatalf("Set: %v", err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	// A daemon value replaces the default, as for every key.
	if got := cfg.Strings("data_classes.c3"); !slices.Equal(got, []string{"secrets", "deploy/*.tfvars"}) {
		t.Errorf("data_classes.c3 = %q", got)
	}
}

func TestDataClassPatternsAreChecked(t *testing.T) {
	for content, want := range map[string]string{
		"c3 = [\"ok\", \"a?.pem\"]": `"a?.pem": ? is not supported, use * instead`,
		"c2 = [\"/etc\"]":           `"/etc"`,
		"c2 = [\"\"]":               "must not be empty",
		"c2 = \"docs\"":             "expected a list of strings",
		"c2 = [1]":                  "expected a list of strings",
		"c1 = [\"docs\"]":           "unknown key",
	} {
		if _, err := Load(write(t, "[data_classes]\n"+content+"\n")); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want an error with %q", content, err, want)
		}
	}
}

func TestRemoteEndpoints(t *testing.T) {
	load := func(t *testing.T, backend, egress, decide, embed string) *Config {
		t.Helper()

		cfg, err := Load(write(t, "[decide]\nbackend = \""+backend+"\"\negress = \""+egress+"\"\nurl = \""+decide+"\"\n[embed]\nurl = \""+embed+"\"\n"))
		if err != nil {
			t.Fatal(err)
		}

		return cfg
	}

	const near, far = "http://127.0.0.1:1", "http://192.0.2.1:1"

	if c := Defaults(); c.DecideRemote() || c.EmbedRemote() {
		t.Error("the default endpoints are remote")
	}

	// The host alone decides: decide.egress switches the secret scan, not the classes.
	for _, egress := range []string{"auto", "on", "off"} {
		if c := load(t, "typesafe", egress, far, near); !c.DecideRemote() || c.EmbedRemote() {
			t.Errorf("%s, remote decide.url: %v, %v", egress, c.DecideRemote(), c.EmbedRemote())
		}

		if c := load(t, "typesafe", egress, near, far); c.DecideRemote() || !c.EmbedRemote() {
			t.Errorf("%s, remote embed.url: %v, %v", egress, c.DecideRemote(), c.EmbedRemote())
		}

		if load(t, "claude_p", egress, far, near).DecideRemote() {
			t.Errorf("%s: claude_p uses no decide.url", egress)
		}
	}
}

const marker = "FAKE-MARKER"

// requireQuiet checks the end of an error and that no part of the marker is in it. The TOML parser quotes only the
// letters up to the hyphen, so one half counts as a leak too.
func requireQuiet(t *testing.T, what string, err error, want string) {
	t.Helper()

	if err == nil {
		t.Errorf("%s succeeded, want an error ending with %q", what, want)

		return
	}

	if !strings.HasSuffix(err.Error(), want) {
		t.Errorf("%s = %v, want it to end with %q", what, err, want)
	}

	if strings.Contains(err.Error(), "FAKE") || strings.Contains(err.Error(), "MARKER") {
		t.Errorf("%s quotes the file: %v", what, err)
	}
}

func TestSyntaxErrorsNameLineAndKnownKeyOnly(t *testing.T) {
	cases := map[string]struct{ file, want string }{
		"value without quotes":       {"[llm]\ntoken_file = " + marker + "\n", "invalid TOML syntax at line 2 (key llm.token_file)"},
		"token on a line of its own": {"[llm]\n" + marker + "==\n", "invalid TOML syntax at line 2"},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			path := write(t, c.file)

			_, err := Load(path)
			requireQuiet(t, "Load", err, c.want)

			_, _, err = LoadLenient(path)
			requireQuiet(t, "LoadLenient", err, c.want)

			requireQuiet(t, "Set", Set(path, "decide.backend", "claude_p"), c.want)
			requireQuiet(t, "Unset", Unset(path, "decide.model"), c.want)

			if got := fileText(t, path); got != c.file {
				t.Errorf("the file changed:\n%s", got)
			}
		})
	}
}

func TestRelativeTokenPathIsNotQuoted(t *testing.T) {
	for _, section := range []string{"decide", "llm"} {
		t.Run(section, func(t *testing.T) {
			want := section + ".token_file: not an absolute path"

			_, err := Load(write(t, "["+section+"]\ntoken_file = \""+marker+"\"\n"))
			requireQuiet(t, "Load", err, want)

			path := filepath.Join(t.TempDir(), "config.toml")
			requireQuiet(t, "Set", Set(path, section+".token_file", marker), want)

			if _, err := os.Stat(path); err == nil {
				t.Error("a rejected value created the file")
			}
		})
	}
}

// A getter of the wrong kind is a mistake of the caller: it panics and names the key.
func TestGetterOfAnotherKindPanicsWithTheKey(t *testing.T) {
	cfg, err := Load(filepath.Join(t.TempDir(), "missing.toml"))
	if err != nil {
		t.Fatal(err)
	}

	defer func() {
		if got, want := recover(), "config: key decide.url is string, not int64"; got != want {
			t.Errorf("panic = %v, want %q", got, want)
		}
	}()

	cfg.Int("decide.url")
}

// A check that wants another type than the key's kind is a mistake in the schema: an error, no panic.
func TestCheckOfAnotherTypeIsAnError(t *testing.T) {
	k := Key{Name: "x", Kind: KindInt, check: checked(checkURL)}

	if _, err := Coerce(k, int64(1)); err == nil || err.Error() != "the check wants string, got int64" {
		t.Errorf("err = %v", err)
	}
}

// A NaN passes every comparison of a range check, and JSON cannot hold it or an infinity.
func TestNonFiniteNumbersAreRejected(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")

	for _, key := range []string{"gates.accept", "gates.reject", "loop.claude_p.max_budget_usd", "advise.claude_p.max_budget_usd", "loop.opencode_run.max_budget_usd", "advise.opencode_run.max_budget_usd"} {
		for _, value := range []string{"nan", "NaN", "inf", "+Inf", "-inf"} {
			if err := Set(path, key, value); err == nil {
				t.Errorf("Set(%s, %s) succeeded", key, value)
			}
		}
	}

	_, problems, err := LoadLenient(write(t, "[gates]\naccept = nan\nreject = -inf\n"))
	if err != nil || len(problems) != 2 || problems[0].Key != "gates.accept" || problems[1].Key != "gates.reject" {
		t.Errorf("problems = %v, %v, want gates.accept and gates.reject", problems, err)
	}
}

// The quoted and the nested form are one key: with both, the map order would pick the value.
func TestKeyDefinedTwiceIsAProblem(t *testing.T) {
	path := write(t, "\"llm.url\" = \"http://one:1\"\n[llm]\nurl = \"http://two:2\"\nmax_tokens = 5\n")

	for range 20 {
		cfg, problems, err := LoadLenient(path)
		if err != nil || len(problems) != 1 || problems[0].Key != "llm.url" || !strings.Contains(problems[0].Err.Error(), "more than once") {
			t.Fatalf("problems = %v, %v, want only llm.url, defined more than once", problems, err)
		}

		if cfg.IsSet("llm.url") || cfg.Int("llm.max_tokens") != 5 {
			t.Fatalf("llm.url set = %v, llm.max_tokens = %d; want the key unset and the other one kept", cfg.IsSet("llm.url"), cfg.Int("llm.max_tokens"))
		}
	}

	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "llm.url") {
		t.Errorf("Load = %v, want an error that names llm.url", err)
	}

	// The message never holds a value, and Coerce refuses what Flatten marked: a project file is merged through both.
	flat := Flatten(map[string]any{"loop.backend": "external", "loop": map[string]any{"backend": "claude_p"}})
	key, _ := Lookup("loop.backend")

	if _, err := Coerce(key, flat["loop.backend"]); err == nil || strings.Contains(err.Error(), "external") || strings.Contains(err.Error(), "claude_p") {
		t.Errorf("Coerce of a key defined twice = %v, want an error without a value", err)
	}

	// `config unset`, which the installer runs for an invalid key, removes both forms.
	if err := Unset(path, "llm.url"); err != nil {
		t.Fatalf("Unset: %v", err)
	}

	if cfg, err := Load(path); err != nil || cfg.IsSet("llm.url") {
		t.Errorf("after Unset: %v", err)
	}
}

// A link whose target is gone must not start the daemon with the defaults: the restrictions of the
// file would be lifted without a word.
func TestDanglingLinkIsNotAMissingFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")

	if err := os.Symlink(filepath.Join(dir, "gone.toml"), path); err != nil {
		t.Fatal(err)
	}

	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "is a link to a file that does not exist") {
		t.Errorf("Load of a dangling link = %v, want an error that says so", err)
	}

	if _, _, err := LoadLenient(path); err == nil {
		t.Error("LoadLenient of a dangling link succeeded")
	}

	if err := Set(path, "decide.model", "m"); err == nil {
		t.Error("Set through a dangling link succeeded")
	}

	if _, err := os.Readlink(path); err != nil {
		t.Errorf("the link was replaced: %v", err)
	}

	// A link to a file is read like the file.
	if err := os.WriteFile(filepath.Join(dir, "gone.toml"), []byte("[decide]\nmodel = \"linked\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if cfg, err := Load(path); err != nil || cfg.String("decide.model") != "linked" {
		t.Errorf("Load through a link: %v", err)
	}
}

// A configuration file that is a link (dotfiles) stays one: the write goes to its target.
func TestSetAndUnsetWriteThroughALink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "dotfiles", "config.toml")
	path := filepath.Join(dir, "config", "config.toml")

	for _, d := range []string{filepath.Dir(target), filepath.Dir(path)} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.WriteFile(target, []byte("[decide]\nmodel = \"m\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// A relative link, as dotfile managers write them.
	if err := os.Symlink(filepath.Join("..", "dotfiles", "config.toml"), path); err != nil {
		t.Fatal(err)
	}

	if err := Set(path, "decide.url", "http://d:1"); err != nil {
		t.Fatalf("Set: %v", err)
	}

	if err := Unset(path, "decide.model"); err != nil {
		t.Fatalf("Unset: %v", err)
	}

	if fi, err := os.Lstat(path); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("%s is no link any more: %v", path, err)
	}

	if text := fileText(t, target); !strings.Contains(text, "http://d:1") || strings.Contains(text, "model") {
		t.Errorf("the target of the link holds:\n%s", text)
	}

	for _, d := range []string{filepath.Dir(target), filepath.Dir(path)} {
		if entries, err := os.ReadDir(d); err != nil || len(entries) != 1 {
			t.Errorf("%s holds %v (%v), want one entry", d, entries, err)
		}
	}

	// A file that does not exist yet is created, with its directory.
	fresh := filepath.Join(dir, "new", "sub", "state.json")
	if err := WriteFileAtomic(fresh, []byte("{}")); err != nil || fileText(t, fresh) != "{}" {
		t.Errorf("WriteFileAtomic of a new file: %v", err)
	}
}

// exec resolves a relative path with a slash against the working directory of the child, which is
// the explored repository: a repository could then bring its own binary.
func TestBinaryKeysAreNamesOrAbsolutePaths(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")

	var keys []string

	for _, k := range Keys() {
		if strings.HasPrefix(k.Name, "explore.bin.") {
			keys = append(keys, k.Name)
		}
	}

	if len(keys) != 7 {
		t.Fatalf("explore.bin keys = %q, want 7", keys)
	}

	for _, key := range keys {
		for _, value := range []string{"", "  ", "./tool", "bin/tool", "../tool", "tool/"} {
			if err := Set(path, key, value); err == nil || !strings.Contains(err.Error(), "command name or an absolute path") {
				t.Errorf("Set(%s, %q) = %v, want a refusal", key, value, err)
			}
		}

		for _, value := range []string{"tool", "/usr/bin/tool", "/opt/a b/tool"} {
			if err := Set(path, key, value); err != nil {
				t.Errorf("Set(%s, %q) = %v", key, value, err)
			}
		}
	}
}

// An address can hold credentials (user:secret@host), and the message reaches the terminal, the
// installer and the journal.
func TestURLMessageDoesNotQuoteTheValue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")

	for _, key := range []string{"decide.url", "embed.url", "llm.url"} {
		for _, value := range []string{"ftp://user:" + "secret@host/x", "user:secret@host", "http://user:" + "secret@host:port"} {
			err := Set(path, key, value)
			if err == nil || !strings.Contains(err.Error(), "not an http(s) URL") {
				t.Errorf("Set(%s, %q) = %v, want a refusal", key, value, err)
			} else if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "host") {
				t.Errorf("the message of %s quotes the value: %v", key, err)
			}
		}
	}

	_, problems, err := LoadLenient(write(t, "[llm]\nurl = \"user:secret@host\"\n"))
	if err != nil || len(problems) != 1 || strings.Contains(problems[0].Error(), "secret") {
		t.Errorf("problems = %v, %v, want one without the value", problems, err)
	}
}

// The local plan mode sends the task and file rows to embed.url, a recipient the project did not
// have before: a project file needs trust for it.
func TestLocalPlanModeIsExternal(t *testing.T) {
	mode, _ := Lookup("explore.plan.mode")

	if !mode.IsExternal("local") {
		t.Error("explore.plan.mode = local is not external")
	}

	for _, value := range []string{"claude_p", "off"} {
		if mode.IsExternal(value) {
			t.Errorf("explore.plan.mode = %s is external", value)
		}
	}
}

func TestCheckValue(t *testing.T) {
	k, ok := Lookup("explore.max_lenses")
	if !ok {
		t.Fatal("no key")
	}

	if v, err := CheckValue(k, "7"); err != nil || v != int64(7) {
		t.Errorf("7 = %v, %v", v, err)
	}

	for value, want := range map[string]string{
		"99":   "explore.max_lenses: 99 is outside 1..12",
		"many": "explore.max_lenses: expected an integer",
	} {
		v, err := CheckValue(k, value)
		if v != nil || err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%s = %v, %v, want %q", value, v, err, want)
		}
	}
}

const docsDirMessage = "build.docs_dir: must be empty or a directory relative to the repository root: " +
	"at most 128 characters A-Z a-z 0-9 . _ - and /, no element that is ., .. or .git or starts with -"

func TestDocsDirKey(t *testing.T) {
	k, ok := Lookup("build.docs_dir")
	if !ok || k.Class != Policy || k.Kind != KindString || k.Default != "" || len(k.External) != 0 {
		t.Fatalf("build.docs_dir = %+v, %v", k, ok)
	}

	if all := names(Keys()); !strings.Contains(all, "project.require_trust,build.docs_dir,") {
		t.Errorf("build.docs_dir does not follow project.require_trust: %s", all)
	}
}

func TestDocsDirValues(t *testing.T) {
	for _, value := range []string{"", "docs", "docs/build", ".ai/runs", "a_b/c-d.e", strings.Repeat("a", 128)} {
		path := filepath.Join(t.TempDir(), "config.toml")
		if err := Set(path, "build.docs_dir", value); err != nil {
			t.Errorf("Set %q: %v", value, err)

			continue
		}

		if cfg, err := Load(path); err != nil || cfg.String("build.docs_dir") != value {
			t.Errorf("%q does not round-trip: %v", value, err)
		}
	}

	refused := []string{
		"/docs", "..", "../x", "a/../b", ".", "./a", "a/", "a//b", ".git", ".git/x", "a/.GIT/b", "~/x", "-a", "a/-b",
		"a b", "a\\b", "$(x)", "a\nb", "a\n", "ä", strings.Repeat("a", 129),
	}

	for _, value := range refused {
		path := filepath.Join(t.TempDir(), "config.toml")

		if err := Set(path, "build.docs_dir", value); err == nil || err.Error() != docsDirMessage {
			t.Errorf("Set %q: %v, want %q", value, err, docsDirMessage)
		}

		if _, err := os.Stat(path); err == nil {
			t.Errorf("the refused value %q created the file", value)
		}
	}
}

func TestDebugKeys(t *testing.T) {
	cfg, err := Load(filepath.Join(t.TempDir(), "absent.toml"))
	if err != nil {
		t.Fatal(err)
	}

	if cfg.Bool("debug.collect") || cfg.Int("debug.max_mb") != 100 || cfg.Int("debug.keep_days") != 30 {
		t.Errorf("defaults = %v, %d, %d", cfg.Bool("debug.collect"), cfg.Int("debug.max_mb"), cfg.Int("debug.keep_days"))
	}

	for name, high := range map[string]int64{"debug.max_mb": 10000, "debug.keep_days": 365} {
		k, _ := Lookup(name)
		if k.Class != Strict || k.Kind != KindInt || k.Min != 1 || k.Max != high {
			t.Errorf("%s = %+v, want strict int with bounds 1..%d", name, k, high)
		}

		for value, ok := range map[int64]bool{0: false, 1: true, high: true, high + 1: false} {
			if err := InRange(k, value); (err == nil) != ok {
				t.Errorf("%s = %d: %v", name, value, err)
			}
		}
	}

	if k, _ := Lookup("debug.collect"); k.Class != Strict || k.Kind != KindBool {
		t.Errorf("debug.collect = %+v", k)
	}
}
