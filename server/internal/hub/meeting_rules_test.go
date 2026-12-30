//go:build !hub_shard || hub_push

package hub

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
	"github.com/nwverse/persona/server/internal/hub/sessioncache"
	"github.com/nwverse/persona/server/internal/hub/taskcaps"
	"github.com/nwverse/persona/server/internal/proto"
)

// A recording push is dropped only when the manager's report states the owner switched recording off. A provider
// still loading after reconnect (report says on or has not arrived) and a legacy manager without the modules marker
// keep current behavior: backlog pushes reach devices.
//
// The switch is the sending manager's own: another manager's opposite choice never decides it.
func TestRecordingPushGate(t *testing.T) {
	t.Run("assistant", func(t *testing.T) { checkRecordingPushGate(t, assistantwire.AssistantID, "m-other") })
	t.Run("another manager", func(t *testing.T) { checkRecordingPushGate(t, "m-other", assistantwire.AssistantID) })
}

func checkRecordingPushGate(t *testing.T, sender, other string) {
	const rid = "22222222-2222-4222-8222-222222222222"
	for _, tc := range []struct {
		name        string
		marker      bool
		reportOn    *bool
		wantPushes  int64
		wantDropped string
	}{
		{"explicit off", true, boolPtr(false), 0, pushburst.DropReasonModuleDisabled},
		{"enabled but loading", true, boolPtr(true), 1, ""},
		{"report not arrived", true, nil, 1, ""},
		{"legacy manager no marker", false, boolPtr(false), 1, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, attempts := localizedHub(t)
			if err := h.push.setPrefs("phone", NotifyPrefs{Input: true}); err != nil {
				t.Fatal(err)
			}
			features := []string{}
			if tc.marker {
				features = []string{taskcaps.ModulesMarker}
			}
			helloManager(t, h, sender, features...)
			if tc.reportOn != nil {
				h.keepExtReport(sender, recordingReport(*tc.reportOn))
			}
			helloManager(t, h, other, taskcaps.ModulesMarker)
			h.keepExtReport(other, recordingReport(tc.wantPushes == 0))
			out, err := h.deliverPushFrom(sender, assistantwire.Notification{
				ID: "ntf_recording_" + tc.name, Kind: assistantwire.NotifyPush, Title: "Minutes ready", RecordingID: rid,
			})
			if err != nil {
				t.Fatalf("deliver: %v", err)
			}
			if got := attempts.Load(); got != tc.wantPushes {
				t.Fatalf("pushes = %d, want %d (dropped=%q)", got, tc.wantPushes, out.dropped)
			}
			if out.dropped != tc.wantDropped {
				t.Fatalf("dropped = %q, want %q", out.dropped, tc.wantDropped)
			}
		})
	}
}

// Older managers report a meeting room only by its guest-meeting working directory (Origin assignment landed in
// #43921). The hub converts that legacy row at session read-in once; every later classification reads Origin.
func TestLegacyMeetingOriginNormalizedAtReadIn(t *testing.T) {
	h := newTestHub(t)
	m := newMachine(h, MachineConfig{ID: "machine"})
	registerMachine(h, m)
	roomCwd := "/home/me/.persona/guest-meeting/550e8400-e29b-41d4-a716-446655440000"

	m.setSessionList([]proto.Session{
		{SessionID: "legacy-room", Cwd: roomCwd, Status: proto.StatusIdle},
		{SessionID: "explicit", Cwd: roomCwd, Origin: "user", Status: proto.StatusIdle},
	})
	legacy, ok := m.session("legacy-room")
	if !ok {
		t.Fatal("listed session missing")
	}
	if legacy.Origin != sessioncache.MeetingOrigin {
		t.Fatalf("legacy room origin = %q, want %q", legacy.Origin, sessioncache.MeetingOrigin)
	}
	if !isAssistantOf(legacy, "", "") {
		t.Fatal("normalized legacy meeting room is not classified as an assistant conversation")
	}
	m.setArchived(assistantwire.AssistantID, []proto.Session{
		{SessionID: "archived-room", Cwd: roomCwd, Archived: true, Status: proto.StatusIdle},
	})
	archived, ok := m.session("archived-room")
	if !ok || archived.Origin != sessioncache.MeetingOrigin {
		t.Fatalf("archived legacy room: ok=%v origin=%q", ok, archived.Origin)
	}
}

// A listed legacy meeting room stays out of project review even without an Origin field on the wire.
func TestLegacyMeetingRoomExcludedFromProjectReview(t *testing.T) {
	h := newTestHub(t)
	m := newMachine(h, MachineConfig{ID: "machine"})
	registerMachine(h, m)
	m.setSessionList([]proto.Session{{
		SessionID: "legacy-room",
		Cwd:       "/home/me/.persona/guest-meeting/550e8400-e29b-41d4-a716-446655440000",
		Status:    proto.StatusIdle,
	}})
	r := httptest.NewRequest(http.MethodPost, "https://example.com/api/v1/sessions", nil)
	trusted := r.WithContext(context.WithValue(r.Context(), trustedSubmissionKey{}, devicewire.Submission{Kind: "human_input"}))
	if _, eligible := h.projectReviewAppSource(trusted, "machine", "legacy-room", "msg-1", nil, false); eligible {
		t.Fatal("a legacy meeting room must not be project review input")
	}
}
