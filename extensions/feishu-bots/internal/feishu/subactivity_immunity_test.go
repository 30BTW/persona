package feishu

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestIsEndedMeetingStatusRejectsSubActivitiesAndKeepsMeetingTerminalContract(t *testing.T) {
	subActivities := []string{
		"share_started", "share_ended", "screen_share_ended", "share_screen_ended",
		"presenter_changed", "magic_share_started", "magic_share_ended",
		"recording_started", "recording_ended", "transcript_started", "transcript_ended",
		"subtitle_ended", "caption_ended", "breakout_room_ended", "whiteboard_ended",
		"poll_ended", "shareEnded", "recordingEnded",
	}
	for _, status := range subActivities {
		if IsEndedMeetingStatus(status) {
			t.Fatalf("IsEndedMeetingStatus(%q) = true, want false for sub-activity status", status)
		}
	}
	for _, status := range []string{"3", "ended", "finished", "meeting_ended", "meetingEnded", "meeting_end", "end", "over", "closed"} {
		if !IsEndedMeetingStatus(status) {
			t.Fatalf("IsEndedMeetingStatus(%q) = false, want true", status)
		}
	}
	for _, status := range []string{"", "2", "ongoing", "in_meeting", "meeting_started", "not_ended", "not finished yet", "unclosed", "share_started"} {
		if IsEndedMeetingStatus(status) {
			t.Fatalf("IsEndedMeetingStatus(%q) = true, want false", status)
		}
	}
}

func TestParseMeetingActivityEventsSubActivityAndBareEndedImmunity(t *testing.T) {
	subActivities := []string{
		"share_started", "share_ended", "screen_share_started", "screen_share_ended",
		"presenter_changed", "magic_share_started", "magic_share_ended", "magic_share_updated",
		"recording_started", "recording_ended", "transcript_started", "transcript_ended",
		"subtitle_ended", "caption_ended", "breakout_room_ended", "whiteboard_updated",
	}
	for _, kind := range subActivities {
		raw := []byte(`{"meeting_id":"mt_sub","activity_event_type":"` + kind + `","ended":true,"status":"ended"}`)
		ev, err := ParseMeetingActivityEvent("hdr_sub_"+kind, raw)
		if err != nil {
			t.Fatalf("ParseMeetingActivityEvent(%s) failed: %v", kind, err)
		}
		if ev.IsEnded {
			t.Fatalf("sub-activity %q classified IsEnded=true: %+v", kind, ev)
		}
		if !ev.IsSubActivity {
			t.Fatalf("sub-activity %q did not set IsSubActivity: %+v", kind, ev)
		}
	}

	// A bare "ended" activity type/field is ambiguous and never ends the meeting.
	for _, raw := range [][]byte{
		[]byte(`{"meeting_id":"mt_bare","activity_event_type":"ended","ended":true}`),
		[]byte(`{"meeting_id":"mt_bare","event_type":"ended","ended":true}`),
		[]byte(`{"meeting_id":"mt_bare","payload":{"event_type":"ended","ended":true}}`),
	} {
		ev, err := ParseMeetingActivityEvent("hdr_bare", raw)
		if err != nil {
			t.Fatalf("ParseMeetingActivityEvent(bare ended) failed: %v", err)
		}
		if ev.IsEnded {
			t.Fatalf("bare ended payload classified IsEnded=true: %+v", ev)
		}
	}

	// Explicit meeting-level terminal activity types still classify as ended.
	for _, kind := range []string{"meeting_ended", "meeting_end", "meeting_ended_v1", "vc.bot.meeting_ended_v1"} {
		raw := []byte(`{"meeting_id":"mt_term","activity_event_type":"` + kind + `"}`)
		ev, err := ParseMeetingActivityEvent("hdr_term_"+kind, raw)
		if err != nil {
			t.Fatalf("ParseMeetingActivityEvent(%s) failed: %v", kind, err)
		}
		if !ev.IsEnded {
			t.Fatalf("terminal activity type %q did not classify IsEnded=true: %+v", kind, ev)
		}
	}

	// Live transcript content remains content even when a nested payload also carries ended=true.
	liveRaw := []byte(`{
		"meeting_id":"mt_live_content",
		"activity_event_type":"transcript_received",
		"ended":true,
		"transcript_received_items":[{"text":"still speaking","sentence_id":"s1"}]
	}`)
	events, err := ParseMeetingActivityEvents("hdr_live", liveRaw)
	if err != nil {
		t.Fatalf("ParseMeetingActivityEvents(live) failed: %v", err)
	}
	if len(events) != 1 || events[0].IsEnded || events[0].IsSubActivity || events[0].Text != "still speaking" {
		t.Fatalf("unexpected live content events: %+v", events)
	}
}

func TestMeetingEventToActivitySubActivityAndBareEndedNotTerminal(t *testing.T) {
	cases := []struct {
		eventType string
		activity  string
		wantEnded bool
		wantSub   bool
	}{
		{"ended", "", false, false},
		{"share_ended", "", false, true},
		{"recording_ended", "", false, true},
		{"meeting_ended", "", true, false},
		{"vc.bot.meeting_activity_v1", "transcript_received", false, false},
		{"ended", "share_ended", false, true},
		{"meeting_ended", "share_ended", false, true},
		{"", "magic_share_ended", false, true},
		{"", "presenter_changed", false, true},
		{"", "meeting_ended", true, false},
	}
	for _, tc := range cases {
		var ev MeetingEvent
		ev.EventID = "ev_sub"
		ev.EventType = tc.eventType
		ev.Payload.ActivityEventType = tc.activity
		ev.Payload.Content = "text"
		got := MeetingEventToActivity("mt_poll", ev)
		if got.IsEnded != tc.wantEnded || got.IsSubActivity != tc.wantSub {
			t.Fatalf("MeetingEventToActivity(event=%q activity=%q) = ended:%v sub:%v, want ended:%v sub:%v",
				tc.eventType, tc.activity, got.IsEnded, got.IsSubActivity, tc.wantEnded, tc.wantSub)
		}
	}
}

func TestPollMeetingActivitiesSubActivityStatusAndBareEndedFields(t *testing.T) {
	cases := []struct {
		name       string
		data       map[string]any
		wantEnded  bool
		wantActs   int
		wantSub    bool
		wantActEnd bool
		wantText   string
		wantNoActs bool
	}{
		{
			name:      "share_ended status is non-terminal",
			data:      map[string]any{"status": "share_ended", "items": []any{}},
			wantEnded: false,
		},
		{
			name:      "recording_ended nested meeting status is non-terminal",
			data:      map[string]any{"meeting": map[string]any{"status": "recording_ended"}, "items": []any{}},
			wantEnded: false,
		},
		{
			name:      "explicit meeting ended status is terminal",
			data:      map[string]any{"status": "ended", "items": []any{}},
			wantEnded: true,
		},
		{
			name:      "bare meeting-level ended true without status is terminal",
			data:      map[string]any{"ended": true, "items": []any{}},
			wantEnded: true,
		},
		{
			name:      "bare ended flag cannot override explicit live status",
			data:      map[string]any{"status": "ongoing", "ended": true, "items": []any{}},
			wantEnded: false,
		},
		{
			name: "item level ended true on share_ended is ignored",
			data: map[string]any{"items": []any{
				map[string]any{"event_id": "ev_share", "event_type": "share_ended", "ended": true},
			}},
			wantEnded: false,
			wantActs:  1,
			wantSub:   true,
		},
		{
			name: "item level bare ended event type is not terminal",
			data: map[string]any{"items": []any{
				map[string]any{"event_id": "ev_bare", "event_type": "ended", "ended": true},
			}},
			wantEnded: false,
			wantActs:  1,
		},
		{
			name: "item meeting_ended event type is terminal",
			data: map[string]any{"items": []any{
				map[string]any{"event_id": "ev_end", "event_type": "meeting_ended"},
			}},
			wantEnded:  true,
			wantActs:   1,
			wantActEnd: true,
		},
		{
			name: "magic share push payload is non-terminal sub-activity",
			data: map[string]any{"events": []any{
				map[string]any{"event_id": "ev_magic", "payload": map[string]any{
					"activity_event_type": "magic_share_started",
					"ended":               true,
				}},
			}},
			wantEnded: false,
			wantActs:  1,
			wantSub:   true,
		},
		{
			name: "live transcript survives sub-activity adjacent fields",
			data: map[string]any{"meeting": map[string]any{"status": "ongoing"}, "events": []any{
				map[string]any{"event_id": "ev_tr", "payload": map[string]any{
					"activity_event_type":       "transcript_received",
					"transcript_received_items": []any{map[string]any{"text": "still live", "sentence_id": "s_live"}},
				}},
			}},
			wantEnded: false,
			wantActs:  1,
			wantText:  "still live",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/open-apis/auth/v3/tenant_access_token/internal":
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_sub", "expire": 7200})
				case "/open-apis/vc/v1/bots/events":
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": tc.data})
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()

			client := NewClient("cli_sub", "sec_sub", "feishu").WithBaseURL(srv.URL)
			acts, _, ended, err := client.PollMeetingActivities(context.Background(), "mt_sub_poll", "")
			if err != nil {
				t.Fatalf("PollMeetingActivities failed: %v", err)
			}
			if ended != tc.wantEnded {
				t.Fatalf("ended = %v, want %v (acts=%+v)", ended, tc.wantEnded, acts)
			}
			if len(acts) != tc.wantActs {
				t.Fatalf("len(acts) = %d, want %d: %+v", len(acts), tc.wantActs, acts)
			}
			if tc.wantActs > 0 {
				if acts[0].IsEnded != tc.wantActEnd {
					t.Fatalf("IsEnded = %v, want %v: %+v", acts[0].IsEnded, tc.wantActEnd, acts[0])
				}
				if acts[0].IsSubActivity != tc.wantSub {
					t.Fatalf("IsSubActivity = %v, want %v: %+v", acts[0].IsSubActivity, tc.wantSub, acts[0])
				}
				if tc.wantText != "" && acts[0].Text != tc.wantText {
					t.Fatalf("Text = %q, want %q", acts[0].Text, tc.wantText)
				}
			}
		})
	}
}

func TestGetMeetingRosterReportsExplicitPresenceOnly(t *testing.T) {
	cases := []struct {
		name      string
		data      map[string]any
		wantKnown bool
		wantCount int
		wantHuman int
	}{
		{
			name:      "explicit empty roster is known",
			data:      map[string]any{"meeting": map[string]any{"participants": []any{}}},
			wantKnown: true,
		},
		{
			name: "nested roster with bot only is known",
			data: map[string]any{"meeting": map[string]any{"participants": []any{
				map[string]any{"id": "ou_bot", "user_name": "Bot", "sender_type": "bot"},
			}}},
			wantKnown: true, wantCount: 1, wantHuman: 0,
		},
		{
			name: "top level roster with human is known",
			data: map[string]any{"participants": []any{
				map[string]any{"id": "ou_human", "user_name": "Alice", "user_type": 1},
			}},
			wantKnown: true, wantCount: 1, wantHuman: 1,
		},
		{
			name:      "absent participants is unknown",
			data:      map[string]any{"meeting": map[string]any{"id": "vc_x"}},
			wantKnown: false,
		},
		{
			name:      "null participants is unknown",
			data:      map[string]any{"meeting": map[string]any{"participants": nil}},
			wantKnown: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/open-apis/auth/v3/tenant_access_token/internal":
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_roster", "expire": 7200})
				case "/open-apis/vc/v1/meetings/vc_roster":
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": tc.data})
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()

			client := NewClient("cli_roster", "sec_roster", "feishu").WithBaseURL(srv.URL)
			roster, known, err := client.GetMeetingRoster(context.Background(), "vc_roster")
			if err != nil {
				t.Fatalf("GetMeetingRoster failed: %v", err)
			}
			if known != tc.wantKnown {
				t.Fatalf("known = %v, want %v", known, tc.wantKnown)
			}
			if len(roster) != tc.wantCount {
				t.Fatalf("len(roster) = %d, want %d: %+v", len(roster), tc.wantCount, roster)
			}
			humans := 0
			for _, p := range roster {
				if !p.IsBot {
					humans++
				}
			}
			if humans != tc.wantHuman {
				t.Fatalf("humans = %d, want %d: %+v", humans, tc.wantHuman, roster)
			}
		})
	}
}
