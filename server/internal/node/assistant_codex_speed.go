package node

import (
	"context"
	"fmt"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

func (n *Node) loadCodexModels(ctx context.Context, c *nodeassistant.CodexConn) {
	call, cancel := context.WithTimeout(ctx, nodeassistant.CodexSpeedModelListTimeout)
	defer cancel()
	models, err := readCodexModels(call, c.Call)
	if err != nil {
		ownerOf(c.Process(), n).logf("assistant codex: model/list: %v", err)
		return
	}
	c.ModelsListed(models)
}

func (n *Node) assistantSpeedRow(c *nodeassistant.CodexConn, s *proto.Session) {
	var procModel string
	if c.Process() != nil {
		procModel = c.Process().RunningModel()
	}
	permissions, control, serviceTier, meta, known := c.Speed(procModel, s.Model)
	if control && s.SessionID != "" && c.Process() != nil {
		n := ownerOf(c.Process(), n)
		st, _ := n.state.Get(s.SessionID)
		if nodeassistant.CodexPermissionControlEligible(
			control, s.SessionID, c.Process().StartedWith().Guest, c.Process().Origin() == originInbox,
			st.DispatchReadonly(), st.IsSubagent(), st.Guest() != nil, st.Origin() == originInbox,
			st.AppMode(), st.IsMain(), n.policy.Snapshot().Config().WriteBoundary.IsZero(),
		) {
			if s.Capabilities == nil {
				s.Capabilities = &proto.SessionCapabilities{Read: true, Send: true, Interrupt: true, Approve: true}
			}
			permissions.Project(s, true)
		}
	}
	nodeassistant.ProjectCodexSpeedRow(s, serviceTier, meta.Tiers, meta.Levels, known)
}

func (n *Node) setCodexSpeed(ctx context.Context, c *nodeassistant.CodexConn, tier string) error {
	var procModel, sessionID string
	if c.Process() != nil {
		procModel, sessionID = c.Process().RunningModel(), c.Process().ID()
	}
	thread, model, revision, tiers := c.SpeedChoice(procModel, "")
	if model == "" && sessionID != "" {
		if owner := ownerOf(c.Process(), n); owner != nil {
			if metaModel := owner.metaOf(sessionID).model; metaModel != "" {
				thread, _, revision, tiers = c.SpeedChoice("", metaModel)
			}
		}
	}
	native, err := nodeassistant.ResolveCodexSpeedUpdate(thread, tiers, tier)
	if err != nil {
		return err
	}
	call, cancel := context.WithTimeout(ctx, nodeassistant.CodexEffortTimeout)
	defer cancel()
	if err := c.Call(call, "thread/settings/update", nodeassistant.CodexSpeedUpdateParams(thread, native), nil); err != nil {
		return fmt.Errorf("couldn't change Codex speed: %w", err)
	}
	c.SpeedChanged(tier, revision)
	ownerOf(c.Process(), n).notifyCodex()
	return nil
}
