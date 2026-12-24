// Package dataclass decides from its path who may see the content of a file. It is the only matcher
// of the data_classes patterns. The pattern language is the common part of the patterns of ripgrep,
// git and Claude Code, which get the same patterns.
package dataclass

import (
	"errors"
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
	segments := strings.Split(path.Clean(filepath.ToSlash(name)), "/")

	if pattern, ok := first(r.C3, segments); ok {
		return C3, pattern
	}

	if pattern, ok := first(r.C2, segments); ok {
		return C2, pattern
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

// Expand returns the patterns in the form for git, ripgrep and Claude Code: to them "name/**" means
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

// Check reports a pattern the matcher does not accept.
func Check(pattern string) error {
	switch {
	case pattern == "":
		return errors.New("must not be empty")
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

// first returns the first pattern that covers the path.
func first(patterns, segments []string) (string, bool) {
	for _, pattern := range patterns {
		if match(strings.Split(pattern, "/"), segments) {
			return pattern, true
		}
	}

	return "", false
}

// Memo states of a matcher: a pair of positions is computed once.
const (
	unknown int8 = iota
	no
	yes
)

// matcher holds the memo of one match. Each state is a pattern index and a segment index; without
// the memo, alternating ** segments would be tried in every placement.
type matcher struct {
	pattern  []string
	segments []string
	memo     []int8
}

// match reports whether pattern matches the path or a directory above it: an exhausted pattern is a match.
func match(pattern, segments []string) bool {
	m := &matcher{
		pattern:  pattern,
		segments: segments,
		memo:     make([]int8, (len(pattern)+1)*(len(segments)+1)),
	}

	return m.from(0, 0)
}

// from reports whether the pattern from index p matches the segments from index s.
func (m *matcher) from(p, s int) bool {
	if p == len(m.pattern) {
		return true
	}

	state := &m.memo[p*(len(m.segments)+1)+s]
	if *state == unknown {
		*state = no

		if m.compute(p, s) {
			*state = yes
		}
	}

	return *state == yes
}

func (m *matcher) compute(p, s int) bool {
	if m.pattern[p] == "**" {
		// Repeated ** mean the same as one and would only multiply the attempts.
		next := p + 1
		for next < len(m.pattern) && m.pattern[next] == "**" {
			next++
		}

		for i := s; i <= len(m.segments); i++ {
			if m.from(next, i) {
				return true
			}
		}

		return false
	}

	if s == len(m.segments) {
		return false
	}

	ok, err := path.Match(m.pattern[p], m.segments[s])

	return err == nil && ok && m.from(p+1, s+1)
}
