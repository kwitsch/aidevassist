package api

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestKindValid(t *testing.T) {
	for _, k := range Kinds() {
		if !k.Valid() {
			t.Errorf("%q from Kinds() is not valid", k)
		}
	}

	for _, k := range []Kind{"", "bogus", "TEXT", "text "} {
		if k.Valid() {
			t.Errorf("%q is valid, want invalid", k)
		}
	}

	if len(Kinds()) != 11 {
		t.Errorf("Kinds() has %d entries, want 11 (ten kinds and auto)", len(Kinds()))
	}
}

func TestBuildReportsTheProtocol(t *testing.T) {
	b := Build()
	if b.Protocol != Protocol || b.Version != Version || b.Commit != Commit || b.Date != Date {
		t.Errorf("Build() = %+v", b)
	}
}

func TestEffectiveConfigEntry(t *testing.T) {
	c := EffectiveConfig{Entries: []ConfigEntry{{Key: "a", Source: "default"}, {Key: "b", Source: "project"}}}

	if e, ok := c.Entry("b"); !ok || e.Source != "project" {
		t.Errorf("Entry(b) = %+v, %v", e, ok)
	}

	if _, ok := c.Entry("missing"); ok {
		t.Error("Entry(missing) found something")
	}
}

func TestScopeOmitsEmptyOptionalFields(t *testing.T) {
	data, err := json.Marshal(Scope{ProjectDir: "/p"})
	if err != nil {
		t.Fatal(err)
	}

	if got := string(data); got != `{"projectDir":"/p"}` {
		t.Errorf("scope JSON = %s", got)
	}
}

func TestLensStatusAndKindWireNames(t *testing.T) {
	data, err := json.Marshal(LensResult{ID: "x", Kind: KindCallers, Status: LensPartial})
	if err != nil {
		t.Fatal(err)
	}

	if s := string(data); !strings.Contains(s, `"kind":"callers"`) || !strings.Contains(s, `"status":"partial"`) {
		t.Errorf("lens result JSON = %s", s)
	}
}
