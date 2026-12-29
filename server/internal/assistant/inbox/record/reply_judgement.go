package record

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// ReplyJudgement is the question which category an item's text has under a policy of the older kind: the text as it was
// when it was asked, and which question about the item it is.
type ReplyJudgement struct {
	version, text string
	truncated     bool
	serial        uint64
}

func (j ReplyJudgement) Text() string { return j.text }

// Truncated reports whether part of the text is missing, so that no model may answer for it.
func (j ReplyJudgement) Truncated() bool { return j.truncated }

// ReplyJudgementStale reports whether an open item under cfg has no category for what it says now.
func (it *InboxItem) ReplyJudgementStale(cfg *assistantwire.InboxReplyPolicyConfig) bool {
	return !it.VisibilityExcluded && it.Open() && ReplyPolicyApplies(cfg, it) &&
		(it.ReplyClassifiedOf != ReplyPolicyContentVersion(it) || it.ReplyPolicyRev != cfg.Revision ||
			ReplyRoute(it.ReplyCategory, cfg) == ReplyRouteOwnerDraft && cfg.RequireIndependentReview && !it.ReplyReviewed)
}

// AskReplyJudgement asks for the item's category; false when it needs none. A slower earlier answer must not overwrite a
// newer one about the same text: the number is process-local evidence of that, and the stored category, text version and
// policy revision remain the fence after a restart.
func (it *InboxItem) AskReplyJudgement(cfg *assistantwire.InboxReplyPolicyConfig) (ReplyJudgement, bool) {
	if it.VisibilityExcluded || !it.Open() || !ReplyPolicyApplies(cfg, it) || ReplyPolicyClassificationCurrent(it, cfg) {
		return ReplyJudgement{}, false
	}
	return ReplyJudgement{version: ReplyPolicyContentVersion(it), text: it.Context, truncated: ReplyPolicyContextTruncated(it), serial: it.BeginReplyClassification()}, true
}

// TakesReplyJudgement reports whether j still is about the open item's text and the last question asked.
func (it *InboxItem) TakesReplyJudgement(j ReplyJudgement) bool {
	return it.Open() && ReplyPolicyContentVersion(it) == j.version && it.IsNewestClassification(j.serial)
}

// KeepReplyJudgement keeps the category j got; reviewed says a second look agreed.
func (it *InboxItem) KeepReplyJudgement(j ReplyJudgement, cfg *assistantwire.InboxReplyPolicyConfig, category string, reviewed bool) {
	it.ReplyCategory, it.ReplyMode = category, ReplyRoute(category, cfg)
	it.ReplyClassifiedOf, it.ReplyPolicyRev, it.ReplyReviewed = j.version, cfg.Revision, reviewed
}

// QueueJudgementDue reports whether an item a conversation may be started for, or waits for one, needs a decision under
// policy first. never and first are what the user's policy says about conversations for it, and since is the oldest
// activity that starts one.
func (it *InboxItem) QueueJudgementDue(policy ReplyPolicySpec, never, first bool, since time.Time) bool {
	if it.VisibilityExcluded || !policy.AppliesTo(it) || !it.Open() || it.Context == "" {
		return false
	}
	if it.ReplyPolicy != nil && it.ReplyPolicy.Error == "" && !CompiledReplyPolicyPending(it, policy) {
		return false // already has a decision for this exact text and policy revision
	}
	if ReplyPolicyContextTruncated(it) {
		// Even an item that was handled already must keep a stored refusal for its incomplete merged text.
		return true
	}
	a := it.Agent
	// Queued without a conversation: decided before the start pass starts or releases it.
	if a != nil && a.State == AgentQueued && a.SessionID == "" && !a.SavingRetry() {
		return true
	}
	if a != nil && (a.Of == it.Last && !a.InterruptedByDisable || a.SavingRetry()) {
		return false
	}
	if !it.HandlesNewMessages() && (!it.Tiered() || never || !it.Handled() && it.Tier != TierAction && !first) {
		return false
	}
	return a != nil && (a.Of != "" || a.StartedAt != nil || a.SessionID != "") || it.UpdatedAt.After(since)
}

// TakesQueueJudgement reports whether a decision about s still is about what the open item says.
func (it *InboxItem) TakesQueueJudgement(s ReplyPolicySubject) bool {
	return !it.VisibilityExcluded && it.Open() && ReplyPolicyContentVersion(it) == s.ContentVersion()
}
