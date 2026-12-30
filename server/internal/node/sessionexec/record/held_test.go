package record

import (
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func countedIDs() func() string {
	n := 0
	return func() string { n++; return "new-" + strconv.Itoa(n) }
}

func heldIDs(held []assistantwire.RewindHeld) (ids []assistantwire.RewindHeldID) {
	for _, m := range held {
		ids = append(ids, m.ID)
	}
	return ids
}

// A list read before a change stays as it was read.
func TestHeldListsAreReplacedNotEdited(t *testing.T) {
	stored := []assistantwire.RewindHeld{{Text: "a"}, {ID: "b", Refused: "gone"}, {Text: "c"}}
	named, changed := NameHeld(stored, countedIDs())
	if want := []assistantwire.RewindHeldID{"new-1", "b", "new-2"}; !changed || !slices.Equal(heldIDs(named), want) {
		t.Fatalf("named %v, want %v", heldIDs(named), want)
	}
	if _, again := NameHeld(named, countedIDs()); again {
		t.Error("named messages were named again")
	}
	more := Hold(named, []assistantwire.RewindHeld{{Text: "d"}}, func() string { return "d" })
	failed, _, _ := FailHeld(named, "new-1", time.Unix(5, 0), time.Unix(6, 0), "no", false)
	dropped, ok := DropHeld(named, "new-1")
	if !ok || !slices.Equal(heldIDs(dropped), []assistantwire.RewindHeldID{"b", "new-2"}) || !slices.Equal(heldIDs(more), []assistantwire.RewindHeldID{"new-1", "b", "new-2", "d"}) {
		t.Errorf("dropped %v, held %v", heldIDs(dropped), heldIDs(more))
	}
	if _, ok := DropHeld(stored, ""); ok {
		t.Error("a message without an id was dropped for a send that is of no held one")
	}
	if stored[0].ID != "" || named[0].FailedAt != 0 || failed[0].FailedAt != 5 || len(named) != 3 {
		t.Errorf("the lists read before: %+v, %+v", stored, named)
	}
	if next, ok := NextHeld(named[1:]); !ok || next.ID != "new-2" || len(RefusedHeld(named)) != 1 {
		t.Errorf("next after a refused one: %+v", next)
	}
}

// The first failure and its time stay; only the last try or the time a message has gives it up.
func TestFailHeldGivesUpOnceItsTimeIsUp(t *testing.T) {
	start := time.Unix(1000, 0)
	held := []assistantwire.RewindHeld{{ID: "a"}}
	held, changed, over := FailHeld(held, "a", start, start.Add(time.Second), "first", false)
	if !changed || over || held[0].FailedAt != 1000 || held[0].Failure != "first" {
		t.Fatalf("first failure: %+v", held)
	}
	if _, changed, over = FailHeld(held, "a", start.Add(time.Minute), start.Add(5*time.Minute-1), "second", false); changed || over {
		t.Error("a later failure within its time was noted")
	}
	if late, _, over := FailHeld(held, "a", start, HeldDeadline(held[0]), "second", false); !over || late[0].Refused != "first" {
		t.Errorf("its time is up: %+v", late)
	}
	if last, _, over := FailHeld(held, "a", start, start, "", true); !over || last[0].Refused != "refused" {
		t.Errorf("the last try: %+v", last)
	}
	if _, changed, over := FailHeld(held, "gone", start, start, "x", true); changed || over {
		t.Error("a message that is not held was given up")
	}
}

func TestSettleCuts(t *testing.T) {
	earlier := []assistantwire.RewindCut{{From: "a", Last: "b"}}
	kept, dropped := &assistantwire.RewindCut{From: "c", Last: "d", Keep: true}, &assistantwire.RewindCut{From: "c", Last: "d"}
	if got := SettleCuts(earlier, kept, false); !slices.Equal(got, append(slices.Clone(earlier), *kept)) || len(earlier) != 1 {
		t.Errorf("kept: %v", got)
	}
	if got := SettleCuts(earlier, dropped, false); !slices.Equal(got, earlier) {
		t.Errorf("not kept: %v", got)
	}
	if got := SettleCuts(earlier, kept, true); got != nil {
		t.Errorf("a new transcript: %v", got)
	}
}
