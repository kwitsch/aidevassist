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
			return runFlowCommand(args[0], stdin, stdout, stderr, func(in planLoadInput) (*flow.Plan, error) { return flow.LoadPlan(in.Plan) })
		case "verify":
			return runFlowCommand(args[0], stdin, stdout, stderr, here(flow.Verify))
		case "ci":
			return runFlowCommand(args[0], stdin, stdout, stderr, here(func(ctx context.Context, dir string, in flow.CIInput) (*flow.CIResult, error) {
				return flow.CI(ctx, dir, in, decideIn(dir))
			}))
		case "merge":
			return runFlowCommand(args[0], stdin, stdout, stderr, here(flow.Merge))
		}
	}

	fmt.Fprintln(stderr, flowUsage)

	return exitUsage
}

// planLoadInput is the input of plan_load: {"plan": "<absolute path>"}.
type planLoadInput struct {
	Plan string `json:"plan"`
}

// Check reports input a caller has to correct.
func (in planLoadInput) Check() error {
	if !filepath.IsAbs(in.Plan) {
		return fmt.Errorf("plan must be an absolute path, got %q", in.Plan)
	}

	return nil
}

// runFlowCommand runs the session command name: it decodes and checks the input, calls the command
// and writes its result on one line. Input that the command refuses is a usage error; a call
// without a result and a result that cannot be written are failures.
func runFlowCommand[I interface{ Check() error }, O any](name string, stdin io.Reader, stdout, stderr io.Writer, call func(I) (O, error)) int {
	var in I

	err := decodeFlowInput(stdin, &in)
	if err == nil {
		err = in.Check()
	}

	if err != nil {
		fmt.Fprintf(stderr, "aidevassist flow %s: %v\n", name, err)

		return exitUsage
	}

	result, err := call(in)

	var data []byte
	if err == nil {
		data, err = flow.EncodeJSON(result)
	}

	if err == nil {
		_, err = stdout.Write(data)
	}

	if err != nil {
		fmt.Fprintf(stderr, "aidevassist flow %s: %v\n", name, err)

		return exitFailure
	}

	return 0
}

// here runs a command on the checkout of the working directory. A signal ends its context: the
// command stops what is running and brings the checkout back before it returns.
func here[I, O any](command func(ctx context.Context, dir string, in I) (O, error)) func(I) (O, error) {
	return func(in I) (result O, err error) {
		dir, err := os.Getwd()
		if err != nil {
			return result, err
		}

		ctx, stop := interruptContext()
		defer stop()

		return command(ctx, dir, in)
	}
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

// decodeFlowInput decodes one JSON object of at most 1 MiB into in and refuses unknown fields and
// data after the object.
func decodeFlowInput(r io.Reader, in any) error {
	data, err := readLimited(r)
	if err != nil {
		return err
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
