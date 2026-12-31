package swarmhttptest_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// withheldFixture is a hub whose manager lists the chat of a bot, chat, and two sessions of nobody's, and has two archived ones, of
// which old-chat is the bot's. No row says whose chat it is, as one made of an archive record does not.
type withheldFixture struct {
	*fleetFixture
	t *testing.T
}

func newWithheldFixture(t *testing.T, incomplete bool) withheldFixture {
	f := withheldFixture{newFleetFixture(t), t}
	f.sessions(t, fleetOwner, "limit=1", http.StatusOK) // the first reader, which starts the index
	f.tell(incomplete, nil, "chat", "one", "two")
	return f
}

func fleetRow(id string, archived bool) proto.Session {
	return proto.Session{MachineID: "box", SessionID: id, Title: "Kept title of " + id, Status: proto.StatusOffline, State: proto.StateOffline, Archived: archived, UpdatedAt: time.Unix(1_700_000_000, 0)}
}

// tell is what a manager says that gives nobody a row of withheld: the archived rows and those ids, then its list.
func (f withheldFixture) tell(incomplete bool, withheld []string, listed ...string) {
	f.t.Helper()
	archived, list := []proto.Session{}, []proto.Session{}
	for _, id := range []string{"old-chat", "old-one"} {
		if !slices.Contains(withheld, id) {
			archived = append(archived, fleetRow(id, true))
		}
	}
	for _, id := range listed {
		if !slices.Contains(withheld, id) {
			list = append(list, fleetRow(id, false))
		}
	}
	f.send(f.t, assistantwire.EventFleetArchived, map[string]any{"machine_id": "box", "sessions": archived, "incomplete": incomplete, "withheld": withheld})
	f.send(f.t, assistantwire.EventFleetSessions, assistantwire.FleetSessions{MachineID: "box", Sessions: list, Incomplete: incomplete})
	f.wantResyncs(f.t, 0)
}

func (f withheldFixture) next(query string) string {
	f.t.Helper()
	var page struct {
		Next string `json:"next_cursor"`
	}
	if err := json.Unmarshal(f.sessions(f.t, fleetOwner, query+"&limit=1", http.StatusOK), &page); err != nil || page.Next == "" {
		f.t.Fatalf("%s: no second page: %+v, %v", query, page, err)
	}
	return query + "&limit=1&cursor=" + url.QueryEscape(page.Next)
}

const searchAll = "search=Kept&include_archived=1"

// A cursor keeps its pages as they were. Those with a row that is withheld since are not read any more, a search's in the archive too; the
// others go on.
func TestFleetPagesEndWhenARowIsWithheld(t *testing.T) {
	f := newWithheldFixture(t, false)
	list, search := f.next("machine_id=box"), f.next(searchAll)
	f.tell(false, nil, "chat", "one")
	f.sessions(t, fleetOwner, list, http.StatusOK) // another session left
	f.sessions(t, fleetOwner, search, http.StatusOK)
	f.tell(false, []string{"old-chat"}, "chat", "one")
	f.sessions(t, fleetOwner, list, http.StatusOK) // it has no archived row
	if body := f.sessions(t, fleetOwner, search, http.StatusConflict); !strings.Contains(string(body), "cursor_expired") {
		t.Errorf("a search of the archive goes on: %s", body)
	}
	f.tell(false, []string{"old-chat", "chat"}, "chat", "one")
	if body := f.sessions(t, fleetOwner, list, http.StatusConflict); strings.Contains(string(body), "Kept title") {
		t.Errorf("the list goes on: %s", body)
	}
	if body := string(f.sessions(t, fleetOwner, searchAll+"&limit=50", http.StatusOK)); strings.Contains(body, "chat") || !strings.Contains(body, "title of old-one") || !strings.Contains(body, "title of one") {
		t.Errorf("a new search: %s", body)
	}
}

// While the list of a computer is not complete the hub keeps the rows it does not have. One that is withheld goes all the same.
func TestFleetWithheldRowsAreNotKept(t *testing.T) {
	f := newWithheldFixture(t, true)
	want := func(what string, chat bool) {
		t.Helper()
		for _, query := range []string{"machine_id=box&limit=50", searchAll + "&limit=50"} {
			if body := string(f.sessions(t, fleetOwner, query, http.StatusOK)); strings.Contains(body, "chat") != chat || !strings.Contains(body, "title of two") {
				t.Errorf("%s: %s: %s", what, query, body)
			}
		}
	}
	f.tell(true, nil, "one")
	want("not listed", true)
	f.tell(true, []string{"old-chat", "chat"}, "one")
	want("withheld", false)
	f.tell(true, nil, "chat", "one")
	want("told again", true)
}

// What is withheld comes with a patch of the archived rows too, whether or not a row changed.
func TestFleetWithheldByAPatch(t *testing.T) {
	f := newWithheldFixture(t, false)
	f.start(t, fleetRow("started", false))
	search, base := f.next(searchAll), 0
	patch := func(p map[string]any) {
		p["machine_id"], p["base"] = "box", base
		base++
		f.send(t, assistantwire.EventFleetArchivedPatch, p)
		f.wantResyncs(t, 0)
	}
	patch(map[string]any{"upsert": []proto.Session{fleetRow("old-two", true)}})
	f.sessions(t, fleetOwner, search, http.StatusOK)
	f.page(t, fleetOwner, "session_id=started", 1)
	patch(map[string]any{"withheld": []string{"old-chat", "started"}, "remove": []string{"old-chat"}})
	f.sessions(t, fleetOwner, search, http.StatusConflict)
	f.page(t, fleetOwner, "session_id=started", 0)
	patch(map[string]any{"upsert": []proto.Session{fleetRow("old-two", true)}})
	f.start(t, fleetRow("started", false))
	f.page(t, fleetOwner, "session_id=started", 0)
	patch(map[string]any{"withheld": []string{}})
	f.start(t, fleetRow("started", false))
	f.page(t, fleetOwner, "session_id=started", 1)
}

// A session that has just started is read by its id before any list has it. It is not when it is withheld, whenever that is told.
func TestFleetRecentStartOfAWithheldChat(t *testing.T) {
	f := newWithheldFixture(t, false)
	f.start(t, fleetRow("started", false))
	f.page(t, fleetOwner, "session_id=started&include_hidden=1", 1)
	f.tell(false, []string{"started"}, "chat", "one")
	f.page(t, fleetOwner, "session_id=started&include_hidden=1", 0)
	f.start(t, fleetRow("started", false))
	f.page(t, fleetOwner, "session_id=started&include_hidden=1", 0)
	f.start(t, fleetRow("of-nobody", false))
	f.page(t, fleetOwner, "session_id=of-nobody", 1)
}
