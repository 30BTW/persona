package driver

import (
	"context"
	"time"

	runtimesdk "github.com/nwverse/persona/integrations/runtime-sdk-go"

	"github.com/nwverse/persona/integrations/traex/internal/traexstore"
)

// watchLoop periodically rescans the home, pushes the session snapshot and
// tails rollouts for on-disk sessions. App-server sessions not yet flushed to
// a rollout are fed by the app-server event bridge. The interval is bounded
// and cancellable through Close.
func (d *Driver) watchLoop(ctx context.Context) {
	defer d.wg.Done()
	ticker := time.NewTicker(d.cfg.PollInterval)
	defer ticker.Stop()

	d.rescan(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-d.closed:
			return
		case <-ticker.C:
			d.rescan(ctx)
		}
	}
}

func (d *Driver) rescan(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	sessions, err := d.store.Scan()
	if err != nil {
		return
	}
	rows := d.projectSessions(sessions)
	if _, err := d.rt.PushSessions(rows, nil); err != nil {
		// Transient disconnects are retried by the SDK client.
		_ = err
	}
	d.tailDisk(ctx, sessions)
}

// seedStateFromDisk initializes one state's sequence book and byte cursor from
// the canonical rollout projection. It is idempotent per state. The book is
// seeded with the canonical keys/seqs so live events and disk tails share one
// monotonic authority; the cursor starts at the last complete newline so the
// existing transcript is not re-pushed (it is available via session.items).
func (d *Driver) seedStateFromDisk(st *sessionState, canonicalID string) error {
	d.mu.Lock()
	if st.cursorSeeded {
		d.mu.Unlock()
		return nil
	}
	d.mu.Unlock()

	offset, count, err := d.store.CurrentCursor(canonicalID)
	if err != nil {
		return err
	}
	page, _, err := d.store.ReadPage(canonicalID, traexstore.PageParams{Limit: traexstore.MaxItems})
	if err != nil {
		return err
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	if st.cursorSeeded {
		return nil
	}
	if st.book == nil {
		st.book = newSeqBook()
	}
	st.book.seedDisk(page.Items)
	st.book.adoptCount(count)
	st.cursor = offset
	st.cursorSeeded = true
	st.diskKnown = true
	if st.AppThread == "" {
		st.AppThread = canonicalID
	}
	return nil
}

// tailDisk initializes cursors for newly seen disk sessions and then reads
// only lines appended since the last committed offset. Every tailed item is
// routed through the session's unified seq book so a live event that already
// claimed the same stable identity is not pushed twice and seq never regresses.
// A half-written trailing line is parked by the rollout reader and never
// advances the cursor.
func (d *Driver) tailDisk(ctx context.Context, sessions []traexstore.Session) {
	for _, s := range sessions {
		if ctx.Err() != nil {
			return
		}
		canonical := s.ID
		sid := d.identity.ResolveNodeID(canonical)
		st := d.stateFor(sid)
		d.mu.Lock()
		if st.AppThread == "" {
			st.AppThread = canonical
		}
		seeded := st.cursorSeeded
		d.mu.Unlock()

		if !seeded {
			if err := d.seedStateFromDisk(st, canonical); err != nil {
				continue
			}
			continue
		}

		d.mu.Lock()
		offset := st.cursor
		d.mu.Unlock()

		items, next, partial, err := d.store.Tail(canonical, offset, 0)
		if err != nil && !partial {
			continue
		}
		if partial {
			// The trailing fragment is incomplete; keep the cursor at the
			// last complete offset and retry on the next tick.
			continue
		}
		d.mu.Lock()
		if cur := d.sessions[sid]; cur != nil {
			cur.cursor = next
		}
		d.mu.Unlock()

		if len(items) == 0 {
			continue
		}

		batch := make([]runtimesdk.SessionItem, 0, len(items))
		for _, it := range items {
			seq, dup := st.book.assignItem(it)
			if dup {
				continue
			}
			it.Seq = seq
			batch = append(batch, it)
			if it.Kind == "text" && it.Role == "assistant" {
				_ = d.rt.PushSessionDelta(sid, it.Text)
			}
		}
		if len(batch) == 0 {
			continue
		}
		_ = d.rt.PushSessionItems(runtimesdk.SessionItemsEvent{
			SessionID: sid,
			Items:     batch,
			ToSeq:     batch[len(batch)-1].Seq,
		})
	}
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}
