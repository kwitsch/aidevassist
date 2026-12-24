package lens

import "testing"

func TestTestedFileFollowsTheConventionOfTheLanguage(t *testing.T) {
	cases := map[string]string{
		"a/b_test.go":            "a/b.go",
		"src/x.test.ts":          "src/x.ts",
		"src/x.spec.tsx":         "src/x.tsx",
		"x.test.cjs":             "x.cjs",
		"pkg/test_run.py":        "pkg/run.py",
		"a/b.go":                 "",
		"test_helpers.go":        "",
		"openapi.spec.yaml":      "",
		"config.test.toml":       "",
		"docs/test_plan.md":      "",
		"x.test.helpers.ts":      "",
		"install/test/main.bats": "",
	}

	for file, want := range cases {
		if got := testedFile(file); got != want {
			t.Errorf("testedFile(%q) = %q, want %q", file, got, want)
		}
	}
}

func TestOnlyTestsOfOtherFilesAreOutsideTheFocus(t *testing.T) {
	focus := map[string]bool{"a/b.go": true, "src/x.ts": true, "c/d_test.go": true}

	outside := map[string]bool{
		"a/b_test.go":       false,
		"src/x.spec.ts":     false,
		"src/x.test.ts":     false,
		"c/d_test.go":       false,
		"a/other_test.go":   true,
		"src/y.test.ts":     true,
		"a/other.go":        false,
		"docs/x.md":         false,
		"test_helpers.go":   false,
		"openapi.spec.yaml": false,
		// The test of an outlined file, with another extension or in a test directory.
		"src/Button.test.ts":        false,
		"src/__tests__/x.test.ts":   false,
		"c/tests/test_run.py":       false,
		"src/__tests__/y.test.ts":   true,
		"test/a/other.test.mjs":     true,
		"src/Button/other.spec.tsx": true,
	}
	focus["src/Button.tsx"], focus["c/run.py"] = true, true

	for file, want := range outside {
		if got := testOutside(focus, file); got != want {
			t.Errorf("testOutside(%q) = %v, want %v", file, got, want)
		}
	}

	if testOutside(nil, "a/other_test.go") || testOutside(map[string]bool{}, "a/other_test.go") {
		t.Error("without a focus no test is outside")
	}
}

func TestScopesThatNameTests(t *testing.T) {
	for glob, want := range map[string]bool{
		"**/*_test.go":     true,
		"*.test.ts":        true,
		"*.{spec,test}.ts": true,
		"test_*.py":        true,
		"src/__tests__/**": true,
		"tests/**":         true,
		"services/**":      false,
		"latest/*.go":      false,
		"contest.go":       false,
		"!**/*_test.go":    false,
	} {
		if got := scopeNamesTests([]string{glob}); got != want {
			t.Errorf("scopeNamesTests(%q) = %v, want %v", glob, got, want)
		}
	}
}
