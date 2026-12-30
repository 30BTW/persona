package memsrc

import (
	"reflect"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
)

func TestRuleExecutorAllowlistIntersectsOnce(t *testing.T) {
	ent := Entry{ID: "lr-synth", ruleExecutors: []string{"main", "leader"}}
	got, keep := applyRuleExecutorAllowlist(ent)
	if !keep || got.Who == nil || got.Who.Mode != settle.WireModeLimited ||
		!reflect.DeepEqual(got.Who.Executors, []string{"main", "leader"}) {
		t.Fatalf("no-backing who=%+v keep=%v", got.Who, keep)
	}

	ent.Who = &settle.WireWho{Mode: settle.WireModeLimited, Executors: []string{"main", "worker"}}
	got, keep = applyRuleExecutorAllowlist(ent)
	if !keep || !reflect.DeepEqual(got.Who.Executors, []string{"main"}) {
		t.Fatalf("intersection who=%+v keep=%v", got.Who, keep)
	}
	if !reflect.DeepEqual(ent.Who.Executors, []string{"main", "worker"}) {
		t.Fatal("helper mutated the source wire who")
	}

	ent.Who.Executors = []string{"worker"}
	if _, keep := applyRuleExecutorAllowlist(ent); keep {
		t.Fatal("disjoint actor sets were sent")
	}

	plain := Entry{ID: "lr-plain"}
	got, keep = applyRuleExecutorAllowlist(plain)
	if !keep || got.Who != nil {
		t.Fatalf("unrestricted rule changed: who=%+v keep=%v", got.Who, keep)
	}
}

func TestWirePoolFoldedWhoAlsoIntersectsRuleExecutors(t *testing.T) {
	ent := Entry{ID: "lr-synth", ruleExecutors: []string{"main", "leader"}}
	ws := &wirePoolState{
		standingIdx: map[string]uint32{ent.ID: 1},
		palette: []wirePoolAttached{{who: &settle.WireWho{
			Mode: settle.WireModeLimited, Executors: []string{"main", "worker"},
		}}},
	}
	got, keep := applyWirePoolStateAt(ent, ws, -1, true)
	if !keep || !reflect.DeepEqual(got.Who.Executors, []string{"main"}) {
		t.Fatalf("folded who=%+v keep=%v", got.Who, keep)
	}
}

func TestLedgerFingerprintIncludesExecutors(t *testing.T) {
	item := entry.ResidentLedgerItem{ID: "lr-synth", Text: "Synthetic rule"}
	before := ledgerFingerprint([]entry.ResidentLedgerItem{item})
	item.Executors = []string{"main", "leader"}
	after := ledgerFingerprint([]entry.ResidentLedgerItem{item})
	if before == after {
		t.Fatal("executor change did not alter ledger pool fingerprint")
	}
}

func TestWirePoolNilStillAppliesRuleExecutors(t *testing.T) {
	ent := Entry{ID: "lr-synth", ruleExecutors: []string{"leader"}}
	got, keep := applyWirePoolStateAt(ent, &wirePoolState{}, -1, true)
	if !keep || got.Who == nil || !reflect.DeepEqual(got.Who.Executors, []string{"leader"}) {
		t.Fatalf("none path who=%+v keep=%v", got.Who, keep)
	}
}

func TestWirePoolNilAddsWhoWithoutInventingDisjointFold(t *testing.T) {
	ent := Entry{ID: "lr-synth", ruleExecutors: []string{"main", "leader"}}
	got, keep := applyWirePoolStateAt(ent, nil, -1, true)
	if !keep || got.Who == nil || !reflect.DeepEqual(got.Who.Executors, []string{"main", "leader"}) {
		t.Fatalf("nil wire state who=%+v keep=%v", got.Who, keep)
	}
}
