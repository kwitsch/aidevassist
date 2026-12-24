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
	}

	for file, want := range outside {
		if got := testOutside(focus, file); got != want {
			t.Errorf("testOutside(%q) = %v, want %v", file, got, want)
		}
	}

	if testOutside(nil, "a/other_test.go") || testOutside(map[string]bool{}, "a/other_test.go") {
		t.Error("without a focus no test is outside")
	}
}
