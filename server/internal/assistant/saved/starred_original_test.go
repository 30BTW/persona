package saved

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestStarredExactNumericInputCanChangeFallbackTime(t *testing.T) {
	store := &starTestStore{}
	b, _, _ := newStarTestBook(store)
	old := testStar("8#0")
	at := time.UnixMilli(1793850008000).UTC()
	old.Role, old.WrittenAt = "user", &at
	old.InputGeneration = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	first, err := b.add(t.Context(), old)
	if err != nil {
		t.Fatal(err)
	}
	// A runtime without per-entry times can reparse the same item with the file's newer mtime.
	later := at.Add(time.Minute)
	b.h.original = func(context.Context, StarSource) (proto.Item, error) {
		return proto.Item{ID: old.Item, Seq: 8, TS: later, Role: "user", Kind: proto.KindText}, nil
	}
	old.WrittenAt = &later
	retry, err := b.add(t.Context(), old)
	if err != nil || retry.ID != first.ID || !retry.WrittenAt.Equal(at) || store.revision != 1 {
		t.Fatalf("retry changed an exact source: %v (revision %d)", err, store.revision)
	}
	old.InputGeneration = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	old.Text = "A different message now occupies this slot"
	replacement, err := b.add(t.Context(), old)
	if err != nil || replacement.ID == first.ID || store.revision != 2 {
		t.Fatalf("a reused slot suppressed an independent star: %v", err)
	}
}

func TestNumericInputGenerations(t *testing.T) {
	store := &starTestStore{}
	b, mux, _ := newStarTestBook(store)
	at := time.UnixMilli(1793850008000).UTC()
	later := at.Add(time.Minute)
	in := testStar("8#0")
	in.Role, in.WrittenAt, in.Seq = "user", &at, 8
	in.Text = strings.Repeat("🧭", StarTextMax) + "a"
	post := func() Star {
		raw, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		var response struct{ Star Star }
		doStar(t, mux, "POST", "", "full", string(raw), 200, &response)
		return response.Star
	}
	legacy := post()
	in.WrittenAt = &later
	second := post()
	if second.ID == legacy.ID || post().ID != second.ID {
		t.Fatal("unverified change of time merged two snapshots or lost a retry")
	}
	in.InputGeneration = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	first := post()
	in.WrittenAt = nil
	if first.ID == second.ID || post().ID != first.ID || first.Omitted != 1 || len([]rune(first.Text)) != StarTextMax {
		t.Fatal("verified numeric retry changed its bounded snapshot")
	}
	in.InputGeneration = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	sameWords := post()
	in.Text = strings.Repeat("🧭", StarTextMax) + "b"
	in.InputGeneration = "cccccccccccccccccccccccccccccccc"
	samePrefix := post()
	if sameWords.ID == first.ID || samePrefix.ID == sameWords.ID || post().ID != samePrefix.ID || store.revision != 5 {
		t.Fatal("a new generation lost its own save")
	}
	var index struct{ Refs []starRef }
	doStar(t, mux, "GET", "?index=1", "full", "", 200, &index)
	if len(index.Refs) != 5 || index.Refs[0].InputGeneration != in.InputGeneration ||
		index.Refs[3].WrittenAt == nil || !index.Refs[3].WrittenAt.Equal(later) {
		t.Fatal("compact index lost the distinction between snapshots")
	}
	if _, err := b.remove(t.Context(), sameWords.ID); err != nil || post().ID != samePrefix.ID {
		t.Fatal("removing a snapshot affected another generation")
	}
	in.InputGeneration = ""
	if post().ID == post().ID {
		t.Fatal("two undated inputs without evidence were silently collapsed")
	}
}

func TestStarredFormerInput(t *testing.T) {
	for _, first := range []string{"index", "repeat old add", "add by stable id"} {
		t.Run(first, func(t *testing.T) {
			ctx := t.Context()
			store := &starTestStore{}
			b, mux, _ := newStarTestBook(store)
			at := time.UnixMilli(1793850008000).UTC()
			old := testStar("8#0")
			old.Role, old.WrittenAt, old.Text = "user", &at, "Train"
			original, err := b.add(ctx, old)
			if err != nil {
				t.Fatal(err)
			}
			now := old
			now.Item, now.Seq = "orca-msg-YW5zd2Vy#0", 8
			b.h.original = func(_ context.Context, source StarSource) (proto.Item, error) {
				if source != old.StarSource {
					t.Fatalf("read unrelated source: %+v", source)
				}
				return proto.Item{ID: now.Item, PreviousID: "8#0", Seq: 8, TS: at, Role: "user", Kind: proto.KindText}, nil
			}
			var index struct{ Refs []starRef }
			switch first {
			case "index":
				doStar(t, mux, "GET", "?index=1", "full", "", 200, &index)
				if len(index.Refs) != 1 || index.Refs[0].ID != original.ID || index.Refs[0].Item != now.Item {
					t.Fatalf("wrong index: %+v", index)
				}
			case "repeat old add":
				if got, err := b.add(ctx, old); err != nil || got.ID != original.ID {
					t.Fatalf("old retry: %+v %v", got, err)
				}
			case "add by stable id":
				if got, err := b.add(ctx, now); err != nil || got.ID != original.ID {
					t.Fatalf("new retry: %+v %v", got, err)
				}
			}

			// A restart and a later move must keep the same source even without the node.
			fresh, routes, _ := newStarTestBook(store)
			later := at.Add(time.Second)
			moved := now
			moved.Seq, moved.WrittenAt, moved.Text = 10, &later, "Edited"
			for _, in := range []StarInput{moved, old, now} {
				got, err := fresh.add(ctx, in)
				if err != nil || got.ID != original.ID || got.Item != now.Item || got.Text != old.Text || !got.StarredAt.Equal(original.StarredAt) {
					t.Fatalf("lost original: %+v %v", got, err)
				}
			}
			var list struct{ Stars []Star }
			doStar(t, routes, "GET", "", "read", "", 200, &list)
			if len(list.Stars) != 1 || list.Stars[0].Item != now.Item {
				t.Fatalf("replayed snapshots: %+v", list)
			}
			removed, err := fresh.remove(ctx, original.ID)
			if err != nil || removed == nil || removed.Item != now.Item {
				t.Fatalf("remove: %+v %v", removed, err)
			}
			restored, err := fresh.add(ctx, removed.StarInput)
			if err != nil || restored.ID == original.ID || restored.Item != now.Item || restored.Text != old.Text {
				t.Fatalf("undo: %+v %v", restored, err)
			}
		})
	}
}

func TestStarredFormerInputRequiresExactSource(t *testing.T) {
	store := &starTestStore{}
	b, mux, _ := newStarTestBook(store)
	at := time.UnixMilli(1793850008000).UTC()
	old := testStar("8#0")
	old.Role, old.WrittenAt, old.Text = "user", &at, "Train"
	for _, part := range []string{"same", "block", "session", "machine", "same words", "no time"} {
		in := old
		switch part {
		case "block":
			in.Item = "8#1"
		case "session":
			in.Session = "other"
		case "machine":
			in.Machine = "other"
		case "same words":
			in.Item = "12#0"
		case "no time":
			in.Item = "13#0"
			in.WrittenAt = nil
		}
		if _, err := b.add(t.Context(), in); err != nil {
			t.Fatal(err)
		}
	}
	const stable = "orca-msg-YW5zd2Vy#0"
	b.h.original = func(_ context.Context, s StarSource) (proto.Item, error) {
		if s.Session != old.Session || s.Machine != old.Machine || s.Item == "13#0" {
			t.Fatal("read outside scope or without evidence")
		}
		if s.Item == "12#0" {
			return proto.Item{}, errors.New("offline")
		}
		return proto.Item{ID: stable, PreviousID: "8#0", Seq: 8, TS: at.Add(time.Second), Role: "user", Kind: proto.KindText}, nil
	}
	var index struct{ Refs []starRef }
	doStar(t, mux, "GET", "?session=laptop%2Freview&index=1", "full", "", 200, &index)
	if len(index.Refs) != 4 || store.revision != 6 {
		t.Fatalf("unverified originals changed: %+v", index)
	}
	for _, ref := range index.Refs {
		if ref.Item == stable {
			t.Fatal("replacement captured a legacy star")
		}
	}
	// Read-only callers see confirmed aliases without writing. A block with the same time is independent.
	b.h.original = func(_ context.Context, s StarSource) (proto.Item, error) {
		return proto.Item{ID: stable, PreviousID: "8#0", Seq: 8, TS: at, Role: "user", Kind: proto.KindText}, nil
	}
	doStar(t, mux, "GET", "?session=laptop%2Freview&index=1", "read", "", 200, &index)
	if len(index.Refs) != 4 || index.Refs[3].Item != stable || index.Refs[2].Item != "8#1" || store.revision != 6 {
		t.Fatalf("unrelated or read-only mutation: %+v", index)
	}
	in := old
	in.Item = "orca-msg-b3RoZXI#0"
	if _, err := b.add(t.Context(), in); err != nil || store.revision != 7 {
		t.Fatalf("a different id with identical words was lost: %v", err)
	}
}

func TestStarredRemoveDuringRelink(t *testing.T) {
	store := &starTestStore{}
	b, mux, _ := newStarTestBook(store)
	at := time.UnixMilli(1793850008000).UTC()
	in := testStar("8#0")
	in.Role, in.WrittenAt = "user", &at
	saved, err := b.add(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	b.h.original = func(ctx context.Context, s StarSource) (proto.Item, error) {
		if _, err := b.remove(ctx, saved.ID); err != nil {
			t.Fatal(err)
		}
		return proto.Item{ID: "orca-msg-YW5zd2Vy#0", PreviousID: "8#0", Seq: 8, TS: at, Role: "user", Kind: proto.KindText}, nil
	}
	var index struct{ Refs []starRef }
	doStar(t, mux, "GET", "?index=1", "full", "", 200, &index)
	if len(index.Refs) != 0 || store.revision != 2 {
		t.Fatal("a late original read resurrected a removed star")
	}
}

func TestStarredBothAddressesAlreadySaved(t *testing.T) {
	store := &starTestStore{}
	b, mux, _ := newStarTestBook(store)
	at := time.UnixMilli(1793850008000).UTC()
	old := testStar("8#0")
	old.Role, old.WrittenAt = "user", &at
	stable := old
	stable.Item = "orca-msg-YW5zd2Vy#0"
	first, err := b.add(t.Context(), stable)
	if err != nil {
		t.Fatal(err)
	}
	second, err := b.add(t.Context(), old)
	if err != nil {
		t.Fatal(err)
	}
	b.h.original = func(context.Context, StarSource) (proto.Item, error) {
		return proto.Item{ID: stable.Item, PreviousID: "8#0", Seq: 8, TS: at, Role: "user", Kind: proto.KindText}, nil
	}
	var index struct{ Refs []starRef }
	doStar(t, mux, "GET", "?index=1", "full", "", 200, &index)
	if len(index.Refs) != 2 || index.Refs[0].Item != old.Item || index.Refs[1].Item != stable.Item || store.revision != 2 {
		t.Fatalf("lost independently saved snapshots: %+v", index)
	}
	if got, err := b.add(t.Context(), stable); err != nil || got.ID != first.ID || got.ID == second.ID {
		t.Fatalf("unexpected duplicate: %+v, %v", got, err)
	}
}
