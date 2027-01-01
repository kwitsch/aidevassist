package opencoderun

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/dataclass"
)

func TestDenyResources(t *testing.T) {
	for _, c := range []struct {
		deny, want []string
	}{
		{nil, nil},
		{[]string{"secrets"}, []string{"secrets", "secrets/**"}},
		{[]string{"docs/**"}, []string{"docs/**", "docs"}},
		{[]string{"*.pem"}, []string{"*.pem", "*.pem/**"}},
		{[]string{"**/.env*"}, []string{"**/.env*", "**/.env*/**", ".env*", ".env*/**"}},
		{[]string{"a/**/b"}, []string{"a/**/b", "a/**/b/**", "a*b", "a*b/**"}},
		{[]string{"**/a/**/b"}, []string{"**/a/**/b", "**/a/**/b/**", "a*b", "a*b/**", "**/a*b", "**/a*b/**"}},
		{[]string{"**/**/a"}, []string{"**/a", "**/a/**", "a", "a/**"}},
		{[]string{"**"}, []string{"*"}},
		{[]string{"**/**"}, []string{"*"}},
		{[]string{"a/**/b/**"}, []string{"a/**/b/**", "a/**/b", "a*b", "a*b/**"}},
		{[]string{"a/**/*"}, []string{"a/**/*", "a/**/*/**", "a*", "a*/**"}},
		{[]string{"x", "x", "x/**"}, []string{"x", "x/**"}},
	} {
		if got := denyResources(c.deny); !slices.Equal(got, c.want) {
			t.Errorf("denyResources(%q) = %q, want %q", c.deny, got, c.want)
		}
	}
}

var stars = regexp.MustCompile(`(\\\*)+`)

// asOpencode is a resource as opencode matches it: * crosses /, and a leading **/ also matches nothing.
func asOpencode(resource string) *regexp.Regexp {
	rest, anywhere := strings.CutPrefix(resource, "**/")

	expr := stars.ReplaceAllString(regexp.QuoteMeta(rest), ".*")
	if anywhere {
		expr = "(.*/)?" + expr
	}

	return regexp.MustCompile("^" + expr + "$")
}

// combine returns every path of 1 to n of the components.
func combine(components []string, n int) []string {
	var all []string

	last := []string{""}

	for range n {
		var next []string

		for _, head := range last {
			for _, c := range components {
				next = append(next, strings.TrimPrefix(head+"/"+c, "/"))
			}
		}

		all, last = append(all, next...), next
	}

	return all
}

// What the daemon denies, opencode denies too; it may deny more.
func TestTheResourcesCoverWhatTheDaemonDenies(t *testing.T) {
	paths := combine([]string{"a", "b", "c"}, 5)

	for _, pattern := range combine([]string{"**", "*", "a", "b"}, 4) {
		if err := dataclass.Check(pattern); err != nil {
			t.Fatalf("%s: %v", pattern, err)
		}

		var resources []*regexp.Regexp
		for _, r := range denyResources([]string{pattern}) {
			resources = append(resources, asOpencode(r))
		}

		rules := dataclass.Rules{C3: []string{pattern}}

		for _, p := range paths {
			if class, _ := rules.Of(p); class != dataclass.C3 {
				continue
			}

			if !slices.ContainsFunc(resources, func(r *regexp.Regexp) bool { return r.MatchString(p) }) {
				t.Errorf("%s covers %s, %q do not", pattern, p, denyResources([]string{pattern}))
			}
		}
	}
}
