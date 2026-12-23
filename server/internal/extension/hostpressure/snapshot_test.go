package hostpressure

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension/hostpressure/pressurewire"
)

// checkSnapshotFile reads path the way a host script does and checks the file contract: a regular 0600 file that
// is no symlink, small, one compact JSON document with the declared field types.
func checkSnapshotFile(t *testing.T, path string) map[string]any {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !fi.Mode().IsRegular() || fi.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("mode %v: want a regular file", fi.Mode())
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Fatalf("perm %o, want 600", perm)
	}
	if fi.Size() == 0 || fi.Size() > MaxSnapshotBytes {
		t.Fatalf("size %d", fi.Size())
	}
	checkSingleLink(t, fi)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Count(raw, []byte("\n")) != 1 || !bytes.HasSuffix(raw, []byte("\n")) {
		t.Fatalf("want one compact line: %q", raw)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("not JSON: %v", err)
	}
	tier, ok := doc["tier"].(string)
	if !ok || tier != "L0" && tier != "L1" && tier != "L2" {
		t.Fatalf("tier %#v", doc["tier"])
	}
	reasons, ok := doc["reasons"].([]any)
	if !ok {
		t.Fatalf("reasons %#v", doc["reasons"])
	}
	for _, r := range reasons {
		if _, ok := r.(string); !ok {
			t.Fatalf("reason %#v", r)
		}
	}
	for _, key := range []string{"retry_after_ms", "sampled_at_unix", "sampled_at_unix_ms", "version"} {
		n, ok := doc[key].(float64) // a JSON number; a bool or a string fails here
		if !ok || n < 0 || n != math.Trunc(n) {
			t.Fatalf("%s = %#v: want a whole number", key, doc[key])
		}
	}
	at, ok := doc["sampled_at"].(string)
	if !ok || !strings.HasSuffix(at, "Z") {
		t.Fatalf("sampled_at %#v", doc["sampled_at"])
	}
	parsed, err := time.Parse(time.RFC3339, at)
	if err != nil || parsed.Unix() != int64(doc["sampled_at_unix"].(float64)) {
		t.Fatalf("sampled_at %q does not match sampled_at_unix %v (%v)", at, doc["sampled_at_unix"], err)
	}
	for _, key := range []string{"db_fg_utilization", "io_some_avg10", "io_full_avg10", "cpu_some_avg10", "load_per_cpu",
		"manager_mem_ratio", "foreground_active", "db_fg_waiting", "manager_mem_bytes", "manager_mem_soft_limit_bytes"} {
		if _, ok := doc[key].(float64); !ok {
			t.Fatalf("%s = %#v: want a number", key, doc[key])
		}
	}
	if _, ok := doc["foreground_known"].(bool); !ok {
		t.Fatalf("foreground_known %#v", doc["foreground_known"])
	}
	return doc
}

func noTemporaries(t *testing.T, dir string) {
	t.Helper()
	matches, _ := filepath.Glob(filepath.Join(dir, pressurewire.SnapshotName+".tmp-*"))
	if len(matches) != 0 {
		t.Fatalf("temporary files left: %v", matches)
	}
}

func TestWriteSnapshotContract(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, pressurewire.SnapshotName)
	c := newController(defaultPolicy())
	c.observe(at(0), pressurewire.Snapshot{DBFgWaiting: 1})
	snap := c.observe(at(time.Second), pressurewire.Snapshot{DBFgWaiting: 1, IOFullAvg10: 20})
	if err := writeSnapshot(path, snap); err != nil {
		t.Fatal(err)
	}
	doc := checkSnapshotFile(t, path)
	if doc["tier"] != "L2" || doc["retry_after_ms"].(float64) <= 0 || len(doc["reasons"].([]any)) != 2 {
		t.Fatalf("%v", doc)
	}
	if err := writeSnapshot(path, stamp(pressurewire.Snapshot{}, at(2*time.Second), 0, nil, 0)); err != nil {
		t.Fatal(err)
	}
	if doc := checkSnapshotFile(t, path); doc["tier"] != "L0" || len(doc["reasons"].([]any)) != 0 {
		t.Fatalf("%v", doc)
	}
	noTemporaries(t, dir)
}

// The target is replaced, never written through: a symlink planted at its name is replaced by a regular file and
// what it pointed to is untouched; a hard-linked target leaves the other name as it was.
func TestWriteSnapshotReplacesSymlinksAndHardLinks(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, pressurewire.SnapshotName)
	victim := filepath.Join(dir, "victim")
	if err := os.WriteFile(victim, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, path); err != nil {
		t.Skip("no symlinks here:", err)
	}
	if err := writeSnapshot(path, Unavailable(at(0))); err != nil {
		t.Fatal(err)
	}
	checkSnapshotFile(t, path)
	if b, _ := os.ReadFile(victim); string(b) != "keep" {
		t.Fatalf("symlink target written: %q", b)
	}
	alias := filepath.Join(dir, "alias")
	if err := os.Link(path, alias); err != nil {
		t.Skip("no hard links here:", err)
	}
	before, _ := os.ReadFile(alias)
	if err := writeSnapshot(path, stamp(pressurewire.Snapshot{}, at(time.Second), 1, []string{pressurewire.ReasonLoad}, time.Second)); err != nil {
		t.Fatal(err)
	}
	checkSnapshotFile(t, path) // single link again
	if after, _ := os.ReadFile(alias); !bytes.Equal(before, after) {
		t.Fatal("the other hard link changed")
	}
	noTemporaries(t, dir)
}

func TestWriteSnapshotRefusesOversizeAndKeepsThePrevious(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, pressurewire.SnapshotName)
	if err := writeSnapshot(path, Unavailable(at(0))); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(path)
	huge := make([]string, 0, 2000)
	for i := range 2000 {
		huge = append(huge, fmt.Sprintf("reason_%d", i))
	}
	if err := writeSnapshot(path, stamp(pressurewire.Snapshot{}, at(time.Second), 2, huge, 0)); err == nil {
		t.Fatal("an oversize document must not be written")
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
		t.Fatal("previous snapshot changed")
	}
	if err := writeSnapshot(filepath.Join(dir, "missing", pressurewire.SnapshotName), Unavailable(at(0))); err == nil {
		t.Fatal("a missing directory must fail")
	}
	noTemporaries(t, dir)
}

func TestSnapshotPath(t *testing.T) {
	abs := filepath.Join(t.TempDir(), "elsewhere.json")
	cases := []struct{ dir, override, want string }{
		{"/r", "", filepath.Join("/r", pressurewire.SnapshotName)},
		{"", "", ""},
		{"/r", "off", ""},
		{"/r", " OFF ", ""},
		{"/r", "0", ""},
		{"/r", "relative/path.json", ""},
		{"/r", abs, abs},
	}
	for _, c := range cases {
		if got := SnapshotPath(c.dir, c.override); got != c.want {
			t.Errorf("SnapshotPath(%q, %q) = %q, want %q", c.dir, c.override, got, c.want)
		}
	}
}

// harness runs Start with a fake clock, manual ticks and a step channel.
type harness struct {
	run     *Running
	ticks   chan time.Time
	steps   chan error
	clock   atomic.Int64 // milliseconds after t0
	logMu   sync.Mutex
	logs    []string
	stopped atomic.Bool
}

func startHarness(t *testing.T, ctx context.Context, o options) *harness {
	t.Helper()
	h := &harness{ticks: make(chan time.Time), steps: make(chan error, 16)}
	o.now = func() time.Time { return t0.Add(time.Duration(h.clock.Load()) * time.Millisecond) }
	o.ticks = h.ticks
	o.stepped = func(_ pressurewire.Snapshot, err error) {
		if h.stopped.Load() {
			t.Error("a step ran after Stop")
		}
		h.steps <- err
	}
	o.logf = func(f string, a ...any) {
		h.logMu.Lock()
		defer h.logMu.Unlock()
		h.logs = append(h.logs, fmt.Sprintf(f, a...))
	}
	if o.src == nil {
		o.src = &sources{}
	}
	h.run = start(ctx, o)
	t.Cleanup(h.stop)
	return h
}

func (h *harness) step(t *testing.T) error {
	t.Helper()
	h.clock.Add(SampleEvery.Milliseconds())
	h.ticks <- time.Time{}
	return <-h.steps
}

func (h *harness) stop() {
	h.run.Stop()
	h.stopped.Store(true)
}

// The running sampler replaces the file on every tick with a fresh timestamp no more than SampleEvery apart,
// answers Current while it runs, and Stop leaves no goroutine, no temporary file and no installed sampler.
func TestStartWritesFreshSnapshotsAndStopsCleanly(t *testing.T) {
	dir := t.TempDir()
	h := startHarness(t, context.Background(), options{runtimeDir: dir})
	if err := <-h.steps; err != nil { // the first sample is written at once
		t.Fatal(err)
	}
	path := filepath.Join(dir, pressurewire.SnapshotName)
	if h.run.Path() != path {
		t.Fatalf("path %q", h.run.Path())
	}
	last := checkSnapshotFile(t, path)["sampled_at_unix_ms"].(float64)
	for range 3 {
		if err := h.step(t); err != nil {
			t.Fatal(err)
		}
		ms := checkSnapshotFile(t, path)["sampled_at_unix_ms"].(float64)
		if gap := ms - last; gap <= 0 || gap > 2000 {
			t.Fatalf("refresh gap %v ms", gap)
		}
		last = ms
	}
	if c := Current(t0); c.SampledAtUnixMS != int64(last) {
		t.Fatalf("Current is not the running sampler's: %+v", c)
	}
	stale := filepath.Join(dir, tempPrefix(path)+"interrupted")
	if err := os.WriteFile(stale, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Another process's temporary file (a newer Manager mid-write during a cutover) is not this one's to remove.
	other := filepath.Join(dir, pressurewire.SnapshotName+".tmp-0-writing")
	if err := os.WriteFile(other, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.stop()
	h.run.Stop() // idempotent
	if _, err := os.Lstat(other); err != nil {
		t.Fatalf("another process's temporary file was removed: %v", err)
	}
	if err := os.Remove(other); err != nil {
		t.Fatal(err)
	}
	noTemporaries(t, dir)
	if c := Current(t0); len(c.Reasons) != 1 || c.Reasons[0] != pressurewire.ReasonSamplerUnavailable {
		t.Fatalf("still installed after Stop: %+v", c)
	}
	checkSnapshotFile(t, path) // the last complete file stays for readers to age out
}

func TestStartEndsWithItsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	h := startHarness(t, ctx, options{runtimeDir: t.TempDir()})
	<-h.steps
	cancel()
	<-h.run.done
	if c := Current(t0); c.Reasons[0] != pressurewire.ReasonSamplerUnavailable {
		t.Fatalf("still installed: %+v", c)
	}
}

func TestStartWithoutFile(t *testing.T) {
	dir := t.TempDir()
	h := startHarness(t, context.Background(), options{runtimeDir: dir, override: "off"})
	if err := <-h.steps; err != nil {
		t.Fatal(err)
	}
	if h.run.Path() != "" {
		t.Fatalf("path %q", h.run.Path())
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("files written: %v", entries)
	}
	if c := Current(t0); c.Tier != pressurewire.TierL0 || len(c.Reasons) != 0 {
		t.Fatalf("sampling goes on without a file: %+v", c)
	}
}

// A directory that cannot be written is logged once and again on recovery; sampling goes on.
func TestStartLogsWriteFailuresOnce(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "later")
	h := startHarness(t, context.Background(), options{runtimeDir: dir})
	if err := <-h.steps; err == nil {
		t.Fatal("want a failed write while the directory is missing")
	}
	if err := h.step(t); err == nil {
		t.Fatal("still missing")
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := h.step(t); err != nil {
		t.Fatal(err)
	}
	checkSnapshotFile(t, filepath.Join(dir, pressurewire.SnapshotName))
	h.logMu.Lock()
	defer h.logMu.Unlock()
	if len(h.logs) != 2 || !strings.Contains(h.logs[0], "not written") || !strings.Contains(h.logs[1], "written again") {
		t.Fatalf("logs %q", h.logs)
	}
}
