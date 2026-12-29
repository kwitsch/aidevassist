package lsp

import (
	"path/filepath"
	"strings"
)

// Language names what reads a file: a language server the daemon can run, or for Shell the index in the
// daemon. A server reads every file it is given as its own language and answers nonsense for others, so a
// file only goes to the server of its language.
type Language string

// The supported languages.
const (
	TypeScript Language = "typescript"
	Go         Language = "go"
	Shell      Language = "shell"
)

// Languages lists the languages with a server process, in the order `aidevassist lsp warm` prepares them.
// Shell files are answered by the index in internal/backend/shell.
func Languages() []Language { return []Language{TypeScript, Go} }

type fileType struct {
	lang Language
	id   string // of the protocol, for a file that goes to a server
}

// fileTypes maps an extension, in lower case, to what reads the file. Bats files are left out: their
// @test blocks are not valid shell syntax.
var fileTypes = map[string]fileType{
	".ts":   {TypeScript, "typescript"},
	".mts":  {TypeScript, "typescript"},
	".cts":  {TypeScript, "typescript"},
	".tsx":  {TypeScript, "typescriptreact"},
	".js":   {TypeScript, "javascript"},
	".mjs":  {TypeScript, "javascript"},
	".cjs":  {TypeScript, "javascript"},
	".jsx":  {TypeScript, "javascriptreact"},
	".go":   {Go, "go"},
	".sh":   {Shell, ""},
	".bash": {Shell, ""},
}

// LanguageOf returns what reads a file by its extension, a language server or the shell index; ok is false when
// nothing does.
func LanguageOf(path string) (lang Language, ok bool) {
	t, ok := typeOf(path)

	return t.lang, ok
}

func languageID(path string) string {
	t, _ := typeOf(path)

	return t.id
}

// typeOf looks the extension up without regard to its case: A.TS is a TypeScript file.
func typeOf(path string) (fileType, bool) {
	t, ok := fileTypes[strings.ToLower(filepath.Ext(path))]

	return t, ok
}

// Symbol kinds of the protocol, as far as a walk over the call hierarchy tells them apart.
const (
	KindFile      = 1
	KindModule    = 2
	KindNamespace = 3
	KindPackage   = 4
	KindMethod    = 6
	KindFunction  = 12
	KindVariable  = 13
)
