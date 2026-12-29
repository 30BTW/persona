package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
)

// TestPutItemsConcurrentWithCollectAndForget runs the three item-writing paths at once under `go test -race`:
// the connector.items.put push (Component.PutItems, itemWrites only), the items.list pull
// (Component.CollectItems, sourceWrites → itemWrites at ingestion) and Forget (sourceWrites → postWrites →
// itemWrites). The durable purge fence introduced by #39756 makes a write racing an explicit forget fail with
// memorypurge.ErrRevoked: the test proves every such rejection is grounded in an open purge or an advanced policy
// epoch, writes nothing for the rejected batch, and that a fresh epoch writes again. It also asserts no data race
// or deadlock (the bounded storm joins), that a pushed item's source is server-bound to the component's connector
// even when the wire item carries another source, and that a final Forget after all writers joined drains every
// example-owned item so none is resurrected.
func TestPutItemsConcurrentWithCollectAndForget(t *testing.T) {
	f := newFakeHub()
	f.answerApp(assistantwire.AppConnectors, assistantwire.ConnectorsArchives, func(json.RawMessage) (any, error) {
		return assistantwire.Archives{Items: []string{"example"}}, nil
	})
	pullBatch := []kbwire.Item{
		{Kind: kb.KindEvent, ID: "pull-shared-1", Title: "Pulled shared event", At: time.Now().UTC()},
		{Kind: kb.KindMeeting, ID: "pull-meeting-1", Title: "Pulled meeting", At: time.Now().UTC()},
		{Kind: kb.KindDoc, ID: "pull-doc-1", Title: "Pulled document", At: time.Now().UTC(), Signals: []string{kbwire.SignalAuthored}},
	}
	f.answerApp(assistantwire.AppConnectors, assistantwire.ConnectorsItems, func(json.RawMessage) (any, error) {
		return assistantwire.KBItems{Items: pullBatch}, nil
	})

	st := newKBStore()
	s := kbServiceOn(t, f, st, t.TempDir(), nil)
	e := kbEng(t, s)
	e.Model = nil
	e.ModelFor = nil

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	loadEpoch := func() assistantwire.PolicyEpoch {
		t.Helper()
		l, err := memorypurge.Load(ctx, st)
		if err != nil {
			t.Fatalf("load purge ledger: %v", err)
		}
		return l.Epoch
	}
	assertItemAbsent := func(id string) {
		t.Helper()
		if it, ok := e.Store.Item(kb.KindEvent, id); ok {
			t.Fatalf("rejected batch wrote item %s: %+v", id, it)
		}
	}
	putWithEpoch := func(epoch assistantwire.PolicyEpoch, items []kbwire.Item) error {
		t.Helper()
		_, err := s.PutItems(ctx, assistantwire.KBItemsPutParams{
			Connector:   "example",
			PolicyEpoch: &epoch,
			Items:       items,
		})
		return err
	}

	// Deterministic fence: an explicit purge of source "example" opens the access fence and advances the policy
	// epoch in one durable update. Even the current epoch is rejected while the purge is open, with zero writes.
	beforeEpoch := loadEpoch()
	intent, err := memorypurge.Accept(ctx, st, "example-purge", assistantwire.PurgeSelector{Source: "example"}, nil)
	if err != nil {
		t.Fatalf("Accept purge: %v", err)
	}
	if intent.Tombstone.Epoch <= beforeEpoch {
		t.Fatalf("Accept epoch = %d, want > %d", intent.Tombstone.Epoch, beforeEpoch)
	}
	openEpoch := intent.Tombstone.Epoch
	blockedItems := []kbwire.Item{{Kind: kb.KindEvent, ID: "det-blocked-current-epoch", Title: "Blocked", At: time.Now().UTC()}}
	if err := putWithEpoch(openEpoch, blockedItems); !errors.Is(err, memorypurge.ErrRevoked) {
		t.Fatalf("write during open purge: err=%v, want ErrRevoked", err)
	}
	assertItemAbsent("det-blocked-current-epoch")

	// Complete the purge through the same purge identity the manager would use.
	if _, _, err := s.Request(ctx, assistantwire.MethodKBForget, mustJSON(t, assistantwire.KBForget{
		Source: "example", PurgeID: intent.Tombstone.ID,
	})); err != nil {
		t.Fatalf("complete purge: %v", err)
	}
	if l, err := memorypurge.Load(ctx, st); err != nil || !l.Intents[intent.Tombstone.ID].ArchiveDone {
		t.Fatalf("purge intent not archive-done: %+v err=%v", l, err)
	}

	// The pre-purge epoch is stale even though the source is no longer blocked: the old generation must never write.
	staleItems := []kbwire.Item{{Kind: kb.KindEvent, ID: "det-stale-epoch", Title: "Stale", At: time.Now().UTC()}}
	if err := putWithEpoch(beforeEpoch, staleItems); !errors.Is(err, memorypurge.ErrRevoked) {
		t.Fatalf("write with pre-purge epoch: err=%v, want ErrRevoked", err)
	}
	assertItemAbsent("det-stale-epoch")

	// The new generation writes; a forged wire source is still replaced by the bound connector.
	newEpoch := loadEpoch()
	okItems := []kbwire.Item{{
		Kind: kb.KindEvent, ID: "det-new-epoch", Title: "New epoch", Source: "forged-source", At: time.Now().UTC(),
	}}
	if err := putWithEpoch(newEpoch, okItems); err != nil {
		t.Fatalf("write with new epoch: %v", err)
	}
	bound, ok := e.Store.Item(kb.KindEvent, "det-new-epoch")
	if !ok {
		t.Fatal("det-new-epoch item not stored")
	}
	if bound.Source != "example" {
		t.Fatalf("pushed item source = %q, want bound connector %q", bound.Source, "example")
	}

	var wg sync.WaitGroup
	var rounds atomic.Int64
	reportErr := func(format string, args ...any) {
		t.Helper()
		t.Errorf(format, args...)
	}

	// Pushers: distinct id shards through the real PutItems → IngestItems path. Each round carries the policy
	// epoch observed immediately before the call; a revocation is accepted only when the ledger proves an open
	// purge or an epoch advance, and the whole rejected batch must be absent.
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for r := 0; r < 10; r++ {
				if ctx.Err() != nil {
					return
				}
				items := make([]kbwire.Item, 8)
				ids := make([]string, 8)
				for i := range items {
					id := fmt.Sprintf("push-%d-%d-%d", g, r, i)
					ids[i] = id
					items[i] = kbwire.Item{Kind: kb.KindEvent, ID: id, Title: "Pushed " + id, At: time.Now().UTC()}
					if g == 0 && r == 0 && i == 0 {
						// A program-forged source must be replaced by the bound connector at the core.
						items[i].Source = "forged-source"
					}
				}
				l, loadErr := memorypurge.Load(ctx, st)
				if loadErr != nil {
					reportErr("load ledger shard %d round %d: %v", g, r, loadErr)
					return
				}
				observed := l.Epoch
				blockedBefore := memorypurge.SourceBlocked(l, "example", false)
				revBefore := memorypurge.Revision()
				_, err := s.PutItems(ctx, assistantwire.KBItemsPutParams{
					Connector:   "example",
					PolicyEpoch: &observed,
					Items:       items,
				})
				if err != nil {
					if !errors.Is(err, memorypurge.ErrRevoked) {
						reportErr("PutItems shard %d round %d: %v", g, r, err)
						return
					}
					after, loadErr := memorypurge.Load(ctx, st)
					if loadErr != nil {
						reportErr("reload ledger after revoke shard %d round %d: %v", g, r, loadErr)
						return
					}
					revAfter := memorypurge.Revision()
					// The purge can finish between the rejected call and this reload, so an unblocked ledger
					// afterward is not proof of a spurious rejection. The rejection is grounded when the source
					// was already blocked before the call, the epoch advanced, or the durable ledger revision moved
					// during the call (Accept/ArchiveDone bump it even when an idempotent retry keeps the epoch).
					advanced := after.Epoch != observed
					revMoved := revAfter != revBefore
					if !blockedBefore && !advanced && !revMoved {
						reportErr("PutItems shard %d round %d revoked without evidence (epoch %d→%d, revision %d→%d, blockedBefore=%v): %v",
							g, r, observed, after.Epoch, revBefore, revAfter, blockedBefore, err)
						return
					}
					for _, id := range ids {
						if it, exists := e.Store.Item(kb.KindEvent, id); exists {
							reportErr("revoked batch wrote %s despite fence: %+v", id, it)
							return
						}
					}
				}
				rounds.Add(1)
			}
		}(g)
	}

	// Pullers: repeated CollectItems rounds over the fake connector.
	for g := 0; g < 3; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for r := 0; r < 6; r++ {
				if ctx.Err() != nil {
					return
				}
				s.CollectItems(ctx, e, false)
			}
		}()
	}

	// Forgetters: repeated deletions racing the writes (the lock order must stay deadlock-free).
	for g := 0; g < 2; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for r := 0; r < 3; r++ {
				if ctx.Err() != nil {
					return
				}
				if _, err := s.Forget(ctx, "example"); err != nil && ctx.Err() == nil {
					reportErr("Forget round %d: %v", r, err)
					return
				}
			}
		}()
	}

	// A deadlock would leave wg.Wait past the test's own timeout; fail loudly instead of hanging the gate.
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(40 * time.Second):
		cancel()
		t.Fatal("concurrent PutItems/CollectItems/Forget deadlocked or did not finish in time")
	}

	if got := rounds.Load(); got != 60 {
		t.Fatalf("push rounds executed = %d, want 60 (each of 6 shards runs 10 rounds despite revocations)", got)
	}

	// After the writers joined, any purge opened by the storm is settled. A final generation read lets the
	// binding check write through the fence when the last Forget already completed.
	finalEpoch := loadEpoch()
	if err := putWithEpoch(finalEpoch, []kbwire.Item{{Kind: kb.KindEvent, ID: "binding-check", Title: "Binding check", Source: "forged-source", At: time.Now().UTC()}}); err != nil {
		t.Fatalf("binding PutItems: %v", err)
	}
	bound, ok = e.Store.Item(kb.KindEvent, "binding-check")
	if !ok {
		t.Fatal("binding-check item not stored")
	}
	if bound.Source != "example" {
		t.Fatalf("pushed item source = %q, want the bound connector %q", bound.Source, "example")
	}

	// Final drain: every writer has joined; Forget under the ordered locks removes all example-owned items and
	// nothing writes afterward, so no deleted item is resurrected.
	if _, err := s.Forget(context.Background(), "example"); err != nil {
		t.Fatalf("final Forget: %v", err)
	}
	for _, kind := range []string{kb.KindDoc, kb.KindMeeting, kb.KindEvent} {
		for _, it := range e.Store.Items(kind) {
			// Every item in this storm is ingested through Component.PutItems/CollectItems with the bound
			// connector "example", which sets Item.Source on the way into the core; itemSource is an unexported
			// kb helper and is not reachable from the knowledge package.
			if it.Source == "example" {
				t.Fatalf("item %s/%s survived the final Forget (source=%q)", kind, it.ID, it.Source)
			}
		}
	}
	if _, ok := e.Store.Item(kb.KindEvent, "binding-check"); ok {
		t.Fatal("the binding-check item was resurrected/left after the final Forget")
	}
}

func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
