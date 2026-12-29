package db

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// TestRapidAgentMembershipSettlementInvariant exercises randomized sequences of single- and
// multi-agent membership writes (link, re-link, move across todos, unlink, release, snapshot
// start_error, space unlink/transfer/rename-void with and without KeptLinks), turn-start guards
// (StartTodoWorkForAgent), SettleTodoWork, and non-running canonical state overrides against a
// reference model in PostgreSQL.
//
// Invariants checked after every operation:
//  1. A non-completed todo in running never survives with zero active linked agents once an
//     unlink, release, move, space removal, or start_error update leaves zero active links.
//  2. Multi-agent todos with at least one remaining active agent keep running without spurious
//     settlement or revision bumps.
//  3. Non-running canonical execution states (queued, waiting_owner, waiting_agent_input,
//     waiting_external, needs_review, start_failed) and completed lifecycles are never altered
//     by unlink/release/move/space-removal settlement.
//  4. StartTodoWorkForAgent transitions idle -> running only for an actively linked agent
//     (released_at IS NULL, dismissed_at IS NULL, start_error == "") on a non-completed todo.
//  5. run_epoch never decreases, settles preserve run_epoch, and state_revision advances
//     monotonically on every canonical transition.
func TestRapidAgentMembershipSettlementInvariant(t *testing.T) {
	d := open(t)
	ctx := t.Context()

	type modelLink struct {
		todoID     string
		released   bool
		dismissed  bool
		startError string
		source     string
		via        string
	}
	isActive := func(l modelLink) bool {
		return !l.released && !l.dismissed && l.startError == ""
	}
	type modelTodo struct {
		id       string
		state    TodoStateRecord
		revision int64
	}
	completed := func(lifecycle string) bool {
		return lifecycle == "closed" || lifecycle == "delivered" || lifecycle == "cancelled"
	}
	sameState := func(a, b TodoStateRecord) bool {
		canWaitEq := (a.CanWait == nil && b.CanWait == nil) || (a.CanWait != nil && b.CanWait != nil && *a.CanWait == *b.CanWait)
		wakeAtEq := (a.WakeAt == nil && b.WakeAt == nil) || (a.WakeAt != nil && b.WakeAt != nil && *a.WakeAt == *b.WakeAt)
		return a.Lifecycle == b.Lifecycle &&
			a.CloseReason == b.CloseReason &&
			a.ExecutionState == b.ExecutionState &&
			a.AskID == b.AskID &&
			a.WaitActor == b.WaitActor &&
			canWaitEq &&
			a.WaitSource == b.WaitSource &&
			a.WaitReference == b.WaitReference &&
			a.Wake == b.Wake &&
			wakeAtEq &&
			a.ReopenEpoch == b.ReopenEpoch &&
			a.RunEpoch == b.RunEpoch &&
			a.RepoRevision == b.RepoRevision
	}
	clearWaitFields := func(st *TodoStateRecord) {
		st.AskID = ""
		st.WaitActor = ""
		st.CanWait = nil
		st.WaitSource = ""
		st.WaitReference = ""
		st.Wake = ""
		st.WakeAt = nil
	}

	var runSeq int
	// Capture a wall-clock base once so SetTodoSomeday (which compares until against real time.Now())
	// always receives a future timestamp regardless of the calendar date the suite runs on.
	suiteNow := time.Now().UTC().Truncate(time.Second)
	rapid.Check(t, func(rt *rapid.T) {
		runSeq++
		prefix := fmt.Sprintf("rp%d_", runSeq)
		base := suiteNow.Add(-2 * time.Hour)
		tick := 0
		nextAt := func() time.Time {
			tick++
			return base.Add(time.Duration(tick) * time.Second)
		}

		todoIDs := []string{prefix + "t0", prefix + "t1"}
		sessIDs := []string{prefix + "s0", prefix + "s1", prefix + "s2"}
		spaceName := prefix + "sp"
		spaceTaken := prefix + "sp_taken"
		spaceVia := "box/" + spaceName

		todos := make(map[string]*modelTodo, len(todoIDs))
		for _, id := range todoIDs {
			createTodoState(t, d, id, nextAt())
			row := readTodoState(t, d, id)
			// New rows are unmaterialized until the first canonical write observes them as open/idle.
			st := row.State
			if st.Lifecycle == "" {
				st.Lifecycle = "open"
			}
			if st.ExecutionState == "" {
				st.ExecutionState = "idle"
			}
			todos[id] = &modelTodo{
				id:       id,
				state:    st,
				revision: row.revision,
			}
		}
		// Links keyed by (todoID, sessionID); each active session belongs to at most one todo.
		links := map[[2]string]modelLink{}
		spaceOwner := ""

		activeCount := func(todoID string) int {
			n := 0
			for _, l := range links {
				if l.todoID == todoID && isActive(l) {
					n++
				}
			}
			return n
		}
		settleModel := func(todoID string) {
			mt := todos[todoID]
			if !completed(mt.state.Lifecycle) && mt.state.ExecutionState == "running" && activeCount(todoID) == 0 {
				mt.state.ExecutionState = "idle"
				clearWaitFields(&mt.state)
				mt.revision++
			}
		}
		// Remove unreleased links for sessID from every other todo (matching LinkTodoAgentWithSource's cross-todo release).
		moveSessionFromOthers := func(dstTodoID, sessID string) {
			var movedFrom []string
			for k, l := range links {
				if k[1] == sessID && k[0] != dstTodoID && !l.released {
					l.released = true
					links[k] = l
					movedFrom = append(movedFrom, k[0])
				}
			}
			for _, srcID := range movedFrom {
				settleModel(srcID)
			}
		}
		removeSpaceLinks := func(owner string, kept KeptLinks) {
			removedAny := false
			for k, l := range links {
				if k[0] == owner && l.source == "space" && l.via == spaceVia {
					if len(kept.Sessions) > 0 {
						// keepTodoAgentsTx converts space links into manual released+dismissed rows.
						l.source = "manual"
						l.via = ""
						l.released = true
						l.dismissed = true
						links[k] = l
					} else {
						delete(links, k)
					}
					removedAny = true
				}
			}
			if removedAny {
				settleModel(owner)
			}
		}
		verifyModel := func(step string) {
			for _, id := range todoIDs {
				mt := todos[id]
				got := readTodoState(t, d, id)
				gotState := got.State
				if gotState.Lifecycle == "" {
					gotState.Lifecycle = "open"
				}
				if gotState.ExecutionState == "" {
					gotState.ExecutionState = "idle"
				}
				if !sameState(gotState, mt.state) || got.revision != mt.revision {
					rt.Fatalf("step %s todo %s: db=(state=%+v rev=%d), model=(state=%+v rev=%d) active=%d",
						step, id, gotState, got.revision, mt.state, mt.revision, activeCount(id))
				}
			}
		}

		canWaitFalse := false
		nonRunningTargets := []TodoStateRecord{
			{Lifecycle: "open", ExecutionState: "queued"},
			{Lifecycle: "open", ExecutionState: "waiting_owner", AskID: "ask-rapid", CanWait: &canWaitFalse},
			{Lifecycle: "open", ExecutionState: "waiting_agent_input", AskID: "ask-agent", WaitActor: "owner"},
			{Lifecycle: "open", ExecutionState: "waiting_external", WaitSource: "pull_request", WaitReference: "org/repo#1", Wake: "on_event"},
			{Lifecycle: "open", ExecutionState: "needs_review"},
			{Lifecycle: "open", ExecutionState: "start_failed"},
		}

		steps := rapid.IntRange(6, 20).Draw(rt, "steps")
		for i := range steps {
			op := rapid.SampledFrom([]string{
				"link_manual",
				"link_with_error",
				"link_space_agent",
				"unlink",
				"release",
				"snapshot_error",
				"start_work_for_agent",
				"settle_work",
				"unlink_space",
				"transfer_space",
				"set_non_running",
				"toggle_lifecycle",
			}).Draw(rt, fmt.Sprintf("op_%d", i))
			tid := rapid.SampledFrom(todoIDs).Draw(rt, fmt.Sprintf("todo_%d", i))
			sid := rapid.SampledFrom(sessIDs).Draw(rt, fmt.Sprintf("sess_%d", i))
			mt := todos[tid]

			switch op {
			case "link_manual":
				at := nextAt()
				_, err := d.LinkTodoAgentWithSource(ctx, tid, "box", sid, "Worker", "/repo", "claude", "", "manual", "", at)
				if completed(mt.state.Lifecycle) {
					if !errors.Is(err, ErrTodoCompleted) {
						rt.Fatalf("link_manual on completed todo: err=%v, want ErrTodoCompleted", err)
					}
					break
				}
				if err != nil {
					rt.Fatalf("link_manual: %v", err)
				}
				moveSessionFromOthers(tid, sid)
				links[[2]string{tid, sid}] = modelLink{todoID: tid, source: "manual"}
				if mt.state.ExecutionState == "idle" || mt.state.ExecutionState == "queued" {
					if mt.state.ExecutionState == "idle" {
						mt.state.RunEpoch++
					}
					mt.state.ExecutionState = "running"
					clearWaitFields(&mt.state)
					mt.revision++
				}

			case "link_with_error":
				at := nextAt()
				_, err := d.LinkTodoAgentWithSource(ctx, tid, "box", sid, "Worker", "/repo", "claude", "launch failed", "manual", "", at)
				if completed(mt.state.Lifecycle) {
					if !errors.Is(err, ErrTodoCompleted) {
						rt.Fatalf("link_with_error on completed todo: err=%v, want ErrTodoCompleted", err)
					}
					break
				}
				if err != nil {
					rt.Fatalf("link_with_error: %v", err)
				}
				moveSessionFromOthers(tid, sid)
				links[[2]string{tid, sid}] = modelLink{todoID: tid, startError: "launch failed", source: "manual"}
				settleModel(tid)

			case "link_space_agent":
				at := nextAt()
				if spaceOwner != tid {
					kept := KeptLinks{}
					if spaceOwner != "" && rapid.Bool().Draw(rt, fmt.Sprintf("kept_on_attach_%d", i)) {
						kept = KeptLinks{Sessions: sessIDs, At: at}
					}
					oldOwner, err := d.LinkTodoSpace(ctx, tid, "box", spaceName, at, kept)
					if completed(mt.state.Lifecycle) {
						if !errors.Is(err, ErrTodoCompleted) {
							rt.Fatalf("LinkTodoSpace on completed todo: err=%v, want ErrTodoCompleted", err)
						}
						break
					}
					if err != nil {
						rt.Fatalf("LinkTodoSpace: %v", err)
					}
					if oldOwner != "" {
						removeSpaceLinks(oldOwner, kept)
					}
					spaceOwner = tid
				}
				at2 := nextAt()
				_, err := d.LinkTodoAgentWithSource(ctx, tid, "box", sid, "Space worker", "/repo", "claude", "", "space", spaceVia, at2)
				if completed(mt.state.Lifecycle) {
					if !errors.Is(err, ErrTodoCompleted) {
						rt.Fatalf("link_space_agent on completed todo: err=%v, want ErrTodoCompleted", err)
					}
					break
				}
				if err != nil {
					rt.Fatalf("link_space_agent: %v", err)
				}
				moveSessionFromOthers(tid, sid)
				links[[2]string{tid, sid}] = modelLink{todoID: tid, source: "space", via: spaceVia}
				if mt.state.ExecutionState == "idle" || mt.state.ExecutionState == "queued" {
					if mt.state.ExecutionState == "idle" {
						mt.state.RunEpoch++
					}
					mt.state.ExecutionState = "running"
					clearWaitFields(&mt.state)
					mt.revision++
				}

			case "unlink":
				if err := d.UnlinkTodoAgent(ctx, tid, "box", sid); err != nil {
					rt.Fatalf("UnlinkTodoAgent: %v", err)
				}
				key := [2]string{tid, sid}
				l := links[key]
				l.todoID = tid
				l.released = true
				l.dismissed = true
				links[key] = l
				settleModel(tid)

			case "release":
				at := nextAt()
				if err := d.ReleaseTodoAgent(ctx, tid, "box", sid, at); err != nil {
					rt.Fatalf("ReleaseTodoAgent: %v", err)
				}
				key := [2]string{tid, sid}
				if l, ok := links[key]; ok && !l.released {
					l.released = true
					links[key] = l
					settleModel(tid)
				}

			case "snapshot_error":
				if err := d.UpdateTodoAgentSnapshot(ctx, "box", sid, "Worker", "crash"); err != nil {
					rt.Fatalf("UpdateTodoAgentSnapshot: %v", err)
				}
				var affected []string
				for k, l := range links {
					if k[1] == sid && !l.released && !l.dismissed && l.startError == "" {
						l.startError = "crash"
						links[k] = l
						affected = append(affected, k[0])
					}
				}
				for _, aid := range affected {
					settleModel(aid)
				}

			case "start_work_for_agent":
				err := d.StartTodoWorkForAgent(ctx, tid, "box", sid)
				l, ok := links[[2]string{tid, sid}]
				linked := ok && isActive(l)
				if !completed(mt.state.Lifecycle) && !linked {
					if !errors.Is(err, ErrTodoAgentNotLinked) {
						rt.Fatalf("StartTodoWorkForAgent unlinked err=%v, want ErrTodoAgentNotLinked", err)
					}
				} else if err != nil {
					rt.Fatalf("StartTodoWorkForAgent: %v", err)
				} else if !completed(mt.state.Lifecycle) && mt.state.ExecutionState == "idle" {
					mt.state.ExecutionState = "running"
					clearWaitFields(&mt.state)
					mt.state.RunEpoch++
					mt.revision++
				}

			case "settle_work":
				changed, err := d.SettleTodoWork(ctx, tid, nil)
				if err != nil {
					rt.Fatalf("SettleTodoWork: %v", err)
				}
				wantChanged := !completed(mt.state.Lifecycle) && mt.state.ExecutionState == "running"
				if changed != wantChanged {
					rt.Fatalf("SettleTodoWork changed=%v, want %v", changed, wantChanged)
				}
				if wantChanged {
					mt.state.ExecutionState = "idle"
					clearWaitFields(&mt.state)
					mt.revision++
				}

			case "unlink_space":
				if spaceOwner == "" {
					continue
				}
				at := nextAt()
				kept := KeptLinks{}
				if rapid.Bool().Draw(rt, fmt.Sprintf("kept_unlink_%d", i)) {
					kept = KeptLinks{Sessions: sessIDs, At: at}
				}
				owner := spaceOwner
				if err := d.UnlinkTodoSpace(ctx, owner, "box", spaceName, kept); err != nil {
					rt.Fatalf("UnlinkTodoSpace: %v", err)
				}
				removeSpaceLinks(owner, kept)
				spaceOwner = ""

			case "transfer_space":
				if spaceOwner == "" {
					continue
				}
				at := nextAt()
				kept := KeptLinks{}
				if rapid.Bool().Draw(rt, fmt.Sprintf("kept_transfer_%d", i)) {
					kept = KeptLinks{Sessions: sessIDs, At: at}
				}
				other := todoIDs[0]
				if spaceOwner == other {
					other = todoIDs[1]
				}
				if completed(todos[other].state.Lifecycle) {
					continue
				}
				if rapid.Bool().Draw(rt, fmt.Sprintf("rename_void_%d", i)) {
					// Rename conflict voiding spaceOwner's space into other's already-taken space.
					if _, err := d.LinkTodoSpace(ctx, other, "box", spaceTaken, at, KeptLinks{}); err != nil {
						rt.Fatalf("LinkTodoSpace taken: %v", err)
					}
					voided, err := d.RenameTodoSpace(ctx, "box", spaceName, spaceTaken, kept)
					if err != nil || !voided {
						rt.Fatalf("RenameTodoSpace voided=%v err=%v", voided, err)
					}
					removeSpaceLinks(spaceOwner, kept)
					spaceOwner = ""
					// Clean up spaceTaken so future iterations can reuse it cleanly.
					if err := d.UnlinkTodoSpace(ctx, other, "box", spaceTaken, KeptLinks{}); err != nil {
						rt.Fatalf("cleanup spaceTaken: %v", err)
					}
				} else {
					oldOwner, err := d.LinkTodoSpace(ctx, other, "box", spaceName, at, kept)
					if err != nil || oldOwner != spaceOwner {
						rt.Fatalf("LinkTodoSpace transfer oldOwner=%q want=%q err=%v", oldOwner, spaceOwner, err)
					}
					removeSpaceLinks(oldOwner, kept)
					spaceOwner = other
				}

			case "set_non_running":
				if completed(mt.state.Lifecycle) || mt.state.Lifecycle == "someday" {
					continue
				}
				target := rapid.SampledFrom(nonRunningTargets).Draw(rt, fmt.Sprintf("target_%d", i))
				target.ReopenEpoch = mt.state.ReopenEpoch
				target.RunEpoch = mt.state.RunEpoch
				target.RepoRevision = mt.state.RepoRevision
				cur := readTodoState(t, d, tid)
				if err := d.WriteTodoState(ctx, cur, target, TodoStateProjection{Todo: cur.Legacy}); err != nil {
					rt.Fatalf("WriteTodoState(%s): %v", target.ExecutionState, err)
				}
				mt.state = target
				mt.revision++

			case "toggle_lifecycle":
				at := nextAt()
				switch mt.state.Lifecycle {
				case "open":
					if rapid.Bool().Draw(rt, fmt.Sprintf("someday_%d", i)) {
						later := time.Now().UTC().Add(48 * time.Hour).Truncate(time.Second)
						if _, err := d.SetTodoSomeday(ctx, tid, &later); err != nil {
							rt.Fatalf("SetTodoSomeday: %v", err)
						}
						mt.state.Lifecycle = "someday"
						if mt.state.ExecutionState == "queued" {
							mt.state.ExecutionState = "idle"
							clearWaitFields(&mt.state)
						}
						mt.revision++
					} else {
						done := true
						if _, err := d.EditTodo(ctx, tid, TodoEdit{Done: &done}, at); err != nil {
							rt.Fatalf("EditTodo done=true: %v", err)
						}
						mt.state.Lifecycle = "closed"
						mt.state.CloseReason = "user_done"
						mt.state.ExecutionState = "idle"
						clearWaitFields(&mt.state)
						mt.revision++
					}
				case "someday":
					if _, err := d.SetTodoSomeday(ctx, tid, nil); err != nil {
						rt.Fatalf("clear Someday: %v", err)
					}
					mt.state.Lifecycle = "open"
					mt.revision++
				case "closed":
					notDone := false
					if _, err := d.EditTodo(ctx, tid, TodoEdit{Done: &notDone}, at); err != nil {
						rt.Fatalf("EditTodo done=false: %v", err)
					}
					mt.state.Lifecycle = "open"
					mt.state.CloseReason = ""
					mt.state.ExecutionState = "idle"
					clearWaitFields(&mt.state)
					mt.state.ReopenEpoch++
					mt.revision++
				}
			}

			verifyModel(fmt.Sprintf("%d:%s", i, op))
		}
	})
}

// Regression example for the membership-settlement invariant: linking two agents, unlinking one
// keeps running, unlinking the second settles running -> idle while preserving run_epoch and
// blocking a delayed StartTodoWorkForAgent for either unlinked session.
func TestAgentMembershipSettlementRegression(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)

	createTodoState(t, d, "reg-multi", at)
	if _, err := d.LinkTodoAgent(ctx, "reg-multi", "box", "s1", "One", "/repo", "claude", "", at.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := d.LinkTodoAgent(ctx, "reg-multi", "box", "s2", "Two", "/repo", "claude", "", at.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	before := readTodoState(t, d, "reg-multi")
	if err := d.UnlinkTodoAgent(ctx, "reg-multi", "box", "s1"); err != nil {
		t.Fatal(err)
	}
	if mid := readTodoState(t, d, "reg-multi"); mid.State.ExecutionState != "running" || mid.revision != before.revision {
		t.Fatalf("after first unlink = %+v rev=%d, want running rev=%d", mid.State, mid.revision, before.revision)
	}
	if err := d.UnlinkTodoAgent(ctx, "reg-multi", "box", "s2"); err != nil {
		t.Fatal(err)
	}
	after := readTodoState(t, d, "reg-multi")
	if after.State.ExecutionState != "idle" || after.State.RunEpoch != before.State.RunEpoch || after.revision != before.revision+1 {
		t.Fatalf("after second unlink = %+v rev=%d, want idle run_epoch=%d rev=%d", after.State, after.revision, before.State.RunEpoch, before.revision+1)
	}
	for _, sid := range []string{"s1", "s2"} {
		if err := d.StartTodoWorkForAgent(ctx, "reg-multi", "box", sid); !errors.Is(err, ErrTodoAgentNotLinked) {
			t.Fatalf("delayed StartTodoWorkForAgent(%s) err = %v, want ErrTodoAgentNotLinked", sid, err)
		}
		if got := readTodoState(t, d, "reg-multi"); got.State.ExecutionState != "idle" || got.State.RunEpoch != before.State.RunEpoch {
			t.Fatalf("delayed StartTodoWorkForAgent(%s) = %+v, want idle run_epoch=%d", sid, got.State, before.State.RunEpoch)
		}
	}
}
