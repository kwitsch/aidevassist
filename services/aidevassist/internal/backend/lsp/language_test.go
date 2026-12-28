package lsp

import (
	"slices"
	"testing"
)

func TestLanguageIgnoresTheCaseOfTheExtension(t *testing.T) {
	for path, want := range map[string]Language{"a.ts": TypeScript, "A.TS": TypeScript, "Main.Go": Go, "RUN.SH": Shell} {
		if got, ok := LanguageOf(path); !ok || got != want {
			t.Errorf("LanguageOf(%s) = %s, %v; want %s", path, got, ok, want)
		}
	}

	if got := languageID("A.TSX"); got != "typescriptreact" {
		t.Errorf("languageID(A.TSX) = %q, want typescriptreact", got)
	}

	if _, ok := LanguageOf("a.py"); ok {
		t.Error("a.py has no language server")
	}
}

// Shell files have a language but no server process.
func TestLanguagesWithAServer(t *testing.T) {
	if got := Languages(); !slices.Equal(got, []Language{TypeScript, Go}) {
		t.Errorf("Languages = %v", got)
	}
}
