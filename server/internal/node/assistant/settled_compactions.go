package assistant

import (
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// settledCompactionTTL is how long a compaction that left nothing to list is still listed as done.
const settledCompactionTTL = 30 * time.Minute

// SettledCompactions are the conversations whose only turn was cut when they were compacted, so neither a process nor a
// transcript is left to list them by. Without a row whoever waits for the compaction would not hear that it is done
// (#24951). The zero value has none. Its lock is a leaf.
type SettledCompactions struct {
	mu   sync.Mutex
	rows map[string]proto.Session
}

// Settled: conversation id's compaction ended at at, with nothing left.
func (c *SettledCompactions) Settled(id, cwd string, at time.Time) {
	if id == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.rows == nil {
		c.rows = map[string]proto.Session{}
	}
	c.rows[id] = proto.Session{SessionID: id, Agent: "claude", Status: proto.StatusIdle, Cwd: cwd, UpdatedAt: at}
}

// Rows are the idle rows to list now. A conversation that has a real one by then is listed by that.
func (c *SettledCompactions) Rows(now time.Time) []proto.Session {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []proto.Session
	for id, row := range c.rows {
		if now.Sub(row.UpdatedAt) > settledCompactionTTL {
			delete(c.rows, id)
			continue
		}
		out = append(out, row)
	}
	return out
}
