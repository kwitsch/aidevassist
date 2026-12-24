package plan

import (
	"math"
	"regexp"
	"slices"
	"strings"
)

// Parameters of BM25: how fast a repeated word stops counting, and how much a long text is damped.
const (
	saturation = 1.2
	lengthNorm = 0.75
)

var (
	word = regexp.MustCompile(`[A-Za-z][A-Za-z0-9]+`)
	// acronym finds the end of a run of capitals before a capitalized word (HTTPServer).
	acronym = regexp.MustCompile(`([A-Z])([A-Z][a-z])`)
	part    = regexp.MustCompile(`[A-Z]?[a-z0-9]+|[A-Z]+`)
)

// common holds the stems of the English words that say nothing about a task.
var common = stems(`the an and or nor but if then than so that this these those it its they them their
	he she his her we us our you your who which what when where why how
	is are was were be been being am do does did done has have had having
	can could may might must shall should will would
	in into on onto of off to from by for with without within at as about after before between
	through during under over again
	not no only also even just still every each all any some both such same other instead there here
	because while already always never`)

func stems(words string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(words) {
		out[stem(w)] = true
	}

	return out
}

// terms returns the stemmed lower-case words of a text. A name in camel case gives the whole name
// and its parts; a part of one or two letters is dropped.
func terms(text string) []string {
	var out []string

	for _, w := range word.FindAllString(text, -1) {
		parts := part.FindAllString(acronym.ReplaceAllString(w, "$1 $2"), -1)
		if len(parts) > 1 {
			out = append(out, stem(strings.ToLower(w)))
		}

		for _, p := range parts {
			if len(p) > 2 {
				out = append(out, stem(strings.ToLower(p)))
			}
		}
	}

	return out
}

// stem cuts one common ending off a lower-case word and then a final e, so that the forms of a word
// match: files and file, caches and cache, parsed and parse. Words of up to 4 letters keep their e,
// so that note does not become the common word not.
func stem(w string) string {
	w = cutEnding(w)
	if len(w) > 4 {
		return strings.TrimSuffix(w, "e")
	}

	return w
}

// cutEnding cuts ing or ed off a longer word, else the ending of a plural.
func cutEnding(w string) string {
	if len(w) <= 3 {
		return w
	}

	if len(w) > 4 {
		for _, ending := range []string{"ing", "ed"} {
			if short, ok := strings.CutSuffix(w, ending); ok {
				return short
			}
		}
	}

	if short, ok := strings.CutSuffix(w, "es"); ok {
		for _, sibilant := range []string{"ss", "x", "zz", "ch", "sh"} {
			if strings.HasSuffix(short, sibilant) {
				return short
			}
		}
	}

	if strings.HasSuffix(w, "ss") {
		return w
	}

	return strings.TrimSuffix(w, "s")
}

// lexical scores every file by how well its text matches the words of the task (BM25). A file
// without text or without a word of the task scores 0.
func lexical(files []File, task string) []float64 {
	out := make([]float64, len(files))

	// The query keeps the order of the task, so that equal inputs add up to equal scores.
	var query []string

	for _, t := range terms(task) {
		if !common[t] && !slices.Contains(query, t) {
			query = append(query, t)
		}
	}

	if len(query) == 0 {
		return out
	}

	// counts holds per file how often it has each term of the query, holders how many files have it.
	counts := make([][]float64, len(files))
	lengths := make([]float64, len(files))
	holders := make([]float64, len(query))
	total := 0.0

	for i, f := range files {
		found := map[string]int{}
		words := terms(f.text)

		for _, t := range words {
			found[t]++
		}

		counts[i] = make([]float64, len(query))
		lengths[i] = float64(len(words))
		total += lengths[i]

		for q, t := range query {
			if n := found[t]; n > 0 {
				counts[i][q] = float64(n)
				holders[q]++
			}
		}
	}

	n := float64(len(files))

	for i := range files {
		for q, tf := range counts[i] {
			if tf == 0 {
				continue
			}

			idf := math.Log(1 + (n-holders[q]+0.5)/(holders[q]+0.5))
			norm := 1 - lengthNorm + lengthNorm*lengths[i]/(total/n)
			out[i] += idf * tf * (saturation + 1) / (tf + saturation*norm)
		}
	}

	return out
}
