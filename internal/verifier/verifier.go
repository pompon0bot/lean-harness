// Package verifier defines the Lean proof-checking oracle's data types and
// the Verifier interface the agent loop codes against. The concrete
// implementation is internal/leanrepl (in-process REPL backend).
//
// Response shape (the leanprover-community/repl protocol, validated against
// the reference server 2026-12-12):
//
//	{"env": 0,
//	 "messages": [{"severity": "error|warning|info", "pos": {...}, "endPos": {...}, "data": "..."}],
//	 "sorries":  [{"pos": {...}, "endPos": {...}, "goal": "⊢ ...", "proofState": 0}],
//	 "infotree": [...]}
//
// A result with no messages and no sorries (just {"env": N}) is a clean proof.
package verifier

import (
	"context"
	"fmt"
	"strings"
)

// Severity of a message emitted by Lean for a snippet.
type Severity string

const (
	SeverityError   Severity = "error"
	SeverityWarning Severity = "warning"
	SeverityInfo    Severity = "info"
)

// Pos is a position within a snippet.
type Pos struct {
	Line   uint32 `json:"line"`
	Column uint32 `json:"column"`
}

// Message is one diagnostic emitted by Lean.
type Message struct {
	Severity Severity `json:"severity"`
	Pos      Pos      `json:"pos"`
	EndPos   Pos      `json:"endPos"`
	Data     string   `json:"data"`
}

// Sorry is an unresolved goal left by `sorry`.
type Sorry struct {
	Pos        Pos    `json:"pos"`
	EndPos     Pos    `json:"endPos"`
	Goal       string `json:"goal"`
	ProofState int    `json:"proofState"`
}

// ReplPayload is the verifier's reply body for one snippet.
type ReplPayload struct {
	Env      int       `json:"env"`
	Messages []Message `json:"messages,omitempty"`
	Sorries  []Sorry   `json:"sorries,omitempty"`
}

// CommandResponse is one result entry.
type CommandResponse struct {
	ID       string      `json:"id"`
	Time     float64     `json:"time"`
	Response ReplPayload `json:"response"`
	// Error is set on backend-level failure (e.g. REPL crash), distinct from
	// Lean errors which appear as messages.
	Error *string `json:"error,omitempty"`
}

// Snippet is one verification request.
type Snippet struct {
	ID   string `json:"id"`
	Code string `json:"code"`
}

// Verifier is the oracle interface the agent loop codes against.
type Verifier interface {
	CheckOne(ctx context.Context, id, code, infotree string, timeoutSec float64) (*CommandResponse, error)
}

// HasError reports whether the result carries a backend-level error or a Lean
// error message.
func (r *CommandResponse) HasError() bool {
	if r.Error != nil {
		return true
	}
	for _, m := range r.Response.Messages {
		if m.Severity == SeverityError {
			return true
		}
	}
	return false
}

// HasSorry reports whether the proof left unresolved goals.
func (r *CommandResponse) HasSorry() bool { return len(r.Response.Sorries) > 0 }

// IsProved reports a clean success: no errors, no sorries.
func (r *CommandResponse) IsProved() bool { return !r.HasError() && !r.HasSorry() }

// Goals joins the open goals into one string for feedback to the model.
func (r *CommandResponse) Goals() string {
	var parts []string
	for _, s := range r.Response.Sorries {
		parts = append(parts, s.Goal)
	}
	return strings.Join(parts, "\n")
}

// ErrorText joins all error messages into one string for feedback to the model.
func (r *CommandResponse) ErrorText() string {
	var parts []string
	if r.Error != nil {
		parts = append(parts, *r.Error)
	}
	for _, m := range r.Response.Messages {
		if m.Severity == SeverityError {
			parts = append(parts, fmt.Sprintf("%d:%d %s", m.Pos.Line, m.Pos.Column, m.Data))
		}
	}
	return strings.Join(parts, "\n")
}
