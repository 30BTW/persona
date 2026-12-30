package supervisionpolicy

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
)

// leaderPolicy is the policy in effect for a direction's or noted conversation. Notes and the leader/side role move
// together on a send that finds it idle. A busy send keeps both the role and notes already running, and the same
// in-flight outcome handling puts back a move the node refused. That covers ending and re-pinning a direction in either
// order. The direction owner renders and applies the notes step; the policy selection and append stay here.
func (s *Component) leaderPolicy(ctx context.Context, id, policy string, idle bool, role supervisionrole.Role, cfg Settings) (string, error) {
	if policy == "" || id == "" {
		return policy, nil
	}
	block, held, err := s.host.DirectionNotesForSend(ctx, id, idle, role)
	if err != nil {
		return "", err
	}
	if held != role {
		policy = PolicyForRole(held, cfg.SupPolicyFor(held))
	}
	if block != "" {
		policy += "\n\n" + block
	}
	return policy, nil
}
