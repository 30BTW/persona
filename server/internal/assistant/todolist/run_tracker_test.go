package todolist_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestRunTrackerSuppressesUnrelatedAndWorkingJitter(t *testing.T) {
	var tracker todolist.RunTracker
	base := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	watched := map[string][]time.Time{"s-linked": nil}

	linked := proto.Session{
		SessionID:  "s-linked",
		Title:      "Ship fix",
		State:      proto.StateWorking,
		Status:     proto.StatusWorking,
		StateSince: base,
		UpdatedAt:  base,
		Activity:   "reading files",
		LastText:   "step 1",
		Rev:        1,
	}
	unrelated := proto.Session{
		SessionID: "s-other",
		Title:     "Chat",
		State:     proto.StateIdle,
		Status:    proto.StatusIdle,
		UpdatedAt: base,
	}

	// First observation seeds the baseline for (raw, box).
	if !tracker.Changed("raw", "box", watched, []proto.Session{linked, unrelated}) {
		t.Fatal("initial observation must seed tracker and report changed")
	}
	// Identical repeat is unchanged.
	if tracker.Changed("raw", "box", watched, []proto.Session{linked, unrelated}) {
		t.Fatal("identical session snapshot unexpectedly reported changed")
	}

	// Unrelated session transitions (working, asking, new unrelated session, removed unrelated)
	// must never trigger a task-run change.
	unrelatedAsking := unrelated
	unrelatedAsking.State = proto.StateNeedsYou
	unrelatedAsking.Status = proto.StatusBlocked
	unrelatedAsking.PendingInteractions = 1
	unrelatedAsking.Asks = "Unrelated question?"
	extraUnrelated := proto.Session{SessionID: "s-extra", State: proto.StateWorking, Status: proto.StatusWorking, UpdatedAt: base.Add(time.Second)}
	if tracker.Changed("raw", "box", watched, []proto.Session{linked, unrelatedAsking, extraUnrelated}) {
		t.Fatal("unrelated session activity unexpectedly triggered RunTracker.Changed")
	}

	// Streaming progress jitter on an actively working linked session must not trigger.
	linkedTick := linked
	linkedTick.Activity = "running tests"
	linkedTick.LastText = "step 42 output"
	linkedTick.UpdatedAt = base.Add(15 * time.Second)
	linkedTick.Rev = 99
	linkedTick.ContextTokens = 45000
	if tracker.Changed("raw", "box", watched, []proto.Session{linkedTick, unrelatedAsking}) {
		t.Fatal("working-agent streaming jitter unexpectedly triggered RunTracker.Changed")
	}

	// Separate source scopes (raw vs fleet) keep independent baselines without oscillating.
	decorated := linkedTick
	decorated.Work = &proto.WorkState{Phase: proto.WorkWorking}
	if !tracker.Changed("fleet", "box", watched, []proto.Session{decorated}) {
		t.Fatal("first fleet-scope observation must seed independently")
	}
	if tracker.Changed("raw", "box", watched, []proto.Session{linkedTick}) {
		t.Fatal("raw scope oscillated after fleet scope seeded")
	}
	if tracker.Changed("fleet", "box", watched, []proto.Session{decorated}) {
		t.Fatal("fleet scope oscillated after raw scope checked")
	}
}

func TestRunTrackerDetectsAllTaskRelevantChanges(t *testing.T) {
	base := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	mkWorking := func() proto.Session {
		return proto.Session{
			SessionID:  "s1",
			Title:      "Worker",
			State:      proto.StateWorking,
			Status:     proto.StatusWorking,
			StateSince: base,
			UpdatedAt:  base,
		}
	}

	cases := []struct {
		name   string
		mutate func([]proto.Session) []proto.Session
	}{
		{"working_to_asks", func(in []proto.Session) []proto.Session {
			in[0].State, in[0].Status, in[0].PendingInteractions, in[0].Asks = proto.StateNeedsYou, proto.StatusBlocked, 1, "Approve?"
			return in
		}},
		{"working_to_idle", func(in []proto.Session) []proto.Session {
			in[0].State, in[0].Status = proto.StateIdle, proto.StatusIdle
			return in
		}},
		{"disappears", func([]proto.Session) []proto.Session { return nil }},
		{"awaiting_first_message", func(in []proto.Session) []proto.Session {
			in[0].AwaitingFirstMessage = true
			return in
		}},
		{"terminal_capability", func(in []proto.Session) []proto.Session {
			in[0].PaneID = "pane-1"
			return in
		}},
		{"non_working_title_changed", func(in []proto.Session) []proto.Session {
			in[0].State, in[0].Status = proto.StateIdle, proto.StatusIdle
			in[0].Title = "Renamed worker"
			return in
		}},
		{"work_closeout_waiting", func(in []proto.Session) []proto.Session {
			in[0].Work = &proto.WorkState{
				Phase:    proto.WorkBlocked,
				Closeout: &proto.Closeout{Status: proto.CloseoutBlocked, Waiting: "CI check"},
			}
			return in
		}},
		{"non_working_attention_reason", func(in []proto.Session) []proto.Session {
			in[0].State, in[0].Status, in[0].AttentionReason = proto.StateNeedsYou, proto.StatusBlocked, "Needs approval"
			return in
		}},
		{"zero_state_since_updated_at", func(in []proto.Session) []proto.Session {
			in[0].StateSince = time.Time{}
			in[0].UpdatedAt = base.Add(5 * time.Second)
			return in
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var tracker todolist.RunTracker
			watched := map[string][]time.Time{"s1": nil}
			seed := []proto.Session{mkWorking()}
			if !tracker.Changed("raw", "box", watched, seed) {
				t.Fatal("seed did not report changed")
			}
			mutated := tc.mutate([]proto.Session{mkWorking()})
			if !tracker.Changed("raw", "box", watched, mutated) {
				t.Fatalf("case %s did not trigger RunTracker.Changed", tc.name)
			}
		})
	}
}

func TestRunTrackerSeenBoundaryAndUnlinkCleanup(t *testing.T) {
	var tracker todolist.RunTracker
	base := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	seenAt := base.Add(10 * time.Second)
	parentSeenAt := base.Add(30 * time.Second)
	watched := map[string][]time.Time{"s1": {seenAt, parentSeenAt}}

	run := proto.Session{
		SessionID:  "s1",
		State:      proto.StateWorking,
		Status:     proto.StatusWorking,
		StateSince: base,
		UpdatedAt:  base,
	}
	if !tracker.Changed("raw", "box", watched, []proto.Session{run}) {
		t.Fatal("initial seed must report changed")
	}

	// Still at or before both SeenAt timestamps -> no change.
	run.UpdatedAt = seenAt
	if tracker.Changed("raw", "box", watched, []proto.Session{run}) {
		t.Fatal("timestamp not strictly after SeenAt unexpectedly changed")
	}

	// Crossing child SeenAt triggers once, then stabilizes until crossing parent SeenAt.
	run.UpdatedAt = seenAt.Add(time.Second)
	if !tracker.Changed("raw", "box", watched, []proto.Session{run}) {
		t.Fatal("crossing child SeenAt must trigger change")
	}
	run.UpdatedAt = seenAt.Add(5 * time.Second)
	if tracker.Changed("raw", "box", watched, []proto.Session{run}) {
		t.Fatal("subsequent tick after crossing child SeenAt unexpectedly triggered")
	}

	// Crossing parent SeenAt triggers once, then stabilizes for all further working ticks.
	run.UpdatedAt = parentSeenAt.Add(time.Second)
	if !tracker.Changed("raw", "box", watched, []proto.Session{run}) {
		t.Fatal("crossing parent SeenAt must trigger change")
	}
	run.UpdatedAt = parentSeenAt.Add(time.Minute)
	if tracker.Changed("raw", "box", watched, []proto.Session{run}) {
		t.Fatal("subsequent tick after crossing all SeenAt boundaries unexpectedly triggered")
	}

	// Closing/unlinking all runs on machine clears scope without reporting a spurious change.
	if tracker.Changed("raw", "box", nil, []proto.Session{run}) {
		t.Fatal("empty watched set must not report changed")
	}
}

func TestRouteCardStateChangeAndHelpers(t *testing.T) {
	type fakeTodo struct {
		seenAt   *time.Time
		partOf   string
		parkedID string
	}
	t1 := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Minute)
	active := map[[2]string]string{
		{"box", "run-child"}:         "child",
		{"parent-box", "run-parent"}: "parent",
	}
	todos := map[string]*fakeTodo{
		"child":  {seenAt: &t1, partOf: "parent"},
		"parent": {seenAt: &t2, parkedID: "ix-parked"},
	}

	watched := todolist.WatchedRunsOn("box", active, todos, func(f *fakeTodo) (*time.Time, string) { return f.seenAt, f.partOf })
	if len(watched["run-child"]) != 2 {
		t.Fatalf("expected self + ancestor seenAt, got %v", watched["run-child"])
	}
	if !todolist.HasActiveRunOn("box", active) || todolist.HasActiveRunOn("other", active) {
		t.Fatal("HasActiveRunOn mismatch")
	}
	ids := todolist.ActiveRunTodoIDs(map[string]bool{"box": true}, active)
	if !ids["child"] || len(ids) != 1 {
		t.Fatalf("ActiveRunTodoIDs mismatch: %v", ids)
	}

	var tracker todolist.RunTracker
	var marked []string
	treeRefreshed := 0
	foldPlace := func(mid, sid string) (string, string, string, string, []string) {
		switch sid {
		case "nested-leaf":
			return "", "top-unrelated", "", "", []string{"run-child"}
		case "side-leaf":
			return "", "top-unrelated", "", "run-child", nil
		default:
			return "", "", "", "", nil
		}
	}
	events := todolist.NewRunEvents(
		&tracker,
		func(m string) string { return m },
		foldPlace,
		func(fn func(map[[2]string]string, map[string]*fakeTodo)) { fn(active, todos) },
		func(f *fakeTodo) (*time.Time, string) { return f.seenAt, f.partOf },
		func(f *fakeTodo) string { return f.parkedID },
		func(m string, _ bool) { marked = append(marked, m) },
		func(m string) bool { return m == "tree-box" },
		func() { treeRefreshed++ },
	)

	// Unrelated session on non-tree machine: neither marks nor refreshes tree.
	events.CardStateChanged(proto.Interaction{ID: "ix-1", MachineID: "box", SessionID: "unrelated"})
	if len(marked) != 0 || treeRefreshed != 0 {
		t.Fatalf("unrelated card unexpectedly triggered mark=%v tree=%d", marked, treeRefreshed)
	}

	// Unrelated session on a direction-tree machine refreshes tree without marking task runs.
	events.CardStateChanged(proto.Interaction{ID: "ix-2", MachineID: "tree-box", SessionID: "unrelated"})
	if len(marked) != 0 || treeRefreshed != 1 {
		t.Fatalf("tree machine card expected tree=1 mark=nil, got mark=%v tree=%d", marked, treeRefreshed)
	}

	// Linked session and folded cross-machine parent both mark their machines.
	events.CardStateChanged(proto.Interaction{
		ID: "ix-3", MachineID: "box", SessionID: "run-child",
		FoldedUnder: "run-parent", FoldedUnderMachineID: "parent-box",
	})
	if len(marked) != 2 || marked[0] != "box" || marked[1] != "parent-box" {
		t.Fatalf("linked folded card expected [box parent-box], got %v", marked)
	}

	// Nested folded card whose intermediate via ancestor is bound to a task must mark mid.
	marked = nil
	events.CardStateChanged(proto.Interaction{ID: "ix-via", MachineID: "box", SessionID: "nested-leaf"})
	if len(marked) != 1 || marked[0] != "box" {
		t.Fatalf("via-ancestor folded card expected [box], got %v", marked)
	}

	// Folded card whose explicit FoldedUnder diverges from current foldPlacement skips stale via rows.
	marked = nil
	events.CardStateChanged(proto.Interaction{
		ID: "ix-via-diverged", MachineID: "box", SessionID: "nested-leaf", FoldedUnder: "other-parent",
	})
	if len(marked) != 0 {
		t.Fatalf("diverged FoldedUnder unexpectedly marked %v", marked)
	}

	// Folded card whose inferred side from foldPlacement is bound to a task must mark mid.
	marked = nil
	events.CardStateChanged(proto.Interaction{ID: "ix-side", MachineID: "box", SessionID: "side-leaf"})
	if len(marked) != 1 || marked[0] != "box" {
		t.Fatalf("inferred-side folded card expected [box], got %v", marked)
	}

	// Parked interaction evidence ID also triggers mark on the interaction's machine.
	marked = nil
	events.CardStateChanged(proto.Interaction{ID: "ix-parked", MachineID: "other", SessionID: "unrelated"})
	if len(marked) != 1 || marked[0] != "other" {
		t.Fatalf("parked interaction expected [other], got %v", marked)
	}

	// SessionsChanged marks on first linked snapshot, then suppresses unrelated jitter.
	marked = nil
	sessions := []proto.Session{{SessionID: "run-child", State: proto.StateWorking, Status: proto.StatusWorking, StateSince: t1, UpdatedAt: t1}}
	if !events.SessionsChanged("fleet", "box", sessions, true) || len(marked) != 1 {
		t.Fatalf("initial SessionsChanged expected mark, got %v", marked)
	}
	marked = nil
	sessions = append(sessions, proto.Session{SessionID: "unrelated", State: proto.StateWorking, Status: proto.StatusWorking, UpdatedAt: t2})
	if events.SessionsChanged("fleet", "box", sessions, true) || len(marked) != 0 {
		t.Fatalf("unrelated session jitter unexpectedly marked %v", marked)
	}
}

func BenchmarkRunTrackerUnrelatedJitter(b *testing.B) {
	var tracker todolist.RunTracker
	base := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	watched := make(map[string][]time.Time, 10)
	sessions := make([]proto.Session, 0, 210)
	for i := range 10 {
		id := fmt.Sprintf("linked-%d", i)
		watched[id] = nil
		sessions = append(sessions, proto.Session{
			SessionID:  id,
			Title:      "Task worker",
			State:      proto.StateWorking,
			Status:     proto.StatusWorking,
			StateSince: base,
			UpdatedAt:  base,
		})
	}
	for i := range 200 {
		sessions = append(sessions, proto.Session{
			SessionID: fmt.Sprintf("unrelated-%d", i),
			Title:     "Other session",
			State:     proto.StateWorking,
			Status:    proto.StatusWorking,
			UpdatedAt: base,
		})
	}
	tracker.Changed("fleet", "box", watched, sessions)

	b.ReportAllocs()
	b.ResetTimer()
	for i := range b.N {
		sessions[0].UpdatedAt = base.Add(time.Duration(i+1) * time.Millisecond)
		sessions[0].Activity = "tool step"
		sessions[20].Rev = int64(i + 1)
		if tracker.Changed("fleet", "box", watched, sessions) {
			b.Fatal("unexpected change on jitter tick")
		}
	}
}
