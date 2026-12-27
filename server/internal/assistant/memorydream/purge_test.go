package memorydream

import (
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestMemoryDreamPurgeRejectsPreparedOldGeneration(t *testing.T) {
	ctx := t.Context()
	store := &platformtest.MemStore{}
	journal := At(store)
	run, err := journal.Begin(ctx, assistantwire.MemoryDreamKindPreferences, time.Now(), "aabbccddeeffaabb")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := memorypurge.Accept(ctx, store, "forget-source", assistantwire.PurgeSelector{Source: "connector"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := journal.Prepare(ctx, run, Change{Before: "old body", After: "new stale body"}); !errors.Is(err, memorypurge.ErrRevoked) {
		t.Fatalf("prepared old Reflect generation: %v", err)
	}
	if active, err := journal.Active(ctx); err != nil || active == nil || active.Change != nil {
		t.Fatalf("stale intent payload persisted: %+v %v", active, err)
	}
}
