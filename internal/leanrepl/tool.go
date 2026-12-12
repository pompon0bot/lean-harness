// Tool backend: direct Lean interactions (suggest tactics) fulfilled by the
// REPL, with no proof model involved. This is the "direct Lean interaction"
// layer dedicated prover models use: the harness runs Lean's own exact?/apply?/
// simp?/hint and returns the candidate tactics Lean proposes.
//
// Verified against the live REPL 2026-12-12: each suggest tactic emits an info
// message of the form "Try this:\n  [apply] <tactic>" (or "Try these:" for
// multiple). ParseSuggestions extracts those.
package leanrepl

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/pompon0bot/lean-harness/internal/agent"
)

// suggestTactic maps a tool name to the Lean tactic that queries it.
func suggestTactic(tool string) (string, bool) {
	switch tool {
	case "exact":
		return "exact?", true
	case "apply":
		return "apply?", true
	case "simp":
		return "simp?", true
	case "hint":
		return "hint", true
	default:
		return "", false
	}
}

// ToolBackend implements agent.Tools over a REPL pool.
type ToolBackend struct {
	pool *Pool
}

// NewToolBackend wraps a pool as a direct-Lean tool backend.
func NewToolBackend(pool *Pool) *ToolBackend { return &ToolBackend{pool: pool} }

// compile-time proof that ToolBackend satisfies the agent.Tools seam.
var _ agent.Tools = (*ToolBackend)(nil)

// RunTool builds a snippet "header + theorem-so-far + <suggest tactic>", runs
// it in a fresh REPL session, and parses Lean's suggestions out of the info
// messages. The proof-so-far is the accumulated script; the goal is appended
// as a sorry so the suggest tactic has a goal to work on.
func (b *ToolBackend) RunTool(ctx context.Context, header, proofSoFar, goal, tool string, timeoutSec float64) ([]agent.Suggestion, error) {
	tactic, ok := suggestTactic(tool)
	if !ok {
		return nil, fmt.Errorf("unknown tool %q", tool)
	}
	timeout := time.Duration(timeoutSec * float64(time.Second))
	if timeout <= 0 {
		timeout = 120 * time.Second
	}

	// Build a self-contained snippet: header, the proof accumulated so far as
	// a theorem with a sorry, then the suggest tactic. We re-state the goal as
	// the theorem being proved so Lean's suggest has something to act on.
	// proofSoFar already contains the theorem statement line(s) when present.
	// proofSoFar already includes the imports/header (the loop builds the
	// script as header + statement), so send it whole — no separate header.
	var sb strings.Builder
	sb.WriteString(strings.TrimRight(proofSoFar, "\n"))
	sb.WriteString("\n  " + tactic + "\n")

	// Tool queries are exploratory; give them their own budget and run in a
	// fresh session so a slow suggest doesn't poison a pooled REPL.
	resp, err := b.pool.Get(ctx, "", sb.String(), "full", timeout)
	if err != nil {
		return nil, fmt.Errorf("leanrepl tool %q: %w", tool, err)
	}
	return ParseSuggestions(resp), nil
}

// ParseSuggestions extracts candidate tactics from a REPL response. Lean's
// suggest tactics emit info messages "Try this:\n  [apply] <tactic>" or
// "Try these:\n  [apply] <a>\n  [apply] <b>". We pull each "[<method>] <tactic>"
// line. The `goal` argument is unused here (kept for interface symmetry /
// future filtering) — suggestions are entirely determined by the response.
func ParseSuggestions(resp *Response) []agent.Suggestion {
	var out []agent.Suggestion
	for _, m := range resp.Messages {
		if m.Severity != "info" {
			continue
		}
		data := m.Data
		if !strings.Contains(data, "Try this") && !strings.Contains(data, "Try these") {
			continue
		}
		for _, line := range strings.Split(data, "\n") {
			line = strings.TrimSpace(line)
			// Expected shape: "[apply] exact rfl" or "[exact] exact foo"
			if !strings.HasPrefix(line, "[") {
				continue
			}
			close := strings.Index(line, "]")
			if close < 0 {
				continue
			}
			method := strings.Trim(line[1:close], " ")
			tactic := strings.TrimSpace(line[close+1:])
			if tactic == "" {
				continue
			}
			// ClosesGoal reflects whether the SUGGESTED tactic is an `exact`
			// (closes the goal outright), independent of the bracket label —
			// Lean sometimes labels exact-suggestions "[apply]".
			out = append(out, agent.Suggestion{
				Method:     method,
				Tactic:     tactic,
				Raw:        m.Data,
				ClosesGoal: strings.HasPrefix(tactic, "exact "),
			})
		}
	}
	return out
}
