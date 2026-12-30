package inboxlink

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxread"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Infer finds the item a plan that names none is about. It only proposes a reversible link from the items as they are:
// the plan it returns names the item, or the ones it may be.
func (l *Linker) Infer(machine, conversation string, p Plan, cfg *assistantwire.InboxVisibilityConfig, now time.Time) (out Plan, err error) {
	out = p
	l.book.Step(func(b *ledger.Step) {
		ids, strong := inferred(b, p, now, func(it *record.InboxItem) bool { return b.Excluded(it, cfg) })
		// A previously confirmed handoff wins over inference, but never an unrelated item in this conversation.
		var handed, op string
		for _, id := range ids {
			it := b.Item(id)
			if h := inboxreconcile.HandoffTo(it.Handoffs, conversation); h != nil && h.MachineID == machine && h.Op != "" && inboxread.SoftStrong(p.text, view(it)) {
				if handed != "" {
					handed = ""
					break
				}
				handed, op = id, h.Op
			}
		}
		if handed != "" && strong {
			// Omitted sources remain inferred even when a matching handoff exists.
			// Keep the snapshot so admission cannot overwrite a link acquired meanwhile.
			out.item, out.handoff, out.match = handed, op, version(b, ids)
			err = check(b, conversation, out)
			return
		}
		out.candidates = ids
		if strong {
			out.item, out.match = ids[0], version(b, ids)
		}
	})
	return out, err
}

// Refresh fails when an inferred item is not the one the plan would choose now: a delayed start never silently converts
// a stale match into an explicit source or another topic.
func (l *Linker) Refresh(p Plan, cfg *assistantwire.InboxVisibilityConfig) (err error) {
	l.book.Step(func(b *ledger.Step) {
		it := b.Item(p.item)
		if it == nil || b.Excluded(it, cfg) {
			err = errors.New("excluded")
			return
		}
		err = checkInferred(b, p, time.Now(), func(it *record.InboxItem) bool { return b.Excluded(it, cfg) })
	})
	return err
}

func checkInferred(b *ledger.Step, p Plan, now time.Time, excluded func(*record.InboxItem) bool) error {
	ids, strong := inferred(b, p, now, excluded)
	if !strong || len(ids) == 0 || !slices.Contains(ids, p.item) || version(b, ids) != p.match {
		return i18n.Err("assistant-tasks.inbox_link_removed")
	}
	return nil
}

// view is the read-only snapshot the soft-match rules compute from.
func view(it *record.InboxItem) inboxread.SoftItem {
	var messages []inboxread.SoftMessage
	for _, e := range it.Chain {
		if e.Kind == record.ChainReceived {
			for _, m := range e.Messages {
				messages = append(messages, inboxread.NewSoftMessage(m.Sender, m.Text, m.At))
			}
		}
	}
	feed := ""
	if it.Lark != nil {
		feed = it.Lark.FeedID
	}
	return inboxread.NewSoftItem(it.Source, it.Account, it.Last, it.Sender, it.Where, it.Title,
		it.TitleBy, it.Preview, it.Lark != nil, feed, messages)
}

// inferred are the items the plan may be about, and whether it is about them for certain. The complete matching topic
// must be pairwise equivalent; transitive context overlap is not proof.
func inferred(b *ledger.Step, p Plan, now time.Time, excluded func(*record.InboxItem) bool) ([]string, bool) {
	var ids []string
	blocked := false
	b.Kept(func(it *record.InboxItem) {
		at := it.ArrivedAt
		if at.IsZero() {
			at = it.UpdatedAt
		}
		if !it.Open() || it.Tier != record.TierAction || !it.TaskLinkEligible() || excluded(it) || b.Muted(it) != nil || at.IsZero() || now.Sub(at) > 24*time.Hour || at.After(now.Add(time.Minute)) {
			return
		}
		if it.Kind != record.KindGroup && it.Kind != record.KindMention || it.Lark != nil && !it.Lark.IsGroup {
			return
		}
		if !inboxread.SoftGroupPhrase(p.text, inboxread.SoftPlace(view(it))) {
			return
		}
		if p.claimed(it) {
			blocked = blocked || inboxread.SoftStrong(p.text, view(it))
			return
		}
		ids = append(ids, it.ID)
	})
	slices.Sort(ids)
	if blocked {
		return ids, false
	}
	var strong []string
	for _, id := range ids {
		if inboxread.SoftStrong(p.text, view(b.Item(id))) {
			strong = append(strong, id)
		}
	}
	if len(strong) == 0 {
		return ids, false
	}
	// A second topic with the same group is safe only when the input discriminates it. Sender-only matches hit both.
	for i, id := range strong {
		for _, other := range strong[:i] {
			if !inboxread.SoftEquivalent(view(b.Item(id)), view(b.Item(other))) {
				return ids, false
			}
		}
	}
	return strong, true
}

// Version names what the items ids hold now.
func (l *Linker) Version(ids []string) (v string) {
	l.book.Step(func(b *ledger.Step) { v = version(b, ids) })
	return v
}

func version(b *ledger.Step, ids []string) string {
	h := sha256.New()
	for _, id := range ids {
		it := *b.Item(id)
		// Linking changes Agent, not the source evidence. Keep retries idempotent while ownership is checked separately.
		it.Agent = nil
		it.Related = nil
		it.SourceTrusted = nil // internal marker is not part of the soft-match version
		it.ArrivedOf, it.ArrivedAt = "", time.Time{}
		raw, _ := json.Marshal(it)
		h.Write(raw)
	}
	return hex.EncodeToString(h.Sum(nil))
}
