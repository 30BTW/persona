package hostpressure

import (
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension/hostpressure/pressurewire"
)

func fakeFiles(files map[string]string) func(string) ([]byte, error) {
	return func(name string) ([]byte, error) {
		if s, ok := files[name]; ok {
			return []byte(s), nil
		}
		return nil, errors.New("absent")
	}
}

// The sampler reads PSI, load and memory, turns the pool's cumulative counters into deltas and clamps bad values.
func TestSamplerReadsSourcesAndDeltas(t *testing.T) {
	fg := pressurewire.Foreground{Active: 1, DBUtilizationPercent: 140, DBSaturatedTotal: 10, DBLockNotAvailableTotal: 4}
	known := true
	s := newSampler(sources{
		foreground: func() (pressurewire.Foreground, bool) { return fg, known },
		readFile: fakeFiles(map[string]string{
			"/proc/pressure/io":  "some avg10=12.50 avg60=1.00 avg300=0.00 total=1\nfull avg10=3.25 avg60=0.00 avg300=0.00 total=1\n",
			"/proc/pressure/cpu": "some avg10=bad avg60=0 avg300=0 total=1\n",
			"/proc/loadavg":      "6.00 1.00 0.50 1/100 42\n",
		}),
		cpus:   4,
		memory: func() (uint64, uint64) { return 600, 1000 },
	})
	r := s.Sample(at(0))
	if r.IOSomeAvg10 != 12.5 || r.IOFullAvg10 != 3.25 || r.CPUSomeAvg10 != 0 || r.LoadPerCPU != 1.5 ||
		r.ManagerMemRatio != 0.6 || r.ManagerMemBytes != 600 || r.ManagerMemSoftLimitBytes != 1000 {
		t.Fatalf("readings %+v", r)
	}
	if !r.ForegroundKnown || r.ForegroundActive != 1 || r.DBFgUtilization != 1 || r.DBSaturatedDelta != 0 || r.DBLockContentionDelta != 0 {
		t.Fatalf("first sample has no deltas: %+v", r)
	}
	fg.DBSaturatedTotal, fg.DBLockNotAvailableTotal = 13, 3
	r = s.Sample(at(time.Second))
	if r.DBSaturatedDelta != 3 || r.DBLockContentionDelta != 0 {
		t.Fatalf("deltas %+v", r)
	}
	known = false
	if r = s.Sample(at(2 * time.Second)); r.ForegroundKnown || r.ForegroundActive != 0 {
		t.Fatalf("unknown foreground %+v", r)
	}
}

// Cgroup v2 PSI files describe the process's own cgroup, so they win over the host-wide /proc files; a missing
// cgroup file falls back to /proc for that signal alone.
func TestSamplerPrefersCgroupPSI(t *testing.T) {
	s := newSampler(sources{readFile: fakeFiles(map[string]string{
		"/sys/fs/cgroup/io.pressure":  "some avg10=45.00 avg60=0.00 avg300=0.00 total=1\nfull avg10=16.00 avg60=0.00 avg300=0.00 total=1\n",
		"/proc/pressure/io":           "some avg10=1.00 avg60=0.00 avg300=0.00 total=1\nfull avg10=0.50 avg60=0.00 avg300=0.00 total=1\n",
		"/sys/fs/cgroup/cpu.pressure": "some avg10=55.00 avg60=0.00 avg300=0.00 total=1\n",
		"/proc/pressure/cpu":          "some avg10=0.10 avg60=0.00 avg300=0.00 total=1\n",
	})})
	if r := s.Sample(at(0)); r.IOSomeAvg10 != 45 || r.IOFullAvg10 != 16 || r.CPUSomeAvg10 != 55 {
		t.Fatalf("cgroup readings must win: %+v", r)
	}
	s = newSampler(sources{readFile: fakeFiles(map[string]string{
		"/sys/fs/cgroup/io.pressure": "some avg10=45.00 avg60=0.00 avg300=0.00 total=1\n",
		"/proc/pressure/io":          "some avg10=1.00 avg60=0.00 avg300=0.00 total=1\n",
		"/proc/pressure/cpu":         "some avg10=7.50 avg60=0.00 avg300=0.00 total=1\n",
	})})
	if r := s.Sample(at(0)); r.IOSomeAvg10 != 45 || r.IOFullAvg10 != 0 || r.CPUSomeAvg10 != 7.5 {
		t.Fatalf("per-signal fallback: %+v", r)
	}
}

// Nothing to read is L0, and so is a process without a sampler.
func TestSamplerWithoutSourcesIsL0(t *testing.T) {
	s := newSampler(sources{})
	if c := s.Current(at(0)); c.Tier != pressurewire.TierL0 || len(c.Reasons) != 1 || c.Reasons[0] != pressurewire.ReasonSamplerUnavailable {
		t.Fatalf("before the first sample: %+v", c)
	}
	if c := s.Sample(at(0)); c.Tier != pressurewire.TierL0 || len(c.Reasons) != 0 || c.Version != pressurewire.SnapshotVersion {
		t.Fatalf("%+v", c)
	}
	if c := s.Current(at(time.Hour)); c.SampledAtUnix != at(0).Unix() {
		t.Fatalf("Current is the last sample: %+v", c)
	}
}

func TestInstallAndForegroundUndoOnlyTheirOwn(t *testing.T) {
	a, b := newSampler(sources{}), newSampler(sources{})
	b.Sample(at(0))
	undoA := Install(a)
	undoB := Install(b)
	undoA() // a is no longer installed: b stays
	if c := Current(at(time.Minute)); c.SampledAtUnix != at(0).Unix() {
		t.Fatalf("b must stay installed: %+v", c)
	}
	undoB()
	if c := Current(at(0)); c.Reasons[0] != pressurewire.ReasonSamplerUnavailable {
		t.Fatalf("nothing installed: %+v", c)
	}

	undo1 := ProvideForeground(func() pressurewire.Foreground { return pressurewire.Foreground{Active: 1} })
	undo2 := ProvideForeground(func() pressurewire.Foreground { return pressurewire.Foreground{Active: 2} })
	undo1()
	if fg, ok := readForeground(); !ok || fg.Active != 2 {
		t.Fatalf("second provider must stay: %+v %v", fg, ok)
	}
	undo2()
	if _, ok := readForeground(); ok {
		t.Fatal("no provider left")
	}
}

func TestParsersRejectMalformedValues(t *testing.T) {
	if some, full := parsePSI([]byte("some avg10=-1\nfull avg10=NaN\n")); some != 0 || full != 0 {
		t.Fatalf("%v %v", some, full)
	}
	if _, ok := parseLoad1([]byte("")); ok {
		t.Fatal("empty load")
	}
	if _, ok := parseLoad1([]byte("Inf 1 1")); ok {
		t.Fatal("infinite load")
	}
}
