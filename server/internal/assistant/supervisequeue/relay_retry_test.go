package supervisequeue

import (
	"testing"
	"time"
)

func TestRelayRetryDelay(t *testing.T) {
	const gap = 30 * time.Second
	var delay time.Duration
	for i, seconds := range []time.Duration{30, 60, 120, 240, 480, 960, 1800, 1800} {
		if delay = RelayRetryDelay(0, false, false, FailureLocal, gap, delay); delay != seconds*time.Second {
			t.Fatalf("local retry %d: delay %v", i+1, delay)
		}
	}
	if d := RelayRetryDelay(1, true, false, FailureLocal, gap, delay); d != gap {
		t.Fatalf("first permanent failure after local retries: delay %v", d)
	}
	if d := RelayRetryDelay(3, true, false, FailureLocal, gap, gap); d != 4*gap {
		t.Fatalf("third permanent failure: delay %v", d)
	}
	if d := RelayRetryDelay(0, false, true, FailureLocal, gap, 4*gap); d != gap {
		t.Fatalf("switch to local failure: delay %v", d)
	}
	if d := RelayRetryDelay(0, false, false, FailureBusy, gap, delay); d != 0 {
		t.Fatalf("busy inherited a local delay of %v", d)
	}
}
