package fleetinventory

import (
	"encoding/json"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestDirtyBookPrevActiveAndPeriodicFullReconcile(t *testing.T) {
	var book DirtyBook
	now := time.Date(2026, 12, 25, 4, 0, 0, 0, time.UTC)
	ambient := NewPublishAmbient().
		WithRevisions(1, 1, 1, 1).
		WithPolicy("zh-Hans", 5*time.Minute, false, false).
		WithDigests(11, 22).
		WithCounts(0, 0, 0).
		WithMainRoute("main", "mac")

	list1 := []proto.Session{
		{SessionID: "s1", Status: proto.StatusDone, State: proto.StateNeedsYou},
		{SessionID: "s2", Status: proto.StatusDone, State: proto.StateIdle},
		{SessionID: "s3", Status: proto.StatusDone, State: proto.StateIdle},
	}
	book.RecordPublished("mac", list1, ambient, time.Time{}, now, false)

	// s1 dropped from StateNeedsYou -> StateIdle without being in delta.Changed;
	// prevActive must still include s1 in the dirty set.
	list2 := []proto.Session{
		{SessionID: "s1", Status: proto.StatusDone, State: proto.StateIdle},
		{SessionID: "s2", Status: proto.StatusWorking, State: proto.StateWorking},
		{SessionID: "s3", Status: proto.StatusDone, State: proto.StateIdle},
	}
	book.Note("mac", devices.NewPatchSessionDelta(2, map[string]struct{}{"s2": {}}, nil, false))
	batch := book.Consume("mac")
	dirty := book.DirtyForPublish("mac", list2, batch, ambient, "main", "mac", now.Add(time.Second))
	if dirty == nil {
		t.Fatalf("expected incremental dirty map, got nil")
	}
	if _, ok := dirty["s1"]; !ok {
		t.Fatalf("expected previously active s1 in dirty set: %+v", dirty)
	}
	if _, ok := dirty["s2"]; !ok {
		t.Fatalf("expected changed s2 in dirty set: %+v", dirty)
	}
	if _, ok := dirty["s3"]; ok {
		t.Fatalf("clean settled s3 should not be marked dirty: %+v", dirty)
	}

	// After ambientFullRefreshEvery incremental publishes, DirtyForPublish forces full reconciliation.
	for i := range ambientFullRefreshEvery {
		book.RecordPublished("mac", list2, ambient, time.Time{}, now.Add(time.Duration(i+1)*time.Second), true)
	}
	book.Note("mac", devices.NewPatchSessionDelta(99, map[string]struct{}{"s2": {}}, nil, false))
	if d := book.DirtyForPublish("mac", list2, book.Consume("mac"), ambient, "main", "mac", now.Add(time.Minute)); d != nil {
		t.Fatalf("expected nil (full refresh) after %d incremental publishes, got %+v", ambientFullRefreshEvery, d)
	}
}

func TestHashInteractionsAndHeldRowsDetectContentChange(t *testing.T) {
	t0 := time.Date(2026, 12, 25, 4, 0, 0, 0, time.UTC)
	h1 := HashInteractions([]InteractionDigestItem{
		NewInteractionDigestItem("ix1", "s1", "AskUserQuestion", true, t0, "Title A", "Q1"),
	})
	h2 := HashInteractions([]InteractionDigestItem{
		NewInteractionDigestItem("ix1", "s1", "AskUserQuestion", true, t0, "Title A", "Q2"),
	})
	h3 := HashInteractions([]InteractionDigestItem{
		NewInteractionDigestItem("ix1", "s1", "AskUserQuestion", true, t0.Add(time.Second), "Title A", "Q1"),
	})
	if h1 == h2 || h1 == h3 {
		t.Fatalf("HashInteractions failed to detect content or timestamp change: %d %d %d", h1, h2, h3)
	}

	u1 := []proto.UndeliveredMessage{{ID: "m1", State: "waiting", Text: "a"}}
	u2 := []proto.UndeliveredMessage{{ID: "m1", State: "waiting", Text: "a"}, {ID: "m2", State: "waiting", Text: "b"}}
	u3 := []proto.UndeliveredMessage{{ID: "m1", State: "failed", Text: "a", Error: "offline"}}
	hh1 := HashHeldRows(map[string]proto.Session{"s1": {SessionID: "s1", Rev: 1, Undelivered: &u1}})
	hh2 := HashHeldRows(map[string]proto.Session{"s1": {SessionID: "s1", Rev: 1, Undelivered: &u2}})
	hh3 := HashHeldRows(map[string]proto.Session{"s1": {SessionID: "s1", Rev: 1, Undelivered: &u3}})
	if hh1 == hh2 || hh1 == hh3 {
		t.Fatalf("HashHeldRows failed to detect undelivered count or state/error change: %d %d %d", hh1, hh2, hh3)
	}
}

func TestDirtyBookDetectsQuietUnreadAndInPlaceUndeliveredEdits(t *testing.T) {
	var book DirtyBook
	now := time.Date(2026, 12, 25, 8, 0, 0, 0, time.UTC)
	ambient := NewPublishAmbient().
		WithRevisions(1, 1, 1, 1).
		WithPolicy("zh-Hans", 5*time.Minute, false, false).
		WithDigests(0, 0).WithCounts(0, 0, 0).WithMainRoute("main-0", "mac")

	uWait := []proto.UndeliveredMessage{{ID: "u1", State: "waiting", Text: "hello"}}
	uFail := []proto.UndeliveredMessage{{ID: "u1", State: "failed", Text: "hello", Error: "timeout"}}
	list1 := []proto.Session{
		{SessionID: "quiet-row", Status: proto.StatusDone, State: proto.StateIdle, Quiet: true},
		{SessionID: "held-row", Status: proto.StatusDone, State: proto.StateIdle, Rev: 5, Undelivered: &uWait},
		{SessionID: "other", Status: proto.StatusDone, State: proto.StateIdle, Rev: 1},
	}
	book.RecordPublished("mac", list1, ambient, time.Time{}, now, false)

	// Unrelated delta touches only "other", while quiet-row flips Quiet -> false and
	// held-row mutates Undelivered in place (same Rev, same count, waiting -> failed).
	list2 := []proto.Session{
		{SessionID: "quiet-row", Status: proto.StatusDone, State: proto.StateIdle, Quiet: false},
		{SessionID: "held-row", Status: proto.StatusDone, State: proto.StateIdle, Rev: 5, Undelivered: &uFail},
		{SessionID: "other", Status: proto.StatusDone, State: proto.StateIdle, Rev: 2},
	}
	book.Note("mac", devices.NewPatchSessionDelta(2, map[string]struct{}{"other": {}}, nil, false))
	dirty := book.DirtyForPublish("mac", list2, book.Consume("mac"), ambient, "main-0", "mac", now.Add(time.Second))
	if dirty == nil {
		t.Fatalf("expected incremental dirty set, got nil")
	}
	if _, ok := dirty["quiet-row"]; !ok {
		t.Fatalf("quiet-row missing from dirty set after Quiet transition: %+v", dirty)
	}
	if _, ok := dirty["held-row"]; !ok {
		t.Fatalf("held-row missing from dirty set after in-place Undelivered state/error edit: %+v", dirty)
	}
}

func TestDirtyBookDetectsQueueProjectionChanges(t *testing.T) {
	var book DirtyBook
	now := time.Now()
	ambient := NewPublishAmbient()
	rows := []proto.Session{{SessionID: "settled", Status: proto.StatusDone, State: proto.StateIdle, Rev: 10}}
	for index, step := range []struct {
		name    string
		queue   []string
		relayed uint16
		changed bool
	}{
		{"add", []string{"ab", "c"}, 0, true},
		{"edit", []string{"a", "bc"}, 0, true},
		{"reorder", []string{"bc", "a"}, 0, true},
		{"relay", []string{"bc", "a"}, 1, true},
		{"unchanged", []string{"bc", "a"}, 1, false},
		{"reset relay", []string{"bc", "a"}, 0, true},
		{"clear", nil, 0, true},
		{"empty", []string{}, 0, false},
	} {
		book.RecordPublished("box", rows, ambient, time.Time{}, now, false)
		rows[0].Queued, rows[0].QueuedRelayed = step.queue, step.relayed
		book.Note("box", devices.NewPatchSessionDelta(uint64(index+2), nil, nil, false))
		dirty := book.DirtyForPublish("box", rows, book.Consume("box"), ambient, "main", "box", now.Add(time.Second))
		if _, changed := dirty["settled"]; dirty == nil || changed != step.changed {
			t.Fatalf("%s: expected incremental changed=%t, got %#v", step.name, step.changed, dirty)
		}
	}
}

func TestDirtyBookDetectsReportedModelsProjectionChanges(t *testing.T) {
	var book DirtyBook
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	ambient := NewPublishAmbient().
		WithRevisions(1, 1, 1, 1).
		WithPolicy("en", 5*time.Minute, false, false).
		WithDigests(0, 0).WithCounts(0, 0, 0).WithMainRoute("main-0", "mac")

	makeRows := func(alphaReported, otherReported map[string]string) []proto.Session {
		r1 := proto.Session{SessionID: "settled-alpha", Status: proto.StatusDone, State: proto.StateIdle, Rev: 10}
		r1.SetReportedModels(alphaReported)
		r2 := proto.Session{SessionID: "settled-other", Status: proto.StatusDone, State: proto.StateIdle, Rev: 10}
		r2.SetReportedModels(otherReported)
		return []proto.Session{r1, r2}
	}

	initial := makeRows(nil, map[string]string{"gateway/beta": "model-beta-v1"})
	book.RecordPublished("mac", initial, ambient, time.Time{}, now, false)

	// No ReportedModels change on empty patch batch -> neither settled row is dirty.
	book.Note("mac", devices.NewPatchSessionDelta(2, nil, nil, false))
	dirty := book.DirtyForPublish("mac", initial, book.Consume("mac"), ambient, "main-0", "mac", now.Add(time.Second))
	if dirty == nil {
		t.Fatalf("expected incremental dirty set, got nil")
	}
	if _, ok := dirty["settled-alpha"]; ok {
		t.Fatalf("unchanged settled-alpha should not be dirty: %+v", dirty)
	}
	if _, ok := dirty["settled-other"]; ok {
		t.Fatalf("unchanged settled-other should not be dirty: %+v", dirty)
	}

	// Adding ReportedModels on settled-alpha marks only settled-alpha dirty.
	added := makeRows(map[string]string{"gateway/team-model-alpha-cc": "model-alpha-v1", "default": "model-alpha-v1"}, map[string]string{"gateway/beta": "model-beta-v1"})
	book.Note("mac", devices.NewPatchSessionDelta(3, nil, nil, false))
	dirty = book.DirtyForPublish("mac", added, book.Consume("mac"), ambient, "main-0", "mac", now.Add(2*time.Second))
	if _, ok := dirty["settled-alpha"]; !ok {
		t.Fatalf("settled-alpha missing from dirty set after adding ReportedModels: %+v", dirty)
	}
	if _, ok := dirty["settled-other"]; ok {
		t.Fatalf("unchanged settled-other should not be dirty: %+v", dirty)
	}
	book.RecordPublished("mac", added, ambient, time.Time{}, now.Add(2*time.Second), true)

	// Editing an existing ReportedModels value marks settled-alpha dirty.
	edited := makeRows(map[string]string{"gateway/team-model-alpha-cc": "model-alpha-v2", "default": "model-alpha-v2"}, map[string]string{"gateway/beta": "model-beta-v1"})
	book.Note("mac", devices.NewPatchSessionDelta(4, nil, nil, false))
	dirty = book.DirtyForPublish("mac", edited, book.Consume("mac"), ambient, "main-0", "mac", now.Add(3*time.Second))
	if _, ok := dirty["settled-alpha"]; !ok {
		t.Fatalf("settled-alpha missing from dirty set after editing ReportedModels: %+v", dirty)
	}
	book.RecordPublished("mac", edited, ambient, time.Time{}, now.Add(3*time.Second), true)

	// Clearing ReportedModels marks settled-alpha dirty.
	cleared := makeRows(nil, map[string]string{"gateway/beta": "model-beta-v1"})
	book.Note("mac", devices.NewPatchSessionDelta(5, nil, nil, false))
	dirty = book.DirtyForPublish("mac", cleared, book.Consume("mac"), ambient, "main-0", "mac", now.Add(4*time.Second))
	if _, ok := dirty["settled-alpha"]; !ok {
		t.Fatalf("settled-alpha missing from dirty set after clearing ReportedModels: %+v", dirty)
	}
	if _, ok := dirty["settled-other"]; ok {
		t.Fatalf("unchanged settled-other should not be dirty after alpha cleared: %+v", dirty)
	}
}

func TestDirtyBookRandomizedEndToEndParity(t *testing.T) {
	var book DirtyBook
	rng := rand.New(rand.NewPCG(42, 99))
	now := time.Date(2026, 12, 25, 5, 0, 0, 0, time.UTC)
	const nRows = 40
	rows := make([]proto.Session, nRows)
	for i := range rows {
		id := "s" + string(rune('a'+i/26)) + string(rune('a'+i%26))
		rows[i] = proto.Session{SessionID: id, Status: proto.StatusDone, State: proto.StateIdle, Rev: 1}
		if i > 0 && i%10 == 0 {
			rows[i].ParentSessionID = rows[i-1].SessionID
		}
	}
	var rev uint64 = 1
	ambientRev := uint64(1)
	makeAmbient := func() PublishAmbient {
		return NewPublishAmbient().
			WithRevisions(ambientRev, 1, 1, 1).
			WithPolicy("zh-Hans", 5*time.Minute, false, false).
			WithDigests(0, 0).WithCounts(0, 0, 0).WithMainRoute(rows[0].SessionID, "mac")
	}
	published := map[string]proto.Session{}
	applyPublish := func(dirty map[string]struct{}, cur []proto.Session) {
		if dirty == nil {
			clear(published)
			for _, r := range cur {
				published[r.SessionID] = r
			}
			return
		}
		present := make(map[string]bool, len(cur))
		for _, r := range cur {
			present[r.SessionID] = true
			if _, ok := dirty[r.SessionID]; ok {
				published[r.SessionID] = r
			}
		}
		for id := range published {
			if !present[id] {
				delete(published, id)
			}
		}
	}

	// Initial full publish.
	PreparePublish(&book, "mac", rows, book.Consume("mac"), makeAmbient(), rows[0].SessionID, "mac", time.Time{}, now, true,
		func(d map[string]struct{}) (string, int) { applyPublish(d, rows); return "patch", 1 },
		func() (string, int) { applyPublish(nil, rows); return "full", 0 },
	)

	var dirtyHits, fullHits int
	for step := range 100 {
		now = now.Add(time.Second)
		rev++
		idx := rng.IntN(nRows)
		rows[idx].Rev++
		if rng.IntN(5) == 0 {
			rows[idx].State = proto.StateNeedsYou
			rows[idx].Status = proto.StatusDone
		} else {
			rows[idx].State = proto.StateIdle
		}
		if step%17 == 0 {
			ambientRev++
		}
		changed := map[string]struct{}{rows[idx].SessionID: {}}
		delta := book.ConsumeDelta("mac", func(since uint64) (devices.SessionDelta, bool) {
			if since != rev-1 {
				return devices.NewFullSessionDelta(rev), true
			}
			return devices.NewPatchSessionDelta(rev, changed, nil, false), true
		})
		book.Note("mac", delta)
		// Simulate an aborted publish (delivery.Begin == false) every 9th step: must not consume/drop dirty IDs!
		if step%9 == 0 {
			continue
		}
		batch := book.Consume("mac")
		PreparePublish(&book, "mac", rows, batch, makeAmbient(), rows[0].SessionID, "mac", time.Time{}, now, true,
			func(d map[string]struct{}) (string, int) { dirtyHits++; applyPublish(d, rows); return "patch", 1 },
			func() (string, int) { fullHits++; applyPublish(nil, rows); return "full", 0 },
		)
		// Every row in published must match ground-truth rows exactly!
		for _, r := range rows {
			if got := published[r.SessionID]; got.Rev != r.Rev || got.State != r.State {
				t.Fatalf("step %d row %s diverged: got (rev=%d state=%s) want (rev=%d state=%s)",
					step, r.SessionID, got.Rev, got.State, r.Rev, r.State)
			}
		}
	}
	if dirtyHits == 0 || fullHits == 0 {
		t.Fatalf("expected both dirty (%d) and full (%d) publishes in parity run", dirtyHits, fullHits)
	}
}

func TestDirtyBookTracksAllFoldedHierarchyTransitions(t *testing.T) {
	var book DirtyBook
	now := time.Date(2026, 12, 25, 6, 0, 0, 0, time.UTC)
	ambient := NewPublishAmbient().
		WithRevisions(1, 1, 1, 1).
		WithPolicy("zh-Hans", 5*time.Minute, false, false).
		WithDigests(0, 0).WithCounts(0, 0, 0).WithMainRoute("main-0", "mac")

	published := map[string][]byte{}
	publishStep := func(name string, rows []proto.Session, changed []string, removed []string) {
		t.Helper()
		FoldSessions(rows, nil).Apply(rows)
		chg := map[string]struct{}{}
		for _, id := range changed {
			chg[id] = struct{}{}
		}
		rem := map[string]struct{}{}
		for _, id := range removed {
			rem[id] = struct{}{}
		}
		if len(published) > 0 {
			book.Note("mac", devices.NewPatchSessionDelta(2, chg, rem, false))
		}
		now = now.Add(time.Second)
		batch := book.Consume("mac")
		PreparePublish(&book, "mac", rows, batch, ambient, "main-0", "mac", time.Time{}, now, true,
			func(dirty map[string]struct{}) (string, int) {
				present := make(map[string]bool, len(rows))
				for i := range rows {
					id := rows[i].SessionID
					present[id] = true
					if _, ok := dirty[id]; ok {
						b, err := json.Marshal(rows[i])
						if err != nil {
							t.Fatal(err)
						}
						published[id] = b
					}
				}
				for id := range published {
					if !present[id] {
						delete(published, id)
					}
				}
				return "patch", 1
			},
			func() (string, int) {
				clear(published)
				for i := range rows {
					b, err := json.Marshal(rows[i])
					if err != nil {
						t.Fatal(err)
					}
					published[rows[i].SessionID] = b
				}
				return "full", 0
			},
		)
		// Every single row's serialized JSON in published must match full-folded rows bit-for-bit.
		for i := range rows {
			want, err := json.Marshal(rows[i])
			if err != nil {
				t.Fatal(err)
			}
			got := published[rows[i].SessionID]
			if string(got) != string(want) {
				t.Fatalf("%s: row %s diverged!\n got: %s\nwant: %s", name, rows[i].SessionID, got, want)
			}
		}
	}

	makeBase := func(workerWorking, sideUnseen, grandWorking, includeRemChild bool) []proto.Session {
		wState, wStatus := proto.StateIdle, proto.StatusDone
		if workerWorking {
			wState, wStatus = proto.StateWorking, proto.StatusWorking
		}
		gState, gStatus := proto.StateIdle, proto.StatusDone
		if grandWorking {
			gState, gStatus = proto.StateWorking, proto.StatusWorking
		}
		side := proto.Session{
			SessionID: "side-1", Origin: "aside", Status: proto.StatusDone, State: proto.StateIdle,
			UnseenResult: sideUnseen,
		}
		side.SetParentAgentID("main-side")
		rows := []proto.Session{
			// 1. Same-tab lead + worker (associated via Space/TabID, no ParentSessionID).
			{SessionID: "lead-1", Space: "sp1", TabID: "tab-1", PaneIndex: proto.Int(0), Status: proto.StatusDone, State: proto.StateIdle},
			{SessionID: "worker-1", Space: "sp1", TabID: "tab-1", PaneIndex: proto.Int(1), Status: wStatus, State: wState},
			// 2. Main + side session (associated via ParentAgentID).
			{SessionID: "main-side", Status: proto.StatusDone, State: proto.StateIdle},
			side,
			// 3. 3-level nested chain WITHOUT RootSessionID.
			{SessionID: "root-3", Status: proto.StatusDone, State: proto.StateIdle},
			{SessionID: "mid-3", ParentSessionID: "root-3", IsSubagent: true, Status: proto.StatusDone, State: proto.StateIdle},
			{SessionID: "leaf-3", ParentSessionID: "mid-3", IsSubagent: true, Status: gStatus, State: gState},
			// 4. Parent + removable child.
			{SessionID: "parent-rem", Status: proto.StatusDone, State: proto.StateIdle},
		}
		if includeRemChild {
			rows = append(rows, proto.Session{
				SessionID: "child-rem", ParentSessionID: "parent-rem", IsSubagent: true,
				Status: proto.StatusWorking, State: proto.StateWorking,
			})
		}
		return rows
	}

	// Initial full publish.
	publishStep("initial", makeBase(true, true, true, true), nil, nil)
	// Scenario 1: worker finishes (lead-1 not in delta.Changed, must still be dirty!).
	publishStep("worker-done", makeBase(false, true, true, true), []string{"worker-1"}, nil)
	// Scenario 2: side becomes seen (main-side not in delta.Changed, must still be dirty!).
	publishStep("side-seen", makeBase(false, false, true, true), []string{"side-1"}, nil)
	// Scenario 3: 3-level grandchild without RootSessionID finishes (root-3 must still be dirty!).
	publishStep("grandchild-done", makeBase(false, false, false, true), []string{"leaf-3"}, nil)
	// Scenario 4: child removed from list (parent-rem must still be dirty!).
	publishStep("child-removed", makeBase(false, false, false, false), nil, []string{"child-rem"})

	// RestoreIf preserves dirty batch when a publish aborts before admission.
	book.Note("mac", devices.NewPatchSessionDelta(10, map[string]struct{}{"lead-1": {}}, nil, false))
	taken := book.Consume("mac")
	admitted := false
	book.RestoreIf("mac", taken, &admitted)
	restored := book.Consume("mac")
	if restored == nil || restored.IsFull() {
		t.Fatalf("expected restored incremental batch, got %+v", restored)
	}
	if _, ok := restored.ids["lead-1"]; !ok {
		t.Fatalf("restored batch lost lead-1: %+v", restored.ids)
	}

	// Aborting a full publish (nil batch) must preserve a pending full refresh.
	var nilBatch *DirtyBatch
	book.RestoreIf("mac", nilBatch, &admitted)
	book.Note("mac", devices.NewPatchSessionDelta(11, map[string]struct{}{"lead-1": {}}, nil, false))
	if got := book.Consume("mac"); !got.IsFull() {
		t.Fatalf("aborted full publish downgraded to incremental batch: %+v", got)
	}
}
