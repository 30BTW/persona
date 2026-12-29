package hub

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func syntheticWaterNotification() assistantwire.Notification {
	return assistantwire.Notification{ID: "synthetic-water-reminder", Kind: assistantwire.NotifyHealthWater,
		Title: "Time for some water", Body: "Today 250 / 2000 ml", Level: assistantwire.LevelP1,
		Health: &assistantwire.NotifyHealth{Reminder: "synthetic-water-reminder"}}
}

func TestHealthWaterHeldForBriefingWithoutRelatedKey(t *testing.T) {
	h, f := gradingHub(t)
	if err := h.push.setPushGrading(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	attempts := gradingAttempts(h)
	out, err := h.deliverPushFrom(assistantwire.AssistantID, syntheticWaterNotification())
	if err != nil || out.held != interceptReasonP1 || *attempts != 0 || len(f.calls(t, 0)) != 0 {
		t.Fatalf("not held: %+v %v", out, err)
	}
	view := h.push.heldPushesView("", 0)
	if len(view) != 1 || view[0].Level != assistantwire.LevelP1 || view[0].RelatedKey != "" {
		t.Fatalf("briefing: %+v", view)
	}
}

func TestHealthWaterWSPreferences(t *testing.T) {
	for _, tc := range []struct {
		name  string
		prefs NotifyPrefs
		want  bool
	}{
		{"input on", NotifyPrefs{Input: true, Done: DoneOff}, true},
		{"input off", NotifyPrefs{Input: false, Done: DoneAlways}, false},
		{"muted manager", NotifyPrefs{Input: true, MutedManagers: []string{assistantwire.AssistantID}}, false},
		{"phone muted while desktop present", NotifyPrefs{Input: true, MuteWhileDesktop: true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestHub(t)
			disablePushGradingForTest(t, h.push)
			c := &client{device: "synthetic-device", out: make(chan []byte, 4)}
			h.clients = map[*client]struct{}{c: {}}
			if tc.prefs.MuteWhileDesktop {
				addTestClient(h, &client{desktop: true})
			}
			h.onClientMessage(context.Background(), c, []byte(`{"type":"client_hello","features":["ws_notify"]}`))
			<-c.out
			if err := h.push.setPrefs(c.device, tc.prefs); err != nil {
				t.Fatal(err)
			}
			out, err := h.deliverPushFrom(assistantwire.AssistantID, syntheticWaterNotification())
			if err != nil || out == nil {
				t.Fatal(err)
			}
			select {
			case raw := <-c.out:
				var msg map[string]any
				json.Unmarshal(raw, &msg)
				if !tc.want || msg["kind"] != "alert" || msg["id"] != "health-water" || msg["health"].(map[string]any)["reminder"] != "synthetic-water-reminder" {
					t.Fatalf("WS payload: %s", raw)
				}
			default:
				if tc.want {
					t.Fatal("missing WS alert")
				}
			}
		})
	}
	h := newTestHub(t)
	if _, err := h.deliverPushFrom("synthetic-other-manager", syntheticWaterNotification()); err == nil {
		t.Fatal("another manager forged the default manager's water buttons")
	}
}

// The legacy health_water notification is retained for old managers, but an explicit Health switch-off drops an
// upstream reminder that arrives anyway. Missing handshake state follows the modules-marker rule (no marker: every
// module is on) and keeps delivering; the handshake predicate itself is tested in hub/taskcaps.
func TestHealthWaterGateFollowsModuleSwitch(t *testing.T) {
	for _, tc := range []struct {
		name        string
		features    []string
		connect     bool
		wantDropped bool
	}{
		{"explicitly disabled", []string{"modules", "module.voice"}, true, true},
		{"old built-in Health on", []string{"modules", "module.health"}, true, false},
		{"no handshake state", nil, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, f := gradingHub(t)
			disablePushGradingForTest(t, h.push)
			if err := h.push.setPrefs("phone", NotifyPrefs{Input: true, Done: DoneAlways}); err != nil {
				t.Fatal(err)
			}
			if tc.connect {
				setDefaultManagerFeatures(h, tc.features)
			}
			out, err := h.deliverPushFrom(assistantwire.AssistantID, syntheticWaterNotification())
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantDropped {
				if out == nil || out.dropped == "" || len(f.calls(t, 0)) != 0 {
					t.Fatalf("health off must drop without a push: %+v calls=%d", out, len(f.calls(t, 0)))
				}
				return
			}
			if out == nil || len(f.calls(t, 1)) == 0 {
				t.Fatalf("expected the legacy reminder to deliver: %+v", out)
			}
		})
	}
}
