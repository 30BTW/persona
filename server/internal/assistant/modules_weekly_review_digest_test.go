package assistant

import (
	"context"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords/source"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// weeklyReviewDigestStore is a database with the owner's indexed messages and the triage's turn events.
type weeklyReviewDigestStore struct {
	*memStore
	hits   []db.SearchHitRow
	events []db.WorkEvent
}

func (st *weeklyReviewDigestStore) SearchUserItemsBetween(_ context.Context, from, to time.Time, limit int) ([]db.SearchHitRow, error) {
	var out []db.SearchHitRow
	for _, h := range st.hits {
		if h.Role == "user" && !h.TS.Before(from) && h.TS.Before(to) && len(out) < limit {
			out = append(out, h)
		}
	}
	return out, nil
}

func (st *weeklyReviewDigestStore) PutSessionWork(context.Context, db.SessionWork) error { return nil }
func (st *weeklyReviewDigestStore) SessionWorks(context.Context, time.Time) ([]db.SessionWork, error) {
	return nil, nil
}
func (st *weeklyReviewDigestStore) PruneSessionWork(context.Context, time.Time) error { return nil }
func (st *weeklyReviewDigestStore) AddWorkEvent(context.Context, db.WorkEvent) error  { return nil }
func (st *weeklyReviewDigestStore) WorkEvents(_ context.Context, since time.Time) ([]db.WorkEvent, error) {
	return slices.DeleteFunc(slices.Clone(st.events), func(e db.WorkEvent) bool { return e.At.Before(since) }), nil
}

// TestWeeklyReviewDigestReading: the day digests read the owner's own words and the Agents' turn lines in the window,
// never a Health conversation or session, an Assistant conversation's turns, a slash command, or a conversation no
// longer listed; a knowledge base switched off reads as empty.
func TestWeeklyReviewDigestReading(t *testing.T) {
	ctx := context.Background()
	day := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	at := func(hour int) time.Time { return day.Add(time.Duration(hour) * time.Hour) }
	conversations := []proto.Session{
		{MachineID: "server", SessionID: "c-trip", Assistant: true, Title: "Trip planning", Status: proto.StatusIdle},
		{MachineID: "server", SessionID: "c-health", Assistant: true, Title: "Sleep", Space: SpaceHealth, Status: proto.StatusIdle},
	}
	agents := []proto.Session{
		{SessionID: "a-app", Title: "app sign-in", Cwd: "/home/u/src/app", Status: proto.StatusIdle},
		{SessionID: "a-health", Title: "workout log", Space: SpaceHealth, Status: proto.StatusIdle},
	}
	user := func(session string, hour int, body string) db.SearchHitRow {
		return db.SearchHitRow{MachineID: "server", SessionID: session, Role: "user", TS: at(hour), Body: body}
	}
	triaged := func(machine, session string, when time.Time, line string) db.WorkEvent {
		return db.WorkEvent{At: when, MachineID: machine, SessionID: session, Kind: "triaged", Detail: map[string]any{"line": line}}
	}
	told := func(machine, session string, when time.Time, text string) db.WorkEvent {
		return db.WorkEvent{At: when, MachineID: machine, SessionID: session, Kind: source.OwnerInputEvent, Detail: map[string]any{"text": text}}
	}
	st := &weeklyReviewDigestStore{memStore: &memStore{},
		hits: []db.SearchHitRow{
			user("c-trip", 9, "Book the train to the coast"),
			user("c-health", 9, "I slept badly again"),
			user("c-trip", 10, "/compact"),
			user("c-trip", 11, "   "),
			user("c-gone", 12, "From a conversation no longer listed"),
			user("c-trip", 25, "Tomorrow's words"),
		},
		events: []db.WorkEvent{
			triaged("mbp", "a-app", at(15), "Finished the sign-in redesign; tests pass."),
			triaged("mbp", "a-health", at(16), "Logged a workout."),
			triaged("server", "c-trip", at(17), "An Assistant conversation's turn."),
			triaged("mbp", "a-app", at(-1), "Yesterday's turn."),
			{At: at(14), MachineID: "mbp", SessionID: "a-app", Kind: replyWaitEvent},
			triaged("mbp", "a-app", at(13), "Started the sign-in redesign."),
			told("mbp", "a-app", at(12), "Make the sign-in button obvious."),
			told("mbp", "a-health", at(12), "Log today's run."),
			told("server", "c-trip", at(12), "A message to an Assistant conversation."),
			told("mbp", "a-app", at(-2), "Yesterday's message."),
			told("mbp", "a-app", at(19), "   "),
			told("mbp", "a-app", at(20), "And another thing: check the dark mode."),
		},
	}
	// The owner's words come from the assistant's computer as the hub lists it; the Agents' turns name their sessions
	// as the devices keep them (a second service: with devices, the list comes from them).
	f := newFakeHub().withMachine()
	f.setSessions("server", conversations...)
	port := weeklyReviewPort{s: withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)}))}
	fleet := newFakeHub().withMachine()
	withDevs := withSettings(t, fleet, New(Options{Hub: fleet, Store: func() Store { return st }, Logf: testLogf(t)}))
	devs := newFleetDevs()
	devs.add("mbp", "MacBook")
	devs.setSessions("mbp", agents)
	// An assistant conversation on the MacBook, unmarked in the devices' rows: known by its directory.
	withDevs.devs = devs
	mbp, _ := withDevs.fleetMachine("mbp")
	devs.setSessions("mbp", append(slices.Clone(agents), proto.Session{SessionID: "c-mbp", Cwd: mbp.assistantCwd(), Status: proto.StatusIdle}))
	st.events = append(st.events, triaged("mbp", "c-mbp", at(18), "The assistant's own turn on the MacBook."))
	devs.add("server", "Server")
	devs.setSessions("server", slices.Clone(conversations))
	withDevs.devs = devs
	agentPort := weeklyReviewPort{s: withDevs}

	words, err := port.OwnerWords(ctx, day, day.AddDate(0, 0, 1), 10)
	if err != nil || len(words) != 1 || words[0].Text != "Book the train to the coast" || words[0].Conversation != "Trip planning" {
		t.Fatalf("owner words %+v %v", words, err)
	}
	if one, _ := port.OwnerWords(ctx, day, day.AddDate(0, 0, 2), 1); len(one) != 1 {
		t.Fatalf("limit 1: %+v", one)
	}

	lines, err := agentPort.AgentLines(ctx, day, day.AddDate(0, 0, 1), 10)
	if err != nil || len(lines) != 2 || lines[0].Line != "Started the sign-in redesign." || lines[1].Agent != "app sign-in" ||
		lines[1].Dir != "/home/u/src/app" {
		t.Fatalf("agent lines %+v %v", lines, err)
	}
	if one, _ := agentPort.AgentLines(ctx, day, day.AddDate(0, 0, 1), 1); len(one) != 1 || one[0].Line != "Started the sign-in redesign." {
		t.Fatalf("limit 1: %+v", one)
	}

	// What the owner told their Agents: the Health space, the assistant's own conversations (marked or known by their
	// directory) and other days are left out, and a blank message is not one (#22076).
	told2, err := agentPort.OwnerAgentWords(ctx, day, day.AddDate(0, 0, 1), 10)
	if err != nil || len(told2) != 2 || told2[0].Text != "Make the sign-in button obvious." ||
		told2[0].Agent != "app sign-in" || told2[0].Dir != "/home/u/src/app" ||
		told2[1].Text != "And another thing: check the dark mode." {
		t.Fatalf("owner words to Agents %+v %v", told2, err)
	}
	// The limit keeps the newest, as AgentLines' does.
	if one, _ := agentPort.OwnerAgentWords(ctx, day, day.AddDate(0, 0, 1), 1); len(one) != 1 ||
		one[0].Text != "And another thing: check the dark mode." {
		t.Fatalf("limit 1: %+v", one)
	}

	// No knowledge base on this manager: its sources are empty, not failures.
	if chats, err := port.ChatDays(ctx, day, day.AddDate(0, 0, 1), 1000); err != nil || len(chats) != 0 {
		t.Fatalf("chats without a knowledge base: %+v %v", chats, err)
	}
	if logs, err := port.ProjectLines(ctx, day, day.AddDate(0, 0, 1), 10); err != nil || len(logs) != 0 {
		t.Fatalf("timelines without a knowledge base: %+v %v", logs, err)
	}
	if meetings, err := port.Meetings(ctx, day, day.AddDate(0, 0, 1), 10); err != nil || len(meetings) != 0 {
		t.Fatalf("meetings without a knowledge base: %+v %v", meetings, err)
	}
}

func TestWeeklyReviewDates(t *testing.T) {
	shanghai, _ := time.LoadLocation("Asia/Shanghai")
	from := time.Date(2026, 11, 28, 0, 0, 0, 0, shanghai)
	got := weeklyReviewDates(from, time.Date(2026, 12, 4, 17, 0, 0, 0, shanghai), shanghai)
	if len(got) != 7 || got[0] != "2026-11-28" || got[6] != "2026-12-04" {
		t.Fatalf("a week: %v", got)
	}
	if got := weeklyReviewDates(from, from.AddDate(0, 0, 1), shanghai); !slices.Equal(got, []string{"2026-11-28"}) {
		t.Fatalf("one day: %v", got)
	}
}

// TestWeeklyReviewSkipsHealthInTheKnowledgeBase: whatever in the knowledge base is marked as health stays out of the
// review even though health information is not meant to be there: a chat tagged health, a project tagged health or
// linked to a health document, a meeting at a health appointment or tagged health. The others are read.
func TestWeeklyReviewSkipsHealthInTheKnowledgeBase(t *testing.T) {
	ctx := context.Background()
	s := newKBService(t, newFakeHub().withMachine())
	e := kbEng(t, s)
	port := weeklyReviewPort{s: s}
	zone := e.Store.Zone()
	noon := time.Now().In(zone).AddDate(0, 0, -1)
	noon = time.Date(noon.Year(), noon.Month(), noon.Day(), 12, 0, 0, 0, zone)
	from, to := noon.Add(-36*time.Hour), noon.Add(36*time.Hour)

	for _, chat := range []string{"team", "clinic", "gym"} {
		if _, err := e.Ingest(ctx, kbSentSource{}, kb.SourceChat{ID: chat, Name: chat, Kind: "group"},
			[]kb.SourceMessage{{ID: chat + "-1", At: noon, Text: "a message in " + chat, Mine: true}}); err != nil {
			t.Fatal(err)
		}
	}
	tag := func(id string, tags ...string) {
		c, ok := e.Store.Chat(id)
		if !ok {
			var ids []string
			for _, c := range e.Store.Chats() {
				ids = append(ids, c.ID)
			}
			t.Fatalf("no chat %s among %v", id, ids)
		}
		c.Tags = tags
		if err := e.Store.PutChat(c); err != nil {
			t.Fatal(err)
		}
	}
	tag("example-clinic", "Health")
	tag("example-gym", "fitness", "健康") // i18n-ignore: a tag as an older entry holds it

	put := func(it *kb.Item) {
		if err := e.Store.PutItem(it); err != nil {
			t.Fatal(err)
		}
	}
	put(&kb.Item{Kind: kb.KindDoc, ID: "blood-test", Title: "Blood test results", Category: "health"})
	put(&kb.Item{Kind: kb.KindDoc, ID: "spec", Title: "Billing spec"})
	put(&kb.Item{Kind: kb.KindEvent, ID: "doctor", Title: "Doctor's appointment", At: noon, Category: "health"})
	put(&kb.Item{Kind: kb.KindEvent, ID: "sync", Title: "Weekly sync", At: noon})
	for _, p := range []*kb.Project{
		{Slug: "billing", Name: "Billing", Kind: "short", Status: "active", Items: []string{"docs/spec"}},
		{Slug: "checkup", Name: "Checkup", Kind: "short", Status: "active", Tagging: kb.Tagging{Tags: []string{"health"}}},
		{Slug: "records", Name: "Records", Kind: "short", Status: "active", Items: []string{"docs/blood-test"}},
	} {
		if err := e.Store.PutProject(p); err != nil {
			t.Fatal(err)
		}
		if err := e.Store.AppendLog(p.Slug, noon, "doc", p.Name+" moved"); err != nil {
			t.Fatal(err)
		}
	}
	meeting := func(id, title string, event string) {
		w := kb.RecordingWrite{ID: recordingwire.ID(id), Title: title, StartedAt: noon, EndedAt: noon.Add(30 * time.Minute), Language: "en",
			Minutes: &recordingwire.RecordingWriteMinutes{Title: title, Markdown: "# " + title, Points: []recordingwire.MinutesPoint{{Text: title + " point"}}}}
		if event != "" {
			w.Meeting = &recordingwire.RecordingWriteMeeting{Kind: recordingwire.CalendarEvents, ID: recordingwire.ItemID(event)}
		}
		if _, err := e.PutExtensionRecording(w, "minutes-ext", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	meeting("11111111-1111-4111-8111-111111111111", "Weekly sync", "sync")
	meeting("22222222-2222-4222-8222-222222222222", "Doctor's appointment", "doctor")

	chats, err := port.ChatDays(ctx, from, to, 1<<20)
	if err != nil || len(chats) != 1 || chats[0].Chat != "team" {
		t.Fatalf("chats %+v %v", chats, err)
	}
	lines, err := port.ProjectLines(ctx, from, to, 10)
	if err != nil || len(lines) != 1 || lines[0].Project != "Billing" {
		t.Fatalf("timelines %+v %v", lines, err)
	}
	meetings, err := port.Meetings(ctx, from, to, 10)
	if err != nil || len(meetings) != 1 || meetings[0].Title != "Weekly sync" {
		t.Fatalf("meetings %+v %v", meetings, err)
	}
}
