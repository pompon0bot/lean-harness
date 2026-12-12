// Package verifier is the thin, swappable client for the Lean proof-checking
// oracle. The backend is kimina-lean-server today; the interface is kept
// backend-agnostic so bare repl or LeanDojo can be swapped in later.
//
// Response shape (validated against the live server 2026-12-12):
//
//	{"results": [{"id": "...", "time": 3.58, "response": {
//	    "env": 0,
//	    "messages": [{"severity": "error|warning|info", "pos": {...}, "endPos": {...}, "data": "..."}],
//	    "sorries":  [{"pos": {...}, "endPos": {...}, "goal": "⊢ ...", "proofState": 0}],
//	    "infotree": [...]
//	}}]}
//
// A result with no messages and no sorries (just {"env": N}) is a clean proof.
package verifier

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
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

// ReplPayload is the verifier's reply body for one snippet (nested under
// "response" in the results array).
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
	// Error is set by the server itself (e.g. REPL failure), distinct from
	// Lean errors which appear as messages.
	Error *string `json:"error,omitempty"`
}

// Snippet is one verification request.
type Snippet struct {
	ID   string `json:"id"`
	Code string `json:"code"`
}

// CheckRequest is the payload for /api/check.
type CheckRequest struct {
	Snippets []Snippet `json:"snippets"`
	Timeout  float64   `json:"timeout,omitempty"`
	Debug    bool      `json:"debug,omitempty"`
	Reuse    *bool     `json:"reuse,omitempty"`
	Infotree string    `json:"infotree,omitempty"` // "full" | "tactics" | "original" | ""
}

// CheckResponse is the verifier's reply.
type CheckResponse struct {
	Results []CommandResponse `json:"results"`
}

// Client talks to a kimina-compatible verifier over HTTP.
type Client struct {
	BaseURL    string
	HTTPClient *http.Client
	APIKey     string // optional; sent as X-API-Key when non-empty
}

// New builds a client with sane defaults.
func New(baseURL string) *Client {
	return &Client{
		BaseURL: strings.TrimRight(baseURL, "/"),
		HTTPClient: &http.Client{
			Timeout: 10 * time.Minute, // Mathlib imports are slow on first use
		},
	}
}

// Health pings the verifier's /health endpoint.
func (c *Client) Health(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/health", nil)
	if err != nil {
		return err
	}
	return c.do(req, nil)
}

// Check verifies snippets. When infotree is "full", each result carries the
// per-tactic infotree, which the agentic loop can use for richer state.
func (c *Client) Check(ctx context.Context, snippets []Snippet, infotree string, timeoutSec float64) (*CheckResponse, error) {
	reuse := false // each check gets a fresh REPL: deterministic, no cross-contamination
	body := CheckRequest{Snippets: snippets, Infotree: infotree, Reuse: &reuse, Timeout: timeoutSec}
	resp := &CheckResponse{}
	if err := c.post(ctx, "/api/check", body, resp); err != nil {
		return nil, err
	}
	return resp, nil
}

// CheckOne is a convenience wrapper for a single snippet.
func (c *Client) CheckOne(ctx context.Context, id, code, infotree string, timeoutSec float64) (*CommandResponse, error) {
	resp, err := c.Check(ctx, []Snippet{{ID: id, Code: code}}, infotree, timeoutSec)
	if err != nil {
		return nil, err
	}
	if len(resp.Results) == 0 {
		return nil, fmt.Errorf("verifier returned no results for %q", id)
	}
	return &resp.Results[0], nil
}

func (c *Client) post(ctx context.Context, path string, in, out any) error {
	buf, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+path, bytes.NewReader(buf))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.APIKey != "" {
		req.Header.Set("X-API-Key", c.APIKey)
	}
	return c.do(req, out)
}

func (c *Client) do(req *http.Request, out any) error {
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("verifier %s %s: %d: %s", req.Method, req.URL.Path, resp.StatusCode, truncate(string(body), 300))
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(body, out)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// HasError reports whether the result carries a server-level error or a Lean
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