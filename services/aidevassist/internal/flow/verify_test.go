package flow

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func ptr[T any](v T) *T { return &v }

func TestVerifyInputCheck(t *testing.T) {
	cases := []struct {
		name string
		edit func(in *VerifyInput)
		want string // empty: valid
	}{
		{"plan", func(*VerifyInput) {}, ""},
		{"toolchain", func(in *VerifyInput) { in.Plan, in.Toolchain = "", &Toolchain{} }, ""},
		{"both sources", func(in *VerifyInput) { in.Toolchain = &Toolchain{} }, "exactly one"},
		{"no source", func(in *VerifyInput) { in.Plan = "" }, "exactly one"},
		{"relative plan", func(in *VerifyInput) { in.Plan = "p.md" }, "plan must be an absolute path"},
		{"no branch", func(in *VerifyInput) { in.Branch = "" }, "branch"},
		{"no label", func(in *VerifyInput) { in.Label = "" }, "label"},
		{"longest label", func(in *VerifyInput) { in.Label = strings.Repeat("a", 32) }, ""},
		{"label too long", func(in *VerifyInput) { in.Label = strings.Repeat("a", 33) }, "label"},
		{"label with a slash", func(in *VerifyInput) { in.Label = "a/b" }, "label"},
		{"label with a final newline", func(in *VerifyInput) { in.Label = "a\n" }, "label"},
		{"absolute out", func(in *VerifyInput) { in.Out = "/out" }, ""},
		{"relative out", func(in *VerifyInput) { in.Out = "out" }, "out must be an absolute path"},
		{"timeout 0", func(in *VerifyInput) { in.TimeoutMs = ptr(int64(0)) }, "timeout_ms"},
		{"timeout 1", func(in *VerifyInput) { in.TimeoutMs = ptr(int64(1)) }, ""},
		{"longest timeout", func(in *VerifyInput) { in.TimeoutMs = ptr(int64(10_800_000)) }, ""},
		{"timeout too long", func(in *VerifyInput) { in.TimeoutMs = ptr(int64(10_800_001)) }, "timeout_ms"},
		{"percent -1", func(in *VerifyInput) { in.MinPercent = ptr(-1) }, "min_percent"},
		{"percent 0", func(in *VerifyInput) { in.MinPercent = ptr(0) }, ""},
		{"percent 100", func(in *VerifyInput) { in.MinPercent = ptr(100) }, ""},
		{"percent 101", func(in *VerifyInput) { in.MinPercent = ptr(101) }, "min_percent"},
		{"local report", func(in *VerifyInput) { in.CoverageReport = "a/lcov.info" }, ""},
		{"absolute report", func(in *VerifyInput) { in.CoverageReport = "/lcov.info" }, "coverage_report"},
		{"report outside", func(in *VerifyInput) { in.CoverageReport = "../lcov.info" }, "coverage_report"},
		{"empty base is no input error", func(in *VerifyInput) { in.Base = ptr("") }, ""},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := VerifyInput{Plan: "/p.md", Branch: "main", Label: "l"}
			c.edit(&in)

			err := in.Check()
			if c.want == "" && err != nil {
				t.Errorf("err = %v, want none", err)
			}

			if c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
				t.Errorf("err = %v, want one with %q", err, c.want)
			}
		})
	}
}

func TestToolchainNeedsAllKeys(t *testing.T) {
	const full = `{"setup":["a"],"test":"b","lint":null,"format":"c <files>","coverage":null}`

	var got Toolchain
	if err := json.Unmarshal([]byte(full), &got); err != nil {
		t.Fatal(err)
	}

	if want := (Toolchain{Setup: []string{"a"}, Test: ptr("b"), Format: ptr("c <files>")}); !reflect.DeepEqual(got, want) {
		t.Errorf("toolchain = %+v, want %+v", got, want)
	}

	if err := json.Unmarshal([]byte(`{"setup":null,"test":null,"lint":null,"format":null,"coverage":null}`), &got); err != nil {
		t.Errorf("null values: %v", err)
	}

	for name, c := range map[string]struct{ input, want string }{
		"missing key":  {`{"setup":[],"test":null,"lint":null,"format":null}`, `"coverage" is missing`},
		"unknown key":  {`{"setup":[],"test":null,"lint":null,"format":null,"coverage":null,"tests":null}`, `unknown key "tests"`},
		"another case": {`{"Setup":[],"test":null,"lint":null,"format":null,"coverage":null}`, `"setup" is missing`},
		"wrong type":   {`{"setup":"a","test":null,"lint":null,"format":null,"coverage":null}`, "toolchain"},
		"no object":    {`[]`, "toolchain"},
	} {
		if err := json.Unmarshal([]byte(c.input), &Toolchain{}); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want one with %q", name, err, c.want)
		}
	}
}

func TestEncodeJSONKeepsCommandsReadable(t *testing.T) {
	out, err := EncodeJSON(map[string]string{"c": "a <files> && b"})
	if err != nil || string(out) != "{\"c\":\"a <files> && b\"}\n" {
		t.Errorf("out = %q, err = %v", out, err)
	}

	if _, err := EncodeJSON(func() {}); err == nil {
		t.Error("a value JSON cannot hold must give an error")
	}
}
