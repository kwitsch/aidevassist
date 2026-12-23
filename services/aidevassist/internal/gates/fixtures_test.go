package gates

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

// fixtureDir lies outside the module, so the test cache does not see a change there: run these tests
// with -count=1.
const fixtureDir = "../../../../policy/fixtures"

// maxFixture bounds the text of a case, or its context with its items, in bytes.
const maxFixture = 2000

// fixture is one contract case: Text and Want for gate and judge; Context, Items and Best (the
// indexes that must come before all others) for rank.
type fixture struct {
	Name    string   `toml:"name"`
	Text    string   `toml:"text"`
	Want    string   `toml:"want"`
	Context string   `toml:"context"`
	Items   []string `toml:"items"`
	Best    []int    `toml:"best"`
}

func readFixtures(t *testing.T, name string) []fixture {
	t.Helper()

	var file struct {
		Case []fixture `toml:"case"`
	}

	meta, err := toml.DecodeFile(filepath.Join(fixtureDir, name+".toml"), &file)
	if err != nil {
		t.Fatal(err)
	}

	if unknown := meta.Undecoded(); len(unknown) > 0 {
		t.Fatalf("%s: unknown key %s", name, unknown[0])
	}

	return file.Case
}

// checkFixtures checks the cases of one entry of tool.
func checkFixtures(tool string, cases []fixture) error {
	names := map[string]bool{}
	sides := map[string]bool{}

	for _, c := range cases {
		if strings.TrimSpace(c.Name) == "" || names[c.Name] {
			return fmt.Errorf("case %q: the name is blank or used twice", c.Name)
		}

		names[c.Name] = true
		sides[c.Want] = true

		check := checkText
		if tool == toolRank {
			check = checkRanking
		}

		if err := check(c); err != nil {
			return fmt.Errorf("case %q: %w", c.Name, err)
		}
	}

	want := map[string][]string{toolGate: {"accept", "reject"}, toolJudge: {"high", "low"}, toolRank: {""}}[tool]
	if len(sides) != len(want) {
		return fmt.Errorf("the cases want %v, need exactly %q", sides, want)
	}

	for _, side := range want {
		if !sides[side] {
			return fmt.Errorf("no case wants %q", side)
		}
	}

	return nil
}

func checkText(c fixture) error {
	if c.Context != "" || c.Items != nil || c.Best != nil {
		return errors.New("context, items and best are for rank only")
	}

	if strings.TrimSpace(c.Text) == "" || len(c.Text) > maxFixture {
		return fmt.Errorf("text is blank or longer than %d bytes", maxFixture)
	}

	return nil
}

func checkRanking(c fixture) error {
	if c.Text != "" || c.Want != "" {
		return errors.New("text and want are for gate and judge only")
	}

	if strings.TrimSpace(c.Context) == "" || len(c.Context)+len(strings.Join(c.Items, "")) > maxFixture {
		return fmt.Errorf("context is blank, or longer than %d bytes with the items", maxFixture)
	}

	if len(c.Best) == 0 || len(c.Best) >= len(c.Items) {
		return errors.New("some items must be in best and some outside")
	}

	seen := map[int]bool{}

	for _, i := range c.Best {
		if i < 0 || i >= len(c.Items) || seen[i] {
			return fmt.Errorf("best index %d is outside the items or repeated", i)
		}

		seen[i] = true
	}

	return nil
}

func TestEveryEntryHasFixtures(t *testing.T) {
	var names []string

	for _, e := range All() {
		names = append(names, e.Name)

		if err := checkFixtures(e.Tool, readFixtures(t, e.Name)); err != nil {
			t.Errorf("%s: %v", e.Name, err)
		}
	}

	paths, err := filepath.Glob(filepath.Join(fixtureDir, "*"))
	if err != nil {
		t.Fatal(err)
	}

	for _, p := range paths {
		if name, ok := strings.CutSuffix(filepath.Base(p), ".toml"); !ok || !slices.Contains(names, name) {
			t.Errorf("%s belongs to no entry", filepath.Base(p))
		}
	}
}

func TestCheckFixturesRefusesBadCases(t *testing.T) {
	yes := fixture{Name: "yes", Text: "t", Want: "accept"}
	no := fixture{Name: "no", Text: "t", Want: "reject"}
	ranked := fixture{Name: "r", Context: "c", Items: []string{"a", "b"}, Best: []int{1}}

	edit := func(c fixture, change func(*fixture)) fixture {
		change(&c)

		return c
	}

	if err := errors.Join(checkFixtures(toolGate, []fixture{yes, no}), checkFixtures(toolRank, []fixture{ranked})); err != nil {
		t.Fatalf("good cases: %v", err)
	}

	cases := map[string]struct {
		tool  string
		cases []fixture
	}{
		"no case":              {toolGate, nil},
		"no rank case":         {toolRank, nil},
		"one side":             {toolGate, []fixture{yes}},
		"unknown side":         {toolGate, []fixture{yes, no, {Name: "u", Text: "t", Want: "uncertain"}}},
		"side of another tool": {toolJudge, []fixture{yes, no}},
		"repeated name":        {toolGate, []fixture{yes, edit(no, func(c *fixture) { c.Name = "yes" })}},
		"blank text":           {toolGate, []fixture{yes, edit(no, func(c *fixture) { c.Text = " " })}},
		"text too long":        {toolGate, []fixture{yes, edit(no, func(c *fixture) { c.Text = strings.Repeat("t", maxFixture+1) })}},
		"items in a gate":      {toolGate, []fixture{yes, edit(no, func(c *fixture) { c.Items = []string{"a"} })}},
		"text in a rank":       {toolRank, []fixture{edit(ranked, func(c *fixture) { c.Text = "t" })}},
		"no context":           {toolRank, []fixture{edit(ranked, func(c *fixture) { c.Context = "" })}},
		"items too long":       {toolRank, []fixture{edit(ranked, func(c *fixture) { c.Items = []string{"a", strings.Repeat("b", maxFixture)} })}},
		"no best":              {toolRank, []fixture{edit(ranked, func(c *fixture) { c.Best = nil })}},
		"only best":            {toolRank, []fixture{edit(ranked, func(c *fixture) { c.Best = []int{0, 1} })}},
		"best out of range":    {toolRank, []fixture{edit(ranked, func(c *fixture) { c.Best = []int{2} })}},
		"repeated best":        {toolRank, []fixture{edit(ranked, func(c *fixture) { c.Items, c.Best = []string{"a", "b", "c"}, []int{1, 1} })}},
	}

	for name, c := range cases {
		if checkFixtures(c.tool, c.cases) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
