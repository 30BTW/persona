package saved

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// Schedule another writer immediately before a CAS, or reject a generated number of writes.
type competingStarStore struct {
	starTestStore
	before func()
	reject int
}

func (s *competingStarStore) CompareSetting(ctx context.Context, key string, rev int64, next any) (bool, error) {
	if run := s.before; run != nil {
		s.before = nil
		run()
	}
	if s.reject > 0 {
		s.reject--
		return false, nil
	}
	return s.starTestStore.CompareSetting(ctx, key, rev, next)
}

// The oracle counts one snapshot per logical input, independently of the book's address matching.
// All words and times are the same. Some positions and even stable IDs repeat across chats.
func TestRapidStarredRelink(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ctx := t.Context()
		store := &competingStarStore{}
		book, _, _ := newStarTestBook(store)
		other, _, _ := newStarTestBook(store)
		at := time.UnixMilli(1793850008000).UTC()
		type input struct{ machine, session, old, current string }
		sources := []input{
			{"desk", "trip", "8#0", "first#0"},
			{"desk", "trip", "8#1", "first#1"},
			{"desk", "other", "8#0", "first#0"},
			{"other", "trip", "8#0", "first#0"},
		}
		lookup := func(_ context.Context, s StarSource) (proto.Item, error) {
			for _, src := range sources {
				if s.Machine == src.machine && s.Session == src.session && s.Item == src.old {
					return proto.Item{ID: src.current, PreviousID: proto.UserInputItemID(src.old), Role: "user", Kind: proto.KindText, TS: at, Seq: 8}, nil
				}
			}
			rt.Fatalf("unexpected lookup: %+v", s)
			return proto.Item{}, nil
		}
		type expected struct {
			id, address string
			saved       time.Time
		}
		live := map[int]expected{}
		add := func(i int, legacy, online bool) {
			src := sources[i]
			in := testStar(src.current)
			in.Machine, in.Session, in.Role, in.WrittenAt = src.machine, src.session, "user", &at
			if legacy {
				in.Item = src.old
			}
			book.h.original = lookup
			if !online {
				book.h.original = nil
			}
			got, err := book.add(ctx, in)
			if err != nil {
				rt.Fatal(err)
			}
			e, exists := live[i]
			if !exists {
				e = expected{got.ID, src.old, got.StarredAt}
			}
			if online {
				e.address = src.current
			}
			if got.ID == "" || got.ID != e.id {
				rt.Fatalf("input %d gained another star", i)
			}
			live[i] = e
		}
		remove := func(i int) {
			if e, ok := live[i]; ok {
				if _, err := other.remove(ctx, e.id); err != nil {
					rt.Fatal(err)
				}
				delete(live, i)
			}
		}
		read := func() starCollection {
			doc, err := loadStars(ctx, store)
			if err != nil {
				rt.Fatal(err)
			}
			return doc
		}
		check := func() {
			rows := read().Stars
			if len(rows) != len(live) {
				rt.Fatalf("got %d stars, want %d", len(rows), len(live))
			}
			for i, want := range live {
				found := 0
				for _, row := range rows {
					if row.ID != want.id {
						continue
					}
					found++
					if row.Machine != sources[i].machine || row.Session != sources[i].session || row.Item != want.address || !row.StarredAt.Equal(want.saved) {
						rt.Fatalf("input %d changed source or snapshot: %+v", i, row)
					}
				}
				if found != 1 {
					rt.Fatalf("input %d lost or duplicated", i)
				}
			}
		}
		for i := range sources {
			add(i, true, false)
		}
		steps := rapid.IntRange(8, 30).Draw(rt, "steps")
		for range steps {
			i := rapid.IntRange(0, len(sources)-1).Draw(rt, "input")
			op := rapid.SampledFrom([]string{"add", "retry", "remove", "legacy", "relink", "compete", "exhaust", "replay"}).Draw(rt, "operation")
			switch op {
			case "add", "retry":
				add(i, op == "retry", true)
			case "remove":
				remove(i)
			case "legacy":
				if _, ok := live[i]; !ok {
					add(i, true, false)
				}
			default:
				book.h.original = lookup
				doc := read()
				switch op {
				case "compete":
					store.before = func() { remove(i) }
				case "relink":
					store.reject = rapid.IntRange(1, 7).Draw(rt, "conflicts")
				case "exhaust":
					store.reject = 8
				}
				book.relink(ctx, &doc, "", "", true)
				store.before, store.reject = nil, 0
				if op != "exhaust" {
					for j, e := range live {
						e.address = sources[j].current
						live[j] = e
					}
				}
			}
			check()
		}
	})
}
