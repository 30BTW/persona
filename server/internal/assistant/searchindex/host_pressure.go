package searchindex

import (
	"context"
	"math"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// Host-pressure automatic backoff for background incremental chat search indexing.
// On Linux, the sampler reads /proc/pressure/io, /proc/pressure/memory, and /proc/meminfo
// and yields between incremental batches with exponential backoff when IO or memory reclaim
// pressure is elevated or available memory falls below a safety floor. Non-Linux hosts and
// unreadable proc files degrade cleanly to non-blocking pass-through. Set
// PERSONA_SEARCH_INDEX_PRESSURE_BACKOFF=0 to disable immediately without a rebuild.
const (
	EnvSearchIndexPressureBackoff = "PERSONA_SEARCH_INDEX_PRESSURE_BACKOFF"

	hostPressureIOSome10High  = 15.0 // /proc/pressure/io some avg10 (%)
	hostPressureIOFull10High  = 5.0  // /proc/pressure/io full avg10 (%)
	hostPressureMemSome10High = 15.0 // /proc/pressure/memory some avg10 (%)
	hostPressureMemFull10High = 5.0  // /proc/pressure/memory full avg10 (%)
	hostPressureMinAvailBytes = 512 << 20
	hostPressureMinAvailPct   = 10

	hostPressureSampleEvery = 2 * time.Second
	hostPressureBackoffMin  = 2 * time.Second
	hostPressureBackoffMax  = 30 * time.Second
	hostPressureLogEvery    = 30 * time.Second
)

type hostPressureSample struct {
	ioSome10      float64
	ioFull10      float64
	memSome10     float64
	memFull10     float64
	memTotalBytes uint64
	memAvailBytes uint64
	memAvailOK    bool
}

func (s hostPressureSample) highReason() (bool, string) {
	var reasons []string
	if s.ioSome10 >= hostPressureIOSome10High || s.ioFull10 >= hostPressureIOFull10High {
		reasons = append(reasons, "io_psi")
	}
	if s.memSome10 >= hostPressureMemSome10High || s.memFull10 >= hostPressureMemFull10High {
		reasons = append(reasons, "memory_psi")
	}
	// For the strict one-tenth threshold, divide total minus one to avoid overflow.
	if s.memAvailOK && (s.memAvailBytes < hostPressureMinAvailBytes ||
		(s.memTotalBytes > 0 && s.memAvailBytes <= (s.memTotalBytes-1)/(100/hostPressureMinAvailPct))) {
		reasons = append(reasons, "low_mem_available")
	}
	if len(reasons) == 0 {
		return false, ""
	}
	return true, strings.Join(reasons, "+")
}

// hostPressureBackoff holds cached host-pressure sampling, exponential backoff, and log-rate-limit state.
// All mutable fields are guarded by searchIndex.mu.
type hostPressureBackoff struct {
	readFile    func(string) ([]byte, error) // optional test override; nil reads Linux /proc on production stores
	sampledAt   time.Time
	lastSample  hostPressureSample
	lastHigh    bool
	lastReason  string
	backoff     time.Duration
	lastLogAt   time.Time
	loggedStart bool
}

func hostPressureEnabled() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(EnvSearchIndexPressureBackoff)))
	switch v {
	case "0", "false", "off", "no", "disabled":
		return false
	default:
		return true
	}
}

func readHostPressureSample(readFile func(string) ([]byte, error)) hostPressureSample {
	if readFile == nil {
		if runtime.GOOS != "linux" {
			return hostPressureSample{}
		}
		readFile = os.ReadFile
	}
	var s hostPressureSample
	if raw, err := readFile("/proc/pressure/io"); err == nil {
		s.ioSome10, s.ioFull10 = parseHostPSI(raw)
	}
	if raw, err := readFile("/proc/pressure/memory"); err == nil {
		s.memSome10, s.memFull10 = parseHostPSI(raw)
	}
	if raw, err := readFile("/proc/meminfo"); err == nil {
		s.memTotalBytes, s.memAvailBytes, s.memAvailOK = parseHostMeminfo(raw)
	}
	return s
}

func parseHostPSI(raw []byte) (some, full float64) {
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || (fields[0] != "some" && fields[0] != "full") {
			continue
		}
		for _, field := range fields[1:] {
			name, value, ok := strings.Cut(field, "=")
			if !ok || name != "avg10" {
				continue
			}
			n, err := strconv.ParseFloat(value, 64)
			if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || n < 0 || n > 100 {
				continue
			}
			if fields[0] == "some" {
				some = n
			} else {
				full = n
			}
		}
	}
	return some, full
}

func parseHostMeminfo(raw []byte) (totalBytes, availBytes uint64, availOK bool) {
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		key := fields[0]
		if key != "MemTotal:" && key != "MemAvailable:" {
			continue
		}
		kb, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil || kb > math.MaxUint64/1024 {
			continue
		}
		bytes := kb * 1024
		if key == "MemTotal:" {
			totalBytes = bytes
		} else {
			availBytes = bytes
			availOK = true
		}
	}
	return totalBytes, availBytes, availOK
}

// hostPressureReader returns the file reader to sample host pressure, or nil when sampling does not apply
// (non-Linux host or synthetic fake-store tests without an injected reader).
func (c *Component) hostPressureReader() func(string) ([]byte, error) {
	c.search.mu.Lock()
	override := c.search.hostPressure.readFile
	hasFakes := c.search.store != nil || c.search.fetch != nil
	c.search.mu.Unlock()
	if override != nil {
		return override
	}
	if runtime.GOOS != "linux" || hasFakes || c.host == nil {
		return nil
	}
	if _, ok := c.host.Store().(interface{ PoolStats() db.PoolStatsReport }); !ok {
		return nil
	}
	return os.ReadFile
}

// hostPressurePaused evaluates Linux host IO/memory pressure with sampling cache, exponential backoff,
// and rate-limited structured logging. It returns immediately when ctx is canceled or the env switch is off.
func (c *Component) hostPressurePaused(ctx context.Context) bool {
	if ctx.Err() != nil {
		return false
	}
	if !hostPressureEnabled() {
		c.resetHostPressureBackoff(false)
		return false
	}
	reader := c.hostPressureReader()
	if reader == nil {
		return false
	}

	// Read the clock after taking the snapshot so a racing publication cannot look like a clock rollback.
	c.search.mu.Lock()
	sampledAt, cachedHigh := c.search.hostPressure.sampledAt, c.search.hostPressure.lastHigh
	c.search.mu.Unlock()

	now := c.searchNow()
	if age := now.Sub(sampledAt); !sampledAt.IsZero() && age >= 0 && age < hostPressureSampleEvery {
		return cachedHigh
	}

	sample := readHostPressureSample(reader)
	high, reason := sample.highReason()

	var (
		shouldLogBackoff bool
		shouldLogResume  bool
		backoff          time.Duration
	)
	c.search.mu.Lock()
	hp := &c.search.hostPressure
	// Another sampler may have published while we read proc files without the lock.
	if hp.sampledAt != sampledAt {
		high = hp.lastHigh
		c.search.mu.Unlock()
		return high
	}
	hp.sampledAt = now
	hp.lastSample = sample
	hp.lastHigh = high
	hp.lastReason = reason
	if high {
		if hp.backoff <= 0 {
			hp.backoff = hostPressureBackoffMin
		} else {
			hp.backoff = min(hp.backoff*2, hostPressureBackoffMax)
		}
		backoff = hp.backoff
		if !hp.loggedStart || now.Sub(hp.lastLogAt) >= hostPressureLogEvery {
			hp.loggedStart = true
			hp.lastLogAt = now
			shouldLogBackoff = true
		}
	} else {
		if hp.backoff > 0 || hp.loggedStart {
			shouldLogResume = hp.loggedStart
			hp.backoff = 0
			hp.loggedStart = false
			hp.lastLogAt = time.Time{}
		}
	}
	c.search.mu.Unlock()

	if c.host != nil {
		if shouldLogBackoff {
			availMB := uint64(0)
			if sample.memAvailOK {
				availMB = sample.memAvailBytes / (1 << 20)
			}
			c.host.Logf(
				"assistant: search index: host pressure backoff active backoff=%s reason=%s io_some10=%.2f io_full10=%.2f mem_some10=%.2f mem_full10=%.2f mem_avail_mb=%d",
				backoff, reason, sample.ioSome10, sample.ioFull10, sample.memSome10, sample.memFull10, availMB,
			)
		} else if shouldLogResume {
			c.host.Logf("assistant: search index: host pressure cleared; resuming incremental indexing")
		}
	}
	return high
}

func (c *Component) resetHostPressureBackoff(logResume bool) {
	c.search.mu.Lock()
	hp := &c.search.hostPressure
	wasActive := hp.backoff > 0 || hp.loggedStart || hp.lastHigh
	hp.backoff = 0
	hp.lastHigh = false
	hp.lastReason = ""
	hp.sampledAt = time.Time{}
	hp.loggedStart = false
	hp.lastLogAt = time.Time{}
	c.search.mu.Unlock()
	if logResume && wasActive && c.host != nil {
		c.host.Logf("assistant: search index: host pressure cleared; resuming incremental indexing")
	}
}

func (c *Component) hostPressureActive() bool {
	if !hostPressureEnabled() {
		return false
	}
	c.search.mu.Lock()
	active := c.search.hostPressure.lastHigh && c.search.hostPressure.backoff > 0
	c.search.mu.Unlock()
	return active
}

func (c *Component) hostPressureBackoffDelay() time.Duration {
	if !hostPressureEnabled() {
		return 0
	}
	c.search.mu.Lock()
	d := c.search.hostPressure.backoff
	if !c.search.hostPressure.lastHigh {
		d = 0
	}
	c.search.mu.Unlock()
	return d
}
