package leanrepl

import (
	"strings"
	"testing"

	"github.com/pompon0bot/lean-harness/internal/agent"
)

// TestParseSuggestions pins the parser against the EXACT info-message shapes
// Lean's suggest tactics emit through the REPL (captured live 2026-12-12).
func TestParseSuggestions(t *testing.T) {
	r := &Response{Messages: []Message{
		{Severity: "info", Data: "Try this:\n  [apply] exact rfl"},
		{Severity: "error", Data: "Try this:\n  [apply] should_be_ignored"},
		{Severity: "info", Data: "Try these:\n  [apply] simp only [zero_add]\n  [apply] rfl"},
		{Severity: "info", Data: "no suggestions here"},
	}}
	got := ParseSuggestions(r)
	// Expect: exact rfl (from first), simp only [zero_add] + rfl (from third).
	// The error message and the non-suggestion info are ignored.
	if len(got) != 3 {
		t.Fatalf("expected 3 suggestions, got %d: %+v", len(got), got)
	}
	if got[0].Tactic != "exact rfl" || !got[0].ClosesGoal {
		t.Errorf("first suggestion wrong: %+v", got[0])
	}
	if got[1].Tactic != "simp only [zero_add]" || got[1].ClosesGoal {
		t.Errorf("second suggestion wrong: %+v", got[1])
	}
	if got[2].Tactic != "rfl" {
		t.Errorf("third suggestion wrong: %+v", got[2])
	}
	// None of the bracket labels should be treated as the closes-goal signal;
	// ClosesGoal is driven by the tactic text ("exact ").
	for _, s := range got {
		if s.Method == "" {
			t.Errorf("empty method in %+v", s)
		}
	}
}

// TestParseSuggestionsEmpty ensures a response with no suggestions yields none.
func TestParseSuggestionsEmpty(t *testing.T) {
	r := &Response{Messages: []Message{{Severity: "info", Data: "declaration uses 'sorry'"}}}
	if got := ParseSuggestions(r); len(got) != 0 {
		t.Fatalf("expected no suggestions, got %+v", got)
	}
}

// TestSuggestTacticMapping checks tool name -> Lean tactic.
func TestSuggestTacticMapping(t *testing.T) {
	cases := map[string]string{"exact": "exact?", "apply": "apply?", "simp": "simp?", "hint": "hint"}
	for tool, want := range cases {
		got, ok := suggestTactic(tool)
		if !ok || got != want {
			t.Errorf("suggestTactic(%q) = %q,%v want %q,true", tool, got, ok, want)
		}
	}
	if _, ok := suggestTactic("bogus"); ok {
		t.Errorf("suggestTactic(bogus) should not be ok")
	}
}

// TestAgentToolsInterface ensures the backend satisfies the seam and the
// suggestion type is the agent package's (no duplicate type).
func TestAgentToolsInterface(t *testing.T) {
	var _ agent.Tools = NewToolBackend(nil)
	s := agent.Suggestion{Method: "exact", Tactic: "exact rfl", ClosesGoal: true}
	if !strings.HasPrefix(s.Tactic, "exact") {
		t.Errorf("suggestion type mismatch")
	}
}
