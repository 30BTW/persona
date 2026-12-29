package socketflow

import (
	"sync"

	"github.com/nwverse/persona/server/internal/proto"
)

// PhoneReplies is the waiting table for phone tool calls that answer over the
// client socket. The hub owns the lifecycle (begin before sending, finish on
// every exit); the table keeps only the bounded reply channel and never closes
// it. Deliver is non-blocking: a full buffer drops the result, matching the
// single-slot wait the callers use.
type PhoneReplies struct {
	mu      sync.Mutex
	waiting map[string]chan proto.ToolResult
}

// Begin registers id with a buffered reply channel and returns its read-only
// end plus a cleanup that removes exactly that registration.
func (p *PhoneReplies) Begin(id string) (answer <-chan proto.ToolResult, finish func()) {
	ch := make(chan proto.ToolResult, 1)
	p.mu.Lock()
	if p.waiting == nil {
		p.waiting = map[string]chan proto.ToolResult{}
	}
	p.waiting[id] = ch
	p.mu.Unlock()
	finish = func() {
		p.mu.Lock()
		delete(p.waiting, id)
		p.mu.Unlock()
	}
	return ch, finish
}

// Deliver hands result to the channel registered for id. Unknown ids and a
// full buffer are dropped; the table is not removed on delivery.
func (p *PhoneReplies) Deliver(id string, result proto.ToolResult) {
	p.mu.Lock()
	ch := p.waiting[id]
	p.mu.Unlock()
	if ch == nil {
		return
	}
	select {
	case ch <- result:
	default:
	}
}
