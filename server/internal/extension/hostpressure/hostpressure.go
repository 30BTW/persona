// Package hostpressure grades how busy this machine's foreground is into one debounced tier, for background work
// that wants to step aside (docs/extensions/extensions.md, "Host pressure: host.pressure"). L0 is normal, L1 asks
// background work to slow down, L2 asks it to yield. The readings are the ones the Manager already uses to pace its
// own background work (#39089, #39183): active foreground knowledge requests, foreground database pool waiters and
// utilization, the pool's saturation and lock-contention counters, Linux PSI and the load average, plus the Go live
// heap as a fraction of the soft memory limit memguard sets.
//
// One Sampler per process reads them about once a second. Its result reaches two kinds of reader: the extensions,
// through the read-only host.pressure call the extension host answers by itself for every extension (no manifest
// scope), and processes on the same machine without credentials, through a small snapshot file in the runtime
// directory that is replaced atomically (snapshot.go). The shapes they read are in pressurewire. Nothing here holds
// user data: the readings are counts, percentages and ratios.
//
//persona:layer library
package hostpressure

import (
	"time"

	"github.com/nwverse/persona/server/internal/extension/hostpressure/pressurewire"
)

func tierAt(level int) pressurewire.Tier {
	switch level {
	case 1:
		return pressurewire.TierL1
	case 2:
		return pressurewire.TierL2
	default:
		return pressurewire.TierL0
	}
}

// stamp sets s's grade and sample time; the readings in s stay as they are.
func stamp(s pressurewire.Snapshot, at time.Time, level int, reasons []string, retry time.Duration) pressurewire.Snapshot {
	at = at.UTC()
	if reasons == nil {
		reasons = []string{}
	}
	s.Version, s.Tier, s.Reasons, s.RetryAfterMS = pressurewire.SnapshotVersion, tierAt(level), reasons, max(retry.Milliseconds(), 0)
	s.SampledAt, s.SampledAtUnix, s.SampledAtUnixMS = at.Format(time.RFC3339), at.Unix(), at.UnixMilli()
	return s
}

// Unavailable is the answer of a process that runs no sampler: L0, which never holds anyone back.
func Unavailable(at time.Time) pressurewire.Snapshot {
	return stamp(pressurewire.Snapshot{}, at, 0, []string{pressurewire.ReasonSamplerUnavailable}, 0)
}
