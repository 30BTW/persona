package record

import (
	"fmt"
	"slices"
	"testing"
)

func TestSegmentInputMerge(t *testing.T) {
	// Empty and duplicate ids do not change the list and report no addition.
	base := []string{"a", "b"}
	got, changed := AppendSegmentInput(base, "")
	if changed || !slices.Equal(got, base) {
		t.Fatalf("empty append changed the list: %v changed=%v", got, changed)
	}
	got, changed = AppendSegmentInput(base, "a")
	if changed || !slices.Equal(got, base) {
		t.Fatalf("duplicate append changed the list: %v changed=%v", got, changed)
	}

	// A new id is appended without mutating the caller's slice.
	got, changed = AppendSegmentInput(base, "c")
	if !changed || !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Fatalf("append = %v changed=%v", got, changed)
	}
	if !slices.Equal(base, []string{"a", "b"}) {
		t.Fatalf("AppendSegmentInput mutated its input: %v", base)
	}

	// The list keeps the newest cap entries; a duplicate neither grows it nor moves the id to the tail.
	var full []string
	for i := range SegmentInputReceiptCap {
		full, _ = AppendSegmentInput(full, fmt.Sprintf("id-%03d", i))
	}
	if len(full) != SegmentInputReceiptCap {
		t.Fatalf("filled list len = %d, want %d", len(full), SegmentInputReceiptCap)
	}
	first := full[0]
	got, changed = AppendSegmentInput(full, first)
	if changed || len(got) != SegmentInputReceiptCap || got[0] != first {
		t.Fatalf("duplicate kept position: len=%d first=%q changed=%v", len(got), got[0], changed)
	}
	got, changed = AppendSegmentInput(full, "newest")
	if !changed || len(got) != SegmentInputReceiptCap {
		t.Fatalf("capped append = len %d changed=%v", len(got), changed)
	}
	if got[0] != full[1] || got[len(got)-1] != "newest" {
		t.Fatalf("capped list dropped the wrong tail: first=%q last=%q", got[0], got[len(got)-1])
	}
	got[0] = "mutated"
	if full[1] == "mutated" {
		t.Fatal("capped append shared the input slice backing array")
	}

	// Merge unions older then newer without sorting, dedupes, and leaves both inputs untouched.
	older := []string{"o1", "o2"}
	newer := []string{"n1", "o2", "n2"}
	merged := MergeSegmentInputs(older, newer)
	if want := []string{"o1", "o2", "n1", "n2"}; !slices.Equal(merged, want) {
		t.Fatalf("Merge = %v, want %v", merged, want)
	}
	if !slices.Equal(older, []string{"o1", "o2"}) || !slices.Equal(newer, []string{"n1", "o2", "n2"}) {
		t.Fatalf("Merge mutated inputs: older=%v newer=%v", older, newer)
	}

	// Nil inputs merge to an empty but non-shared result.
	if out := MergeSegmentInputs(nil, nil); out != nil {
		t.Fatalf("Merge(nil, nil) = %v, want nil", out)
	}
}

func TestSegmentStateStaleFence(t *testing.T) {
	tests := []struct {
		name    string
		state   SegmentState
		epoch   int64
		restore bool
		want    bool
	}{
		{name: "zero epoch is never refused", state: NewSegmentState(false, false, 5, 7), epoch: 0, want: false},
		{name: "below minimum refuses a send", state: NewSegmentState(false, false, 5, 0), epoch: 4, want: true},
		{name: "equal minimum accepted", state: NewSegmentState(false, false, 5, 0), epoch: 5, want: false},
		{name: "restore below retirement epoch refuses", state: NewSegmentState(false, false, 5, 9), epoch: 8, restore: true, want: true},
		{name: "send ignores retirement epoch", state: NewSegmentState(false, false, 5, 9), epoch: 8, restore: false, want: false},
		{name: "restore at retirement epoch accepted", state: NewSegmentState(false, false, 5, 9), epoch: 9, restore: true, want: false},
		{name: "missing row zero value accepts any positive epoch", state: SegmentState{}, epoch: 1, restore: true, want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.state.Stale(tc.epoch, tc.restore); got != tc.want {
				t.Fatalf("Stale(%d, restore=%v) = %v, want %v", tc.epoch, tc.restore, got, tc.want)
			}
		})
	}
}

func TestSegmentWriteDecisions(t *testing.T) {
	t.Run("retire high-water and minimum fence", func(t *testing.T) {
		at, stale := RetireEpoch(4, 0, 0)
		if stale || at != 4 {
			t.Fatalf("RetireEpoch = %d,%v", at, stale)
		}
		_, stale = RetireEpoch(4, 5, 4)
		if !stale {
			t.Fatal("epoch below MinEpoch accepted")
		}
		at, stale = RetireEpoch(9, 5, 4)
		if stale || at != 9 {
			t.Fatalf("newer retirement = %d,%v", at, stale)
		}
	})

	t.Run("restore fence", func(t *testing.T) {
		state := NewSegmentState(true, true, 5, 9)
		if !state.Stale(4, true) || !state.Stale(8, true) {
			t.Fatal("stale restore accepted")
		}
		if state.Stale(9, true) {
			t.Fatal("retirement epoch rejected")
		}
	})

	t.Run("stale model compares model and both launchers", func(t *testing.T) {
		if !ClearStaleModel("bad", "a", "a", "bad") {
			t.Fatal("matching stale model not cleared")
		}
		if ClearStaleModel("other", "a", "a", "bad") {
			t.Fatal("different model cleared")
		}
		if ClearStaleModel("bad", "b", "a", "bad") {
			t.Fatal("different launcher cleared")
		}
		if !ClearStaleModel("bad", "", "a", "bad") || !ClearStaleModel("bad", "a", "", "bad") {
			t.Fatal("empty launcher should match either side")
		}
	})
}
