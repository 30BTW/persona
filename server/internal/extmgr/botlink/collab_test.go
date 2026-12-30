package botlink_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/collab"
	"github.com/nwverse/persona/server/internal/collabport"
)

func init() { collabport.Provide(collab.NewPortFactory()) }

const liaison = "/api/v1/settings/collab/lark"

// asked are the requests that wait for the owner, as the database has them.
func (s *outageStore) asked(t *testing.T) []string {
	t.Helper()
	var saved struct {
		Requests []struct {
			ID string `json:"id"`
		} `json:"requests"`
	}
	if _, err := s.DB.Setting(t.Context(), "collab.lark", &saved); err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for _, r := range saved.Requests {
		ids = append(ids, r.ID)
	}
	return ids
}

// roundtable is the owner's command in a group's topic, as the platform delivers it.
func roundtable(id, words string) []byte {
	content, _ := json.Marshal(map[string]string{"text": "@_user_1 /roundtable " + words})
	raw, _ := json.Marshal(map[string]any{"schema": "2.0",
		"header": map[string]any{"event_id": "ev_" + id, "event_type": botcard.EventMessage, "app_id": "cli_old"},
		"event": map[string]any{"sender": map[string]any{"sender_id": map[string]any{"open_id": "ou_owner"}, "sender_type": "user"},
			"message": map[string]any{"message_id": id, "chat_id": "oc_group", "chat_type": "group", "thread_id": "omt_" + id, "message_type": "text",
				"content": string(content), "mentions": []map[string]any{{"key": "@_user_1", "name": "Example", "id": map[string]any{"open_id": "ou_bot"}}}}}})
	return raw
}

// The owner approves while a new host has yet to read whose bot it is. Nothing can be done for the request then, so it
// stays, and can be approved again; once it is approved it is used up.
func TestAnApprovalWhileTheBotIsAwayKeepsTheRequest(t *testing.T) {
	store := openStore(t)
	store.save(t, paired("cli_old"))
	w := start(t, store, nil)
	w.connected(1)
	must := func(want int, method, path string, body any) map[string]any {
		t.Helper()
		code, out := w.http(method, path, body)
		if code != want {
			t.Fatalf("%s %s: %d %v, want %d", method, path, code, out, want)
		}
		return out
	}
	member := func(id, kind, role string, binding map[string]any) map[string]any {
		return map[string]any{"participant_id": id, "display_name": id, "kind": kind, "role": role, "binding": binding}
	}
	must(http.StatusOK, "PUT", "/api/v1/settings/collab", map[string]any{"enabled": true})
	group := must(http.StatusCreated, "POST", "/api/v1/collab/groups", map[string]any{"name": "Panel", "members": []any{
		member("host", "persona_agent", "chair", map[string]any{"endpoint_kind": "persona_conversation", "conversation_id": "conv-host"}),
		member("one", "coding_agent", "member", map[string]any{"endpoint_kind": "coding_a2a", "agent_ref": map[string]any{"machine": "mac-1", "session": "s1"}}),
		member("two", "coding_agent", "member", map[string]any{"endpoint_kind": "coding_a2a", "agent_ref": map[string]any{"machine": "mac-1", "session": "s2"}})}})["group"].(map[string]any)["id"]
	must(http.StatusOK, "PUT", liaison, map[string]any{"enabled": true, "template_group_id": group})
	ask := func(id string) string {
		t.Helper()
		feishu.mu.Lock()
		conn := feishu.conns[len(feishu.conns)-1]
		feishu.mu.Unlock()
		if _, err := conn.handler(t.Context(), roundtable(id, "review")); err != nil {
			t.Fatal(err)
		}
		eventually(t, "the request", func() bool { return len(store.asked(t)) == 1 })
		return store.asked(t)[0]
	}

	id := ask("om_first")
	w.role(true)
	store.fail.Store(true)
	w.role(false)
	for range 2 {
		must(http.StatusConflict, "PUT", liaison, map[string]any{"approve_request": id})
		if got := store.asked(t); len(got) != 1 || got[0] != id {
			t.Fatalf("the database has %v after a refused approval, want %s", got, id)
		}
	}
	store.fail.Store(false)
	w.role(true) // a promotion reads at once, without the cooldown
	w.role(false)
	eventually(t, "the settings", func() bool { return w.call(assistantwire.FeishuStatusGet, nil) == nil })
	if out := must(http.StatusOK, "PUT", liaison, map[string]any{"approve_request": id}); len(out["bindings"].([]any)) != 1 {
		t.Fatalf("approved: %v", out)
	}
	if got := store.asked(t); len(got) != 0 {
		t.Fatalf("an approved request is still there: %v", got)
	}
	must(http.StatusConflict, "PUT", liaison, map[string]any{"approve_request": id})
	if out := must(http.StatusOK, "GET", liaison, nil); len(out["bindings"].([]any)) != 1 {
		t.Fatalf("approved twice: %v", out)
	}

	// A refusal needs no bot.
	id = ask("om_second")
	w.role(true)
	store.fail.Store(true)
	w.role(false)
	must(http.StatusOK, "PUT", liaison, map[string]any{"reject_request": id})
	if got := store.asked(t); len(got) != 0 {
		t.Fatalf("a refused request is still there: %v", got)
	}
}
