package assistant

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func TestTasksGASettingsLifecycle(t *testing.T) {
	store := &memStore{}
	mustDo(t, store.PutSetting(t.Context(), settingsKey, json.RawMessage(`{"todos_v2":false,"tasks_kernel":false}`)))
	hub := newFakeHub().withMachine()
	service := newServiceOn(t, hub, store)
	service.id = "example-manager"
	check := func(s *Service, method, body, zone string) {
		t.Helper()
		response, state := permissionSettingsRequest(t, s, method, "/api/v1/assistant", s.id, "full", body)
		if response.Code != http.StatusOK || !state.TodosV2 || !state.TasksKernel || state.Timezone != zone {
			t.Fatalf("%s %s: HTTP %d, flags %t/%t, timezone %q, want 200, both flags on and timezone %q",
				method, body, response.Code, state.TodosV2, state.TasksKernel, state.Timezone, zone)
		}
		if method == http.MethodPut {
			snapshot := hub.lastSnapshot()
			if snapshot.Seq == 0 || !snapshot.TasksKernel {
				t.Fatalf("%s: snapshot %d has tasks_kernel=%t, want true", body, snapshot.Seq, snapshot.TasksKernel)
			}
		}
	}
	check(service, http.MethodPut, `{"todos_v2":true,"expected_todos_v2":true,"tasks_kernel":true,"expected_tasks_kernel":true,"timezone":"UTC"}`, "UTC")
	check(service, http.MethodPut, `{"tasks_kernel":null,"expected_tasks_kernel":false,"timezone":"Asia/Tokyo"}`, "Asia/Tokyo")
	reloaded := newServiceOn(t, hub, store)
	reloaded.id = service.id
	check(reloaded, http.MethodGet, "", "Asia/Tokyo")

	var stored map[string]json.RawMessage
	if ok, err := store.Setting(t.Context(), settingsKey, &stored); err != nil || !ok ||
		string(stored["todos_v2"]) != "false" || string(stored["tasks_kernel"]) != "false" {
		t.Fatalf("saved rollback preferences: todos_v2=%s tasks_kernel=%s (found %t, error %v)", stored["todos_v2"], stored["tasks_kernel"], ok, err)
	}
}

func TestTasksKernelManagerHelloNamesWireSupport(t *testing.T) {
	b := NewBusHub(BusOptions{})
	params := b.client.HelloParams().(map[string]any)
	if caps := params["capabilities"].([]string); !slices.Contains(caps, assistantwire.CapabilityTaskContracts) {
		t.Fatalf("manager.hello omitted %q from %v", assistantwire.CapabilityTaskContracts, caps)
	}
}

func TestTasksKernelSettingsValidation(t *testing.T) {
	s := newServiceOn(t, newFakeHub().withMachine(), &memStore{})
	manager := s.managerIdentity()
	for _, tc := range []struct {
		name, target, role, body string
		status                   int
	}{
		{"string", manager, "full", `{"tasks_kernel":"true","todos_v2":false}`, http.StatusBadRequest},
		{"number", manager, "full", `{"tasks_kernel":1}`, http.StatusBadRequest},
		{"non-boolean expectation", manager, "full", `{"tasks_kernel":true,"expected_tasks_kernel":"true"}`, http.StatusBadRequest},
		{"untargeted reset", "", "full", `{"tasks_kernel":null}`, http.StatusBadRequest},
		{"other manager", "another", "full", `{"tasks_kernel":true}`, http.StatusForbidden},
		{"read-only role", manager, "read", `{"tasks_kernel":true}`, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response, _ := permissionSettingsRequest(t, s, http.MethodPut, "/api/v1/assistant", tc.target, tc.role, tc.body)
			if response.Code != tc.status {
				t.Fatalf("PUT returned %d %s, want %d", response.Code, response.Body, tc.status)
			}
		})
	}
	if saved, ok := s.savedSettings(t.Context()); !ok || saved.TasksKernel.isSet() || saved.TodosV2 != nil {
		t.Fatal("a rejected patch changed the saved preferences")
	}
}

func TestSettingsV2ProfileLifecycle(t *testing.T) {
	check := func(t *testing.T, newStore func(*testing.T) Store) {
		for _, tc := range []struct{ name, initial, stored string }{
			{"off", `{"timezone":"Europe/Paris","settings_v2":false}`, "false"},
			{"unset", `{"timezone":"Europe/Paris"}`, ""},
			{"on", `{"timezone":"Europe/Paris","settings_v2":true}`, "true"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				const path = "/api/v1/assistant"
				ctx := t.Context()
				store := newStore(t)
				if err := store.PutSetting(ctx, settingsKey, json.RawMessage(tc.initial)); err != nil {
					t.Fatal(err)
				}
				var initial json.RawMessage
				if ok, err := store.Setting(ctx, settingsKey, &initial); err != nil || !ok {
					t.Fatalf("read seed settings: found %t, error %v", ok, err)
				}

				hub := newFakeHub().withMachine()
				s := newServiceOn(t, hub, store)
				receipt := func(method, url, body string) assistantView {
					t.Helper()
					w, view := permissionSettingsRequest(t, s, method, url, s.managerIdentity(), "full", body)
					if w.Code != http.StatusOK || !view.SettingsV2 {
						t.Fatalf("%s %s %s: want 200 and settings_v2: true, got %d %s", method, url, body, w.Code, w.Body)
					}
					return view
				}
				receipt(http.MethodGet, path, "")
				receipt(http.MethodGet, path+"?archived=true", "")
				if !s.SettingsV2Enabled(ctx) || rawSetting(t, s, settingsKey) != string(initial) {
					t.Fatal("settings v2 should be enabled without changing the stored profile")
				}

				s.originSet(ctx, "server", "extension-chat", OriginExtension, "", "example-ext")
				keys := []string{settingsKey, models.ModelRecordKey("assistant"), originsKey}
				for _, write := range []struct{ method, zone string }{
					{http.MethodPut, "UTC"}, {http.MethodPatch, "Asia/Tokyo"},
				} {
					before := make(map[string]string, len(keys))
					for _, key := range keys {
						before[key] = rawSetting(t, s, key)
					}
					seq := hub.lastSnapshot().Seq
					for _, body := range []string{`{}`, `{"settings_v2":null}`, `{"settings_v2":true}`, `{"settings_v2":true}`} {
						receipt(write.method, path, body)
					}
					res, err := serveHTTP(ctx, s, assistantwire.HTTPRequest{
						Method: write.method, Path: path,
						Header: map[string][]string{
							assistantwire.ManagerHeader: {s.managerIdentity()}, "Accept-Language": {"en"}, RoleHeader: {"full"},
						},
						Body: []byte(`{"settings_v2":false,"timezone":"America/New_York","labs_seen":["terminal"],"launcher":"claude","main":"extension-chat"}`),
					}, nil)
					var conflict map[string]string
					if err != nil || json.Unmarshal(res.Body, &conflict) != nil || res.Status != http.StatusConflict ||
						len(conflict) != 2 || conflict["code"] != "settings_v2_graduated" || conflict["error"] != "Settings v2 is now always enabled." {
						t.Fatalf("%s explicit false: %d %s, err=%v", write.method, res.Status, res.Body, err)
					}
					for _, key := range keys {
						if got := rawSetting(t, s, key); got != before[key] {
							t.Fatalf("%s compatibility-only or rejected write changed %s from %s to %s", write.method, key, before[key], got)
						}
					}
					if hub.lastSnapshot().Seq != seq {
						t.Fatalf("%s compatibility-only or rejected write published a profile change", write.method)
					}

					view := receipt(write.method, path, `{"settings_v2":true,"timezone":`+strconv.Quote(write.zone)+`}`)
					var saved map[string]json.RawMessage
					if ok, err := store.Setting(ctx, settingsKey, &saved); err != nil || !ok ||
						string(saved["settings_v2"]) != tc.stored || string(saved["timezone"]) != strconv.Quote(write.zone) || view.Timezone != write.zone {
						t.Fatalf("%s mixed write: stored %s, view timezone %q, found %t, error %v",
							write.method, rawSetting(t, s, settingsKey), view.Timezone, ok, err)
					}
				}
			})
		}
	}
	t.Run("memory", func(t *testing.T) { check(t, func(*testing.T) Store { return &memStore{} }) })
	t.Run("postgres", func(t *testing.T) {
		check(t, func(t *testing.T) Store { return openChannelDB(t, newMigratedDatabase(t, db.ManagerSet)) })
	})
}
