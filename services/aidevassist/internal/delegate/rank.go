package delegate

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/d1"
)

// DefaultRankLevels are the score levels of rank when the input sets none.
var DefaultRankLevels = []string{"does not meet the criterion", "meets it barely", "meets it partly", "meets it mostly", "meets it fully"}

// Rank scores every item against in.Criterion with one score question per item over one shared
// state, in one request, and returns the items by score, best first; ties keep the input order.
func Rank(ctx context.Context, d Decider, in api.RankInput) (*api.RankOutput, error) {
	levels, state, err := checkRank(in)
	if err != nil {
		return nil, err
	}

	qs := make(map[string]d1.Question, len(in.Items))
	for k := range in.Items {
		qs["q"+strconv.Itoa(k)] = d1.Question{
			Type:         typeScore,
			Instructions: fmt.Sprintf("How well does item i%d meet the criterion?", k),
			Levels:       levels,
		}
	}

	model, answers, err := d.Ask(ctx, state, qs)
	if err != nil {
		return nil, fmt.Errorf("rank: %w", err)
	}

	items := make([]api.RankedItem, len(in.Items))

	for k := range in.Items {
		a := answers["q"+strconv.Itoa(k)]
		if a.Score == nil || a.Confidence == nil {
			return nil, fmt.Errorf("rank: decision model: no score answer for q%d", k)
		}

		items[k] = api.RankedItem{Index: k, Score: *a.Score, Confidence: *a.Confidence}
	}

	slices.SortFunc(items, func(a, b api.RankedItem) int {
		if c := cmp.Compare(b.Score, a.Score); c != 0 {
			return c
		}

		return cmp.Compare(a.Index, b.Index)
	})

	return &api.RankOutput{Items: items, Levels: len(levels), Model: model}, nil
}

// checkRank validates a rank input and returns the levels to ask with and the state to ask about.
// The state is capped at api.MaxRankState bytes: bytes are at least characters, so the claude path
// never refuses it for its length.
func checkRank(in api.RankInput) ([]string, string, error) {
	if err := checkInstruction("criterion", in.Criterion); err != nil {
		return nil, "", err
	}

	if err := checkOneLine("criterion", in.Criterion); err != nil {
		return nil, "", err
	}

	if len(in.Items) == 0 || len(in.Items) > api.MaxRankItems {
		return nil, "", Invalid("items must hold 1 to %d entries", api.MaxRankItems)
	}

	for k, item := range in.Items {
		if err := checkLine(fmt.Sprintf("items[%d]", k), item, api.MaxItemLength); err != nil {
			return nil, "", err
		}
	}

	levels := DefaultRankLevels

	if len(in.Levels) > 0 {
		if err := checkLevels("levels", in.Levels); err != nil {
			return nil, "", err
		}

		levels = in.Levels
	}

	state := rankState(in.Criterion, in.Items)
	if len(state) > api.MaxRankState {
		return nil, "", Invalid("criterion and items take %d bytes, at most %d are allowed", len(state), api.MaxRankState)
	}

	return levels, state, nil
}

// checkLine requires one entry of a list: not blank, on one line and of at most limit bytes.
func checkLine(field, s string, limit int) error {
	if err := checkText(field, s); err != nil {
		return err
	}

	if err := checkOneLine(field, s); err != nil {
		return err
	}

	if len(s) > limit {
		return Invalid("%s is longer than %d bytes", field, limit)
	}

	return nil
}

// checkOneLine refuses line breaks: they would let a criterion or an item forge further "i<k>:"
// lines of the state. A model can read any control character and the Unicode line and paragraph
// separators as a line break, so all of them are refused; a tab is not one.
func checkOneLine(field, s string) error {
	if strings.ContainsFunc(s, breaksLine) {
		return Invalid("%s must not contain line breaks or control characters", field)
	}

	return nil
}

func breaksLine(r rune) bool {
	return r != '\t' && (unicode.IsControl(r) || r == '\u2028' || r == '\u2029')
}

// rankState states the criterion once and lists every item as a line "i<k>: <item>"; every line,
// the last one included, ends with a newline.
func rankState(criterion string, items []string) string {
	var b strings.Builder

	b.WriteString("Criterion: " + criterion + "\n\nItems:\n")

	for k, item := range items {
		fmt.Fprintf(&b, "i%d: %s\n", k, item)
	}

	return b.String()
}
