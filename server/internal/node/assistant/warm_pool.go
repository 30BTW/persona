package assistant

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
)

// WarmProxy is the reverse proxy in front of a conversation's gateway that keeps its prompt cache warm: the node's own,
// or the one in the conversation's runner.
type WarmProxy interface {
	BaseURL() string
	Input()
	Confirm(string)
	Forget()
	Close()
	CloseListener()
	Discarded() bool
	Tripped() bool
	Tick(context.Context, time.Time, *assistantwire.CacheKeepalive, bool)
}

// warmEntry is a conversation's proxy and what it was started for.
type warmEntry struct {
	proxy     WarmProxy
	launcher  string
	stamp     string // the launcher's fingerprint then
	execution modelswitch.Execution
	checking  bool
}

func (e *warmEntry) serves(launcher, stamp string, now modelswitch.Execution) bool {
	return launcher == e.launcher && stamp == e.stamp && modelswitch.SameCacheWarmExecution(now, e.execution)
}

// WarmPool holds the proxies of the conversations whose prompt cache is kept warm, by conversation, and the breaker
// that says which gateways get none for a while.
type WarmPool struct {
	mu      sync.Mutex
	entries map[string]*warmEntry
	breaker CacheWarmBreaker
}

// NewWarmPool is an empty pool.
func NewWarmPool() *WarmPool { return &WarmPool{entries: map[string]*warmEntry{}} }

// Breaker says which gateways get no proxy.
func (b *WarmPool) Breaker() *CacheWarmBreaker { return &b.breaker }

// Put has proxy keep id's cache warm from now on, in place of the one it had.
func (b *WarmPool) Put(id string, proxy WarmProxy, launcher string, e modelswitch.Execution, stamp string) {
	b.mu.Lock()
	old := b.entries[id]
	if b.breaker.Disabled() {
		proxy.Forget()
	}
	b.entries[id] = &warmEntry{proxy: proxy, launcher: launcher, execution: e, stamp: stamp}
	b.mu.Unlock()
	if old != nil {
		old.proxy.Close()
	}
}

// Close ends every proxy.
func (b *WarmPool) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for id, e := range b.entries {
		e.proxy.Close()
		delete(b.entries, id)
	}
	b.breaker.Clear()
}

// SetEnabled turns warming on or off for every conversation; off forgets what the proxies hold.
func (b *WarmPool) SetEnabled(enabled bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.breaker.SetEnabled(enabled) {
		for _, e := range b.entries {
			e.proxy.Forget()
		}
	}
}

// Proxy is id's proxy, nil for none.
func (b *WarmPool) Proxy(id string) WarmProxy {
	b.mu.Lock()
	defer b.mu.Unlock()
	if e := b.entries[id]; e != nil {
		return e.proxy
	}
	return nil
}

// Serving is id's proxy if it still works and was started for what the conversation runs on now, nil otherwise.
func (b *WarmPool) Serving(id, launcher, stamp string, now modelswitch.Execution) WarmProxy {
	b.mu.Lock()
	defer b.mu.Unlock()
	if e := b.entries[id]; e != nil && !e.proxy.Tripped() && e.serves(launcher, stamp, now) {
		return e.proxy
	}
	return nil
}

// Forget has id's proxy drop the request it would repeat.
func (b *WarmPool) Forget(id string) {
	if proxy := b.Proxy(id); proxy != nil {
		proxy.Forget()
	}
}

// Input tells id's proxy that a message goes in.
func (b *WarmPool) Input(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if e := b.entries[id]; e != nil && !b.breaker.Disabled() {
		e.proxy.Input()
	}
}

// Retire closes proxy and takes it from id, unless id has another by now.
func (b *WarmPool) Retire(id string, proxy WarmProxy) {
	b.mu.Lock()
	if e := b.entries[id]; e != nil && e.proxy == proxy {
		delete(b.entries, id)
	}
	b.mu.Unlock()
	proxy.Close()
}

// WarmCheck is one look at whether a conversation's cache is still to be kept warm. Done ends it.
type WarmCheck struct {
	pool *WarmPool
	id   string
	e    *warmEntry
}

// Checks starts a look at each conversation that is not being looked at.
func (b *WarmPool) Checks() (checks []WarmCheck) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.breaker.Prune(b.breaker.Now())
	for id, e := range b.entries {
		if e.checking {
			continue
		}
		e.checking = true
		checks = append(checks, WarmCheck{pool: b, id: id, e: e})
	}
	return checks
}

func (c WarmCheck) ID() string       { return c.id }
func (c WarmCheck) Launcher() string { return c.e.launcher }

// Serves: the proxy was started for what the manager says the conversation runs on now. A visitor's and the router's
// are never kept warm.
func (c WarmCheck) Serves(launcher, stamp string, now modelswitch.Execution) bool {
	return !now.Visitor && !now.IsRouter() && c.e.serves(launcher, stamp, now)
}

// Forget drops the request the proxy would repeat.
func (c WarmCheck) Forget() { c.e.proxy.Forget() }

// Tick repeats the last request if policy wants it by now and the conversation is idle.
func (c WarmCheck) Tick(ctx context.Context, now time.Time, policy *assistantwire.CacheKeepalive, idle bool) {
	c.e.proxy.Tick(ctx, now, policy, idle)
}

// Done ends the look and lets a proxy go that has nothing left to repeat.
func (c WarmCheck) Done() {
	c.pool.mu.Lock()
	defer c.pool.mu.Unlock()
	c.e.checking = false
	if c.pool.entries[c.id] == c.e && c.e.proxy.Discarded() {
		delete(c.pool.entries, c.id)
		c.e.proxy.Close()
	}
}
