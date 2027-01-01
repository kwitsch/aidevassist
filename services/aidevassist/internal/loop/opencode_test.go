package loop

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/egress"
)

type fakeOpencode struct {
	err   error
	calls int
	input string
	deny  []string
}

func (f *fakeOpencode) Generate(_ context.Context, _, input string, deny []string) (string, error) {
	f.calls++
	f.input, f.deny = input, deny

	return "an opencode answer", f.err
}

func opencodeFixture(t *testing.T, daemonBackend string) (*fixture, *fakeOpencode) {
	t.Helper()

	f, o := newFixture(t, answered, daemonBackend), &fakeOpencode{}
	f.l.Opencode = o

	return f, o
}

func TestLoopRunOpencode(t *testing.T) {
	f, o := opencodeFixture(t, egress.BackendOpencode)

	res, err := f.l.Run(context.Background(), f.classified(egress.BackendOpencode, []string{"docs"}, []string{"secrets"}), summarizeReq)
	if err != nil {
		t.Fatal(err)
	}

	sameOutput(t, res, api.LoopOutput{Backend: "opencode_run", Source: "daemon", Text: "an opencode answer"})

	if o.calls != 1 || o.input != claudePromptOfSummarize || !slices.Equal(o.deny, []string{"docs", "secrets"}) {
		t.Errorf("opencode = %+v", o)
	}

	f.untouched(t)
}

func TestLoopRunOpencodeRefusesANamedConfidentialFile(t *testing.T) {
	want := api.LoopOutput{Backend: "opencode_run", Source: "daemon", Route: RouteClaude, Reason: "a.go is C2 (data_classes.c2 pattern *.go)", Check: "class"}

	f, o := opencodeFixture(t, egress.BackendOpencode)

	res, err := f.l.Run(context.Background(), f.classified(egress.BackendOpencode, []string{"*.go"}, nil), summarizeReq)
	if err != nil || o.calls != 0 {
		t.Fatalf("err = %v, %d children", err, o.calls)
	}

	sameOutput(t, res, want)
	f.untouched(t)

	// As the fallback of external the egress gate refuses the file before.
	f, o = opencodeFixture(t, egress.BackendExternal)
	f.l.Fallback = egress.BackendOpencode

	res, err = f.l.Run(context.Background(), f.classified(egress.BackendExternal, []string{"*.go"}, nil), summarizeReq)
	if err != nil || res.Check != "class" || o.calls != 0 || f.claudeRan(t) {
		t.Errorf("external: %+v, %v, %d children", res, err, o.calls)
	}

	// A file that changes its class meanwhile is refused at the child too.
	if out := f.l.runChild(context.Background(), f.classified(egress.BackendExternal, []string{"*.go"}, nil), summarizeReq, egress.BackendOpencode, &api.LoopOutput{Fallback: "llm_failed"}); out.Check != "class" || out.Fallback != "llm_failed" || o.calls != 0 {
		t.Errorf("fallback: %+v, %d children", out, o.calls)
	}
}

func TestLoopRunOpencodeFailures(t *testing.T) {
	for name, c := range map[string]struct {
		err           error
		reason, check string
		logged        string
	}{
		"failed":  {errors.New("opencode: provider.x: private text"), "failed", "", "loop: opencode_run failed (failed)"},
		"timeout": {context.DeadlineExceeded, "timeout", "", "loop: opencode_run failed (timeout)"},
		"blocked": {fmt.Errorf("x: %w", &egress.Blocked{Check: "secrets", Reason: "the payload holds a secret"}), "the payload holds a secret", "secrets", "loop: opencode_run blocked (secrets)"},
	} {
		var buf bytes.Buffer

		log.SetOutput(&buf)
		t.Cleanup(func() { log.SetOutput(os.Stderr) })

		f, o := opencodeFixture(t, egress.BackendOpencode)
		o.err = c.err

		res, err := f.l.Run(context.Background(), f.eff(egress.BackendOpencode), summarizeReq)
		if err != nil {
			t.Fatal(err)
		}

		sameOutput(t, res, api.LoopOutput{Backend: "opencode_run", Source: "daemon", Route: RouteClaude, Reason: c.reason, Check: c.check})
		f.untouched(t)

		if got := buf.String(); !strings.Contains(got, c.logged) || strings.Contains(got, "private text") || strings.Contains(got, "holds a secret") {
			t.Errorf("%s: log = %q", name, got)
		}
	}
}

func TestLoopRunOpencodeIsTheFallbackOfExternal(t *testing.T) {
	f, o := opencodeFixture(t, egress.BackendExternal)
	f.l.Fallback = egress.BackendOpencode
	f.llm.set(func(m *llmMock) { m.status = http.StatusInternalServerError })

	eff := f.classified(egress.BackendExternal, []string{"docs"}, []string{"secrets"})

	res, err := f.l.Run(context.Background(), eff, summarizeReq)
	if err != nil {
		t.Fatal(err)
	}

	sameOutput(t, res, api.LoopOutput{Backend: "opencode_run", Source: "daemon", Text: "an opencode answer", Fallback: "llm_failed", Bytes: 19})

	if o.calls != 1 || !slices.Equal(o.deny, []string{"docs", "secrets"}) || f.claudeRan(t) {
		t.Errorf("opencode = %+v, claude ran: %v", o, f.claudeRan(t))
	}

	res, err = f.l.Run(context.Background(), eff, taskReq)
	if err != nil || res.Backend != "external" || res.Reason != "subagent" || o.calls != 1 {
		t.Errorf("subagent: %+v, %v, %d children", res, err, o.calls)
	}
}

func TestLoopRunSubagentOpencodeStartsNoChild(t *testing.T) {
	f, o := opencodeFixture(t, egress.BackendOpencode)

	res, err := f.l.Run(context.Background(), f.classified(egress.BackendOpencode, []string{"*.go"}, nil), taskReq)
	if err != nil || o.calls != 0 {
		t.Fatalf("err = %v, %d children", err, o.calls)
	}

	sameOutput(t, res, api.LoopOutput{Backend: "opencode_run", Source: "daemon", Route: RouteClaude, Reason: "subagent"})
}

func TestLoopRunOpencodeHasThePayloadLimit(t *testing.T) {
	f, o := opencodeFixture(t, egress.BackendOpencode)

	if _, err := f.l.Run(context.Background(), f.eff(egress.BackendOpencode), Request{Prompt: strings.Repeat("p", payloadLimit+1)}); !errors.Is(err, ErrInvalidRequest) || o.calls != 0 {
		t.Errorf("err = %v, %d children", err, o.calls)
	}
}
