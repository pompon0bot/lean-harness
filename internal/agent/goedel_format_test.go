package agent

import (
	"strings"
	"testing"
)

// TestGoedelInitialPromptMatchesTraining pins the initial-generation prompt to
// the EXACT format from Goedel-LM/Goedel-Prover-V2 (src/utils.py
// DeepSeekCoTHandler.prover_inference + README example), verified 2026-12-12.
func TestGoedelInitialPromptMatchesTraining(t *testing.T) {
	stmt := "theorem square_equation_solution {x y : ℝ} (h : x^2 + y^2 = 2*x - 4*y - 5) : x + y = -1 := by\n  sorry"
	got := GoedelInitialPrompt(stmt)

	// Structural pins from the training format:
	if !strings.HasPrefix(got, "Complete the following Lean 4 code:\n\n```lean4\n") {
		t.Errorf("missing training prefix, got: %.80q", got)
	}
	if !strings.Contains(got, "```\\n"+goedelProofPlanSuffix) && !strings.Contains(got, "```\n"+goedelProofPlanSuffix) {
		t.Errorf("missing proof-plan suffix after fence")
	}
	if !strings.Contains(got, stmt) {
		t.Errorf("statement not embedded verbatim (must keep ':= by sorry')")
	}
	for _, want := range []string{
		"provide a detailed proof plan outlining the main proof steps and strategies",
		"key ideas, intermediate lemmas, and proof structures",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("training suffix missing %q", want)
		}
	}
}

// TestGoedelCorrectionPromptMatchesTraining pins the self-correction feedback
// turn to the exact trained wording (generate_correction_prompt).
func TestGoedelCorrectionPromptMatchesTraining(t *testing.T) {
	got := GoedelCorrectionPrompt(2, "unknown identifier 'foo'")
	for _, want := range []string{
		"The proof (Round 2) is not correct.",
		"Following is the compilation error message, where we use <error></error> to signal the position of the error.",
		"unknown identifier 'foo'",
		"provide a detailed analysis of the error message.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("correction prompt missing %q\ngot: %q", want, got)
		}
	}
}

// TestExtractGoedelProof matches Goedel's extrac_code: last ```lean4 fence wins.
func TestExtractGoedelProof(t *testing.T) {
	out := "Here is a plan.\n\n```lean4\ntheorem foo : True := by\n  trivial\n```\nDone."
	got := ExtractGoedelProof(out)
	if !strings.Contains(got, "trivial") || strings.Contains(got, "plan") {
		t.Errorf("extraction wrong: %q", got)
	}
	// No fence -> returned unchanged (bare tactic line case).
	if ExtractGoedelProof("  simp") != "  simp" {
		t.Errorf("bare tactic should pass through")
	}
}
