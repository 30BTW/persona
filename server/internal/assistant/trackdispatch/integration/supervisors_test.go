package integration_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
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
	check(store.PutSetting(ctx, "assistant", assistant.Settings{MachineID: "node-a", Main: "main-1", Leaders: []string{"lead-dir-1"}}))
	check(store.InsertTrack(ctx, db.Track{Slug: "space-alpha", Title: "Alpha", Kind: "orchestration", Template: "space"}))
	check(store.NoteConversationSpaces(ctx, []db.ConversationSpace{
		{MachineID: "node-a", SessionID: "lead-space-1", Space: "space-alpha"},
		{MachineID: "node-a", SessionID: "side-1", Space: "space-alpha"},
	}))
	service := assistant.New(assistant.Options{Hub: newDispatchSpyHub(), Store: func() assistant.Store { return store }, Logf: t.Logf})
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
	if track.Supervisor != "lead-space-1" {
		t.Fatal(body)
	}
	rows, err := store.Tracks(ctx)
	check(err)
	if strings.Contains(string(rows[0].ConfigOverride), "supervisor") {
		t.Fatal("legacy key persisted")
	}
	request("PUT", path, assign, 200)
	body = request("GET", tracks, "", 200)
	if !strings.Contains(body, `"supervisor":"side-1"`) {
		t.Fatal(body)
	}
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
	request("PUT", path, `{"conversation_id":""}`, 200)
	if body = request("GET", tracks, "", 200); strings.Contains(body, `"supervisor":`) {
		t.Fatal(body)
	}
}
