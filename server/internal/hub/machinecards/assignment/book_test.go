package assignment

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

// bookFixture records the writes the Book makes and feeds preset roster facts.
// It decides nothing about ownership: the Book computes the filtered table.
type bookFixture struct {
	data        map[string]string
	readErr     error
	writes      []map[string]string
	writeErrors []error
	ctxErrors   []error
	configured  map[string]bool
	present     map[string]bool
}

func (f *bookFixture) Setting(_ context.Context, _ string, dst any) (bool, error) {
	if f.readErr != nil {
		return false, f.readErr
	}
	if len(f.data) == 0 {
		return false, nil
	}
	raw, err := json.Marshal(f.data)
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return false, err
	}
	return true, nil
}

func (f *bookFixture) PutSetting(ctx context.Context, _ string, value any) error {
	f.ctxErrors = append(f.ctxErrors, ctx.Err())
	next, _ := value.(map[string]string)
	copied := make(map[string]string, len(next))
	for k, v := range next {
		copied[k] = v
	}
	f.writes = append(f.writes, copied)
	i := len(f.writes) - 1
	if i < len(f.writeErrors) && f.writeErrors[i] != nil {
		return f.writeErrors[i]
	}
	return nil
}

func (f *bookFixture) Configured(mid string) bool { return f.configured[mid] }

func (f *bookFixture) Has(_ context.Context, id string) (has, sure bool) {
	v, ok := f.present[id]
	return v, ok
}

func TestBookReservationRollback(t *testing.T) {
	t.Run("first write failure never publishes", func(t *testing.T) {
		b := &Book{}
		f := &bookFixture{writeErrors: []error{errors.New("disk full")}}
		published := false
		err := b.ReserveAndPublish(context.Background(), f, "new", "m-1", func() error {
			published = true
			return nil
		})
		if err == nil {
			t.Fatal("first write failure succeeded")
		}
		if published {
			t.Fatal("publish ran before the reservation was persisted")
		}
		if b.Reservation("new") != "" {
			t.Fatal("reservation published memory despite a failed write")
		}
		if len(f.writes) != 1 {
			t.Fatalf("writes = %d, want 1", len(f.writes))
		}
	})

	t.Run("publish reads the reservation and rollback keeps the old table", func(t *testing.T) {
		b := &Book{owners: map[string]string{"keep": "m-old"}}
		f := &bookFixture{}
		var seen string
		publishErr := errors.New("config write failed")
		err := b.ReserveAndPublish(context.Background(), f, "new", "m-1", func() error {
			seen = b.Reservation("new")
			return publishErr
		})
		if !errors.Is(err, publishErr) {
			t.Fatalf("err = %v, want publish error", err)
		}
		if seen != "m-1" {
			t.Fatalf("publish saw reservation %q", seen)
		}
		if got := b.Reservation("new"); got != "" {
			t.Fatalf("reservation kept after successful rollback: %q", got)
		}
		if b.Reservation("keep") != "m-old" {
			t.Fatal("old ownership lost on rollback")
		}
		if len(f.writes) != 2 || f.writes[1]["keep"] != "m-old" {
			t.Fatalf("rollback did not write the full previous table: %v", f.writes)
		}
	})

	t.Run("cancelled publish context does not cancel the rollback write", func(t *testing.T) {
		b := &Book{owners: map[string]string{"keep": "m-old"}}
		f := &bookFixture{}
		ctx, cancel := context.WithCancel(context.Background())
		publishErr := errors.New("entry write failed")
		err := b.ReserveAndPublish(ctx, f, "new", "m-1", func() error {
			cancel()
			return publishErr
		})
		if !errors.Is(err, publishErr) {
			t.Fatalf("err = %v, want publish error", err)
		}
		if len(f.ctxErrors) != 2 {
			t.Fatalf("context observations = %d, want 2", len(f.ctxErrors))
		}
		if f.ctxErrors[0] != nil {
			t.Fatalf("reserve write saw cancelled context: %v", f.ctxErrors[0])
		}
		if f.ctxErrors[1] != nil {
			t.Fatalf("rollback write inherited cancellation: %v", f.ctxErrors[1])
		}
	})

	t.Run("failed rollback keeps the reservation and joins both errors", func(t *testing.T) {
		b := &Book{owners: map[string]string{"keep": "m-old"}}
		publishErr := errors.New("entry write failed")
		rollbackErr := errors.New("restore disk down")
		f := &bookFixture{writeErrors: []error{nil, rollbackErr}}
		err := b.ReserveAndPublish(context.Background(), f, "new", "m-1", func() error {
			return publishErr
		})
		if !errors.Is(err, publishErr) || !errors.Is(err, rollbackErr) {
			t.Fatalf("joined error does not contain both: %v", err)
		}
		if got := b.Reservation("new"); got != "m-1" {
			t.Fatalf("reservation = %q, want kept after rollback failure", got)
		}
		if b.Reservation("keep") != "m-old" {
			t.Fatal("old ownership lost after rollback failure")
		}
		if len(f.writes) != 2 {
			t.Fatalf("writes = %d, want reserve and rollback attempts", len(f.writes))
		}
	})
}

func TestBookRestoreAndDedicatedOwner(t *testing.T) {
	t.Run("missing entry, empty owner and known-absent manager are dropped", func(t *testing.T) {
		b := &Book{}
		f := &bookFixture{
			data: map[string]string{
				"gone-entry":  "m-1",
				"empty-owner": "",
				"removed-mgr": "m-gone",
				"unknown-mgr": "m-unknown",
				"kept":        "m-1",
			},
			configured: map[string]bool{"removed-mgr": true, "unknown-mgr": true, "kept": true},
			present:    map[string]bool{"m-gone": false, "m-unknown": true, "m-1": true},
		}
		cleanupErr, readErr := b.Restore(context.Background(), f, false, f)
		if readErr != nil || cleanupErr != nil {
			t.Fatalf("restore errors cleanup=%v read=%v", cleanupErr, readErr)
		}
		if !b.Ready() {
			t.Fatal("book not ready after successful restore")
		}
		if got := b.MachineIDs(); len(got) != 2 {
			t.Fatalf("ids = %v, want removed-mgr dropped and unknown-mgr kept", got)
		}
		if b.Reservation("removed-mgr") != "" || b.Reservation("unknown-mgr") != "m-unknown" || b.Reservation("kept") != "m-1" {
			t.Fatalf("filtered table: %v", b.MachineIDs())
		}
	})

	t.Run("custom carrier keeps explicit assistant ownership", func(t *testing.T) {
		for _, custom := range []bool{false, true} {
			b := &Book{}
			f := &bookFixture{
				data:       map[string]string{"box": "assistant"},
				configured: map[string]bool{"box": true},
				present:    map[string]bool{"assistant": true},
			}
			_, readErr := b.Restore(context.Background(), f, custom, f)
			if readErr != nil {
				t.Fatal(readErr)
			}
			got := b.Reservation("box")
			if custom && got != "assistant" {
				t.Fatalf("custom carrier: box = %q, want assistant kept", got)
			}
			if !custom && got != "" {
				t.Fatalf("default carrier: box = %q, want assistant dropped", got)
			}
		}
	})

	t.Run("cleanup failure still publishes and marks read", func(t *testing.T) {
		b := &Book{}
		cleanupErr := errors.New("cleanup write failed")
		f := &bookFixture{
			data:        map[string]string{"gone": "m-1"},
			configured:  map[string]bool{},
			writeErrors: []error{cleanupErr},
		}
		gotCleanup, readErr := b.Restore(context.Background(), f, false, f)
		if !errors.Is(gotCleanup, cleanupErr) {
			t.Fatalf("cleanup err = %v", gotCleanup)
		}
		if readErr != nil {
			t.Fatalf("readErr = %v, want nil", readErr)
		}
		if !b.Ready() {
			t.Fatal("book must be ready even when cleanup failed")
		}
		if b.Reservation("gone") != "" {
			t.Fatal("filtered table not published despite cleanup failure")
		}
	})

	t.Run("failed read keeps the old table; dedicated is unavailable; retry recovers", func(t *testing.T) {
		b := &Book{owners: map[string]string{"ordinary": "m-old", "dedicated": "m-old"}, read: true}
		f := &bookFixture{readErr: errors.New("database restarting")}
		if _, err := b.Restore(context.Background(), f, false, f); err == nil {
			t.Fatal("failed read did not return its error")
		}
		if b.Ready() {
			t.Fatal("book still ready after failed read")
		}
		if got := b.Reservation("ordinary"); got != "m-old" {
			t.Fatalf("old table replaced on read failure: %q", got)
		}
		if owner, known := b.ForEntry("ordinary", "carrier", false); owner != "m-old" || !known {
			t.Fatalf("ordinary owner = %q known=%v", owner, known)
		}
		if owner, known := b.ForEntry("dedicated", "carrier", true); owner != Unavailable || known {
			t.Fatalf("dedicated owner = %q known=%v, want unavailable", owner, known)
		}
		if owner, known := b.ForEntry("unknown-new", "carrier", true); owner != Unavailable || known {
			t.Fatalf("unrecorded dedicated = %q known=%v", owner, known)
		}

		f.readErr = nil
		f.data = map[string]string{"ordinary": "m-new", "dedicated": "m-new"}
		f.configured = map[string]bool{"ordinary": true, "dedicated": true}
		f.present = map[string]bool{"m-new": true}
		if _, err := b.Restore(context.Background(), f, false, f); err != nil {
			t.Fatal(err)
		}
		if !b.Ready() {
			t.Fatal("retry did not mark the book read")
		}
		if owner, _ := b.ForEntry("dedicated", "carrier", true); owner != "m-new" {
			t.Fatalf("dedicated not recovered: %q", owner)
		}
	})
}

func TestBookForgetRemovedWritesWithoutKey(t *testing.T) {
	f := &bookFixture{
		data:       map[string]string{"gone": "m-1", "keep": "m-2"},
		configured: map[string]bool{"gone": true, "keep": true},
		present:    map[string]bool{"m-1": true, "m-2": true},
	}
	b := &Book{}
	if _, err := b.Restore(context.Background(), f, false, f); err != nil {
		t.Fatal(err)
	}
	if err := b.ForgetRemoved(context.Background(), f, "gone"); err != nil {
		t.Fatal(err)
	}
	if len(f.writes) != 1 {
		t.Fatalf("writes = %d, want exactly 1", len(f.writes))
	}
	if _, ok := f.writes[0]["gone"]; ok {
		t.Fatal("removed id was still written")
	}
	if f.writes[0]["keep"] != "m-2" {
		t.Fatalf("other owner lost in write: %v", f.writes[0])
	}
	if b.Reservation("gone") != "" {
		t.Fatal("removed id remained in memory")
	}
	if b.Reservation("keep") != "m-2" {
		t.Fatal("other owner lost in memory")
	}

	// An absent key writes nothing.
	if err := b.ForgetRemoved(context.Background(), f, "absent"); err != nil {
		t.Fatal(err)
	}
	if len(f.writes) != 1 {
		t.Fatalf("absent key wrote again: %d writes", len(f.writes))
	}
}

func TestBookTransfersKeepOtherOwners(t *testing.T) {
	ctx := context.Background()
	b := &Book{}
	if err := b.Transfer(ctx, nil, "a", "m-a", "carrier"); err != nil {
		t.Fatal(err)
	}
	if err := b.Transfer(ctx, nil, "b", "m-b", "carrier"); err != nil {
		t.Fatal(err)
	}
	if err := b.Transfer(ctx, nil, "a", "carrier", "carrier"); err != nil {
		t.Fatal(err)
	}
	if got := b.Reservation("a"); got != "" {
		t.Fatalf("a not handed to carrier: %q", got)
	}
	if got := b.Reservation("b"); got != "m-b" {
		t.Fatalf("second machine lost: %q", got)
	}
	ids := b.MachineIDs()
	if len(ids) != 1 || ids[0] != "b" {
		t.Fatalf("MachineIDs = %v", ids)
	}
	ids[0] = "mutated"
	if got := b.MachineIDs(); len(got) != 1 || got[0] != "b" {
		t.Fatalf("MachineIDs aliases internal state: %v", got)
	}
	of := b.MachinesOf("m-b")
	if len(of) != 1 || of[0] != "b" {
		t.Fatalf("MachinesOf = %v", of)
	}
	of[0] = "mutated"
	if got := b.MachinesOf("m-b"); len(got) != 1 || got[0] != "b" {
		t.Fatalf("MachinesOf aliases internal state: %v", got)
	}

	t.Run("unread ForgetRemoved writes nothing", func(t *testing.T) {
		unread := &Book{}
		f := &bookFixture{}
		if err := unread.ForgetRemoved(ctx, f, "b"); err != nil {
			t.Fatal(err)
		}
		if len(f.writes) != 0 {
			t.Fatalf("unread forget wrote %d times", len(f.writes))
		}
	})

	t.Run("miss HandToKeeper writes nothing", func(t *testing.T) {
		ready := &Book{read: true, owners: map[string]string{"b": "m-b"}}
		f := &bookFixture{}
		if err := ready.HandToKeeper(ctx, f, []string{"absent"}); err != nil {
			t.Fatal(err)
		}
		if len(f.writes) != 0 {
			t.Fatalf("missed handover wrote %d times", len(f.writes))
		}
		if err := ready.HandToKeeper(ctx, f, []string{"b"}); err != nil {
			t.Fatal(err)
		}
		if len(f.writes) != 1 || len(f.writes[0]) != 0 {
			t.Fatalf("handover write = %v", f.writes)
		}
		if ready.Reservation("b") != "" {
			t.Fatal("b still owned after handover")
		}
	})

	t.Run("ReleaseDedicated write failure keeps the reservation", func(t *testing.T) {
		rel := &Book{read: true, owners: map[string]string{"d": "m-x"}}
		releaseErr := errors.New("write down")
		f := &bookFixture{writeErrors: []error{releaseErr}}
		if err := rel.ReleaseDedicated(ctx, f, "d"); !errors.Is(err, releaseErr) {
			t.Fatalf("err = %v", err)
		}
		if got := rel.Reservation("d"); got != "m-x" {
			t.Fatalf("reservation = %q after failed release", got)
		}
	})
}
