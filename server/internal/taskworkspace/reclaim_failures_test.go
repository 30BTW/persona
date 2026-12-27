package taskworkspace

import (
	"encoding/json"
	"testing"
	"time"
)

func TestReclaimDeadLetter(t *testing.T) {
	closed := time.Now().UTC()
	r := Record{State: "ready", ReclaimError: Failure("inspection_failed", ReclaimMethod, "op", "repo", "checkout")}
	r.ReclaimError.Reason = "output_limit"
	for i := 1; i <= reclaimFailureLimit; i++ {
		r.trackReclaimResult(closed)
		if r.ReclaimPaused(closed) != (i == reclaimFailureLimit) {
			t.Fatalf("attempt %d", i)
		}
	}
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var saved Record
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	if !saved.ReclaimPaused(closed) || saved.ReclaimError.Path != "checkout" || saved.ReclaimError.Reason != "output_limit" || saved.State != "ready" {
		t.Fatalf("lost diagnostic: %s", data)
	}
	saved.ReclaimClaim = &ReclaimClaim{Attempt: 1}
	if saved.ReclaimPaused(closed) {
		t.Fatal("pending claim must reconcile")
	}
	saved.ReclaimClaim = nil
	next := closed.Add(time.Hour)
	if saved.ReclaimPaused(next) {
		t.Fatal("new completion paused")
	}
	saved.trackReclaimResult(next)
	if saved.ReclaimFailures.Count != 1 {
		t.Fatal(saved.ReclaimFailures)
	}
	saved.ReclaimError = nil
	saved.trackReclaimResult(next)
	if saved.ReclaimFailures != nil {
		t.Fatal("success retained failures")
	}
}

func TestReclaimTemporaryRefusalsNeverPause(t *testing.T) {
	closed := time.Now().UTC()
	for _, code := range []string{"node_unavailable", "unsupported", "worktree_in_use", "operation_unknown", "operation_busy", "worktree_busy_process", "worktree_terminal_open", "upstream_unavailable", "git_operation_in_progress", "inspection_failed"} {
		r := Record{ReclaimError: Failure(code, ReclaimMethod, "op", "repo", "checkout")}
		r.ReclaimError.Reason = "timeout"
		for range reclaimFailureLimit + 2 {
			r.trackReclaimResult(closed)
		}
		if r.ReclaimFailures != nil || r.ReclaimPaused(closed) {
			t.Fatalf("temporary failure %s counted", code)
		}
	}
}

func TestPreClaimPermanentInspectFailureDeadLetters(t *testing.T) {
	closed := time.Now().UTC()
	for _, code := range []string{"workspace_drift", "identity_mismatch", "git_layout_mismatch", "not_found"} {
		t.Run(code, func(t *testing.T) {
			r := *testWorkspaceRecord("ready", nil, nil)
			reply := Record{Error: Failure(code, "inspect", r.OperationID, "repo", r.Plan.RootPath)}
			for i := 1; i <= reclaimFailureLimit; i++ {
				r.ApplyReclaimReply(closed, reply)
				if r.ReclaimClaim != nil {
					t.Fatalf("attempt %d: unexpected claim", i)
				}
				if r.ReclaimPaused(closed) != (i == reclaimFailureLimit) {
					t.Fatalf("attempt %d: paused=%v, failures=%+v", i, r.ReclaimPaused(closed), r.ReclaimFailures)
				}
			}
		})
	}
}

func TestDriftBusyWorktreeInUseBacksOffDeadLettersAndRecovers(t *testing.T) {
	closed := time.Now().UTC().Truncate(time.Microsecond)
	newClaimed := func(attempt int64, uses []string, launch *Launch, errReason string) (Record, Record) {
		r := *testWorkspaceRecord("cleaning", uses, nil)
		r.ReclaimClaim = &ReclaimClaim{Attempt: attempt, PriorState: "ready"}
		reply := *testWorkspaceRecord("ready", uses, launch)
		reply.ReclaimAttempt = attempt
		reply.Error = Failure("worktree_in_use", ReclaimMethod, r.OperationID, "", r.Plan.RootPath)
		reply.Error.Reason = errReason
		return r, reply
	}

	t.Run("repeated unchanged drift and worktree_in_use backs off then dead-letters", func(t *testing.T) {
		launch := &Launch{UseID: "launch_old", SessionID: "sess_1"}
		r := *testWorkspaceRecord("ready", []string{"launch_old"}, nil)
		now := closed.Add(time.Minute)
		wantDelays := []time.Duration{
			time.Hour,
			2 * time.Hour,
			4 * time.Hour,
			8 * time.Hour,
			16 * time.Hour,
			24 * time.Hour,
			24 * time.Hour,
		}
		for i := 1; i <= reclaimFailureLimit; i++ {
			attempt := int64(i)
			r.State = "cleaning"
			r.ReclaimClaim = &ReclaimClaim{Attempt: attempt, PriorState: "ready"}
			_, reply := newClaimed(attempt, []string{"launch_old"}, launch, "")
			r.ApplyReclaimReplyAt(closed, now, reply, true)
			if r.State != "ready" || r.ReclaimClaim != nil || len(r.Uses) != 1 || r.Uses[0] != "launch_old" {
				t.Fatalf("attempt %d mutated receipt unexpectedly: %+v", i, r)
			}
			if r.ReclaimPaused(closed) != (i == reclaimFailureLimit) {
				t.Fatalf("attempt %d paused=%v, failures=%+v", i, r.ReclaimPaused(closed), r.ReclaimFailures)
			}
			if i < reclaimFailureLimit {
				delay := wantDelays[i-1]
				if !r.ReclaimDeferred(closed, now.Add(delay-time.Second)) {
					t.Fatalf("attempt %d should defer before %v: %+v", i, delay, r.ReclaimFailures)
				}
				if r.ReclaimDeferred(closed, now.Add(delay)) {
					t.Fatalf("attempt %d should be eligible at %v: %+v", i, delay, r.ReclaimFailures)
				}
				now = now.Add(delay)
			}
		}
		data, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		var saved Record
		if err := json.Unmarshal(data, &saved); err != nil {
			t.Fatal(err)
		}
		if !saved.ReclaimPaused(closed) || !saved.ReclaimDeferred(closed, now.Add(48*time.Hour)) {
			t.Fatalf("dead-letter lost across JSON round-trip: %s", data)
		}
		saved.ReclaimClaim = &ReclaimClaim{Attempt: 99, PriorState: "ready"}
		if saved.ReclaimDeferred(closed, now) {
			t.Fatal("pending claim must not be deferred")
		}
		saved.ReclaimClaim = nil
		nextClosed := closed.Add(time.Hour)
		if saved.ReclaimPaused(nextClosed) || saved.ReclaimDeferred(nextClosed, now) {
			t.Fatal("new closure must not remain paused or deferred")
		}
	})

	t.Run("receipt or reason change resets streak and intact checkout clears drift backoff", func(t *testing.T) {
		now := closed.Add(time.Minute)
		r := *testWorkspaceRecord("ready", []string{"launch_old"}, nil)
		apply := func(attempt int64, at time.Time, launch *Launch, reason string, drift bool) {
			r.State = "cleaning"
			r.ReclaimClaim = &ReclaimClaim{Attempt: attempt, PriorState: "ready"}
			_, reply := newClaimed(attempt, []string{"launch_old"}, launch, reason)
			r.ApplyReclaimReplyAt(closed, at, reply, drift)
		}
		apply(1, now, &Launch{UseID: "launch_old", SessionID: "sess_1"}, "agent sess_1", true)
		apply(2, now.Add(time.Hour), &Launch{UseID: "launch_old", SessionID: "sess_1"}, "agent sess_1", true)
		if r.ReclaimFailures == nil || r.ReclaimFailures.Count != 2 {
			t.Fatalf("expected count=2, got %+v", r.ReclaimFailures)
		}
		// Changed launch session resets the retry budget to 1 with the initial backoff.
		apply(3, now.Add(3*time.Hour), &Launch{UseID: "launch_old", SessionID: "sess_2"}, "agent sess_2", true)
		if r.ReclaimFailures == nil || r.ReclaimFailures.Count != 1 || r.ReclaimDeferred(closed, now.Add(4*time.Hour)) {
			t.Fatalf("changed receipt/reason should reset streak and backoff: %+v", r.ReclaimFailures)
		}
		// Intact checkout (inspectDrift=false) with worktree_in_use clears prior drift-busy backoff.
		apply(4, now.Add(4*time.Hour), &Launch{UseID: "launch_old", SessionID: "sess_2"}, "agent sess_2", false)
		if r.ReclaimFailures != nil || r.ReclaimDeferred(closed, now.Add(4*time.Hour)) {
			t.Fatalf("intact busy checkout should clear drift backoff: %+v", r.ReclaimFailures)
		}
	})

	t.Run("legitimate intact worktree_in_use and terminal refusals never defer or pause", func(t *testing.T) {
		now := closed.Add(time.Minute)
		for _, tc := range []struct {
			name  string
			code  string
			drift bool
		}{
			{"intact_busy", "worktree_in_use", false},
			{"terminal_open_with_drift", "worktree_terminal_open", true},
			{"busy_process_with_drift", "worktree_busy_process", true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				r := *testWorkspaceRecord("ready", []string{"launch_old"}, nil)
				for i := 1; i <= reclaimFailureLimit+2; i++ {
					attempt := int64(i)
					r.State = "cleaning"
					r.ReclaimClaim = &ReclaimClaim{Attempt: attempt, PriorState: "ready"}
					reply := *testWorkspaceRecord("ready", []string{"launch_old"}, &Launch{UseID: "launch_old", SessionID: "sess_1"})
					reply.ReclaimAttempt = attempt
					reply.Error = Failure(tc.code, ReclaimMethod, r.OperationID, "", r.Plan.RootPath)
					r.ApplyReclaimReplyAt(closed, now, reply, tc.drift)
					if r.ReclaimFailures != nil || r.ReclaimPaused(closed) || r.ReclaimDeferred(closed, now) {
						t.Fatalf("attempt %d: %s unexpectedly deferred/paused: %+v", i, tc.name, r.ReclaimFailures)
					}
				}
			})
		}
	})
}
