package recording

import (
	"net/http"
	"slices"
	"testing"
	"time"
)

// Deleting a phone recording through the Knowledge delete path (Engine.DeleteRecording, served by Core
// DELETE /api/v1/kb/recordings/{id}) writes a tombstone so GET /api/v1/recordings tells the phone to drop
// its local copy and any late PUT re-upload is rejected with 410 recording_deleted.
func TestKBRecordingDeleteBlocksPhoneReupload(t *testing.T) {
	m := newMeetingFixture(t)
	now := time.Now().UTC()
	m.upload(meetingRec, 1, map[string]any{
		"title":    "Phone roadmap call",
		"device":   "phone",
		"complete": true,
		"ended_at": now.Format(time.RFC3339),
	})

	deleted, err := m.s.engine().DeleteRecording(meetingRec, now)
	if err != nil || !deleted {
		t.Fatalf("DeleteRecording(%s) = (%v, %v), want (true, nil)", meetingRec, deleted, err)
	}

	all := m.do("GET", "/api/v1/recordings", "", nil, http.StatusOK)
	rawDeleted, _ := all["deleted"].([]any)
	var deletedIDs []string
	for _, item := range rawDeleted {
		if id, ok := item.(string); ok {
			deletedIDs = append(deletedIDs, id)
		}
	}
	if !slices.Contains(deletedIDs, meetingRec) {
		t.Fatalf("GET /api/v1/recordings deleted = %v, want %s", deletedIDs, meetingRec)
	}
	if rawRecs, _ := all["recordings"].([]any); len(rawRecs) != 0 {
		t.Fatalf("GET /api/v1/recordings still lists deleted recording: %v", rawRecs)
	}

	out := m.do("PUT", "/api/v1/recordings/"+meetingRec, "", map[string]any{
		"revision":   2,
		"started_at": now.Add(-15 * time.Minute).Format(time.RFC3339),
		"ended_at":   now.Format(time.RFC3339),
		"duration":   40,
		"language":   "en-US",
		"device":     "phone",
		"complete":   true,
		"kind":       "meeting",
		"segments":   []map[string]any{{"start": 0, "end": 9, "text": "Phone attempting to re-upload"}},
	}, http.StatusGone)
	if out["code"] != codeRecordingDeleted {
		t.Fatalf("phone re-upload after delete: code = %v, want %q (%v)", out["code"], codeRecordingDeleted, out)
	}
	if _, ok := m.s.engine().Store.Recording(meetingRec); ok {
		t.Fatal("rejected phone re-upload recreated the deleted recording")
	}
}
