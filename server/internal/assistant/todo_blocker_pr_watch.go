package assistant

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/gates"
	"github.com/nwverse/persona/server/internal/assistant/todo/topology"
)

const (
	todoBlockerKindTodoDone   = topology.TodoDone
	todoBlockerKindPRMerged   = topology.PRMerged
	todoBlockerKindManualWait = topology.ManualWait
)

const (
	externalPRObservationTTL = time.Minute
	externalPRRetryMin       = 30 * time.Second
	externalPRRetryMax       = 10 * time.Minute
	externalPRWorkers        = 4
)

type todoBlockerReconciler struct {
	mu     sync.Mutex // serializes storage reconciliation in this Service
	wakeMu sync.Mutex // serializes receipt replay and its handoff to supervision
	sweep  atomic.Bool
	prs    externalPRObservations
}

type externalPRObservations struct {
	mu    sync.Mutex
	byURL map[string]externalPRCacheEntry
}

type externalPRCacheEntry struct {
	fact      todobook.BlockerPRFact
	attemptAt time.Time
	nextAt    time.Time
	backoff   time.Duration
}

func (c *externalPRObservations) due(targets map[string]string, now time.Time) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, entry := range c.byURL {
		if _, active := targets[key]; !active && !now.Before(entry.nextAt) {
			delete(c.byURL, key)
		}
	}
	var due []string
	for key, ref := range targets {
		entry := c.byURL[key]
		if !now.Before(entry.nextAt) {
			due = append(due, ref)
		}
	}
	slices.Sort(due)
	return due
}

func (c *externalPRObservations) lookup(ref string, now time.Time) (todobook.BlockerPRFact, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	fact := c.byURL[todobook.BlockerKey(ref)].fact
	if !fact.IsMerged() && !now.Before(fact.CheckedAt().Add(externalPRObservationTTL)) {
		// Keep the source timestamp as a watermark against older local facts.
		fact = fact.WithoutState()
	}
	return fact, fact.Known()
}

func (c *externalPRObservations) record(ref string, fact todobook.BlockerPRFact, ok bool, attempted, finished time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.byURL == nil {
		c.byURL = make(map[string]externalPRCacheEntry)
	}
	key := todobook.BlockerKey(ref)
	prev := c.byURL[key]
	if ok {
		fact = fact.At(gates.NormalizePRRef(ref))
		if !fact.Supersedes(prev.fact) {
			prev.nextAt = finished.Add(externalPRObservationTTL)
			c.byURL[key] = prev
			return false
		}
		// Pace polls on the scheduler clock. Lookup and resolution use the observation clock.
		c.byURL[key] = externalPRCacheEntry{fact: fact, attemptAt: attempted, nextAt: finished.Add(externalPRObservationTTL)}
		return true
	}
	if !attempted.Before(prev.attemptAt) {
		prev.attemptAt = attempted
		prev.backoff = min(externalPRRetryMax, max(externalPRRetryMin, prev.backoff*2))
		prev.nextAt = finished.Add(prev.backoff)
		c.byURL[key] = prev
	}
	return false
}

// queueTodoBlockerSweep leaves the supervision tick free to process other work. A slow
// forge sweep can span several ticks, with at most one sweep and a bounded number of requests.
func (s *Service) queueTodoBlockerSweep(ctx context.Context, now time.Time) {
	if s.todoBlockerDB() == nil || !s.blockerReconcile.sweep.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer s.blockerReconcile.sweep.Store(false)
		if err := s.refreshTodoBlockers(ctx, now); err != nil {
			s.logf("todo blocker sweep: %v", err)
		}
	}()
}

func (s *Service) refreshTodoBlockers(ctx context.Context, now time.Time) error {
	sweepStarted := time.Now()
	_, reconcileErr := s.ReconcileTodoBlockers(ctx, "")
	st := s.todoBlockerDB()
	if st == nil {
		return reconcileErr
	}
	rows, err := st.ListActiveTodoBlockers(ctx)
	if err != nil {
		return errors.Join(reconcileErr, err)
	}
	targets := make(map[string]string)
	for _, row := range rows {
		if row.Kind != todoBlockerKindPRMerged {
			continue
		}
		ref := gates.NormalizePRRef(row.TargetRef)
		if ref != "" {
			key := todobook.BlockerKey(ref)
			if _, seen := targets[key]; !seen {
				targets[key] = ref
			}
		}
	}
	due := s.blockerReconcile.prs.due(targets, now)
	var workers sync.WaitGroup
	for i := range min(externalPRWorkers, len(due)) {
		workers.Go(func() {
			for j := i; j < len(due) && ctx.Err() == nil; j += externalPRWorkers {
				ref := due[j]
				started := time.Now()
				fact, ok := s.fetchBlockerPRFact(ctx, ref)
				if ctx.Err() != nil {
					return
				}
				if s.blockerReconcile.prs.record(ref, fact, ok, started, now.Add(time.Since(sweepStarted))) && fact.IsMerged() {
					if _, err := s.ReconcileTodoBlockers(ctx, ref); err != nil {
						s.logf("todo blockers: apply observed PR %s: %v", ref, err)
					}
				}
			}
		})
	}
	workers.Wait()
	return reconcileErr
}
