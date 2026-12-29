package devices

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func seedHeldMessageForExpireTest(t *testing.T, d *Devices, store *heldMem, machine, sid, opID string, heldAt time.Time) int64 {
	t.Helper()
	op, created, err := store.HoldOperation(context.Background(), db.HeldOperation{
		Kind:      db.HeldKindMessage,
		MachineID: machine,
		SessionID: sid,
		OpID:      opID,
		SentAt:    heldAt,
		HeldAt:    heldAt,
		Call:      []byte(`{"params":{"text":"hello"}}`),
	})
	if err != nil || !created {
		t.Fatalf("HoldOperation(%s): created=%v err=%v", opID, created, err)
	}
	d.held.mu.Lock()
	d.held.loaded = true
	if d.held.rows == nil {
		d.held.rows = map[string][]*heldRow{}
	}
	d.held.rows[machine] = append(d.held.rows[machine], newHeldRow(op))
	d.held.mu.Unlock()
	return op.Seq
}

func TestHeldStartExpireSyncsFromStoreOnCASMiss(t *testing.T) {
	base := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)

	t.Run("deleted_in_store", func(t *testing.T) {
		store := newHeldMem()
		host := newHeldStartTestHost()
		cur := base
		var clockMu sync.Mutex
		now := func() time.Time { clockMu.Lock(); defer clockMu.Unlock(); return cur }
		d, _ := newHeldStartTestDevices(t, store, host, now)

		const opID = "81111111-1111-4111-8111-111111111111"
		if _, err := d.holdStart(context.Background(), makeHoldReq(opID, "already started elsewhere", true)); err != nil {
			t.Fatal(err)
		}
		store.mu.Lock()
		clear(store.rows)
		store.mu.Unlock()

		clockMu.Lock()
		cur = cur.Add(heldExpiry)
		clockMu.Unlock()
		d.heldStartExpire(context.Background())

		d.heldStarts.mu.Lock()
		remaining := len(d.heldStarts.rows["mac"])
		d.heldStarts.mu.Unlock()
		if remaining != 0 {
			t.Fatalf("deleted held start left %d zombie row(s) in memory", remaining)
		}
		host.mu.Lock()
		events := append([]proto.HeldStart(nil), host.events...)
		host.mu.Unlock()
		for _, ev := range events {
			if ev.OpID == opID && ev.Failure == db.HeldUnclear {
				t.Fatalf("broadcast fabricated HeldUnclear for deleted row: %+v", ev)
			}
		}
	})

	t.Run("revoked_signed_out_in_store", func(t *testing.T) {
		store := newHeldMem()
		host := newHeldStartTestHost()
		cur := base
		var clockMu sync.Mutex
		now := func() time.Time { clockMu.Lock(); defer clockMu.Unlock(); return cur }
		d, _ := newHeldStartTestDevices(t, store, host, now)

		const opID = "82222222-2222-4222-8222-222222222222"
		if _, err := d.holdStart(context.Background(), makeHoldReq(opID, "signed out in store", true)); err != nil {
			t.Fatal(err)
		}
		store.mu.Lock()
		for seq, op := range store.rows {
			op.State = db.HeldFailed
			op.Failure = db.HeldSignedOut
			store.rows[seq] = op
		}
		store.mu.Unlock()

		clockMu.Lock()
		cur = cur.Add(heldExpiry)
		clockMu.Unlock()
		d.heldStartExpire(context.Background())

		d.heldStarts.mu.Lock()
		rows := d.heldStarts.rows["mac"]
		if len(rows) != 1 {
			d.heldStarts.mu.Unlock()
			t.Fatalf("rows = %d, want 1", len(rows))
		}
		got := *rows[0]
		d.heldStarts.mu.Unlock()
		if got.State != db.HeldFailed || got.Failure != db.HeldSignedOut || got.busy {
			t.Fatalf("in-memory row = state:%q failure:%q busy:%v, want failed/signed_out/false", got.State, got.Failure, got.busy)
		}
	})

	t.Run("claimed_sending_in_store", func(t *testing.T) {
		store := newHeldMem()
		host := newHeldStartTestHost()
		cur := base
		var clockMu sync.Mutex
		now := func() time.Time { clockMu.Lock(); defer clockMu.Unlock(); return cur }
		d, _ := newHeldStartTestDevices(t, store, host, now)

		const opID = "83333333-3333-4333-8333-333333333333"
		if _, err := d.holdStart(context.Background(), makeHoldReq(opID, "sending in store", true)); err != nil {
			t.Fatal(err)
		}
		triedAt := base.Add(time.Hour)
		store.mu.Lock()
		for seq, op := range store.rows {
			op.State = db.HeldSending
			op.Attempts = 2
			op.TriedAt = triedAt
			store.rows[seq] = op
		}
		store.mu.Unlock()

		clockMu.Lock()
		cur = cur.Add(heldExpiry)
		clockMu.Unlock()
		d.heldStartExpire(context.Background())

		d.heldStarts.mu.Lock()
		rows := d.heldStarts.rows["mac"]
		if len(rows) != 1 {
			d.heldStarts.mu.Unlock()
			t.Fatalf("rows = %d, want 1", len(rows))
		}
		got := *rows[0]
		d.heldStarts.mu.Unlock()
		if !got.stale || got.staleOwn || got.Attempts != 2 || !got.TriedAt.Equal(triedAt) || got.busy {
			t.Fatalf("in-memory row after HeldSending CAS miss = stale:%v staleOwn:%v attempts:%d triedAt:%v busy:%v",
				got.stale, got.staleOwn, got.Attempts, got.TriedAt, got.busy)
		}
	})
}

func TestHeldExpireSyncsFromStoreOnCASMiss(t *testing.T) {
	base := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)

	newDev := func(t *testing.T, store *heldMem, cur *time.Time, mu *sync.Mutex) *Devices {
		t.Helper()
		d := New(Options{Store: store})
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(func() {
			cancel()
			d.workers.Wait()
		})
		d.held.mu.Lock()
		d.held.ctx = ctx
		d.held.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return *cur }
		d.held.mu.Unlock()
		return d
	}

	t.Run("deleted_in_store", func(t *testing.T) {
		store := newHeldMem()
		cur := base
		var clockMu sync.Mutex
		d := newDev(t, store, &cur, &clockMu)
		seq := seedHeldMessageForExpireTest(t, d, store, "mac", "sess-1", "op-del", base)

		store.mu.Lock()
		delete(store.rows, seq)
		store.mu.Unlock()

		clockMu.Lock()
		cur = base.Add(heldExpiry)
		clockMu.Unlock()
		d.heldExpire(context.Background())

		d.held.mu.Lock()
		remaining := len(d.held.rows["mac"])
		d.held.mu.Unlock()
		if remaining != 0 {
			t.Fatalf("deleted held message left %d zombie row(s) in memory", remaining)
		}
	})

	t.Run("revoked_signed_out_in_store", func(t *testing.T) {
		store := newHeldMem()
		cur := base
		var clockMu sync.Mutex
		d := newDev(t, store, &cur, &clockMu)
		seq := seedHeldMessageForExpireTest(t, d, store, "mac", "sess-1", "op-rev", base)

		store.mu.Lock()
		op := store.rows[seq]
		op.State = db.HeldFailed
		op.Failure = db.HeldSignedOut
		store.rows[seq] = op
		store.mu.Unlock()

		clockMu.Lock()
		cur = base.Add(heldExpiry)
		clockMu.Unlock()
		d.heldExpire(context.Background())

		d.held.mu.Lock()
		rows := d.held.rows["mac"]
		if len(rows) != 1 {
			d.held.mu.Unlock()
			t.Fatalf("rows = %d, want 1", len(rows))
		}
		got := *rows[0]
		d.held.mu.Unlock()
		if got.State != db.HeldFailed || got.Failure != db.HeldSignedOut || got.busy {
			t.Fatalf("got state:%q failure:%q busy:%v, want failed/signed_out/false", got.State, got.Failure, got.busy)
		}
	})

	t.Run("claimed_sending_in_store", func(t *testing.T) {
		store := newHeldMem()
		cur := base
		var clockMu sync.Mutex
		d := newDev(t, store, &cur, &clockMu)
		seq := seedHeldMessageForExpireTest(t, d, store, "mac", "sess-1", "op-send", base)
		triedAt := base.Add(2 * time.Hour)

		store.mu.Lock()
		op := store.rows[seq]
		op.State = db.HeldSending
		op.Attempts = 3
		op.TriedAt = triedAt
		store.rows[seq] = op
		store.mu.Unlock()

		clockMu.Lock()
		cur = base.Add(heldExpiry)
		clockMu.Unlock()
		d.heldExpire(context.Background())

		d.held.mu.Lock()
		rows := d.held.rows["mac"]
		if len(rows) != 1 {
			d.held.mu.Unlock()
			t.Fatalf("rows = %d, want 1", len(rows))
		}
		got := *rows[0]
		d.held.mu.Unlock()
		if !got.stale || got.staleOwn || got.Attempts != 3 || !got.TriedAt.Equal(triedAt) || got.busy {
			t.Fatalf("got stale:%v staleOwn:%v attempts:%d triedAt:%v busy:%v",
				got.stale, got.staleOwn, got.Attempts, got.TriedAt, got.busy)
		}
	})

	t.Run("renew_cas_miss_deleted", func(t *testing.T) {
		store := newHeldMem()
		cur := base
		var clockMu sync.Mutex
		d := newDev(t, store, &cur, &clockMu)
		// First message awaits owner so second message enters the renew path.
		seq1 := seedHeldMessageForExpireTest(t, d, store, "mac", "sess-1", "op-head", base)
		seq2 := seedHeldMessageForExpireTest(t, d, store, "mac", "sess-1", "op-tail", base)

		d.held.mu.Lock()
		d.held.rowLocked("mac", seq1).State = db.HeldFailed
		d.held.rowLocked("mac", seq1).Failure = db.HeldUnclear
		d.held.mu.Unlock()

		store.mu.Lock()
		delete(store.rows, seq2)
		store.mu.Unlock()

		clockMu.Lock()
		cur = base.Add(heldBlockedRenew)
		clockMu.Unlock()
		d.heldExpire(context.Background())

		d.held.mu.Lock()
		tail := d.held.rowLocked("mac", seq2)
		d.held.mu.Unlock()
		if tail != nil {
			t.Fatalf("deleted renewed row stayed in memory: %+v", *tail)
		}
	})
}

func TestRapidHeldExpireCASMissMatchesStoreState(t *testing.T) {
	base := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	rapid.Check(t, func(rt *rapid.T) {
		isStart := rapid.Bool().Draw(rt, "isStart")
		storeMode := rapid.IntRange(0, 5).Draw(rt, "storeMode")
		attempts := rapid.IntRange(1, 5).Draw(rt, "attempts")

		store := newHeldMem()
		host := newHeldStartTestHost()
		cur := base
		var clockMu sync.Mutex
		now := func() time.Time { clockMu.Lock(); defer clockMu.Unlock(); return cur }

		d := New(Options{Hub: host, Store: store})
		ctx, cancel := context.WithCancel(context.Background())
		defer func() {
			cancel()
			d.workers.Wait()
		}()
		d.held.mu.Lock()
		d.held.ctx = ctx
		d.held.now = now
		d.held.mu.Unlock()
		d.heldStarts.mu.Lock()
		d.heldStarts.ctx = ctx
		d.heldStarts.now = now
		d.heldStarts.mu.Unlock()
		m := newMachine(d, MachineConfig{ID: "mac", Name: "Studio Mac"})
		d.mu.Lock()
		d.entries = []*Machine{m}
		d.byID["mac"] = m
		d.mu.Unlock()
		if !d.heldStartLoad(ctx) {
			rt.Fatal("heldStartLoad failed")
		}

		var seq int64
		if isStart {
			opID := fmt.Sprintf("90000000-0000-4000-8000-%012d", attempts)
			if _, err := d.holdStart(ctx, makeHoldReq(opID, "rapid start", true)); err != nil {
				rt.Fatalf("holdStart: %v", err)
			}
			d.heldStarts.mu.Lock()
			seq = d.heldStarts.rows["mac"][0].Seq
			d.heldStarts.mu.Unlock()
		} else {
			seq = seedHeldMessageForExpireTest(t, d, store, "mac", "sess-1", "op-rapid", base)
		}

		triedAt := base.Add(30 * time.Minute)
		store.mu.Lock()
		switch storeMode {
		case 0: // still waiting -> normal expiry
		case 1: // deleted in store
			delete(store.rows, seq)
		case 2: // signed out in store
			op := store.rows[seq]
			op.State, op.Failure = db.HeldFailed, db.HeldSignedOut
			store.rows[seq] = op
		case 3: // refused in store
			op := store.rows[seq]
			op.State, op.Failure, op.Error = db.HeldFailed, db.HeldRefused, "denied"
			store.rows[seq] = op
		case 4: // sending in store
			op := store.rows[seq]
			op.State, op.Attempts, op.TriedAt = db.HeldSending, attempts, triedAt
			store.rows[seq] = op
		case 5: // store CAS misses (row deleted) AND follow-up lookup fails -> fallback unclear
			delete(store.rows, seq)
			store.lookupErr = errors.New("db read timeout")
		}
		store.mu.Unlock()

		clockMu.Lock()
		cur = base.Add(heldExpiry)
		clockMu.Unlock()

		if isStart {
			d.heldStartExpire(ctx)
		} else {
			d.heldExpire(ctx)
		}

		var exists, busy, stale bool
		var state, failure string
		var gotAttempts int
		if isStart {
			d.heldStarts.mu.Lock()
			if r := d.heldStarts.rowLocked("mac", seq); r != nil {
				exists, busy, stale, state, failure, gotAttempts = true, r.busy, r.stale, r.State, r.Failure, r.Attempts
			}
			d.heldStarts.mu.Unlock()
		} else {
			d.held.mu.Lock()
			if r := d.held.rowLocked("mac", seq); r != nil {
				exists, busy, stale, state, failure, gotAttempts = true, r.busy, r.stale, r.State, r.Failure, r.Attempts
			}
			d.held.mu.Unlock()
		}

		if busy {
			rt.Fatal("busy flag leaked after expire")
		}
		switch storeMode {
		case 0:
			if !exists || state != db.HeldFailed || failure != db.HeldExpired {
				rt.Fatalf("mode 0: exists=%v state=%q failure=%q", exists, state, failure)
			}
		case 1:
			if exists {
				rt.Fatalf("mode 1 (deleted): zombie row remained state=%q failure=%q", state, failure)
			}
		case 2:
			if !exists || state != db.HeldFailed || failure != db.HeldSignedOut {
				rt.Fatalf("mode 2 (signed_out): exists=%v state=%q failure=%q", exists, state, failure)
			}
		case 3:
			if !exists || state != db.HeldFailed || failure != db.HeldRefused {
				rt.Fatalf("mode 3 (refused): exists=%v state=%q failure=%q", exists, state, failure)
			}
		case 4:
			if !exists || !stale || state != db.HeldFailed || failure != db.HeldUnclear || gotAttempts != attempts {
				rt.Fatalf("mode 4 (sending): exists=%v stale=%v state=%q failure=%q attempts=%d/%d",
					exists, stale, state, failure, gotAttempts, attempts)
			}
		case 5:
			if !exists || state != db.HeldFailed || failure != db.HeldUnclear {
				rt.Fatalf("mode 5 (lookup error): exists=%v state=%q failure=%q", exists, state, failure)
			}
		}
	})
}
