package turnresume

import (
	"cmp"
	"context"
	"crypto/sha256"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// RecordOwner vouches for one authenticated owner input. Ordinary conversations
// have historically had no logical row until a switch or clear; adopting them
// here is what makes the durable ledger reachable. Failures are coverage gaps,
// never reasons to block the owner's message.
func (c *Component) RecordOwner(ctx context.Context, machine, physicalSession, input, finalText string, params map[string]any) {
	ledger := c.ledger()
	st := c.logicalStore()
	if ledger == nil || st == nil || input == "" {
		return
	}
	conv, err := c.host.PhysicalLogicalConversation(ctx, machine, physicalSession)
	if err != nil {
		c.host.Logf("turn recovery %s: resolve logical conversation: %v", shortID(physicalSession), err)
		return
	}
	if conv == nil {
		row, known := c.host.HistorySession(ctx, machine, physicalSession)
		if !known {
			// The main chat's durable route can precede the node's fleet update for an empty start.
			main, machineRoute := c.host.MainRoute(ctx)
			if physicalSession == main && c.host.SameMachine(machine, machineRoute) {
				launcher := cmp.Or(turnParam(params, "launcher"), c.host.DefaultLauncher(ctx), "claude")
				agent := c.host.LauncherAgent(ctx, machine, launcher)
				if agent == "claude" {
					row, known = proto.Session{Assistant: true, Agent: agent, Launcher: launcher}, true
				}
			}
		}
		if !known || !c.host.IsAssistantRow(row) ||
			proto.AssistantExecutionIdentity(SessionEngineAgent(row), row.SourceKind, row.SourceInstanceID, row.Launcher) != "claude" {
			return
		}
		conv, err = c.host.AdoptOrdinary(ctx, machine, physicalSession, row)
		if err != nil {
			c.host.Logf("turn recovery %s: adopt ordinary conversation: %v", shortID(physicalSession), err)
			return
		}
		c.host.LogicalChanged()
	}
	if conv == nil || conv.Deleted {
		return
	}
	c.captureConfig(ctx, conv, params)
	if fresh, readErr := st.LogicalConversation(ctx, conv.MachineID, conv.SessionID); readErr == nil && fresh != nil {
		conv = fresh
	}
	digest := sha256.Sum256([]byte(finalText))
	if err := ledger.RecordOwnerTurnInput(ctx, conv.MachineID, conv.SessionID, input, conv.Epoch, digest[:], turnConfigFingerprint(conv)); err != nil {
		c.host.Logf("turn recovery %s: record owner input: %v", shortID(physicalSession), err)
	}
}

func turnParam(params map[string]any, key string) string {
	v, _ := params[key].(string)
	return v
}

func (c *Component) captureConfig(ctx context.Context, conv *db.LogicalConversation, params map[string]any) {
	configs := c.configStore()
	a, active := conv.Active()
	if configs == nil || !active {
		return
	}
	route := conv.Route(a.ID)
	pick := db.ConversationPick{
		Launcher: cmp.Or(turnParam(params, "launcher"), a.Launcher),
		Model:    cmp.Or(turnParam(params, "model"), a.Model),
		Effort:   cmp.Or(turnParam(params, "effort"), a.Effort),
		Runtime:  route.Runtime,
		Channel:  route.Channel,
	}
	if pick.Launcher != a.Launcher || pick.Model != a.Model || pick.Effort != a.Effort {
		if err := configs.SetConversationPick(ctx, conv.MachineID, conv.SessionID, conv.Epoch, pick); err != nil {
			c.host.Logf("turn recovery %s: save execution pick: %v", shortID(conv.SessionID), err)
			return
		}
	}
	if mode := turnParam(params, "permission_mode"); mode != "" && mode != a.PermissionMode {
		if err := configs.SetConversationSegmentModes(ctx, conv.MachineID, conv.SessionID, conv.Epoch, a.ID, nil, nil, &mode); err != nil {
			c.host.Logf("turn recovery %s: save permission mode: %v", shortID(conv.SessionID), err)
		}
	}
}
