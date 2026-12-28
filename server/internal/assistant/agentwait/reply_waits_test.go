package agentwait

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestReplyWaitConcurrentSendsKeepLatest(t *testing.T) {
	var waits ReplyWaits
	now := time.Now()
	row := proto.Session{SessionID: "a"}
	policy := NewReplyWakePolicy(ReplyWakeImmediate)
	send := func(at time.Time) { waits.Track("sender", "task", "machine", row, at, policy, "", "Agent", nil) }
	send(now)
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Go(func() { send(now.Add(time.Duration(i) * time.Second)) })
		wg.Go(func() {
			if got := waits.PendingTimes("task"); len(got) != 1 {
				t.Errorf("active targets %d", len(got))
			}
		})
	}
	wg.Wait()
	send(now)
	latest := now.Add(11 * time.Second)
	got := waits.PendingTimes("task")
	if len(got) != 1 || !got[0].Equal(latest) {
		t.Fatalf("pending after a late send %v, want %v", got, latest)
	}
	got[0] = time.Time{}
	if !waits.PendingTimes("task")[0].Equal(latest) {
		t.Fatal("pending time was borrowed")
	}
	if wakes := waits.Observe("machine", row, now, t.Logf); len(wakes) != 0 {
		t.Fatal("old completion consumed the newer send")
	}
	if wakes := waits.Observe("machine", row, latest, t.Logf); len(wakes) != 1 || len(waits.PendingTimes("task")) != 0 {
		t.Fatalf("completion %v", wakes)
	}
}

func TestReplyWaitSnapshotPreservesDeferredAndHandled(t *testing.T) {
	var waits, restored ReplyWaits
	now := time.Now().UTC()
	a, b := proto.Session{SessionID: "a"}, proto.Session{SessionID: "b"}
	policy := NewReplyWakePolicy(ReplyWakeDeferred, 10*time.Minute)
	waits.Track("sender", "task", "machine", a, now, policy, "", "First", nil)
	first := waits.Observe("machine", a, now.Add(time.Second), t.Logf)
	if len(first) != 1 {
		t.Fatalf("first wake %v", first)
	}
	waits.Track("sender", "task", "machine", b, now.Add(2*time.Second), policy, "second", "Second", nil)
	waits.CloseTodo("closed", now)
	ver, raw, err := waits.Snapshot(now.Add(3*time.Second), 1024)
	if err != nil || ver != 1 {
		t.Fatalf("snapshot v%d %v", ver, err)
	}
	restored.ObserveRestored([]string{"100@40~41"}, map[string]string{"legacy": "100@43"})
	if err := restored.Restore(ver, raw, now.Add(4*time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := restored.PendingTimes("task"); len(got) != 1 || !got[0].Equal(now.Add(2*time.Second)) {
		t.Fatalf("pending after handover %v", got)
	}
	var closed time.Time
	restored.DrainClosedTodos(func(_, id string, at time.Time) {
		if id == "closed" {
			closed = at
		}
	})
	if !closed.Equal(now) {
		t.Fatal("lost pending retraction")
	}
	next := restored.Observe("machine", b, now.Add(5*time.Second), t.Logf)
	want := fmt.Sprintf("%d@44", now.Add(2*time.Second).UnixNano())
	if len(next) != 1 || next[0].key != want || len(next[0].targets) != 2 || !next[0].notBefore.Equal(first[0].notBefore) {
		t.Fatalf("next wake %+v, want key %s with both targets and original deadline", next, want)
	}
}

func TestReplyWaitCloseDefersRetraction(t *testing.T) {
	var waits ReplyWaits
	now := time.Now()
	row := proto.Session{SessionID: "target"}
	waits.Track("sender", "task", "machine", row, now, NewReplyWakePolicy(ReplyWakeImmediate), "", "Worker", nil)
	wakes := waits.Observe("machine", row, now.Add(time.Second), t.Logf)
	if len(wakes) != 1 {
		t.Fatal(wakes)
	}
	at := now.Add(2 * time.Second)
	waits.CloseTodo("task", at)
	if _, ok := waits.Validate(wakes[0], wakes[0].detail, true, false, false); ok {
		t.Fatal("closed wake remained deliverable")
	}
	calls := 0
	drain := func(self, id string, stamp time.Time) {
		if !waits.mu.TryLock() {
			t.Fatal("outer work called under wait lock")
		}
		waits.mu.Unlock()
		if self != "" || id != "task" || !stamp.Equal(at) {
			t.Fatal("wrong deferred retraction")
		}
		calls++
	}
	waits.DrainClosedTodos(drain)
	waits.DrainClosedTodos(drain)
	if calls != 1 {
		t.Fatalf("retractions %d", calls)
	}
}

func TestReplyWaitTrackingAfterInlineObservation(t *testing.T) {
	if !ShouldTrackReplyWake(true, 1, nil) || !ShouldTrackReplyWake(false, 0, nil) || !ShouldTrackReplyWake(false, 0, &Result{State: "unavailable"}) || ShouldTrackReplyWake(false, 0, &Result{State: "question"}) {
		t.Fatal("tracking disagrees with command or inline observation semantics")
	}
}

func TestReplyWaitRetargetMergesOnlyTransferredTargets(t *testing.T) {
	var waits ReplyWaits
	now := time.Now()
	policy := NewReplyWakePolicy(ReplyWakeImmediate)
	a, b := proto.Session{SessionID: "a"}, proto.Session{SessionID: "b"}
	waits.Track("new", "task", "box", a, now, policy, "", "Current", nil)
	waits.Track("old", "task", "box", a, now.Add(-time.Second), policy, "", "Old", nil)
	waits.Track("old", "task", "box", b, now, policy, "", "Second", nil)
	waits.Track("old", "other", "box", a, now, policy, "", "Unmoved", nil)
	waits.Retarget("old", "new", map[string]bool{"task": true})
	other := waits.Observe("box", a, now, t.Logf)
	if len(other) != 1 || other[0].to != "old" || other[0].todo != "other" {
		t.Fatalf("unexpected transfer %+v", other)
	}
	merged := waits.Observe("box", b, now.Add(time.Second), t.Logf)
	if len(merged) != 1 || merged[0].to != "new" || len(merged[0].targets) != 2 {
		t.Fatalf("merged replies %+v", merged)
	}
	for _, target := range merged[0].targets {
		if target.SessionID() == "a" && target.Label() != "Current" {
			t.Fatal("transfer replaced the new supervisor's wait")
		}
	}
}
