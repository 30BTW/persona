package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestCorrectionListSuggestionUsesOnlyDailyMapJudgment(t *testing.T) {
	const day = "2026-12-29"
	mk := func(id string, sug *entry.LedgerMapSuggestion) *entry.Entry {
		e := dispEntry(id, day)
		e.MapSuggestion = sug
		return e
	}
	entries := map[string]*entry.Entry{}
	for _, e := range []*entry.Entry{
		mk("entry-none", nil),
		mk("entry-merge", &entry.LedgerMapSuggestion{Action: "attach", RuleID: "rule-sug", Day: day}),
		mk("entry-new", &entry.LedgerMapSuggestion{Action: "new", Scope: "project:synthetic", Day: day}),
		mk("entry-skip", &entry.LedgerMapSuggestion{Action: "skip", Day: day}),
		mk("entry-stale", &entry.LedgerMapSuggestion{Action: "new", Day: "2026-12-28"}),
	} {
		entries[e.ID] = e
	}
	rule := dispRule("rule-sug", ledger.StatusActive)
	a, _ := newDispositionApp(t, entries, rule)
	raw, _ := json.Marshal(correctionListArgs{State: "pending", Limit: 50})
	text, err := a.callTool(context.Background(), "enkeep_correction_list", raw)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatal(err)
	}
	byID := map[string]map[string]any{}
	for _, item := range out.Items {
		byID[item["correction_id"].(string)] = item
	}
	if got := byID["entry-none"]["suggestion"]; got != nil {
		t.Fatalf("unmapped suggestion = %#v, want null", got)
	}
	if reason, _ := byID["entry-none"]["suggestion_reason"].(string); !strings.Contains(reason, "not processed") {
		t.Fatalf("unmapped reason = %q", reason)
	}
	merge, _ := byID["entry-merge"]["suggestion"].(map[string]any)
	if merge["action"] != "merge" || merge["rule_id"] != "rule-sug" {
		t.Fatalf("merge suggestion = %#v", merge)
	}
	newSug, _ := byID["entry-new"]["suggestion"].(map[string]any)
	if newSug["action"] != "new" || newSug["scope"] != "project:synthetic" {
		t.Fatalf("new suggestion = %#v", newSug)
	}
	if got := byID["entry-skip"]["suggestion"]; got != nil {
		t.Fatalf("skip must not become a discard suggestion: %#v", got)
	}
	if reason, _ := byID["entry-skip"]["suggestion_reason"].(string); !strings.Contains(reason, "not a judgment") {
		t.Fatalf("skip reason = %q", reason)
	}
	if got := byID["entry-stale"]["suggestion"]; got != nil {
		t.Fatalf("stale suggestion = %#v, want null", got)
	}
}

func TestCorrectionListSuggestionForReoccurrenceAlreadyAttachedToRule(t *testing.T) {
	const day = "2026-12-29"
	e := dispEntry("entry-attached", day)
	e.LedgerRef = "rule-existing"
	// mapCandidatesWithPolicy skips entries already present in a rule's evidence,
	// so a later occurrence has no fresh MapSuggestion of its own.
	e.MapSuggestion = nil
	r := dispRule("rule-existing", ledger.StatusActive)
	r.EvidenceIDs = []string{e.ID}
	a, _ := newDispositionApp(t, map[string]*entry.Entry{e.ID: e}, r)
	raw, _ := json.Marshal(correctionListArgs{State: "pending", Limit: 50})
	text, err := a.callTool(context.Background(), "enkeep_correction_list", raw)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Items) != 1 {
		t.Fatalf("items = %s", text)
	}
	sug, _ := out.Items[0]["suggestion"].(map[string]any)
	if sug["action"] != "merge" || sug["rule_id"] != "rule-existing" {
		t.Fatalf("reoccurrence suggestion = %#v, want merge into rule-existing (list: %s)", sug, text)
	}
}

func newUndrainedFastEntryApp(t *testing.T) (*app, *entry.Entry) {
	t.Helper()
	const day = "2026-12-29"
	e := dispEntry("entry-live-delta", day)
	e.Type = "rule"
	e.Grain = entry.Action
	e.Flags = nil
	e.Evidence = []entry.Evidence{{
		Source: entry.SrcAssistant, Ref: "chats/synthetic", Day: day,
		Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement,
		Quote: "End the reply after the result",
	}}
	e.ID = curate.EntryID(e.Facet, e.Grain, e.Text, e.Person)
	a, st := newDispositionApp(t, nil)
	if _, _, err := st.LiveDelta().Append(store.LiveDeltaEvent{
		Kind: store.LiveDeltaFastObserve, At: day + "T12:00:00Z", Day: day,
		RunID: "fast-lock-test", Entry: e, FastHot: true,
	}); err != nil {
		t.Fatal(err)
	}
	return a, e
}

func pendingListIDAndDay(t *testing.T, a *app) (string, string) {
	t.Helper()
	raw, _ := json.Marshal(correctionListArgs{State: "pending", Limit: 50})
	text, err := a.callTool(context.Background(), "enkeep_correction_list", raw)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Total int `json:"total"`
		Items []struct {
			CorrectionID string `json:"correction_id"`
			Day          string `json:"day"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatal(err)
	}
	if out.Total != 1 || len(out.Items) != 1 {
		t.Fatalf("pending list = %s", text)
	}
	return out.Items[0].CorrectionID, out.Items[0].Day
}

func TestCorrectionListShowsUndrainedFastEntryBeforeAndAfterDrain(t *testing.T) {
	const day = "2026-12-29"
	a, e := newUndrainedFastEntryApp(t)
	unlock, ok := a.c.TryLockPrimary()
	if !ok {
		t.Fatal("could not hold primary lock for test")
	}
	id, hotDay := pendingListIDAndDay(t, a)
	if id != e.ID || hotDay != day {
		unlock()
		t.Fatalf("pre-drain item = %s/%s, want %s/%s", id, hotDay, e.ID, day)
	}
	unlock()

	drained, err := a.c.TryDrainLiveDelta()
	if err != nil || !drained {
		t.Fatalf("TryDrainLiveDelta drained=%t err=%v", drained, err)
	}
	id, hotDay = pendingListIDAndDay(t, a)
	if id != e.ID || hotDay != day {
		t.Fatalf("post-drain item = %s/%s, want same %s/%s", id, hotDay, e.ID, day)
	}
}

func TestDecideOnUndrainedEntrySaysRetryLater(t *testing.T) {
	a, e := newUndrainedFastEntryApp(t)
	if _, err := callDecide(a, dispositionDecision{
		Action: "discard", CorrectionIDs: []string{e.ID}, Reason: "synthetic retry check",
	}); err == nil || !strings.Contains(err.Error(), "not persisted yet") {
		t.Fatalf("decide on undrained entry error = %v, want a retry-later message", err)
	}
}
