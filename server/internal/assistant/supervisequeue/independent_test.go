package supervisequeue

import (
	"testing"
	"time"
)

func TestIndependentRoutingKeepsOwnershipAndDeliveryStamps(t *testing.T) {
	for _, kind := range []string{"failed", "started", "report", "review", "stalled", "timed_out", "foreground_stalled", "orphaned", "recovered", "admission_wait", "overdue", "outage_recovery", "interrupted", "all_stopped", "stuck", "no_progress", "cardless_wait", "delivery_hold", "acceptance_recheck", "needs_you", "handoff_result", "topic_followup", "todo_ready", "recheck", "undecidable", "needs_user_external_info"} {
		for _, to := range []string{"", "main"} {
			if !IndependentNotice(kind, to, "", "main") {
				t.Errorf("missed %s to %q", kind, to)
			}
		}
		if IndependentNotice(kind, "lead", "", "main") {
			t.Errorf("took a lead's %s", kind)
		}
	}
	for _, kind := range []string{"ask", "escalated", "stuck_escalated", "decision_reply", "leader_stuck", "owner_words", "check", "agent_send_replies", "unrecognized"} {
		if IndependentNotice(kind, "main", "", "main") {
			t.Errorf("took %s", kind)
		}
	}
	if !IndependentNotice("failed", "", "reviewer", "main") || IndependentNotice("review", "", "reviewer", "main") {
		t.Fatal("confused a batch stamp with a transferred review")
	}
	if !Outcome("failed", "", false, false) || Outcome("started", "", false, false) || !Outcome("report", "blocked", false, false) || !Outcome("report", "question", false, false) {
		t.Fatal("delegating a signal changed message frequency")
	}
}

func TestRetryReceiptIsLimitedToTheDeliveredFailure(t *testing.T) {
	at := time.Unix(1000, 0).UTC()
	var r RetryReceipts
	if r.Allows("bg", "relay", "one", at) {
		t.Fatal("no delivery")
	}
	r.Record("bg", "relay", "one", at)
	r.Record("bg", "relay", "two", at)
	if !r.Allows("bg", "relay", "one", at) || !r.Allows("bg", "relay", "two", at) {
		t.Fatal("lost a batched failure")
	}
	if r.Allows("bg", "relay", "other", at) || r.Allows("bg", "relay", "two", at.Add(time.Second)) ||
		r.Allows("other", "relay", "one", at) || r.Allows("bg", "other", "one", at) || r.Allows("bg", "relay", "one", time.Time{}) {
		t.Fatal("a different task, failure, reviewer or delivery inherited authority")
	}
	r.Record("bg", "next", "three", at)
	if r.Allows("bg", "relay", "one", at) || r.Allows("bg", "next", "one", at) {
		t.Fatal("old delivery survived")
	}
}
