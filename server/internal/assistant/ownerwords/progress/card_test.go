package progress_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

// A card with every section, in each of the owner's languages (#23000): its counts are the four the pinned card shows
// folded, in the order drawn and in the sections' colors, In progress not among them; each section has its icon and
// color; a decision's row is the question itself with its options under it; a stuck task says so in a Stuck badge in
// the caution tone and a new task in a New task badge, never in their rows' words. The whole card is a golden per
// language (UPDATE_GOLDEN=1 rewrites them).
func TestTheCardInEachLanguage(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		t.Run(string(lang), func(t *testing.T) {
			v := everySection(t, lang)
			counts := map[i18n.Lang][]wire.ViewCount{
				i18n.En:     {{Label: "Your call", Count: 1, Color: "blue"}, {Label: "No reply", Count: 1, Color: "orange"}, {Label: "Done", Count: 1, Color: "green"}, {Label: "To sort", Count: 2, Color: "purple"}},
				i18n.ZhHans: {{Label: "等你拍板", Count: 1, Color: "blue"}, {Label: "没人回", Count: 1, Color: "orange"}, {Label: "做完了", Count: 1, Color: "green"}, {Label: "待归类", Count: 2, Color: "purple"}},
				i18n.Ja:     {{Label: "判断待ち", Count: 1, Color: "blue"}, {Label: "返事なし", Count: 1, Color: "orange"}, {Label: "完了", Count: 1, Color: "green"}, {Label: "振り分け待ち", Count: 2, Color: "purple"}},
			}[lang]
			if !slices.Equal(v.Counts, counts) {
				t.Errorf("counts %+v, want %+v", v.Counts, counts)
			}
			if keys := sectionKeys(v); !slices.Equal(keys, []string{"status", "decide", "unanswered", "done_for_review", "working", "confirm"}) {
				t.Fatalf("sections %v", keys)
			}
			looks := map[string][2]string{"decide": {"bell", "blue"}, "unanswered": {"chat", "orange"}, "done_for_review": {"check", "green"},
				"working": {"clock", "gray"}, "confirm": {"tag", "purple"}}
			for _, s := range v.Sections[1:] {
				if got := [2]string{s.Icon, s.IconColor}; got != looks[s.Key] {
					t.Errorf("section %s: icon and color %v, want %v", s.Key, got, looks[s.Key])
				}
			}
			decide := v.Sections[1].Items[0]
			if decide.Title != "Merge the login fix (PR #1234) now?" || !strings.Contains(decide.Subtitle, "Merge now / Wait for review") {
				t.Errorf("the decision's row: %q / %q", decide.Title, decide.Subtitle)
			}
			var stuck, fresh *wire.Component
			for i, it := range v.Sections[4].Items {
				if it.Title == "Make CI green again" {
					stuck = &v.Sections[4].Items[i]
				}
			}
			for i, it := range v.Sections[5].Items {
				if it.Title == "Write the release notes for 2.3" {
					fresh = &v.Sections[5].Items[i]
				}
			}
			if stuck == nil || stuck.Subtitle != "quarantine TestExportRetry or rewrite it" || stuck.Badge == nil || stuck.Badge.Tone != "caution" || stuck.Badge.Color != "" {
				t.Errorf("the stuck task's row: %+v", stuck)
			}
			if fresh == nil || fresh.Subtitle != "" || fresh.Badge == nil || fresh.Badge.Color != "purple" || fresh.Badge.Tone != "" {
				t.Errorf("the new task's row: %+v", fresh)
			}
			raw, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := wire.ParseAssistantView(raw); err != nil {
				t.Fatalf("the card does not hold: %v", err)
			}
			var back wire.View
			if err := json.Unmarshal(raw, &back); err != nil || !slices.Equal(back.Counts, v.Counts) {
				t.Errorf("the counts did not come back from the wire: %+v %v", back.Counts, err)
			}
			pretty, _ := json.MarshalIndent(v, "", "  ")
			path := filepath.Join("testdata", "cards", "progress_card."+string(lang)+".golden")
			if os.Getenv("UPDATE_GOLDEN") == "1" {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, append(pretty, '\n'), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(pretty)+"\n" != string(want) {
				t.Errorf("%s differs (UPDATE_GOLDEN=1 rewrites it):\n%s", path, pretty)
			}
		})
	}
}

// everySection is the card of a run that left something in each section, drawn in lang while the run is still on (its
// status line says how many tasks it reads, never a time): a decision on the login task and one of its lines with no
// answer, the docs done, CI stuck, and a task the triage opened and a line it was unsure of, both to sort.
func everySection(t *testing.T, lang i18n.Lang) wire.View {
	t.Helper()
	w := newWorld(t)
	w.base.SetHello(assistantwire.Hello{Locale: string(lang)})
	lines := w.task("todo_login", "Fix the login redirect", []string{"agent-1"}, "fix the redirect", "and add a test for the redirect")
	w.task("todo_docs", "Write the API docs", nil)
	w.task("todo_ci", "Make CI green again", nil)
	opened := w.task("todo_notes", "Write the release notes for 2.3", nil, "write the release notes for 2.3")
	w.st.Link(opened[0], "todo_notes", true, time.Now())
	unsure := w.st.Put(db.OwnerUtteranceRow{At: time.Now().UTC(), Channel: db.UtteranceChannelPersona, MachineID: "mac-hub", SessionID: "main-1",
		ItemID: "u1", Text: "the logout too?", Source: db.UtteranceSourceOwnerApp})
	w.st.SetTriage(unsure, "unsure")
	at := time.Now().UTC()
	for task, p := range map[string]db.TaskProgressRow{
		"todo_docs": {Summary: "Done; waits for you to read docs/api/export.md.", State: db.ProgressDoneForReview, At: at},
		"todo_ci":   {Summary: "One flaky test left.", State: db.ProgressStuck, On: "quarantine TestExportRetry or rewrite it", At: at},
	} {
		if err := w.st.WriteProgress(t.Context(), db.ProgressWrite{TaskID: task, Progress: &p}); err != nil {
			t.Fatal(err)
		}
	}
	w.sessions("agent-1")
	w.transcript("agent-1",
		proto.Item{ID: "todo_login-0", Seq: 10, Role: "user", Kind: proto.KindText, Text: "fix the redirect"},
		proto.Item{ID: "a1", Seq: 11, Role: "assistant", Kind: proto.KindText, Text: "Fixed the redirect. Merge it now, or wait for review?"})
	w.readingModel(`{"lines":[],"task":{"digest":"fixed, asks to merge","suggested_state":"waiting_on_you"}}`)
	w.run(2 * time.Hour)
	if _, err := w.p.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	s := w.started()
	read, err := w.p.Read(t.Context(), call(s), modapi.OwnerWordsProgressRead{Task: "todo_login"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.p.Write(t.Context(), call(s), modapi.OwnerWordsProgressWrite{Task: "todo_login", Read: strings.Fields(strings.TrimPrefix(read, "Read token: "))[0],
		Responses: []modapi.OwnerWordsResponse{
			{Utterance: modapi.OwnerUtteranceID(itoa(lines[0])), Summary: "Fixed the redirect.", Kind: "answered"},
			{Utterance: modapi.OwnerUtteranceID(itoa(lines[1])), Summary: "No test added yet; the Agent did not take it up.", Kind: "no_answer"}},
		Progress:  &modapi.OwnerWordsTaskProgress{Summary: "Fixed; asks whether to merge.", State: "waiting_on_you", On: "merge or wait"},
		Decisions: []modapi.OwnerWordsDecision{{Question: "Merge the login fix (PR #1234) now?", Options: []string{"Merge now", "Wait for review"}}}}); err != nil {
		t.Fatal(err)
	}
	return w.card()
}
