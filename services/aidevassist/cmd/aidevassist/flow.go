package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/flow"
)

const flowUsage = "usage: aidevassist flow plan_load|verify|ci|merge   (input: JSON from stdin)"

// runFlow runs a session command: a step of a build-task run with the rights of the session. None
// needs the daemon; ci asks it for the cause of failed jobs when it is there. Bad input is a usage
// error, so that a caller can tell it from a command that has no result. A plan with blocking
// findings, a red run, a failed CI or a merge conflict is a result, not a failure.
func runFlow(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 1 {
		switch args[0] {
		case "plan_load":
			return runPlanLoad(stdin, stdout, stderr)
		case "verify":
			return runVerify(stdin, stdout, stderr)
		case "ci":
			return runCI(stdin, stdout, stderr)
		case "merge":
			return runMerge(stdin, stdout, stderr)
		}
	}

	fmt.Fprintln(stderr, flowUsage)

	return exitUsage
}

func runPlanLoad(stdin io.Reader, stdout, stderr io.Writer) int {
	path, err := readPlanInput(stdin)
	if err != nil {
		fmt.Fprintf(stderr, "aidevassist flow plan_load: %v\n", err)

		return exitUsage
	}

	plan, err := flow.LoadPlan(path)
	if err == nil {
		err = writeFlowOutput(stdout, plan)
	}

	if err != nil {
		fmt.Fprintf(stderr, "aidevassist flow plan_load: %v\n", err)

		return exitFailure
	}

	return 0
}

func runVerify(stdin io.Reader, stdout, stderr io.Writer) int {
	var in flow.VerifyInput

	err := decodeFlowInput(stdin, &in)
	if err == nil {
		err = in.Check()
	}

	if err != nil {
		fmt.Fprintf(stderr, "aidevassist flow verify: %v\n", err)

		return exitUsage
	}

	result, err := verifyHere(in)
	if err == nil {
		err = writeFlowOutput(stdout, result)
	}

	if err != nil {
		fmt.Fprintf(stderr, "aidevassist flow verify: %v\n", err)

		return exitFailure
	}

	return 0
}

// verifyHere verifies the checkout of the working directory. A signal ends the running command; the
// tree is cleaned before the call returns.
func verifyHere(in flow.VerifyInput) (*flow.VerifyResult, error) {
	dir, err := os.Getwd()
	if err != nil {
		return nil, err
	}

	ctx, stop := interruptContext()
	defer stop()

	return flow.Verify(ctx, dir, in)
}

func runCI(stdin io.Reader, stdout, stderr io.Writer) int {
	var in flow.CIInput

	err := decodeFlowInput(stdin, &in)
	if err == nil {
		err = in.Check()
	}

	if err != nil {
		fmt.Fprintf(stderr, "aidevassist flow ci: %v\n", err)

		return exitUsage
	}

	result, err := ciHere(in)
	if err == nil {
		err = writeFlowOutput(stdout, result)
	}

	if err != nil {
		fmt.Fprintf(stderr, "aidevassist flow ci: %v\n", err)

		return exitFailure
	}

	return 0
}

// ciHere waits for the CI of a branch of the checkout of the working directory.
func ciHere(in flow.CIInput) (*flow.CIResult, error) {
	dir, err := os.Getwd()
	if err != nil {
		return nil, err
	}

	ctx, stop := interruptContext()
	defer stop()

	return flow.CI(ctx, dir, in, decideIn(dir))
}

// decideIn asks the daemon one question about the project in dir, as `aidevassist cli decide
// --project` does.
func decideIn(dir string) flow.Decide {
	return func(ctx context.Context, in api.DecideInput) (*api.DecideOutput, error) {
		scope, err := cliScope(dir)
		if err != nil {
			return nil, err
		}

		c, err := client("")
		if err != nil {
			return nil, err
		}
		defer c.Close()

		return c.Decide(ctx, api.DelegateRequest[api.DecideInput]{Scope: scope, Input: in})
	}
}

func runMerge(stdin io.Reader, stdout, stderr io.Writer) int {
	var in flow.MergeInput

	err := decodeFlowInput(stdin, &in)
	if err == nil {
		err = in.Check()
	}

	if err != nil {
		fmt.Fprintf(stderr, "aidevassist flow merge: %v\n", err)

		return exitUsage
	}

	result, err := mergeHere(in)
	if err == nil {
		err = writeFlowOutput(stdout, result)
	}

	if err != nil {
		fmt.Fprintf(stderr, "aidevassist flow merge: %v\n", err)

		return exitFailure
	}

	return 0
}

// mergeHere merges into the checkout of the working directory. A signal ends the running merge, which
// is taken back before the call returns.
func mergeHere(in flow.MergeInput) (*flow.MergeResult, error) {
	dir, err := os.Getwd()
	if err != nil {
		return nil, err
	}

	ctx, stop := interruptContext()
	defer stop()

	return flow.Merge(ctx, dir, in)
}

// interruptContext ends with the first signal that interrupts a run.
func interruptContext() (context.Context, context.CancelFunc) {
	// Without signals NotifyContext would catch all of them.
	if signals := interruptSignals(signal.Ignored); len(signals) > 0 {
		return signal.NotifyContext(context.Background(), signals...)
	}

	return context.WithCancel(context.Background())
}

// interruptSignals lists the signals that interrupt a run. One that the caller ignores, as nohup
// does with SIGHUP, stays ignored.
func interruptSignals(ignored func(os.Signal) bool) []os.Signal {
	var signals []os.Signal

	for _, sig := range []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		if !ignored(sig) {
			signals = append(signals, sig)
		}
	}

	return signals
}

func writeFlowOutput(stdout io.Writer, v any) error {
	data, err := flow.EncodeJSON(v)
	if err != nil {
		return err
	}

	_, err = stdout.Write(data)

	return err
}

// readPlanInput decodes {"plan": "<absolute path>"} strictly and returns the path.
func readPlanInput(r io.Reader) (string, error) {
	var in struct {
		Plan string `json:"plan"`
	}

	if err := decodeFlowInput(r, &in); err != nil {
		return "", err
	}

	if !filepath.IsAbs(in.Plan) {
		return "", fmt.Errorf("plan must be an absolute path, got %q", in.Plan)
	}

	return in.Plan, nil
}

// decodeFlowInput decodes one JSON object of at most 1 MiB into in and refuses unknown fields and
// data after the object.
func decodeFlowInput(r io.Reader, in any) error {
	data, err := io.ReadAll(io.LimitReader(r, maxCLIInput+1))
	if err != nil {
		return fmt.Errorf("read the input: %w", err)
	}

	if len(data) > maxCLIInput {
		return errors.New("the input is larger than 1 MiB")
	}

	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()

	if err := dec.Decode(in); err != nil {
		return fmt.Errorf("the input is not valid JSON for this command: %w", err)
	}

	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("the input holds data after the JSON object")
	}

	return nil
}
