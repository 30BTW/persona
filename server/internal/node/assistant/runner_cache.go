package assistant

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
)

// RunnerCache is the node-side cache keepalive proxy for a hosted runner.
type RunnerCache struct{ r *Runner }

// Cache is the prompt cache the runner keeps warm; onTrip (nil for none) runs once if its circuit trips.
func (r *Runner) Cache(onTrip func()) *RunnerCache {
	r.onCacheTrip = onTrip
	return &RunnerCache{r: r}
}

// BaseURL returns the local cache base address.
func (p *RunnerCache) BaseURL() string { return p.r.ends.CacheBase }

func (p *RunnerCache) send(c runnerproto.CacheControl) {
	p.r.mu.Lock()
	client := p.r.client
	p.r.mu.Unlock()
	if client != nil {
		data, _ := json.Marshal(c)
		_ = client.Send(runnerproto.Request{Type: runnerproto.RequestCache, Data: data})
	}
}

// Input sends an input-cache notification.
func (p *RunnerCache) Input() { p.send(runnerproto.CacheControl{Action: "input"}) }

// Confirm sends a cache confirm for a message id.
func (p *RunnerCache) Confirm(id string) {
	p.send(runnerproto.CacheControl{Action: "confirm", Message: id})
}

// Forget sends a cache forget notification.
func (p *RunnerCache) Forget() { p.send(runnerproto.CacheControl{Action: "forget"}) }

// Close asks the runner to close its cache listener and waits for the reader.
func (p *RunnerCache) Close() {
	if p.r.client == nil || p.r.handedOff.Load() {
		return
	}
	p.r.BeginRetire()
	p.send(runnerproto.CacheControl{Action: "close"})
	select {
	case <-p.r.done:
	case <-time.After(10 * time.Second):
	}
}

// CloseListener asks the runner to stop its cache listener.
func (p *RunnerCache) CloseListener() {
	p.send(runnerproto.CacheControl{Action: "close-listener"})
}

// Discarded reports whether the runner discarded the cache base.
func (p *RunnerCache) Discarded() bool {
	p.r.mu.Lock()
	defer p.r.mu.Unlock()
	select {
	case <-p.r.done:
		return true
	default:
		return p.r.cacheDiscarded
	}
}

// Tripped reports whether the cache circuit tripped.
func (p *RunnerCache) Tripped() bool {
	p.r.mu.Lock()
	defer p.r.mu.Unlock()
	return p.r.cacheTripped
}

// Tick sends one keepalive tick and waits for its acknowledgement or timeout.
func (p *RunnerCache) Tick(ctx context.Context, now time.Time, policy *assistantwire.CacheKeepalive, idle bool) {
	r := p.r
	r.mu.Lock()
	client := r.client
	if client == nil {
		r.mu.Unlock()
		return
	}
	r.cacheSeq++
	token, ch := strconv.FormatUint(r.cacheSeq, 10), make(chan struct{})
	if r.cachePending == nil {
		r.cachePending = map[string]chan struct{}{}
	}
	r.cachePending[token] = ch
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.cachePending, token)
		r.mu.Unlock()
	}()
	data, _ := json.Marshal(runnerproto.CacheControl{Action: "tick", Now: now, Policy: policy, Idle: idle})
	if client.Send(runnerproto.Request{Type: runnerproto.RequestCache, Token: token, Data: data}) != nil {
		return
	}
	timer := time.NewTimer(2*time.Minute + 10*time.Second)
	defer timer.Stop()
	select {
	case <-ch:
	case <-r.done:
	case <-ctx.Done():
	case <-timer.C:
	}
}

func (r *Runner) cacheEvent(token string, discarded, tripped bool) {
	r.mu.Lock()
	ch := r.cachePending[token]
	delete(r.cachePending, token)
	r.cacheDiscarded = discarded
	var onTrip func()
	if tripped && !r.cacheTripped {
		r.cacheTripped = true
		onTrip = r.onCacheTrip
	}
	r.mu.Unlock()
	if ch != nil {
		close(ch)
	}
	if onTrip != nil {
		onTrip()
	}
}
