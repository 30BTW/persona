package agentdelivery

import (
	"fmt"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/closeout"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestPruneStaleTriageEntriesClearsBothCardAndWake(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	wake := now.Add(5 * time.Minute)
	k := [2]string{"box", "s1"}
	entries := map[[2]string]*db.SessionWork{
		k: {
			MachineID:     "box",
			SessionID:     "s1",
			TurnAt:        now,
			WakeAt:        &wake,
			InteractionID: "work_1",
			Work: proto.WorkState{
				Phase:         proto.WorkBlocked,
				On:            proto.WaitExternal,
				By:            "rule",
				Wait:          "PR checks pending",
				WakeAt:        wake,
				InteractionID: wireids.InteractionID("work_1"),
				CI:            &proto.WorkCI{Repo: "example/repo", Number: 12, FallbackAt: wake},
			},
		},
	}
	cards := map[string]proto.Interaction{
		"work_1": {ID: "work_1"},
	}

	stale := PruneStaleTriageEntries(
		entries, cards,
		false, false,
		func(proto.WorkState) bool { return false },
		func(proto.WorkState) bool { return false },
		"pending",
	)
	if len(stale) != 1 {
		t.Fatalf("stale len = %d, want 1", len(stale))
	}
	if _, exists := cards["work_1"]; exists {
		t.Fatal("card was not removed from cards map")
	}
	e := entries[k]
	if e.InteractionID != "" || e.Work.InteractionID != "" {
		t.Fatalf("interaction ID not cleared: %+v", e)
	}
	if e.WakeAt != nil || !e.Work.WakeAt.IsZero() || e.Work.CI != nil {
		t.Fatalf("disabled wake/CI survived card withdrawal: WakeAt=%v Work=%+v", e.WakeAt, e.Work)
	}
	if stale[0].WakeAt != nil || !stale[0].Work.WakeAt.IsZero() || stale[0].Work.CI != nil {
		t.Fatalf("stale snapshot kept disabled wake/CI: %+v", stale[0])
	}
}

func TestWorkReportSnapshotsIsolateMutableFields(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	k := [2]string{"box", "s1"}
	entries := map[[2]string]*db.SessionWork{
		k: {
			MachineID: "box",
			SessionID: "s1",
			TurnAt:    now,
			Work: proto.WorkState{
				Phase:     proto.WorkBlocked,
				On:        proto.WaitUser,
				Agent:     &proto.WorkAgent{MachineID: "box", SessionID: "peer", Label: "peer"},
				Link:      &proto.WorkLink{URL: "https://example.com/1"},
				Artifacts: []proto.WorkArtifact{{Kind: proto.WorkArtifactPR, Ref: "example/repo#1"}},
				Closeout: &proto.Closeout{
					Status:  proto.CloseoutBlocked,
					Did:     []string{"step1"},
					Checked: &proto.CloseoutChecked{Merged: "no"},
				},
				Questions: []proto.Question{{
					Question: "Proceed?",
					Options:  []proto.QuestionOption{{Label: "Yes"}},
				}},
			},
		},
	}

	got := CollectWorkReportSessions(entries, true, func(*proto.WorkState) bool { return true }, func(proto.WorkState) bool { return true })
	if len(got) != 1 {
		t.Fatalf("len(got) = %d, want 1", len(got))
	}
	// Mutate every pointer/slice in the returned snapshot and verify live entry stays untouched.
	got[0].Work.Agent.Label = "mutated"
	got[0].Work.Link.URL = "mutated"
	got[0].Work.Artifacts[0].Ref = "mutated"
	got[0].Work.Closeout.Status = proto.CloseoutDone
	got[0].Work.Closeout.Did[0] = "mutated"
	got[0].Work.Closeout.Checked.Merged = "yes"
	got[0].Work.Questions[0].Question = "mutated"
	got[0].Work.Questions[0].Options[0].Label = "mutated"

	live := entries[k].Work
	if live.Agent.Label != "peer" || live.Link.URL != "https://example.com/1" ||
		live.Artifacts[0].Ref != "example/repo#1" || live.Closeout.Status != proto.CloseoutBlocked ||
		live.Closeout.Did[0] != "step1" || live.Closeout.Checked.Merged != "no" ||
		live.Questions[0].Question != "Proceed?" || live.Questions[0].Options[0].Label != "Yes" {
		t.Fatalf("mutating collected work report corrupted live WorkState: %+v", live)
	}
}

func TestObserveWorkStartedClearsCIWatchAndHandlesZeroSentMap(t *testing.T) {
	turn := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	wake := turn.Add(5 * time.Minute)
	k := [2]string{"box", "ci"}
	entries := map[[2]string]*db.SessionWork{
		k: {
			MachineID: "box",
			SessionID: "ci",
			TurnAt:    turn,
			WakeAt:    &wake,
			Work: proto.WorkState{
				Phase:     proto.WorkBlocked,
				On:        proto.WaitExternal,
				By:        "rule",
				Wait:      "PR checks pending",
				WakeAt:    wake,
				CI:        &proto.WorkCI{Repo: "example/repo", Number: 9, FallbackAt: wake},
				Artifacts: []proto.WorkArtifact{{Kind: proto.WorkArtifactPR, Ref: "example/repo#9"}},
			},
		},
	}

	saved, prev, _, by, _, managed, changed, ok := ObserveWorkStartedEntry(
		k, time.Time{}, true, 2*time.Minute,
		map[[2]string]time.Time{},
		map[[2]string]bool{},
		map[[2]string]uint64{},
		entries,
		map[[2]string]time.Time{}, // absent entry must never look like a recent hub send
		map[[2]string]time.Time{}, // absent entry must never look managed
		map[[2]string]string{},
		map[string]proto.Interaction{},
		nil,
	)
	if !ok || !changed {
		t.Fatalf("ObserveWorkStartedEntry ok=%v changed=%v, want true/true", ok, changed)
	}
	if by != "user" || managed {
		t.Fatalf("absent sent/told misclassified: by=%q managed=%v, want user/false", by, managed)
	}
	if entries[k].Work.CI != nil || saved.Work.CI != nil {
		t.Fatalf("CI watch survived session work start: live=%+v saved=%+v", entries[k].Work.CI, saved.Work.CI)
	}
	if prev.Work.CI == nil {
		t.Fatalf("prev snapshot lost pre-start CI state: %+v", prev.Work)
	}
	// Mutating returned saved snapshot must not alias entries[k].
	saved.Work.Artifacts[0].Ref = "mutated"
	if entries[k].Work.Artifacts[0].Ref != "example/repo#9" {
		t.Fatalf("saved snapshot aliased live entry: %+v", entries[k].Work.Artifacts)
	}
}

func TestSortedWorkCardsAndFinalizeWorkReportOrderDeterministic(t *testing.T) {
	ts := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	cards := map[string]proto.Interaction{}
	for i := range 12 {
		id := fmt.Sprintf("work_%02d", i)
		cards[id] = proto.Interaction{ID: id, CreatedAt: ts}
	}
	first := SortedWorkCards(cards)
	for range 25 {
		got := SortedWorkCards(cards)
		for i := range first {
			if got[i].ID != first[i].ID {
				t.Fatalf("non-deterministic card ordering at %d: %q vs %q", i, got[i].ID, first[i].ID)
			}
		}
	}
	for i := 1; i < len(first); i++ {
		if first[i-1].ID >= first[i].ID {
			t.Fatalf("cards with equal CreatedAt not tie-broken by ID: %q >= %q", first[i-1].ID, first[i].ID)
		}
	}

	// Tuple ordering must sort "a" before "a-b" instead of '/' (47) > '-' (45), and tolerate nil isStale.
	sessions := []assistantwire.SessionWork{
		{MachineID: "a-b", SessionID: "s1"},
		{MachineID: "a", SessionID: "s2"},
		{MachineID: "a", SessionID: "s1"},
	}
	got := FinalizeWorkReportSessions(sessions, nil)
	if len(got) != 3 || got[0].MachineID != "a" || got[0].SessionID != "s1" || got[1].MachineID != "a" || got[1].SessionID != "s2" || got[2].MachineID != "a-b" {
		t.Fatalf("unexpected finalized sort order: %+v", got)
	}
}

func TestStaleWaitHelpersTolerationOfNilEntry(t *testing.T) {
	if ClearStaleExternalWait(nil) {
		t.Fatal("ClearStaleExternalWait(nil) returned true")
	}
	CancelCIWatch(nil)
	ClearWakeOrRuntimeWait(nil)
	RetireTodoWorkEntry(nil, true, time.Now().UTC())
	ClearWake(nil)
}

func TestRapidWorkTickHelpersInvariants(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
		n := rapid.IntRange(1, 12).Draw(t, "entries")
		entries := make(map[[2]string]*db.SessionWork, n)
		cards := map[string]proto.Interaction{}
		for i := range n {
			mid := rapid.SampledFrom([]string{"a", "a-b", "b", "m1"}).Draw(t, fmt.Sprintf("m%d", i))
			sid := fmt.Sprintf("s-%d", i)
			k := [2]string{mid, sid}
			var wakePtr *time.Time
			var wakeVal time.Time
			if rapid.Bool().Draw(t, fmt.Sprintf("wake%d", i)) {
				w := now.Add(time.Duration(rapid.IntRange(-10, 10).Draw(t, fmt.Sprintf("off%d", i))) * time.Minute)
				wakePtr, wakeVal = &w, w
			}
			var ixID string
			if rapid.Bool().Draw(t, fmt.Sprintf("card%d", i)) {
				ixID = fmt.Sprintf("work_%s_%s", mid, sid)
				cards[ixID] = proto.Interaction{ID: ixID, CreatedAt: now.Add(time.Duration(rapid.IntRange(0, 2).Draw(t, fmt.Sprintf("ct%d", i))) * time.Second)}
			}
			var ci *proto.WorkCI
			if wakePtr != nil && rapid.Bool().Draw(t, fmt.Sprintf("ci%d", i)) {
				ci = &proto.WorkCI{Repo: "example/repo", Number: i + 1, FallbackAt: wakeVal}
			}
			entries[k] = &db.SessionWork{
				MachineID:     mid,
				SessionID:     sid,
				TurnAt:        now,
				WakeAt:        wakePtr,
				InteractionID: ixID,
				Work: proto.WorkState{
					Phase:         proto.WorkBlocked,
					On:            proto.WaitExternal,
					By:            "rule",
					Wait:          "PR checks pending",
					WakeAt:        wakeVal,
					InteractionID: wireids.InteractionID(ixID),
					CI:            ci,
					Artifacts:     []proto.WorkArtifact{{Kind: proto.WorkArtifactPR, Ref: fmt.Sprintf("example/repo#%d", i+1)}},
				},
			}
		}

		// Snapshot collection must isolate slices from live state.
		collected := CollectWorkReportSessions(entries, true, func(*proto.WorkState) bool { return true }, func(proto.WorkState) bool { return true })
		for idx := range collected {
			if len(collected[idx].Work.Artifacts) > 0 {
				collected[idx].Work.Artifacts[0].Ref = "mutated"
			}
		}
		for _, e := range entries {
			if len(e.Work.Artifacts) > 0 && e.Work.Artifacts[0].Ref == "mutated" {
				t.Fatal("CollectWorkReportSessions leaked live Artifacts slice")
			}
		}

		// FinalizeWorkReportSessions must sort strictly by (MachineID, SessionID).
		finalized := FinalizeWorkReportSessions(collected, nil)
		for i := 1; i < len(finalized); i++ {
			a, b := finalized[i-1], finalized[i]
			if a.MachineID > b.MachineID || (a.MachineID == b.MachineID && a.SessionID > b.SessionID) {
				t.Fatalf("non-monotonic finalized order: %+v before %+v", a, b)
			}
		}

		// SortedWorkCards must be strictly sorted by (CreatedAt, ID).
		sortedCards := SortedWorkCards(cards)
		for i := 1; i < len(sortedCards); i++ {
			a, b := sortedCards[i-1], sortedCards[i]
			if b.CreatedAt.Before(a.CreatedAt) || (a.CreatedAt.Equal(b.CreatedAt) && a.ID > b.ID) {
				t.Fatalf("non-monotonic card order: %+v before %+v", a, b)
			}
		}

		// Disabling triage must clear BOTH cards and wakes on every entry.
		_ = PruneStaleTriageEntries(entries, cards, false, false, func(proto.WorkState) bool { return false }, func(proto.WorkState) bool { return false }, "pending")
		if len(cards) != 0 {
			t.Fatalf("cards remained after disabling triage: %d", len(cards))
		}
		for k, e := range entries {
			if e.InteractionID != "" || e.WakeAt != nil || e.Work.CI != nil {
				t.Fatalf("entry %v kept stale card/wake/CI after disable: %+v", k, e)
			}
		}
	})
}

func TestBeginTriageTurnLockedProceedsForUnsettledSupervisorReport(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	k := [2]string{"box", "s1"}
	sess := proto.Session{SessionID: "s1", MachineID: "box", Status: proto.StatusDone, UpdatedAt: now}
	noopRetire := func(proto.Session, db.SessionWork) (db.SessionWork, bool) { return db.SessionWork{}, false }

	reportEntries := map[[2]string]*db.SessionWork{
		k: {MachineID: "box", SessionID: "s1", TurnAt: now, Work: proto.WorkState{Phase: proto.WorkDone, By: "report"}},
	}
	proceed, _, last, had, _ := BeginTriageTurnLocked(k, sess, false, false, false, false,
		reportEntries, map[[2]string]bool{}, map[[2]string]uint64{}, noopRetire, func() {})
	if !proceed || !had || last.Work.By != "report" {
		t.Fatalf("unsettled report entry should proceed to final settlement: proceed=%v had=%v last=%+v", proceed, had, last)
	}

	settledEntries := map[[2]string]*db.SessionWork{
		k: {MachineID: "box", SessionID: "s1", TurnAt: now, Work: proto.WorkState{Phase: proto.WorkDone, By: "rule"}},
	}
	proceed, _, _, _, _ = BeginTriageTurnLocked(k, sess, false, false, false, false,
		settledEntries, map[[2]string]bool{}, map[[2]string]uint64{}, noopRetire, func() {})
	if proceed {
		t.Fatal("settled rule entry on the same turn must not re-triage")
	}
}

func TestSupervisorReportWorkHelpers(t *testing.T) {
	t0 := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	reportRow := SupervisorReportWorkRow("box", "s1", proto.WorkState{
		Phase:    proto.WorkBlocked,
		On:       proto.WaitUser,
		By:       closeout.WorkByReport,
		Closeout: &proto.Closeout{Status: proto.CloseoutBlocked, Unblock: "user", Waiting: "Confirm?"},
	}, t0.Add(5*time.Second), false, time.Time{})
	entries := map[[2]string]*db.SessionWork{{"box", "s1"}: &reportRow}
	started := map[[2]string]time.Time{{"box", "s1"}: t0}

	got, ok := CurrentTurnSupervisorWork(entries, started, "box", "box-alias", "s1")
	if !ok || got.Phase != proto.WorkBlocked || got.By != closeout.WorkByReport {
		t.Fatalf("CurrentTurnSupervisorWork = %+v, %v", got, ok)
	}
	// Mutating copy must not alias live entry.
	got.Closeout.Waiting = "mutated"
	if entries[[2]string{"box", "s1"}].Work.Closeout.Waiting != "Confirm?" {
		t.Fatal("CurrentTurnSupervisorWork aliased stored Closeout")
	}

	// Clearing an active unsettled supervisor report wipes Work so stale reports never hijack triage.
	cleared, changed := ClearSupervisorReportWork(reportRow, true, t0)
	if !changed || cleared.Work.By != "" || cleared.Work.Closeout != nil || cleared.Work.Phase != "" {
		t.Fatalf("ClearSupervisorReportWork active = %+v, %v", cleared, changed)
	}

	// Clearing when no active supervisor report exists returns an empty row (no InteractionID) with ok=false.
	settled := db.SessionWork{
		MachineID: "box", SessionID: "s1", InteractionID: "ix_keep",
		Work: proto.WorkState{Phase: proto.WorkDone, By: "rule", At: t0.Add(5 * time.Second), Closeout: &proto.Closeout{Status: proto.CloseoutDone}},
	}
	noop, changed := ClearSupervisorReportWork(settled, true, t0)
	if changed || noop.InteractionID != "" {
		t.Fatalf("ClearSupervisorReportWork on settled row must be no-op with empty InteractionID: %+v, %v", noop, changed)
	}
}
