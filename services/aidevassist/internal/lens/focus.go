package lens

import "fmt"

// testOutside is true for a test that belongs to no file of the focus: neither a focus file itself
// nor the sibling test of one. An empty focus has no outside.
func testOutside(focus map[string]bool, rel string) bool {
	if len(focus) == 0 || focus[rel] || !isTest(rel) {
		return false
	}

	for file := range focus {
		if testSibling(file) == rel {
			return false
		}
	}

	return true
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
