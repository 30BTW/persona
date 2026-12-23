package hostpressure

import (
	"math"
	"time"

	"github.com/nwverse/persona/server/internal/extension/hostpressure/pressurewire"
)

// The thresholds follow the knowledge-history import's graded yielding (#39183) so that every background job reads
// the same machine the same way, plus one band for the soft memory limit. Each signal has an entry threshold per tier
// and a lower hold threshold that only applies while the tier is already that high: a metric hovering near a boundary
// does not oscillate. Foreground requests alone never reach L2; a waiter on the foreground database pool is the one
// signal that raises L2 at once, without the debounce.

// band is one signal's thresholds. never disables a tier.
type band struct{ l2, l2Hold, l1, l1Hold float64 }

var never = math.Inf(1)

func (b band) level(v float64, current int) int {
	switch {
	case v >= b.l2, current >= 2 && v >= b.l2Hold:
		return 2
	case v >= b.l1, current >= 1 && v >= b.l1Hold:
		return 1
	}
	return 0
}

var (
	dbUtilBand   = band{l2: 0.85, l2Hold: 0.75, l1: 0.60, l1Hold: 0.45}
	ioFullBand   = band{l2: 15, l2Hold: 10, l1: 5, l1Hold: 3}
	ioSomeBand   = band{l2: 40, l2Hold: 30, l1: 15, l1Hold: 10}
	cpuSomeBand  = band{l2: 50, l2Hold: 40, l1: 20, l1Hold: 12}
	loadBand     = band{l2: 1.5, l2Hold: 1.25, l1: 0.85, l1Hold: 0.65}
	memoryBand   = band{l2: 0.90, l2Hold: 0.85, l1: 0.75, l1Hold: 0.70}
	activityBand = band{l2: never, l2Hold: never, l1: 1, l1Hold: 1}
)

// grade is the raw tier of one sample relative to the current level: the level, whether it skips the debounce, and
// the reasons, the highest signals first.
func grade(r pressurewire.Snapshot, current int) (level int, immediate bool, reasons []string) {
	type signal struct {
		reason string
		level  int
	}
	var got []signal
	add := func(reason string, l int) {
		if l > 0 {
			got = append(got, signal{reason, l})
		}
	}
	if r.DBFgWaiting > 0 {
		add(pressurewire.ReasonDBForegroundWait, 2)
		immediate = true
	}
	util := r.DBFgUtilization
	add(pressurewire.ReasonDBForegroundUtil, dbUtilBand.level(util, current))
	switch {
	case r.DBSaturatedDelta > 0 && util >= 0.75:
		add(pressurewire.ReasonDBPoolSaturated, 2)
	case r.DBSaturatedDelta > 0 && util >= 0.45:
		add(pressurewire.ReasonDBPoolSaturated, 1)
	}
	if r.DBLockContentionDelta > 0 && util >= 0.60 {
		add(pressurewire.ReasonDBLockContention, 1)
	}
	add(pressurewire.ReasonForegroundActive, activityBand.level(float64(r.ForegroundActive), current))
	add(pressurewire.ReasonIOPSI, max(ioFullBand.level(r.IOFullAvg10, current), ioSomeBand.level(r.IOSomeAvg10, current)))
	add(pressurewire.ReasonCPUPSI, cpuSomeBand.level(r.CPUSomeAvg10, current))
	add(pressurewire.ReasonLoad, loadBand.level(r.LoadPerCPU, current))
	add(pressurewire.ReasonMemorySoftLimit, memoryBand.level(r.ManagerMemRatio, current))
	for _, s := range got {
		level = max(level, s.level)
	}
	for want := 2; want >= 1; want-- {
		for _, s := range got {
			if s.level == want {
				reasons = append(reasons, s.reason)
			}
		}
	}
	return level, immediate, reasons
}

// policy is the controller's debounce and dwell.
type policy struct {
	escalate  int           // consecutive higher samples before the tier rises
	recover   int           // consecutive lower samples before it falls
	sampleGap time.Duration // samples closer than this count once toward a streak
	holdL1    time.Duration // least time in L1 before it may fall
	holdL2    time.Duration // least time in L2 before it may fall
	retryL1   time.Duration // least retry_after at L1
	retryL2   time.Duration // least retry_after at L2
	retryMost time.Duration
}

func defaultPolicy() policy {
	return policy{escalate: 2, recover: 3, sampleGap: 500 * time.Millisecond, holdL1: 10 * time.Second,
		holdL2: 15 * time.Second, retryL1: 2 * time.Second, retryL2: 5 * time.Second, retryMost: time.Minute}
}

// controller applies the debounce and the dwell times to raw grades. Its zero value is not usable; newController
// makes one at L0.
type controller struct {
	policy     policy
	level      int
	reasons    []string
	upStreak   int
	downStreak int
	streakAt   time.Time
	holdUntil  time.Time
}

func newController(p policy) *controller { return &controller{policy: p} }

func (c *controller) holdFor(level int) time.Duration {
	switch level {
	case 2:
		return c.policy.holdL2
	case 1:
		return c.policy.holdL1
	}
	return 0
}

// count adds one sample at now to a streak, once per sampleGap.
func (c *controller) count(streak *int, now time.Time) {
	if *streak == 0 || now.Sub(c.streakAt) >= c.policy.sampleGap {
		*streak++
		c.streakAt = now
	}
}

func (c *controller) move(now time.Time, level int, reasons []string) {
	c.level, c.reasons, c.upStreak, c.downStreak, c.streakAt = level, reasons, 0, 0, now
	c.holdUntil = time.Time{}
	if level > 0 {
		c.holdUntil = now.Add(c.holdFor(level))
	}
}

// observe grades the readings of one sample taken at now and returns them with the effective tier.
func (c *controller) observe(now time.Time, r pressurewire.Snapshot) pressurewire.Snapshot {
	raw, immediate, reasons := grade(r, c.level)
	switch {
	case raw > c.level:
		c.downStreak = 0
		c.count(&c.upStreak, now)
		if immediate || c.upStreak >= c.policy.escalate {
			c.move(now, raw, reasons)
		}
	case raw == c.level:
		c.upStreak, c.downStreak = 0, 0
		if raw > 0 {
			c.reasons = reasons
		}
	default:
		c.upStreak = 0
		if now.Before(c.holdUntil) {
			c.downStreak = 0
			break
		}
		c.count(&c.downStreak, now)
		if c.downStreak >= c.policy.recover {
			c.move(now, raw, reasons)
		}
	}
	if c.level == 0 {
		return stamp(r, now, 0, nil, 0)
	}
	return stamp(r, now, c.level, append([]string(nil), c.reasons...), c.retryAfter(now))
}

// retryAfter is how long a caller holding back should wait before looking again: at least until the tier's dwell
// ends, with a floor per tier and a cap.
func (c *controller) retryAfter(now time.Time) time.Duration {
	least := c.policy.retryL1
	if c.level >= 2 {
		least = c.policy.retryL2
	}
	return min(max(c.holdUntil.Sub(now), least), c.policy.retryMost)
}
