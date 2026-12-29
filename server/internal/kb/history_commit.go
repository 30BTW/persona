package kb

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// ChangeHistoryConsent drains publication before a stop, approval or selection
// edit takes effect. The revision also rejects an off/on pair during a read.
func (s *Store) ChangeHistoryConsent() func() {
	s.historyMu.Lock()
	s.historyRevision++
	return s.historyMu.Unlock
}

func (a historyAssets) HistoryRevision() uint64 {
	s := a.e.Store
	s.historyMu.Lock()
	defer s.historyMu.Unlock()
	return s.historyRevision
}

func historyDigest(v any) string {
	raw, _ := json.Marshal(v)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// Handoff binds a verified account to the existing approval. This operation
// cannot approve a plan, clear STOP, or reset an old checkpoint.
func (a historyAssets) Handoff(ctx context.Context, source, owner string, media bool, confirmed *time.Time) (bool, error) {
	revision := a.HistoryRevision()
	if owner == "" || ctx.Err() != nil || a.ReadOnly() || !a.active(ctx, source, media) {
		return false, ErrHistoryNotApproved
	}
	p, ok, err := LoadHistoryPlan(a.DataDir(), source)
	if err != nil || !ok || p.Source() != source {
		return false, ErrHistoryNotApproved
	}
	account := historyDigest([]string{source, owner})
	if p.record.OwnerDigest != "" && p.record.OwnerDigest != account {
		return false, ErrHistoryNotApproved
	}
	sel, ret := a.e.HistorySelection()
	if sel.Stopgap() {
		return false, ErrHistorySelectionUnavailable
	}
	if p.ApprovedAt() == nil && confirmed == nil {
		return false, nil
	}
	if changed, err := p.Check(sel, ret); err != nil || changed.Changed {
		return false, ErrHistoryNotApproved
	}
	// The read plan already compares days, mine, mentions, both contexts
	// and bot filtering. Include policy the legacy read shape did not store.
	view := sel.HistoryView(source)
	digest := historyDigest([]any{account, media, view.Messages, ret.SourceAttachments(source)})
	if p.record.HandoffDigest == digest && p.record.OwnerDigest == account {
		return true, nil
	}
	if confirmed == nil {
		return false, nil
	}
	s := a.e.Store
	s.historyMu.Lock()
	defer s.historyMu.Unlock()
	if ctx.Err() != nil || s.historyRevision != revision || !p.ApprovedAt().Equal(*confirmed) {
		return false, ErrHistoryNotApproved
	}
	p.record.OwnerDigest, p.record.HandoffDigest = account, digest
	if err := p.save(a.DataDir()); err != nil {
		return false, err
	}
	s.historyRevision++
	return true, nil
}

// CommitPage uses the same archive writer as the existing importer. Fetching
// images is outside the publication fence. Even an empty page must recheck
// consent and the previous checkpoint under that fence.
func (a historyAssets) CommitPage(ctx context.Context, page assistantwire.KBHistoryCommit) error {
	if page.Fence == nil || page.Window.Download != nil && !page.Media {
		return ErrHistoryNotApproved
	}
	if page.SaveSource != nil {
		return a.publishPage(ctx, page, page.SaveSource)
	}
	facts := HistoryChatFacts(page.Read.Source, page.Read.Chat)
	id := ChatID(facts.Source, facts.ID)
	if page.Next.Connector != page.Read.Source || page.Next.Source != facts.Source || string(page.Next.SourceID) != facts.ID {
		return ErrHistoryNotApproved
	}
	_, err := a.writeHistory(ctx, page.Read, page.Messages, page.Window, func(publish func() (int, error)) (int, error) {
		var n int
		err := a.publishPage(ctx, page, func() error {
			previous, _, err := a.HistoryState(id)
			if err != nil || !reflect.DeepEqual(previous, page.Previous) {
				return ErrHistoryNotApproved
			}
			n, err = publish()
			if err != nil {
				return err
			}
			// Positional completion writes gap markers separately. Its
			// written count already includes all the surviving messages.
			if page.Next.Positions != nil && page.Next.Positions.WindowsDone && page.Next.State == HistoryDone &&
				!slices.ContainsFunc(page.Messages, func(m SourceMessage) bool { return m.Type != TypeOmitted }) {
				n = 0
			}
			page.Next.Written = previous.Written + n
			return a.PutHistoryState(id, page.Next)
		})
		return n, err
	})
	return err
}

// Every page, including an empty source search, rechecks the owner after
// the last consent lookup. Inside the lock all checks and writes are local.
func (a historyAssets) publishPage(ctx context.Context, page assistantwire.KBHistoryCommit, publish func() error) error {
	if ok, err := a.Handoff(ctx, page.Read.Source, page.Owner, page.Media, nil); err != nil || !ok {
		return ErrHistoryNotApproved
	}
	if page.SaveSource == nil {
		if _, err := a.Authorize(ctx, page.Read); err != nil {
			return err
		}
	}
	if err := page.Fence(nil); err != nil {
		return err
	}
	s := a.e.Store
	s.historyMu.Lock()
	defer s.historyMu.Unlock()
	if page.Revision != s.historyRevision || !a.active(ctx, page.Read.Source, page.Media) {
		return ErrHistoryNotApproved
	}
	return page.Fence(func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return publish()
	})
}
