package parkwatch

import (
	"sync"
	"sync/atomic"
)

// SweepGate lets one watch sweep run at a time without dropping a request that comes while one runs: the request is
// kept as a single flag and the running sweep goes round once more when it ends, so any number of requests during a
// sweep cost at most one more sweep. Nothing goes round again while the caller is stopping. The zero SweepGate is
// ready to use.
type SweepGate struct {
	run   sync.Mutex  // held while a sweep runs
	again atomic.Bool // a request came that no sweep has taken yet
}

// Request asks for a sweep. True: the caller now holds the gate and runs sweeps while Next says so. False: a sweep is
// running and will go round once more for this request.
func (g *SweepGate) Request() bool {
	g.again.Store(true)
	return g.run.TryLock()
}

// Next is asked by the holder before each sweep: true takes the pending request (run one sweep, then ask again);
// false has let the gate go. A request that came just as the holder let go is taken here, not left for the next one.
func (g *SweepGate) Next(stopping func() bool) bool {
	for {
		if !stopping() && g.again.CompareAndSwap(true, false) {
			return true
		}
		g.run.Unlock()
		if stopping() || !g.again.Load() || !g.run.TryLock() {
			return false
		}
	}
}

// Wait returns once no sweep runs (shutdown drains with it after stopping).
func (g *SweepGate) Wait() {
	g.run.Lock()
	g.run.Unlock()
}
