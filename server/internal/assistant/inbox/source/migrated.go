package source

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
)

// migratedKey is "<source>\x00<record.MigratedThread>", what applyMigrated finds an item's thread by, built as one string: a
// collection keys every item of the inbox.
func migratedKey(it *record.InboxItem) string {
	var buf [96]byte
	return string(appendMigratedKey(buf[:0], it))
}

func appendMigratedKey(b []byte, it *record.InboxItem) []byte {
	return record.SourceBlocks(it).AppendKey(b, it.Source, it.ID)
}

func migratedDocumentIDAccount(it *record.InboxItem) int {
	if it.Doc == nil {
		return 0
	}
	return inboxview.MigratedDocumentIDAccount(it.ID, it.Doc.NoticeID)
}

// adoptMigratedDocumentAccount upgrades rows written before document blocks retained their account key. An old
// legacy id names its account directly; an old manager hash is recognized by recomputing it from the account-qualified
// thread and each stored row's own Last. The first upgraded collection may carry a newer version, so migration covers
// the notice's whole retained history, not just the current thing. Open history then converges on its newest activity.
func (b *Pass) adoptMigratedDocumentAccount(id string, t connector.InboxThing, now time.Time) []*record.InboxItem {
	if t.Extra == nil || len(t.Extra.Doc) == 0 {
		return nil
	}
	var block struct {
		NoticeID  string `json:"notice_id"`
		AccountID int    `json:"account_id"`
	}
	if json.Unmarshal(t.Extra.Doc, &block) != nil || block.AccountID <= 0 || block.NoticeID == "" ||
		t.Thread != fmt.Sprintf("doc:%d:%s", block.AccountID, block.NoticeID) {
		return nil
	}
	source := id
	if t.Extra.Source != "" {
		source = t.Extra.Source
	}
	var found []*record.InboxItem
	var changed []*record.InboxItem
	for _, it := range b.Rows() {
		if it.Source != source || it.Doc == nil || it.Doc.NoticeID != block.NoticeID || it.Last == "" {
			continue
		}
		if it.Doc.AccountID != 0 {
			if it.Doc.AccountID == block.AccountID {
				found = append(found, it)
			}
			continue
		}
		sum := sha1.Sum([]byte(t.Thread + "\n" + it.Last))
		fallbackID := id + ":" + hex.EncodeToString(sum[:8])
		if migratedDocumentIDAccount(it) != block.AccountID &&
			!(it.ID == t.Extra.LegacyID && it.HoldsLast(t.Last)) && it.ID != fallbackID {
			continue
		}
		b.RoundWrite(it)
		it.Doc.AccountID = block.AccountID
		changed = append(changed, it)
		found = append(found, it)
	}
	// Convergence belongs to the collection that actually adopts pre-account rows. Already qualified rows may include
	// an older item its owner explicitly reopened; an ordinary later collection must leave that open history alone.
	if len(changed) == 0 {
		return nil
	}
	return b.mergeMigratedDocumentHistory(found, now, changed)
}

// mergeMigratedDocumentHistory keeps one survivor for the whole recovered notification history. Newer activity wins;
// within one version a handled row wins, then the extension's legacy id. Every other open row is filed directly into
// that survivor, so cross-version duplicates cannot remain open or form a chain of orphaned merges. Done history stays.
func (b *Pass) mergeMigratedDocumentHistory(found []*record.InboxItem, now time.Time, changed []*record.InboxItem) []*record.InboxItem {
	if len(found) < 2 {
		return changed
	}
	better := func(a, b *record.InboxItem) bool {
		if !a.UpdatedAt.Equal(b.UpdatedAt) {
			return a.UpdatedAt.After(b.UpdatedAt)
		}
		if (a.DoneAt != nil) != (b.DoneAt != nil) {
			return a.DoneAt != nil // the user's handled state wins over a duplicate open row of the same version
		}
		if a.DoneAt != nil && !a.DoneAt.Equal(*b.DoneAt) {
			return a.DoneAt.After(*b.DoneAt)
		}
		aLegacy, bLegacy := migratedDocumentIDAccount(a) > 0, migratedDocumentIDAccount(b) > 0
		if aLegacy != bLegacy {
			return aLegacy
		}
		return a.ID < b.ID
	}
	var survivor *record.InboxItem
	for _, it := range found {
		if it.MergedInto != "" {
			continue
		}
		if survivor == nil || better(it, survivor) {
			survivor = it
		}
	}
	if survivor == nil {
		return changed
	}
	for _, it := range found {
		if it == survivor || !it.Open() {
			continue
		}
		changed = b.mergeMigratedDocumentInto(survivor, it, now, changed)
	}
	return changed
}

// mergeMigratedDocumentInto files one old open row into survivor and moves any members it already had to the same
// survivor. The rows remain available as merged history rather than being deleted.
func (b *Pass) mergeMigratedDocumentInto(survivor, it *record.InboxItem, now time.Time, changed []*record.InboxItem) []*record.InboxItem {
	b.RoundWrite(it)
	b.RoundWrite(survivor)
	addRef := func(ref assistantwire.InboxMergeRef) {
		for _, old := range survivor.MergedFrom {
			if old.ID == ref.ID {
				return
			}
		}
		survivor.MergedFrom = append(survivor.MergedFrom, ref)
	}
	for _, ref := range it.MergedFrom {
		member := b.Item(ref.ID)
		if member == nil || member.MergedInto != it.ID {
			continue
		}
		b.RoundWrite(member)
		b.MergeMember(member, survivor.ID)
		addRef(ref)
		if !slices.Contains(changed, member) {
			changed = append(changed, member)
		}
	}
	it.MergedFrom = nil
	b.MergeMember(it, survivor.ID)
	if it.DoneAt == nil {
		b.File(it, now, "superseded")
	}
	addRef(assistantwire.InboxMergeRef{ID: it.ID, Source: it.Source, AccountName: it.AccountName, Title: it.Title})
	if !slices.Contains(changed, it) {
		changed = append(changed, it)
	}
	if !slices.Contains(changed, survivor) {
		changed = append(changed, survivor)
	}
	return changed
}

// inMigratedThread says whether an item's migratedKey is key, without making the string: OpenFor asks it of each item
// filed under a thread it looks up.
func inMigratedThread(it *record.InboxItem, key string) bool {
	var buf [96]byte
	return it.Connector == nil && string(appendMigratedKey(buf[:0], it)) == key
}

// applyMigrated is applyConnector for the things with Extra of a migrated connector.
func (b *Pass) ApplyMigrated(id string, things []connector.InboxThing, now time.Time) []*record.InboxItem {
	rc := b.roundEntityRecon()
	var changed []*record.InboxItem
	for _, t := range things {
		changed = append(changed, b.adoptMigratedDocumentAccount(id, t, now)...)
	}
	index := b.Threads(func(it *record.InboxItem) (string, bool) {
		if it.Connector != nil {
			return "", false
		}
		return migratedKey(it), true
	}, inMigratedThread)
	for _, t := range things {
		source := id
		if t.Extra.Source != "" {
			source = t.Extra.Source
		}
		open, done := index.OpenFor(source + "\x00" + t.Thread)
		if t.Done != "" {
			if open != nil {
				// The user's reply is evidence for the settle pass, not a filing (inbox_owner_response.go).
				if deferred, moved := b.deferOwnerReply(open, t, now); deferred {
					if moved && !slices.Contains(changed, open) {
						changed = append(changed, open)
					}
					continue
				}
			}
			if open != nil && b.SettleThing(open, t, now) {
				if len(open.ExternalPath) == 0 {
					b.dir.SetExternalPath(open, t)
					rc.index.Note(open.ID)
				}
				index.Note(open)
				if !slices.Contains(changed, open) {
					changed = append(changed, open)
				}
			}
			if !b.Scoped() {
				changed = b.applyConnectorTerminalEntityLocked(rc, source, open, done, t, now, changed)
			}
			continue
		}
		if open != nil {
			wrote := false
			switch {
			case !open.HoldsLast(t.Last):
				prev := SeenOf(open)
				b.RoundWrite(open)
				wrote = true
				FillMigrated(open, t)
				b.dir.SetExternalPath(open, t)
				rc.index.Note(open.ID)
				// Capture against this move's read state. The read pass below applies its receipt.
				open.Read = t.Read
				b.NoteReceived(open, prev, nil)
				if t.Tier != "" {
					b.NoteTier(open)
				}
				open.Read = false
				changed = append(changed, open)
			case record.SourceBlocks(open).Differs(t.Extra):
				// The same move, read further (a chat's read position) or read again (a document's rows): blocks and a
				// renamed chat, not a new move.
				b.RoundWrite(open)
				wrote = true
				SetBlocks(open, t.Extra)
				if where := whereOf(t.Tags); where != "" {
					open.Where = where
				}
				changed = append(changed, open)
			}
			if t.Tier != "" && !open.KeepExternalDecision() && (open.Tier != string(t.Tier) || open.Reason != t.Why) {
				// The connector's rules decide this one (a new move, or the rules changed since it was tiered): it is
				// tiered here, not by the model, as a generic connector item is (fillMigrated, applyConnector).
				if !wrote {
					b.RoundWrite(open)
				}
				setRuleTier(open, t)
				b.NoteTier(open)
				if !slices.Contains(changed, open) {
					changed = append(changed, open)
				}
			}
			index.Note(open) // its blocks may be another thread's now
			// The user's reaction (or its absence) is evidence about the item's newest move only.
			if (t.At.IsZero() || !t.At.Before(open.UpdatedAt)) && b.takeOwnerResponse(open, t) && !slices.Contains(changed, open) {
				changed = append(changed, open)
			}
			if t.Read && !open.Read {
				b.RoundWrite(open)
				open.Read, open.Count = true, t.Extra.Count
				if open.CanFileOnRead() {
					b.File(open, now, "read")
				}
				if !slices.Contains(changed, open) {
					changed = append(changed, open)
				}
			}
			continue
		}
		if t.Read || now.Sub(t.At) > Window || done != nil && (done.HoldsLast(t.Last) || !t.At.After(done.UpdatedAt)) {
			continue
		}
		itemID := t.Extra.LegacyID
		if itemID == "" || b.Has(itemID) {
			sum := sha1.Sum([]byte(t.Thread + "\n" + t.Last))
			itemID = id + ":" + hex.EncodeToString(sum[:8])
		}
		it := &record.InboxItem{ID: itemID, Source: source, Account: t.Extra.Account, AccountName: t.Extra.AccountName, StartedAt: t.Extra.StartedAt}
		if it.StartedAt.IsZero() {
			it.StartedAt = t.At
		}
		FillMigrated(it, t)
		b.dir.SetExternalPath(it, t)
		initOwnerResponse(it, t.OwnerResponse)
		b.NoteReceived(it, Seen{}, nil)
		if t.Tier != "" {
			b.NoteTier(it)
		}
		b.enter(id, it)
		rc.index.Note(it.ID)
		b.RoundNew(it)
		index.Note(it)
		changed = append(changed, it)
	}
	if !b.Scoped() {
		changed = b.EndEntitiesOf(changed, nil, now, true, rc)
	}
	return changed
}

// FillMigrated sets an item from a thing with Extra; an open chat item keeps where it started. A thing whose
// connector's rules decided its tier gets it here, as a generic connector item does (fillConnectorItem): the item is
// tiered without the model, and a rule the connector sends again as the tier changes re-tiers it (applyMigrated).
func FillMigrated(it *record.InboxItem, t connector.InboxThing) {
	it.Kind, it.Title, it.Sender, it.Preview, it.Context = t.Kind, t.Title, t.Sender, t.Preview, t.Context
	it.UpdatedAt, it.Last, it.LastAlias, it.Rules = t.At, t.Last, "", t.Rules
	it.KeepNewestText(CleanText(t.LastText, LastTextMost), t.Mentioned)
	it.Avatar, it.Count = t.Extra.Avatar, max(t.Extra.Count, 1)
	SetBlocks(it, t.Extra)
	if where := whereOf(t.Tags); where != "" {
		it.Where = where
	}
	if t.Tier != "" {
		setRuleTier(it, t)
	}
}

// whereOf is the chat tag's display name, or else the repository tag's name or value, trimmed.
func whereOf(tags []connector.Tag) string {
	for _, tag := range tags {
		if tag.Key == connector.TagChat {
			if name := strings.TrimSpace(tag.Name); name != "" {
				return name
			}
		}
	}
	for _, tag := range tags {
		if tag.Key == connector.TagRepo {
			if name := strings.TrimSpace(tag.Name); name != "" {
				return name
			}
			if value := strings.TrimSpace(tag.Value); value != "" {
				return value
			}
		}
	}
	return ""
}

func SetBlocks(it *record.InboxItem, x *connector.ThingExtra) {
	it.Lark, it.Doc, it.Moment = inboxview.DecodeSourceBlocks(it.Lark, x)
}
