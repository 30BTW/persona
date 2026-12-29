package backup

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestPostgresMergeMemoryPurgeTombstones(t *testing.T) {
	it := newPostgresIntegration(t)
	for _, target := range []Target{it.hub, it.manager} {
		it.exec(t, target, `CREATE TABLE settings (key text PRIMARY KEY,value jsonb NOT NULL,updated_at timestamptz DEFAULT now())`)
	}
	// The current installation completed a deletion after the staged
	// backup was taken. Its local and remote receipts are no longer proof
	// that a restored byte has been removed.
	id := assistantwire.PurgeID("newer-purge")
	target := assistantwire.PurgeTarget{Installation: "memory-provider", Dataset: "memory"}
	current := assistantwire.PurgeLedger{Epoch: 7, Installations: []assistantwire.PurgeTarget{target},
		Intents: map[assistantwire.PurgeID]assistantwire.PurgeIntent{id: {
			Tombstone:   assistantwire.PurgeTombstone{ID: id, Selector: assistantwire.PurgeSelector{Source: "connector"}, Epoch: 7},
			ArchiveDone: true, InboxDone: true, Phase: assistantwire.PurgeComplete,
			Receipts: []assistantwire.PurgeReceipt{{ID: id, Epoch: 7, Target: target, Verified: true}},
		}}}
	raw, err := json.Marshal(current)
	if err != nil {
		fatal(t, err)
	}
	it.exec(t, it.manager, `INSERT INTO settings(key,value) VALUES($1,$2)`, memorypurge.SettingKey, raw)
	if err := it.backend.MergeMemoryPurge(it.ctx, it.manager, it.hub.Database); err != nil {
		fatal(t, err)
	}
	conn, err := it.backend.connect(it.ctx, it.hub, it.hub.Database)
	if err != nil {
		fatal(t, err)
	}
	defer closeConn(it.ctx, conn)
	restored, err := readPurgeLedger(it.ctx, conn)
	if err != nil || restored.Epoch <= current.Epoch || !memorypurge.ArchiveBlocked(restored) ||
		!memorypurge.TargetBlocked(restored, target) || restored.Intents[id].Phase != assistantwire.PurgeFenced {
		fatalf(t, "restored ledger: %+v %v", restored, err)
	}
}
