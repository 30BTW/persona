package db

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/larksyncwire"
)

// kept is a sync's whole state in memory, as text for comparing.
type kept struct {
	lines []string
	last  int64
	fail  error // Seq ends with it
	give  []func(larksyncwire.Saved) error
}

func (k *kept) add(give func(larksyncwire.Saved) error, format string, args ...any) error {
	k.lines, k.give = append(k.lines, fmt.Sprintf(format, args...)), append(k.give, give)
	return nil
}

func (k *kept) Cursor(b, r, v string, at time.Time) error {
	return k.add(func(to larksyncwire.Saved) error { return to.Cursor(b, r, v, at) }, "cursor %s %s %s %s", b, r, v, at)
}

func (k *kept) Index(r larksyncwire.IndexRecord) error {
	return k.add(func(to larksyncwire.Saved) error { return to.Index(r) }, "index %+v", r)
}

func (k *kept) Row(o larksyncwire.OutboxRow) error {
	return k.add(func(to larksyncwire.Saved) error { return to.Row(o) }, "row %d %s %s %s %s", o.Seq, o.Kind, o.CanonicalKey, o.Payload, o.CreatedAt)
}

func (k *kept) Seq(last int64) error { k.last = last; return k.fail }

func (k *kept) replay(to larksyncwire.Saved) error {
	for _, give := range k.give {
		if err := give(to); err != nil {
			return err
		}
	}
	return to.Seq(k.last)
}

func (k *kept) text() string { slices.Sort(k.lines); return strings.Join(k.lines, "\n") }

func readKept(t *testing.T, d *DB) *kept {
	t.Helper()
	k := &kept{}
	if err := d.ReadLarkSync(t.Context(), k); err != nil {
		t.Fatal(err)
	}
	return k
}

// savedExtension is the column as it is, whoever has the sync.
func savedExtension(t *testing.T, d *DB) (id string) {
	t.Helper()
	if err := d.pool.QueryRow(t.Context(), `SELECT extension_id FROM capability_owners WHERE capability = $1`, larksyncwire.CapabilitySync).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func commitDoc(ctx context.Context, d *DB, held capabilitywire.Tenure, key string) error {
	return d.CommitLarkSyncRun(ctx, held, "b", map[string]string{"drive": key}, []larksyncwire.IndexRecord{{Key: key, Kind: "doc", Revision: 1,
		Sources: []larksyncwire.SourceRef{{Channel: "larksync", Binding: "b"}}}},
		[]LarkSyncOutbox{{Kind: LarkSyncDoc, CanonicalKey: key, Payload: larksyncwire.OutboxPayload(`{"n": 1}`)}})
}

// The tables go out and come back whole with the owner, or stay as they were with the owner they had.
func TestLarkSyncChangesHandsWithItsTables(t *testing.T) {
	d, ctx := openSyncTables(t), t.Context()
	first := capabilitywire.FirstTenure()
	if err := commitDoc(ctx, d, first, "one"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.TakeBackLarkSync(ctx, first, (&kept{}).replay, &kept{}); !errors.Is(err, capabilitywire.ErrNotOwner) {
		t.Fatalf("taken back from itself: %v", err)
	}
	refused := errors.New("not what was copied")
	if _, err := d.HandOverLarkSync(ctx, first, "example", &kept{fail: refused}); !errors.Is(err, refused) {
		t.Fatalf("a check that refuses: %v", err)
	}
	if _, err := d.HandOverLarkSync(ctx, first, "", &kept{}); !errors.Is(err, larksyncwire.ErrNoSuccessor) {
		t.Fatalf("handed over to nobody: %v", err)
	}
	if now, err := d.LarkSyncTenure(ctx); err != nil || now != first || savedExtension(t, d) != "" {
		t.Fatalf("after it %+v, %v", now, err)
	}
	if err := commitDoc(ctx, d, first, "two"); err != nil {
		t.Fatalf("the built-in does not go on: %v", err)
	}
	seen := &kept{}
	theirs, err := d.HandOverLarkSync(ctx, first, "example", seen)
	if err != nil || theirs != (capabilitywire.Tenure{Owner: capabilitywire.OwnerExtension, Generation: 2, Extension: "example"}) || savedExtension(t, d) != "example" {
		t.Fatalf("%+v, %v", theirs, err)
	}
	if seen.text() != readKept(t, d).text() || len(seen.lines) != 5 {
		t.Fatalf("the check was given\n%s", seen.text())
	}
	if err := commitDoc(ctx, d, first, "late"); !errors.Is(err, capabilitywire.ErrNotOwner) {
		t.Fatalf("a run of the built-in after it: %v", err)
	}
	if _, err := d.HandOverLarkSync(ctx, first, "example", &kept{}); !errors.Is(err, capabilitywire.ErrNotOwner) {
		t.Fatalf("handed over twice: %v", err)
	}

	// What the extension brings back: other content, and a sequence far on.
	back := &kept{last: 900}
	at := time.Date(2026, 12, 27, 1, 2, 3, 4000, time.UTC)
	_ = back.Cursor("b", "wiki", "w", at)
	_ = back.Index(larksyncwire.IndexRecord{Key: "three", Kind: "doc", Revision: 4, BodyHash: "h", Updated: at, Sources: []larksyncwire.SourceRef{}})
	_ = back.Row(larksyncwire.OutboxRow{Seq: 77, Kind: LarkSyncChat, CanonicalKey: "chat:c", Payload: larksyncwire.OutboxPayload(`{"a": "b"}`), CreatedAt: at})
	frozen := readKept(t, d)
	for name, try := range map[string]func() error{
		"the storage ends midway": func() error {
			_, err := d.TakeBackLarkSync(ctx, theirs, func(to larksyncwire.Saved) error {
				return errors.Join(back.give[0](to), refused)
			}, &kept{})
			return err
		},
		"the check refuses": func() error {
			_, err := d.TakeBackLarkSync(ctx, theirs, back.replay, &kept{fail: refused})
			return err
		},
	} {
		if err := try(); !errors.Is(err, refused) {
			t.Fatalf("%s: %v", name, err)
		}
		if now, err := d.LarkSyncTenure(ctx); err != nil || now != theirs || savedExtension(t, d) != "example" || readKept(t, d).text() != frozen.text() {
			t.Fatalf("%s: owner %+v, %v, tables\n%s", name, now, err, readKept(t, d).text())
		}
	}
	for _, held := range []capabilitywire.Tenure{first, {Owner: capabilitywire.OwnerExtension, Generation: 1}, {Owner: capabilitywire.OwnerExtension, Generation: 3}} {
		if _, err := d.TakeBackLarkSync(ctx, held, back.replay, &kept{}); !errors.Is(err, capabilitywire.ErrNotOwner) {
			t.Fatalf("taken back under %+v: %v", held, err)
		}
	}
	ours, err := d.TakeBackLarkSync(ctx, theirs, back.replay, &kept{})
	if err != nil || ours != (capabilitywire.Tenure{Owner: capabilitywire.OwnerBuiltin, Generation: 3}) || savedExtension(t, d) != "" {
		t.Fatalf("%+v, %v", ours, err)
	}
	if got := readKept(t, d); got.text() != back.text() || got.last != 900 {
		t.Fatalf("to %d\n%s\nwant\n%s", got.last, got.text(), back.text())
	}
	if err := commitDoc(ctx, d, first, "late"); !errors.Is(err, capabilitywire.ErrNotOwner) {
		t.Fatalf("a run from before both changes: %v", err)
	}
	if err := commitDoc(ctx, d, ours, "four"); err != nil {
		t.Fatal(err)
	}
	if rows, err := d.LarkSyncOutboxAfter(ctx, LarkSyncDoc, 900, 10); err != nil || len(rows) != 1 || rows[0].Seq != 901 {
		t.Fatalf("the next row is %+v, %v; the knowledge base has read to 900", rows, err)
	}
}

// The sequence goes on after the last one either side gave out, whether or not the tables ever gave one: a sequence that
// was never used reads as 1 too.
func TestLarkSyncTakesBackASequenceOfAnyLength(t *testing.T) {
	d, ctx := openSyncTables(t), context.Background()
	takeBack := func(t rapid.TB, ours, theirs int64) {
		t.Helper()
		if _, err := d.pool.Exec(ctx, `TRUNCATE capability_owners, lark_sync_cursors, lark_sync_index, lark_sync_outbox RESTART IDENTITY`); err != nil {
			t.Fatal(err)
		}
		held := capabilitywire.FirstTenure()
		for i := range ours {
			if err := commitDoc(ctx, d, held, fmt.Sprint("ours", i)); err != nil {
				t.Fatal(err)
			}
		}
		before := &kept{}
		held, err := d.HandOverLarkSync(ctx, held, "example", before)
		if err != nil || before.last != ours {
			t.Fatalf("handed over at %d, want %d, %v", before.last, ours, err)
		}
		back := &kept{last: theirs}
		if theirs > 0 {
			_ = back.Row(larksyncwire.OutboxRow{Seq: theirs, Kind: LarkSyncDoc, CanonicalKey: "theirs", Payload: larksyncwire.OutboxPayload(`{}`), CreatedAt: time.Unix(5, 0).UTC()})
		}
		after := &kept{}
		if held, err = d.TakeBackLarkSync(ctx, held, back.replay, after); err != nil {
			t.Fatalf("the tables gave out %d, the extension %d: %v", ours, theirs, err)
		}
		if want := max(ours, theirs); after.last != want {
			t.Fatalf("the tables gave out %d, the extension %d: the sequence is at %d", ours, theirs, after.last)
		}
		if err := commitDoc(ctx, d, held, "next"); err != nil {
			t.Fatal(err)
		}
		rows, err := d.LarkSyncOutboxAfter(ctx, LarkSyncDoc, max(ours, theirs), 10)
		if err != nil || len(rows) != 1 || rows[0].Seq != max(ours, theirs)+1 {
			t.Fatalf("the tables gave out %d, the extension %d: next come %+v, %v", ours, theirs, rows, err)
		}
	}
	t.Run("the first one is the extension's", func(t *testing.T) { takeBack(t, 0, 1) })
	t.Run("nobody gave one out", func(t *testing.T) { takeBack(t, 0, 0) })
	t.Run("any", func(t *testing.T) {
		rapid.Check(t, func(t *rapid.T) {
			takeBack(t, rapid.Int64Range(0, 3).Draw(t, "ours"), rapid.Int64Range(0, 4).Draw(t, "theirs"))
		})
	})
}
