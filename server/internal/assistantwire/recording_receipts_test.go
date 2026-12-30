package assistantwire

import "testing"

func TestRecordingBodyIDReceiptDeclarations(t *testing.T) {
	justMe, ok := RecordingBodyIDReceipt(RecordingJustMeRoute)
	if !ok {
		t.Fatal("just-me route has no receipt declaration")
	}
	if justMe.Kind != RecordingJustMeKind || !justMe.ManagerBound || !justMe.ReplayUnknown || !justMe.RetryWhenOffline || justMe.MayRerun {
		t.Fatalf("just-me receipt = %+v", justMe)
	}
	followup, ok := RecordingBodyIDReceipt(RecordingFollowupRoute)
	if !ok {
		t.Fatal("follow-up route has no receipt declaration")
	}
	if followup.Kind != RecordingFollowupKind || !followup.ManagerBound || !followup.MayRerun || !followup.ReplayUnknown || !followup.RetryWhenOffline {
		t.Fatalf("follow-up receipt = %+v", followup)
	}

	if got, ok := BodyIDReceiptByKind(RecordingFollowupKind); !ok || got.Kind != RecordingFollowupKind {
		t.Fatalf("kind lookup = %+v %v", got, ok)
	}
	if _, ok := BodyIDReceiptByKind("meeting_unknown"); ok {
		t.Fatal("an undeclared kind must not resolve to a receipt")
	}

	for _, tc := range []struct {
		method, path, wantPattern string
		wantKind                  string
	}{
		{"POST", "/api/v1/recordings/0f8fad5b-d9cb-469f-a165-70867728950e/just-me", RecordingJustMeRoute, string(RecordingJustMeKind)},
		{"POST", "/api/v1/recordings/0f8fad5b-d9cb-469f-a165-70867728950e/followup", RecordingFollowupRoute, string(RecordingFollowupKind)},
	} {
		pattern, receipt, ok := RecordingBodyIDReceiptForRequest(tc.method, tc.path)
		if !ok || pattern != tc.wantPattern || string(receipt.Kind) != tc.wantKind {
			t.Fatalf("%s %s = %q %+v %v", tc.method, tc.path, pattern, receipt, ok)
		}
	}
	if _, _, ok := RecordingBodyIDReceiptForRequest("GET", "/api/v1/recordings/id/just-me"); ok {
		t.Fatal("GET must not match the POST receipt")
	}
}

func TestRecordingPushCategory(t *testing.T) {
	const rid = "22222222-2222-4222-8222-222222222222"
	if got := RecordingPushCategory(rid, MeetingReminderKeyPrefix+rid+":quiet"); got != MeetingReminderCategory {
		t.Fatalf("reminder category = %q", got)
	}
	if got := RecordingPushCategory(rid, ""); got != "" {
		t.Fatalf("ordinary push category = %q, want empty", got)
	}
	if got := RecordingPushCategory("", MeetingReminderKeyPrefix+rid+":quiet"); got != "" {
		t.Fatalf("a push without a recording id must not get the category, got %q", got)
	}
}
