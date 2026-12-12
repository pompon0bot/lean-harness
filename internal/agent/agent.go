// Package agent implements the tier-3 agentic proof-search loop.
//
// Design: ONE loop, rich action space. The planner (Qwen) observes the
// theorem and the current proof state, then selects an action; the executor
// (Goedel) materializes the action as Lean code; the verifier (kimina/repl)
// is the only oracle. Whole-proof generation (tier 1) and best-first
// exploration (tier 2) are not separate modes — they are actions/policies
// available within this single loop. We assume a sufficiently capable planner
// will emulate the simpler tiers for easy theorems on its own.
package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/pompon0bot/lean-harness/internal/llm"
	"github.com/pompon0bot/lean-harness/internal/verifier"
)

// Action is what the planner asks the executor to do next.
type Action struct {
	// Kind: "whole_proof" | "tactic" | "give_up"
	Kind string `json:"kind"`
	// Code is the Lean for whole_proof, or the tactic for tactic.
	Code string `json:"code,omitempty"`
	// Reason is the planner's rationale (logged, fed back as context).
	Reason string `json:"reason,omitempty"`
}

// State is one node in the proof search: the theorem plus the proof script
// accumulated so far, and the verifier's latest view of it.
type State struct {
	ID         int
	Script     []string // Lean lines forming the proof so far
	LastResult *verifier.CommandResponse
	Goals      string // current goal state (from infotree or sorry)
	Depth      int
	Score      float64 // planner-assigned promise estimate, higher = better
}

// Theorem is one problem from the benchmark.
type Theorem struct {
	ID         string
	Statement  string // e.g. "theorem add_comm ..." with the full signature
	Header     string // imports the proof needs (e.g. "import Mathlib")
	SourcePath string
}

// Policy is the seam: everything model-specific or strategy-specific hangs
// off this interface, so planners/executors/scorers can be swapped freely.
type Policy interface {
	// Plan asks the planner to choose the next action given the state.
	Plan(ctx context.Context, th Theorem, st *State, history []string) (Action, error)
	// Execute asks the executor to materialize the action as Lean. For
	// whole_proof this generates the full proof; for tactic, the next tactic.
	Execute(ctx context.Context, th Theorem, st *State, action Action) (string, error)
	// Score optionally ranks candidate successor states (tier-2 policy).
	// Return ok=false to skip scoring (pure planner-driven search).
	Score(ctx context.Context, th Theorem, candidates []*State) ([]float64, bool, error)
}

// Verifier is the oracle interface (satisfied by *verifier.Client).
type Verifier interface {
	CheckOne(ctx context.Context, id, code, infotree string, timeoutSec float64) (*verifier.CommandResponse, error)
}

// Config controls the search budget and behavior.
type Config struct {
	MaxSteps       int           // max actions per theorem
	BeamWidth      int           // states kept alive (tier-2 policy)
	StepTimeoutSec float64       // per-verifier-call timeout
	TheoremTimeout time.Duration // hard wall-clock cap per theorem
}

// DefaultConfig is a reasonable starting budget.
func DefaultConfig() Config {
	return Config{
		MaxSteps:       24,
		BeamWidth:      4,
		StepTimeoutSec: 120,
		TheoremTimeout: 30 * time.Minute,
	}
}

// Outcome is the result of searching one theorem.
type Outcome struct {
	TheoremID string
	Proved    bool
	Steps     int
	Elapsed   time.Duration
	Proof     string // final proof script when proved
	Error     string // failure reason when not proved
	Attempts  []string
}

// Loop is the agentic search engine.
type Loop struct {
	Verifier Verifier
	Policy   Policy
	Config   Config

	mu     sync.Mutex
	traces map[string][]TraceEntry // theorem ID -> audit trail
}

// TraceEntry is one auditable step of the search.
type TraceEntry struct {
	Step    int
	Action  Action
	Lean    string
	Verdict string // "proved" | "error" | "goals" | "timeout"
	Goals   string
	At      time.Time
}

// New builds a loop.
func New(v Verifier, p Policy, cfg Config) *Loop {
	return &Loop{Verifier: v, Policy: p, Config: cfg, traces: map[string][]TraceEntry{}}
}

// Prove runs the agentic loop on one theorem until proved, out of budget,
// or the planner gives up.
func (l *Loop) Prove(ctx context.Context, th Theorem) Outcome {
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, l.Config.TheoremTimeout)
	defer cancel()

	// The root state's script starts with the theorem statement itself, so
	// the code sent to the verifier is "import ...\ntheorem ... :=\n<proof>".
	root := &State{ID: 1, Script: []string{th.Statement}, Goals: th.Statement}
	live := []*State{root}
	outcome := Outcome{TheoremID: th.ID}
	var history []string

	// MaxSteps <= 0 means "unlimited steps"; the wall-clock timeout and the
	// planner's give_up action are the real bounds.
	limit := l.Config.MaxSteps
	if limit <= 0 {
		limit = 1 << 30
	}
	for step := 1; step <= limit; step++ {
		if ctx.Err() != nil {
			outcome.Error = "budget exhausted (wall-clock)"
			break
		}
		if len(live) == 0 {
			outcome.Error = "no live states"
			break
		}

		// 1. Planner selects actions for each live state (or we expand the
		//    best state first — planner-driven, with beam as safety).
		var successors []*State
		for _, st := range live {
			action, err := l.Policy.Plan(ctx, th, st, history)
			if err != nil {
				l.trace(th.ID, TraceEntry{Step: step, Verdict: "plan_error: " + err.Error(), At: time.Now()})
				continue
			}
			if action.Kind == "give_up" {
				l.trace(th.ID, TraceEntry{Step: step, Action: action, Verdict: "give_up", At: time.Now()})
				continue
			}

			// 2. Executor materializes the action as Lean.
			lean, err := l.Policy.Execute(ctx, th, st, action)
			if err != nil {
				l.trace(th.ID, TraceEntry{Step: step, Action: action, Verdict: "exec_error: " + err.Error(), At: time.Now()})
				continue
			}

			// 3. Build candidate script and verify (the only oracle).
			script := append(append([]string{}, th.Header), st.Script...)
			script = append(script, lean)
			code := strings.Join(script, "\n")

			resp, err := l.Verifier.CheckOne(ctx, fmt.Sprintf("%s-s%d", th.ID, step), code, "full", l.Config.StepTimeoutSec)
			if err != nil {
				l.trace(th.ID, TraceEntry{Step: step, Action: action, Lean: lean, Verdict: "verify_error: " + err.Error(), At: time.Now()})
				continue
			}

			entry := TraceEntry{Step: step, Action: action, Lean: lean, At: time.Now()}
			switch {
			case resp.IsProved():
				entry.Verdict = "proved"
				l.trace(th.ID, entry)
				outcome.Proved = true
				outcome.Steps = step
				outcome.Elapsed = time.Since(start)
				outcome.Proof = code
				return outcome
			case resp.HasError():
				entry.Verdict = "error"
				entry.Goals = resp.ErrorText()
				l.trace(th.ID, entry)
				history = append(history, fmt.Sprintf("step %d failed: %s", step, resp.ErrorText()))
			default:
				entry.Verdict = "goals"
				entry.Goals = resp.Goals()
				l.trace(th.ID, entry)
				successors = append(successors, &State{
					ID:         len(successors) + 1,
					Script:     script,
					LastResult: resp,
					Goals:      resp.Goals(),
					Depth:      st.Depth + 1,
				})
			}
		}

		if len(successors) == 0 {
			outcome.Error = "no successor states"
			break
		}

		// 4. Tier-2 policy: score and keep the beam (optional; planner can
		//    also drive purely by expanding in order).
		if scored, ok, err := l.Policy.Score(ctx, th, successors); err == nil && ok {
			for i, s := range successors {
				if i < len(scored) {
					s.Score = scored[i]
				}
			}
			sort.Slice(successors, func(i, j int) bool { return successors[i].Score > successors[j].Score })
		}
		// BeamWidth <= 0 means "no beam limit" (keep all successors).
		if l.Config.BeamWidth > 0 && len(successors) > l.Config.BeamWidth {
			successors = successors[:l.Config.BeamWidth]
		}
		live = successors
		outcome.Steps = step
	}

	if outcome.Elapsed == 0 {
		outcome.Elapsed = time.Since(start)
	}
	if outcome.Error == "" {
		outcome.Error = "max steps reached"
	}
	return outcome
}

func (l *Loop) trace(theoremID string, e TraceEntry) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.traces[theoremID] = append(l.traces[theoremID], e)
}

// Trace returns the audit trail for a theorem.
func (l *Loop) Trace(theoremID string) []TraceEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]TraceEntry{}, l.traces[theoremID]...)
}

// --- Concrete Policy: two-model planner/executor -------------------------

// ModelPolicy wires the Policy interface to a planner LLM (Qwen) and an
// executor LLM (Goedel). The planner emits structured JSON actions; the
// executor turns them into Lean.
type ModelPolicy struct {
	Planner   *llm.Client
	Executor  *llm.Client
	MaxTokens int
}

const plannerSystemPrompt = `You are a Lean 4 theorem-proving planner. You are given a theorem and the current proof state. Choose the next action by responding with ONLY a JSON object:
{"kind": "whole_proof"|"tactic"|"give_up", "code": "<lean code>", "reason": "<why>"}
- "whole_proof": code is a complete proof term/tactic block that should close the goal (best for simple goals).
- "tactic": code is the next single tactic to apply (best when the goal needs step-by-step construction).
- "give_up": no code; use when the goal is intractable within budget.
The proof state shows the current goals. Build on them. Respond with JSON only.`

const executorSystemPrompt = `You are a Lean 4 proof executor. Given a theorem, the proof so far, and the planner's chosen action, produce the Lean 4 code for the action. For "whole_proof" produce a complete tactic proof; for "tactic" produce exactly one tactic line. Output ONLY the Lean code, no markdown, no explanation.`

// Plan asks the planner for the next action.
func (p *ModelPolicy) Plan(ctx context.Context, th Theorem, st *State, history []string) (Action, error) {
	var sb strings.Builder
	sb.WriteString("Theorem:\n")
	sb.WriteString(th.Statement)
	sb.WriteString("\n\nCurrent proof state:\n")
	if st.Goals != "" {
		sb.WriteString(st.Goals)
	} else {
		sb.WriteString("(initial goal)")
	}
	sb.WriteString("\n\nProof so far:\n")
	if len(st.Script) == 0 {
		sb.WriteString("(empty)")
	} else {
		sb.WriteString(strings.Join(st.Script, "\n"))
	}
	if len(history) > 0 {
		sb.WriteString("\n\nRecent failures:\n")
		for _, h := range history {
			sb.WriteString("- ")
			sb.WriteString(h)
			sb.WriteString("\n")
		}
	}
	msgs := []llm.Message{
		{Role: "system", Content: plannerSystemPrompt},
		{Role: "user", Content: sb.String()},
	}
	raw, err := p.Planner.Complete(ctx, msgs, 0.2, p.MaxTokens)
	if err != nil {
		return Action{}, err
	}
	return parseAction(raw)
}

// Execute materializes the action as Lean. For "whole_proof" the planner's
// code IS the proposed proof, so we use it directly (no second round-trip).
// For "tactic" the executor (Goedel) produces the concrete tactic line.
func (p *ModelPolicy) Execute(ctx context.Context, th Theorem, st *State, action Action) (string, error) {
	if action.Kind == "whole_proof" && strings.TrimSpace(action.Code) != "" {
		return action.Code, nil
	}
	var sb strings.Builder
	sb.WriteString("Theorem:\n")
	sb.WriteString(th.Statement)
	sb.WriteString("\n\nProof so far:\n")
	if len(st.Script) == 0 {
		sb.WriteString("(empty)")
	} else {
		sb.WriteString(strings.Join(st.Script, "\n"))
	}
	sb.WriteString(fmt.Sprintf("\n\nPlanner action (%s): %s\n", action.Kind, action.Code))
	if action.Reason != "" {
		sb.WriteString("Planner reason: " + action.Reason + "\n")
	}
	msgs := []llm.Message{
		{Role: "system", Content: executorSystemPrompt},
		{Role: "user", Content: sb.String()},
	}
	return p.Executor.Complete(ctx, msgs, 0.2, p.MaxTokens)
}

// Score is a no-op: search is planner-driven; beam is just a cap. A
// rollout-scorer can be plugged in later without touching the loop.
func (p *ModelPolicy) Score(ctx context.Context, th Theorem, candidates []*State) ([]float64, bool, error) {
	return nil, false, nil
}

// parseAction extracts the JSON action from the planner's reply, tolerating
// markdown fences and surrounding prose.
func parseAction(raw string) (Action, error) {
	s := strings.TrimSpace(raw)
	// strip ```json fences if present
	if i := strings.Index(s, "```"); i >= 0 {
		j := strings.Index(s[i+3:], "```")
		if j >= 0 {
			s = strings.TrimSpace(s[i+3 : i+3+j])
			s = strings.TrimPrefix(s, "json")
			s = strings.TrimSpace(s)
		}
	}
	// find the first { ... } block
	start := strings.Index(s, "{")
	end := strings.LastIndex(s, "}")
	if start < 0 || end <= start {
		return Action{}, fmt.Errorf("planner returned no JSON object: %q", truncate(raw, 200))
	}
	var a Action
	if err := json.Unmarshal([]byte(s[start:end+1]), &a); err != nil {
		return Action{}, fmt.Errorf("planner JSON invalid: %w (%q)", err, truncate(s[start:end+1], 200))
	}
	switch a.Kind {
	case "whole_proof", "tactic", "give_up":
	default:
		return Action{}, fmt.Errorf("unknown action kind %q", a.Kind)
	}
	if a.Kind != "give_up" && strings.TrimSpace(a.Code) == "" {
		return Action{}, fmt.Errorf("action %q has empty code", a.Kind)
	}
	return a, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
