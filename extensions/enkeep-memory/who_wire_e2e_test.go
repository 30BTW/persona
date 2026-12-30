package main

import (
	"reflect"
	"slices"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestWhoToolExecutorsReachWireHubPage(t *testing.T) {
	memsrc.ClearPagePoolCache()
	t.Cleanup(memsrc.ClearPagePoolCache)
	r := dispRule("rule-who-wire", ledger.StatusHard)
	r.Origin = ledger.OriginUserAuthored
	r.ConfirmedBy = "user"
	r.HardReason = ledger.HardUserConfirmed
	a, st := newDispositionApp(t, map[string]*entry.Entry{}, r)
	if _, err := callDecide(a, dispositionDecision{
		Action: "who", RuleID: r.ID, Executors: []string{"main", "leader"}, ExpectedRevision: dispRev(0),
	}); err != nil {
		t.Fatal(err)
	}
	ls := a.ledgerSnapshot()
	items := ls.ExportResidentWithOptions(st.S, "2026-12-30", ledger.DefaultPolicy(), ledger.ExportOptions{UnifiedLine: true})
	res, _, err := memsrc.HubPageWith(st.S, nil, []memsrc.Extra{{LedgerItems: items}}, memsrc.Params{
		Contribution: memorySourceID, Limit: 100, ResidentBytes: memsrc.ResidentBytes,
		AsOfDay: "2026-12-30", WireApplicability: true, WireHubReincluded: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, ent := range res.Entries {
		if ent.ID != r.ID {
			continue
		}
		if ent.Who == nil || ent.Who.Mode != "limited" {
			t.Fatalf("wire Who=%+v, want limited main/leader", ent.Who)
		}
		slices.Sort(ent.Who.Executors)
		if !reflect.DeepEqual(ent.Who.Executors, []string{"leader", "main"}) {
			t.Fatalf("wire Who=%+v, want limited main/leader", ent.Who)
		}
		return
	}
	t.Fatalf("rule %s missing from wire HubPageWith entries", r.ID)
}

func TestWhoToolExecutorsFollowRealServedPageAndUndo(t *testing.T) {
	t.Setenv(curate.WireApplicabilityEnv, "")
	r := dispRule("rule-who-served", ledger.StatusHard)
	r.Origin = ledger.OriginUserAuthored
	r.ConfirmedBy = "user"
	r.HardReason = ledger.HardUserConfirmed
	a, _ := newDispositionApp(t, nil, r)
	a.setHubCapabilities([]string{wire.HubCapabilityMemoryApplicability})
	if err := a.UpdateConfig([]byte(`{"wire_applicability":true}`)); err != nil {
		t.Fatal(err)
	}
	if active, _ := a.wireApplicabilityFlags(); !active {
		t.Fatal("real wire applicability switch did not become active")
	}
	readWho := func() (bool, []string) {
		t.Helper()
		a.warmMemoryPoolForSnapshot(a.c.St.S)
		res := readServedPage(t, a, memsrc.Params{Limit: 100, AsOfDay: "2026-12-30"})
		for _, ent := range res.Entries {
			if ent.ID != r.ID {
				continue
			}
			if ent.Who == nil {
				return false, nil
			}
			if ent.Who.Mode != "limited" {
				t.Fatalf("served Who mode=%q", ent.Who.Mode)
			}
			executors := append([]string(nil), ent.Who.Executors...)
			slices.Sort(executors)
			return true, executors
		}
		t.Fatalf("rule %s missing from real served page", r.ID)
		return false, nil
	}
	assertWho := func(want []string) {
		t.Helper()
		present, got := readWho()
		if want == nil {
			if present {
				t.Fatalf("served who remained after undo: %v", got)
			}
			return
		}
		if !present || !reflect.DeepEqual(got, want) {
			t.Fatalf("served who present=%v executors=%v, want %v", present, got, want)
		}
	}

	first, err := callDecide(a, dispositionDecision{
		Action: "who", RuleID: r.ID, Executors: []string{"worker"}, ExpectedRevision: dispRev(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	assertWho([]string{"worker"})

	second, err := callDecide(a, dispositionDecision{
		Action: "who", RuleID: r.ID, Executors: []string{"leader"},
		ExpectedRevision: dispRev(a.ledgerSnapshot().Rules[r.ID].Revision),
	})
	if err != nil {
		t.Fatal(err)
	}
	assertWho([]string{"leader"})

	if err := callUndo(a, second["op_id"].(string)); err != nil {
		t.Fatal(err)
	}
	assertWho([]string{"worker"})
	if err := callUndo(a, first["op_id"].(string)); err != nil {
		t.Fatal(err)
	}
	assertWho(nil)
}
