package hostpressure

import (
	"math"
	"os"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/extension/hostpressure/pressurewire"
)

// provider is one registered foreground source; its address identifies the registration.
type provider struct {
	read func() pressurewire.Foreground
}

var foreground atomic.Pointer[provider]

// ProvideForeground makes read the process's foreground source and returns the undo, which clears it only while it
// is still the one registered (a later registration wins and is not undone by an earlier one's undo).
func ProvideForeground(read func() pressurewire.Foreground) (undo func()) {
	p := &provider{read: read}
	foreground.Store(p)
	return func() { foreground.CompareAndSwap(p, nil) }
}

func readForeground() (pressurewire.Foreground, bool) {
	if p := foreground.Load(); p != nil && p.read != nil {
		return p.read(), true
	}
	return pressurewire.Foreground{}, false
}

// sources are where a Sampler reads. The zero value reads nothing; localSources reads this process and machine.
type sources struct {
	foreground func() (pressurewire.Foreground, bool)
	cpus       int

	// readFile reads the Linux PSI files (/sys/fs/cgroup/{cpu,io}.pressure, /proc/pressure/{io,cpu}) and /proc/loadavg.
	readFile func(string) ([]byte, error)

	// memory is the live heap and the soft memory limit in bytes (limit 0: none).
	memory func() (live, limit uint64)
}

// localSources reads the registered foreground provider, Linux procfs (missing files read as zero elsewhere) and
// the Go runtime's live heap against the soft memory limit memguard sets.
func localSources() sources {
	return sources{foreground: readForeground, readFile: os.ReadFile, cpus: max(runtime.NumCPU(), 1), memory: runtimeMemory}
}

const liveHeapMetric = "/gc/heap/live:bytes"

func runtimeMemory() (live, limit uint64) {
	sample := []metrics.Sample{{Name: liveHeapMetric}}
	metrics.Read(sample)
	if sample[0].Value.Kind() == metrics.KindUint64 {
		live = sample[0].Value.Uint64()
	}
	if l := debug.SetMemoryLimit(-1); l > 0 && l != math.MaxInt64 {
		limit = uint64(l)
	}
	return live, limit
}

// Sampler grades samples through one controller and keeps the latest snapshot. Safe for concurrent use.
type Sampler struct {
	src sources

	mu        sync.Mutex
	ctrl      *controller
	last      pressurewire.Snapshot
	sampled   bool
	prevSat   int64
	prevLock  int64
	prevKnown bool
}

// NewSampler makes a sampler at L0 that reads this process and machine: the registered foreground provider, Linux
// procfs and the Go runtime.
func NewSampler() *Sampler { return newSampler(localSources()) }

func newSampler(src sources) *Sampler {
	return &Sampler{src: src, ctrl: newController(defaultPolicy())}
}

// Sample reads every source once at now and returns the debounced snapshot.
func (s *Sampler) Sample(now time.Time) pressurewire.Snapshot {
	r := s.read()
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.fgKnown {
		if s.prevKnown {
			r.snap.DBSaturatedDelta = max(r.satTotal-s.prevSat, 0)
			r.snap.DBLockContentionDelta = max(r.lockTotal-s.prevLock, 0)
		}
		s.prevSat, s.prevLock, s.prevKnown = r.satTotal, r.lockTotal, true
	} else {
		s.prevKnown = false
	}
	s.last, s.sampled = s.ctrl.observe(now, r.snap), true
	return s.lastCopy()
}

// lastCopy is the latest snapshot with reasons of its own, so a caller that changes them changes no other answer.
// s.mu is held.
func (s *Sampler) lastCopy() pressurewire.Snapshot {
	out := s.last
	out.Reasons = slices.Clone(s.last.Reasons)
	return out
}

// Current is the latest snapshot, or Unavailable at now before the first sample.
func (s *Sampler) Current(now time.Time) pressurewire.Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.sampled {
		return Unavailable(now)
	}
	return s.lastCopy()
}

// reading is one sample's readings (snap's tier and time are not set yet) and the pool's cumulative counters.
type reading struct {
	snap                pressurewire.Snapshot
	fgKnown             bool
	satTotal, lockTotal int64
}

// PSI paths, most specific first. Inside a container with its own cgroup namespace /sys/fs/cgroup is the
// container's cgroup, so cpu.pressure and io.pressure grade its share of the machine rather than the whole host's;
// /proc/pressure/* is host-wide and is the fallback when the cgroup files are absent (cgroup v1) or unreadable.
const (
	cgroupIOPressure  = "/sys/fs/cgroup/io.pressure"
	cgroupCPUPressure = "/sys/fs/cgroup/cpu.pressure"
	procIOPressure    = "/proc/pressure/io"
	procCPUPressure   = "/proc/pressure/cpu"
)

// readFirst reads the first readable file of paths.
func (s *Sampler) readFirst(paths ...string) ([]byte, bool) {
	for _, p := range paths {
		if raw, err := s.src.readFile(p); err == nil {
			return raw, true
		}
	}
	return nil, false
}

func (s *Sampler) read() reading {
	var out reading
	if s.src.foreground != nil {
		if fg, ok := s.src.foreground(); ok {
			out.fgKnown = true
			out.snap.ForegroundKnown = true
			out.snap.ForegroundActive = max(fg.Active, 0)
			out.snap.DBFgWaiting = max(fg.DBWaiting, 0)
			out.snap.DBFgUtilization = float64(min(max(fg.DBUtilizationPercent, 0), 100)) / 100
			out.satTotal, out.lockTotal = fg.DBSaturatedTotal, fg.DBLockNotAvailableTotal
		}
	}
	if s.src.readFile != nil {
		if raw, ok := s.readFirst(cgroupIOPressure, procIOPressure); ok {
			out.snap.IOSomeAvg10, out.snap.IOFullAvg10 = parsePSI(raw)
		}
		if raw, ok := s.readFirst(cgroupCPUPressure, procCPUPressure); ok {
			out.snap.CPUSomeAvg10, _ = parsePSI(raw)
		}
		if raw, err := s.src.readFile("/proc/loadavg"); err == nil && s.src.cpus > 0 {
			if load, ok := parseLoad1(raw); ok {
				out.snap.LoadPerCPU = round3(load / float64(s.src.cpus))
			}
		}
	}
	if s.src.memory != nil {
		live, limit := s.src.memory()
		out.snap.ManagerMemBytes, out.snap.ManagerMemSoftLimitBytes = live, limit
		if limit > 0 {
			out.snap.ManagerMemRatio = round3(float64(live) / float64(limit))
		}
	}
	return out
}

func round3(v float64) float64 { return math.Round(v*1000) / 1000 }

// parsePSI reads the avg10 percentages of a Linux PSI file. Malformed or negative values read as zero.
func parsePSI(raw []byte) (some, full float64) {
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "some" && fields[0] != "full" {
			continue
		}
		for _, f := range fields[1:] {
			v, ok := strings.CutPrefix(f, "avg10=")
			if !ok {
				continue
			}
			n, err := strconv.ParseFloat(v, 64)
			if err != nil || n < 0 || math.IsNaN(n) || math.IsInf(n, 0) {
				break
			}
			if fields[0] == "some" {
				some = n
			} else {
				full = n
			}
			break
		}
	}
	return some, full
}

// parseLoad1 reads the 1-minute load average of /proc/loadavg.
func parseLoad1(raw []byte) (float64, bool) {
	fields := strings.Fields(string(raw))
	if len(fields) == 0 {
		return 0, false
	}
	v, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	return v, true
}

// installed is the process's running sampler, read by the extension host's host.pressure.
var installed atomic.Pointer[Sampler]

// Install makes s the process's sampler and returns the undo (which clears it only while s is still installed).
func Install(s *Sampler) (undo func()) {
	installed.Store(s)
	return func() { installed.CompareAndSwap(s, nil) }
}

// Current is the installed sampler's latest snapshot, or Unavailable when none runs in this process.
func Current(now time.Time) pressurewire.Snapshot {
	if s := installed.Load(); s != nil {
		return s.Current(now)
	}
	return Unavailable(now)
}
