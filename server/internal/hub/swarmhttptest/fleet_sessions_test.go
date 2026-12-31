package swarmhttptest_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

const fleetTodo = "todo_00000000000000aa"

func TestColdFleetExactLookup(t *testing.T) {
	live := proto.Session{
		MachineID: "box", SessionID: "chat", Assistant: true, Title: "Live chat",
		Status: proto.StatusIdle, State: proto.StateIdle, Queued: []string{"Next step"},
		Todo: &proto.TodoRef{ID: fleetTodo, Title: "Private task"},
	}
	live.SetCreationID(fleetTodo)
	brief := live
	brief.SessionID = "brief"
	f := newFleetFixture(t, live, brief)
	f.page(t, fleetOwner, "summary=0", 0)
	if f.lookups.Load() != 0 {
		t.Fatal("ordinary list queried the manager for a session")
	}
	// Each representation starts with a cold session. The resync covers the whole machine.
	for _, tc := range []struct {
		mode, id string
		queued   []string
		resyncs  int
	}{
		{"summary=0", "chat", live.Queued, 1},
		{"summary=1", "brief", nil, 0},
	} {
		query := tc.mode + "&session_id=" + tc.id + "&include_archived=1"
		got := f.page(t, fleetOwner, query, 1)
		if got.MachineID != "box" || got.SessionID != tc.id || got.Manager != fleetManager || !got.Assistant ||
			got.Title != live.Title || got.Todo == nil || *got.Todo != *live.Todo {
			t.Fatalf("%s: got %s/%s from %q, title %q, task %+v", tc.mode, got.MachineID, got.SessionID, got.Manager, got.Title, got.Todo)
		}
		if !slices.Equal(got.Queued, tc.queued) {
			t.Fatalf("%s: queued detail = %q, want %q", tc.mode, got.Queued, tc.queued)
		}
		f.wantResyncs(t, tc.resyncs)
		reader := f.page(t, fleetReader, query, 1)
		if reader.SessionID != tc.id || reader.Title != live.Title || reader.Todo != nil || reader.CreationID() != "" {
			t.Fatalf("%s: extension got %q, title %q, task %+v, creation %q", tc.mode, reader.SessionID, reader.Title, reader.Todo, reader.CreationID())
		}
	}
	f.page(t, fleetReader, "session_id=chat&todo="+fleetTodo, 0)
	f.page(t, fleetOwner, "summary=0", 0)
	f.wantResyncs(t, 0)

	// Only a subsequent fleet list makes this row part of the index.
	before := f.lookups.Load()
	listed := live
	listed.Title = "Listed chat"
	f.send(t, assistantwire.EventFleetSessions, assistantwire.FleetSessions{MachineID: "box", Sessions: []proto.Session{listed}})
	f.wantResyncs(t, 0)
	for _, query := range []string{"summary=0", "session_id=chat&summary=0&include_archived=1"} {
		if row := f.page(t, fleetOwner, query, 1); row.Title != listed.Title || f.lookups.Load() != before {
			t.Fatalf("%s: expected the indexed title without another lookup, got %q", query, row.Title)
		}
	}
}

// The chats of a bot leave the list when its folder is blocked. A reader that began to page before is not given what its pages were
// frozen with: it starts again, and gets the list without them.
func TestFleetPagesEndWhenABotsChatLeaves(t *testing.T) {
	row := func(id string) proto.Session {
		return proto.Session{MachineID: "box", SessionID: id, Title: "Title of " + id, Status: proto.StatusIdle, State: proto.StateIdle}
	}
	chat := row("chat")
	chat.SetBot(&proto.BotRef{ID: "b1", Name: "Helper"})
	f := newFleetFixture(t)
	list := func(rows ...proto.Session) {
		f.send(t, assistantwire.EventFleetSessions, assistantwire.FleetSessions{MachineID: "box", Sessions: rows})
		f.wantResyncs(t, 0)
	}
	next := func() string {
		var page struct {
			Next string `json:"next_cursor"`
		}
		if err := json.Unmarshal(f.sessions(t, fleetOwner, "limit=1", http.StatusOK), &page); err != nil || page.Next == "" {
			t.Fatalf("no second page: %+v, %v", page, err)
		}
		return "limit=1&cursor=" + url.QueryEscape(page.Next)
	}
	f.sessions(t, fleetOwner, "limit=1", http.StatusOK) // the first reader, which starts the index
	list(chat, row("one"), row("two"))
	open := next()
	list(chat, row("one"))
	f.sessions(t, fleetOwner, open, http.StatusOK) // another session left: the pages go on as they were
	open = next()
	list(row("one"), row("two"))
	if body := f.sessions(t, fleetOwner, open, http.StatusConflict); !strings.Contains(string(body), "cursor_expired") || strings.Contains(string(body), "chat") {
		t.Errorf("the next page after the chat left: %s", body)
	}
	if body := f.sessions(t, fleetOwner, "limit=10", http.StatusOK); strings.Contains(string(body), "Title of chat") || !strings.Contains(string(body), "Title of two") {
		t.Errorf("from the start: %s", body)
	}
}

func TestFleetExactLookupHiddenSession(t *testing.T) {
	live := proto.Session{MachineID: "box", SessionID: "hidden", Status: proto.StatusIdle, State: proto.StateIdle}
	live.SetSessionHidden(true)
	archived := live
	archived.SessionID, archived.Archived = "past", true
	f := newFleetFixture(t, live, archived)
	wantHidden := func(query string, want proto.Session) {
		t.Helper()
		got := f.page(t, fleetOwner, query, 1)
		if got.SessionID != want.SessionID || !got.SessionHidden() || got.Archived != want.Archived {
			t.Fatalf("%s: expected hidden session %q with archived = %t", query, want.SessionID, want.Archived)
		}
	}
	const exact = "summary=0&session_id=hidden"
	wantHidden("summary=0&session_id=past&include_archived=1", archived)
	f.wantResyncs(t, 0)
	wantHidden(exact, live)
	f.wantResyncs(t, 1)
	if calls := f.lookups.Load(); calls != 2 {
		t.Fatalf("got %d manager lookups for two unindexed sessions", calls)
	}

	f.send(t, assistantwire.EventFleetSessions, assistantwire.FleetSessions{MachineID: "box", Sessions: []proto.Session{live}})
	f.wantResyncs(t, 0)
	f.page(t, fleetOwner, "summary=0", 0)
	wantHidden("summary=0&include_hidden=1", live)
	wantHidden(exact, live)
	if f.lookups.Load() != 2 {
		t.Fatal("indexed session triggered another manager lookup")
	}
}

func TestFleetExactLookupVisibility(t *testing.T) {
	deleted := proto.Session{MachineID: "box", SessionID: "deleted", Assistant: true}
	f := newFleetFixture(t, deleted,
		proto.Session{MachineID: "box", SessionID: "removed", Status: proto.StatusOffline, State: proto.StateOffline},
		proto.Session{MachineID: "box", SessionID: "private", Assistant: true, Space: "private"},
		proto.Session{MachineID: "box", SessionID: "archived", Archived: true},
		proto.Session{MachineID: "box", SessionID: "active", Status: proto.StatusIdle, State: proto.StateIdle},
	)
	// The Hub's tombstone must win even when the manager would still return a live conversation.
	deleted.SetDeleted(true)
	f.send(t, assistantwire.EventFleetSessions, assistantwire.FleetSessions{MachineID: "box", Sessions: []proto.Session{deleted}})
	f.wantResyncs(t, 0)
	f.page(t, fleetOwner, "session_id=active&manager="+assistantwire.AssistantID, 0)
	if f.lookups.Load() != 0 {
		t.Fatal("foreign manager filter reached the owner")
	}
	t.Run("extension other_manager", func(t *testing.T) {
		for _, query := range []string{
			"machine_id=box&session_id=active&manager=" + assistantwire.AssistantID,
			"machine_id=other&session_id=active",
		} {
			raw := f.sessions(t, fleetReader, query, http.StatusForbidden)
			var denial struct{ Code string }
			if json.Unmarshal(raw, &denial) != nil || denial.Code != "other_manager" {
				t.Fatalf("%s: want other_manager, got %s", query, raw)
			}
			if f.lookups.Load() != 0 {
				t.Fatalf("%s: denied request reached the lookup handler", query)
			}
		}
	})
	f.page(t, fleetOwner, "session_id=deleted&include_archived=1", 0)
	f.page(t, fleetOwner, "session_id=removed&include_archived=1", 0)
	f.page(t, fleetReader, "session_id=private", 0)
	f.page(t, fleetOwner, "session_id=active&state=offline", 0)
	f.page(t, fleetOwner, "session_id=archived", 0)
	archived := f.page(t, fleetOwner, "session_id=archived&include_archived=1", 1)
	if !archived.Archived || archived.SessionID != "archived" || archived.Manager != fleetManager {
		t.Fatalf("got session %q from %q, archived = %t", archived.SessionID, archived.Manager, archived.Archived)
	}
	for _, id := range []string{"missing", "legacy"} {
		before := f.lookups.Load()
		f.page(t, fleetOwner, "session_id="+id, 0)
		if f.lookups.Load() != before+1 {
			t.Fatalf("expected a single lookup for %s", id)
		}
	}
	f.wantResyncs(t, 0)
	if row := f.page(t, fleetOwner, "session_id=private", 1); row.Space != "private" {
		t.Fatalf("owner got space %q", row.Space)
	}
	f.wantResyncs(t, 1)
}

func TestFailedWholeFleetListResync(t *testing.T) {
	f := newFleetFixture(t)
	whole := assistantwire.FleetSessions{
		MachineID: "box", TodosTold: []wireids.TodoID{fleetTodo},
		Sessions: []proto.Session{{MachineID: "box", SessionID: "listed", Title: "Before", Todo: &proto.TodoRef{ID: fleetTodo, Title: "Task"}}},
	}
	partial := whole
	partial.Incomplete = true
	partial.Sessions = slices.Clone(whole.Sessions)
	partial.Sessions[0].Title = "Recovered"
	patch := json.RawMessage(`{"machine_id":"box","base":0,"rows":{"listed":{"machine_id":"box","session_id":"listed","title":"Patched"}}}`)
	for _, tc := range []struct{ name, invalid string }{
		{"envelope", `{"machine_id":"box","sessions":[],"muted":123}`},
		{"incomplete row", `{"machine_id":"box","incomplete":true,"sessions":[{"session_id":"listed","title":"Partial"},7]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Even an incomplete snapshot clears the outstanding request. The next failure needs a new one.
			for _, good := range []assistantwire.FleetSessions{whole, partial} {
				f.send(t, assistantwire.EventFleetSessions, good)
				f.wantResyncs(t, 0)
				title := good.Sessions[0].Title
				if row := f.page(t, fleetReader, "summary=0", 1); row.Title != title || row.Todo == nil {
					t.Fatalf("after %q, got title %q, task %+v", title, row.Title, row.Todo)
				}
				f.send(t, assistantwire.EventFleetSessions, json.RawMessage(tc.invalid))
				f.wantResyncs(t, 1)
				f.send(t, assistantwire.EventFleetSessions, json.RawMessage(tc.invalid))
				f.send(t, assistantwire.EventFleetSessionsPatch, patch)
				f.wantResyncs(t, 0)
				if row := f.page(t, fleetReader, "summary=0", 1); row.Title != title || row.Todo != nil {
					t.Fatalf("after rejection, got title %q, task %+v", row.Title, row.Todo)
				}
			}
			f.send(t, assistantwire.EventFleetSessions, whole)
			f.send(t, assistantwire.EventFleetSessionsPatch, patch)
			f.wantResyncs(t, 0)
			if row := f.page(t, fleetOwner, "summary=0", 1); row.Title != "Patched" {
				t.Fatalf("patch after recovery returned %q", row.Title)
			}
		})
	}
}
