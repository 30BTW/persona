package hostpressure

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension/hostpressure/pressurewire"
)

var t0 = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func at(d time.Duration) time.Time { return t0.Add(d) }

// The raw grade uses the entry thresholds from L0 and the lower hold thresholds once the tier is that high.
func TestGradeEntryAndHoldBands(t *testing.T) {
	cases := []struct {
		name    string
		r       pressurewire.Snapshot
		current int
		want    int
		reason  string
	}{
		{"quiet", pressurewire.Snapshot{}, 0, 0, ""},
		{"io some enters L1", pressurewire.Snapshot{IOSomeAvg10: 15}, 0, 1, pressurewire.ReasonIOPSI},
		{"io some under L1 entry stays L0", pressurewire.Snapshot{IOSomeAvg10: 12}, 0, 0, ""},
		{"io some holds L1", pressurewire.Snapshot{IOSomeAvg10: 12}, 1, 1, pressurewire.ReasonIOPSI},
		{"io full enters L2", pressurewire.Snapshot{IOFullAvg10: 15}, 0, 2, pressurewire.ReasonIOPSI},
		{"io full holds L2", pressurewire.Snapshot{IOFullAvg10: 11}, 2, 2, pressurewire.ReasonIOPSI},
		{"io full under L2 hold falls to L1", pressurewire.Snapshot{IOFullAvg10: 9}, 2, 1, pressurewire.ReasonIOPSI},
		{"cpu psi L2", pressurewire.Snapshot{CPUSomeAvg10: 55}, 0, 2, pressurewire.ReasonCPUPSI},
		{"load L1", pressurewire.Snapshot{LoadPerCPU: 0.9}, 0, 1, pressurewire.ReasonLoad},
		{"load L2", pressurewire.Snapshot{LoadPerCPU: 1.6}, 0, 2, pressurewire.ReasonLoad},
		{"db util L2", pressurewire.Snapshot{DBFgUtilization: 0.9}, 0, 2, pressurewire.ReasonDBForegroundUtil},
		{"db util held L2", pressurewire.Snapshot{DBFgUtilization: 0.8}, 2, 2, pressurewire.ReasonDBForegroundUtil},
		{"db waiter L2", pressurewire.Snapshot{DBFgWaiting: 1}, 0, 2, pressurewire.ReasonDBForegroundWait},
		{"saturated with busy pool", pressurewire.Snapshot{DBSaturatedDelta: 1, DBFgUtilization: 0.76}, 0, 2, pressurewire.ReasonDBPoolSaturated},
		{"saturated alone is nothing", pressurewire.Snapshot{DBSaturatedDelta: 3}, 0, 0, ""},
		{"lock contention needs a busy pool", pressurewire.Snapshot{DBLockContentionDelta: 2, DBFgUtilization: 0.3}, 0, 0, ""},
		{"foreground activity caps at L1", pressurewire.Snapshot{ForegroundActive: 50}, 2, 1, pressurewire.ReasonForegroundActive},
		{"memory L1", pressurewire.Snapshot{ManagerMemRatio: 0.8}, 0, 1, pressurewire.ReasonMemorySoftLimit},
		{"memory L2", pressurewire.Snapshot{ManagerMemRatio: 0.95}, 0, 2, pressurewire.ReasonMemorySoftLimit},
		{"memory held L2", pressurewire.Snapshot{ManagerMemRatio: 0.86}, 2, 2, pressurewire.ReasonMemorySoftLimit},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, _, reasons := grade(c.r, c.current)
			if got != c.want {
				t.Fatalf("level = %d, want %d (reasons %v)", got, c.want, reasons)
			}
			if c.reason == "" && len(reasons) != 0 || c.reason != "" && !slices.Contains(reasons, c.reason) {
				t.Fatalf("reasons = %v, want %q", reasons, c.reason)
			}
		})
	}
}

// Reasons list every elevated signal, the highest tier's first; only a foreground pool waiter is immediate.
func TestGradeReasonsOrderAndImmediacy(t *testing.T) {
	level, immediate, reasons := grade(pressurewire.Snapshot{ForegroundActive: 1, IOFullAvg10: 20, LoadPerCPU: 0.9}, 0)
	if level != 2 || immediate {
		t.Fatalf("level %d immediate %v", level, immediate)
	}
	if want := []string{pressurewire.ReasonIOPSI, pressurewire.ReasonForegroundActive, pressurewire.ReasonLoad}; !slices.Equal(reasons, want) {
		t.Fatalf("reasons = %v, want %v", reasons, want)
	}
	if _, immediate, _ := grade(pressurewire.Snapshot{DBFgWaiting: 2}, 0); !immediate {
		t.Fatal("a foreground pool waiter must skip the debounce")
	}
}

// L0 -> L1 -> L2 needs consecutive samples, a waiter jumps straight to L2, and the tier falls only after its
// dwell time and consecutive cool samples.
func TestControllerDebounceHoldAndRecovery(t *testing.T) {
	c := newController(defaultPolicy())
	if s := c.observe(at(0), pressurewire.Snapshot{IOSomeAvg10: 20}); s.Tier != pressurewire.TierL0 {
		t.Fatalf("one elevated sample must not escalate: %s", s.Tier)
	}
	if s := c.observe(at(100*time.Millisecond), pressurewire.Snapshot{IOSomeAvg10: 20}); s.Tier != pressurewire.TierL0 {
		t.Fatalf("samples closer than the gap count once: %s", s.Tier)
	}
	s := c.observe(at(time.Second), pressurewire.Snapshot{IOSomeAvg10: 20})
	if s.Tier != pressurewire.TierL1 || !slices.Equal(s.Reasons, []string{pressurewire.ReasonIOPSI}) || s.RetryAfterMS < 2000 {
		t.Fatalf("second spaced sample: %+v", s)
	}
	// A blip down and back resets the escalation streak.
	c.observe(at(2*time.Second), pressurewire.Snapshot{IOFullAvg10: 20})
	c.observe(at(3*time.Second), pressurewire.Snapshot{IOSomeAvg10: 20})
	if s := c.observe(at(4*time.Second), pressurewire.Snapshot{IOFullAvg10: 20}); s.Tier != pressurewire.TierL1 {
		t.Fatalf("interrupted streak must not escalate: %s", s.Tier)
	}
	if s := c.observe(at(5*time.Second), pressurewire.Snapshot{IOFullAvg10: 20}); s.Tier != pressurewire.TierL2 {
		t.Fatalf("two spaced L2 samples: %s", s.Tier)
	}
	// Inside L2's dwell a quiet sample keeps L2.
	if s := c.observe(at(6*time.Second), pressurewire.Snapshot{}); s.Tier != pressurewire.TierL2 || s.RetryAfterMS < 5000 {
		t.Fatalf("within dwell: %+v", s)
	}
	// After the dwell, three spaced quiet samples bring it down; two do not.
	c.observe(at(21*time.Second), pressurewire.Snapshot{})
	if s := c.observe(at(22*time.Second), pressurewire.Snapshot{}); s.Tier != pressurewire.TierL2 {
		t.Fatalf("two quiet samples: %s", s.Tier)
	}
	s = c.observe(at(23*time.Second), pressurewire.Snapshot{})
	if s.Tier != pressurewire.TierL0 || len(s.Reasons) != 0 || s.Reasons == nil || s.RetryAfterMS != 0 {
		t.Fatalf("recovered: %+v", s)
	}
	// A foreground pool waiter skips the debounce.
	if s := c.observe(at(24*time.Second), pressurewire.Snapshot{DBFgWaiting: 1}); s.Tier != pressurewire.TierL2 || s.Reasons[0] != pressurewire.ReasonDBForegroundWait {
		t.Fatalf("waiter: %+v", s)
	}
}

// A value hovering between the hold and entry thresholds keeps the tier it reached instead of flapping.
func TestControllerHysteresisNoFlap(t *testing.T) {
	c := newController(defaultPolicy())
	c.observe(at(0), pressurewire.Snapshot{LoadPerCPU: 1.6})
	c.observe(at(time.Second), pressurewire.Snapshot{LoadPerCPU: 1.6})
	for i := 2; i < 60; i++ {
		v := 1.3
		if i%2 == 0 {
			v = 1.45
		}
		if s := c.observe(at(time.Duration(i)*time.Second), pressurewire.Snapshot{LoadPerCPU: v}); s.Tier != pressurewire.TierL2 {
			t.Fatalf("sample %d (%.2f): %s", i, v, s.Tier)
		}
	}
}

func TestRetryAfterIsCapped(t *testing.T) {
	p := defaultPolicy()
	p.holdL2 = time.Hour
	c := newController(p)
	s := c.observe(at(0), pressurewire.Snapshot{DBFgWaiting: 1})
	if s.Tier != pressurewire.TierL2 || s.RetryAfterMS != p.retryMost.Milliseconds() {
		t.Fatalf("%+v", s)
	}
}
