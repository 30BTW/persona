package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestIntegrationsGAProfileMatrix(t *testing.T) {
	check := func(t *testing.T, newStore func(*testing.T) Store) {
		for _, tc := range []struct{ name, stored string }{
			{"unset", ""}, {"off", "false"}, {"on", "true"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				st := newStore(t)
				f := newFakeHub().withMachine()
				s := newServiceOn(t, f, st)
				if tc.stored != "" {
					putRawSetting(t, s, settingsKey, `{"integrations_v2":`+tc.stored+`}`)
				}
				assertIntegrationsGAProfile(t, s)
				w, _ := permissionSettingsRequest(t, s, http.MethodPut, "/api/v1/assistant", s.managerIdentity(), "full",
					`{"integrations_v2":true,"expected_integrations_v2":false}`)
				assertChannelUpdateStatus(t, w, http.StatusConflict, "configuration_conflict")
				for _, patch := range []string{
					`{"timezone":"UTC"}`, `{"labs_seen":["integrations_v2"]}`, `{"labs_seen":[]}`,
					`{"integrations_v2":true,"expected_integrations_v2":true}`, `{"integrations_v2":null}`,
				} {
					w, view := permissionSettingsRequest(t, s, http.MethodPut, "/api/v1/assistant", s.managerIdentity(), "full", patch)
					if w.Code != http.StatusOK || !view.IntegrationsV2 {
						t.Fatalf("PUT %s: %d %s", patch, w.Code, w.Body)
					}
					var saved map[string]json.RawMessage
					ok, err := st.Setting(t.Context(), settingsKey, &saved)
					if !ok || err != nil || string(saved["integrations_v2"]) != tc.stored || string(saved["timezone"]) != `"UTC"` {
						t.Fatalf("PUT %s, stored flag=%s timezone=%s, found=%t err=%v", patch, saved["integrations_v2"], saved["timezone"], ok, err)
					}
				}
				assertIntegrationsGAProfile(t, newServiceOn(t, f, st))
			})
		}
	}
	t.Run("memory", func(t *testing.T) { check(t, func(*testing.T) Store { return &memStore{} }) })
	t.Run("postgres", func(t *testing.T) {
		check(t, func(t *testing.T) Store { return openChannelDB(t, newMigratedDatabase(t, db.ManagerSet)) })
	})
}

func assertIntegrationsGAProfile(t *testing.T, s *Service) {
	t.Helper()
	w, view := permissionSettingsRequest(t, s, http.MethodGet, "/api/v1/assistant", s.managerIdentity(), "full", "")
	if w.Code != http.StatusOK || !view.IntegrationsV2 || view.Manager != s.managerIdentity() {
		t.Fatalf("GET /api/v1/assistant: %d %s", w.Code, w.Body)
	}
}

func TestIntegrationsGARejectsDisableBeforeSideEffects(t *testing.T) {
	s := newServiceOn(t, newFakeHub().withMachine(), &memStore{})
	setSettings(t, s, func(v *Settings) { v.Main = "current-main" })
	s.originSet(t.Context(), "server", "extension-chat", OriginExtension, "", "example-ext")
	keys := []string{settingsKey, models.ModelRecordKey("assistant"), originsKey}
	before := make(map[string]string, len(keys))
	for _, key := range keys {
		before[key] = rawSetting(t, s, key)
	}
	for _, tc := range []struct {
		manager, role, patch string
		status               int
	}{
		{"", "full", `{"integrations_v2":false}`, http.StatusBadRequest},
		{"another-assistant", "full", `{"integrations_v2":false}`, http.StatusForbidden},
		{s.managerIdentity(), "answer", `{"integrations_v2":false}`, http.StatusForbidden},
		{s.managerIdentity(), "full", `{"integrations_v2":"false"}`, http.StatusBadRequest},
		{s.managerIdentity(), "full", `{"integrations_v2":false,"expected_integrations_v2":"true"}`, http.StatusBadRequest},
	} {
		w, _ := permissionSettingsRequest(t, s, http.MethodPut, "/api/v1/assistant", tc.manager, tc.role, tc.patch)
		if w.Code != tc.status {
			t.Errorf("validation for %s (manager=%q role=%q): %d %s, want %d", tc.patch, tc.manager, tc.role, w.Code, w.Body, tc.status)
		}
	}
	reasons := map[string]bool{}
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		res, err := serveHTTP(t.Context(), s, assistantwire.HTTPRequest{
			Method: http.MethodPut, Path: "/api/v1/assistant",
			Header: map[string][]string{
				assistantwire.ManagerHeader: {s.managerIdentity()}, "Accept-Language": {lang}, RoleHeader: {"full"},
			},
			Body: []byte(`{"integrations_v2":false,"expected_integrations_v2":false,"launcher":"claude","main":"extension-chat","timezone":"UTC","labs_seen":["integrations_v2"]}`),
		}, nil)
		var body struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}
		if err != nil || json.Unmarshal(res.Body, &body) != nil || res.Status != http.StatusConflict || body.Code != "integrations_v2_graduated" || body.Error == "" || reasons[body.Error] {
			t.Errorf("disable in %s: %d %s, err=%v", lang, res.Status, res.Body, err)
		}
		reasons[body.Error] = true
	}
	for _, key := range keys {
		if rawSetting(t, s, key) != before[key] {
			t.Errorf("rejected request changed %s", key)
		}
	}
}

// TestIntegrationsGALegacyClientKeepsChannelRouting verifies that older clients
// omitting thread_mode and thread_idle_hours on PUT /api/v1/channels/{id} never clear saved routing
// settings or active thread bindings.
func TestIntegrationsGALegacyClientKeepsChannelRouting(t *testing.T) {
	st := &memStore{}
	f := newFakeHub().withMachine()
	f.setSessions("server",
		proto.Session{SessionID: "m1", MachineID: "server", Assistant: true},
		proto.Session{SessionID: "c1", MachineID: "server", Assistant: true},
	)
	f.answerApp(AppChannels, ChannelsList, func(json.RawMessage) (any, error) {
		return map[string]any{"channels": []channel.View{{
			ID: "examplechat", Name: "Example Chat", Kind: channel.KindIM, Source: channel.SourcePlugin,
			Installed: true, Enabled: true, State: channel.StateConnected,
			Capabilities: channel.Capabilities{MaxText: 4000, Threads: true, Push: true, Asks: channel.AsksText},
		}}}, nil
	})
	f.answerApp(AppChannels, ChannelsEnable, func(json.RawMessage) (any, error) {
		return map[string]any{}, nil
	})

	s := newServiceOn(t, f, st)
	setSettings(t, s, func(v *Settings) {
		v.MachineID = "server"
		v.Main = "m1"
	})
	// Save routing configuration and seed an active thread binding.
	rec := channelAPIRequest(t, s, http.MethodPut, "/api/v1/channels/examplechat", "full",
		`{"thread_mode":"per_group_and_topic","thread_idle_hours":18}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("seed PUT: %d %s", rec.Code, rec.Body.String())
	}
	routeKey := channelGroupRouteKey("oc_keep_me")
	if !s.seedThreadBinding("examplechat", routeKey, "server", "c1") {
		t.Fatal("failed to bind channel thread")
	}

	partialBodies := []string{
		`{"enabled":true}`,
		`{"target":{"kind":"conversation","machine_id":"server","session_id":"c1"}}`,
		`{"features":{"sync":true}}`,
		`{"target":{"kind":"main"}}`,
		`{}`,
	}

	for _, body := range partialBodies {
		d := channelUpdateDetail(t, channelAPIRequest(t, s, http.MethodPut, "/api/v1/channels/examplechat", "full", body))
		if d.ThreadMode != channel.ThreadModePerGroupAndTopic || d.ThreadIdleHours != 18 {
			t.Fatalf("partial PUT %s clobbered config: mode=%q idle=%d", body, d.ThreadMode, d.ThreadIdleHours)
		}
		if got := boundThreadFor(s, "examplechat", routeKey); got != "c1" {
			t.Fatalf("partial PUT %s clobbered thread binding: got %q, want c1", body, got)
		}
	}

	// Verify everything survived store reload intact.
	reloaded := newServiceOn(t, f, st)
	d := getChannelDetail(t, reloaded, "examplechat")
	if d.ThreadMode != channel.ThreadModePerGroupAndTopic || d.ThreadIdleHours != 18 {
		t.Fatalf("after reload: mode=%q idle=%d, want per_group_and_topic/18", d.ThreadMode, d.ThreadIdleHours)
	}
	if got := boundThreadFor(reloaded, "examplechat", routeKey); got != "c1" {
		t.Fatalf("after reload: thread binding = %q, want c1", got)
	}
	if d.Target == nil || !reflect.DeepEqual(*d.Target, channel.Target{Kind: channel.TargetMain}) {
		t.Fatalf("after reload: target = %+v, want main", d.Target)
	}
}

// TestIntegrationsGALegacyPluginThreadOnlyMatrix verifies that legacy channel plugins emitting only
// m.Thread (never chat_id/chat_kind/topic_id) keep their opaque routes as configured, including /new.
func TestIntegrationsGALegacyPluginThreadOnlyMatrix(t *testing.T) {
	cases := []struct {
		name          string
		capThreads    bool
		mode          channel.ThreadMode
		wantDedicated bool
	}{
		{"unset_cap_threads_on", true, "", true},
		{"unset_cap_threads_off", false, "", false},
		{"channel_default", true, channel.ThreadModeChannelDefault, false},
		{"per_group_and_topic_cap_on", true, channel.ThreadModePerGroupAndTopic, true},
		{"per_group_and_topic_cap_off", false, channel.ThreadModePerGroupAndTopic, true},
		{"per_topic_cap_on", true, channel.ThreadModePerTopic, true},
		{"per_topic_cap_off", false, channel.ThreadModePerTopic, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, f, sent := threadsChannelService(t, tc.capThreads)
			if tc.mode != "" {
				rec := channelAPIRequest(t, s, http.MethodPut, "/api/v1/channels/examplechat", "full",
					fmt.Sprintf(`{"thread_mode":%q}`, tc.mode))
				if rec.Code != http.StatusOK {
					t.Fatalf("PUT mode: %d %s", rec.Code, rec.Body.String())
				}
			}

			// Validate legacy wire payload (no chat_id/chat_kind/topic_id) against channel.receive schema
			// and deliver through the live ChannelReceive admission path.
			receive := func(raw json.RawMessage) {
				t.Helper()
				if err := s.ChannelReceive(t.Context(), ChannelReceive{Channel: "examplechat", Message: raw}); err != nil {
					t.Fatal(err)
				}
				waitAdmissionDrained(t, s)
			}
			rawMsg := json.RawMessage(`{"id":"leg_1","text":"hello from legacy plugin","thread":"legacy:thread_42"}`)
			wirePayload := fmt.Sprintf(`{"contribution":"examplechat","message":%s}`, rawMsg)
			if err := wire.ValidateParams("channel.receive", json.RawMessage(wirePayload)); err != nil {
				t.Fatalf("legacy channel.receive rejected by schema: %v", err)
			}
			receive(rawMsg)

			if !tc.wantDedicated {
				if f.sent() != 0 || lastSendOnceSession(f) != "m1" || boundThread(s, "legacy:thread_42") != "" {
					t.Fatalf("expected default target m1: starts=%d session=%q bound=%q",
						f.sent(), lastSendOnceSession(f), boundThread(s, "legacy:thread_42"))
				}
				return
			}

			sess := boundThread(s, "legacy:thread_42")
			if f.sent() != 1 || sess == "" || sess == "m1" {
				t.Fatalf("expected dedicated thread session: starts=%d sess=%q", f.sent(), sess)
			}
			registerAssistantSession(f, sess)

			// Second message with same legacy m.Thread continues the same conversation.
			receive(json.RawMessage(`{"id":"leg_2","text":"follow-up from legacy plugin","thread":"legacy:thread_42"}`))
			if f.sent() != 1 || lastSendOnceSession(f) != sess {
				t.Fatalf("legacy follow-up: starts=%d session=%q want %q", f.sent(), lastSendOnceSession(f), sess)
			}

			// /new in legacy thread resets only that thread binding without moving default channel target.
			receive(json.RawMessage(`{"id":"leg_new","text":"/new","thread":"legacy:thread_42"}`))
			if boundThread(s, "legacy:thread_42") != "" {
				t.Fatal("/new did not unbind legacy thread")
			}
			if rt, err := s.channelTarget(context.Background(), "examplechat"); err != nil || !rt.main {
				t.Fatalf("/new moved channel default target: %+v %v", rt, err)
			}
			wantNote := i18n.T(s.botLang(context.Background()), "assistant-channels_plugin.thread_next_is_new")
			f.mu.Lock()
			defer f.mu.Unlock()
			if len(*sent) == 0 || !strings.Contains((*sent)[len(*sent)-1]["text"].(string), wantNote) {
				t.Fatalf("/new reply = %+v, want %q", *sent, wantNote)
			}
		})
	}
}
