// Package opencoderun starts opencode run children: read-only work in a working tree (Ask, Generate,
// Consult) and schema-constrained answers without tools (Structured).
package opencoderun

import (
	"regexp"
	"slices"
	"strings"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/dataclass"
)

var starRun = regexp.MustCompile(`\*+`)

// denyResources translates deny patterns of the daemon into resources of opencode's read permission.
// opencode matches differently: a bare directory does not cover what lies below it, * also matches /,
// and /**/ needs at least one component. The result denies at least what the daemon's matcher covers.
func denyResources(deny []string) []string {
	var out []string

	emit := func(resources ...string) {
		for _, r := range resources {
			if !slices.Contains(out, r) {
				out = append(out, r)
			}
		}
	}

	merged := make([]string, len(deny))
	for i, pattern := range deny {
		merged[i] = mergeStars(pattern)
	}

	for _, p := range dataclass.Expand(merged) {
		switch {
		case p == "**":
			emit("*")

			continue
		case strings.HasSuffix(p, "/**"):
			// Its bare form follows from Expand.
			emit(p)

			continue
		}

		emit(p, p+"/**")

		if !strings.Contains("/"+p+"/", "/**/") {
			continue
		}

		rest, anywhere := strings.CutPrefix(p, "**/")
		q := starRun.ReplaceAllString(strings.ReplaceAll(rest, "/**/", "*"), "*")
		emit(q, q+"/**")

		if anywhere {
			// q alone is anchored at the root.
			emit("**/"+q, "**/"+q+"/**")
		}
	}

	return out
}

// mergeStars makes one ** of every run of ** components.
func mergeStars(pattern string) string {
	return strings.Join(slices.CompactFunc(strings.Split(pattern, "/"), func(a, b string) bool { return a == "**" && b == "**" }), "/")
}
