package agy

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestChangeSettlesOnTwoProbes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agy")
	if err := os.WriteFile(path, []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := StatBinary(path)
	var c Change
	if c.See(bin, StatBinary(path)) || c.Seen != nil {
		t.Fatalf("same file is a change: %+v", c)
	}
	if err := os.WriteFile(path, []byte("v2-longer"), 0o644); err != nil {
		t.Fatal(err)
	}
	if c.See(bin, StatBinary(path)) {
		t.Fatal("one probe's change restarted")
	}
	if !c.See(bin, StatBinary(path)) {
		t.Fatal("same change on the next probe did not confirm")
	}
	if c.See(bin, StatBinary(path+"-gone")) || c.See(bin, StatBinary("")) {
		t.Fatal("a different change must be seen twice of its own")
	}
	if !c.See(bin, StatBinary("")) || c.Describe(bin) != "agy at "+path+" is gone" {
		t.Fatalf("agy gone description mismatch: %q", c.Describe(bin))
	}
	if c.See(bin, bin) || c.Seen != nil {
		t.Fatal("back to the companion's own agy is no change")
	}
}

func TestBinarySameUsesSameFileAndModTime(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "agy")
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	b := StatBinary(p)
	if !b.Same(StatBinary(p)) {
		t.Fatal("same stat must be equal")
	}
	future := time.Now().Add(time.Hour)
	if err := os.Chtimes(p, future, future); err != nil {
		t.Fatal(err)
	}
	if b.Same(StatBinary(p)) {
		t.Fatal("changed mtime must differ")
	}
}

func TestProxyChangeDebounces(t *testing.T) {
	var c ProxyChange
	if c.See("a", "a") {
		t.Fatal("unchanged must not confirm")
	}
	if c.See("a", "b") {
		t.Fatal("first change must not confirm")
	}
	if !c.See("a", "b") {
		t.Fatal("second identical change must confirm")
	}
	if c.See("a", "a") {
		t.Fatal("return to initial resets")
	}
}

func TestProxyChangeLogWaitOnceAndResets(t *testing.T) {
	var nilProxy *ProxyChange
	nilProxy.LogWait(nil)

	var buf bytes.Buffer
	logger := log.New(&buf, "", 0)
	var c ProxyChange
	if c.See("a", "b") || !c.See("a", "b") {
		t.Fatal("proxy change did not confirm on two probes")
	}
	c.LogWait(logger)
	c.LogWait(logger)
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 1 || !strings.Contains(lines[0], "system proxy changed; restarting once no agy session is working") {
		t.Fatalf("unexpected proxy wait logs: %q", buf.String())
	}

	// Reverting to initial or switching to a new signature resets the one-shot log latch.
	if c.See("a", "a") {
		t.Fatal("return to initial must reset")
	}
	if c.See("a", "c") || !c.See("a", "c") {
		t.Fatal("new proxy change did not confirm")
	}
	c.LogWait(logger)
	lines = strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 proxy wait log lines after reset, got %d: %q", len(lines), buf.String())
	}
}

func TestPackageChangeDrainWaitLogAndLimit(t *testing.T) {
	var nilPkg *PackageChange
	nilPkg.Reset()
	if nilPkg.Draining() || nilPkg.Waited(time.Unix(10, 0)) != 0 || nilPkg.ObserveBusy("a", "b", time.Unix(10, 0)) != 0 ||
		nilPkg.LimitReached(time.Unix(10, 0), time.Minute) || nilPkg.LogWait(nil, time.Unix(10, 0), time.Minute, time.Second) {
		t.Fatal("nil PackageChange must be a safe no-op")
	}

	t0 := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	var buf bytes.Buffer
	logger := log.New(&buf, "", 0)
	var c PackageChange

	// Same or empty hashes never enter draining.
	if w := c.ObserveBusy("1bf1e21872fa0000", "1bf1e21872fa0000", t0); w != 0 || c.Draining() {
		t.Fatalf("matching hashes entered draining: waited=%s draining=%v", w, c.Draining())
	}
	if w := c.ObserveBusy("", "15e4c12a173e0000", t0); w != 0 || c.Draining() {
		t.Fatalf("empty running hash entered draining: waited=%s draining=%v", w, c.Draining())
	}
	if c.LogWait(logger, t0, 2*time.Minute, time.Minute) {
		t.Fatal("LogWait must not log when not draining")
	}

	oldHash := "1bf1e21872faabcdef"
	newHash := "15e4c12a173e987654"
	drainMax := 2 * time.Minute
	interval := time.Minute

	if w := c.ObserveBusy(oldHash, newHash, t0); w != 0 || !c.Draining() || c.LimitReached(t0, drainMax) {
		t.Fatalf("initial busy observe = (%s, draining=%v, limit=%v)", w, c.Draining(), c.LimitReached(t0, drainMax))
	}
	if !c.LogWait(logger, t0, drainMax, interval) {
		t.Fatal("expected initial wait log")
	}
	// Rate-limited within interval before approaching threshold.
	if c.LogWait(logger, t0.Add(30*time.Second), drainMax, interval) {
		t.Fatal("expected wait log to be rate-limited at +30s")
	}
	// Periodic reminder at +1m.
	if !c.LogWait(logger, t0.Add(time.Minute), drainMax, interval) {
		t.Fatal("expected periodic wait log at +1m")
	}
	if c.LogWait(logger, t0.Add(75*time.Second), drainMax, interval) {
		t.Fatal("expected wait log to be rate-limited at +75s")
	}
	// Crossing approaching-limit threshold (remaining <= 25% of 2m -> <= 30s) logs once promptly.
	if !c.LogWait(logger, t0.Add(90*time.Second), drainMax, interval) {
		t.Fatal("expected approaching-limit wait log at +90s")
	}
	if c.LogWait(logger, t0.Add(100*time.Second), drainMax, interval) {
		t.Fatal("expected approaching-limit log not to repeat at +100s")
	}
	// Backward clock skew never panics or spams.
	if w := c.Waited(t0.Add(-5 * time.Second)); w != 0 {
		t.Fatalf("backward clock waited = %s, want 0", w)
	}
	if c.LogWait(logger, t0.Add(10*time.Second), drainMax, interval) {
		t.Fatal("backward clock must not spam wait log")
	}
	if !c.LimitReached(t0.Add(drainMax), drainMax) {
		t.Fatal("expected LimitReached at drainMax")
	}

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("got %d wait log lines, want 3:\n%s", len(lines), buf.String())
	}
	for i, wantParts := range [][]string{
		{"old=1bf1e21872fa", "new=15e4c12a173e", "waited=0s", "drain_limit=2m0s", "remaining=2m0s", "state=draining"},
		{"old=1bf1e21872fa", "new=15e4c12a173e", "waited=1m0s", "drain_limit=2m0s", "remaining=1m0s", "state=draining"},
		{"old=1bf1e21872fa", "new=15e4c12a173e", "waited=1m30s", "drain_limit=2m0s", "remaining=30s", "state=approaching_limit"},
	} {
		for _, part := range wantParts {
			if !strings.Contains(lines[i], part) {
				t.Errorf("line %d = %q, missing %q", i, lines[i], part)
			}
		}
	}

	// Switching target hash restarts the drain clock and logs cleanly.
	buf.Reset()
	nextHash := "deadbeef0123456789"
	if w := c.ObserveBusy(oldHash, nextHash, t0.Add(3*time.Minute)); w != 0 {
		t.Fatalf("new target hash did not reset waited: %s", w)
	}
	if !c.LogWait(logger, t0.Add(3*time.Minute), 0, interval) {
		t.Fatal("expected unlimited-drain wait log")
	}
	if c.LimitReached(t0.Add(10*time.Minute), 0) {
		t.Fatal("drainMax=0 must not trigger LimitReached")
	}
	if !strings.Contains(buf.String(), "old=1bf1e21872fa new=deadbeef0123 waited=0s drain_limit=none state=draining") {
		t.Fatalf("unexpected unlimited wait log: %q", buf.String())
	}

	// Calling LogWait once waited >= drainMax reports limit_reached.
	buf.Reset()
	var reached PackageChange
	reached.ObserveBusy(oldHash, newHash, t0)
	if !reached.LogWait(logger, t0.Add(drainMax), drainMax, interval) {
		t.Fatal("expected limit_reached wait log")
	}
	if !strings.Contains(buf.String(), "state=limit_reached") {
		t.Fatalf("expected state=limit_reached, got %q", buf.String())
	}
}

func TestSupervisorWatchPackageAndProxyEvaluate(t *testing.T) {
	var buf bytes.Buffer
	logger := log.New(&buf, "", 0)
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	w := NewSupervisorWatch(WatchHooks{Now: func() time.Time { return now }, WaitLogEvery: time.Minute})
	bin := Binary{Path: "/bin/agy"}
	oldHash, newHash := "1bf1e21872fa0000", "15e4c12a173e9999"

	// Same hash: no restart, not draining.
	if r, d := w.Probe(logger, bin, bin, "p1", "p1", oldHash, oldHash, 2*time.Minute, func() bool { return true }, func() bool { return false }, nil, nil); r || d {
		t.Fatalf("matching hash = (%v, %v), want (false, false)", r, d)
	}

	// Busy mismatch enters draining and emits first wait log; samePeer=false never advances drain.
	if r, d := w.Probe(logger, bin, bin, "p1", "p1", oldHash, newHash, 2*time.Minute, func() bool { return false }, func() bool { return false }, nil, nil); r || d {
		t.Fatalf("samePeer=false = (%v, %v), want (false, false)", r, d)
	}
	if r, d := w.Probe(logger, bin, bin, "p1", "p1", oldHash, newHash, 2*time.Minute, func() bool { return true }, func() bool { return false }, nil, nil); r || !d || !w.PackageDraining() {
		t.Fatalf("first busy probe = (%v, %v, draining=%v), want (false, true, true)", r, d, w.PackageDraining())
	}

	// Idle wakeup via EvaluatePackage restarts immediately and logs drained duration.
	now = now.Add(45 * time.Second)
	if r, d := w.EvaluatePackage(logger, oldHash, newHash, 2*time.Minute, func() bool { return true }, func() bool { return true }, nil); !r || d || w.PackageDraining() {
		t.Fatalf("idle wakeup = (%v, %v, draining=%v), want (true, false, false)", r, d, w.PackageDraining())
	}
	if !strings.Contains(buf.String(), "after draining 45s; restarting") {
		t.Fatalf("missing drained restart log:\n%s", buf.String())
	}

	// Continuous busy reaching drainMax invokes suspendCalls and restarts.
	buf.Reset()
	var suspended bool
	if r, d := w.Probe(logger, bin, bin, "p1", "p1", oldHash, newHash, 2*time.Minute, func() bool { return true }, func() bool { return false }, nil, func() { suspended = true }); r || !d {
		t.Fatalf("second drain start = (%v, %v), want (false, true)", r, d)
	}
	now = now.Add(2 * time.Minute)
	if r, d := w.Probe(logger, bin, bin, "p1", "p1", oldHash, newHash, 2*time.Minute, func() bool { return true }, func() bool { return false }, nil, func() { suspended = true }); !r || d || !suspended {
		t.Fatalf("drain limit = (restart=%v, draining=%v, suspended=%v), want (true, false, true)", r, d, suspended)
	}
	if !strings.Contains(buf.String(), "drain limit (2m0s) reached after 2m0s") {
		t.Fatalf("missing drain-limit log:\n%s", buf.String())
	}

	// Proxy change logs wait once while busy and restarts when idle.
	buf.Reset()
	for range 3 {
		if r, _ := w.Probe(logger, bin, bin, "p1", "p2", oldHash, oldHash, 2*time.Minute, func() bool { return true }, func() bool { return false }, nil, nil); r {
			t.Fatal("proxy change restarted while busy")
		}
	}
	if n := strings.Count(buf.String(), "system proxy changed; restarting once"); n != 1 {
		t.Fatalf("proxy wait log count = %d, want 1:\n%s", n, buf.String())
	}
	if r, _ := w.Probe(logger, bin, bin, "p1", "p2", oldHash, oldHash, 2*time.Minute, func() bool { return true }, func() bool { return true }, nil, nil); !r {
		t.Fatal("proxy change did not restart when idle")
	}
}

func TestChangeLogWaitNilSafe(t *testing.T) {
	bin := Binary{Path: "/usr/local/bin/agy"}
	var nilChange *Change
	nilChange.LogWait(nil, bin)

	var c Change
	c.LogWait(nil, bin)
	if !c.Logged {
		t.Fatal("LogWait(nil, bin) did not mark Logged")
	}
}

// What counts as a change: another path, another file at the path, none any more; the same one seen twice in a row.
func TestAgyChangeSettlesOnTwoProbes(t *testing.T) {
	writeAgy := func(t *testing.T, path, body string) {
		if err := os.WriteFile(path+".new", []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(path+".new", path); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "agy")
	writeAgy(t, path, "v1")
	bin := StatBinary(path)
	var c Change
	if c.See(bin, StatBinary(path)) || c.Seen != nil {
		t.Fatalf("the same file is a change: %+v", c)
	}
	writeAgy(t, path, "v2")
	if c.See(bin, StatBinary(path)) {
		t.Fatal("one probe's change restarted")
	}
	if !c.See(bin, StatBinary(path)) {
		t.Fatal("the same change on the next probe did not")
	}
	if c.See(bin, StatBinary(path+"-gone")) || c.See(bin, StatBinary("")) {
		t.Fatal("a different change must be seen twice of its own")
	}
	if !c.See(bin, StatBinary("")) || c.Describe(bin) != "agy at "+path+" is gone" {
		t.Fatalf("agy gone: %q", c.Describe(bin))
	}
	if c.See(bin, bin) || c.Seen != nil {
		t.Fatal("back to the companion's own agy is no change")
	}
}
