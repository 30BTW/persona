package ledger

import (
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"testing"
)

func TestSecondarySightingsCannotRecreateRetiredRule(t *testing.T) {
	s := &State{}
	primary := ObservationEvent{EntryID: "example-owner", Kind: KindRule, Text: "Use the small tray for seeds", Day: "2025-01-01", Source: entry.SrcAssistant,
		Role: "user", Who: entry.WhoSelf, Authority: entry.AuthDirectSelfStatement, Quote: "Use the small tray for seeds"}
	created := Record(s, primary, primary.Day)
	if created.RuleID == "" {
		t.Fatal("direct statement missing")
	}
	s.Rules[created.RuleID].Status = StatusRetired
	for _, event := range []ObservationEvent{
		{EntryID: "example-dispatch", Source: entry.SrcAgent, Authority: entry.AuthAutomatedDispatch},
		{EntryID: "example-summary", Source: entry.SrcMemory},
		{EntryID: "example-legacy", EvidenceRef: "memory/example"},
	} {
		event.Text = "Always select the smaller tray"
		event.Day = "2025-01-02"
		if res := Record(s, event, event.Day); res.RuleID != "" || len(s.Rules) != 1 || s.Rules[created.RuleID].Status != StatusRetired {
			t.Fatalf("secondary evidence recreated the rule: %+v", res)
		}
	}
}
