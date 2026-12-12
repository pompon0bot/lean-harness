package fakes

import (
	"context"

	"github.com/pompon0bot/lean-harness/internal/agent"
)

// FakeTools is an in-process agent.Tools double: it returns canned suggestions
// so the loop's tool-action path can be tested without a Lean toolchain.
type FakeTools struct {
	Suggestions []agent.Suggestion
	Err         error
	Calls       []string // tools it was asked to run
}

// NewFakeTools builds a fake tool backend returning the given suggestions.
func NewFakeTools(sugs []agent.Suggestion) *FakeTools {
	return &FakeTools{Suggestions: sugs}
}

// RunTool implements agent.Tools.
func (f *FakeTools) RunTool(ctx context.Context, header, proofSoFar, goal, tool string, timeoutSec float64) ([]agent.Suggestion, error) {
	f.Calls = append(f.Calls, tool)
	if f.Err != nil {
		return nil, f.Err
	}
	return f.Suggestions, nil
}
