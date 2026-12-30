package placement

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/admissionline"
	"github.com/nwverse/persona/server/internal/proto"
)

// DefaultProbeConcurrency bounds parallel per-node placement suitability RPCs so
// one unreachable or slow node cannot serialize the entire device scan.
const DefaultProbeConcurrency = 4

// minQueueWakeDelay prevents busy spin when an entry's NextAt is already due.
const minQueueWakeDelay = 50 * time.Millisecond

// EvaluateCandidates evaluates probe over items using up to limit concurrent workers,
// failing closed (false) on caller cancellation, timeout, or recovered panics.
// Results preserve input index order without sharing mutable per-item state across workers.
func EvaluateCandidates[T any](ctx context.Context, limit int, items []T, probe func(context.Context, int, T) bool) []bool {
	results := make([]bool, len(items))
	if len(items) == 0 || probe == nil {
		return results
	}
	limit = probeLimit(limit, len(items))
	if limit == 1 {
		return evaluateSerial(ctx, items, probe)
	}
	if ctx.Err() != nil {
		return results
	}
	sem := make(chan struct{}, limit)
	var wg sync.WaitGroup
	for i, item := range items {
		acquired := false
		select {
		case sem <- struct{}{}:
			acquired = true
		case <-ctx.Done():
		}
		if !acquired {
			break
		}
		if ctx.Err() != nil {
			<-sem
			break
		}
		wg.Add(1)
		go func(idx int, cand T) {
			defer wg.Done()
			defer func() { <-sem }()
			results[idx] = safeProbe(ctx, idx, cand, probe)
		}(i, item)
	}
	wg.Wait()
	return results
}

func probeLimit(limit, count int) int {
	if limit <= 0 {
		limit = DefaultProbeConcurrency
	}
	if limit > count {
		limit = count
	}
	return limit
}

func evaluateSerial[T any](ctx context.Context, items []T, probe func(context.Context, int, T) bool) []bool {
	results := make([]bool, len(items))
	for i, item := range items {
		if ctx.Err() != nil {
			break
		}
		results[i] = safeProbe(ctx, i, item, probe)
	}
	return results
}

func safeProbe[T any](ctx context.Context, idx int, item T, probe func(context.Context, int, T) bool) (ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	return probe(ctx, idx, item)
}

// NextWakeDelay returns the timer duration until earliest (relative to now),
// clamped to [minQueueWakeDelay, maxInterval]. A zero earliest uses maxInterval.
func NextWakeDelay(now, earliest time.Time, maxInterval time.Duration) time.Duration {
	if maxInterval <= 0 {
		maxInterval = time.Minute
	}
	if earliest.IsZero() {
		return maxInterval
	}
	d := earliest.Sub(now)
	if d <= minQueueWakeDelay {
		return minQueueWakeDelay
	}
	if d > maxInterval {
		return maxInterval
	}
	return d
}

// RunDurationWakeLoop runs step immediately and waits for step's returned delay or a wake signal until ctx exits.
func RunDurationWakeLoop(ctx context.Context, wake <-chan struct{}, defaultWait time.Duration, step func(context.Context) time.Duration) {
	if defaultWait <= 0 {
		defaultWait = time.Minute
	}
	for {
		wait := step(ctx)
		if wait <= 0 {
			wait = defaultWait
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-wake:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// DefaultFallbackResult captures the terminal outcome of trying ranked default candidates in order.
type DefaultFallbackResult struct {
	assigned        bool
	parentCanceled  bool
	versionConflict bool
	lastMachine     string
	lastErr         error
}

// Assigned reports whether one candidate machine succeeded.
func (r DefaultFallbackResult) Assigned() bool { return r.assigned }

// ParentCanceled reports whether the parent context aborted the fallback scan.
func (r DefaultFallbackResult) ParentCanceled() bool { return r.parentCanceled }

// VersionConflict reports whether a concurrent plan update changed the queue version.
func (r DefaultFallbackResult) VersionConflict() bool { return r.versionConflict }

// LastMachine returns the last attempted candidate machine ID before failing.
func (r DefaultFallbackResult) LastMachine() string { return r.lastMachine }

// LastErr returns the last candidate failure error.
func (r DefaultFallbackResult) LastErr() error { return r.lastErr }

// RunDefaultCandidateFallback iterates ranked machineIDs sequentially using SafeDefaultFailover
// to continue on pre-workspace / node-local failures while halting immediately on parent
// cancellation, CAS version conflict, post-workspace errors, or shared limits.
func RunDefaultCandidateFallback(
	ctx context.Context,
	machineIDs []string,
	sharedLimit func(error) bool,
	assign func(machineID string) (AssignFailureOutcome, error),
) DefaultFallbackResult {
	var res DefaultFallbackResult
	for _, id := range machineIDs {
		if ctx != nil && ctx.Err() != nil {
			res.parentCanceled = true
			return res
		}
		outcome, err := assign(id)
		if err == nil {
			res.assigned = true
			return res
		}
		if outcome.parentCanceled {
			res.parentCanceled = true
			return res
		}
		if outcome.versionConflict {
			res.versionConflict = true
			return res
		}
		res.lastMachine, res.lastErr = id, err
		if !SafeDefaultFailover(outcome, err, sharedLimit) {
			break
		}
	}
	return res
}

// SafeDefaultFailover reports whether a failed default placement assignment may safely
// advance to the next ranked candidate without risking duplicate workspace side effects,
// CAS version races, parent cancellation, or global shared-limit starvation.
func SafeDefaultFailover(outcome AssignFailureOutcome, err error, sharedLimit func(error) bool) bool {
	if err == nil || outcome.workspaceTouched || outcome.commitAttempted ||
		outcome.versionConflict || outcome.parentCanceled || outcome.budgetExhausted {
		return false
	}
	if sharedLimit != nil && sharedLimit(err) {
		return false
	}
	var pe *HTTPError
	if errors.As(err, &pe) {
		if pe.Code() == "assistant-tasks.admission_launcher_group_full" ||
			pe.Code() == "assistant-tasks.admission_direction_full" {
			return false
		}
		st := pe.Status()
		return st == http.StatusNotFound || st == http.StatusUnprocessableEntity || st == http.StatusServiceUnavailable
	}
	return err != context.Canceled && err != context.DeadlineExceeded
}

// CapacityOnlyFromHits delegates candidate exclusion checks for placementCapacityOnly.
func CapacityOnlyFromHits(hits map[string][]string, assignKey string) bool {
	return admissionline.PlacementCapacityOnly(hits, assignKey)
}

// DiskCountsWorkloadHolds reports whether disks contain explicit persona/home/workspace
// hold classifications distinct from system/temp root filesystems.
func DiskCountsWorkloadHolds(disks []proto.DiskSpace) bool {
	for _, d := range disks {
		if d.Total <= 0 {
			continue
		}
		for _, h := range d.Holds {
			if h == proto.DiskHoldsPersona || h == proto.DiskHoldsHome || h == proto.DiskHoldsWorkspace {
				return true
			}
		}
	}
	return false
}

// DiskHoldsWorkload reports whether d carries a persona, home, or workspace hold.
func DiskHoldsWorkload(d proto.DiskSpace) bool {
	for _, h := range d.Holds {
		if h == proto.DiskHoldsPersona || h == proto.DiskHoldsHome || h == proto.DiskHoldsWorkspace {
			return true
		}
	}
	return false
}
