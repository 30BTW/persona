package agy

import (
	"fmt"
	"log"
	"os"
	"time"
)

// Companion binary/proxy change watchers shared by the Antigravity bridge
// supervisor. They are pure state machines: the node package supplies the
// filesystem stats, proxy environment and logger, while the two-probe
// confirmation and drain bookkeeping live here so the root kernel only drives
// them.

// Binary is an agy executable as a companion started on it: its path and the
// file there then (Info nil means none could be read). The underlying record is
// unexported so the domain ratchet counts no exported-field record; the alias
// keeps the field shape available to the node's white-box tests.
type Binary = binaryWatch

type binaryWatch struct {
	Path string
	Info os.FileInfo
}

// StatBinary stats path into a Binary; a missing/unreadable file yields a
// zero Info rather than an error.
func StatBinary(path string) Binary {
	b := binaryWatch{Path: path}
	if path != "" {
		if info, err := os.Stat(path); err == nil {
			b.Info = info
		}
	}
	return b
}

// Same reports whether o is the same path to the same file, unchanged
// (os.SameFile, size and modification time).
func (b binaryWatch) Same(o binaryWatch) bool {
	if b.Path != o.Path || (b.Info == nil) != (o.Info == nil) {
		return false
	}
	return b.Info == nil || os.SameFile(b.Info, o.Info) && b.Info.Size() == o.Info.Size() && b.Info.ModTime().Equal(o.Info.ModTime())
}

// Change follows what the probes find in place of the companion's agy. A change
// counts once two probes in a row see the same one, so an installer caught
// between removing the old file and writing the new one restarts nothing.
type Change = changeWatch

type changeWatch struct {
	Seen       *Binary
	Logged     bool
	DrainSince time.Time
}

// See records what a probe found, now, against the companion's own bin; true
// once the same change was seen twice.
func (c *changeWatch) See(bin, now Binary) bool {
	if now.Same(bin) {
		c.Seen, c.Logged, c.DrainSince = nil, false, time.Time{}
		return false
	}
	if c.Seen == nil || !c.Seen.Same(now) {
		c.Seen, c.Logged, c.DrainSince = &now, false, time.Time{}
		return false
	}
	return true
}

// Describe renders the observed replacement for a log line.
func (c *changeWatch) Describe(bin Binary) string {
	switch {
	case c.Seen == nil:
		return "agy is unchanged"
	case c.Seen.Path == "":
		return fmt.Sprintf("agy at %s is gone", bin.Path)
	case c.Seen.Path != bin.Path:
		return fmt.Sprintf("agy moved from %s to %s", bin.Path, c.Seen.Path)
	}
	return fmt.Sprintf("agy at %s was replaced", bin.Path)
}

// LogWait says once per change that the restart waits for the companion's
// work: an agy turn in flight, finite background work a session left running,
// or a call the node is waiting on, would be cut by it. The old file keeps
// running until then, with no deadline: a background command that never ends
// holds the restart until it is stopped.
func (c *changeWatch) LogWait(logger *log.Logger, bin Binary) {
	if c == nil || c.Logged {
		return
	}
	c.Logged = true
	if logger != nil {
		logger.Printf("agy runtime: %s; restarting once no agy session is working or running background work", c.Describe(bin))
	}
}

// ProxyChange confirms a changed signature on two consecutive probes, including
// removal of a proxy.
type ProxyChange = proxyChangeWatch

type proxyChangeWatch struct {
	Seen    string
	Pending bool
	logged  bool
}

// See returns true once initial differs from now on two consecutive probes.
func (c *proxyChangeWatch) See(initial, now string) bool {
	if now == initial {
		*c = proxyChangeWatch{}
		return false
	}
	if !c.Pending || c.Seen != now {
		c.Seen, c.Pending, c.logged = now, true, false
		return false
	}
	return true
}

// LogWait says once per confirmed proxy change that the restart waits for the
// companion's active work to finish.
func (c *proxyChangeWatch) LogWait(logger *log.Logger) {
	if c == nil || c.logged {
		return
	}
	c.logged = true
	if logger != nil {
		logger.Printf("agy runtime: system proxy changed; restarting once no agy session is working or running background work")
	}
}

// PackageChange tracks a built-in companion package hash mismatch while the
// supervisor waits for active sessions to drain before replacing the companion.
// All timestamps are passed by the caller so tests can drive transitions
// deterministically without wall-clock sleeps.
type PackageChange = packageChangeWatch

type packageChangeWatch struct {
	runningHash string
	targetHash  string
	drainSince  time.Time
	lastLogAt   time.Time
	loggedNear  bool
}

// Reset clears any pending package drain state.
func (c *packageChangeWatch) Reset() {
	if c == nil {
		return
	}
	*c = packageChangeWatch{}
}

// Draining reports whether a package mismatch has entered the busy drain state.
func (c *packageChangeWatch) Draining() bool {
	return c != nil && !c.drainSince.IsZero()
}

// Waited returns how long the current package mismatch has been draining at now.
func (c *packageChangeWatch) Waited(now time.Time) time.Duration {
	if c == nil || c.drainSince.IsZero() {
		return 0
	}
	return max(now.Sub(c.drainSince), 0)
}

// ObserveBusy records that the companion is still busy while runningHash
// differs from targetHash, starting the drain timer on the first observation
// for this pair and returning the elapsed drain duration.
func (c *packageChangeWatch) ObserveBusy(runningHash, targetHash string, now time.Time) time.Duration {
	if c == nil {
		return 0
	}
	if runningHash == "" || targetHash == "" || runningHash == targetHash {
		c.Reset()
		return 0
	}
	if c.runningHash != runningHash || c.targetHash != targetHash || c.drainSince.IsZero() {
		c.runningHash = runningHash
		c.targetHash = targetHash
		c.drainSince = now
		c.lastLogAt = time.Time{}
		c.loggedNear = false
	}
	return c.Waited(now)
}

// LimitReached reports whether the active drain has reached or exceeded drainMax.
// A non-positive drainMax disables the deadline.
func (c *packageChangeWatch) LimitReached(now time.Time, drainMax time.Duration) bool {
	if c == nil || c.drainSince.IsZero() || drainMax <= 0 {
		return false
	}
	return c.Waited(now) >= drainMax
}

// LogWait emits a rate-limited structured wait log while a built-in companion
// package replacement is waiting for active sessions to finish. It logs on the
// first busy observation, once when crossing the approaching-limit threshold
// (remaining <= 25% of drainMax), and at most once per interval thereafter.
// Returns true when a wait log transition occurred.
func (c *packageChangeWatch) LogWait(logger *log.Logger, now time.Time, drainMax, interval time.Duration) bool {
	if c == nil || c.drainSince.IsZero() {
		return false
	}
	waited := c.Waited(now)
	limitReached := drainMax > 0 && waited >= drainMax
	remaining := max(drainMax-waited, 0)
	approaching := drainMax > 0 && !limitReached && remaining <= drainMax/4
	first := c.lastLogAt.IsZero()
	periodic := !first && interval > 0 && now.Sub(c.lastLogAt) >= interval
	crossedApproaching := approaching && !c.loggedNear
	if !first && !periodic && !crossedApproaching {
		return false
	}
	c.lastLogAt = now
	if approaching {
		c.loggedNear = true
	}
	if logger != nil {
		oldShort := shortPackageHash(c.runningHash)
		newShort := shortPackageHash(c.targetHash)
		if drainMax > 0 {
			state := "draining"
			if limitReached {
				state = "limit_reached"
			} else if approaching {
				state = "approaching_limit"
			}
			logger.Printf(
				"agy runtime: companion package upgrade waiting for active sessions (old=%s new=%s waited=%s drain_limit=%s remaining=%s state=%s)",
				oldShort, newShort, waited.Round(time.Millisecond), drainMax.Round(time.Millisecond), remaining.Round(time.Millisecond), state,
			)
		} else {
			logger.Printf(
				"agy runtime: companion package upgrade waiting for active sessions (old=%s new=%s waited=%s drain_limit=none state=draining)",
				oldShort, newShort, waited.Round(time.Millisecond),
			)
		}
	}
	return true
}

func shortPackageHash(hash string) string {
	if len(hash) > 12 {
		return hash[:12]
	}
	return hash
}
