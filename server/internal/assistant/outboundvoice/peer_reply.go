package outboundvoice

import (
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
)

// SourceChatReplyMarker replaces the private message reference only for a
// second lookup at a chat confirmed by the original in-process source.
const SourceChatReplyMarker = "source-chat-reply"

// NativeChatTarget checks that at least one option resolved the target and
// none of the source's resolved options point to a different conversation.
func NativeChatTarget(opts []assistantwire.InboxOutboundOption, target string) bool {
	found := false
	for _, opt := range opts {
		if opt.Disabled && opt.ResolvedTarget == "" {
			continue
		}
		found = true
		if opt.DispatchTarget != "" && opt.DispatchTarget != target {
			return false
		}
		if opt.ResolvedTarget != "" && opt.ResolvedTarget != target {
			return false
		}
	}
	return found
}

// IsReplySource distinguishes a source's own lookup from peer-supplied aliases.
// Account-specific and thread routes retain the standard cross-channel guard.
func IsReplySource(p assistantwire.InboxOutboundPrepareParams, id string, proxy bool, opts []assistantwire.InboxOutboundOption) bool {
	return !proxy && id == p.Channel && !p.ReplyInThread && p.SourceAccount == "" &&
		p.ReplyTo != "" && p.ReplyTo != SourceChatReplyMarker && NativeChatTarget(opts, p.Target)
}

// BindPeerReply records source proof only on an exact, enabled personal route.
// A connector cannot assert this evidence through its wire response.
func BindPeerReply(opts []assistantwire.InboxOutboundOption, probe, original connectorwire.OutboundPrepare) {
	for i := range opts {
		o := &opts[i]
		if o.Disabled {
			continue
		}
		if probe.ReplyInThread && o.DispatchTarget == probe.Target {
			o.Disabled = true
			o.UnavailableReason = "cannot reply inside the original thread across channels"
			o.Hint = ""
			continue
		}
		// A peer may already have found the same chat in the first round.
		if probe.ReplyTo != SourceChatReplyMarker || original.ReplyInThread || original.SourceAccount != "" ||
			probe.Target == "" || probe.Target == original.Target || o.ResolvedTarget != probe.Target ||
			(o.DispatchTarget != original.Target && o.DispatchTarget != probe.Target) {
			continue
		}
		if o.Identity == connectorwire.OutboundIdentityUser && o.Hint != "" &&
			(o.ChatScope == connectorwire.OutboundChatScopeGroup || o.ChatScope == connectorwire.OutboundChatScopeOwnerDM) {
			o.VerifiedPlainReplyTo = original.ReplyTo
		}
	}
}
