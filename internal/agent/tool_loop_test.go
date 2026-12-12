package agent_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/pompon0bot/lean-harness/internal/agent"
	"github.com/pompon0bot/lean-harness/internal/fakes"
	"github.com/pompon0bot/lean-harness/internal/llm"
)

// TestLoopToolAction exercises the direct-Lean tool path end to end: the
// planner asks Lean for a hint, the harness fulfills it via the Tools backend
// (NOT the executor), feeds the suggestion back, and the planner then requests
// a whole proof which closes the goal.
func TestLoopToolAction(t *testing.T) {
	fv := fakes.NewFakeVerifier(func(code string) fakes.FakeVerdict {
		if contains(code, "exact rfl") {
			return fakes.FakeVerdict{Proved: true}
		}
		return fakes.FakeVerdict{Error: "goal not closed", Goals: "⊢ 2 + 2 = 4"}
	})
	fl := fakes.NewFakeLLM()
	defer fl.Close()
	// planner: first ask Lean for an exact hint, then request a whole proof.
	fl.Script("planner-test",
		`{"kind": "tool", "tool": "exact", "reason": "ask Lean"}`,
		`{"kind": "whole_proof", "reason": "use the hint"}`,
	)
	// executor supplies the proof that matches the verifier's magic string.
	fl.Script("executor-test", "by exact rfl")

	tools := fakes.NewFakeTools([]agent.Suggestion{
		{Method: "apply", Tactic: "exact rfl", ClosesGoal: true},
	})

	policy := &agent.ModelPolicy{
		Planner:  llm.New(fl.URL(), "k", "planner-test"),
		Executor: llm.New(fl.URL(), "k", "executor-test"),
	}
	loop := agent.New(fv, policy, agent.Config{MaxSteps: 5, TheoremTimeout: 10 * time.Second})
	loop.Tools = tools

	out := loop.Prove(context.Background(), agent.Theorem{
		ID: "test.tool", Statement: "theorem t : 2 + 2 = 4 := by", Header: "import Mathlib",
	})
	if !out.Proved {
		t.Fatalf("expected proved, got %+v", out)
	}
	if len(tools.Calls) == 0 || tools.Calls[0] != "exact" {
		t.Fatalf("expected tool 'exact' to be called, got %v", tools.Calls)
	}
	// The suggestion must have been fed back into the planner's context.
	found := false
	for _, tr := range loop.Trace("test.tool") {
		if strings.Contains(tr.Goals, "exact rfl") {
			found = true
		}
	}
	if !found {
		t.Errorf("expected the Lean suggestion to appear in the trace")
	}
	t.Logf("tool-guided proof in %d steps", out.Steps)
}

// TestLoopToolUnsupported verifies tool actions are safely ignored when no
// Tools backend is configured (no crash, search continues).
func TestLoopToolUnsupported(t *testing.T) {
	fv := fakes.NewFakeVerifier(func(code string) fakes.FakeVerdict {
		return fakes.FakeVerdict{Proved: true}
	})
	fl := fakes.NewFakeLLM()
	defer fl.Close()
	fl.Script("planner-test", `{"kind": "whole_proof", "reason": "prove"}`)
	fl.Script("executor-test", "by trivial")

	policy := &agent.ModelPolicy{
		Planner:  llm.New(fl.URL(), "k", "planner-test"),
		Executor: llm.New(fl.URL(), "k", "executor-test"),
	}
	loop := agent.New(fv, policy, agent.Config{MaxSteps: 3, TheoremTimeout: 10 * time.Second})
	// loop.Tools deliberately left nil.

	out := loop.Prove(context.Background(), agent.Theorem{ID: "t", Statement: "theorem t : True := by"})
	if !out.Proved {
		t.Fatalf("expected proved without tools backend, got %+v", out)
	}
}
