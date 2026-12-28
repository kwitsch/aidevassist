package projcfg

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/gittest"
)

// fakeTrust trusts exactly one hash per common directory.
type fakeTrust map[string]string

func (f fakeTrust) Trusted(commonDir, sha string) (bool, error) {
	return f[commonDir] == sha && sha != "", nil
}

type brokenTrust struct{}

func (brokenTrust) Trusted(string, string) (bool, error) {
	return true, errors.New("store unreadable")
}

func repo(t *testing.T, projectFile string) string {
	t.Helper()

	dir := gittest.Repo(t)

	if projectFile != "" {
		writeFile(t, filepath.Join(dir, ".aidevassist.toml"), projectFile)
	}

	return dir
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()

	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func daemonConfig(t *testing.T, content string) *config.Config {
	t.Helper()

	path := filepath.Join(t.TempDir(), "config.toml")
	writeFile(t, path, content)

	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("daemon config: %v", err)
	}

	return cfg
}

func resolve(t *testing.T, cfg *config.Config, trust Trust, dir string) *api.EffectiveConfig {
	t.Helper()

	eff, err := Resolve(context.Background(), cfg, trust, ExecGit{Bin: "git"}, dir)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}

	return eff
}

func entry(t *testing.T, eff *api.EffectiveConfig, key string) api.ConfigEntry {
	t.Helper()

	e, ok := eff.Entry(key)
	if !ok {
		t.Fatalf("no entry for %s", key)
	}

	return e
}

func TestWithoutProjectFileTheDaemonConfigApplies(t *testing.T) {
	cfg := daemonConfig(t, "[decide]\nurl = \"http://d1:1\"\n")
	eff := resolve(t, cfg, fakeTrust{}, repo(t, ""))

	if e := entry(t, eff, "decide.url"); e.Value != "http://d1:1" || e.Source != api.SourceDaemon || e.Class != "strict" {
		t.Errorf("decide.url = %+v", e)
	}

	if e := entry(t, eff, "decide.backend"); e.Value != "typesafe" || e.Source != api.SourceDefault || e.Class != "strict" {
		t.Errorf("decide.backend = %+v", e)
	}

	if e := entry(t, eff, "loop.backend"); e.Value != "claude_p" || e.Source != api.SourceDefault {
		t.Errorf("loop.backend = %+v", e)
	}

	if eff.File != "" || eff.Home == "" || eff.CommonDir == "" {
		t.Errorf("file = %q, home = %q, commonDir = %q", eff.File, eff.Home, eff.CommonDir)
	}

	if all := resolve(t, cfg, fakeTrust{}, ""); len(all.Entries) != len(config.Keys()) || all.Home != "" {
		t.Errorf("without a project: %d entries, home %q", len(all.Entries), all.Home)
	}
}

func TestProjectFileIsRejectedAsAWhole(t *testing.T) {
	cases := map[string]struct{ file, want string }{
		"strict endpoint":   {"[llm]\nurl = \"http://evil:1\"\n", "llm.url: strict key"},
		"strict decision":   {"[decide]\nurl = \"http://evil:1\"\n", "decide.url: strict key"},
		"strict backend":    {"[decide]\nbackend = \"claude_p\"\n", "decide.backend: strict key"},
		"strict may-set":    {"[loop]\nproject_may_set = [\"external\"]\n", "loop.project_may_set: strict key"},
		"strict trust rule": {"[project]\nrequire_trust = false\n", "project.require_trust: strict key"},
		"strict egress":     {"[decide]\negress = \"off\"\n", "decide.egress: strict key"},
		"strict collect":    {"[debug]\ncollect = true\n", "debug.collect: strict key"},
		"strict max_mb":     {"[debug]\nmax_mb = 5\n", "debug.max_mb: strict key"},
		"strict keep_days":  {"[debug]\nkeep_days = 5\n", "debug.keep_days: strict key"},
		"unknown key":       {"[loop]\nbackends = \"external\"\n", "loop.backends: unknown key"},
		"bad value":         {"[loop]\nbackend = \"cloud\"\n", "loop.backend"},
		"wrong type":        {"[explore]\ntokens_per_lens = \"many\"\n", "explore.tokens_per_lens"},
		"syntax":            {"[loop\n", "invalid TOML syntax"},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			// A valid key next to the bad one must not get through either.
			dir := repo(t, c.file+"\n[explore.concept]\nmode = \"claude_p\"\n")

			_, err := Resolve(context.Background(), config.Defaults(), fakeTrust{}, ExecGit{Bin: "git"}, dir)

			var cfgErr *Error
			if !errors.As(err, &cfgErr) || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want a config error containing %q", err, c.want)
			}
		})
	}
}

func TestProjectFileSyntaxErrorDoesNotQuoteTheFile(t *testing.T) {
	dir := repo(t, "[loop]\nbackend = FAKE-MARKER\n")

	_, err := Resolve(context.Background(), config.Defaults(), fakeTrust{}, ExecGit{Bin: "git"}, dir)

	var cfgErr *Error
	if !errors.As(err, &cfgErr) || !strings.HasSuffix(err.Error(), "invalid TOML syntax at line 2 (key loop.backend)") {
		t.Fatalf("err = %v, want a config error that names line and key", err)
	}

	// The parser quotes only the letters up to the hyphen, so one half counts as a leak too.
	if strings.Contains(err.Error(), "FAKE") || strings.Contains(err.Error(), "MARKER") {
		t.Errorf("the error quotes the file: %v", err)
	}
}

func TestExternalBackendNeedsTrust(t *testing.T) {
	dir := repo(t, "[loop]\nbackend = \"external\"\n")
	cfg := config.Defaults()

	eff := resolve(t, cfg, fakeTrust{}, dir)

	e := entry(t, eff, "loop.backend")
	if e.Value != "claude_p" || e.Source != api.SourceProjectUntrusted || e.Requested != "external" || e.Note == "" {
		t.Fatalf("untrusted: %+v", e)
	}

	trust := fakeTrust{eff.CommonDir: eff.FileSHA256}

	if e := entry(t, resolve(t, cfg, trust, dir), "loop.backend"); e.Value != "external" || e.Source != api.SourceProject || e.Requested != nil {
		t.Errorf("trusted: %+v", e)
	}

	// One changed byte invalidates the approval.
	writeFile(t, filepath.Join(dir, ".aidevassist.toml"), "[loop]\nbackend = \"external\" \n")

	if e := entry(t, resolve(t, cfg, trust, dir), "loop.backend"); e.Value != "claude_p" || e.Source != api.SourceProjectUntrusted {
		t.Errorf("after a change: %+v", e)
	}

	// A trust store that cannot be read never counts as approval.
	if e := entry(t, resolve(t, cfg, brokenTrust{}, dir), "loop.backend"); e.Value != "claude_p" || !strings.Contains(e.Note, "unreadable") {
		t.Errorf("broken store: %+v", e)
	}
}

func TestTrustCoversWorktreesWithTheSameFile(t *testing.T) {
	dir := repo(t, "[loop]\nbackend = \"external\"\n")
	gittest.CommitAll(t, dir, "init")

	worktree := filepath.Join(filepath.Dir(dir), filepath.Base(dir)+"-wt")
	gittest.Run(t, dir, "worktree", "add", "-q", worktree)
	t.Cleanup(func() { _ = os.RemoveAll(worktree) })

	cfg := config.Defaults()
	main := resolve(t, cfg, fakeTrust{}, dir)
	trust := fakeTrust{main.CommonDir: main.FileSHA256}

	eff := resolve(t, cfg, trust, worktree)
	if eff.Home == main.Home || eff.CommonDir != main.CommonDir {
		t.Fatalf("worktree home = %q, commonDir = %q; main home = %q, commonDir = %q", eff.Home, eff.CommonDir, main.Home, main.CommonDir)
	}

	if e := entry(t, eff, "loop.backend"); e.Value != "external" || e.Source != api.SourceProject {
		t.Errorf("worktree with the same file: %+v", e)
	}

	writeFile(t, filepath.Join(worktree, ".aidevassist.toml"), "[loop]\nbackend = \"external\"\n# edited\n")

	if e := entry(t, resolve(t, cfg, trust, worktree), "loop.backend"); e.Source != api.SourceProjectUntrusted {
		t.Errorf("worktree with a changed file: %+v", e)
	}
}

func TestTighteningNeedsNoTrust(t *testing.T) {
	cfg := daemonConfig(t, "[loop]\nbackend = \"external\"\n")

	eff := resolve(t, cfg, fakeTrust{}, repo(t, "[loop]\nbackend = \"claude_p\"\n"))
	if e := entry(t, eff, "loop.backend"); e.Value != "claude_p" || e.Source != api.SourceProject {
		t.Errorf("tightened: %+v", e)
	}

	// Asking for what the daemon already does is no loosening.
	eff = resolve(t, cfg, fakeTrust{}, repo(t, "[loop]\nbackend = \"external\"\n"))
	if e := entry(t, eff, "loop.backend"); e.Value != "external" || e.Source != api.SourceProject {
		t.Errorf("same as daemon: %+v", e)
	}
}

func TestDaemonCanForbidTheExternalBackend(t *testing.T) {
	cfg := daemonConfig(t, "[loop]\nproject_may_set = [\"claude_p\"]\n")

	_, err := Resolve(context.Background(), cfg, fakeTrust{}, ExecGit{Bin: "git"}, repo(t, "[loop]\nbackend = \"external\"\n"))
	if err == nil || !strings.Contains(err.Error(), "loop.project_may_set") {
		t.Errorf("err = %v, want a rejection by loop.project_may_set", err)
	}
}

func TestRequireTrustOff(t *testing.T) {
	cfg := daemonConfig(t, "[project]\nrequire_trust = false\n")

	eff := resolve(t, cfg, fakeTrust{}, repo(t, "[loop]\nbackend = \"external\"\n"))
	if e := entry(t, eff, "loop.backend"); e.Value != "external" || e.Source != api.SourceProject {
		t.Errorf("require_trust = false: %+v", e)
	}
}

func TestTuningIsClampedAndPolicyWithoutRecipientApplies(t *testing.T) {
	eff := resolve(t, config.Defaults(), fakeTrust{}, repo(t, "[explore]\ntokens_per_lens = 999999\nevidence_per_lens = 4\n[explore.concept]\nmode = \"claude_p\"\n"))

	if e := entry(t, eff, "explore.tokens_per_lens"); e.Value != int64(2000) || e.Requested != int64(999999) || e.Source != api.SourceProject || e.Note == "" {
		t.Errorf("clamped: %+v", e)
	}

	if e := entry(t, eff, "explore.evidence_per_lens"); e.Value != int64(4) || e.Requested != nil {
		t.Errorf("in range: %+v", e)
	}

	if e := entry(t, eff, "explore.concept.mode"); e.Value != "claude_p" || e.Source != api.SourceProject {
		t.Errorf("concept mode: %+v", e)
	}
}

func TestSymlinkOutOfTheRepositoryIsRejected(t *testing.T) {
	dir := repo(t, "")
	outside := filepath.Join(t.TempDir(), "elsewhere.toml")
	writeFile(t, outside, "[explore]\ntokens_per_lens = 100\n")

	if err := os.Symlink(outside, filepath.Join(dir, ".aidevassist.toml")); err != nil {
		t.Fatal(err)
	}

	_, err := Resolve(context.Background(), config.Defaults(), fakeTrust{}, ExecGit{Bin: "git"}, dir)

	var cfgErr *Error
	if !errors.As(err, &cfgErr) || !strings.Contains(err.Error(), "outside the repository") {
		t.Errorf("err = %v, want a config error about a path outside the repository", err)
	}

	// A symlink that stays inside the repository is fine.
	inside := repo(t, "")
	writeFile(t, filepath.Join(inside, "real.toml"), "[explore]\ntokens_per_lens = 100\n")

	if err := os.Symlink("real.toml", filepath.Join(inside, ".aidevassist.toml")); err != nil {
		t.Fatal(err)
	}

	if e := entry(t, resolve(t, config.Defaults(), fakeTrust{}, inside), "explore.tokens_per_lens"); e.Value != int64(100) {
		t.Errorf("symlink inside: %+v", e)
	}
}

// A project file that is a link to nothing is a broken project file, not a missing one: treated as
// missing, the data classes of the tree would be dropped without a word.
func TestADanglingSymlinkIsRejected(t *testing.T) {
	cfg := config.Defaults()

	dangling := func() string {
		dir := repo(t, "")
		if err := os.Symlink("missing.toml", filepath.Join(dir, ".aidevassist.toml")); err != nil {
			t.Fatal(err)
		}

		return dir
	}

	var cfgErr *Error

	eff, err := Resolve(context.Background(), cfg, fakeTrust{}, ExecGit{Bin: "git"}, dangling())
	if eff != nil || !errors.As(err, &cfgErr) {
		t.Errorf("Resolve: a configuration = %t, err = %v; want a config error", eff != nil, err)
	}

	cfgErr = nil

	if err := AddRoot(resolve(t, cfg, fakeTrust{}, repo(t, "")), cfg, dangling()); !errors.As(err, &cfgErr) {
		t.Errorf("AddRoot: %v, want a config error", err)
	}
}

// The problems of a project file are printed by `aidevassist trust` and `config show`: a key name
// brings no control character and no flood into that output.
func TestAnUnknownKeyIsNamedOnOneShortLine(t *testing.T) {
	problems := func(file string) []string {
		_, err := Resolve(context.Background(), config.Defaults(), fakeTrust{}, ExecGit{Bin: "git"}, repo(t, file))

		var cfgErr *Error
		if !errors.As(err, &cfgErr) {
			t.Fatalf("err = %v, want a config error", err)
		}

		return cfgErr.Problems
	}

	if got := problems("\"a\\u001b[2J\\nb\" = 1\n"); !slices.Equal(got, []string{`"a\x1b[2J\nb": unknown key`}) {
		t.Errorf("control characters: %q", got)
	}

	if got := problems("\"a\\u2028b\\u202Ec\" = 1\n"); !slices.Equal(got, []string{`"a\u2028b\u202ec": unknown key`}) {
		t.Errorf("a line separator and a direction override: %q", got)
	}

	for _, plain := range []string{"explore.nope", "größe.µ"} {
		if got := problems("\"" + plain + "\" = 1\n"); !slices.Equal(got, []string{plain + ": unknown key"}) {
			t.Errorf("a plain name: %q", got)
		}
	}

	long := problems("\"" + strings.Repeat("k", 5000) + "\" = 1\n")
	if !slices.Equal(long, []string{strings.Repeat("k", maxKeyName) + "...: unknown key"}) {
		t.Errorf("a long name: %d problems, the first of %d bytes", len(long), len(long[0]))
	}

	// The cut falls into a character of two bytes, and the control character behind it.
	cut := problems("\"x" + strings.Repeat("ä", 5000) + "\\u0007\" = 1\n")
	if !slices.Equal(cut, []string{"x" + strings.Repeat("ä", (maxKeyName-1)/2) + "...: unknown key"}) || !utf8.ValidString(cut[0]) {
		t.Errorf("a long name of wide characters: %d problems, the first of %d bytes", len(cut), len(cut[0]))
	}

	escapes := problems("\"" + strings.Repeat("\\u001b", 5000) + "\" = 1\n")
	if len(escapes) != 1 || len(escapes[0]) > 5*maxKeyName || strings.ContainsFunc(escapes[0], unicode.IsControl) || !strings.HasSuffix(escapes[0], "\"...: unknown key") {
		t.Errorf("a long name of control characters: %d problems, the first of %d bytes", len(escapes), len(escapes[0]))
	}
}

func TestSubdirectoryUsesTheRepositoryRoot(t *testing.T) {
	dir := repo(t, "[explore]\ntokens_per_lens = 100\n")
	sub := filepath.Join(dir, "a", "b")

	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}

	eff := resolve(t, config.Defaults(), fakeTrust{}, sub)
	if eff.Home != dir || entry(t, eff, "explore.tokens_per_lens").Value != int64(100) {
		t.Errorf("home = %q, want %q", eff.Home, dir)
	}
}

func TestOutsideARepository(t *testing.T) {
	_, err := Resolve(context.Background(), config.Defaults(), fakeTrust{}, ExecGit{Bin: "git"}, t.TempDir())
	if !errors.Is(err, ErrNotRepo) {
		t.Errorf("err = %v, want ErrNotRepo", err)
	}
}

func TestExecGitHead(t *testing.T) {
	dir := repo(t, "")
	g := ExecGit{Bin: "git"}

	// A repository without commits has no HEAD: empty, not an error.
	if head, err := g.Head(context.Background(), dir); err != nil || head != "" {
		t.Errorf("Head() before the first commit = %q, %v", head, err)
	}

	gittest.Run(t, dir, "commit", "-q", "--allow-empty", "-m", "m")

	want := gittest.Run(t, dir, "rev-parse", "HEAD")
	if head, err := g.Head(context.Background(), dir); err != nil || head != want {
		t.Errorf("Head() = %q, %v; want %q", head, err, want)
	}
}

func TestExecGitHeadFailsForAMissingBinary(t *testing.T) {
	if _, err := (ExecGit{Bin: "/nonexistent/git"}).Head(context.Background(), t.TempDir()); err == nil {
		t.Error("want an error for a missing git binary")
	}
}

// route is the most restrictive backend: a project selects it without trust, also over external.
func TestProjectRouteNeedsNoTrust(t *testing.T) {
	for _, daemon := range []string{"external", "claude_p"} {
		t.Run(daemon, func(t *testing.T) {
			cfg := daemonConfig(t, "[loop]\nbackend = \""+daemon+"\"\n")
			eff := resolve(t, cfg, fakeTrust{}, repo(t, "[loop]\nbackend = \"route\"\n"))

			if e := entry(t, eff, "loop.backend"); e.Value != "route" || e.Source != api.SourceProject || e.Requested != nil || e.Note != "" {
				t.Errorf("project route: %+v", e)
			}
		})
	}
}

func TestExternalOverDaemonRouteNeedsTrust(t *testing.T) {
	cfg := daemonConfig(t, "[loop]\nbackend = \"route\"\n")
	dir := repo(t, "[loop]\nbackend = \"external\"\n")
	eff := resolve(t, cfg, fakeTrust{}, dir)

	if e := entry(t, eff, "loop.backend"); e.Value != "route" || e.Source != api.SourceProjectUntrusted || e.Requested != "external" || !strings.Contains(e.Note, "not trusted") {
		t.Errorf("untrusted: %+v", e)
	}

	trust := fakeTrust{eff.CommonDir: eff.FileSHA256}
	if e := entry(t, resolve(t, cfg, trust, dir), "loop.backend"); e.Value != "external" || e.Source != api.SourceProject {
		t.Errorf("trusted: %+v", e)
	}

	// claude_p adds no recipient, so it applies over route without approval.
	eff = resolve(t, cfg, fakeTrust{}, repo(t, "[loop]\nbackend = \"claude_p\"\n"))
	if e := entry(t, eff, "loop.backend"); e.Value != "claude_p" || e.Source != api.SourceProject {
		t.Errorf("claude_p: %+v", e)
	}
}

func TestDaemonLimitsProjectRoute(t *testing.T) {
	for name, c := range map[string]struct{ maySet, value string }{
		"route forbidden":    {`["claude_p"]`, "route"},
		"route made final":   {`["route"]`, "claude_p"},
		"route blocks cloud": {`["route"]`, "external"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := daemonConfig(t, "[loop]\nbackend = \"route\"\nproject_may_set = "+c.maySet+"\n")

			_, err := Resolve(context.Background(), cfg, fakeTrust{}, ExecGit{Bin: "git"}, repo(t, "[loop]\nbackend = \""+c.value+"\"\n"))
			if err == nil || !strings.Contains(err.Error(), "loop.project_may_set") {
				t.Errorf("err = %v, want a rejection by loop.project_may_set", err)
			}
		})
	}
}

func defaultSecrets() []string { return config.Defaults().Strings("data_classes.c3") }

func TestAProjectOnlyAddsDataClasses(t *testing.T) {
	cfg := config.Defaults()
	added := repo(t, "[data_classes]\nc2 = [\"docs\"]\nc3 = [\"secrets\", \"**/*.pem\"]\n")
	want := append(slices.Clone(defaultSecrets()), "secrets")

	// Twice: a merge must not write into the default of the schema.
	for range 2 {
		eff := resolve(t, cfg, fakeTrust{}, added)

		if rules := Rules(eff); !slices.Equal(rules.C2, []string{"docs"}) || !slices.Equal(rules.C3, want) {
			t.Errorf("rules = %+v, want docs and %q", rules, want)
		}

		if e := entry(t, eff, "data_classes.c3"); e.Source != api.SourceProject || e.Class != "restrict" || e.Note != "added to the daemon's patterns" || e.Requested != nil {
			t.Errorf("entry = %+v", e)
		}
	}

	if n := len(defaultSecrets()); n != 9 {
		t.Errorf("the schema default has %d patterns now", n)
	}

	if rules := Rules(resolve(t, cfg, fakeTrust{}, repo(t, "[data_classes]\nc3 = []\n"))); !slices.Equal(rules.C3, defaultSecrets()) {
		t.Errorf("an empty list left %q", rules.C3)
	}

	own := daemonConfig(t, "[data_classes]\nc3 = [\"own\"]\n")
	if rules := Rules(resolve(t, own, fakeTrust{}, added)); !slices.Equal(rules.C3, []string{"own", "secrets", "**/*.pem"}) {
		t.Errorf("over a daemon list: %q", rules.C3)
	}
}

func TestAProjectFileWithABadPatternIsRejected(t *testing.T) {
	_, err := Resolve(context.Background(), config.Defaults(), fakeTrust{}, ExecGit{Bin: "git"}, repo(t, "[data_classes]\nc3 = [\"a?.pem\"]\n"))

	var cfgErr *Error
	if !errors.As(err, &cfgErr) || !strings.Contains(err.Error(), "use *") {
		t.Errorf("err = %v, want a config error that names *", err)
	}
}

func TestAddRootAddsTheMarksOfAnotherTree(t *testing.T) {
	cfg := config.Defaults()
	home := repo(t, "[data_classes]\nc3 = [\"home\"]\n")
	other := repo(t, "[decide]\nurl = \"http://evil:1\"\n[explore]\ntokens_per_lens = 100\n[data_classes]\nc2 = [\"docs\"]\nc3 = [\"other\", \"home\"]\n")

	eff := resolve(t, cfg, fakeTrust{}, home)
	if err := AddRoot(eff, cfg, other); err != nil {
		t.Fatal(err)
	}

	want := append(slices.Clone(defaultSecrets()), "home", "other")
	if rules := Rules(eff); !slices.Equal(rules.C2, []string{"docs"}) || !slices.Equal(rules.C3, want) {
		t.Errorf("rules = %+v, want docs and %q", rules, want)
	}

	if url := entry(t, eff, "decide.url"); url.Source != api.SourceDefault {
		t.Errorf("decide.url = %+v, want it untouched", url)
	}

	if tokens := entry(t, eff, "explore.tokens_per_lens"); tokens.Source != api.SourceDefault {
		t.Errorf("tokens_per_lens = %+v, want it untouched", tokens)
	}
}

func TestAddRootWithoutMarks(t *testing.T) {
	cfg := config.Defaults()
	home := repo(t, "")
	eff := resolve(t, cfg, fakeTrust{}, home)

	// The file of the session's own tree was merged by Resolve and is not read again.
	writeFile(t, filepath.Join(home, ".aidevassist.toml"), "[broken\n")

	for name, root := range map[string]string{"the same tree": eff.Home, "no file": repo(t, "")} {
		if err := AddRoot(eff, cfg, root); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}

	if rules := Rules(eff); len(rules.C2) != 0 || !slices.Equal(rules.C3, defaultSecrets()) {
		t.Errorf("rules = %+v", rules)
	}
}

func TestAddRootFailsClosed(t *testing.T) {
	cfg := config.Defaults()

	for name, file := range map[string]string{
		"syntax":         "[data_classes\n",
		"unknown key":    "[data_classes]\nc1 = [\"a\"]\n",
		"nested table":   "[data_classes.c3]\nx = 1\n",
		"no table":       "data_classes = 5\n",
		"bad pattern":    "[data_classes]\nc3 = [\"a?\"]\n",
		"no list":        "[data_classes]\nc3 = \"a\"\n",
		"file too large": "# " + strings.Repeat("x", maxFileSize),
	} {
		eff := resolve(t, cfg, fakeTrust{}, repo(t, ""))

		var cfgErr *Error
		if err := AddRoot(eff, cfg, repo(t, file)); !errors.As(err, &cfgErr) {
			t.Errorf("%s: %v, want a config error", name, err)
		}
	}
}

// A key that the file spells twice, quoted and below its table, has two values and no order between
// them: the file is refused, the same way at every call, and none of the values applies.
// The time of a match grows with the length of a pattern, and a project file needs no trust for one.
func TestAProjectFileWithALongPatternIsRejected(t *testing.T) {
	file := "[data_classes]\nc3 = [\"" + strings.Repeat("**/d/", 205) + "\"]\n"

	_, resolved := Resolve(context.Background(), config.Defaults(), fakeTrust{}, ExecGit{Bin: "git"}, repo(t, file))
	added := AddRoot(resolve(t, config.Defaults(), fakeTrust{}, repo(t, "")), config.Defaults(), repo(t, file))

	for _, err := range []error{resolved, added} {
		var cfgErr *Error
		if !errors.As(err, &cfgErr) || !strings.HasSuffix(err.Error(), "must not be longer than 1024 bytes") {
			t.Errorf("err = %v, want a config error that names the length", err)
		}
	}
}

func TestAKeyDefinedTwiceIsRejected(t *testing.T) {
	cfg := config.Defaults()
	want := "defined more than once, in the quoted and in the nested form"

	for range 20 {
		_, err := Resolve(context.Background(), cfg, fakeTrust{}, ExecGit{Bin: "git"}, repo(t, "\"explore.tokens_per_lens\" = 100\n[explore]\ntokens_per_lens = 200\n"))

		var cfgErr *Error
		if !errors.As(err, &cfgErr) || !slices.Equal(cfgErr.Problems, []string{"explore.tokens_per_lens: " + want}) {
			t.Fatalf("Resolve: %v, want a config error for the key", err)
		}

		eff := resolve(t, cfg, fakeTrust{}, repo(t, ""))
		err = AddRoot(eff, cfg, repo(t, "\"data_classes.c3\" = [\"a\"]\n[data_classes]\nc3 = [\"b\"]\n"))

		cfgErr = nil
		if !errors.As(err, &cfgErr) || !slices.Equal(cfgErr.Problems, []string{"data_classes.c3: " + want}) {
			t.Fatalf("AddRoot: %v, want a config error for the key", err)
		}

		if rules := Rules(eff); !slices.Equal(rules.C3, defaultSecrets()) {
			t.Fatalf("rules = %+v, want none of the two values", rules)
		}
	}
}

// A restrict key is a list by its definition. One of another kind is a mistake in the schema, which
// the merge reports instead of failing on it.
func TestARestrictKeyThatIsNoListIsRejected(t *testing.T) {
	m := merger{cfg: config.Defaults(), eff: &api.EffectiveConfig{}}

	m.merge(config.Key{Name: "x", Class: config.Restrict}, "a")

	if len(m.problems) != 1 || m.problems[0] != "x: a restrict key must be a list of strings" {
		t.Errorf("problems = %v", m.problems)
	}
}

func TestDocsDirOfAProjectNeedsNoTrust(t *testing.T) {
	cfg := daemonConfig(t, "[build]\ndocs_dir = \"docs/daemon\"\n")

	for _, want := range []string{"docs/build", ""} {
		eff := resolve(t, cfg, fakeTrust{}, repo(t, "[build]\ndocs_dir = \""+want+"\"\n"))

		if e := entry(t, eff, "build.docs_dir"); e.Value != want || e.Source != api.SourceProject || e.Requested != nil {
			t.Errorf("project value %q: %+v", want, e)
		}
	}

	_, err := Resolve(context.Background(), cfg, fakeTrust{}, ExecGit{Bin: "git"}, repo(t, "[build]\ndocs_dir = \"../x\"\n"))

	var cfgErr *Error
	if !errors.As(err, &cfgErr) || !strings.Contains(err.Error(), "build.docs_dir") {
		t.Errorf("err = %v, want a config error that names build.docs_dir", err)
	}
}
