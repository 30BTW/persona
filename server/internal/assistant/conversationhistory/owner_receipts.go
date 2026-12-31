package conversationhistory

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistantshare"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// OwnerReceiptStore reads durable write-once owner-typed text receipts (assistant_share_receipts).
type OwnerReceiptStore interface {
	AssistantShareReceipts(ctx context.Context, machine, session string) ([]db.AssistantShareReceipt, error)
}

// OwnerReceipts is an immutable, read-only lookup built from durable assistant_share_receipts rows for one
// conversation read. It performs no locking or write side effects and fails closed when empty or unmatched.
type OwnerReceipts struct {
	byClientMsgID   map[string]string // client_msg_id -> content_digest
	byItemID        map[string]string // item_id -> content_digest
	firstTurnDigest string
	hasFirstTurn    bool
}

// NewOwnerReceipts builds an immutable OwnerReceipts lookup from persisted receipt rows.
// The reserved FirstTurnReceiptKey is kept separate from client_msg_id matching so callers cannot spoof it.
func NewOwnerReceipts(rows []db.AssistantShareReceipt) OwnerReceipts {
	if len(rows) == 0 {
		return OwnerReceipts{}
	}
	var out OwnerReceipts
	for _, r := range rows {
		if r.ClientMsgID == assistantshare.FirstTurnReceiptKey {
			if !out.hasFirstTurn {
				out.hasFirstTurn = true
				out.firstTurnDigest = r.ContentDigest
			}
		} else if r.ClientMsgID != "" {
			if out.byClientMsgID == nil {
				out.byClientMsgID = map[string]string{}
			}
			if _, exists := out.byClientMsgID[r.ClientMsgID]; !exists {
				out.byClientMsgID[r.ClientMsgID] = r.ContentDigest
			}
		}
		if r.ItemID != "" {
			if out.byItemID == nil {
				out.byItemID = map[string]string{}
			}
			if _, exists := out.byItemID[r.ItemID]; !exists {
				out.byItemID[r.ItemID] = r.ContentDigest
			}
		}
	}
	return out
}

// LoadOwnerReceipts loads persisted write-once owner receipts for conversation (machine, session), including any
// logical conversation segments and machine aliases known to opts. Errors or unsupported stores fail closed.
func (o Options) LoadOwnerReceipts(ctx context.Context, store any, machine, session string) OwnerReceipts {
	rs, ok := store.(OwnerReceiptStore)
	if !ok || rs == nil || machine == "" || session == "" {
		return OwnerReceipts{}
	}
	type key struct{ machine, session string }
	seen := map[key]bool{}
	var rows []db.AssistantShareReceipt
	add := func(m, sid string) {
		if m == "" || sid == "" || seen[key{m, sid}] {
			return
		}
		seen[key{m, sid}] = true
		got, err := rs.AssistantShareReceipts(ctx, m, sid)
		if err != nil {
			return
		}
		rows = append(rows, got...)
	}
	add(machine, session)
	if o.sameMachine != nil {
		for _, m := range o.machines {
			if m != "" && o.sameMachine(m, machine) {
				add(m, session)
			}
		}
	}
	if o.logical != nil {
		if lc, err := o.logical(machine, session); err == nil && lc != nil {
			add(lc.MachineID, lc.SessionID)
			for _, seg := range lc.Segments {
				add(seg.MachineID, seg.SessionID)
			}
		} else if lc, err := o.resolveLogicalRoot(session); err == nil && lc != nil {
			add(lc.MachineID, lc.SessionID)
			for _, seg := range lc.Segments {
				add(seg.MachineID, seg.SessionID)
			}
		}
	}
	return NewOwnerReceipts(rows)
}

// Matches reports whether it is corroborated by a durable write-once owner receipt.
// allowFirstTurn must be true only for the very first user text item of a conversation read from seq 0.
func (r OwnerReceipts) Matches(it proto.Item, allowFirstTurn bool) bool {
	if it.Role != "user" || it.Kind != proto.KindText {
		return false
	}
	if it.ClientMsgID != "" && it.ClientMsgID != assistantshare.FirstTurnReceiptKey {
		if digest, ok := r.byClientMsgID[it.ClientMsgID]; ok {
			return receiptDigestMatches(it, digest)
		}
	}
	if it.ID != "" {
		if digest, ok := r.byItemID[it.ID]; ok {
			return receiptDigestMatches(it, digest)
		}
	}
	if allowFirstTurn && it.ClientMsgID == "" && r.hasFirstTurn {
		return strictReceiptDigestMatches(it, r.firstTurnDigest)
	}
	return false
}

func strictReceiptDigestMatches(it proto.Item, wantDigest string) bool {
	if wantDigest == "" || it.FullSize > 0 {
		return false
	}
	_, got, ok := assistantshare.PrepareOwnerTypedReceipt(it.Text)
	return ok && got == wantDigest
}

func receiptDigestMatches(it proto.Item, wantDigest string) bool {
	if wantDigest == "" || it.FullSize > 0 {
		return true
	}
	_, got, ok := assistantshare.PrepareOwnerTypedReceipt(it.Text)
	return ok && got == wantDigest
}

// ReadMessages reads up to limit projected messages from c starting after afterSeq, bounded by since/until and
// scanning at most maxPages pages from the node. Owner direct input is verified from durable assistant_share_receipts.
func (o Options) ReadMessages(
	ctx context.Context,
	store any,
	c proto.Session,
	after int,
	since, until time.Time,
	limit, maxPages int,
) (assistantwire.AssistantMessagesResult, error) {
	out := assistantwire.AssistantMessagesResult{Messages: []assistantwire.AssistantMessage{}}
	receipts := o.LoadOwnerReceipts(ctx, store, c.MachineID, c.SessionID)
	seenUserItem := after > 0
	for range maxPages {
		var page struct {
			Items     []proto.Item `json:"items"`
			MoreAfter bool         `json:"more_after"`
		}
		if err := o.call(ctx, c.MachineID, assistantwire.DeviceSessionItems,
			map[string]any{"session_id": c.SessionID, "after_seq": after, "lazy_images": true}, &page); err != nil {
			return out, err
		}
		more := page.MoreAfter
		for _, it := range page.Items {
			if it.Seq <= after { // a node that does not page by after_seq answers everything
				continue
			}
			after = it.Seq
			isFirstUser := false
			if it.Kind == proto.KindText && it.Role == "user" {
				if !seenUserItem {
					isFirstUser = true
					seenUserItem = true
				}
			}
			if !until.IsZero() && !it.TS.IsZero() && !it.TS.Before(until) {
				return out, nil // in time order: nothing more in range
			}
			if !since.IsZero() && it.TS.Before(since) {
				continue
			}
			msg, ok := projectMessage(it, receipts, isFirstUser, true)
			if !ok {
				continue
			}
			out.Messages = append(out.Messages, msg)
			if len(out.Messages) == limit {
				next := after
				out.NextSeq = &next
				return out, nil
			}
		}
		if !more || len(page.Items) == 0 {
			return out, nil
		}
	}
	next := after // scanned as far as one call goes: more on the next
	out.NextSeq = &next
	return out, nil
}
