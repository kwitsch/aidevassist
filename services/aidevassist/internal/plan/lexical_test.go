package plan

import (
	"slices"
	"testing"
)

func TestTerms(t *testing.T) {
	for text, want := range map[string][]string{
		"maxTokens":            {"maxtoken", "max", "token"},
		"HTTPServer":           {"httpserver", "http", "server"},
		"MAX_TOKENS snake_row": {"max", "token", "snak", "row"},
		"utf8 7 42nd a.go":     {"utf8"},
		"toID isOk":            {"toid", "isok"},
		"parsing Parsed boxes": {"pars", "pars", "box"},
		"tokens files uses":    {"token", "file", "use"},
		"größe, x":             nil, // the pieces around the umlaut are too short
		"":                     nil,
	} {
		if got := terms(text); !slices.Equal(got, want) {
			t.Errorf("terms(%q) = %q, want %q", text, got, want)
		}
	}
}

func TestLexicalPrefersTheRareWord(t *testing.T) {
	files := []File{
		{Path: "common.go", text: "package common package package"},
		{Path: "rare.go", text: "package rare quokka"},
		{Path: "other.go", text: "package other"},
		{Path: "empty.go"},
	}

	got := lexical(files, "Move the package of the quokkas, the quokkas!")
	if len(got) != len(files) || got[1] <= got[0] || got[0] <= 0 || got[3] != 0 {
		t.Errorf("scores = %v, want rare.go above common.go and 0 for the file without text", got)
	}

	if once := lexical(files, "Move the package of the quokka"); !slices.Equal(got, once) {
		t.Errorf("a repeated word counts again: %v, once %v", got, once)
	}
}

func TestLexicalPrefersTheShorterText(t *testing.T) {
	got := lexical([]File{{text: "quokka one two three four five six seven"}, {text: "quokka one"}}, "quokka")
	if got[1] <= got[0] {
		t.Errorf("scores = %v, want the shorter text in front", got)
	}
}

func TestLexicalIgnoresCommonWordsAndEmptyInputs(t *testing.T) {
	files := []File{{text: "the call should always work without this"}, {text: "every one must also"}}

	for _, task := range []string{"This should always, without the", "Every must also", "", "t"} {
		if got := lexical(files, task); !slices.Equal(got, []float64{0, 0}) {
			t.Errorf("lexical(%q) = %v, want zeros", task, got)
		}
	}

	if got := lexical(nil, "quokka"); len(got) != 0 {
		t.Errorf("no files: %v", got)
	}

	if got := lexical([]File{{}, {}}, "quokka"); !slices.Equal(got, []float64{0, 0}) {
		t.Errorf("files without text: %v", got)
	}
}

func TestStemMatchesTheFormsOfAWord(t *testing.T) {
	for one, other := range map[string]string{
		"files": "file", "types": "type", "modules": "module", "caches": "cache", "parsed": "parse",
		"parsing": "parse", "classes": "class", "boxes": "box", "hashes": "hash", "cases": "case", "sizes": "size",
	} {
		if stem(one) != stem(other) {
			t.Errorf("stem(%q) = %q, stem(%q) = %q", one, stem(one), other, stem(other))
		}
	}

	if stem("note") == stem("not") {
		t.Error("note is taken for a common word")
	}
}
