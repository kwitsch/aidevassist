package lens

import (
	"fmt"
	"path"
	"strings"
)

// testedFile names the source file that a test file belongs to by the convention of its language:
// x_test.go, x.test.ts or x.spec.ts and test_x.py. It is "" for every other file. The same words
// elsewhere say nothing: test_helpers.go, openapi.spec.yaml and test_plan.md are no tests.
func testedFile(rel string) string {
	dir, base := path.Split(rel)
	ext := path.Ext(base)
	name := strings.TrimSuffix(base, ext)

	switch ext {
	case ".go":
		if source, ok := strings.CutSuffix(name, "_test"); ok {
			return dir + source + ext
		}
	case ".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs":
		for _, mark := range []string{".test", ".spec"} {
			if source, ok := strings.CutSuffix(name, mark); ok {
				return dir + source + ext
			}
		}
	case ".py":
		if source, ok := strings.CutPrefix(name, "test_"); ok {
			return dir + source + ext
		}
	}

	return ""
}

// testOutside is true for a test that belongs to no file of the focus: neither a focus file itself
// nor the test of one. An empty focus has no outside.
func testOutside(focus map[string]bool, rel string) bool {
	if len(focus) == 0 || focus[rel] {
		return false
	}

	source := testedFile(rel)

	return source != "" && !focus[source]
}

// unfocusedGap says how many hits testOutside left out, "" for none.
func unfocusedGap(n int) string {
	switch n {
	case 0:
		return ""
	case 1:
		return "1 hit in tests of files the plan does not outline is left out"
	}

	return fmt.Sprintf("%d hits in tests of files the plan does not outline are left out", n)
}
