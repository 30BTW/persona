// Package pressurewire is host pressure as the extension protocol and the local snapshot file carry it
// (docs/server/architecture.md "Contract packages"; docs/extensions/extensions.md, "Host pressure: host.pressure"):
// the answer of host.pressure, the content of the runtime directory's snapshot file, and the foreground reading a
// process registers for the sampler. Types and constants only; extension/hostpressure grades and writes them.
//
//persona:layer contract
package pressurewire

// Method is the extension protocol method that returns the current Snapshot.
const Method = "host.pressure"

// SnapshotName is the snapshot file's name in the runtime directory.
const SnapshotName = ".heavy-disk-pressure.json"

// SnapshotVersion is Snapshot.Version.
const SnapshotVersion = 1

// Tier is a pressure grade. The strings are the protocol's and the snapshot file's.
type Tier string

const (
	TierL0 Tier = "L0" // normal: background work runs at its own pace
	TierL1 Tier = "L1" // elevated: stretch the gaps between background steps
	TierL2 Tier = "L2" // high: yield, and look again after retry_after_ms
)

// Reasons are the stable strings a Snapshot's reasons hold, highest tier first. A reader may show or count them and
// must ignore one it does not know: a newer Manager may add reasons.
const (
	ReasonDBForegroundWait   = "db_fg_wait"          // a request is waiting for a foreground database connection
	ReasonDBForegroundUtil   = "db_fg_util"          // the foreground database pool is mostly in use
	ReasonDBPoolSaturated    = "db_pool_saturated"   // an acquire waited its whole budget since the previous sample
	ReasonDBLockContention   = "db_lock_contention"  // lock_timeout / NOWAIT refusals since the previous sample
	ReasonForegroundActive   = "fg_active"           // interactive knowledge requests are in flight
	ReasonIOPSI              = "io_psi"              // Linux IO pressure stall
	ReasonCPUPSI             = "cpu_psi"             // Linux CPU pressure stall
	ReasonLoad               = "load"                // load average per CPU
	ReasonMemorySoftLimit    = "mem_soft_limit"      // the live heap is close to the soft memory limit
	ReasonSamplerUnavailable = "sampler_unavailable" // no sampler runs in the process that answered (always L0)
)

// Snapshot is host.pressure's result and the snapshot file's content. Fields are only ever added. The readings are
// what the last sample saw; zero means the machine or process does not expose that signal (no PSI outside Linux, no
// database pool where there is none, no soft memory limit set). They hold counts and ratios only, no user data.
type Snapshot struct {
	Version         int      `json:"version"`
	Tier            Tier     `json:"tier"`
	Reasons         []string `json:"reasons"`        // never null; empty at L0
	RetryAfterMS    int64    `json:"retry_after_ms"` // 0 at L0: when looking again is worthwhile
	SampledAt       string   `json:"sampled_at"`     // RFC 3339, UTC
	SampledAtUnix   int64    `json:"sampled_at_unix"`
	SampledAtUnixMS int64    `json:"sampled_at_unix_ms"`

	ForegroundKnown          bool    `json:"foreground_known"`             // the foreground and database readings were read
	ForegroundActive         int64   `json:"foreground_active"`            // interactive knowledge requests in flight
	DBFgWaiting              int64   `json:"db_fg_waiting"`                // acquires waiting on the foreground pool now
	DBFgUtilization          float64 `json:"db_fg_utilization"`            // 0-1, acquired of the pool's maximum
	DBSaturatedDelta         int64   `json:"db_saturated_delta"`           // saturated acquires since the previous sample
	DBLockContentionDelta    int64   `json:"db_lock_contention_delta"`     // 55P03 refusals since the previous sample
	IOSomeAvg10              float64 `json:"io_some_avg10"`                // /proc/pressure/io some avg10, percent
	IOFullAvg10              float64 `json:"io_full_avg10"`                // /proc/pressure/io full avg10, percent
	CPUSomeAvg10             float64 `json:"cpu_some_avg10"`               // /proc/pressure/cpu some avg10, percent
	LoadPerCPU               float64 `json:"load_per_cpu"`                 // 1-minute load average / CPUs
	ManagerMemBytes          uint64  `json:"manager_mem_bytes"`            // the Manager's live Go heap
	ManagerMemSoftLimitBytes uint64  `json:"manager_mem_soft_limit_bytes"` // its soft memory limit (0: none)
	ManagerMemRatio          float64 `json:"manager_mem_ratio"`            // live heap / soft limit (0: no limit)
}

// Foreground is what a process's foreground provider reads: active interactive requests and the foreground database
// pool. The totals are cumulative counters; the sampler turns them into per-sample deltas.
type Foreground struct {
	Active                  int64
	DBWaiting               int64
	DBUtilizationPercent    int // 0-100
	DBSaturatedTotal        int64
	DBLockNotAvailableTotal int64
}
