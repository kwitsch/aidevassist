package advise

import "strings"

// families orders Claude's model families from the weakest to the strongest.
var families = []string{"haiku", "sonnet", "opus", "fable"}

// rank is the place of a model's family in families, -1 for an unknown one.
func rank(model string) int {
	model = strings.ToLower(model)

	for i, f := range families {
		if strings.Contains(model, f) {
			return i
		}
	}

	return -1
}

// reviewer picks the model that answers a caller. "auto" is opus for haiku, sonnet and unknown
// callers and the next family above for the others. A reviewer that does not rank above the caller
// is refused: a model that reviews itself costs a second full read and adds nothing.
func reviewer(configured, caller string) (model, note string, ok bool) {
	from := rank(caller)

	if configured == "auto" {
		switch {
		case from == len(families)-1:
			return "", "", false
		case from >= rank("opus"):
			return families[from+1], "", true
		}

		configured = "opus"
	}

	to := rank(configured)

	switch {
	case from >= 0 && to >= 0 && to <= from:
		return "", "", false
	case from < 0:
		return configured, "the caller's model is unknown, so it is not checked that the reviewer is stronger", true
	default:
		return configured, "", true
	}
}
