package sidebar

import (
	"sync"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Publisher serializes reads through delivery so an older total cannot follow a newer one. Its zero value is ready.
type Publisher struct {
	mu   sync.Mutex
	last *assistantwire.Sidebar
}

// Publish sends the first total, then only changes; read must return the manager's current assistant view rows.
func (p *Publisher) Publish(manager string, read func() []proto.Session, send func(assistantwire.SidebarEvent)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	next := Count(read(), manager)
	if p.last != nil && *p.last == next {
		return
	}
	send(assistantwire.SidebarEvent{Type: assistantwire.SettingsChangedEventType, Manager: assistantwire.ManagerID(manager), Sidebar: next})
	p.last = &next
}

// Reset republishes the total when a manager connection is restored.
func (p *Publisher) Reset() {
	p.mu.Lock()
	p.last = nil
	p.mu.Unlock()
}
