package api

import "encoding/json"

// RejectedCall is the body of POST /v1/debug/rejected: a tool call that the session wrapper refused
// itself, so that the daemon never saw it. Truncated says that a size marker stands for the
// arguments or the error.
type RejectedCall struct {
	Scope     Scope           `json:"scope"`
	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
	Error     string          `json:"error"`
	Truncated bool            `json:"truncated,omitempty"`
}
