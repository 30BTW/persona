package ledger

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The decisions of the reply policy about items are asked for and kept here. Who asks a model holds no lock meanwhile.

// UnjudgedReplies are the ids of the items under cfg that may be worked on next and have no category yet. This runs
// before conversations are queued. TwinFirst can queue an item of any tier, and a running conversation can get work
// outside TierAction: both need theirs before.
func (b *Book) UnjudgedReplies(cfg *assistantwire.InboxReplyPolicyConfig) (ids []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for id, it := range b.items {
		if (it.Tier == record.TierAction || b.policyTwinLocked(it) == TwinFirst || it.Handled()) && it.ReplyJudgementStale(cfg) {
			ids = append(ids, id)
		}
	}
	return ids
}

// What a question about an item can tell is the record's; its fields stay there.
type judgement = record.ReplyJudgement

// ReplyJudgement is one item whose category is being asked.
type ReplyJudgement struct {
	judgement
	b   *Book
	it  *record.InboxItem
	cfg *assistantwire.InboxReplyPolicyConfig
}

// JudgeReply asks for the category of the item under id; nil when it is gone or needs none.
func (b *Book) JudgeReply(id string, cfg *assistantwire.InboxReplyPolicyConfig) *ReplyJudgement {
	b.mu.Lock()
	defer b.mu.Unlock()
	it := b.items[id]
	if it == nil {
		return nil
	}
	j, asked := it.AskReplyJudgement(cfg)
	if !asked {
		return nil
	}
	return &ReplyJudgement{judgement: j, b: b, it: it, cfg: cfg}
}

// Keep stores the category, unless the item says something else by now or was asked about again. reviewed says a second
// look agreed.
func (j *ReplyJudgement) Keep(ctx context.Context, category string, reviewed bool, what string) error {
	b, it := j.b, j.it
	b.mu.Lock()
	if !it.TakesReplyJudgement(j.judgement) {
		b.mu.Unlock()
		return nil
	}
	w := BeginWrite(it)
	it.KeepReplyJudgement(j.judgement, j.cfg, category, reviewed)
	b.Settle(w)
	b.mu.Unlock()
	if b.SaveWrites(ctx, []*Write{w}, what)[it.ID] {
		return ErrNotPersisted
	}
	return nil
}

// QueueJudgement is an item whose conversation waits for a decision under the policy.
type QueueJudgement struct{ subject record.ReplyPolicySubject }

// Subject is what is decided about: the item's text as it was.
func (j QueueJudgement) Subject() record.ReplyPolicySubject { return j.subject }

// UnjudgedQueue are the items among names (nil: every item) that need a decision before a conversation is queued or
// started for them. since is the oldest activity that starts one.
func (b *Book) UnjudgedQueue(policy record.ReplyPolicySpec, since time.Time, among func(id, last string) bool) (out []QueueJudgement) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, it := range b.items {
		if among != nil && !among(it.ID, it.Last) {
			continue
		}
		if twin := b.policyTwinLocked(it); it.QueueJudgementDue(policy, twin == TwinNever, twin == TwinFirst, since) {
			out = append(out, QueueJudgement{subject: record.ReplyPolicySubjectOf(it)})
		}
	}
	return out
}

// KeepQueueJudgement keeps the decision on the item while it still says what was decided about; the caller saves the
// write. nil when the item moved on.
func (b *Book) KeepQueueJudgement(j QueueJudgement, s *record.InboxReplyPolicySnapshot) *Write {
	b.mu.Lock()
	defer b.mu.Unlock()
	it := b.items[j.subject.ID()]
	if it == nil || !it.TakesQueueJudgement(j.subject) {
		return nil
	}
	w := BeginWrite(it)
	it.ReplyPolicy = s
	b.Settle(w)
	return w
}
