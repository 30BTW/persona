package ledger

import (
	"reflect"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestResidentExportCarriesExecutorAllowlist(t *testing.T) {
	r := dispLedgerRule("rule-who", StatusHard)
	r.Origin = OriginUserAuthored
	r.ConfirmedBy = "user"
	r.HardReason = HardUserConfirmed
	r.Executors = []string{"leader", "main"}
	s := dispLedgerState(r)
	items := s.ExportResidentWithOptions(&store.State{Entries: map[string]*entry.Entry{}}, "2026-12-30", DefaultPolicy(), ExportOptions{UnifiedLine: true})
	for _, item := range items {
		if item.ID == r.ID {
			if !reflect.DeepEqual(item.Executors, r.Executors) {
				t.Fatalf("export executors=%v want %v", item.Executors, r.Executors)
			}
			return
		}
	}
	t.Fatal("rule missing from resident export")
}
