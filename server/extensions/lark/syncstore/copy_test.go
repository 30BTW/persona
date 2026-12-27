package syncstore

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/lark/syncread"
	"github.com/nwverse/persona/server/extensions/lark/syncrun"
	"github.com/nwverse/persona/server/extensions/lark/syncstore/syncstoretest"
)

var copyTime = time.Unix(1_000_000, 5000).UTC()

// oldSync gives a small sync, with values of several parts.
func oldSync(to Saved) error {
	var errs []error
	for i := range 5 {
		errs = append(errs, to.Cursor("primary~a", fmt.Sprintf("im:oc_%d", i), strings.Repeat(fmt.Sprint(i), 1+i*partBytes), copyTime),
			to.Index(syncread.IndexRecord{Key: fmt.Sprint("feishu_doc:", i), Kind: "doc", Revision: int64(i), Updated: copyTime}),
			to.Row(syncrun.Row{Seq: int64(10 + i), Kind: []syncrun.Kind{syncrun.Chat, syncrun.Doc}[i%2], CanonicalKey: "k", CreatedAt: copyTime.Add(time.Duration(i) * 3 * 24 * time.Hour),
				Payload: syncrun.RowPayload(fmt.Sprintf(`{"b":%d,"a":"%s"}`, i, strings.Repeat("x", i*partBytes)))}))
	}
	return errors.Join(append(errs, to.Seq(40))...)
}

// A sync that does not fit is refused by its size alone. The size is what storing it takes.
func TestSizeIsWhatFillStores(t *testing.T) {
	var size Size
	if err := errors.Join(oldSync(&size), size.Fits()); err != nil {
		t.Fatal(err)
	}
	hub := syncstoretest.New(Collections)
	if err := New(hub, func() time.Time { return copyTime }).Fill(t.Context(), oldSync); err != nil {
		t.Fatal(err)
	}
	stored := int64(0)
	for coll, records := range hub.Colls {
		if coll == stateColl { // a few bytes that Size leaves out
			continue
		}
		for key, r := range records {
			rec, err := decode(r)
			if err != nil {
				t.Fatal(err)
			}
			stored += int64(2*len(key) + len(rec.data))
		}
	}
	if stored != size.bytes {
		t.Fatalf("measured %d bytes, stored %d", size.bytes, stored)
	}

	// 1 GiB in all, less the room a run needs.
	row := syncrun.Row{Seq: 1, Kind: syncrun.Doc, CanonicalKey: "k", Payload: syncrun.RowPayload(`"` + strings.Repeat("x", 1<<20) + `"`)}
	size = Size{}
	for range 890 {
		if err := size.Row(row); err != nil {
			t.Fatal(err)
		}
	}
	if err := size.Fits(); err != nil {
		t.Fatalf("%d MiB: %v", size.bytes>>20, err)
	}
	for range 10 {
		if err := size.Row(row); err != nil {
			t.Fatal(err)
		}
	}
	if err := size.Fits(); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("%d MiB: %v", size.bytes>>20, err)
	}
	if err := size.Index(syncread.IndexRecord{Key: strings.Repeat("k", 193)}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("a key over the limit: %v", err)
	}
}

// Fill replaces what is there, whole or half filled, and goes on from the sequence it was given. Only documents of the
// last week are offered to the knowledge base again.
func TestFillStartsOverAndGoesOn(t *testing.T) {
	hub := syncstoretest.New(Collections)
	now := copyTime.Add(12 * 24 * time.Hour)
	s := New(hub, func() time.Time { return now })
	s.mostOps = 4
	if err := s.For("primary~b").Commit(t.Context(), map[string]string{"drive": "old"}, []syncread.IndexRecord{{Key: "old"}}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAccounts(t.Context(), []Account{{Key: "primary~b"}}, map[string]Run{"primary~b": {}}); err != nil {
		t.Fatal(err)
	}
	hub.Commits, hub.KillAt = 0, 9
	if err := s.Fill(t.Context(), oldSync); !errors.Is(err, syncstoretest.ErrKilled) {
		t.Fatal(err)
	}
	if n := len(hub.Colls[accountsColl]); n != 0 {
		t.Fatalf("%d accounts on a half filled store", n)
	}
	hub.KillAt = 0
	s = New(hub, func() time.Time { return now })
	if err := s.Fill(t.Context(), oldSync); err != nil {
		t.Fatal(err)
	}
	var want, got Digest
	if err := errors.Join(oldSync(&want), s.Read(t.Context(), &got)); err != nil || !got.Holds(&want) || got.rows != 5 {
		t.Fatalf("%s, want %s, %v", &got, &want, err)
	}
	if pushed, err := s.Pushed(t.Context()); err != nil || pushed != 11 { // the document of day 3, not that of day 9
		t.Fatalf("offers documents after %d, %v", pushed, err)
	}
	if err := s.For("b").Commit(t.Context(), nil, nil, []syncrun.Row{{Kind: syncrun.Doc, CanonicalKey: "new", Payload: syncrun.RowPayload(`{}`)}}); err != nil {
		t.Fatal(err)
	}
	if rows, err := s.OutboxAfter(t.Context(), syncrun.Doc, 40, 5); err != nil || len(rows) != 1 || rows[0].Seq != 41 {
		t.Fatalf("the next row is %+v, %v", rows, err)
	}
}

// Every difference shows, and only a difference: not the order, nor how the JSON is written.
func TestDigestSeesEveryDifference(t *testing.T) {
	src := []syncread.SourceRef{{Channel: "larksync", Binding: "b", SeenAt: copyTime}}
	index := syncread.IndexRecord{Key: "k", Kind: "doc", Revision: 2, BodyHash: "h", Updated: copyTime, Sources: src}
	row := syncrun.Row{Seq: 3, Kind: syncrun.Doc, CanonicalKey: "c", CreatedAt: copyTime, Payload: syncrun.RowPayload(`{"a":1,"b":[1.50,"x"]}`)}
	sum := func(change func(cursor *[3]string, at *time.Time, i *syncread.IndexRecord, r *syncrun.Row, last *int64), reversed bool) *Digest {
		c, at, i, r, last := [3]string{"b", "drive", "v"}, copyTime, index, row, int64(9)
		i.Sources = slices.Clone(src)
		change(&c, &at, &i, &r, &last)
		var d Digest
		adds := []func() error{func() error { return d.Cursor(c[0], c[1], c[2], at) }, func() error { return d.Index(i) }, func() error { return d.Row(r) }}
		if reversed {
			slices.Reverse(adds)
		}
		for _, add := range adds {
			if err := add(); err != nil {
				t.Fatal(err)
			}
		}
		_ = d.Seq(last)
		return &d
	}
	type (
		C = *[3]string
		T = *time.Time
		I = *syncread.IndexRecord
		R = *syncrun.Row
		L = *int64
	)
	want := sum(func(C, T, I, R, L) {}, false)
	for name, change := range map[string]func(C, T, I, R, L){
		"nothing":               func(C, T, I, R, L) {},
		"the JSON's writing":    func(_ C, _ T, _ I, r R, _ L) { r.Payload = syncrun.RowPayload(`{"b": [1.50, "\u0078"], "a": 1}`) },
		"the zone":              func(_ C, at T, _ I, _ R, _ L) { *at = at.In(time.FixedZone("", 3600)) },
		"a sequence further on": func(_ C, _ T, _ I, _ R, last L) { *last = 10 },
	} {
		if got := sum(change, true); !got.Holds(want) {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
	}
	for name, change := range map[string]func(C, T, I, R, L){
		"cursor":        func(c C, _ T, _ I, _ R, _ L) { c[2] = "w" },
		"cursor's time": func(_ C, at T, _ I, _ R, _ L) { *at = at.Add(time.Microsecond) },
		"key":           func(_ C, _ T, i I, _ R, _ L) { i.Key = "l" },
		"revision":      func(_ C, _ T, i I, _ R, _ L) { i.Revision++ },
		"hash":          func(_ C, _ T, i I, _ R, _ L) { i.BodyHash = "" },
		"source":        func(_ C, _ T, i I, _ R, _ L) { i.Sources[0].Binding = "c" },
		"sources":       func(_ C, _ T, i I, _ R, _ L) { i.Sources = nil },
		"sequence":      func(_ C, _ T, _ I, r R, _ L) { r.Seq++ },
		"kind":          func(_ C, _ T, _ I, r R, _ L) { r.Kind = syncrun.Chat },
		"payload":       func(_ C, _ T, _ I, r R, _ L) { r.Payload = syncrun.RowPayload(`{"a":1,"b":[1.5,"y"]}`) },
		"last sequence": func(_ C, _ T, _ I, _ R, last L) { *last = 8 },
	} {
		if got := sum(change, false); got.Holds(want) {
			t.Errorf("another %s goes unnoticed", name)
		}
	}
}
