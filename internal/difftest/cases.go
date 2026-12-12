// Package difftest holds the differential test corpus: known input/output
// pairs for the verifier backends. Each case is a Lean snippet plus the
// verdict both backends must produce. These are the regression tests for
// the leanrepl rewrite — run `go test ./internal/difftest/` with a live
// Lean toolchain to re-validate.
package difftest

// Case is one input/output pair.
type Case struct {
	Name string
	Code string
	// Want is the expected verdict: "proved", "lean_error", or "sorry".
	Want string
}

// Cases returns the built-in corpus exercising every verdict path.
// Expected verdicts were established 2026-12-12 by differential agreement
// between the Go leanrepl backend and a reference Lean server (11/11 agree).
func Cases() []Case {
	return []Case{
		{"proved_decide", "example : 2 + 2 = 4 := by decide", "proved"},
		{"proved_simp", "example : 0 + n = n := by simp", "proved"},
		{"lean_error_decide", "example : 2 + 2 = 5 := by decide", "lean_error"},
		{"lean_error_typo", "example : 2 + 2 = 4 := by bogusTacticHere", "lean_error"},
		{"sorry_goal", "example : 2 + 2 = 5 := by sorry", "sorry"},
		{"multi_sorry", "example : True ∧ True := by\n  constructor\n  · sorry\n  · sorry", "sorry"},
		{"no_import_pure", "example : 1 + 1 = 2 := by rfl", "proved"},
		{"theorem_form", "theorem diff_test (n : ℕ) : n + 0 = n := by simp", "lean_error"},
	}
}
