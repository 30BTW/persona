package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhooks"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

// boundaryHook is the write hook Codex lists, checked to be want: the command this node declares for the connection.
func (c *CodexConn) boundaryHook(ctx context.Context, want string, params map[string]any) (codexhooks.BoundaryHookMatch, error) {
	var raw json.RawMessage
	if err := c.Call(ctx, "hooks/list", params, &raw); err != nil {
		return codexhooks.BoundaryHookMatch{}, errors.New("Codex could not verify the main conversation write hook")
	}
	return codexhooks.VerifyListedBoundaryHook(raw, want, params["threadId"] != nil)
}

// A session-only config entry trusts the exact declaration returned by the native engine. It does not write to the
// user's config or trust other hooks.
// startedAs is the conversation p runs and what it runs it as.
func (p *Process) StartedAs() (id, cwd string, model modelswitch.Execution, origin string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.id, p.start.Cwd, p.model, p.from
}

func (c *CodexConn) TrustBoundaryHook(ctx context.Context, want, cwd string, config map[string]any) error {
	hook, err := c.boundaryHook(ctx, want, map[string]any{"cwds": []string{cwd}})
	if err != nil {
		return err
	}
	config["hooks.state"] = codexhooks.BoundaryTrustConfig(hook)
	c.mu.Lock()
	c.boundaryHookHash = hook.CurrentHash()
	c.mu.Unlock()
	return nil
}

func (c *CodexConn) AttestBoundaryHook(ctx context.Context, want, thread string) error {
	hook, err := c.boundaryHook(ctx, want, map[string]any{"threadId": thread})
	if err != nil {
		return err
	}
	c.mu.Lock()
	hash := c.boundaryHookHash
	c.mu.Unlock()
	if hash == "" {
		// An existing app-server runner can survive a node restart. Compare the same
		// native process-level declaration before relying on a resumed thread.
		startup, err := c.boundaryHook(ctx, want, map[string]any{"cwds": []string{c.p.StartedWith().Cwd}})
		if err != nil {
			return err
		}
		hash = startup.CurrentHash()
	}
	return codexhooks.AttestBoundaryHook(hook, hash)
}

type codexBoundaryApproval struct {
	turn, cwd, command string
	paths              []string

	// policy and generation are the boundary the hook decided under (currentWritePolicy): the approval stands only
	// while the node's policy is still it, at that generation.
	policy     proto.AssistantWriteBoundary
	generation int64
}

func (c *CodexConn) RememberBoundaryApproval(use, turn, cwd, command string, paths []string, policy proto.AssistantWriteBoundary, generation int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.boundaryApprovals) >= 64 || c.boundaryApprovals == nil {
		c.boundaryApprovals = make(map[string]codexBoundaryApproval)
	}
	targets := slices.Clone(paths)
	slices.Sort(targets)
	c.boundaryApprovals[use] = codexBoundaryApproval{turn, cwd, command, targets, policy, generation}
}

func (c *CodexConn) HasBoundaryApprovals() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.boundaryApprovals) > 0
}

// TakeBoundaryApproval takes what the hook approved for use, if it matches and policy and generation, the node's
// current boundary policy (currentWritePolicy), are still the ones it was approved under.
func (c *CodexConn) TakeBoundaryApproval(use, turn, cwd, command string, paths []string, policy proto.AssistantWriteBoundary, generation int64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	got, ok := c.boundaryApprovals[use]
	delete(c.boundaryApprovals, use)
	targets := slices.Clone(paths)
	slices.Sort(targets)
	return ok && got.turn == turn && got.cwd == cwd && got.command == command && slices.Equal(got.paths, targets) &&
		got.policy.Equal(policy) && got.generation == generation
}
