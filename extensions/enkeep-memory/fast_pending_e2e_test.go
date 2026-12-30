package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
)

type rootFastRequirementModel struct{}

func (rootFastRequirementModel) Complete(_ context.Context, r model.Request) (model.Response, error) {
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
		Summary: []schema.Point{}, Facts: []schema.Item{}, Practices: []schema.Item{},
		Knowledge: []schema.Item{}, Mentions: []schema.Mention{}, Assertions: []schema.Assertion{},
	}
	if len(ev) > 0 {
		out.Observations = []schema.Observation{{
			Facet: "interaction", Type: "rule",
			Text:      "Close the reply after delivering the result.",
			Situation: "When the answer is complete.", Choice: "Stop without a follow-up hook.",
			Domain: "work", Confidence: "high",
			Impact:   schema.ObsImpact{Moment: "every_turn", Action: "end after the result"},
			Evidence: ev,
		}}
	}
	b, err := json.Marshal(out)
	if err != nil {
		return model.Response{}, err
	}
	return model.Response{Text: string(b)}, nil
}

func TestFastRequirementReachesCorrectionListFromRealTool(t *testing.T) {
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("testdata/sample")); err != nil {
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
	if err := os.WriteFile(filepath.Join(conv, "messages", "2026-11-09.md"), []byte(
		"# 2026-11-09\n\n- 09:00 我: The report should end after the result.\n- 09:01 Assistant: Understood.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	a, _ := newDispositionApp(t, nil)
	fx, err := kbsrc.LoadFixture(dir)
	if err != nil {
		t.Fatal(err)
	}
	c := a.c
	c.Src = fx
	c.Model = rootFastRequirementModel{}
	c.Loc = time.UTC
	c.Now = func() time.Time { return time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC) }
	c.Cfg.Language = "en"
	c.Cfg.BackfillDays = 0
	c.Cfg.AdmitAllBelowTokens = 100000

	n, err := c.RunFast(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("RunFast n=%d err=%v", n, err)
	}
	raw, _ := json.Marshal(correctionListArgs{State: "pending", Limit: 50})
	text, err := a.callTool(context.Background(), "enkeep_correction_list", raw)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Total int `json:"total"`
		Items []struct {
			CorrectionID     string         `json:"correction_id"`
			Day              string         `json:"day"`
			Suggestion       map[string]any `json:"suggestion"`
			SuggestionReason string         `json:"suggestion_reason"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("decode list: %v\n%s", err, text)
	}
	if out.Total == 0 || len(out.Items) == 0 || out.Items[0].CorrectionID == "" || out.Items[0].Day != "2026-11-09" {
		t.Fatalf("pending list did not include fast requirement: %s", text)
	}
	if out.Items[0].Suggestion != nil || out.Items[0].SuggestionReason == "" {
		t.Fatalf("suggestion before daily map must be empty with a reason: %s", text)
	}

	correctionID := out.Items[0].CorrectionID
	for i := 0; i < 2; i++ {
		if _, err := a.runLedgerMap(context.Background(), "2026-11-09", true, true); err != nil {
			t.Fatalf("daily ledger map %d: %v", i+1, err)
		}
	}
	var mappedRuleID string
	for id, r := range a.ledgerSnapshot().Rules {
		if r.Status == ledger.StatusHard || r.ConfirmedBy == ledger.ConfirmedBySupervisor {
			t.Fatalf("daily mapping promoted pending correction without supervisor: %s status=%s by=%s", id, r.Status, r.ConfirmedBy)
		}
		if mappedRuleID == "" {
			mappedRuleID = id
		}
	}
	text, err = a.callTool(context.Background(), "enkeep_correction_list", raw)
	if err != nil {
		t.Fatal(err)
	}
	var mapped struct {
		Items []struct {
			CorrectionID     string         `json:"correction_id"`
			Suggestion       map[string]any `json:"suggestion"`
			SuggestionReason string         `json:"suggestion_reason"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(text), &mapped); err != nil {
		t.Fatalf("decode mapped list: %v\n%s", err, text)
	}
	if len(mapped.Items) == 0 || mapped.Items[0].Suggestion == nil {
		t.Fatalf("daily map did not produce a destination suggestion: %s", text)
	}
	if action, _ := mapped.Items[0].Suggestion["action"].(string); action != "new" && action != "merge" {
		t.Fatalf("unexpected suggestion action: %s", text)
	}
	suggestedRuleID, _ := mapped.Items[0].Suggestion["rule_id"].(string)
	if suggestedRuleID == "" {
		t.Fatalf("suggestion has no candidate rule id: %s", text)
	}
	beforeSave, _ := json.Marshal(mapped.Items[0].Suggestion)
	a.c.St.Lock()
	if err := a.c.St.Save(); err != nil {
		a.c.St.Unlock()
		t.Fatalf("save mapped entry: %v", err)
	}
	a.c.St.Unlock()
	a.c.Publish()
	text, err = a.callTool(context.Background(), "enkeep_correction_list", raw)
	if err != nil {
		t.Fatal(err)
	}
	var saved struct {
		Items []struct {
			Suggestion map[string]any `json:"suggestion"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(text), &saved); err != nil || len(saved.Items) == 0 {
		t.Fatalf("decode saved list: %v\n%s", err, text)
	}
	afterSave, _ := json.Marshal(saved.Items[0].Suggestion)
	if string(beforeSave) != string(afterSave) {
		t.Fatalf("suggestion changed across save: before=%s after=%s", beforeSave, afterSave)
	}
	if mappedRuleID == "" {
		t.Fatal("daily map did not create or attach a ledger rule")
	}
	rev := a.ledgerSnapshot().Rules[suggestedRuleID].Revision
	if _, err := callDecide(a, dispositionDecision{
		Action: "harden", RuleID: suggestedRuleID, CorrectionIDs: []string{correctionID}, ExpectedRevision: &rev,
	}); err != nil {
		t.Fatalf("supervisor harden: %v", err)
	}
	r := a.ledgerSnapshot().Rules[suggestedRuleID]
	if r.Status != ledger.StatusHard || r.ConfirmedBy != ledger.ConfirmedBySupervisor {
		t.Fatalf("supervisor decision did not enter long-term ledger: %+v", r)
	}
	rev = a.ledgerSnapshot().Rules[suggestedRuleID].Revision
	if _, err := callDecide(a, dispositionDecision{
		Action: "catalog", RuleID: suggestedRuleID, CorrectionIDs: []string{correctionID},
		Text: "Catalog the confirmed synthetic requirement", ExpectedRevision: &rev,
	}); err != nil {
		t.Fatalf("supervisor catalog using the same suggestion rule_id: %v", err)
	}
	if r = a.ledgerSnapshot().Rules[suggestedRuleID]; r.Status != ledger.StatusActive || r.ConfirmedBy != ledger.ConfirmedBySupervisor {
		t.Fatalf("catalog decision did not confirm the candidate: %+v", r)
	}
}
