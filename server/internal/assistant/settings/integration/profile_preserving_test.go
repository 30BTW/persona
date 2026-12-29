package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	g "github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/settings/featurechoice/choicetest"
	"github.com/nwverse/persona/server/internal/assistant/settings/timezone"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/settingshape"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

type profileDigestStore struct{ *platformtest.MemStore }

func (store profileDigestStore) SettingsWithAttentionDigest(ctx context.Context, key string, out any) (*int, error) {
	if _, err := store.Setting(ctx, key, out); err != nil {
		return nil, err
	}
	var minutes *int
	_, err := store.Setting(ctx, "test.digest", &minutes)
	return minutes, err
}

func (store profileDigestStore) PutAttentionDigest(ctx context.Context, minutes int) error {
	return store.PutSetting(ctx, "test.digest", minutes)
}

func (store profileDigestStore) PutSettingsWithAttentionDigest(ctx context.Context, values map[string]any, minutes int) error {
	values["test.digest"] = minutes
	return store.PutSettings(ctx, values)
}

func TestProfilePreservesOnlyStoredMembers(t *testing.T) {
	const future = `{"steps":[null,false,9007199254740993],"mode":"keep"}`
	for _, test := range []struct {
		name, patch string
		digest      int
		retention   taskworkspace.Retention
	}{
		{"ordinary", "", 0, ""},
		{"digest", `,"todos_v2_digest_window_minutes":60`, 60, ""},
		{"retention", `,"workspace_cleanup_retention":"168h"`, 0, "168h"},
		{"both", `,"workspace_cleanup_retention":"168h","todos_v2_digest_window_minutes":60`, 60, "168h"},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := &platformtest.MemStore{}
			var backend assistant.Store = store
			if test.digest != 0 {
				store.SetRaw("test.digest", []byte("30"))
				backend = profileDigestStore{store}
			}
			service := newBatchService(t, newBatchTestHub("en", false), backend)
			request := func(method, body string) map[string]json.RawMessage {
				t.Helper()
				response := assistantHTTPRequest(t, service, method, "/api/v1/assistant", "assistant", "full", body)
				var view map[string]json.RawMessage
				if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &view) != nil {
					t.Fatalf("%s: %d %s", method, response.Code, response.Body)
				}
				for _, key := range []string{"future_policy", "retired_choice", "client_only"} {
					if _, found := view[key]; found {
						t.Errorf("%s exposed %s", method, key)
					}
				}
				return view
			}
			request(http.MethodGet, "")
			store.SetRaw("assistant", []byte(`{"notes":"before","retired_choice":false,"future_policy":`+future+`}`))
			request(http.MethodPut, `{"notes":"edited","future_policy":null,"client_only":true`+test.patch+`}`)
			if view := request(http.MethodGet, ""); string(view["notes"]) != `"edited"` {
				t.Fatalf("cached notes = %s", view["notes"])
			}
			var saved map[string]json.RawMessage
			if _, err := store.Setting(t.Context(), "assistant", &saved); err != nil {
				t.Fatal(err)
			}
			if string(saved["future_policy"]) != future || string(saved["retired_choice"]) != "false" || saved["client_only"] != nil ||
				string(saved["notes"]) != `"edited"` || saved["todos_v2_digest_window_minutes"] != nil {
				t.Fatalf("unexpected persisted profile: %s", saved)
			}
			var digest int
			if _, err := store.Setting(t.Context(), "test.digest", &digest); err != nil || digest != test.digest {
				t.Fatalf("digest = %d, want %d: %v", digest, test.digest, err)
			}
			var retention taskworkspace.RetentionSetting
			if _, err := store.Setting(t.Context(), taskworkspace.RetentionSettingKey, &retention); err != nil || retention.Override != test.retention {
				t.Fatalf("retention = %s, want %s: %v", retention.Override, test.retention, err)
			}
		})
	}
}

// newerProfile is the profile of a later build that knows one more member.
type newerProfile struct {
	assistant.Settings
	Future []int64 `json:"future_policy"`
}

func (p newerProfile) MarshalJSON() ([]byte, error) {
	return settingshape.MarshalFlat(struct {
		profileFields
		Future []int64 `json:"future_policy"`
	}{profileFields(p.Settings), p.Future}, p.SettingSegments())
}

func (p *newerProfile) UnmarshalJSON(data []byte) error {
	if err := json.Unmarshal(data, &p.Settings); err != nil {
		return err
	}
	var own struct {
		Future []int64 `json:"future_policy"`
	}
	err := json.Unmarshal(data, &own)
	p.Future = own.Future
	return err
}

func TestProfileUpgradeEditRollback(t *testing.T) {
	store := &platformtest.MemStore{}
	store.SetRaw("assistant", []byte(`{"machine_id":"server","launcher":"claude","tasks_kernel":false,"settings_v2":true,"todos_v2":false,"integrations_v2":true,"retired_choice":false}`))
	var upgrade settingshape.Preserving[newerProfile]
	if _, err := store.Setting(t.Context(), "assistant", &upgrade); err != nil {
		t.Fatal(err)
	}
	next := upgrade.Value()
	next.Future, next.Zone = []int64{42, 9007199254740993}, timezone.Named("UTC")
	if err := store.PutSetting(t.Context(), "assistant", upgrade.With(next)); err != nil {
		t.Fatal(err)
	}
	raw, _ := store.Raw("assistant")
	if err := settingshape.CheckRoundTrip[assistant.Settings](raw); err != nil {
		t.Fatal(err)
	}
	older := newBatchService(t, newBatchTestHub("en", false), store)
	response := assistantHTTPRequest(t, older, http.MethodPut, "/api/v1/assistant", "assistant", "full", `{"notes":"after rollback"}`)
	if response.Code != http.StatusOK {
		t.Fatalf("rollback save: %d %s", response.Code, response.Body)
	}
	var restored settingshape.Preserving[newerProfile]
	if _, err := store.Setting(t.Context(), "assistant", &restored); err != nil {
		t.Fatal(err)
	}
	next.Notes = new("after rollback")
	if want := upgrade.With(next); !reflect.DeepEqual(restored, want) {
		gotJSON, _ := store.Raw("assistant")
		wantJSON, err := json.Marshal(want)
		t.Fatalf("rollback changed unrelated settings: got %s, want %s (encode: %v)", gotJSON, wantJSON, err)
	}
}

// A rollback writer knows only notes. Each handoff decodes the persisted
// JSON again so no in-memory copy can hide a lost field or rounded integer.
func TestMenuRollingProfile(t *testing.T) {
	type legacy struct {
		Notes string `json:"notes"`
	}
	type current = settingshape.Preserving[assistant.Settings]
	store := new(g.Store)
	const key = settings.ProfileKey
	// A patch with extra client keys follows the mixed writer, which
	// resolves the selected machine against the manager's inventory.
	g.Put(t, store, key, json.RawMessage(`{"machine_id":"default-machine","launcher":"claude","timezone":"UTC","pinned_directions_migrated":true,
		"future_policy":{"id":9007199254740993,"choices":[null,false,{"limit":9223372036854775807}]},"retired":false}`))
	initial := g.Read[current](t, store, key)
	want := initial.Value()
	check := func() {
		t.Helper()
		if got := g.Read[current](t, store, key); !reflect.DeepEqual(got, initial.With(want)) {
			t.Fatalf("profile after handoff = %s, want %s", g.JSON(t, got), g.JSON(t, initial.With(want)))
		}
	}
	editOld := func(notes string) {
		t.Helper()
		old := g.Read[settingshape.Preserving[legacy]](t, store, key)
		g.Put(t, store, key, old.With(legacy{Notes: notes}))
		want.Notes = &notes
		check()
	}
	s, _ := menuService(store)
	new(g.Trace).Do(t, s, "PUT", g.Root, `{"main_context_menu":false}`, 200)
	want.Features = choicetest.Labs(w.UILabs{MainContextMenu: w.LabOff})
	check()
	editOld("older writer")
	restarted, _ := menuService(store)
	out := new(g.Trace).Do(t, restarted, "PATCH", g.Root, `{"main_context_menu":true,"expected_ui_labs":{"main_context_menu":false},"future_policy":null,"client_only":true}`, 200)
	var reply map[string]json.RawMessage
	if json.Unmarshal(out.Body.Bytes(), &reply) != nil || reply["client_only"] != nil || reply["future_policy"] != nil {
		t.Fatal("unknown fields in response")
	}
	want.Features = choicetest.Labs(w.UILabs{MainContextMenu: w.LabOn})
	check()
	new(g.Trace).Do(t, restarted, "PATCH", g.Root, `{"main_context_menu":null,"expected_ui_labs":{"main_context_menu":true}}`, 200)
	want.Features = choicetest.Labs(w.UILabs{MainContextMenu: w.LabUnset})
	check()
	editOld("rollback")
}

func TestWorkspaceReclaimPolicySettingsRoundTrip(t *testing.T) {
	store := &platformtest.MemStore{}
	service := newBatchService(t, newBatchTestHub("en", false), store)
	call := func(method, body string, wantCode int) map[string]json.RawMessage {
		t.Helper()
		resp := assistantHTTPRequest(t, service, method, "/api/v1/assistant", "assistant", "full", body)
		if resp.Code != wantCode {
			t.Fatalf("%s %s: status=%d want=%d body=%s", method, body, resp.Code, wantCode, resp.Body)
		}
		var out map[string]json.RawMessage
		_ = json.Unmarshal(resp.Body.Bytes(), &out)
		return out
	}
	view := call(http.MethodGet, "", http.StatusOK)
	if string(view["workspace_reclaim_on_pr_merged"]) != "false" || string(view["workspace_reclaim_on_archive"]) != "false" {
		t.Fatalf("default policy switches = (%s, %s), want (false, false)", view["workspace_reclaim_on_pr_merged"], view["workspace_reclaim_on_archive"])
	}
	view = call(http.MethodPatch, `{"workspace_reclaim_on_pr_merged":true,"workspace_reclaim_on_archive":true}`, http.StatusOK)
	if string(view["workspace_reclaim_on_pr_merged"]) != "true" || string(view["workspace_reclaim_on_archive"]) != "true" {
		t.Fatalf("enabled policy switches = (%s, %s), want (true, true)", view["workspace_reclaim_on_pr_merged"], view["workspace_reclaim_on_archive"])
	}
	// Null boolean values are rejected.
	call(http.MethodPatch, `{"workspace_reclaim_on_pr_merged":null}`, http.StatusBadRequest)
	call(http.MethodPatch, `{"workspace_reclaim_on_archive":null}`, http.StatusBadRequest)
	// Unrelated profile writes keep the persisted switches and retention intact.
	view = call(http.MethodPut, `{"notes":"keep policy"}`, http.StatusOK)
	if string(view["workspace_reclaim_on_pr_merged"]) != "true" || string(view["workspace_reclaim_on_archive"]) != "true" {
		t.Fatalf("unrelated PUT dropped switches: (%s, %s)", view["workspace_reclaim_on_pr_merged"], view["workspace_reclaim_on_archive"])
	}
	var savedPolicy taskworkspace.ReclaimPolicySetting
	if ok, err := store.Setting(t.Context(), taskworkspace.ReclaimPolicySettingKey, &savedPolicy); err != nil || !ok || !savedPolicy.ReclaimOnPRMerged || !savedPolicy.ReclaimOnArchive {
		t.Fatalf("persisted policy setting = %+v ok=%t err=%v", savedPolicy, ok, err)
	}
	// Simulate an older Manager overwriting assistant.workspace_cleanup_retention
	// with only the legacy two fields (retention + effective_since); newer policy
	// switches stored in assistant.workspace_reclaim_policy must survive intact.
	store.SetRaw(taskworkspace.RetentionSettingKey, []byte(`{"retention":"72h","effective_since":"2026-12-01T00:00:00Z"}`))
	view = call(http.MethodGet, "", http.StatusOK)
	if string(view["workspace_cleanup_retention"]) != `"72h"` || string(view["workspace_reclaim_on_pr_merged"]) != "true" || string(view["workspace_reclaim_on_archive"]) != "true" {
		t.Fatalf("older manager retention write erased policy switches: retention=%s pr=%s archive=%s",
			view["workspace_cleanup_retention"], view["workspace_reclaim_on_pr_merged"], view["workspace_reclaim_on_archive"])
	}

	// Simulate an upgraded store that only has legacy embedded flags in
	// assistant.workspace_cleanup_retention (no dedicated policy row yet): a
	// retention-only PATCH must preserve and migrate both flags.
	legacyStore := &platformtest.MemStore{}
	legacyStore.SetRaw(taskworkspace.RetentionSettingKey, []byte(`{"retention":"24h","effective_since":"2026-12-01T00:00:00Z","reclaim_on_pr_merged":true,"reclaim_on_archive":true}`))
	legacySvc := newBatchService(t, newBatchTestHub("en", false), legacyStore)
	resp := assistantHTTPRequest(t, legacySvc, http.MethodPatch, "/api/v1/assistant", "assistant", "full", `{"workspace_cleanup_retention":"168h"}`)
	if resp.Code != http.StatusOK {
		t.Fatalf("legacy retention-only PATCH: %d %s", resp.Code, resp.Body)
	}
	var legacyView map[string]json.RawMessage
	if err := json.Unmarshal(resp.Body.Bytes(), &legacyView); err != nil {
		t.Fatal(err)
	}
	if string(legacyView["workspace_cleanup_retention"]) != `"168h"` || string(legacyView["workspace_reclaim_on_pr_merged"]) != "true" || string(legacyView["workspace_reclaim_on_archive"]) != "true" {
		t.Fatalf("retention-only PATCH dropped legacy embedded switches: retention=%s pr=%s archive=%s",
			legacyView["workspace_cleanup_retention"], legacyView["workspace_reclaim_on_pr_merged"], legacyView["workspace_reclaim_on_archive"])
	}
	var migrated taskworkspace.ReclaimPolicySetting
	if ok, err := legacyStore.Setting(t.Context(), taskworkspace.ReclaimPolicySettingKey, &migrated); err != nil || !ok || !migrated.ReclaimOnPRMerged || !migrated.ReclaimOnArchive {
		t.Fatalf("migrated policy row = %+v ok=%t err=%v", migrated, ok, err)
	}
}

type unloadedTodoStorageHub struct {
	*batchTestHub
	t *testing.T
}

func (h *unloadedTodoStorageHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	switch call.Method {
	case "machine.storage.git":
		return json.RawMessage(`{"machine_id":"box","managed_worktrees":[{"resource_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","resource_kind":"owned_worktree","repo_id":"app","path":"/home/dev/.herdr/worktrees/app/wt","physical_identity":"phys-1","expected_version":"ver-1","estimated_bytes":2048,"can_reclaim":true}],"workspace_object_stores":[],"repo_mirrors":[]}`), nil
	case "sessions.list":
		return json.RawMessage(`{"sessions":[],"incomplete":false}`), nil
	}
	return h.batchTestHub.DeviceCall(ctx, call)
}

func TestOwnedWorktreeOccupancyFailsClosedWhenTodosUnloaded(t *testing.T) {
	store := &platformtest.MemStore{}
	hub := &unloadedTodoStorageHub{
		batchTestHub: newBatchTestHub("en", false, assistant.Device{ID: "box", Reachable: true, Online: true}),
		t:            t,
	}
	// Fresh Service has todosLoaded()==false because no todo inventory has been loaded yet.
	service := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
		Logf:    safeBatchLogf(t),
	})
	resp := assistantHTTPRequest(t, service, http.MethodGet, "/api/v1/machines/box/storage/git", "assistant", "full", "")
	if resp.Code != http.StatusOK {
		t.Fatalf("storage/git = %d %s", resp.Code, resp.Body)
	}
	var report struct {
		ManagedWorktrees []struct {
			CanReclaim bool   `json:"can_reclaim"`
			SkipReason string `json:"skip_reason"`
		} `json:"managed_worktrees"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if len(report.ManagedWorktrees) != 1 || report.ManagedWorktrees[0].CanReclaim || report.ManagedWorktrees[0].SkipReason != "occupancy_unverified" {
		t.Fatalf("expected fail-closed occupancy_unverified when todos are unloaded, got %+v", report.ManagedWorktrees)
	}
}
