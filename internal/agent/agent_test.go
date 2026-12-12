package agent_test

import (
	"context"
	"testing"
	"time"

	"github.com/pompon0bot/lean-harness/internal/agent"
	"github.com/pompon0bot/lean-harness/internal/fakes"
	"github.com/pompon0bot/lean-harness/internal/llm"
	"github.com/pompon0bot/lean-harness/internal/verifier"
)

// TestLoopProvesWholeProof exercises the happy path: planner chooses
// whole_proof, executor supplies it, verifier confirms.
func TestLoopProvesWholeProof(t *testing.T) {
	fv := fakes.NewFakeVerifier(func(code string) fakes.FakeVerdict {
		// prove when the script contains the magic tactic
		if contains(code, "rfl") {
			return fakes.FakeVerdict{Proved: true}
		}
		return fakes.FakeVerdict{Error: "tactic 'rfl' failed", Goals: "⊢ 2 + 2 = 5"}
	})
	defer fv.Close()

	fl := fakes.NewFakeLLM()
	defer fl.Close()
	// planner: first try whole_proof with rfl (will fail because executor
	// is scripted separately); then give the tactic.
	fl.Script("planner-test",
		`{"kind": "whole_proof", "code": "by rfl", "reason": "try direct"}`,
		`{"kind": "tactic", "code": "rfl", "reason": "step"}`,
	)
	fl.Script("executor-test", "by rfl")

	policy := &agent.ModelPolicy{
		Planner:   llm.New(fl.URL(), "k", "planner-test"),
		Executor:  llm.New(fl.URL(), "k", "executor-test"),
		MaxTokens: 100,
	}
	loop := agent.New(verifier.New(fv.URL()), policy, agent.Config{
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
	defer fv.Close()

	fl := fakes.NewFakeLLM()
	defer fl.Close()
	fl.Script("planner-test", `{"kind": "give_up", "reason": "intractable"}`)

	policy := &agent.ModelPolicy{
		Planner:  llm.New(fl.URL(), "k", "planner-test"),
		Executor: llm.New(fl.URL(), "k", "executor-test"),
	}
	loop := agent.New(verifier.New(fv.URL()), policy, agent.Config{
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

// TestLoopStepwise exercises multi-step tactic accumulation: the verifier
// reports goal states (sorries) until the final tactic closes the goal.
func TestLoopStepwise(t *testing.T) {
	fv := fakes.NewFakeVerifier(func(code string) fakes.FakeVerdict {
		switch {
		case contains(code, "induction") && !contains(code, "simp"):
			return fakes.FakeVerdict{Goals: "case zero ⊢ P 0\ncase succ ⊢ P (n+1)"}
		case contains(code, "simp"):
			return fakes.FakeVerdict{Proved: true}
		default:
			return fakes.FakeVerdict{Goals: "⊢ P n"}
		}
	})
	defer fv.Close()

	fl := fakes.NewFakeLLM()
	defer fl.Close()
	fl.Script("planner-test",
		`{"kind": "tactic", "code": "induction n", "reason": "induct"}`,
		`{"kind": "tactic", "code": "simp", "reason": "close"}`,
	)
	fl.Script("executor-test", "induction n", "simp")

	policy := &agent.ModelPolicy{
		Planner:  llm.New(fl.URL(), "k", "planner-test"),
		Executor: llm.New(fl.URL(), "k", "executor-test"),
	}
	loop := agent.New(verifier.New(fv.URL()), policy, agent.Config{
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
	t.Logf("stepwise proved in %d steps", out.Steps)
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
