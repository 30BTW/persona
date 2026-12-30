package federation

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"
)

// MeshHandler serves one authenticated mesh method on this hub. The owner of
// the method (for example web publishing) registers its handler by the wire
// method name; federation only enforces the peer-origin policy and dispatches.
type MeshHandler func(ctx context.Context, from string, params json.RawMessage) (any, error)

type meshHandlerEntry struct {
	handler MeshHandler
	timeout time.Duration
}

// meshHandlersMu guards meshHandlers. It is never held while calling a
// handler, and it is independent of the peer state mutex.
type meshHandlerRegistry struct {
	mu      sync.RWMutex
	entries map[string]meshHandlerEntry
}

// RegisterMeshHandler binds a mesh method to its owner's handler. timeout zero
// keeps the default relay timeout. Registration happens once at assembly.
func (p *peer) RegisterMeshHandler(method string, handler MeshHandler, timeout time.Duration) {
	p.meshHandlers.mu.Lock()
	defer p.meshHandlers.mu.Unlock()
	if p.meshHandlers.entries == nil {
		p.meshHandlers.entries = map[string]meshHandlerEntry{}
	}
	p.meshHandlers.entries[method] = meshHandlerEntry{handler: handler, timeout: timeout}
}

func (p *peer) meshHandler(method string) (meshHandlerEntry, bool) {
	p.meshHandlers.mu.RLock()
	defer p.meshHandlers.mu.RUnlock()
	e, ok := p.meshHandlers.entries[method]
	return e, ok
}

// dispatchMeshHandler runs a registered method after the origin checks in
// meshLocalCall have passed.
func (p *peer) dispatchMeshHandler(ctx context.Context, method, from string, params json.RawMessage) (any, error) {
	e, ok := p.meshHandler(method)
	if !ok {
		return nil, errors.New("unknown mesh call " + method)
	}
	return e.handler(ctx, from, params)
}

func (p *peer) meshMethodTimeout(method string, fallback time.Duration) time.Duration {
	if e, ok := p.meshHandler(method); ok && e.timeout > 0 {
		return e.timeout
	}
	return fallback
}
