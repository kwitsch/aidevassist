// Package dataclass decides from its path who may see the content of a file. It is the only matcher
// of the data_classes patterns. The pattern language is the common part of the patterns of git
// and Claude Code, which get the same patterns.
package dataclass

import (
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
)

// Class says who may see the content of a file. A later class is stricter.
type Class int

// Classes of a file.
const (
	C1 Class = iota + 1 // every configured recipient; the class of unlisted paths
	C2                  // this machine and Claude only
	C3                  // no tool sends or prints the content
)

func (c Class) String() string {
	switch c {
	case C2:
		return "C2"
	case C3:
		return "C3"
	}

	return "C1"
}

// Rules are the patterns of one call.
type Rules struct{ C2, C3 []string }

// Of returns the strictest class of a path relative to the working tree root, and its pattern.
func (r Rules) Of(name string) (Class, string) {
	return r.OfUntil(name, func() bool { return false })
}

// OfUntil is Of for a caller whose time is limited. It asks stop before every pattern. Once stop returns
// true, the class is C3 without a pattern: what is not known counts as secret.
func (r Rules) OfUntil(name string, stop func() bool) (Class, string) {
	m := newMatcher(strings.Split(path.Clean(filepath.ToSlash(name)), "/"))

	for _, pattern := range r.C3 {
		if stop() {
			return C3, ""
		}

		if m.match(pattern) {
			return C3, pattern
		}
	}

	for _, pattern := range r.C2 {
		if stop() {
			return C3, ""
		}

		if m.match(pattern) {
			return C2, pattern
		}
	}

	return C1, ""
}

// Refuse returns "<path> is C3 (data_classes.c3 pattern <pattern>)" for the first path of class floor
// or stricter, "" when there is none.
func (r Rules) Refuse(floor Class, paths ...string) string {
	for _, p := range paths {
		if class, pattern := r.Of(p); class >= floor {
			return refusal(p, class, pattern)
		}
	}

	return ""
}

// RefuseNamed is Refuse for files a caller names: each path is checked as given and, when it
// resolves inside root, as resolved by filepath.EvalSymlinks, so that a link does not hide the class.
// The reason names the path as given. No file is opened.
func (r Rules) RefuseNamed(root string, floor Class, paths ...string) string {
	for _, p := range paths {
		if class, pattern := r.OfResolved(root, p); class >= floor {
			return refusal(p, class, pattern)
		}
	}

	return ""
}

// OfResolved is the stricter class of name as given and, when it resolves inside root, as resolved
// by filepath.EvalSymlinks, with its pattern. No file is opened.
func (r Rules) OfResolved(root, name string) (Class, string) {
	class, pattern := r.Of(name)

	if target, ok := resolved(root, name); ok {
		if c, p := r.Of(target); c > class {
			return c, p
		}
	}

	return class, pattern
}

// Restricted returns the patterns of all classes from floor up, in a new slice.
func (r Rules) Restricted(floor Class) []string {
	if floor >= C3 {
		return slices.Clone(r.C3)
	}

	return slices.Concat(r.C2, r.C3)
}

// Expand returns the patterns in the form for git and Claude Code: to them "name/**" means
// only what lies below name, so the bare form, which covers a file of that name too, follows it.
func Expand(patterns []string) []string {
	out := make([]string, 0, len(patterns))

	for _, pattern := range patterns {
		out = append(out, pattern)

		bare := pattern
		for strings.HasSuffix(bare, "/**") {
			bare = strings.TrimSuffix(bare, "/**")
		}

		if bare != pattern && bare != "**" {
			out = append(out, bare)
		}
	}

	return out
}

// maxPattern is the length of the longest pattern. The time of a match grows with it.
const maxPattern = 1024

// Check reports a pattern the matcher does not accept.
func Check(pattern string) error {
	switch {
	case pattern == "":
		return errors.New("must not be empty")
	case len(pattern) > maxPattern:
		return fmt.Errorf("must not be longer than %d bytes", maxPattern)
	case strings.TrimSpace(pattern) != pattern:
		return errors.New("must not start or end with white space")
	case strings.ContainsFunc(pattern, unicode.IsControl):
		return errors.New("must not hold a control character")
	case strings.HasPrefix(pattern, "!"):
		return errors.New("a pattern cannot be negated")
	case strings.Contains(pattern, "?"):
		return errors.New("? is not supported, use * instead")
	case strings.ContainsAny(pattern, `,[]{}()\`):
		return errors.New(`the characters , [ ] { } ( ) and \ are not supported, use * in their place`)
	case pattern == "." || !filepath.IsLocal(pattern) || pattern != path.Clean(pattern):
		return errors.New("must be a clean path relative to the root of the working tree")
	}

	for segment := range strings.SplitSeq(pattern, "/") {
		if strings.Contains(segment, "**") && segment != "**" {
			return errors.New("** must be a whole path segment")
		}
	}

	return nil
}

func refusal(name string, class Class, pattern string) string {
	return name + " is " + class.String() + " (data_classes." + strings.ToLower(class.String()) + " pattern " + pattern + ")"
}

// resolved returns where name leads, relative to root; ok is false when it does not resolve or leaves root.
func resolved(root, name string) (rel string, ok bool) {
	base, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", false
	}

	target, err := filepath.EvalSymlinks(filepath.Join(base, name))
	if err != nil {
		return "", false
	}

	rel, err = filepath.Rel(base, target)

	return rel, err == nil && filepath.IsLocal(rel)
}

// matcher matches one path with one pattern after the other.
type matcher struct {
	segments []string
	// covered[n] says that the components of the pattern read so far cover exactly the first n segments.
	// The row is as long as the path, whatever the pattern, and serves all patterns.
	covered []bool
	steps   int // the pairs of a component and a segment looked at, the work of all matches
}

func newMatcher(segments []string) *matcher {
	return &matcher{segments: segments, covered: make([]bool, len(segments)+1)}
}

// match reports whether pattern matches the path or a directory above it. A project can add patterns
// without trust, so its time is bounded: a component looks at each segment once, and ** at each place
// between them.
func (m *matcher) match(pattern string) bool {
	clear(m.covered)
	m.covered[0] = true

	// Only the places from low to high can be true, and low is.
	low, high, end := 0, 0, len(m.segments)

	for component := range strings.SplitSeq(pattern, "/") {
		if component == "**" {
			for n := low; n <= end; n++ {
				m.covered[n] = true
			}

			m.steps += end - low + 1
			high = end

			continue
		}

		next := -1

		// Downwards, because each place is written after it was read.
		for n := min(high, end-1); n >= low; n-- {
			m.steps++

			m.covered[n+1] = m.covered[n] && matches(component, m.segments[n])
			if m.covered[n+1] {
				next = n + 1
			}
		}

		if next < 0 {
			return false
		}

		m.covered[low] = false
		low, high = next, min(high+1, end)
	}

	return true
}

// matches reports whether a component of a pattern other than ** matches a segment.
func matches(component, segment string) bool {
	ok, err := path.Match(component, segment)

	return err == nil && ok
}
