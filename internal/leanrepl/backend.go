// Backend adapter: exposes the in-process leanrepl Pool through the harness's
// verifier.Client-shaped interface (CheckOne), so the agent loop can use
// either backend interchangeably.
package leanrepl

import (
	"context"
	"time"
)

// Backend wraps a Pool and presents the CheckOne(id, code, infotree, timeout)
// shape used by the harness's verifier clients, so it can be dropped in where
// a *verifier.Client is expected (via the agent.Verifier interface).
type Backend struct {
	pool *Pool
}

// NewBackend creates a backend over a pool.
func NewBackend(pool *Pool) *Backend { return &Backend{pool: pool} }

// Check runs code through the pool. The id is accepted for interface parity
// but unused (no per-snippet tracking in-process).
func (b *Backend) Check(ctx context.Context, id, code, infotree string, timeoutSec float64) (*Result, error) {
	timeout := time.Duration(timeoutSec * float64(time.Second))
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	// The header for pool reuse is derived from the code's import lines
	// (the reference server splits header/body; we keep it simple: group by the import block).
	header := extractHeader(code)
	body := stripHeader(code)

	resp, err := b.pool.Get(ctx, header, body, infotree, timeout)
	if err != nil {
		return nil, err
	}
	return &Result{
		ID:      id,
		Time:    0, // in-process: no meaningful per-call wall time from the pool
		Payload: *resp,
	}, nil
}

// Result mirrors verifier.CommandResponse's shape for the agent loop.
type Result struct {
	ID      string
	Time    float64
	Payload Response
}

// IsProved / HasError / HasSorry / Goals / ErrorText delegate to Payload.
func (r *Result) IsProved() bool    { return r.Payload.IsProved() }
func (r *Result) HasError() bool    { return r.Payload.HasError() }
func (r *Result) HasSorry() bool    { return r.Payload.HasSorry() }
func (r *Result) Goals() string     { return r.Payload.Goals() }
func (r *Result) ErrorText() string { return r.Payload.ErrorText() }

// extractHeader returns the leading import block of a Lean snippet (or "").
func extractHeader(code string) string {
	var imports []string
	for _, line := range splitLines(code) {
		trimmed := trimSpace(line)
		if len(trimmed) >= 7 && trimmed[:7] == "import " {
			imports = append(imports, trimmed)
			continue
		}
		if trimmed == "" {
			continue
		}
		break // first non-import, non-blank line ends the header
	}
	joined := ""
	for i, imp := range imports {
		if i > 0 {
			joined += "\n"
		}
		joined += imp
	}
	return joined
}

// stripHeader removes the import block, leaving the theorem/body.
func stripHeader(code string) string {
	var rest []string
	inHeader := true
	for _, line := range splitLines(code) {
		trimmed := trimSpace(line)
		if inHeader {
			if len(trimmed) >= 7 && trimmed[:7] == "import " {
				continue
			}
			if trimmed == "" {
				continue
			}
			inHeader = false
		}
		rest = append(rest, line)
	}
	out := ""
	for i, l := range rest {
		if i > 0 {
			out += "\n"
		}
		out += l
	}
	return out
}

func splitLines(s string) []string {
	var lines []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			lines = append(lines, s[start:i])
			start = i + 1
		}
	}
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}

func trimSpace(s string) string {
	start, end := 0, len(s)
	for start < end && (s[start] == ' ' || s[start] == '\t' || s[start] == '\r') {
		start++
	}
	for end > start && (s[end-1] == ' ' || s[end-1] == '\t' || s[end-1] == '\r') {
		end--
	}
	return s[start:end]
}
