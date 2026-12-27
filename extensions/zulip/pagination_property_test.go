package main

import (
	"math/rand"
	"testing"
)

func TestMessagePageStateProperty(t *testing.T) {
	rng := rand.New(rand.NewSource(877083649477))
	const trials = 1000

	advanced := 0
	capped := 0
	wrongMode := 0
	for range trials {
		pages := rng.Intn(maxMessagePages + 2)
		anchor := int64(rng.Intn(1000) + 1)
		st := pageState{Mode: "messages", StreamID: 7, Topic: "thread", Pages: pages}
		if rng.Intn(20) == 0 {
			st.Mode = "topics"
		}

		next, err := nextMessagePage(st, anchor)
		if st.Mode != "messages" {
			if err == nil {
				t.Fatalf("accepted more action in mode %q", st.Mode)
			}
			wrongMode++
			continue
		}
		if pages >= maxMessagePages {
			if err == nil {
				t.Fatalf("accepted page %d beyond cap", pages)
			}
			if next.Pages != pages {
				t.Fatalf("state changed after capped transition: %+v", next)
			}
			capped++
			continue
		}
		if err != nil {
			t.Fatalf("pages=%d anchor=%d: %v", pages, anchor, err)
		}
		advanced++
		wantPages := max(1, pages) + 1
		if next.Pages != wantPages || next.Anchor != anchor || next.Mode != "messages" {
			t.Fatalf("unexpected next state: %+v", next)
		}
		if next.Pages > maxMessagePages {
			t.Fatalf("page count exceeded hard cap: %d", next.Pages)
		}
	}

	if advanced == 0 || capped == 0 || wrongMode == 0 {
		t.Fatalf("anti-vacuity failure: advanced=%d capped=%d wrongMode=%d", advanced, capped, wrongMode)
	}
}

func TestMessagePageStateReachesCap(t *testing.T) {
	st := pageState{Mode: "messages", StreamID: 7, Topic: "thread", Pages: 1}
	for i := 1; i < maxMessagePages; i++ {
		next, err := nextMessagePage(st, int64(1000-i))
		if err != nil {
			t.Fatalf("page %d failed: %v", i, err)
		}
		st = next
	}
	if st.Pages != maxMessagePages {
		t.Fatalf("pages = %d, want %d", st.Pages, maxMessagePages)
	}
	if _, err := nextMessagePage(st, 999); err == nil {
		t.Fatal("accepted one more page after the cap")
	}
}
