package lark

import (
	"context"

	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
)

// stopProgressCard accepts the existing button payload only while the callback's
// actual message still belongs to a current, watched Feishu run. History and thread
// bindings cannot grant this ownership. Owner/chat authorization remains in extmgr.
func (s core) stopProgressCard(ctx context.Context, f FeishuFeatures, t botTarget, mid string) (kind, message string) {
	l := s.botLang(ctx)
	if err := s.botAllowed(l, f, t); err != nil {
		return "error", err.Error()
	}
	expired := i18n.T(l, "assistant-feishu_cards.card_expired")
	if mid == "" || t.MachineID == "" || t.SessionID == "" {
		return "info", expired
	}
	withRun := s.h.FindInterruptibleRun(func(r *channel.Run) bool {
		return r.Channel == channel.Feishu && botTargetOf(r) == t && r.Ext["card"] == mid
	})
	if withRun == nil {
		return "info", expired
	}
	rt, err := s.h.ResolveTarget(ctx, t)
	if err != nil || rt.IsNew || rt.Machine != t.MachineID || rt.Session.SessionID != t.SessionID {
		return "info", expired
	}
	kind, message = "info", expired
	// The host holds the progress lock through delivery. Concurrent presses act once, and a failed
	// RPC stays retryable. The node's conversation-level RPC has no atomic turn-generation precondition.
	withRun(rt.Session, func(stoppedCard string) string {
		if stoppedCard != mid {
			kind, message = s.h.InterruptConversation(ctx, rt)
			if kind == "success" {
				return mid
			}
		}
		return stoppedCard
	})
	return kind, message
}
