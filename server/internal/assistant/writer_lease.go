package assistant

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

const (
	defaultWriterLeaseTTL            = 15 * time.Second
	defaultWriterLeaseRetry          = 250 * time.Millisecond
	writerLeaseWriteReclaimTimeout   = 250 * time.Millisecond
	defaultWriterLeaseReleaseTimeout = 3 * time.Second
	defaultShutdownDrainTimeout      = 5 * time.Second
)

// managerWriterLeaseStore is the subset of *db.DB used to coordinate a single active manager writer epoch.
type managerWriterLeaseStore interface {
	AcquireManagerWriterLease(ctx context.Context, holder string, ttl time.Duration) (*db.ManagerWriterLease, error)
	TakeoverManagerWriterLease(ctx context.Context, holder string, ttl time.Duration) (*db.ManagerWriterLease, error)
	RenewManagerWriterLease(ctx context.Context, lease *db.ManagerWriterLease, ttl time.Duration) error
	ReclaimManagerWriterLease(ctx context.Context, lease *db.ManagerWriterLease, ttl time.Duration) error
	ReleaseManagerWriterLease(ctx context.Context, lease *db.ManagerWriterLease) error
	SetWriterLease(lease *db.ManagerWriterLease)
	WriterLease() *db.ManagerWriterLease
}

// settingRevisionCAS is the row-revision compare-and-set interface exposed by *db.DB and repositorystore.Store.
type settingRevisionCAS interface {
	SettingWithRevision(ctx context.Context, key string, out any) (int64, bool, error)
	CompareSettingRevision(ctx context.Context, key string, expectedRev int64, value any) (int64, bool, error)
}

// settingBatchRevisionCAS extends settingRevisionCAS with atomic multi-key revision-checked writes.
type settingBatchRevisionCAS interface {
	settingRevisionCAS
	CompareSettingsRevisions(ctx context.Context, expected map[string]int64, values map[string]any) (map[string]int64, bool, error)
}

func writerLeaseHolderID(managerID string) string {
	if managerID == "" {
		managerID = "assistant"
	}
	return fmt.Sprintf("%s-%s", managerID, randomHex(8))
}

// acquireManagerWriterLease waits until no other live manager holds the writer lease, acquires a strictly
// increasing epoch, and binds it on store so subsequent writes are atomically fenced.
func acquireManagerWriterLease(ctx context.Context, store managerWriterLeaseStore, holder string, ttl, retry time.Duration, logf func(string, ...any)) (*db.ManagerWriterLease, error) {
	if ttl <= 0 {
		ttl = defaultWriterLeaseTTL
	}
	if retry <= 0 {
		retry = defaultWriterLeaseRetry
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	loggedWait := false
	var ticker *time.Ticker
	defer func() {
		if ticker != nil {
			ticker.Stop()
		}
	}()
	for {
		lease, err := store.AcquireManagerWriterLease(ctx, holder, ttl)
		switch {
		case err != nil:
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			logf("writer lease acquire failed (retrying): %v", err)
		case lease != nil:
			store.SetWriterLease(lease)
			return lease, nil
		case !loggedWait:
			loggedWait = true
			logf("writer lease held by another active manager; waiting for release or expiry")
		}
		if ticker == nil {
			ticker = time.NewTicker(retry)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
		}
	}
}

// startWriterLeaseRenewal keeps lease extended until stop is called or ctx ends. Expiry can be recovered
// after a process pause. A superseded or released lease invokes onLost so the stale manager stops.
func startWriterLeaseRenewal(ctx context.Context, store managerWriterLeaseStore, lease *db.ManagerWriterLease, ttl time.Duration, onLost func(), logf func(string, ...any)) func() {
	if ttl <= 0 {
		ttl = defaultWriterLeaseTTL
	}
	interval := max(ttl/3, 50*time.Millisecond)
	timeout := min(interval, 5*time.Second)
	if logf == nil {
		logf = func(string, ...any) {}
	}
	renewCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-renewCtx.Done():
				return
			case <-t.C:
			}
			callCtx, callCancel := context.WithTimeout(renewCtx, timeout)
			err := store.RenewManagerWriterLease(callCtx, lease, ttl)
			callCancel()
			if errors.Is(err, db.ErrWriterLeaseLost) && renewCtx.Err() == nil {
				err = reclaimWriterLease(renewCtx, store, lease, ttl, timeout, logf)
			}
			if err == nil {
				continue
			}
			if renewCtx.Err() != nil {
				return
			}
			if errors.Is(err, db.ErrWriterLeaseLost) {
				logf("writer lease lost (epoch %d superseded or released): stopping manager", lease.Epoch)
				if onLost != nil {
					onLost()
				}
				return
			}
			logf("writer lease renew failed (epoch %d): %v", lease.Epoch, err)
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

func reclaimWriterLease(ctx context.Context, store managerWriterLeaseStore, lease *db.ManagerWriterLease, ttl, timeout time.Duration, logf func(string, ...any)) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	err := store.ReclaimManagerWriterLease(ctx, lease, ttl)
	if err == nil {
		logf("writer lease reclaimed (epoch %d)", lease.Epoch)
	}
	return err
}

// releaseManagerWriterLease marks lease as released in Postgres (preserving epoch monotonicity) and clears the pool fence.
func releaseManagerWriterLease(store managerWriterLeaseStore, lease *db.ManagerWriterLease, logf func(string, ...any)) {
	if store == nil || lease == nil {
		return
	}
	relCtx, cancel := context.WithTimeout(context.Background(), defaultWriterLeaseReleaseTimeout)
	defer cancel()
	if err := store.ReleaseManagerWriterLease(relCtx, lease); err != nil && logf != nil {
		logf("writer lease release (epoch %d): %v", lease.Epoch, err)
	}
	store.SetWriterLease(nil)
}

func (s *Service) setWriterLeaseLostHandler(fn func()) {
	if fn == nil {
		s.onWriterLeaseLost.Store(nil)
		return
	}
	s.onWriterLeaseLost.Store(&fn)
}

func (s *Service) observeStoreWriteErr(err error) {
	if !errors.Is(err, db.ErrWriterLeaseLost) {
		return
	}
	onLost := s.onWriterLeaseLost.Load()
	store, ok := s.store().(managerWriterLeaseStore)
	ctx := s.runCtx()
	if onLost == nil || !ok || ctx.Err() != nil {
		return
	}
	lease := store.WriterLease()
	if lease == nil || !s.writerLeaseReclaiming.CompareAndSwap(false, true) {
		return
	}
	// Schedule and relay writes can report the fence error under their locks. Coalesce concurrent
	// reports and check the lease on a separate goroutine so those writes can return immediately.
	go func() {
		defer s.writerLeaseReclaiming.Store(false)
		err := reclaimWriterLease(ctx, store, lease, defaultWriterLeaseTTL, writerLeaseWriteReclaimTimeout, s.logf)
		if err == nil || ctx.Err() != nil {
			return
		}
		if !errors.Is(err, db.ErrWriterLeaseLost) {
			s.logf("writer lease reclaim after state write failed (epoch %d): %v", lease.Epoch, err)
			return
		}
		// The result only applies to the binding this check used.
		current := store.WriterLease()
		if current == nil || current.Holder != lease.Holder || current.Token != lease.Token || current.Epoch != lease.Epoch {
			return
		}
		s.writerLeaseLostOnce.Do(func() {
			s.logf("writer lease lost during state write (epoch %d): stopping manager", lease.Epoch)
			(*onLost)()
		})
	}()
}

func (s *Service) shutdownDrainBudget() time.Duration {
	if s.shutdownDrain > 0 {
		return s.shutdownDrain
	}
	return defaultShutdownDrainTimeout
}

// drainInflight marks stopping, disarms relay/supervise timers, and waits up to timeout for tracked work.
func (s *Service) drainInflight(timeout time.Duration) bool {
	s.stopping.Store(true)
	b := &s.relays
	b.mu.Lock()
	for id, t := range b.holds {
		if t != nil {
			t.Stop()
		}
		delete(b.holds, id)
	}
	b.mu.Unlock()
	s.supervise.mu.Lock()
	s.supervise.stopped = true
	if s.supervise.timer != nil {
		s.supervise.timer.Stop()
		s.supervise.timer, s.supervise.timerAt = nil, time.Time{}
	}
	s.supervise.mu.Unlock()
	if timeout <= 0 {
		timeout = defaultShutdownDrainTimeout
	}
	done := make(chan struct{})
	go func() {
		var wg sync.WaitGroup
		wg.Go(s.sched.inflight.Wait)
		wg.Go(s.relays.inflight.Wait)
		wg.Go(s.stopSuperviseTimers)
		wg.Go(func() { s.parkWatchSweep.Lock(); s.parkWatchSweep.Unlock() })
		wg.Go(s.notifs.deliveryWG.Wait)
		wg.Wait()
		close(done)
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		s.logf("shutdown: timed out after %s waiting for in-flight work (%d scheduled task(s), %d relay handler(s) still running)",
			timeout, s.sched.inflightCount.Load(), s.relays.inflightCount.Load())
		return false
	}
}
