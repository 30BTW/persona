package curate

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

type fastRequirementModel struct {
	calls int
}

func (m *fastRequirementModel) Complete(_ context.Context, r model.Request) (model.Response, error) {
	m.calls++
	if r.Step != "daily" {
		return model.Response{Text: `{}`}, nil
	}
	var in schema.DailyInput
	if err := json.Unmarshal([]byte(r.User), &in); err != nil {
		return model.Response{}, err
	}
	var ev []schema.Evidence
	for _, l := range in.Lines {
		if l.Speaker == norm.Me || l.Who == "self" {
			ev = append(ev, schema.Evidence{N: l.N, Quote: l.Text})
			break
		}
	}
	out := schema.DailyOutput{
		Summary:    []schema.Point{},
		Facts:      []schema.Item{},
		Practices:  []schema.Item{},
		Knowledge:  []schema.Item{},
		Mentions:   []schema.Mention{},
		Assertions: []schema.Assertion{},
	}
	if len(ev) > 0 {
		out.Observations = []schema.Observation{{
			Facet:      "interaction",
			Type:       "rule",
			Text:       "Close the reply after delivering the result.",
			Situation:  "When the answer and delivery are complete.",
			Choice:     "Stop without an open-ended follow-up question.",
			Domain:     "work",
			Confidence: "high",
			Impact: schema.ObsImpact{
				Moment: "every_turn",
				Action: "end after the result",
			},
			Evidence: ev,
		}}
	}
	b, err := json.Marshal(out)
	if err != nil {
		return model.Response{}, err
	}
	return model.Response{Text: string(b)}, nil
}

func newFastOwnerCurator(t *testing.T, speaker, text string) (*Curator, *store.Store, *fastRequirementModel, string, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("../../testdata/sample")); err != nil {
		t.Fatal(err)
	}
	conv := filepath.Join(dir, "chats", "persona-1")
	if err := os.MkdirAll(filepath.Join(conv, "messages"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(conv, "meta.json"),
		[]byte(`{"source":"persona","kind":"assistant","name":"Assistant","id":"persona-1"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	dayFile := filepath.Join(conv, "messages", "2026-11-09.md")
	content := "# 2026-11-09\n\n- 09:00 " + speaker + ": " + text + "\n- 09:01 Assistant: Understood.\n"
	if err := os.WriteFile(dayFile, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	fx, err := kbsrc.LoadFixture(dir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m := &fastRequirementModel{}
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	cfg := Defaults()
	cfg.Language = "en"
	cfg.BackfillDays = 0
	cfg.FastMinutes = 10
	cfg.AdmitAllBelowTokens = 100000
	c := &Curator{Src: fx, Model: m, St: st, Cfg: cfg, Loc: time.UTC, Now: func() time.Time { return now }}
	return c, st, m, dir, dayFile
}

func reloadFastOwnerFixture(t *testing.T, c *Curator, dir string) {
	t.Helper()
	fx, err := kbsrc.LoadFixture(dir)
	if err != nil {
		t.Fatal(err)
	}
	c.Src = fx
}

func TestFastArmSkipsOldMessagesThenReadsNewOnes(t *testing.T) {
	c, st, m, dir, dayFile := newFastOwnerCurator(t, norm.Me, "The report should end after the result.")
	st.Lock()
	st.S.FastSeen = map[string]int{"chats/persona-1@2026-10-30": 99}
	st.Unlock()
	c.ArmFastNextRun()

	n, err := c.RunFast(context.Background())
	if err != nil || n != 0 || m.calls != 0 {
		t.Fatalf("armed old backlog: n=%d calls=%d err=%v", n, m.calls, err)
	}
	seen, _ := st.FastSeenOverlay()
	if got := seen["chats/persona-1@2026-11-09"]; got < 2 {
		t.Fatalf("arm cursor = %d, want current top", got)
	}

	f, err := os.OpenFile(dayFile, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("- 09:02 我: The next report should also stop there.\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	reloadFastOwnerFixture(t, c, dir)
	before := m.calls
	n, err = c.RunFast(context.Background())
	if err != nil || n != 1 || m.calls <= before {
		t.Fatalf("new statement after arm: n=%d calls=%d before=%d err=%v", n, m.calls, before, err)
	}
}

func TestFastCalmVerifiedRequirementEntersPendingWithoutCorrectionSignal(t *testing.T) {
	c, st, _, _, _ := newFastOwnerCurator(t, norm.Me, "The report should end after the result.")
	n, err := c.RunFast(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("RunFast n=%d err=%v", n, err)
	}
	var marked int
	for _, e := range st.S.Entries {
		if entry.FastHotDay(e) != "2026-11-09" || entry.KindOf(e) != entry.KindRules {
			continue
		}
		marked++
		if entry.HasDirectSelfCorrection(e) || entry.IsDurableEntry(e) {
			t.Fatalf("test requirement unexpectedly retained old correction/durable signal: type=%q flags=%v", e.Type, e.Flags)
		}
	}
	if marked == 0 {
		t.Fatal("calm verified requirement did not receive pending-disposition marker")
	}
}

func TestFastUnverifiedSpeakerNeverEntersPending(t *testing.T) {
	c, st, _, _, _ := newFastOwnerCurator(t, norm.UnverifiedSpeaker, "The report should end after the result.")
	if _, err := c.RunFast(context.Background()); err != nil {
		t.Fatalf("RunFast: %v", err)
	}
	for _, e := range st.S.Entries {
		if entry.FastHotDay(e) != "" {
			t.Fatalf("unverified entry %s received pending marker %q", e.ID, entry.FastHotDay(e))
		}
	}
}

func TestFastRestartReadsUnseenStatementWithoutEnableTransition(t *testing.T) {
	c, st, m, _, _ := newFastOwnerCurator(t, norm.Me, "The report should end after the result.")
	// A stale cursor from an earlier day is the only state a restarted process has.
	st.Lock()
	st.S.FastSeen = map[string]int{"chats/persona-1@2026-10-30": 99}
	st.Unlock()

	n, err := c.RunFast(context.Background())
	if err != nil || n != 1 || m.calls == 0 {
		t.Fatalf("restart skipped unseen statement: n=%d calls=%d err=%v", n, m.calls, err)
	}
}

func TestFastForwardedContentNeverEntersPending(t *testing.T) {
	c, st, m, _, _ := newFastOwnerCurator(t, norm.Me, "[转达原话] The report should end after the result.")
	n, err := c.RunFast(context.Background())
	if err != nil || n != 0 || m.calls != 0 {
		t.Fatalf("relayed line admitted: n=%d calls=%d err=%v", n, m.calls, err)
	}
	for _, e := range st.S.Entries {
		if entry.FastHotDay(e) != "" {
			t.Fatalf("relayed entry %s received pending marker", e.ID)
		}
	}

	reported := &entry.Entry{
		Facet: entry.Interaction, Type: "rule",
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/persona-1", Day: "2026-11-09",
			Who: entry.WhoSelf, Role: "user", Reported: true,
			Authority: entry.AuthReportedByOther, Quote: "Forwarded requirement",
		}},
	}
	if fastEntryIsVerifiedRequirement(&store.State{}, "chats/persona-1", "2026-11-09", reported) {
		t.Fatal("reported/forwarded evidence passed the verified-owner pending gate")
	}
}

func TestFastEntryRejectsUnverifiedEvidenceEvenForRuleShape(t *testing.T) {
	const day = "2026-11-09"
	e := &entry.Entry{
		Facet: entry.Interaction,
		Type:  "rule",
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/persona-1", Day: day,
			Who: "", Role: "", Quote: "Synthetic requirement without an owner proof",
		}},
	}
	if fastEntryIsVerifiedRequirement(&store.State{}, "chats/persona-1", day, e) {
		t.Fatal("unverified evidence entered pending disposition")
	}
}

func TestFastModelJudgedRequirementScope(t *testing.T) {
	cases := []struct {
		name string
		e    *entry.Entry
		want bool
	}{
		{"interaction", &entry.Entry{Facet: entry.Interaction, Type: "preference"}, true},
		{"workflow action impact", &entry.Entry{Facet: entry.Workflow, Type: "procedure", Impact: entry.Impact{Moment: "task_start", Action: "check the source"}}, true},
		{"workflow plain fact", &entry.Entry{Facet: entry.Workflow, Type: "procedure"}, false},
		{"profile fact", &entry.Entry{Facet: entry.Persona, Type: "preference", Impact: entry.Impact{Moment: "every_turn", Action: "address the user directly"}}, false},
		{"world fact", &entry.Entry{Facet: entry.World, Type: "decision"}, false},
	}
	for _, tc := range cases {
		if got := fastModelJudgedRequirement(tc.e); got != tc.want {
			t.Errorf("%s: got %t, want %t", tc.name, got, tc.want)
		}
	}
}

func TestFastAfterMidnightSkipsDayWithoutFastActivity(t *testing.T) {
	c, _, m, _, _ := newFastOwnerCurator(t, norm.Me, "The report should end after the result.")
	c.Now = func() time.Time { return time.Date(2026, 11, 10, 0, 5, 0, 0, time.UTC) }
	n, err := c.RunFast(context.Background())
	if err != nil || n != 0 || m.calls != 0 {
		t.Fatalf("daily-only yesterday was reread by fast lane: n=%d calls=%d err=%v", n, m.calls, err)
	}
}

func TestFastAfterMidnightFinishesPreviousDayBeforeToday(t *testing.T) {
	c, st, m, _, _ := newFastOwnerCurator(t, norm.Me, "The report should end after the result.")
	st.Lock()
	if st.S.FastSeen == nil {
		st.S.FastSeen = map[string]int{}
	}
	st.S.FastSeen[fastActivePrefix+"2026-11-09"] = 1
	st.Unlock()
	c.Now = func() time.Time { return time.Date(2026, 11, 10, 0, 5, 0, 0, time.UTC) }

	n, err := c.RunFast(context.Background())
	if err != nil || n != 1 || m.calls == 0 {
		t.Fatalf("previous day was not drained: n=%d calls=%d err=%v", n, m.calls, err)
	}
	seen, _ := st.FastSeenOverlay()
	if got := seen["chats/persona-1@2026-11-09"]; got < 1 {
		t.Fatalf("previous-day cursor not advanced: %v", seen)
	}
	if got := c.FastPendingUnits(); got != 0 {
		t.Fatalf("previous-day pending = %d, want 0", got)
	}
	before := m.calls
	n, err = c.RunFast(context.Background())
	if err != nil || n != 0 || m.calls != before {
		t.Fatalf("completed previous day was read again: n=%d calls=%d before=%d err=%v", n, m.calls, before, err)
	}
}
