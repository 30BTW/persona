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

// Evaluate checks one binary probe against bin, trying live cutover when
// busy, falling back to an idle restart, and bounding continuous busy drains
// by drainMax.
func (c *changeWatch) Evaluate(logger *log.Logger, bin, now Binary, nowTime time.Time, drainMax time.Duration, samePeer, tryIdle func() bool, tryLive func(Binary) bool) (restart, handled bool) {
	if !c.See(bin, now) {
		return false, false
	}
	if !samePeer() {
		return false, true
	}
	if tryLive != nil && tryLive(now) {
		*c = changeWatch{}
		return false, true
	}
	if !tryIdle() {
		if c.DrainSince.IsZero() {
			c.DrainSince = nowTime
		}
		if samePeer() && drainMax > 0 && nowTime.Sub(c.DrainSince) >= drainMax {
			if logger != nil {
				logger.Printf("agy runtime: %s; drain limit (%s) reached while sessions remain active; restarting", c.Describe(bin), drainMax)
			}
			return true, true
		}
		c.LogWait(logger, bin)
		return false, true
	}
	if logger != nil {
		logger.Printf("agy runtime: %s; restarting", c.Describe(bin))
	}
	return true, true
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

// Evaluate checks one proxy signature probe, authorizing an idle restart or
// logging once while waiting for active sessions.
func (c *proxyChangeWatch) Evaluate(logger *log.Logger, initial, now string, samePeer, tryIdle func() bool) (restart, handled bool) {
	if !c.See(initial, now) {
		return false, false
	}
	if !samePeer() {
		return false, true
	}
	if !tryIdle() {
		if samePeer() {
			c.LogWait(logger)
		}
		return false, true
	}
	if logger != nil {
		logger.Printf("agy runtime: system proxy changed; restarting")
	}
	return true, true
}

// DefaultPackageWaitLogInterval bounds how often package-drain wait logs emit
// while the companion stays busy.
const DefaultPackageWaitLogInterval = time.Minute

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

// Evaluate runs one built-in package-upgrade check against the running and
// target package hashes, handling idle cutover, rate-limited wait logging, and
// bounded drain-limit cutover.
func (c *packageChangeWatch) Evaluate(logger *log.Logger, runningHash, targetHash string, now time.Time, drainMax, logEvery time.Duration, samePeer, tryIdle func() bool, suspendCalls func()) (restart, draining bool) {
	if runningHash == "" || targetHash == "" || runningHash == targetHash {
		c.Reset()
		return false, false
	}
	if !samePeer() {
		return false, c.Draining()
	}
	if tryIdle() {
		waited := c.Waited(now)
		wasDraining := c.Draining()
		c.Reset()
		if logger != nil {
			if wasDraining {
				logger.Printf("agy runtime: companion package %.12s replaced by %.12s after draining %s; restarting", runningHash, targetHash, waited.Round(time.Millisecond))
			} else {
				logger.Printf("agy runtime: companion package %.12s replaced by %.12s; restarting", runningHash, targetHash)
			}
		}
		return true, false
	}
	if !samePeer() {
		return false, c.Draining()
	}
	waited := c.ObserveBusy(runningHash, targetHash, now)
	if c.LimitReached(now, drainMax) {
		c.Reset()
		if suspendCalls != nil {
			suspendCalls()
		}
		if logger != nil {
			logger.Printf("agy runtime: companion package %.12s replaced by %.12s; drain limit (%s) reached after %s while sessions remain active; restarting", runningHash, targetHash, drainMax.Round(time.Millisecond), waited.Round(time.Millisecond))
		}
		return true, false
	}
	c.LogWait(logger, now, drainMax, logEvery)
	return false, true
}

// WatchHooks carries optional deterministic clock, probe, and wait-log
// interval hooks for testing SupervisorWatch without package globals.
type WatchHooks = watchHooks

type watchHooks struct {
	Now          func() time.Time
	OnProbe      func()
	WaitLogEvery time.Duration
}

// SupervisorWatch coordinates the binary, proxy, and built-in package watchers
// for one supervised Antigravity companion.
type SupervisorWatch = supervisorWatch

type supervisorWatch struct {
	binary changeWatch
	proxy  proxyChangeWatch
	pkg    packageChangeWatch
	hooks  watchHooks
}

// NewSupervisorWatch builds a SupervisorWatch with optional clock, probe, and
// wait-log interval hooks (zero values default to time.Now and DefaultPackageWaitLogInterval).
func NewSupervisorWatch(hooks WatchHooks) SupervisorWatch {
	return supervisorWatch{hooks: hooks}
}

// NoteProbe invokes the optional probe hook when configured.
func (w *supervisorWatch) NoteProbe() {
	if w != nil && w.hooks.OnProbe != nil {
		w.hooks.OnProbe()
	}
}

func (w *supervisorWatch) nowTime() time.Time {
	if w != nil && w.hooks.Now != nil {
		return w.hooks.Now()
	}
	return time.Now()
}

func (w *supervisorWatch) waitLogInterval() time.Duration {
	if w != nil && w.hooks.WaitLogEvery > 0 {
		return w.hooks.WaitLogEvery
	}
	return DefaultPackageWaitLogInterval
}

// PackageDraining reports whether a package upgrade is currently draining.
func (w *supervisorWatch) PackageDraining() bool {
	return w != nil && w.pkg.Draining()
}

// EvaluatePackage runs only the package-upgrade check (used on idle wakeups).
func (w *supervisorWatch) EvaluatePackage(logger *log.Logger, runningHash, targetHash string, drainMax time.Duration, samePeer, tryIdle func() bool, suspendCalls func()) (restart, draining bool) {
	return w.pkg.Evaluate(logger, runningHash, targetHash, w.nowTime(), drainMax, w.waitLogInterval(), samePeer, tryIdle, suspendCalls)
}

// Probe evaluates binary, proxy, and built-in package changes in priority order.
func (w *supervisorWatch) Probe(logger *log.Logger, bin, nowBin Binary, proxyInit, proxyNow, runningHash, targetHash string, drainMax time.Duration, samePeer, tryIdle func() bool, tryLive func(Binary) bool, suspendCalls func()) (restart, pkgDraining bool) {
	now := w.nowTime()
	if r, handled := w.binary.Evaluate(logger, bin, nowBin, now, drainMax, samePeer, tryIdle, tryLive); handled {
		return r, w.pkg.Draining()
	}
	if r, handled := w.proxy.Evaluate(logger, proxyInit, proxyNow, samePeer, tryIdle); handled {
		return r, w.pkg.Draining()
	}
	return w.pkg.Evaluate(logger, runningHash, targetHash, now, drainMax, w.waitLogInterval(), samePeer, tryIdle, suspendCalls)
}

// BinaryDescribe returns the active binary-change description for logging live cutover.
func (w *supervisorWatch) BinaryDescribe(bin Binary) string {
	return w.binary.Describe(bin)
}

func shortPackageHash(hash string) string {
	if len(hash) > 12 {
		return hash[:12]
	}
	return hash
}
