package channelpace

import (
	"cmp"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/undeliveredbg"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// SendAssistantOrKeep delivers a channel owner message to an existing assistant conversation, or queues it in
// assistant.undelivered when earlier messages are already waiting ahead or when the node refuses because context
// compaction is running. Returning nil means either the node accepted the message or it was durably kept for
// post-compaction delivery; either way the caller starts the channel run so the reply returns once the turn settles.
func SendAssistantOrKeep(
	machine, sid, text, clientMsgID string,
	images []proto.Image,
	owner bool,
	userSpoke func(),
	keepsBehind func(map[string]any) bool,
	keep func(code string, reason assistantwire.BusyReason) error,
	messageParams func(map[string]any) (map[string]any, error),
	sendOnce func(map[string]any) error,
	settleFailed func(),
	logf func(string, ...any),
) error {
	if owner && userSpoke != nil {
		userSpoke()
	}
	raw := undeliveredbg.ChannelKeepParams(text, clientMsgID, images)
	if keepsBehind != nil && keepsBehind(raw) {
		return keep(assistantwire.CodeUndeliveredAhead, "")
	}
	p := map[string]any{"session_id": sid, "text": text, "client_msg_id": clientMsgID}
	if len(images) > 0 {
		p["images"] = images
	}
	var err error
	if p, err = messageParams(p); err != nil {
		return err
	}
	err = sendOnce(p)
	if err == nil {
		return nil
	}
	code, reason, compacting := undeliveredbg.IsCompactionRefusal(err)
	if !compacting {
		return err
	}
	if settleFailed != nil {
		settleFailed()
	}
	if kerr := keep(code, reason); kerr != nil {
		if logf != nil {
			logf("bots: keep during compaction %s/%s: %v", machine, sid, kerr)
		}
		return err
	}
	return nil
}

// KeptCheckDecision evaluates a channel run whose client_msg_ids are tracked in assistant.undelivered before the
// regular session-status check runs. When handled is true, the caller either keeps waiting (res == nil) or finishes
// the run immediately with res.
func KeptCheckDecision(waiting, allFailed bool, failedErr string, started, now time.Time, lang i18n.Lang) (handled bool, res *channel.Result) {
	if waiting {
		if age := now.Sub(started); age > channel.RunMost {
			return true, &channel.Result{
				Note: i18n.T(lang, "channel-turns.gave_up", i18n.Args{"took": channel.Duration(lang, age)}),
				End:  channel.EndGaveUp,
			}
		}
		return true, nil
	}
	if allFailed {
		return true, &channel.Result{
			Note: cmp.Or(failedErr, i18n.T(lang, "assistant-channels_runs.not_delivered")),
			End:  channel.EndError,
		}
	}
	return false, nil
}

// BotTargetOf resolves a channel run's chat target so replies to its bot messages route back to the same conversation.
func BotTargetOf(r *channel.Run) assistantwire.ChatTarget {
	kind := r.TargetKind
	if kind == "" || kind == assistantwire.ChatMain {
		kind = assistantwire.ChatPersona
	}
	return assistantwire.ChatTarget{Kind: kind, MachineID: r.MachineID, SessionID: r.SessionID}
}

// RunWaitingState derives the progress-card waiting tag for a channel run.
func RunWaitingState(receiptPending bool, from int, queued, seen, hasActivity, keptWaiting bool) string {
	switch {
	case receiptPending:
		return "checking"
	case from != 0 && hasActivity:
		return ""
	case from != 0 && !queued:
		return "received"
	case queued || seen || keptWaiting:
		return "queued"
	default:
		return "preparing"
	}
}

// MarkKeptDelivered stamps DeliveredAt and clears Seen on active runs carrying clientMsgID, returning their IDs so
// the caller can wake transcript checks and persist channels.state. Clearing Seen ensures a compaction turn ending
// right before delivery does not shorten the post-delivery QuietGrace window.
func MarkKeptDelivered(runs []*channel.Run, machine, sid, clientMsgID string, now time.Time) []string {
	if machine == "" || sid == "" || clientMsgID == "" {
		return nil
	}
	var ids []string
	for _, r := range runs {
		if r.Recalled || r.Held || r.MachineID != machine || r.SessionID != sid || !slices.Contains(r.MsgIDs, clientMsgID) {
			continue
		}
		if now.After(r.DeliveredAt) {
			r.DeliveredAt = now
		}
		r.Seen = false
		ids = append(ids, r.ID)
	}
	return ids
}

// KeptRunRef locates the active channel and reply reference for a kept clientMsgID (for example when the owner
// deletes the queued entry from the App so the corresponding channel run can be recalled or unfolded cleanly).
func KeptRunRef(runs []*channel.Run, machine, sid, clientMsgID string) (ch, ref string, ok bool) {
	if machine == "" || sid == "" || clientMsgID == "" {
		return "", "", false
	}
	for _, r := range runs {
		if r.Recalled || r.Held || r.MachineID != machine || r.SessionID != sid || !slices.Contains(r.MsgIDs, clientMsgID) {
			continue
		}
		if channel.ClientMsgID(r.Channel, r.ReplyTo) == clientMsgID {
			return r.Channel, r.ReplyTo, true
		}
		for _, f := range r.Folded {
			if channel.ClientMsgID(r.Channel, f.ReplyTo) == clientMsgID {
				return r.Channel, f.ReplyTo, true
			}
		}
		if len(r.Folded) == 0 && len(r.MsgIDs) == 1 && r.ReplyTo != "" {
			return r.Channel, r.ReplyTo, true
		}
	}
	return "", "", false
}

// FindRecalledRun locates the active channel run answering ref (as its primary reply or a folded message).
func FindRecalledRun(runs []*channel.Run, ch, ref string) *channel.Run {
	for _, o := range runs {
		if o.Channel == ch && (o.ReplyTo == ref || slices.ContainsFunc(o.Folded, func(f channel.Folded) bool { return f.ReplyTo == ref })) {
			return o
		}
	}
	return nil
}

// TurnEndedRuns marks runs on (machine, session) as Seen, resets live check timestamps via onRun, and returns their
// IDs plus whether any non-ReceiptPending run owns the finished turn.
func TurnEndedRuns(runs []*channel.Run, machine, session string, onRun func(id string)) (ids []string, active bool) {
	for _, r := range runs {
		if r.MachineID == machine && r.SessionID == session {
			r.Seen = true
			if onRun != nil {
				onRun(r.ID)
			}
			ids = append(ids, r.ID)
			active = active || !r.ReceiptPending
		}
	}
	return ids, active
}

// DecidingTopicRun looks up a Feishu run accepted for main-decides routing by its original or folded reply message ID.
func DecidingTopicRun(runs []*channel.Run, machine, session, message string) (channel.Run, bool) {
	for _, r := range runs {
		if r.Channel != channel.Feishu || r.MachineID != machine || r.SessionID != session || r.Recalled {
			continue
		}
		if r.ReplyTo == message && r.Ext[assistantwire.FeishuTopicMayOpenTodo] != "" {
			return channel.Run{ReplyTo: message, SessionID: session, Ext: maps.Clone(r.Ext)}, true
		}
		for _, earlier := range r.Folded {
			if earlier.ReplyTo == message && earlier.Ext[assistantwire.FeishuTopicMayOpenTodo] != "" {
				return channel.Run{ReplyTo: message, SessionID: session, Ext: maps.Clone(earlier.Ext)}, true
			}
		}
	}
	return channel.Run{}, false
}

// HeldByInteraction returns the first blocking pending interaction for (machine, session), skipping non-waiting asks
// and released prepared approvals.
func HeldByInteraction(list []proto.Interaction, machine, session string, released func(proto.Interaction) bool) *proto.Interaction {
	for i, ix := range list {
		if ix.MachineID == machine && ix.SessionID == session && !ix.AskedWithoutWaiting() && (released == nil || !released(ix)) {
			return &list[i]
		}
	}
	return nil
}

// PendingInteractionTimes maps each pending interaction ID to its creation timestamp.
func PendingInteractionTimes(list []proto.Interaction) map[string]time.Time {
	out := make(map[string]time.Time, len(list))
	for _, ix := range list {
		out[ix.ID] = ix.CreatedAt
	}
	return out
}

// HasActiveRun reports whether any non-ReceiptPending channel run currently owns (machine, session).
func HasActiveRun(runs []*channel.Run, machine, session string) bool {
	for _, r := range runs {
		if !r.ReceiptPending && r.MachineID == machine && r.SessionID == session {
			return true
		}
	}
	return false
}

const (
	// TransientPreTriageCap bounds how long channels wait for workTurnEnded to persist WaitTransient.
	TransientPreTriageCap = 45 * time.Second
	// TransientPostSendCap bounds how long a delivered continuation waits for the node to report Working.
	TransientPostSendCap = 30 * time.Second
	transientClockSkew   = 5 * time.Second
)

// WithinTransientCap reports whether since is within [now-limit, now+transientClockSkew].
func WithinTransientCap(now, since time.Time, limit time.Duration) bool {
	if since.IsZero() {
		return false
	}
	age := now.Sub(since)
	return age >= -transientClockSkew && age < limit
}

// ApplyKeptOutcome routes a kept-message terminal callback (delivered or owner-deleted) onto active channel runs.
func ApplyKeptOutcome(
	r assistantwire.ConversationSent,
	hasEntry func() bool,
	markDelivered func(machine, sid, clientMsgID string),
	findRef func(machine, sid, clientMsgID string) (ch, ref string, ok bool),
	recall func(ch, ref, clientMsgID string),
) {
	switch r.Outcome {
	case assistantwire.ConversationDelivered:
		if markDelivered != nil {
			markDelivered(r.MachineID, r.SessionID, r.ClientMsgID)
		}
	case assistantwire.ConversationFailed:
		if hasEntry != nil && hasEntry() {
			return
		}
		if findRef != nil && recall != nil {
			if ch, ref, ok := findRef(r.MachineID, r.SessionID, r.ClientMsgID); ok {
				recall(ch, ref, r.ClientMsgID)
			}
		}
	}
}
