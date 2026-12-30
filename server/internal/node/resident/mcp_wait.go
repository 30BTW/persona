package resident

import (
	"encoding/json"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// interimWriteTimeout bounds the optional progress line write.
const interimWriteTimeout = 100 * time.Millisecond

// MCPWait is one explicitly opted-in local socket call. Its mutex orders interim updates with the final
// response: once Finish starts, no update can follow that response.
type MCPWait struct {
	mu            sync.Mutex
	conn          net.Conn
	done          bool
	interimFailed bool
}

func (w *MCPWait) writeLocked(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = w.conn.Write(append(b, '\n'))
	return err
}

// Update sends the optional interim progress line. Updates are serial on the hub read loop, so only
// Finish can hold the lock here; a blocked final write drops the interim line rather than waiting.
func (w *MCPWait) Update(kind proto.MCPWaitKind) {
	if !w.mu.TryLock() {
		return
	}
	defer w.mu.Unlock()
	if w.done || w.interimFailed {
		return
	}
	if err := w.conn.SetWriteDeadline(time.Now().Add(interimWriteTimeout)); err != nil {
		w.interimFailed = true
		return
	}
	// The local response is deliberately smaller than the relayed event: one enum, no correlator or other content.
	err := w.writeLocked(struct {
		WaitKind proto.MCPWaitKind `json:"wait_kind"`
	}{WaitKind: proto.NormalizeMCPWaitKind(kind)})
	if clearErr := w.conn.SetWriteDeadline(time.Time{}); err == nil {
		err = clearErr
	}
	w.interimFailed = err != nil
}

// Finish writes the final response once.
func (w *MCPWait) Finish(response any) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.done {
		return
	}
	w.done = true
	w.writeLocked(response)
}

// MCPWaits owns the local MCP calls that asked for progress updates, keyed by opaque per-call id.
// Its zero value is ready to use and has the same per-Node lifetime the node root held before.
type MCPWaits struct {
	on    atomic.Bool
	mu    sync.Mutex
	waits map[string]*MCPWait
}

// Enable says whether the hub relays progress updates: without it Begin registers nothing and a call gets one response.
func (r *MCPWaits) Enable(on bool) { r.on.Store(on) }

// Begin registers a wait when the manager has enabled MCP wait events.
func (r *MCPWaits) Begin(conn net.Conn) (string, *MCPWait) {
	if !r.on.Load() {
		return "", nil
	}
	w := &MCPWait{conn: conn}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.waits == nil {
		r.waits = map[string]*MCPWait{}
	}
	id := nodeclient.NewAttempt()
	for r.waits[id] != nil {
		id = nodeclient.NewAttempt()
	}
	r.waits[id] = w
	return id, w
}

// Finish removes the registration and writes the final response.
func (r *MCPWaits) Finish(id string, pending *MCPWait, response any) {
	r.mu.Lock()
	if r.waits[id] == pending {
		delete(r.waits, id)
	}
	r.mu.Unlock()
	pending.Finish(response)
}

// HandleEvent delivers the manager's enum-only event to the matching pending local call. Unknown calls are
// already finished; unknown values become unknown rather than being reflected onto the local socket.
func (r *MCPWaits) HandleEvent(event string, params json.RawMessage) bool {
	if event != proto.EventMCPWait {
		return false
	}
	var update proto.MCPWaitEvent
	if json.Unmarshal(params, &update) != nil || !proto.ValidMCPWaitCallID(update.CallID) {
		return true
	}
	r.mu.Lock()
	pending := r.waits[update.CallID]
	r.mu.Unlock()
	if pending != nil {
		pending.Update(update.Kind)
	}
	return true
}
