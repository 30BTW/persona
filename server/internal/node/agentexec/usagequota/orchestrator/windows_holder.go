package orchestrator

import (
	"sync"
	"time"
)

// WindowsHolder owns the one quota-window assembly of a node connection. The
// node root binds the results other owners provide through Sources and Ports;
// the holder owns single initialization and the bound paths. It never holds
// the node: every dependency is a value or a narrow provider passed to Get.
type WindowsHolder struct {
	once  sync.Once
	w     *Windows
	clock func() time.Time // optional injected clock, fixed before the first Get
}

// SetClock records the clock the windows use. It is honored only before the
// first Get; Node options run before the connection starts.
func (h *WindowsHolder) SetClock(now func() time.Time) { h.clock = now }

// Get builds the windows once and keeps its home/data paths current. All calls
// share the same instance; construction and the path update are safe concurrently.
func (h *WindowsHolder) Get(sources Sources, ports Ports, home, dir string,
	writeAtomic func(string, []byte) error, logf func(string, ...any)) *Windows {
	h.once.Do(func() {
		h.w = NewWindows(sources, ports, home, dir, writeAtomic, logf, h.clock)
	})
	h.w.EnsurePaths(home, dir)
	return h.w
}

// Windows returns the initialized owner, or nil before the first Get. Tests
// and diagnostics read the assembled instance without building it.
func (h *WindowsHolder) Windows() *Windows { return h.w }
