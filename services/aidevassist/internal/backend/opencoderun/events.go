package opencoderun

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/child"
)

// maxLine is the longest line of the output that is read, in bytes.
const maxLine = 2 << 20

var (
	textStart  = []byte(`{"type":"text"`)
	errTooLong = errors.New("opencode's answer is too long")
)

// event is one line of `opencode run --format json`.
type event struct {
	Type string `json:"type"`
	Part struct {
		Text string  `json:"text"`
		Cost float64 `json:"cost"`
	} `json:"part"`
	Error struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

// events reads the standard output of a child while it runs. The answer is the text after the last
// start of a step. stop ends the child when the cost is over the budget; a budget of 0 sets no cap.
type events struct {
	budget float64
	stop   func()

	line []byte
	skip bool // the current line is over the limit: the rest of it is dropped

	answer  []byte
	cost    float64
	over    bool
	tooLong bool
	failure error
}

func (e *events) Write(p []byte) (int, error) {
	n := len(p)

	for len(p) > 0 {
		part, rest, ended := bytes.Cut(p, []byte{'\n'})
		e.add(part)

		if ended {
			e.end()
		}

		p = rest
	}

	return n, nil
}

func (e *events) add(part []byte) {
	if e.skip {
		return
	}

	if len(e.line)+len(part) <= maxLine {
		e.line = append(e.line, part...)

		return
	}

	e.line = append(e.line, part[:min(len(part), len(textStart))]...)
	e.tooLong = e.tooLong || bytes.HasPrefix(e.line, textStart)
	e.skip = true
}

// end reads the line that is complete now. What is no event is ignored.
func (e *events) end() {
	line, skipped := e.line, e.skip
	e.line, e.skip = e.line[:0], false

	var ev event
	if skipped || json.Unmarshal(line, &ev) != nil {
		return
	}

	switch ev.Type {
	case "step_start":
		e.answer = e.answer[:0]
	case "text":
		if len(e.answer)+len(ev.Part.Text) > child.MaxOutput {
			e.tooLong = true

			return
		}

		e.answer = append(e.answer, ev.Part.Text...)
	case "step_finish":
		e.cost += max(ev.Part.Cost, 0)

		if e.budget > 0 && e.cost > e.budget && !e.over {
			e.over = true
			e.stop()
		}
	case "error":
		if e.failure == nil {
			e.failure = errors.New("opencode: " + ev.Error.Type + child.Tail(ev.Error.Message))
		}
	}
}

// finish reads a last line without a line end and says how the call went. err is the error of
// child.Run, ctx the context of the caller.
func (e *events) finish(ctx context.Context, err error) error {
	if len(e.line) > 0 {
		e.end()
	}

	switch {
	case errors.Is(err, child.ErrSlotWait):
		return err
	case ctx.Err() != nil:
		return ctx.Err()
	case e.over:
		return errors.New("opencode: stopped at the budget of " + strconv.FormatFloat(e.budget, 'f', -1, 64) + " USD")
	case e.failure != nil:
		return e.failure
	case e.tooLong:
		return errTooLong
	case err != nil:
		return err
	case len(bytes.TrimSpace(e.answer)) == 0:
		return errors.New("opencode's answer is empty")
	}

	return nil
}
