package knowledge

import (
	"context"
	"errors"
	"os"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/heavydisk"
)

// The knowledge base's heavy disk work (the archive lane's full-archive steps, the search index lane and the
// kb/stats disk walk) takes the data directory's heavy-disk lock (kb/heavydisk) before it touches the disk, so it
// never runs while a host tool that takes the same lock (a backup or snapshot of the directory) does. Taking it never
// waits: a step that finds it held stays due and runs at a later round. The steps that #39089's pressure gate did not
// already cover yield to host resource pressure here too, at most kbHeavyDiskPressureMax in a row, so a machine that
// stays busy for hours still gets its archive kept up.

// kbHeavyDiskPressureMax caps how long one step defers to host resource pressure before it runs anyway. Another
// process holding the lock has no cap: that exclusion is the lock's whole point.
const kbHeavyDiskPressureMax = 30 * time.Minute

// The steps, as the log names them.
const (
	kbHeavyStartup     = "startup_passes"
	kbHeavyScan        = "archive_scan"
	kbHeavyProjects    = "project_scan"
	kbSummaryReceipts  = "summary_receipts"
	kbHeavyRecPrune    = "recordings_prune"
	kbHeavyPrune       = "daily_prune"
	kbHeavyIndex       = "search_index"
	kbHeavyDiskStats   = "disk_stats"
	kbHeavyCountsStats = "counts_stats"
)

// kbHeavyDisk is the lock for the open data directory and what each step last told the log.
type kbHeavyDisk struct {
	mu       sync.Mutex
	lock     *heavydisk.Lock
	getenv   func(string) string  // os.Getenv; tests set their own
	now      func() time.Time     // time.Now; tests set their own
	yielding map[string]string    // step → the reason it is yielding for (or running unlocked for), while it is
	pressed  map[string]time.Time // step → when it first deferred to pressure, in the current run of deferrals
}

// lockFor is the lock for dir, made again when the directory or the override changed.
func (h *kbHeavyDisk) lockFor(dir string) *heavydisk.Lock {
	h.mu.Lock()
	defer h.mu.Unlock()
	getenv := h.getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	path := heavydisk.PathFor(dir, getenv)
	if h.lock == nil || h.lock.Path() != path {
		h.lock = heavydisk.New(path)
	}
	return h.lock
}

func (h *kbHeavyDisk) clock() time.Time {
	if h.now != nil {
		return h.now()
	}
	return time.Now()
}

// yield records that step defers for reason and says so once while the reason holds. The line is key=value, no path
// and no host value: the lock's path can name the user's home.
func (h *kbHeavyDisk) yield(logf func(string, ...any), step, reason string) {
	h.note(logf, step, reason, "yield", "next_round")
}

// note is yield's bookkeeping, also for a step that runs without the lock (action=run_unlocked).
func (h *kbHeavyDisk) note(logf func(string, ...any), step, reason, action, retry string) {
	h.mu.Lock()
	changed := h.yielding[step] != reason
	if h.yielding == nil {
		h.yielding = map[string]string{}
	}
	h.yielding[step] = reason
	h.mu.Unlock()
	if changed && logf != nil {
		logf("kb: heavy-disk: step=%s action=%s reason=%s retry=%s", step, action, reason, retry)
	}
}

// ran records that step starts, and says so once after it yielded.
func (h *kbHeavyDisk) ran(logf func(string, ...any), step string) {
	h.mu.Lock()
	reason, was := h.yielding[step]
	delete(h.yielding, step)
	delete(h.pressed, step)
	h.mu.Unlock()
	if was && logf != nil {
		logf("kb: heavy-disk: step=%s action=resume after=%s", step, reason)
	}
}

// pressureDefers reports whether step should defer to host pressure now: yes while pressured, until it has deferred
// for kbHeavyDiskPressureMax in a row. A quiet sample ends the run of deferrals.
func (h *kbHeavyDisk) pressureDefers(step string, pressured bool) bool {
	now := h.clock()
	h.mu.Lock()
	defer h.mu.Unlock()
	if !pressured {
		delete(h.pressed, step)
		return false
	}
	if h.pressed == nil {
		h.pressed = map[string]time.Time{}
	}
	first, ok := h.pressed[step]
	if !ok {
		h.pressed[step] = now
		return true
	}
	return now.Sub(first) < kbHeavyDiskPressureMax
}

func (c *Component) kbLogf() func(string, ...any) {
	if c.host == nil {
		return nil
	}
	return c.host.Logf
}

// beginHeavyDisk takes the heavy-disk lock for one step on e's directory, without waiting. ok false: the step does
// not run now and stays due (another process holds the lock, the host is under pressure and yieldToPressure is set,
// or ctx is done). A lock file that cannot be opened at all does not stop the knowledge base: the step runs without
// it, as it did before the lock existed, and the log says so once. End the session it returns (nil-safe).
func (c *Component) beginHeavyDisk(ctx context.Context, e *kb.Engine, step string, yieldToPressure bool) (*heavydisk.Session, bool) {
	if ctx.Err() != nil || e == nil || e.Store == nil {
		return nil, false
	}
	logf := c.kbLogf()
	h := &c.heavyDisk
	if yieldToPressure && h.pressureDefers(step, c.kbPolicy(e).pressured) {
		h.yield(logf, step, "host_pressure")
		return nil, false
	}
	s, err := h.lockFor(e.Store.Dir).Begin(ctx)
	switch {
	case err == nil:
		h.ran(logf, step)
		return s, true
	case errors.Is(err, heavydisk.ErrBusy):
		h.yield(logf, step, "lock_held")
		return nil, false
	case ctx.Err() != nil:
		return nil, false
	default:
		h.note(logf, step, "lock_unavailable", "run_unlocked", "every_round") // said once; the step runs
		return nil, true
	}
}

// heavyDiskStep runs f as step under the lock, with the session on its context; false: it did not run and stays due.
func (c *Component) heavyDiskStep(ctx context.Context, e *kb.Engine, step string, yieldToPressure bool, f func(context.Context)) bool {
	s, ok := c.beginHeavyDisk(ctx, e, step, yieldToPressure)
	if !ok {
		return false
	}
	defer s.End()
	f(heavydisk.WithSession(ctx, s))
	return true
}

// dueHeavyDisk is a periodic step's start: now, and the lock when due(now) says it is due and beginHeavyDisk lets it
// run (with pressure yielding). ok false: it does not run this round and stays as due as it was.
func (c *Component) dueHeavyDisk(ctx context.Context, e *kb.Engine, step string, due func(time.Time) bool) (time.Time, *heavydisk.Session, bool) {
	now := time.Now()
	if !due(now) {
		return now, nil, false
	}
	s, ok := c.beginHeavyDisk(ctx, e, step, true)
	return now, s, ok
}

// pauseHeavyDisk gives the lock back while a job waits at a yield point (waitForKBBackground) and returns how to
// take it again: nil when the job holds nothing. The resume skips a job that is stopping for good (its context was
// cancelled); a job whose own wait ran out (a deadline) takes the lock back before it goes on, and stops with
// heavydisk.ErrBusy when another process took it meanwhile.
func pauseHeavyDisk(ctx context.Context) func(waitErr error) error {
	s := heavydisk.SessionFrom(ctx)
	if !s.Held() {
		return nil
	}
	s.Pause()
	return func(waitErr error) error {
		if errors.Is(waitErr, context.Canceled) {
			return waitErr
		}
		if err := s.Resume(context.WithoutCancel(ctx)); err != nil {
			return err
		}
		return waitErr
	}
}
