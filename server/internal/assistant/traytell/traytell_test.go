package traytell

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// round is what one live round hands the teller.
type round struct {
	gen      uint64
	rows     func() []byte
	plans    func([]string) []byte
	in       assistantwire.TrayInput
	sessions []*proto.Session
}

func trayRowsJSON(t testing.TB, rows []assistantwire.TrayTodo) func() []byte {
	t.Helper()
	raw, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	return func() []byte { return raw }
}

func (tl *Teller) run(r round) []assistantwire.ConversationTrayEvent {
	return tl.Round(r.gen, r.rows, r.plans, r.in, r.sessions, time.UTC)
}

// fixtureRound is the round of one shared tray case (spec/fixtures/entries/tray/cases.json), its to-dos as list rows.
func fixtureRound(t *testing.T, name string) (round, assistantwire.ConversationTrayEntries) {
	t.Helper()
	raw, err := os.ReadFile("../../../../spec/fixtures/entries/tray/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Cases []struct {
			Name     string                  `json:"name"`
			Input    assistantwire.TrayInput `json:"input"`
			Expected struct {
				Tray assistantwire.ConversationTrayEntries `json:"tray"`
			} `json:"expected"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.Cases {
		if c.Name != name {
			continue
		}
		rows := c.Input.Todos
		sessions := make([]*proto.Session, len(c.Input.Sessions))
		for i := range c.Input.Sessions {
			sessions[i] = &c.Input.Sessions[i]
		}
		return round{gen: 1, rows: trayRowsJSON(t, rows), sessions: sessions,
			in: assistantwire.TrayInput{Main: c.Input.Main, Interactions: c.Input.Interactions, Now: c.Input.Now}}, c.Expected.Tray
	}
	t.Fatalf("no case %s", name)
	return round{}, assistantwire.ConversationTrayEntries{}
}

func entriesJSON(t *testing.T, e assistantwire.ConversationTrayEntries) string {
	t.Helper()
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestNothingIsToldBeforeTheToDosWereRead(t *testing.T) {
	var tl Teller
	if told := tl.run(round{in: assistantwire.TrayInput{Main: "main-chat", Now: time.Now()}}); told != nil {
		t.Fatalf("told %v before the list was read", told)
	}
	if _, ok := tl.Of("main-chat"); ok {
		t.Fatal("a tray before the list was read")
	}
}

func TestATrayIsToldWhenItChangesAndGoesUpARev(t *testing.T) {
	var tl Teller
	r, want := fixtureRound(t, "steps_fold_under_their_parent")
	told := tl.run(r)
	if len(told) != 1 || told[0].Conversation != "main-chat" || told[0].Tray.Rev != 1 || told[0].Tray.Epoch == "" {
		t.Fatalf("first round told %+v", told)
	}
	if got := entriesJSON(t, told[0].Tray.Entries); got != entriesJSON(t, want) {
		t.Fatalf("entries %s, want %s", got, entriesJSON(t, want))
	}
	if again := tl.run(r); len(again) != 0 {
		t.Fatalf("an unchanged round told %+v", again)
	}
	// the hand-opened Agent stops: In progress has one group less
	stopped := *r.sessions[len(r.sessions)-1]
	stopped.State, stopped.Status = "idle", "idle"
	r.sessions = append(r.sessions[:len(r.sessions)-1:len(r.sessions)-1], &stopped)
	next := tl.run(r)
	if len(next) != 1 || next[0].Tray.Rev != 2 || next[0].Tray.Epoch != told[0].Tray.Epoch || next[0].Tray.Entries.Running.N != 1 {
		t.Fatalf("a changed round told %+v", next)
	}
	if kept, ok := tl.Of("main-chat"); !ok || kept.Rev != 2 {
		t.Fatalf("Of = %+v, %v", kept, ok)
	}
	if other, ok := tl.Of("elsewhere"); !ok || other.Rev != 0 || other.Epoch != told[0].Tray.Epoch || other.Entries.Running == nil || other.Entries.Running.N != 0 {
		t.Fatalf("a conversation with no task: %+v, %v", other, ok)
	}
}

func TestAConversationWhoseTasksWentIsToldOnceEmpty(t *testing.T) {
	var tl Teller
	r, _ := fixtureRound(t, "another_conversation_groups_only_its_own_tasks")
	first := tl.run(r)
	var budget assistantwire.ConversationTray
	for _, x := range first {
		if x.Conversation == "budget-chat" {
			budget = x.Tray
		}
	}
	if budget.Rev != 1 || budget.Entries.Running.N != 1 {
		t.Fatalf("budget-chat first told %+v", budget)
	}
	r.gen, r.rows = 2, trayRowsJSON(t, []assistantwire.TrayTodo{})
	gone := tl.run(r)
	var emptied *assistantwire.ConversationTrayEvent
	for i := range gone {
		if gone[i].Conversation == "budget-chat" {
			emptied = &gone[i]
		}
	}
	if emptied == nil || emptied.Tray.Rev != 2 || emptied.Tray.Entries.Running.N != 0 || len(emptied.Tray.Entries.Running.Rows) != 0 {
		t.Fatalf("budget-chat after its tasks went: %+v", emptied)
	}
	if conversations := tl.conversations(r.in.Main, r.in.Now); len(conversations) != 1 || conversations[0] != "main-chat" {
		t.Fatalf("still sorted: %v", conversations)
	}
	if kept, _ := tl.Of("budget-chat"); kept.Rev != 2 {
		t.Fatalf("its rev went back: %+v", kept)
	}
}

func TestPlansAreLoadedOncePerList(t *testing.T) {
	var tl Teller
	r, _ := fixtureRound(t, "steps_fold_under_their_parent")
	var rows []assistantwire.TrayTodo
	if err := json.Unmarshal(r.rows(), &rows); err != nil {
		t.Fatal(err)
	}
	rows[0].PlanID = "p-trip"
	r.rows = trayRowsJSON(t, rows)
	loads := 0
	r.plans = func(ids []string) []byte {
		loads++
		if len(ids) != 1 || ids[0] != "p-trip" {
			t.Fatalf("loads %v", ids)
		}
		return []byte(`{"p-trip":{"id":"p-trip","conversation":"main-chat","state":"started","tasks":[{"todo_id":"t-trip"}]}}`)
	}
	tl.run(r)
	tl.run(r)
	if loads != 1 {
		t.Fatalf("loaded %d times for one list", loads)
	}
	r.gen = 2
	tl.run(r)
	if loads != 2 || tl.plans["p-trip"].Conversation != "main-chat" || tl.plans["p-trip"].Tasks[0].TodoID != wireids.TodoID("t-trip") {
		t.Fatalf("loads %d, plans %+v", loads, tl.plans)
	}
}

func TestListRowsAreEncodedOnlyForANewGeneration(t *testing.T) {
	var tl Teller
	r, _ := fixtureRound(t, "steps_fold_under_their_parent")
	encode := r.rows
	calls := 0
	r.rows = func() []byte {
		calls++
		return encode()
	}
	tl.run(r)
	tl.run(r)
	if calls != 1 {
		t.Fatalf("rows encoded %d times for one generation", calls)
	}
	r.gen = 2
	tl.run(r)
	if calls != 2 {
		t.Fatalf("rows encoded %d times after a new generation", calls)
	}
}

func TestRunningOf(t *testing.T) {
	var tl Teller
	if got := tl.RunningOf("main-chat"); got != nil {
		t.Fatalf("before first round: %+v, want nil", got)
	}
	r, _ := fixtureRound(t, "steps_fold_under_their_parent")
	tl.run(r)
	if got := tl.RunningOf(""); got != nil {
		t.Fatalf("empty conversation: %+v, want nil", got)
	}
	got := tl.RunningOf("main-chat")
	want, ok := tl.Of("main-chat")
	if !ok || got == nil || got.N != want.Entries.Running.N || len(got.Rows) != len(want.Entries.Running.Rows) {
		t.Fatalf("RunningOf(main-chat) = %+v, want %+v", got, want.Entries.Running)
	}
}
