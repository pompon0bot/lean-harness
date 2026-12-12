// Adapter: presents the in-process leanrepl backend through the exact
// *verifier.Client-compatible surface the agent loop expects
// (CheckOne returning *verifier.CommandResponse), so the harness can swap
// backends with a flag and no other code changes.
package leanrepl

import (
	"context"

	"github.com/pompon0bot/lean-harness/internal/verifier"
)

// Client adapts a Backend to the verifier.Client shape used by the agent.
type Client struct {
	backend *Backend
}

// NewClient wraps a backend in a verifier-compatible client.
func NewClient(b *Backend) *Client { return &Client{backend: b} }

// compile-time proof that Client satisfies the oracle interface.
var _ verifier.Verifier = (*Client)(nil)

// CheckOne verifies one snippet, mapping the in-process response onto
// verifier.CommandResponse so downstream code (agent loop, tracing) is
// backend-agnostic. *Client satisfies verifier.Verifier.
func (c *Client) CheckOne(ctx context.Context, id, code, infotree string, timeoutSec float64) (*verifier.CommandResponse, error) {
	res, err := c.backend.Check(ctx, id, code, infotree, timeoutSec)
	if err != nil {
		return nil, err
	}
	return &verifier.CommandResponse{
		ID:   res.ID,
		Time: res.Time,
		Response: verifier.ReplPayload{
			Env:      res.Payload.Env,
			Messages: mapMessages(res.Payload.Messages),
			Sorries:  mapSorries(res.Payload.Sorries),
		},
	}, nil
}

func mapMessages(in []Message) []verifier.Message {
	if len(in) == 0 {
		return nil
	}
	out := make([]verifier.Message, 0, len(in))
	for _, m := range in {
		out = append(out, verifier.Message{
			Severity: verifier.Severity(m.Severity),
			Pos:      verifier.Pos{Line: m.Pos.Line, Column: m.Pos.Column},
			EndPos:   verifier.Pos{Line: m.EndPos.Line, Column: m.EndPos.Column},
			Data:     m.Data,
		})
	}
	return out
}

func mapSorries(in []Sorry) []verifier.Sorry {
	if len(in) == 0 {
		return nil
	}
	out := make([]verifier.Sorry, 0, len(in))
	for _, s := range in {
		out = append(out, verifier.Sorry{
			Pos:        verifier.Pos{Line: s.Pos.Line, Column: s.Pos.Column},
			EndPos:     verifier.Pos{Line: s.EndPos.Line, Column: s.EndPos.Column},
			Goal:       s.Goal,
			ProofState: s.ProofState,
		})
	}
	return out
}
