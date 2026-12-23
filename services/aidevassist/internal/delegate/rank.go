package delegate

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/d1"
)

// DefaultRankLevels are the score levels of rank when the input sets none.
var DefaultRankLevels = []string{"does not meet the criterion", "meets it barely", "meets it partly", "meets it mostly", "meets it fully"}

// Rank scores every item against in.Criterion with one score question per item over one shared
// state, in one request, and returns the items by score, best first; ties keep the input order.
func Rank(ctx context.Context, d Decider, in api.RankInput) (*api.RankOutput, error) {
	levels, err := checkRank(in)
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

	model, answers, err := d.Ask(ctx, rankState(in.Criterion, in.Items), qs)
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

// checkRank validates a rank input and returns the levels to ask with. The built state is capped at
// api.MaxRankState bytes: bytes are at least characters, so the claude path never cuts an item line
// whose question still asks for an answer.
func checkRank(in api.RankInput) ([]string, error) {
	if err := checkInstruction("criterion", in.Criterion); err != nil {
		return nil, err
	}

	if err := checkOneLine("criterion", in.Criterion); err != nil {
		return nil, err
	}

	if len(in.Items) == 0 || len(in.Items) > api.MaxRankItems {
		return nil, invalid("items must hold 1 to %d entries", api.MaxRankItems)
	}

	for k, item := range in.Items {
		field := fmt.Sprintf("items[%d]", k)

		if err := checkText(field, item); err != nil {
			return nil, err
		}

		if err := checkOneLine(field, item); err != nil {
			return nil, err
		}

		if len(item) > api.MaxItemLength {
			return nil, invalid("%s is longer than %d bytes", field, api.MaxItemLength)
		}
	}

	levels := DefaultRankLevels

	if len(in.Levels) > 0 {
		if err := checkLevels("levels", in.Levels); err != nil {
			return nil, err
		}

		levels = in.Levels
	}

	if n := len(rankState(in.Criterion, in.Items)); n > api.MaxRankState {
		return nil, invalid("criterion and items take %d bytes, at most %d are allowed", n, api.MaxRankState)
	}

	return levels, nil
}

// checkOneLine refuses line breaks: they would let a criterion or an item forge further "i<k>:"
// lines of the state.
func checkOneLine(field, s string) error {
	if strings.ContainsAny(s, "\r\n") {
		return invalid("%s must not contain line breaks", field)
	}

	return nil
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
