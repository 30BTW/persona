package source

import (
	"context"
	"errors"
	"time"
)

const ownerCacheBytes = 24 << 20

// scanCached shares in-flight reads but admits only bounded, completed scans to the result cache.
func (r *Reader) scanCached(ctx context.Context, key ownerScanKey, targets func() []ownerTarget) (*ownerScan, error) {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil, errors.New("owner_messages: reader stopped")
	}
	r.expireScans()
	sc := r.scans[key]
	r.mu.Unlock()
	if sc == nil {
		list := targets()
		r.mu.Lock()
		if r.closed {
			r.mu.Unlock()
			return nil, errors.New("owner_messages: reader stopped")
		}
		if sc = r.scans[key]; sc == nil {
			// Bound in-flight windows too; do not evict a scan that callers still share.
			if len(r.scans) >= ownerCacheMax && !r.dropOldest() {
				r.mu.Unlock()
				return nil, errStillReading
			}
			scanCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
			sc = &ownerScan{done: make(chan struct{}), cancel: cancel}
			r.scans[key] = sc
			r.reads.Add(1)
			go func() {
				defer r.reads.Done()
				defer cancel()
				r.scan(scanCtx, key, list, sc)
			}()
		}
		r.mu.Unlock()
	}
	select {
	case <-sc.done:
		return sc, nil
	case <-ctx.Done():
		return nil, errStillReading
	}
}

// finishScan publishes immutable results before waking waiters, then enforces all cache bounds under the same lock.
func (r *Reader) finishScan(key ownerScanKey, sc *ownerScan) {
	sc.bytes = ownerSize(sc.lines, ownerCacheBytes) + ownerSize(sc.evidence.proofs, ownerCacheBytes) +
		ownerSize(sc.disk, ownerCacheBytes) + ownerSize(sc.unread, ownerCacheBytes) + ownerSize(sc.incomplete, ownerCacheBytes)
	r.mu.Lock()
	defer r.mu.Unlock()
	sc.at = time.Now()
	sc.cancel = nil // A cached result must not retain the caller's context tree.
	close(sc.done)
	if r.closed || sc.limited || sc.bytes > ownerRetainBytes || sc.bytes > ownerCacheBytes {
		delete(r.scans, key)
	}
	r.expireScans()
	for r.cacheBytes() > ownerCacheBytes {
		if !r.dropOldest() {
			break
		}
	}
	r.armExpiry()
}

func (r *Reader) cacheBytes() int {
	n := 0
	for _, sc := range r.scans {
		if sc.finished() {
			n += sc.bytes
		}
	}
	return n
}

func (r *Reader) dropOldest() bool {
	var oldest ownerScanKey
	var at time.Time
	found := false
	for k, sc := range r.scans {
		if sc.finished() && (!found || sc.at.Before(at)) {
			oldest, at, found = k, sc.at, true
		}
	}
	if found {
		delete(r.scans, oldest)
	}
	return found
}

func (r *Reader) expireScans() {
	for k, sc := range r.scans {
		if sc.stale() {
			delete(r.scans, k)
		}
	}
}

// armExpiry owns one timer, set to the earliest completed scan's deadline. Idle readers have no timer or goroutine.
func (r *Reader) armExpiry() {
	if r.timer != nil {
		r.timer.Stop()
		r.timer = nil
	}
	if r.closed {
		return
	}
	var next time.Time
	for _, sc := range r.scans {
		if sc.finished() {
			at := sc.at.Add(ownerCacheTTL)
			if next.IsZero() || at.Before(next) {
				next = at
			}
		}
	}
	if !next.IsZero() {
		r.timer = time.AfterFunc(time.Until(next), func() {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.expireScans()
			r.armExpiry()
		})
	}
}

// Close releases cached scans and the expiry timer, cancels reads, and waits for their workers. It is safe to repeat.
func (r *Reader) Close() {
	r.mu.Lock()
	r.closed = true
	if r.timer != nil {
		r.timer.Stop()
		r.timer = nil
	}
	for _, sc := range r.scans {
		if sc.cancel != nil {
			sc.cancel()
		}
	}
	clear(r.scans)
	r.mu.Unlock()
	r.reads.Wait()
}
