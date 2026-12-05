package weeklyreview

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

// digestNarrative is the model's narrative answer in these tests, fenced as models often answer.
const digestNarrative = "```json\n" + `{"highlights":[{"text":"Sign-in redesign shipped","detail":"Tests pass"},{"text":"  "},{"text":"Billing proposal drafted"}],` +
	`"next":[{"text":"Send the billing proposal"}],` +
	`"scripts":{"summary":"Here is your week.","highlights":"Two things stood out.","next":"Start with billing.","sources":"This is what I read.","later":"not a page"}}` + "\n```"

// digestWeek is a week of the digests' sources around the window ending Friday 2026-12-04 17:00 in Shanghai: words on
// Tuesday and Thursday, an Agent's turn, a chat and a timeline line on Wednesday, a meeting on Thursday.
func digestWeek(t *testing.T, lang string) (*service, *fakePort, time.Time) {
	t.Helper()
	loc, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Date(2026, 12, 4, 17, 0, 0, 0, loc)
	s, port := serviceAt(t, now)
	port.lang = lang
	_, _, f := weekFacts(loc)
	port.todos, port.messages = f.todos, f.messages
	dec := func(day, hour int) time.Time { return time.Date(2026, 12, day, hour, 0, 0, 0, loc) }
	port.words = []modapi.WeeklyReviewWords{
		{At: dec(1, 10), Conversation: "Billing", Text: "Draft the billing proposal outline"},
		{At: dec(3, 21), Conversation: "Persona", Text: "Remind me to call the designer tomorrow"},
	}
	port.agents = []modapi.WeeklyReviewAgentLine{{At: dec(2, 15), Agent: "app sign-in", Dir: "~/src/app", Line: "Finished the sign-in redesign; tests pass."}}
	port.chats = []modapi.WeeklyReviewChatDay{{Chat: "Design team", Kind: modapi.WeeklyReviewChatKindChat, Date: "2026-12-02",
		Lines: []string{"10:02 Sam: The new mockups are ready", "10:05 me: Thanks, I will look today"}}}
	port.lines = []modapi.WeeklyReviewLogLine{{Project: "app", Line: "- 2026-12-02 15:10 · agent · Sign-in redesign merged"}}
	port.meetings = []modapi.WeeklyReviewMeetingDigest{{Title: "Weekly sync", At: dec(3, 11), Points: []string{"Billing proposal due next week"},
		Decisions: []string{"Ship sign-in on Monday"}, Actions: []string{"Sam: final icons"}}}
	port.answers = map[string]string{"digest": "- Drafted the billing outline\n- Sign-in redesign done", "narrative": digestNarrative}
	return s, port, now
}

func prepared(t *testing.T, s *service, now time.Time) assistantwire.WeeklyReview {
	t.Helper()
	ctx := context.Background()
	if _, err := s.begin(ctx, now); err != nil {
		t.Fatal(err)
	}
	s.prepareWaiting(ctx)
	r, found, err := s.records().review(ctx, "2026-W49")
	if err != nil || !found {
		t.Fatalf("review %v %v", found, err)
	}
	return r
}

func TestDigests(t *testing.T) {
	s, port, now := digestWeek(t, "en")
	r := prepared(t, s, now)
	var kinds []assistantwire.WeeklyReviewPageKind
	for _, p := range r.Pages {
		kinds = append(kinds, p.Kind)
	}
	if want := []assistantwire.WeeklyReviewPageKind{"summary", "highlights", "done", "stuck", "effort", "rhythm", "next", "sources"}; r.State != assistantwire.WeeklyReviewStateReady || !slices.Equal(kinds, want) {
		t.Fatalf("pages %v (%s)", kinds, r.State)
	}
	// Three days had something to condense: the others are kept empty without asking the model.
	if got := len(port.asked("digest")); got != 3 {
		t.Fatalf("%d digests asked", got)
	}
	if n := port.asked("narrative"); len(n) != 1 || strings.Count(n[0].user, `"points":`) != 3 || strings.Contains(n[0].user, `"hours"`) {
		t.Fatalf("narrative asked %+v", n)
	}
	// Whole days are kept, today is not; each kept day clears the one that grew too old.
	for _, date := range []string{"2026-11-28", "2026-12-01", "2026-12-03"} {
		if len(port.rows[digestKey+date]) == 0 {
			t.Errorf("%s not kept", date)
		}
	}
	if port.rows[digestKey+"2026-12-04"] != nil || string(port.rows[digestKey+"2026-10-27"]) != "null" {
		t.Fatalf("today %s, five weeks back %s", port.rows[digestKey+"2026-12-04"], port.rows[digestKey+"2026-10-27"])
	}
	highlights := pageOf(r.Pages, "highlights")
	if highlights.Title != "What mattered" || len(highlights.Items) != 2 || highlights.Items[0].Detail != "Tests pass" ||
		highlights.Script != "Two things stood out." || pageOf(r.Pages, "next").Items[0].Text != "Send the billing proposal" {
		t.Fatalf("highlights %+v next %+v", highlights, pageOf(r.Pages, "next"))
	}
	if pageOf(r.Pages, "summary").Script != "Here is your week." || pageOf(r.Pages, "done").Script != "" {
		t.Fatalf("scripts %+v", r.Pages)
	}
	counts := map[assistantwire.WeeklyReviewSource]int{}
	for _, u := range r.Sources {
		if !u.Used {
			t.Fatalf("%s not used: %s", u.Source, u.Note)
		}
		counts[u.Source] = u.Count
	}
	if counts["conversations"] != 2 || counts["agents"] != 1 || counts["chats"] != 1 || counts["knowledge"] != 2 {
		t.Fatalf("counts %v", counts)
	}
	if got := pageOf(r.Pages, "sources").Items[5].Detail; got != "Project updates: 1 · Meetings: 1" {
		t.Fatalf("knowledge detail %q", got)
	}

	// Prepared again: only today is read again — six reads with every switch on: what the owner wrote, what they told
	// their Agents, those Agents' turns, the chats, and the knowledge base's project lines and meetings.
	reads := port.reads
	prepared(t, s, now)
	if port.reads-reads != 6 || len(port.asked("digest")) != 3 {
		t.Fatalf("again: %d reads, %d digests", port.reads-reads, len(port.asked("digest")))
	}
	// A switch changed: every day is read again with the new switches, and chats are not read.
	port.setting = json.RawMessage(`{"enabled":false,"weekday":5,"time":"17:00","sources":{"todos":true,"assistant":true,"conversations":true,"agents":true,"chats":false,"knowledge":true}}`)
	reads = port.reads
	r = prepared(t, s, now)
	if port.reads-reads != 7*5 || len(port.asked("digest")) != 6 {
		t.Fatalf("switched: %d reads, %d digests", port.reads-reads, len(port.asked("digest")))
	}
	if last := port.asked("digest")[5]; strings.Contains(last.user, "mockups") {
		t.Fatalf("chats read while off: %s", last.user)
	}
	if u := r.Sources[4]; u.Source != "chats" || u.Used || u.Note != "Switched off in the review's settings" {
		t.Fatalf("chats %+v", u)
	}
}

func TestDigestFailures(t *testing.T) {
	// No model: the days with something to condense fail, the review keeps its numbers and says why.
	s, port, now := digestWeek(t, "en")
	port.answerErr = errors.New("no model is set up")
	r := prepared(t, s, now)
	if r.State != assistantwire.WeeklyReviewStateReady || pageOf(r.Pages, "highlights").Kind != "" || len(port.asked("narrative")) != 0 {
		t.Fatalf("no model: %s %+v", r.State, r.Pages)
	}
	if u := r.Sources[2]; !u.Used || u.Note != "Read, but the summary could not be written. Check that a model is set up." {
		t.Fatalf("conversations %+v", u)
	}
	for _, date := range []string{"2026-12-01", "2026-12-02", "2026-12-03"} {
		if port.rows[digestKey+date] != nil {
			t.Errorf("%s kept without its digest", date)
		}
	}

	// An answer that is not the JSON asked for: the numbers alone, no script.
	s, port, now = digestWeek(t, "en")
	port.answers["narrative"] = "Here are some thoughts about your week."
	r = prepared(t, s, now)
	if pageOf(r.Pages, "highlights").Kind != "" || pageOf(r.Pages, "next").Kind != "" || pageOf(r.Pages, "summary").Script != "" || len(r.Pages) != 6 {
		t.Fatalf("unreadable narrative: %+v", r.Pages)
	}

	// The sources cannot be read: nothing is kept, and with the rest down too the review fails.
	s, port, now = digestWeek(t, "en")
	port.readErr, port.todosErr, port.messagesErr = errors.New("down"), errors.New("down"), errors.New("down")
	r = prepared(t, s, now)
	if r.State != assistantwire.WeeklyReviewStateFailed || len(port.rows) == 0 {
		t.Fatalf("all down: %+v", r)
	}
	for key := range port.rows {
		if strings.HasPrefix(key, digestKey) {
			t.Fatalf("%s kept while the sources were down", key)
		}
	}
}

func TestDigestDaily(t *testing.T) {
	s, port, _ := digestWeek(t, "en")
	loc := port.loc
	ctx := context.Background()
	at := func(day, hour, minute int) {
		s.now = func() time.Time { return time.Date(2026, 12, day, hour, minute, 0, 0, loc) }
	}
	port.setting = json.RawMessage(`{"enabled":false,"weekday":5,"time":"17:00","sources":{"todos":true,"assistant":true,"conversations":true,"agents":true,"chats":true,"knowledge":true}}`)
	at(2, 4, 0)
	s.digestDaily(ctx)
	if port.reads != 0 {
		t.Fatal("digested while the review is not scheduled")
	}
	port.setting = json.RawMessage(strings.Replace(string(port.setting), `"enabled":false`, `"enabled":true`, 1))
	at(2, 2, 59)
	s.digestDaily(ctx)
	if port.reads != 0 {
		t.Fatal("digested before three in the morning")
	}
	at(2, 3, 0)
	s.digestDaily(ctx)
	if len(port.asked("digest")) != 1 || len(port.rows[digestKey+"2026-12-01"]) == 0 {
		t.Fatalf("yesterday: %d asked, kept %s", len(port.asked("digest")), port.rows[digestKey+"2026-12-01"])
	}
	reads := port.reads
	s.digestDaily(ctx)
	if port.reads != reads {
		t.Fatal("digested twice")
	}
	// After a restart the kept digest stands.
	s2 := newService(port, t.Logf)
	s2.now = s.now
	s2.digestDaily(ctx)
	if port.reads != reads || len(port.asked("digest")) != 1 {
		t.Fatal("read again after a restart")
	}
	// A day kept with the Agents' older reading ("a": only the triage's lines, before #23224) is read again, once.
	var kept map[string]any
	if err := json.Unmarshal(port.rows[digestKey+"2026-12-01"], &kept); err != nil || kept["read"] != "cAgk" {
		t.Fatalf("kept %v %v", kept, err)
	}
	kept["read"] = "cagk"
	port.rows[digestKey+"2026-12-01"], _ = json.Marshal(kept)
	s3 := newService(port, t.Logf)
	s3.now = s.now
	s3.digestDaily(ctx)
	if port.reads == reads || len(port.asked("digest")) != 2 {
		t.Fatal("a day kept with the older Agents reading was not read again")
	}
	s3.digestDaily(ctx)
	if len(port.asked("digest")) != 2 {
		t.Fatal("read again after the new reading was kept")
	}

	// A failure waits an hour.
	port.readErr = errors.New("down")
	at(3, 3, 0)
	s.digestDaily(ctx)
	reads = port.reads
	at(3, 3, 59)
	s.digestDaily(ctx)
	if port.reads != reads {
		t.Fatal("retried within the hour")
	}
	port.readErr = nil
	at(3, 4, 0)
	s.digestDaily(ctx)
	if len(port.rows[digestKey+"2026-12-02"]) == 0 {
		t.Fatal("not retried after the hour")
	}
}

func TestReadNarrative(t *testing.T) {
	n, ok := readNarrative(digestNarrative)
	if !ok || len(n.Highlights) != 3 || n.Scripts["next"] != "Start with billing." {
		t.Fatalf("fenced %+v %v", n, ok)
	}
	for _, bad := range []string{"", "no JSON here", "{}", `{"highlights": "one"}`, "} backwards {"} {
		if _, ok := readNarrative(bad); ok {
			t.Errorf("%q read", bad)
		}
	}
	many := narrative{Scripts: map[string]string{"summary": strings.Repeat("x", scriptMax+10)}}
	for range highlightsMax + 3 {
		many.Highlights = append(many.Highlights, narrativeItem{Text: "a"})
	}
	pages := withNarrative("en", []assistantwire.WeeklyReviewPage{{Kind: "summary"}, {Kind: "sources"}}, many)
	if len(pages) != 3 || len(pages[1].Items) != highlightsMax || len(pages[0].Script) != scriptMax {
		t.Fatalf("bounds %+v", pages)
	}
	if got := clip("年年年", 4); got != "年" {
		t.Fatalf("clip %q", got)
	}
}

// TestDigestPrompts keeps what the model is given, in each language (UPDATE_GOLDEN=1 writes them).
func TestDigestPrompts(t *testing.T) {
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		s, port, now := digestWeek(t, lang)
		prepared(t, s, now)
		for _, kind := range []string{"digest", "narrative"} {
			calls := port.asked(kind)
			if len(calls) == 0 {
				t.Fatalf("%s %s not asked", lang, kind)
			}
			got := calls[0].system + "\n---\n" + calls[0].user + "\n"
			file := filepath.Join("testdata", kind+"."+lang+".golden")
			if os.Getenv("UPDATE_GOLDEN") != "" {
				if err := os.MkdirAll("testdata", 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if got != string(want) {
				t.Fatalf("%s changed (UPDATE_GOLDEN=1 writes it)", file)
			}
		}
	}
}
