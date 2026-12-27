package record

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"text/tabwriter"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/obs"
)

// maxMessages is the number of error messages a summary lists.
const maxMessages = 10

// ErrorMessage is an error text and how often it occurs.
type ErrorMessage struct {
	Message string `json:"message"`
	Count   int    `json:"count"`
}

// Summary counts records. Calls, P50Ms and P95Ms leave out the refusals of the wrapper, which
// Rejected counts.
type Summary struct {
	Calls         map[string]int `json:"calls"`
	ErrorCodes    map[string]int `json:"errorCodes"`
	Rejected      map[string]int `json:"rejected"`
	P50Ms         int64          `json:"p50Ms"`
	P95Ms         int64          `json:"p95Ms"`
	ErrorMessages []ErrorMessage `json:"errorMessages"`
	Withheld      int            `json:"withheld"`
	Truncated     int            `json:"truncated"`
	// Skipped counts the lines that are no records.
	Skipped int `json:"skipped"`
}

// Summarize reads records, one per line. Blank lines are ignored.
func Summarize(r io.Reader) (Summary, error) {
	s := Summary{Calls: map[string]int{}, ErrorCodes: map[string]int{}, Rejected: map[string]int{}, ErrorMessages: []ErrorMessage{}}

	var (
		took     []int64
		messages = map[string]int{}
		line     []byte
		last     bool
	)

	br := bufio.NewReaderSize(r, 64<<10)

	for !last {
		var (
			long bool
			err  error
		)

		line, long, err = obs.ReadLine(br, line)
		if last = errors.Is(err, io.EOF); err != nil && !last {
			return s, fmt.Errorf("read the records: %w", err)
		}

		if !long && len(bytes.TrimSpace(line)) == 0 {
			continue
		}

		var e Entry
		if long || json.Unmarshal(line, &e) != nil || e.V != formatVersion {
			s.Skipped++

			continue
		}

		if e.Rejected {
			s.Rejected[e.Tool]++
		} else {
			s.Calls[e.Tool]++
			took = append(took, e.Ms)
		}

		if e.Code != "" {
			s.ErrorCodes[e.Code]++
		}

		if e.Withheld != "" {
			s.Withheld++
		}

		if e.Truncated {
			s.Truncated++
		}

		if m := e.message(); m != "" {
			messages[m]++
		}
	}

	s.P50Ms, s.P95Ms = obs.Percentile(took, 0.5), obs.Percentile(took, 0.95)

	for m, n := range messages {
		s.ErrorMessages = append(s.ErrorMessages, ErrorMessage{Message: m, Count: n})
	}

	slices.SortFunc(s.ErrorMessages, func(a, b ErrorMessage) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Message, b.Message))
	})

	s.ErrorMessages = s.ErrorMessages[:min(len(s.ErrorMessages), maxMessages)]

	return s, nil
}

// message is the error text of a record, empty when it holds none.
func (e *Entry) message() string {
	if e.Rejected {
		var text string
		if json.Unmarshal(e.Response, &text) != nil {
			return ""
		}

		return text
	}

	var body struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}

	if e.Status < 400 || json.Unmarshal(e.Response, &body) != nil {
		return ""
	}

	return body.Error.Message
}

// WriteTable prints one row per number, name and value. The names are the JSON names, nested ones
// with a dot.
func (s Summary) WriteTable(w io.Writer) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)

	row := func(name string, value any) { fmt.Fprintf(tw, "%s\t%v\n", name, value) }

	counts := func(name string, m map[string]int) {
		for _, key := range slices.Sorted(maps.Keys(m)) {
			row(name+"."+key, m[key])
		}
	}

	counts("calls", s.Calls)
	counts("errorCodes", s.ErrorCodes)
	counts("rejected", s.Rejected)
	row("p50Ms", s.P50Ms)
	row("p95Ms", s.P95Ms)

	for i, m := range s.ErrorMessages {
		row("errorMessages."+strconv.Itoa(i+1), strconv.Itoa(m.Count)+" "+strconv.Quote(m.Message))
	}

	row("withheld", s.Withheld)
	row("truncated", s.Truncated)
	row("skipped", s.Skipped)

	return tw.Flush()
}
