package integration_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/webpublishadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestSupervisorRoutes(t *testing.T) {
	ctx := t.Context()
	base := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if base == "" {
		t.Skip("database fixture unavailable")
	}
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	url, release, err := dbtest.Own(ctx, base)
	check(err)
	defer release()
	store, err := db.Open(ctx, url, db.ManagerSet)
	check(err)
	defer store.Close()
	book := assistantwire.RulebookConfig{Slug: "lead-common", Title: "Shared rules", Audience: assistantwire.RulebookAudience{Roles: []string{"leader"}, InjectSnapshot: true}}
	check(store.PutSetting(ctx, "assistant", assistant.Settings{MachineID: "node-a", Main: "main-1", Leaders: []string{"lead-dir-1"}, Rulebooks: []assistantwire.RulebookConfig{book}}))
	const rule = "Check the review date before dispatch."
	_, err = store.AppendAssistantEntry(ctx, proto.AssistantEntry{ID: "rule-alpha", At: time.Now().UTC(), Type: "rule", Text: rule, By: "agent", Trust: "agent", Status: "active", Scope: proto.AssistantEntryScope{Executor: "assistant"}, Rule: &proto.AssistantEntryRule{Rulebook: book.Slug, Key: "review"}})
	check(err)
	check(store.InsertTrack(ctx, db.Track{Slug: "space-alpha", Title: "Alpha", Kind: "orchestration", Template: "space"}))
	check(store.NoteConversationSpaces(ctx, []db.ConversationSpace{
		{MachineID: "node-a", SessionID: "lead-space-1", Space: "space-alpha"},
		{MachineID: "node-a", SessionID: "side-1", Space: "space-alpha"},
	}))
	hub := newDispatchSpyHub()
	hub.sessions = append(hub.sessions, proto.Session{MachineID: "node-a", SessionID: "side-1", Assistant: true, Space: "space-alpha", Status: proto.StatusIdle})
	service := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return store }, Logf: t.Logf})
	now := time.Now().UTC()
	const work = "todo_space_review"
	check(store.CreateTodo(ctx, db.TodoRow{ID: work, Title: "Review the draft", Origin: "member-1", CreatedAt: now, UpdatedAt: now}))
	check(store.PutTodoSupervision(ctx, db.TodoSupervisionRow{TodoID: work, Supervisor: "side-1", SupervisorSource: "plan", DoneWhen: []string{"Draft checked"}, UpdatedAt: now}))
	const path = "/api/v1/assistant/spaces/space-alpha/supervisor"
	const tracks = "/api/v1/assistant/tracks"
	const assign = `{"conversation_id":"side-1"}`
	request := func(method, path, body string, status int) string {
		t.Helper()
		w := serveReq(service, "full", method, path, body)
		if w.Code != status {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	if w := serveReq(service, "scoped", "PUT", path, assign); w.Code != 403 {
		t.Fatal(w.Code)
	}
	request("PUT", path, `{}`, 400)
	request("PUT", path, `{"conversation_id":null}`, 400)
	request("PUT", path, `{"conversation_id":"missing-1"}`, 409)
	before := request("GET", tracks, "", 200)
	if strings.Contains(before, `"supervisor":`) {
		t.Fatal(before)
	}
	body := request("PUT", tracks+"/space-alpha", `{"revision":1,"config_override":{"supervisor":"lead-space-1"}}`, 200)
	var track assistantwire.Track
	check(json.Unmarshal([]byte(body), &track))
	assertSupervisor := func(track assistantwire.Track, id string) {
		t.Helper()
		want := assistantwire.TrackSupervisor{ConversationID: wireids.ConversationID(id), Name: "Alpha", State: "active"}
		if track.Supervisor == nil || *track.Supervisor != want {
			t.Fatalf("supervisor: got %+v, want %+v", track.Supervisor, want)
		}
	}
	assertSupervisor(track, "lead-space-1")
	t.Run("USM02SpaceRules", func(t *testing.T) {
		for _, id := range []string{"lead-space-1", "side-1"} {
			text := service.Context(ctx, assistant.ContextParams{MachineID: "node-a", SessionID: id}).Text
			if !strings.Contains(text, "Alpha") || strings.Contains(text, rule) != (id == "lead-space-1") {
				t.Fatalf("%s space context: %q", id, text)
			}
		}
	})
	rows, err := store.Tracks(ctx)
	check(err)
	if strings.Contains(string(rows[0].ConfigOverride), "supervisor") {
		t.Fatal("legacy key persisted")
	}
	request("PUT", path, assign, 200)
	assertSupervisor(findTrack(t, service, "space-alpha"), "side-1")
	// A second writer records the external origin after the service cached its origin book.
	var origins webpublishadapt.ExternalAgentOriginStore
	check(origins.Record(ctx, store, t.Logf, "node-a", assistantwire.AgentExternalOriginParams{MachineID: "node-a", SessionID: "lead-space-1", Role: assistantwire.AgentExternalRoleScoped}))
	request("PUT", path, `{"conversation_id":"lead-space-1"}`, 409)
	assertSupervisor(findTrack(t, service, "space-alpha"), "side-1")
	const leaders = "/api/v1/assistant/leaders"
	for query, want := range map[string]int{"": 1, "?scope=direction": 1, "?scope=space": 1, "?scope=all": 2} {
		body = request("GET", leaders+query, "", 200)
		var list struct {
			Leaders []struct {
				ID    string
				Scope string
			}
		}
		check(json.Unmarshal([]byte(body), &list))
		if len(list.Leaders) != want || (query == "?scope=space" && list.Leaders[0].ID != "side-1") || (query == "" && list.Leaders[0].ID != "lead-dir-1") {
			t.Fatal(body)
		}
	}
	request("GET", leaders+"?scope=other", "", 400)
	t.Run("USM10Archive", func(t *testing.T) {
		ledgers, err := store.ListTodoSupervision(ctx)
		check(err)
		if len(ledgers) != 1 || ledgers[0].Supervisor != "side-1" {
			t.Fatal(ledgers)
		}
		request("POST", "/api/v1/assistant/conversations/side-1/archive", "{}", 200)
		ledgers, err = store.ListTodoSupervision(ctx)
		check(err)
		if len(ledgers) != 1 || ledgers[0].Supervisor != "main-1" {
			t.Fatal(ledgers)
		}
		notice, err := store.FeedItem(ctx, "side_handover_"+work+"_side-1_main-1")
		check(err)
		if notice == nil || notice.Conversation != "main-1" || notice.Ref != work {
			t.Fatal(notice)
		}
		if got := findTrack(t, service, "space-alpha"); got.Supervisor != nil {
			t.Fatal(got.Supervisor)
		}
		request("PUT", path, assign, 409)
		request("POST", "/api/v1/assistant/conversations/side-1/unarchive", "{}", 200)
		request("PUT", path, assign, 200)
	})
	request("PUT", tracks+"/space-alpha", `{"revision":2,"archived":true}`, 200)
	if got := findTrack(t, service, "space-alpha"); !got.Archived || got.Supervisor != nil {
		t.Fatalf("archived track: %+v", got)
	}
	request("PUT", path, assign, 409)
	request("PUT", path, `{"conversation_id":""}`, 200)
	request("PUT", tracks+"/space-alpha", `{"revision":3,"archived":false,"config_override":{"supervisor":"side-1"}}`, 200)
	assertSupervisor(findTrack(t, service, "space-alpha"), "side-1")
	request("PUT", path, `{"conversation_id":""}`, 200)
	if body = request("GET", tracks, "", 200); strings.Contains(body, `"supervisor":`) {
		t.Fatal(body)
	}
	t.Run("USM10Delete", func(t *testing.T) {
		request("PUT", path, assign, 200)
		request("DELETE", "/api/v1/assistant/conversations/side-1", `{"machine_id":"node-a"}`, 200)
		if got := findTrack(t, service, "space-alpha"); got.Supervisor != nil {
			t.Fatal(got.Supervisor)
		}
		request("PUT", path, assign, 409)
	})
}
