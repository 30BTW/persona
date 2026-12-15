package node

import (
	"context"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/node/nodekit"
)

var codexNativeQueueCache = nodekit.NewCodexNativeQueueCache()

// codexNativeQueueQuery is indirected so tests can verify cache hits without spawning sqlite3.
var codexNativeQueueQuery = querySQLite

// Read the native persistent queue once per home per inventory pass, including desktop
// owners without a shared RPC endpoint. No queue editing capability is implied.
// Results are cached by database + WAL file stamp so unchanged queue_*.sqlite files do
// not spawn sqlite3 on every session list refresh.
func codexNativeQueue(home string) (map[string][]string, error) {
	return codexNativeQueueIn(home, nil)
}

func codexNativeQueueIn(home string, pass *codexListPass) (map[string][]string, error) {
	var db string
	if pass != nil {
		if names, err := pass.dirNames(home); err == nil {
			db = nodekit.PickLatestCodexQueueDB(home, names)
		}
	} else {
		paths, _ := filepath.Glob(filepath.Join(home, "queue_*.sqlite"))
		names := make([]string, len(paths))
		for i, p := range paths {
			names[i] = filepath.Base(p)
		}
		db = nodekit.PickLatestCodexQueueDB(home, names)
	}
	if db == "" {
		codexNativeQueueCache.Delete(home)
		return map[string][]string{}, nil
	}
	stamp := db + ";" + fileStamp(db) + fileStamp(db+"-wal") + codexSQLiteStamp()
	return codexNativeQueueCache.Read(home, stamp, codexAppDBRefresh, func(into any) error {
		return codexNativeQueueQuery(context.Background(), db, "SELECT thread_id, payload_json FROM queued_items ORDER BY thread_id, queue_order, created_at_ms, id", into)
	})
}
