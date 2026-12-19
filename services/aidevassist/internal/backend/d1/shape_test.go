package d1

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

func noulQ() wireQuestion { return wireQuestion{Type: "noul", Instructions: "relevant?"} }

func choiceQ() wireQuestion {
	return wireQuestion{Type: "choice", Instructions: "which?", Criteria: map[string]string{"b": "second", "a": "first"}}
}

func scoreQ() wireQuestion {
	return wireQuestion{Type: "score", Instructions: "how much?", Criteria: []string{"low", "mid", "high"}}
}

// sub returns the JSON of the value at path inside a schema, with sorted keys.
func sub(t *testing.T, raw []byte, path ...string) string {
	t.Helper()

	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}

	for _, p := range path {
		m, ok := v.(map[string]any)
		if !ok {
			t.Fatalf("no object at %q", p)
		}

		v = m[p]
	}

	out, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}

	return string(out)
}

const unitJSON = `{"maximum":1,"minimum":0,"type":"number"}`

func TestAnswerSchemaIsStrict(t *testing.T) {
	raw, err := answerSchema(map[string]wireQuestion{"q0": noulQ(), "q1": choiceQ(), "q2": scoreQ()})
	if err != nil {
		t.Fatal(err)
	}

	if got := sub(t, raw, "required"); got != `["answers"]` {
		t.Errorf("required = %s", got)
	}

	if got := sub(t, raw, "additionalProperties"); got != "false" {
		t.Errorf("additionalProperties = %s", got)
	}

	if got := sub(t, raw, "properties", "answers", "required"); got != `["q0","q1","q2"]` {
		t.Errorf("answers.required = %s", got)
	}

	if got := sub(t, raw, "properties", "answers", "additionalProperties"); got != "false" {
		t.Errorf("answers.additionalProperties = %s", got)
	}

	noul := `{"additionalProperties":false,"properties":{"noul":` + unitJSON + `,"type":{"const":"noul"}},"required":["noul","type"],"type":"object"}`
	if got := sub(t, raw, "properties", "answers", "properties", "q0"); got != noul {
		t.Errorf("noul schema = %s\nwant          %s", got, noul)
	}

	choice := `{"additionalProperties":false,"properties":{"choice":{"enum":["a","b"],"type":"string"},"confidence":` + unitJSON +
		`,"probabilities":{"additionalProperties":false,"properties":{"a":` + unitJSON + `,"b":` + unitJSON + `},"required":["a","b"],"type":"object"}` +
		`,"type":{"const":"choice"}},"required":["choice","confidence","probabilities","type"],"type":"object"}`
	if got := sub(t, raw, "properties", "answers", "properties", "q1"); got != choice {
		t.Errorf("choice schema = %s\nwant            %s", got, choice)
	}

	score := `{"additionalProperties":false,"properties":{"confidence":` + unitJSON +
		`,"probabilities":{"additionalProperties":false,"properties":{"0":` + unitJSON + `,"1":` + unitJSON + `,"2":` + unitJSON + `},"required":["0","1","2"],"type":"object"}` +
		`,"score":{"maximum":2,"minimum":0,"type":"number"},"type":{"const":"score"}},"required":["confidence","probabilities","score","type"],"type":"object"}`
	if got := sub(t, raw, "properties", "answers", "properties", "q2"); got != score {
		t.Errorf("score schema = %s\nwant           %s", got, score)
	}
}

func TestAnswerSchemaIsDeterministic(t *testing.T) {
	qs := map[string]wireQuestion{"q1": choiceQ(), "q2": scoreQ()}
	for i := range 50 {
		qs["n"+strconv.Itoa(i)] = noulQ()
	}

	first, err := answerSchema(qs)
	if err != nil {
		t.Fatal(err)
	}

	for range 5 {
		again, err := answerSchema(qs)
		if err != nil || !bytes.Equal(first, again) {
			t.Fatalf("schema changed between calls (%v)", err)
		}
	}
}

func TestAnswerSchemaFallsBackToGenericAboveTheCap(t *testing.T) {
	qs := map[string]wireQuestion{}
	for i := range 1000 {
		qs["q"+strconv.Itoa(i)] = noulQ()
	}

	raw, err := answerSchema(qs)
	if err != nil {
		t.Fatal(err)
	}

	const generic = `{"properties":{"answers":{"additionalProperties":{"type":"object"},"type":"object"}},"required":["answers"],"type":"object"}`
	if string(raw) != generic {
		t.Errorf("schema of 1000 questions = %.200s..., want the generic schema", raw)
	}

	small, err := answerSchema(map[string]wireQuestion{"q0": noulQ()})
	if err != nil || string(small) == generic || len(small) > maxSchemaBytes {
		t.Errorf("small schema = %s (%v), want the exact one", small, err)
	}
}

func TestAnswerSchemaRejectsBadQuestions(t *testing.T) {
	many := map[string]string{}
	for i := range 256 {
		many["o"+strconv.Itoa(i)] = "x"
	}

	cases := map[string]wireQuestion{
		"unknown type":        {Type: "rank"},
		"choice without":      {Type: "choice"},
		"choice empty":        {Type: "choice", Criteria: map[string]string{}},
		"choice too many":     {Type: "choice", Criteria: many},
		"choice as list":      {Type: "choice", Criteria: []string{"a"}},
		"score without":       {Type: "score"},
		"score empty":         {Type: "score", Criteria: []string{}},
		"score too many":      {Type: "score", Criteria: []string{"0", "1", "2", "3", "4", "5", "6", "7", "8", "9", "10"}},
		"score as option map": {Type: "score", Criteria: map[string]string{"a": "b"}},
	}

	for name, q := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := answerSchema(map[string]wireQuestion{"q0": q})
			if err == nil || !strings.HasPrefix(err.Error(), "decision model (claude_p): question q0") {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestCheckAnswerAcceptsAndCalibrates(t *testing.T) {
	a, err := checkAnswer(noulQ(), json.RawMessage(`{"type":"noul","noul":0.95}`))
	if err != nil || a.Type != "noul" || a.Noul == nil || *a.Noul != 0.9994 {
		t.Errorf("noul = %+v (%v)", a, err)
	}

	a, err = checkAnswer(choiceQ(), json.RawMessage(`{"type":"choice","choice":"a","confidence":0.7,"probabilities":{"a":0.6,"b":0.2,"c":"extra"}}`))
	if err != nil || a.Type != "choice" || a.Choice == nil || *a.Choice != "a" || a.Confidence == nil || *a.Confidence != 0.7 ||
		len(a.Probabilities) != 2 || a.Probabilities["a"] != 0.75 || a.Probabilities["b"] != 0.25 {
		t.Errorf("choice = %+v (%v)", a, err)
	}

	a, err = checkAnswer(scoreQ(), json.RawMessage(`{"type":"score","score":1.2,"confidence":0.6,"probabilities":{"0":0.2,"1":0.2,"2":0.6}}`))
	if err != nil || a.Type != "score" || a.Score == nil || *a.Score != 1.4 || a.Confidence == nil || *a.Confidence != 0.6 {
		t.Fatalf("score = %+v (%v)", a, err)
	}

	if a.Probabilities["0"] != 0.2 || a.Probabilities["1"] != 0.2 || a.Probabilities["2"] != 0.6 || len(a.Probabilities) != 3 {
		t.Errorf("score probabilities = %v", a.Probabilities)
	}

	if a.Legend["0"] != "low" || a.Legend["1"] != "mid" || a.Legend["2"] != "high" || len(a.Legend) != 3 {
		t.Errorf("legend = %v", a.Legend)
	}
}

func TestNoulCalibration(t *testing.T) {
	cases := map[float64]float64{0.95: 0.9994, 0.9: 0.9959, 0.2: 0.0303, 0.05: 0.0006, 0.5: 0.5, 0: 0, 1: 1}

	for in, want := range cases {
		raw, _ := json.Marshal(map[string]any{"type": "noul", "noul": in})

		a, err := checkAnswer(noulQ(), raw)
		if err != nil || a.Noul == nil {
			t.Errorf("noul %v: %v", in, err)

			continue
		}

		if *a.Noul != want {
			t.Errorf("noul %v -> %v, want %v", in, *a.Noul, want)
		}
	}
}

func TestCheckAnswerRejectsInvalidShapes(t *testing.T) {
	cases := []struct {
		name string
		q    wireQuestion
		raw  string
	}{
		{"wrong type", noulQ(), `{"type":"choice","noul":0.5}`},
		{"noul above 1", noulQ(), `{"type":"noul","noul":1.5}`},
		{"noul below 0", noulQ(), `{"type":"noul","noul":-0.1}`},
		{"noul missing", noulQ(), `{"type":"noul"}`},
		{"noul as string", noulQ(), `{"type":"noul","noul":"0.5"}`},
		{"not an object", noulQ(), `[1]`},
		{"choice without confidence", choiceQ(), `{"type":"choice","choice":"a","probabilities":{"a":0.6,"b":0.4}}`},
		{"choice confidence above 1", choiceQ(), `{"type":"choice","choice":"a","confidence":2,"probabilities":{"a":0.6,"b":0.4}}`},
		{"choice not an option", choiceQ(), `{"type":"choice","choice":"z","confidence":0.5,"probabilities":{"a":0.6,"b":0.4}}`},
		{"choice probability missing", choiceQ(), `{"type":"choice","choice":"a","confidence":0.5,"probabilities":{"a":0.6}}`},
		{"choice probabilities sum to 0", choiceQ(), `{"type":"choice","choice":"a","confidence":0.5,"probabilities":{"a":0,"b":0}}`},
		{"choice probability above 1", choiceQ(), `{"type":"choice","choice":"a","confidence":0.5,"probabilities":{"a":1.2,"b":0}}`},
		{"score above the top level", scoreQ(), `{"type":"score","score":2.5,"confidence":0.5,"probabilities":{"0":0.2,"1":0.2,"2":0.6}}`},
		{"score below 0", scoreQ(), `{"type":"score","score":-1,"confidence":0.5,"probabilities":{"0":0.2,"1":0.2,"2":0.6}}`},
		{"score not finite", scoreQ(), `{"type":"score","score":1e999,"confidence":0.5,"probabilities":{"0":0.2,"1":0.2,"2":0.6}}`},
		{"score probability missing", scoreQ(), `{"type":"score","score":1,"confidence":0.5,"probabilities":{"0":0.2,"1":0.2}}`},
		{"score probabilities sum to 0", scoreQ(), `{"type":"score","score":1,"confidence":0.5,"probabilities":{"0":0,"1":0,"2":0}}`},
		{"score without confidence", scoreQ(), `{"type":"score","score":1,"probabilities":{"0":0.2,"1":0.2,"2":0.6}}`},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := checkAnswer(c.q, json.RawMessage(c.raw))
			if err == nil || err.Error() != "no valid "+c.q.Type+" answer" {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestCheckAnswers(t *testing.T) {
	qs := map[string]wireQuestion{"q0": noulQ(), "q1": noulQ()}

	got, err := checkAnswers(qs, json.RawMessage(`{"answers":{"q0":{"type":"noul","noul":0.95},"q1":{"type":"noul","noul":0.05}}}`))
	if err != nil || len(got) != 2 || *got["q0"].Noul != 0.9994 || *got["q1"].Noul != 0.0006 {
		t.Fatalf("answers = %+v (%v)", got, err)
	}

	cases := map[string]struct{ raw, want string }{
		"missing id":         {`{"answers":{"q0":{"type":"noul","noul":0.5}}}`, "decision model (claude_p): no valid noul answer for q1"},
		"unknown id":         {`{"answers":{"q0":{"type":"noul","noul":0.5},"q1":{"type":"noul","noul":0.5},"q9":{"type":"noul","noul":0.5}}}`, `decision model (claude_p): answer to unknown question "q9"`},
		"one invalid":        {`{"answers":{"q0":{"type":"noul","noul":0.5},"q1":{"type":"noul","noul":1.5}}}`, "decision model (claude_p): no valid noul answer for q1"},
		"no answers object":  {`{}`, "decision model (claude_p): the answer holds no answers object"},
		"answers not object": {`{"answers":[1]}`, "decision model (claude_p): the answer holds no answers object"},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := checkAnswers(qs, json.RawMessage(c.raw))
			if err == nil || err.Error() != c.want {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
}

func TestCutState(t *testing.T) {
	short := strings.Repeat("a", 150000)
	if got := cutState(short, maxStateRunes); got != short {
		t.Error("a state of 150000 runes must stay unchanged")
	}

	long := strings.Repeat("h", 90000) + "x" + strings.Repeat("t", 60000)
	want := strings.Repeat("h", 90000) + "\n[... 1 characters omitted ...]\n" + strings.Repeat("t", 60000)

	if got := cutState(long, maxStateRunes); got != want {
		t.Errorf("cut of 150001 runes: len %d, want %d", len(got), len(want))
	}

	wide := strings.Repeat("ä", 11)
	got := cutState(wide, 10)

	if got != strings.Repeat("ä", 6)+"\n[... 1 characters omitted ...]\n"+strings.Repeat("ä", 4) || !utf8.ValidString(got) {
		t.Errorf("multi-byte cut = %q", got)
	}
}
