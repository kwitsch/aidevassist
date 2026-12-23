package d1

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// answering serves body for every request, counts the requests and keeps the last raw request in got.
func answering(t *testing.T, body string, calls *atomic.Int32, got *[]byte) *httptest.Server {
	t.Helper()

	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)

		raw, _ := io.ReadAll(r.Body)
		if got != nil {
			*got = raw
		}

		_, _ = w.Write([]byte(body))
	}))
}

func choiceQuestion() Question {
	return Question{Type: "choice", Instructions: "which?", Options: map[string]string{"a": "first", "b": "second"}}
}

func scoreQuestion() Question {
	return Question{Type: "score", Instructions: "how much?", Levels: []string{"low", "mid", "high"}}
}

func TestAskTypesafeChoiceAndScore(t *testing.T) {
	var (
		calls atomic.Int32
		raw   []byte
	)

	srv := answering(t, `{"model":"m1","answers":{"n":{"type":"noul","noul":0.9},`+
		`"c":{"type":"choice","choice":"b","confidence":0.7,"probabilities":{"a":0.3,"b":0.7}},`+
		`"s":{"type":"score","score":1.5,"confidence":0.6,"legend":{"0":"L","1":"M","2":"H"}}}}`, &calls, &raw)
	defer srv.Close()

	c := &Client{URL: srv.URL, Timeout: time.Second, Model: "jev-preview"}

	model, answers, err := c.Ask(context.Background(), "the state", map[string]Question{
		"n": {Type: "noul", Instructions: "yes?"},
		"c": choiceQuestion(),
		"s": scoreQuestion(),
	})
	if err != nil || model != "m1" {
		t.Fatalf("model %q, err %v", model, err)
	}

	var sent struct {
		Model     string
		State     string
		Questions map[string]map[string]json.RawMessage
	}

	if err := json.Unmarshal(raw, &sent); err != nil {
		t.Fatal(err)
	}

	if sent.Model != "jev-preview" || sent.State != "the state" || len(sent.Questions) != 3 {
		t.Errorf("request = %s", raw)
	}

	if _, ok := sent.Questions["n"]["criteria"]; ok {
		t.Errorf("the noul question carries criteria: %s", raw)
	}

	if got := string(sent.Questions["c"]["criteria"]); got != `{"a":"first","b":"second"}` {
		t.Errorf("choice criteria = %s", got)
	}

	if got := string(sent.Questions["s"]["criteria"]); got != `["low","mid","high"]` {
		t.Errorf("score criteria = %s", got)
	}

	if got := string(sent.Questions["s"]["type"]) + string(sent.Questions["s"]["instructions"]); got != `"score""how much?"` {
		t.Errorf("score question = %s", got)
	}

	if a := answers["n"]; a.Noul == nil || *a.Noul != 0.9 {
		t.Errorf("noul answer = %+v", a)
	}

	if a := answers["c"]; a.Choice == nil || *a.Choice != "b" || a.Confidence == nil || *a.Confidence != 0.7 || a.Probabilities["b"] != 0.7 {
		t.Errorf("choice answer = %+v", a)
	}

	if a := answers["s"]; a.Score == nil || *a.Score != 1.5 || a.Confidence == nil || *a.Confidence != 0.6 || a.Legend["2"] != "H" {
		t.Errorf("score answer = %+v", a)
	}

	if st := c.Stats(); calls.Load() != 1 || st.Requests != 1 || st.Hits != 0 || st.Misses != 0 {
		t.Errorf("%d requests, stats %+v: want one request and no cache use", calls.Load(), st)
	}
}

func TestAskTypesafeRejectsMalformedAnswers(t *testing.T) {
	choice := map[string]Question{"q": choiceQuestion()}
	score := map[string]Question{"q": scoreQuestion()}

	cases := []struct {
		name string
		qs   map[string]Question
		body string
	}{
		{"wrong type", choice, `{"model":"m","answers":{"q":{"type":"score","score":1,"confidence":0.5}}}`},
		{"choice not an option", choice, `{"model":"m","answers":{"q":{"type":"choice","choice":"z","confidence":0.5}}}`},
		{"choice missing", choice, `{"model":"m","answers":{"q":{"type":"choice","confidence":0.5}}}`},
		{"choice without confidence", choice, `{"model":"m","answers":{"q":{"type":"choice","choice":"a"}}}`},
		{"choice confidence above 1", choice, `{"model":"m","answers":{"q":{"type":"choice","choice":"a","confidence":1.5}}}`},
		{"choice probability above 1", choice, `{"model":"m","answers":{"q":{"type":"choice","choice":"a","confidence":0.5,"probabilities":{"a":1.2}}}}`},
		{"score above the top level", score, `{"model":"m","answers":{"q":{"type":"score","score":2.5,"confidence":0.5}}}`},
		{"score below 0", score, `{"model":"m","answers":{"q":{"type":"score","score":-0.5,"confidence":0.5}}}`},
		// JSON cannot carry NaN; a number out of float64 range is the closest a body gets.
		{"score not finite", score, `{"model":"m","answers":{"q":{"type":"score","score":1e999,"confidence":0.5}}}`},
		{"score missing", score, `{"model":"m","answers":{"q":{"type":"score","confidence":0.5}}}`},
		{"score without confidence", score, `{"model":"m","answers":{"q":{"type":"score","score":1}}}`},
		{"score confidence above 1", score, `{"model":"m","answers":{"q":{"type":"score","score":1,"confidence":2}}}`},
		{"score probability above 1", score, `{"model":"m","answers":{"q":{"type":"score","score":1,"confidence":0.5,"probabilities":{"0":1.5}}}}`},
		{"missing id", score, `{"model":"m","answers":{}}`},
		{"unknown id", score, `{"model":"m","answers":{"q":{"type":"score","score":1,"confidence":0.5},"x":{"type":"score","score":1,"confidence":0.5}}}`},
		{"no model", score, `{"answers":{"q":{"type":"score","score":1,"confidence":0.5}}}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32

			srv := answering(t, tc.body, &calls, nil)
			defer srv.Close()

			c := &Client{URL: srv.URL, Timeout: time.Second}
			if _, _, err := c.Ask(context.Background(), "s", tc.qs); err == nil {
				t.Fatal("want an error")
			}
		})
	}
}

func TestAskTypesafeAcceptsPartialProbabilities(t *testing.T) {
	var calls atomic.Int32

	srv := answering(t, `{"model":"m","answers":{"c":{"type":"choice","choice":"a","confidence":0.6},`+
		`"s":{"type":"score","score":2,"confidence":0.9},`+
		`"t":{"type":"score","score":0.5,"confidence":0.4,"probabilities":{"low":0.4,"x":1}}}}`, &calls, nil)
	defer srv.Close()

	c := &Client{URL: srv.URL, Timeout: time.Second}

	_, answers, err := c.Ask(context.Background(), "s", map[string]Question{"c": choiceQuestion(), "s": scoreQuestion(), "t": scoreQuestion()})
	if err != nil {
		t.Fatalf("err = %v, want partial or differently keyed probabilities accepted", err)
	}

	if a := answers["t"]; a.Probabilities["low"] != 0.4 || a.Score == nil || *a.Score != 0.5 {
		t.Errorf("answer t = %+v: typesafe answers are not renormalized", a)
	}
}

func TestAskFillsLegendOnTypesafe(t *testing.T) {
	var calls atomic.Int32

	srv := answering(t, `{"model":"m","answers":{"q":{"type":"score","score":1,"confidence":0.5}}}`, &calls, nil)
	defer srv.Close()

	c := &Client{URL: srv.URL, Timeout: time.Second}

	_, answers, err := c.Ask(context.Background(), "s", map[string]Question{"q": scoreQuestion()})
	if err != nil {
		t.Fatal(err)
	}

	if l := answers["q"].Legend; len(l) != 3 || l["0"] != "low" || l["1"] != "mid" || l["2"] != "high" {
		t.Errorf("legend = %v, want it filled from the levels", l)
	}
}

func TestAskRejectsBadQuestionsWithoutRequest(t *testing.T) {
	cases := map[string]Question{
		"unknown type":           {Type: "rank", Instructions: "x"},
		"choice without options": {Type: "choice", Instructions: "x"},
		"score without levels":   {Type: "score", Instructions: "x"},
		"score with one level":   {Type: "score", Instructions: "x", Levels: []string{"only"}},
		"score with 11 levels":   {Type: "score", Instructions: "x", Levels: []string{"0", "1", "2", "3", "4", "5", "6", "7", "8", "9", "10"}},
	}

	for name, q := range cases {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32

			srv := answering(t, `{"model":"m","answers":{}}`, &calls, nil)
			defer srv.Close()

			c := &Client{URL: srv.URL, Timeout: time.Second}
			if _, _, err := c.Ask(context.Background(), "s", map[string]Question{"q0": q}); err == nil {
				t.Fatal("want an error")
			}

			if st := c.Stats(); calls.Load() != 0 || st.Requests != 0 || st.Failures != 0 {
				t.Errorf("%d requests, stats %+v: a bad question must fail before any request and open no cooldown", calls.Load(), st)
			}
		})
	}

	c := &Client{URL: "http://127.0.0.1:1", Timeout: time.Second}
	if _, _, err := c.Ask(context.Background(), "s", nil); err == nil {
		t.Error("Ask without questions: want an error")
	}
}

// The System One endpoint answers score with the most likely level, which ties items that differ
// clearly; the expected level keeps the order the probabilities hold.
func TestAskTypesafeScoreIsTheExpectedLevel(t *testing.T) {
	cases := []struct {
		name, answer string
		want         float64
	}{
		{"full distribution", `"score":1,"confidence":0.55,"probabilities":{"0":0.36,"1":0.55,"2":0.09}`, 0.73},
		{"rounding drift is normalized", `"score":2,"confidence":0.5,"probabilities":{"0":0,"1":0.5,"2":0.49}`, 1.4949},
		{"no probabilities", `"score":1,"confidence":0.55`, 1},
		{"a level is missing", `"score":2,"confidence":0.5,"probabilities":{"0":0.4,"2":0.5}`, 2},
		{"all zero", `"score":2,"confidence":0.5,"probabilities":{"0":0,"1":0,"2":0}`, 2},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var calls atomic.Int32

			srv := answering(t, `{"model":"m","answers":{"q":{"type":"score",`+c.answer+`}}}`, &calls, nil)
			defer srv.Close()

			cl := &Client{URL: srv.URL, Timeout: time.Second}

			_, answers, err := cl.Ask(context.Background(), "s", map[string]Question{"q": scoreQuestion()})
			if err != nil {
				t.Fatal(err)
			}

			if got := *answers["q"].Score; got != c.want {
				t.Errorf("score = %v, want %v", got, c.want)
			}
		})
	}
}
