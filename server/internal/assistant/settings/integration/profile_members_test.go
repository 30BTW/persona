package integration_test

import (
	_ "embed"
	"encoding/json"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/settingshape"
)

// profileAllMembers is a stored profile with every member set, written by the release before settings had segments.
//
//go:embed testdata/profile_all_members.json
var profileAllMembers []byte

func members(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("%v: %s", err, raw)
	}
	return out
}

func TestProfileKeepsEveryStoredMember(t *testing.T) {
	if err := settingshape.CheckRoundTrip[assistant.Settings](profileAllMembers); err != nil {
		t.Fatal(err)
	}
	// A member that was never set stays out, except those that always were written.
	empty, err := json.Marshal(assistant.Settings{})
	if err != nil {
		t.Fatal(err)
	}
	always := []string{"cache_keepalive_cloud_code", "code_projects", "conversation_groups", "conversation_tag_filters", "extension_conversation",
		"focused_directions", "health_main_chat", "hide_leader_view_bar", "kb_topic_tree", "launcher", "machine_id",
		"main_context_menu", "main_tray_exclude_directions", "owner_reply_approval_phrases", "review_report", "rpg_role_icons", "selection_menu",
		"session_insights", "side_workspace", "sidebar_derived_click_popover", "sidebar_keep_place", "task_detail_tabs",
		"todo_detail_layout", "verify_drawer", "workspace_rules"}
	if got := slices.Sorted(maps.Keys(members(t, empty))); !slices.Equal(got, always) {
		t.Fatalf("an unset profile writes %v, want %v", got, always)
	}
}

// One edit through the API changes its own member and leaves the tool settings and unknown members as they were stored.
func TestProfileEditKeepsToolSettings(t *testing.T) {
	const tools = `"load_all_tools":false,"sota_tool_surface":"compact","TOOL_FOLDING":false,"tool_folding_sensitive":"fold","code_mode":true,"code_mode_level":"write"`
	store := &platformtest.MemStore{}
	store.SetRaw("assistant", []byte(`{"machine_id":"server","launcher":"claude","future_policy":{"id":9007199254740993},`+tools+`}`))
	service := newBatchService(t, newBatchTestHub("en", false), store)
	call := func(method, body string) map[string]any {
		t.Helper()
		response := assistantHTTPRequest(t, service, method, "/api/v1/assistant", "assistant", "full", body)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", method, response.Code, response.Body)
		}
		return members(t, response.Body.Bytes())
	}
	want := map[string]any{"load_all_tools": false, "sota_tool_surface": "compact", "tool_folding": false,
		"tool_folding_sensitive": "fold", "code_mode": true, "code_mode_level": "write"}
	check := func(where string, got map[string]any) {
		t.Helper()
		for key, value := range want {
			if !reflect.DeepEqual(got[key], value) {
				t.Errorf("%s: %s = %v, want %v", where, key, got[key], value)
			}
		}
		if _, kept := got["TOOL_FOLDING"]; kept {
			t.Errorf("%s: another spelling of a known member was kept as an unknown one", where)
		}
	}
	check("GET", call(http.MethodGet, ""))
	check("PUT", call(http.MethodPut, `{"notes":"edited","tool_folding":true}`)) // PUT never wrote the tool settings
	raw, _ := store.Raw("assistant")
	saved := members(t, raw)
	check("stored", saved)
	if saved["notes"] != "edited" || saved["future_policy"] == nil {
		t.Errorf("stored profile = %s", raw)
	}
}

// A reader that goes on after a decode error, as the default launcher's does, still gets every member but the bad one.
func TestProfileWithOneBadMemberKeepsTheRest(t *testing.T) {
	for _, bad := range []string{"timezone", "tool_folding"} { // a field of the profile, a member of a segment
		row := members(t, profileAllMembers)
		want := row["launcher"]
		row[bad] = []int{1}
		raw, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		var got assistant.Settings
		if json.Unmarshal(raw, &got) == nil {
			t.Fatalf("%s: a list was accepted", bad)
		}
		if got.Launcher != want || !got.Tools.LoadsAll() || got.Closing.IdleAfter() != 7*time.Hour {
			t.Errorf("%s: launcher %q, loads all %t, closes after %v", bad, got.Launcher, got.Tools.LoadsAll(), got.Closing.IdleAfter())
		}
	}
}
