package difftest

import "testing"

// TestCasesWellFormed is a hermetic sanity check: every case must have a
// known verdict and non-empty code. The full input/output validation against
// a live Lean toolchain runs via cmd/difftest (needs the repl binary +
// mathlib); this test guards the corpus itself.
func TestCasesWellFormed(t *testing.T) {
	cases := Cases()
	if len(cases) == 0 {
		t.Fatal("empty corpus")
	}
	seen := map[string]bool{}
	for _, c := range cases {
		if c.Name == "" || c.Code == "" {
			t.Errorf("case %q: empty name or code", c.Name)
		}
		if seen[c.Name] {
			t.Errorf("duplicate case name %q", c.Name)
		}
		seen[c.Name] = true
		switch c.Want {
		case "proved", "lean_error", "sorry":
		default:
			t.Errorf("case %q: unknown want %q", c.Name, c.Want)
		}
	}
	// Ensure every verdict path is covered.
	covered := map[string]bool{}
	for _, c := range cases {
		covered[c.Want] = true
	}
	for _, want := range []string{"proved", "lean_error", "sorry"} {
		if !covered[want] {
			t.Errorf("corpus does not cover verdict %q", want)
		}
	}
}
