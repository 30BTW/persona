package parkwatch

import (
	"slices"
	"strings"
	"testing"
)

func TestProgressKeepsStableProducts(t *testing.T) {
	blocker, got := ReadProgress("Missing: approval\nWaiting: Build pending!\nArtifact: commit abc1234\nArtifact: checking again", []string{"poll at 10", "branch ready"}, []string{"previous"})
	if blocker != "build pending" || !slices.Equal(got, []string{"previous", "branch ready", "commit abc1234"}) {
		t.Fatalf("blocker=%q products=%q", blocker, got)
	}
	if !strings.Contains(ProgressWarning(2, true, false), "reminder only") || !strings.Contains(ProgressWarning(2, false, false), "reason must differ") {
		t.Fatal("event reminders and repeated parks must have distinct recovery instructions")
	}
}

func TestReminderOnly(t *testing.T) {
	for _, kind := range []string{"pr_event", "merge_review", "person_reply"} {
		if !ReminderOnly(kind, "") {
			t.Errorf("%s must have a reminder-only budget", kind)
		}
	}
	if !ReminderOnly("external_event", "merged") || ReminderOnly("external_event", "") || ReminderOnly("watch", "") || ReminderOnly("date", "") {
		t.Fatal("generic external evidence needs a recorded PR event to waive the cap")
	}
	if got := ProgressWarning(7, true, true); got != "" {
		t.Fatalf("healthy watch had a false progress warning: %s", got)
	}
}
