package agent_test

import (
	"context"
	"testing"
	"time"

	"github.com/pompon0bot/lean-harness/internal/agent"
	"github.com/pompon0bot/lean-harness/internal/fakes"
	"github.com/pompon0bot/lean-harness/internal/llm"
)

// TestLoopProvesWholeProof exercises the happy path: planner requests a
// whole proof, executor generates it, verifier confirms.
func TestLoopProvesWholeProof(t *testing.T) {
	fv := fakes.NewFakeVerifier(func(code string) fakes.FakeVerdict {
		// prove when the script contains the magic tactic
		if contains(code, "rfl") {
			return fakes.FakeVerdict{Proved: true}
		}
		return fakes.FakeVerdict{Error: "tactic 'rfl' failed", Goals: "⊢ 2 + 2 = 5"}
	})

	fl := fakes.NewFakeLLM()
	defer fl.Close()
	// planner requests a whole proof (no code); executor (Goedel-style)
	// generates it; the fake verifier confirms once the proof is present.
	fl.Script("planner-test",
		`{"kind": "whole_proof", "reason": "attempt direct proof"}`,
	)
	fl.Script("executor-test", "by rfl")

	policy := &agent.ModelPolicy{
		Planner:   llm.New(fl.URL(), "k", "planner-test"),
		Executor:  llm.New(fl.URL(), "k", "executor-test"),
		MaxTokens: 100,
	}
	loop := agent.New(fv, policy, agent.Config{
		MaxSteps: 5, BeamWidth: 2, StepTimeoutSec: 5, TheoremTimeout: 30 * time.Second,
	})

	th := agent.Theorem{
		ID:        "test.2plus2",
		Statement: "theorem t : 2 + 2 = 4 := by",
		Header:    "import Mathlib",
	}
	out := loop.Prove(context.Background(), th)
	if !out.Proved {
		t.Fatalf("expected proved, got: %+v", out)
	}
	if out.Steps == 0 {
		t.Fatal("expected steps > 0")
	}
	t.Logf("proved in %d steps, %.2fs", out.Steps, out.Elapsed.Seconds())
	t.Logf("proof:\n%s", out.Proof)
}

// TestLoopGiveUp verifies the give_up action terminates the search.
func TestLoopGiveUp(t *testing.T) {
	fv := fakes.NewFakeVerifier(func(code string) fakes.FakeVerdict {
		return fakes.FakeVerdict{Error: "unknown tactic", Goals: "⊢ False"}
	})

	fl := fakes.NewFakeLLM()
	defer fl.Close()
	fl.Script("planner-test", `{"kind": "give_up", "reason": "intractable"}`)

	policy := &agent.ModelPolicy{
		Planner:  llm.New(fl.URL(), "k", "planner-test"),
		Executor: llm.New(fl.URL(), "k", "executor-test"),
	}
	loop := agent.New(fv, policy, agent.Config{
		MaxSteps: 3, TheoremTimeout: 10 * time.Second,
	})

	out := loop.Prove(context.Background(), agent.Theorem{ID: "t", Statement: "theorem t : False :="})
	if out.Proved {
		t.Fatal("expected not proved")
	}
	if out.Error == "" {
		t.Fatal("expected an error reason")
	}
	t.Logf("gave up: %s", out.Error)
}

// TestLoopWholeProofMultiAttempt exercises the trained self-correction flow:
// the first whole-proof attempt fails with a Lean error, the loop feeds the
// error back to the executor (Goedel correction format), and the second attempt
// closes the goal. No per-tactic actions — the executor only ever produces
// complete proofs.
func TestLoopWholeProofMultiAttempt(t *testing.T) {
	fv := fakes.NewFakeVerifier(func(code string) fakes.FakeVerdict {
		switch {
		case contains(code, "induction") && contains(code, "simp"):
			return fakes.FakeVerdict{Proved: true}
		case contains(code, "induction"):
			return fakes.FakeVerdict{Error: "simp made no progress", Goals: "⊢ P (n+1)"}
		default:
			return fakes.FakeVerdict{Error: "unknown identifier", Goals: "⊢ P n"}
		}
	})

	fl := fakes.NewFakeLLM()
	defer fl.Close()
	// planner requests attempts; executor produces complete proofs each time.
	fl.Script("planner-test",
		`{"kind": "whole_proof", "reason": "first attempt"}`,
		`{"kind": "whole_proof", "reason": "correct after error"}`,
	)
	fl.Script("executor-test", "by induction n", "by induction n <;> simp")

	policy := &agent.ModelPolicy{
		Planner:  llm.New(fl.URL(), "k", "planner-test"),
		Executor: llm.New(fl.URL(), "k", "executor-test"),
	}
	loop := agent.New(fv, policy, agent.Config{
		MaxSteps: 5, TheoremTimeout: 10 * time.Second,
	})

	out := loop.Prove(context.Background(), agent.Theorem{
		ID: "test.induct", Statement: "theorem t (n : Nat) : P n := by", Header: "import Mathlib",
	})
	if !out.Proved {
		t.Fatalf("expected proved, got %+v", out)
	}
	if fl.CallCount("planner-test") < 2 {
		t.Fatalf("expected >=2 planner calls, got %d", fl.CallCount("planner-test"))
	}
	t.Logf("multi-attempt proved in %d steps", out.Steps)
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || len(sub) == 0 || indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
