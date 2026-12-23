package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/flow"
)

const flowUsage = "usage: aidevassist flow plan_load   (input: JSON from stdin)"

// runFlow runs a session command: a step of a build-task run with the rights of the session and
// without the daemon. Bad input is a usage error, so that a caller can tell it from a file that
// cannot be read. A plan with blocking findings is a result, not a failure.
func runFlow(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) != 1 || args[0] != "plan_load" {
		fmt.Fprintln(stderr, flowUsage)

		return exitUsage
	}

	path, err := readPlanInput(stdin)
	if err != nil {
		fmt.Fprintf(stderr, "aidevassist flow plan_load: %v\n", err)

		return exitUsage
	}

	plan, err := flow.LoadPlan(path)
	if err == nil {
		enc := json.NewEncoder(stdout)
		enc.SetEscapeHTML(false) // the reader is often a model: <files> and && stay as in the plan
		err = enc.Encode(plan)
	}

	if err != nil {
		fmt.Fprintf(stderr, "aidevassist flow plan_load: %v\n", err)

		return exitFailure
	}

	return 0
}

// readPlanInput decodes {"plan": "<absolute path>"} strictly and returns the path.
func readPlanInput(r io.Reader) (string, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxCLIInput+1))
	if err != nil {
		return "", fmt.Errorf("read the input: %w", err)
	}

	if len(data) > maxCLIInput {
		return "", errors.New("the input is larger than 1 MiB")
	}

	var in struct {
		Plan string `json:"plan"`
	}

	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()

	if err := dec.Decode(&in); err != nil {
		return "", fmt.Errorf("the input is not valid JSON for this command: %w", err)
	}

	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return "", errors.New("the input holds data after the JSON object")
	}

	if !filepath.IsAbs(in.Plan) {
		return "", fmt.Errorf("plan must be an absolute path, got %q", in.Plan)
	}

	return in.Plan, nil
}
