package convtags

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestSyncResidentSeatsDepartsBeforePromotionsAtCap(t *testing.T) {
	const capLimit = 200
	groups := []assistantwire.ConversationGroup{{Tag: "work", Color: "blue"}}
	leaders := make([]string, capLimit)
	prevRecords := Records{}
	nextRecords := Records{}

	// Fill all 200 resident seats; "z-leaving" sorts AFTER "a-entering".
	for i := range capLimit - 1 {
		id := fmt.Sprintf("m-stay-%03d", i)
		leaders[i] = id
		prevRecords.put("mac", id, []string{"work"}, "user")
		nextRecords.put("mac", id, []string{"work"}, "user")
	}
	leaders[capLimit-1] = "z-leaving"
	prevRecords.put("mac", "z-leaving", []string{"work"}, "user")
	// In the same batch: "z-leaving" leaves "work", while "a-entering" enters "work".
	nextRecords.put("mac", "a-entering", []string{"work"}, "user")

	tr, err := SyncResidentSeats(
		context.Background(), "main", "bg",
		groups, groups, prevRecords, nextRecords,
		[]string{"a-entering", "z-leaving"},
		&leaders, noPins{}, capLimit,
		func(ls *[]string, id string) bool {
			if !slices.Contains(*ls, id) {
				return false
			}
			*ls = slices.DeleteFunc(slices.Clone(*ls), func(x string) bool { return x == id })
			return true
		},
		func(id string) (string, bool, error) { return "mac", true, nil },
		nil,
		func(string) (bool, error) { return false, nil },
		func(int) error { return ErrResidentLimit },
	)
	if err != nil {
		t.Fatalf("SyncResidentSeats at cap with 1 leave + 1 enter failed: %v", err)
	}
	if !tr.ProfileChanged() {
		t.Fatal("expected ProfileChanged=true")
	}
	if len(leaders) != capLimit {
		t.Fatalf("leaders len = %d, want %d", len(leaders), capLimit)
	}
	if slices.Contains(leaders, "z-leaving") {
		t.Fatal("z-leaving still in leaders")
	}
	if !slices.Contains(leaders, "a-entering") {
		t.Fatal("a-entering not promoted into leaders")
	}
	if !slices.Equal(tr.ended, []string{"z-leaving"}) || tr.promoted["a-entering"] != "mac" {
		t.Fatalf("transition mismatch: ended=%v promoted=%v", tr.ended, tr.promoted)
	}

	// Adding one more when still at cap and nobody leaves still returns ErrResidentLimit.
	nextRecords2 := Records{}
	for k, v := range nextRecords {
		nextRecords2[k] = v
	}
	nextRecords2.put("mac", "b-over-cap", []string{"work"}, "user")
	if _, err := SyncResidentSeats(
		context.Background(), "main", "bg",
		groups, groups, nextRecords, nextRecords2,
		[]string{"b-over-cap"},
		&leaders, noPins{}, capLimit,
		func(ls *[]string, id string) bool { return false },
		func(id string) (string, bool, error) { return "mac", true, nil },
		nil,
		func(string) (bool, error) { return false, nil },
		func(int) error { return ErrResidentLimit },
	); !errors.Is(err, ErrResidentLimit) {
		t.Fatalf("over cap error = %v, want ErrResidentLimit", err)
	}
}

func TestSyncResidentSeatsPropagatesTransientCanPromoteError(t *testing.T) {
	groups := []assistantwire.ConversationGroup{{Tag: "work", Color: "blue"}}
	prevRecords := Records{}
	nextRecords := Records{}
	nextRecords.put("mac", "chat-1", []string{"work"}, "user")
	leaders := []string{}

	_, err := SyncResidentSeats(
		context.Background(), "main", "bg",
		groups, groups, prevRecords, nextRecords,
		[]string{"chat-1"},
		&leaders, noPins{}, 200,
		func(*[]string, string) bool { return false },
		func(string) (string, bool, error) { return "", false, ErrResidentUnavailable },
		nil,
		func(string) (bool, error) { return false, nil },
		func(int) error { return ErrResidentLimit },
	)
	if !errors.Is(err, ErrResidentUnavailable) {
		t.Fatalf("err = %v, want ErrResidentUnavailable", err)
	}
	if len(leaders) != 0 {
		t.Fatalf("leaders mutated on error: %v", leaders)
	}
}

func TestBookIsGroupedFailsClosedWhenUnreadable(t *testing.T) {
	h := &tagBookHost{platformtest.NewBase(t)}
	h.Store().(*platformtest.MemStore).FailKey(BookKey, errors.New("synthetic tag book read failure"))
	b := new(Book[struct{}])
	groups := []assistantwire.ConversationGroup{{Tag: "work", Color: "blue"}}
	if grouped, ok := b.IsGrouped(t.Context(), h, groups, nil, "chat-1"); ok || grouped {
		t.Fatalf("unreadable tag book: IsGrouped = (%v, %v), want (false, false)", grouped, ok)
	}
	// With no effective groups at all, no tag book read is required and ok is true.
	if grouped, ok := b.IsGrouped(t.Context(), h, nil, nil, "chat-1"); !ok || grouped {
		t.Fatalf("no effective groups: IsGrouped = (%v, %v), want (false, true)", grouped, ok)
	}
}

// noPins has nothing pinned or placed.
type noPins struct{}

func (noPins) Has(string) bool                    { return false }
func (noPins) DropForGroups([]string) []string    { return nil }
func (noPins) HasGroupPinOrigin(string) bool      { return false }
func (noPins) DropGroupPinOrigin(string) bool     { return false }
func (noPins) RestoreFromGroup([]string) []string { return nil }
func (noPins) DropPlacement(string) bool          { return false }

// fakePins exercises SyncResidentSeats's Pinned-origin capture, Ungroup restoration,
// and explicit-removal clearing without importing convpins.
type fakePins struct {
	pins    []string
	origins map[string]bool
}

func (f *fakePins) Has(id string) bool { return slices.Contains(f.pins, id) }
func (f *fakePins) DropForGroups(ids []string) []string {
	var dropped []string
	for _, id := range ids {
		if idx := slices.Index(f.pins, id); idx >= 0 {
			f.pins = slices.Delete(f.pins, idx, idx+1)
			if f.origins == nil {
				f.origins = make(map[string]bool)
			}
			f.origins[id] = true
			dropped = append(dropped, id)
		}
	}
	return dropped
}
func (f *fakePins) HasGroupPinOrigin(id string) bool { return f.origins[id] }
func (f *fakePins) DropGroupPinOrigin(id string) bool {
	if !f.origins[id] {
		return false
	}
	delete(f.origins, id)
	return true
}
func (f *fakePins) RestoreFromGroup(ids []string) []string {
	var restored []string
	for _, id := range ids {
		if !f.origins[id] {
			continue
		}
		delete(f.origins, id)
		if !slices.Contains(f.pins, id) {
			f.pins = append([]string{id}, f.pins...)
			restored = append(restored, id)
		}
	}
	return restored
}
func (f *fakePins) DropPlacement(string) bool { return false }

func TestSyncResidentSeatsUngroupRestoresPinnedOriginAndExplicitLeaveClearsIt(t *testing.T) {
	groups := []assistantwire.ConversationGroup{{Tag: "work", Color: "blue"}}
	end := func(ls *[]string, id string) bool {
		if !slices.Contains(*ls, id) {
			return false
		}
		*ls = slices.DeleteFunc(slices.Clone(*ls), func(x string) bool { return x == id })
		return true
	}

	// Step 1: pinned chat "pin-chat" and unpinned chat "recent-chat" both enter "work".
	fp := &fakePins{pins: []string{"pin-chat"}}
	leaders := []string{"pin-chat"}
	prev := Records{}
	next := Records{}
	next.put("mac", "pin-chat", []string{"work"}, "user")
	next.put("mac", "recent-chat", []string{"work"}, "user")
	tr, err := SyncResidentSeats(
		context.Background(), "main", "bg",
		groups, groups, prev, next,
		[]string{"pin-chat", "recent-chat"},
		&leaders, fp, 200, end,
		func(string) (string, bool, error) { return "mac", true, nil },
		func(string) (bool, error) { return true, nil },
		func(string) (bool, error) { return false, nil },
		func(int) error { return ErrResidentLimit },
	)
	if err != nil || !tr.ProfileChanged() {
		t.Fatalf("enter group: tr=%+v err=%v", tr, err)
	}
	if len(fp.pins) != 0 || !fp.origins["pin-chat"] || fp.origins["recent-chat"] {
		t.Fatalf("after enter: pins=%v origins=%v", fp.pins, fp.origins)
	}

	// Step 2: Ungroup "work" (group leaves nextGroups, tags stay on both chats).
	// "pin-chat" returns to Pinned and stays in leaders (not in tr.ended); "recent-chat" exits leaders.
	trUngroup, err := SyncResidentSeats(
		context.Background(), "main", "bg",
		groups, nil, next, next,
		nil,
		&leaders, fp, 200, end,
		func(string) (string, bool, error) { return "mac", true, nil },
		func(string) (bool, error) { return true, nil },
		func(string) (bool, error) { return false, nil },
		func(int) error { return ErrResidentLimit },
	)
	if err != nil || !trUngroup.ProfileChanged() {
		t.Fatalf("ungroup: tr=%+v err=%v", trUngroup, err)
	}
	if !slices.Equal(fp.pins, []string{"pin-chat"}) || fp.origins["pin-chat"] {
		t.Fatalf("after ungroup: pins=%v origins=%v", fp.pins, fp.origins)
	}
	if !slices.Equal(leaders, []string{"pin-chat"}) || !slices.Equal(trUngroup.ended, []string{"recent-chat"}) {
		t.Fatalf("after ungroup: leaders=%v ended=%v", leaders, trUngroup.ended)
	}

	// Step 3: Put "pin-chat" back into "work" and explicitly remove its tag -> goes to Recent & clears origin.
	trEnterAgain, err := SyncResidentSeats(
		context.Background(), "main", "bg",
		nil, groups, next, next,
		nil,
		&leaders, fp, 200, end,
		func(string) (string, bool, error) { return "mac", true, nil },
		func(string) (bool, error) { return true, nil },
		func(string) (bool, error) { return false, nil },
		func(int) error { return ErrResidentLimit },
	)
	if err != nil || !trEnterAgain.ProfileChanged() || !fp.origins["pin-chat"] {
		t.Fatalf("re-enter group: tr=%+v err=%v origins=%v", trEnterAgain, err, fp.origins)
	}
	afterExplicitLeave := Records{}
	afterExplicitLeave.put("mac", "recent-chat", []string{"work"}, "user")
	trLeave, err := SyncResidentSeats(
		context.Background(), "main", "bg",
		groups, groups, next, afterExplicitLeave,
		[]string{"pin-chat"},
		&leaders, fp, 200, end,
		func(string) (string, bool, error) { return "mac", true, nil },
		func(string) (bool, error) { return true, nil },
		func(string) (bool, error) { return false, nil },
		func(int) error { return ErrResidentLimit },
	)
	if err != nil || !trLeave.ProfileChanged() {
		t.Fatalf("explicit leave: tr=%+v err=%v", trLeave, err)
	}
	if len(fp.pins) != 0 || fp.origins["pin-chat"] || slices.Contains(leaders, "pin-chat") {
		t.Fatalf("after explicit leave: pins=%v origins=%v leaders=%v", fp.pins, fp.origins, leaders)
	}
}

func TestSyncResidentSeatsUngroupRespectsIneligibleRestoreAndPropagatesTransientError(t *testing.T) {
	groups := []assistantwire.ConversationGroup{{Tag: "work", Color: "blue"}}
	records := Records{}
	records.put("mac", "deleted-pin", []string{"work"}, "user")
	end := func(ls *[]string, id string) bool {
		if !slices.Contains(*ls, id) {
			return false
		}
		*ls = slices.DeleteFunc(slices.Clone(*ls), func(x string) bool { return x == id })
		return true
	}

	// Transient evidence failure must abort the CAS without mutating leaders or origins.
	fpErr := &fakePins{origins: map[string]bool{"deleted-pin": true}}
	leadersErr := []string{"deleted-pin"}
	if _, err := SyncResidentSeats(
		context.Background(), "main", "bg",
		groups, nil, records, records, nil,
		&leadersErr, fpErr, 200, end,
		func(string) (string, bool, error) { return "mac", true, nil },
		func(string) (bool, error) { return false, ErrResidentUnavailable },
		func(string) (bool, error) { return false, nil },
		func(int) error { return ErrResidentLimit },
	); !errors.Is(err, ErrResidentUnavailable) {
		t.Fatalf("err = %v, want ErrResidentUnavailable", err)
	}
	if !slices.Equal(leadersErr, []string{"deleted-pin"}) || !fpErr.origins["deleted-pin"] {
		t.Fatalf("transient error mutated state: leaders=%v origins=%v", leadersErr, fpErr.origins)
	}

	// Permanent ineligibility (e.g. deleted/archived) drops origin and exits leaders without restoring pin.
	fp := &fakePins{origins: map[string]bool{"deleted-pin": true}}
	leaders := []string{"deleted-pin"}
	tr, err := SyncResidentSeats(
		context.Background(), "main", "bg",
		groups, nil, records, records, nil,
		&leaders, fp, 200, end,
		func(string) (string, bool, error) { return "", false, nil },
		func(string) (bool, error) { return false, nil },
		func(string) (bool, error) { return false, nil },
		func(int) error { return ErrResidentLimit },
	)
	if err != nil || !tr.ProfileChanged() {
		t.Fatalf("ineligible ungroup: tr=%+v err=%v", tr, err)
	}
	if len(fp.pins) != 0 || fp.origins["deleted-pin"] || len(leaders) != 0 {
		t.Fatalf("ineligible ungroup did not clean up: pins=%v origins=%v leaders=%v", fp.pins, fp.origins, leaders)
	}

	// Unseated candidate (e.g. mixed-version state) also checks canRestorePin before restoring.
	fpDeletedUnseated := &fakePins{origins: map[string]bool{"deleted-unseated": true}}
	unseatedRecs := Records{}
	unseatedRecs.put("mac", "deleted-unseated", []string{"work"}, "user")
	unseatedLeaders := []string{}
	trUnseated, err := SyncResidentSeats(
		context.Background(), "main", "bg",
		groups, nil, unseatedRecs, unseatedRecs, nil,
		&unseatedLeaders, fpDeletedUnseated, 200, end,
		func(string) (string, bool, error) { return "mac", true, nil },
		func(string) (bool, error) { return false, nil },
		func(string) (bool, error) { return false, nil },
		func(int) error { return ErrResidentLimit },
	)
	if err != nil || !trUnseated.ProfileChanged() {
		t.Fatalf("unseated deleted ungroup: tr=%+v err=%v", trUnseated, err)
	}
	if len(fpDeletedUnseated.pins) != 0 || fpDeletedUnseated.origins["deleted-unseated"] || len(unseatedLeaders) != 0 {
		t.Fatalf("unseated deleted chat was restored: pins=%v origins=%v leaders=%v", fpDeletedUnseated.pins, fpDeletedUnseated.origins, unseatedLeaders)
	}
}

func TestSyncResidentSeatsUngroupAtResidentCapAndStaleOriginAfterDowngrade(t *testing.T) {
	const capLimit = 200
	groups := []assistantwire.ConversationGroup{{Tag: "work", Color: "blue"}}
	end := func(ls *[]string, id string) bool {
		if !slices.Contains(*ls, id) {
			return false
		}
		*ls = slices.DeleteFunc(slices.Clone(*ls), func(x string) bool { return x == id })
		return true
	}

	// At resident cap=200: "a-restore" sorts before "z-depart". "a-restore" has a Pinned origin but no leader seat
	// yet (mixed-version state); "z-depart" is an ordinary grouped member departing in the same Ungroup batch.
	// Departures must complete first so "a-restore" claims the freed seat instead of losing its origin.
	leaders := make([]string, capLimit)
	records := Records{}
	for i := range capLimit - 1 {
		leaders[i] = fmt.Sprintf("m-stay-%03d", i)
	}
	leaders[capLimit-1] = "z-depart"
	records.put("mac", "a-restore", []string{"work"}, "user")
	records.put("mac", "z-depart", []string{"work"}, "user")
	fp := &fakePins{origins: map[string]bool{"a-restore": true}}

	tr, err := SyncResidentSeats(
		context.Background(), "main", "bg",
		groups, nil, records, records, nil,
		&leaders, fp, capLimit, end,
		func(string) (string, bool, error) { return "mac", true, nil },
		func(string) (bool, error) { return true, nil },
		func(string) (bool, error) { return false, nil },
		func(int) error { return ErrResidentLimit },
	)
	if err != nil || !tr.ProfileChanged() {
		t.Fatalf("at cap ungroup restore: tr=%+v err=%v", tr, err)
	}
	if !slices.Equal(fp.pins, []string{"a-restore"}) || !slices.Contains(leaders, "a-restore") || slices.Contains(leaders, "z-depart") {
		t.Fatalf("at cap restore failed: pins=%v hasA=%v hasZ=%v", fp.pins, slices.Contains(leaders, "a-restore"), slices.Contains(leaders, "z-depart"))
	}

	// Rolling-downgrade stale origin: an unpinned chat entering a group from Recent must clear any stale origin
	// left behind when an older hub previously removed it from a group.
	stalePins := &fakePins{origins: map[string]bool{"stale-chat": true}}
	staleLeaders := []string{}
	emptyRecs := Records{}
	enterRecs := Records{}
	enterRecs.put("mac", "stale-chat", []string{"work"}, "user")
	trEnter, err := SyncResidentSeats(
		context.Background(), "main", "bg",
		groups, groups, emptyRecs, enterRecs, []string{"stale-chat"},
		&staleLeaders, stalePins, capLimit, end,
		func(string) (string, bool, error) { return "mac", true, nil },
		func(string) (bool, error) { return true, nil },
		func(string) (bool, error) { return false, nil },
		func(int) error { return ErrResidentLimit },
	)
	if err != nil || !trEnter.ProfileChanged() {
		t.Fatalf("enter with stale origin: tr=%+v err=%v", trEnter, err)
	}
	if stalePins.origins["stale-chat"] {
		t.Fatalf("stale origin survived Recent -> Group re-entry: %+v", stalePins.origins)
	}
}
