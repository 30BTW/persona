package reworkescalation

import "strings"
import "testing"

// The moved reply formatter must keep the exact supervisor wording the existing root tests assert on.
func TestReplyPreservesWording(t *testing.T) {
	got := Reply(6, 2, 10, "sent", "external_input", 2, false, 0)
	for _, want := range []string{
		"Rework round 6 of 10 (external_input; stalled/low-ROI 2 of 2) is sent. ",
		"When the agent stops again you get a 督办 message to review it again.",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("reply %q missing %q", got, want)
		}
	}
	if got := Reply(7, 2, 10, "sent", "substantive_new", 0, false, 0); !strings.Contains(got,
		"Rework round 7 of 10 (substantive_new; stalled/low-ROI 0 of 2)") {
		t.Fatalf("substantive reply wrong: %q", got)
	}
	if got := Reply(2, 2, 10, "sent", "repeated_error", 2, false, 0); !strings.Contains(got,
		"Rework round 2 of 2 is sent. ") {
		t.Fatalf("stalled-cap reply wrong: %q", got)
	}
	modelLed := Reply(5, 2, 10, "sent", "", 0, true, 0)
	if !strings.Contains(modelLed, "Rework round 5 of 10 is sent. ") ||
		!strings.Contains(modelLed, "round 5/10; evaluate ROI") {
		t.Fatalf("model-led reply wrong: %q", modelLed)
	}
}

// The design-review reminder is attached only from the second quality failure in the
// current acceptance cycle, on both the main-conversation and leader receipts.
func TestQualityRedesignReminderOnBothReceipts(t *testing.T) {
	for _, count := range []int{0, 1} {
		got := Reply(2, 2, 10, "sent", "substantive_new", 0, false, count)
		if strings.Contains(got, "overall design") {
			t.Fatalf("count %d must not remind:\n%s", count, got)
		}
		leader := LeaderReply(2, 2, 10, "sent", "substantive_new", 0, false, count)
		if strings.Contains(leader, "overall design") {
			t.Fatalf("leader count %d must not remind:\n%s", count, leader)
		}
	}
	for _, got := range []string{
		Reply(2, 2, 10, "sent", "substantive_new", 0, false, 2),
		LeaderReply(2, 2, 10, "sent", "substantive_new", 0, false, 2),
	} {
		if !strings.Contains(got, "quality failure 2") || !strings.Contains(got, "overall design") || !strings.Contains(got, "single-point") {
			t.Fatalf("second quality failure must ask for a design review:\n%s", got)
		}
	}
	for _, got := range []string{
		Reply(3, 2, 10, "sent", "substantive_new", 0, false, 3),
		LeaderReply(3, 2, 10, "sent", "substantive_new", 0, false, 3),
	} {
		if !strings.Contains(got, "quality failure 3") || strings.Contains(got, "second quality failure") {
			t.Fatalf("later rounds must state the actual count:\n%s", got)
		}
	}
}
