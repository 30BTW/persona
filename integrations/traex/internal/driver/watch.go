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
	rows := make([]runtimesdk.SessionRow, 0, len(sessions))
	for _, s := range sessions {
		status := "offline"
		if s.ActiveWriter {
			status = "working"
		}
		rows = append(rows, runtimesdk.SessionRow{
			SessionID:  s.ID,
			Title:      s.Title,
			CWD:        s.CWD,
			Status:     status,
			Agent:      "traex",
			AgentLabel: "TRAE CLI",
			Model:      s.Model,
			UpdatedAt:  formatTime(s.UpdatedAt),
			StartedAt:  formatTime(s.StartedAt),
			LastText:   s.LastText,
			Rev:        s.Size,
			Launcher:   "traex",
		})
	}
	if _, err := d.rt.PushSessions(rows, nil); err != nil {
		// Transient disconnects are retried by the SDK client.
		_ = err
	}
	d.tailDisk(ctx, sessions)
}

// tailDisk initializes cursors for newly seen disk sessions and then reads
// only lines appended since the last committed offset. A half-written trailing
// line is parked by the rollout reader and never advances the cursor.
func (d *Driver) tailDisk(ctx context.Context, sessions []traexstore.Session) {
	for _, s := range sessions {
		if ctx.Err() != nil {
			return
		}
		id := s.ID
		d.mu.Lock()
		st := d.sessions[id]
		if st == nil {
			st = &sessionState{ID: id, AppThread: id}
			d.sessions[id] = st
		}
		offset, seq, seeded := st.cursor, st.readSeq, st.cursorSeeded
		d.mu.Unlock()

		if !seeded {
			off, sq, err := d.store.CurrentCursor(id)
			if err != nil {
				continue
			}
			d.mu.Lock()
			if cur := d.sessions[id]; cur != nil && !cur.cursorSeeded {
				cur.cursor, cur.readSeq, cur.cursorSeeded = off, sq, true
			}
			d.mu.Unlock()
			continue
		}

		items, next, partial, err := d.store.Tail(id, offset, seq+1)
		if err != nil || partial {
			continue
		}
		d.mu.Lock()
		if cur := d.sessions[id]; cur != nil {
			cur.cursor = next
			if len(items) > 0 {
				cur.readSeq = items[len(items)-1].Seq
			}
		}
		d.mu.Unlock()

		if len(items) == 0 {
			continue
		}
		_ = d.rt.PushSessionItems(runtimesdk.SessionItemsEvent{
			SessionID: id,
			Items:     items,
			ToSeq:     items[len(items)-1].Seq,
		})
		for _, it := range items {
			if it.Kind == "text" && it.Role == "assistant" {
				_ = d.rt.PushSessionDelta(id, it.Text)
			}
		}
	}
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}
