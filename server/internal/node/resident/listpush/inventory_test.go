package listpush

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestInventoryRecordRejectsStaleGenerationBeforeWrite(t *testing.T) {
	var gen atomic.Uint64
	gen.Store(2)
	rows := []proto.Session{{SessionID: "s1", Rev: 1}}
	inv := &Inventory{}

	revs, changed, accepted := inv.Record(rows, false, time.Now(), true, &gen, 1)
	if accepted {
		t.Fatal("stale generation was accepted")
	}
	if revs != nil || changed {
		t.Fatalf("stale generation wrote result: revs=%v changed=%v", revs, changed)
	}
	if got := inv.Key(); got != "" {
		t.Fatalf("key written for stale generation: %q", got)
	}
	if probe, at := inv.Probe(); len(probe) != 0 || !at.IsZero() {
		t.Fatalf("probe written for stale generation: %d rows at %v", len(probe), at)
	}

	revs, changed, accepted = inv.Record(rows, false, time.Now(), true, &gen, 2)
	if !accepted || !changed {
		t.Fatalf("current generation rejected: accepted=%v changed=%v", accepted, changed)
	}
	if len(revs) != 1 || inv.Key() == "" {
		t.Fatalf("current generation did not record inventory: revs=%v key=%q", revs, inv.Key())
	}
}

func TestInventoryGenerationBumpSerializesWithRecord(t *testing.T) {
	var gen atomic.Uint64
	inv := &Inventory{}
	rows := []proto.Session{{SessionID: "s1"}}

	_, _, accepted := inv.Record(rows, false, time.Now(), true, &gen, 0)
	if !accepted {
		t.Fatal("initial record rejected")
	}
	if got := inv.BumpGeneration(&gen); got != 1 {
		t.Fatalf("generation = %d, want 1", got)
	}
	_, _, accepted = inv.Record(rows, false, time.Now(), true, &gen, 0)
	if accepted {
		t.Fatal("old generation wrote after bump")
	}
}
