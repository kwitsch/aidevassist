// Package shell is the index of shell files: it reads them in the process with a parser and answers what a
// language server would, callers and callees included. It returns places in files, never source text.
package shell

// factsLimit bounds the facts that one handle uses, by their estimate; one file is checked while it is
// read. Only tests change it.
var factsLimit = 64 << 20

// errFacts is the error above factsLimit.
var errFacts = &Error{"the shell index needs more than 64 MiB"}

// Error says why the index has no answer. Its text holds no source text.
type Error struct{ text string }

func (e *Error) Error() string { return e.text }
