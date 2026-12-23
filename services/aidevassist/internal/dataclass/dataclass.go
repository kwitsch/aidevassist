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

// Refuse returns "<path> is C3 (data_classes.c3 pattern <pattern>)" for the first path of class min
// or stricter, "" when there is none.
func (r Rules) Refuse(min Class, paths ...string) string {
	for _, p := range paths {
		if class, pattern := r.Of(p); class >= min {
			return refusal(p, class, pattern)
		}
	}

	return ""
}

// RefuseNamed is Refuse for files a caller names: each path is checked as given and, when it
// resolves inside root, as resolved by filepath.EvalSymlinks, so that a link does not hide the class.
// The reason names the path as given. No file is opened.
func (r Rules) RefuseNamed(root string, min Class, paths ...string) string {
	for _, p := range paths {
		if reason := r.Refuse(min, p); reason != "" {
			return reason
		}

		if real, ok := resolved(root, p); ok {
			if class, pattern := r.Of(real); class >= min {
				return refusal(p, class, pattern)
			}
		}
	}

	return ""
}

// Restricted returns the patterns of all classes from min up, in a new slice.
func (r Rules) Restricted(min Class) []string {
	if min >= C3 {
		return slices.Clone(r.C3)
	}

	return slices.Concat(r.C2, r.C3)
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

	real, err := filepath.EvalSymlinks(filepath.Join(base, name))
	if err != nil {
		return "", false
	}

	rel, err = filepath.Rel(base, real)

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

// match reports whether pattern matches the path or a directory above it: an exhausted pattern is a match.
func match(pattern, segments []string) bool {
	if len(pattern) == 0 {
		return true
	}

	if pattern[0] == "**" {
		// Repeated ** mean the same as one and would only multiply the attempts.
		for len(pattern) > 1 && pattern[1] == "**" {
			pattern = pattern[1:]
		}

		for i := range len(segments) + 1 {
			if match(pattern[1:], segments[i:]) {
				return true
			}
		}

		return false
	}

	if len(segments) == 0 {
		return false
	}

	ok, err := path.Match(pattern[0], segments[0])

	return err == nil && ok && match(pattern[1:], segments[1:])
}
