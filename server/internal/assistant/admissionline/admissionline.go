// Package admissionline holds pure pieces of the execution-agent admission gate's lines (assistant/admission.go):
// OS-aware defaults (#22207), how a setting's value falls back to its default, how the swap line judges a reading
// (#16757, #18742), and how bytes read in a refusal. It moved out of the assistant root package unchanged, so the root
// stays within its ratchet (#23413; docs/server/architecture.md "The assistant root package").
//
//persona:layer library
package admissionline

import (
	"fmt"
	"math"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
)

const (
	// DefaultLoadPerCore refuses non-macOS starts when load1 exceeds cores times this (4 by default).
	DefaultLoadPerCore = 4.0
	// DefaultMaxSwapPercent is the swap line (#16757): a computer whose swap is at least this full while less than
	// 1/SwapFreeShare of its memory is available takes no new Agent.
	DefaultMaxSwapPercent = 80.0
	// SwapFreeShare: the swap line applies while available memory is under total / SwapFreeShare.
	SwapFreeShare = 4
	// DarwinSwapBudgetNum / DarwinSwapBudgetDen is the fraction of physical memory used as the swap
	// reference ceiling on macOS (2/5 = 40% of RAM, #18742). Unlike Linux's fixed swap partition, macOS creates and
	// reclaims /System/Volumes/VM/swapfile* dynamically in 1 GiB blocks right above swap_used, so swap_used / swap_total
	// stays above 80% during ordinary use and can even rise when swap drops. Scaling max_swap_percent against 2/5 of
	// physical RAM keeps the default 80% line at 32% of RAM (e.g. 5.1 GiB on 16 GiB, 11.5 GiB on 36 GiB), preserving
	// #16757's protection against heavy swapping while staying monotonic in swap_used.
	DarwinSwapBudgetNum = 2
	DarwinSwapBudgetDen = 5

	DefaultMinMemoryBytes       = int64(2) * 1024 * 1024 * 1024        // 2 GiB (non-macOS worker)
	DefaultHubMinMemoryBytes    = int64(2.5 * float64(1024*1024*1024)) // 2.5 GiB (non-macOS hub)
	DefaultDarwinMinMemoryBytes = int64(4) * 1024 * 1024 * 1024        // 4 GiB (macOS default, #22207)
)

// NormalizeOS returns a lowercase trimmed OS token ("darwin", "linux", "windows", or "").
func NormalizeOS(osName string) string {
	return strings.ToLower(strings.TrimSpace(osName))
}

// IsDarwin reports whether osName refers to macOS.
func IsDarwin(osName string) bool {
	return NormalizeOS(osName) == "darwin"
}

// EnforcesLoadGate reports whether the hard 1-minute load-per-core admission refusal applies on osName.
// macOS skips the hard 1-minute load refusal (#22207) because vm.loadavg spikes from background efficiency-core
// queues, indexing, and sleep/wake bursts even when CPU capacity and free memory are healthy; load per core remains
// a low-priority tie-breaker during automatic selection.
func EnforcesLoadGate(osName string) bool {
	return !IsDarwin(osName)
}

// ResolveMinMemoryBytes resolves the effective available-memory floor for one machine:
//   - per-machine override wins when positive;
//   - otherwise the hub machine uses hubMin when positive, falling back to 4 GiB on macOS or 2.5 GiB elsewhere;
//   - non-hub machines use globalMin when positive, falling back to 4 GiB on macOS or 2 GiB elsewhere.
func ResolveMinMemoryBytes(osName string, isHub bool, globalMin, hubMin, machineMin *int64) int64 {
	if machineMin != nil && *machineMin > 0 {
		return *machineMin
	}
	if isHub {
		if hubMin != nil && *hubMin > 0 {
			return *hubMin
		}
		if IsDarwin(osName) {
			return DefaultDarwinMinMemoryBytes
		}
		return DefaultHubMinMemoryBytes
	}
	if globalMin != nil && *globalMin > 0 {
		return *globalMin
	}
	if IsDarwin(osName) {
		return DefaultDarwinMinMemoryBytes
	}
	return DefaultMinMemoryBytes
}

// PositiveOr64 is *v when it is set and positive, def otherwise.
func PositiveOr64(v *int64, def int64) int64 {
	if v != nil && *v > 0 {
		return *v
	}
	return def
}

// PositiveOrInt is *v when it is set and positive, def otherwise.
func PositiveOrInt(v *int, def int) int {
	if v != nil && *v > 0 {
		return *v
	}
	return def
}

// PositiveOrFloat is *v when it is set and positive, def otherwise.
func PositiveOrFloat(v *float64, def float64) float64 {
	if v != nil && *v > 0 {
		return *v
	}
	return def
}

// PercentOr is v when it is a percentage in (0, 100], def otherwise.
func PercentOr(v *float64, def float64) float64 {
	if v != nil && *v > 0 && *v <= 100 {
		return *v
	}
	return def
}

// Swap evaluates the swap admission line (#16757, #18742) for a computer on os (lowercase) with available and
// memTotal bytes of memory and swapUsed of swapTotal bytes of swap: the refusal's i18n key and arguments, or "" when
// the line passes. Fixed-swap systems (Linux, Windows) compare swap_used against swap_total. On macOS, vm.swapusage
// reports dynamically allocated 1 GiB swapfiles whose total stays just above used, so swap_used is compared against
// maxSwap% of the RAM-based swap budget (2/5 of physical RAM, giving 32% of RAM at the default 80%). Both paths require
// available memory under a quarter of RAM and skip missing or out-of-range swap readings (swapTotal == 0).
func Swap(os string, available, memTotal, swapUsed, swapTotal int64, maxSwap float64) (string, i18n.Args) {
	if swapTotal <= 0 || available >= memTotal/SwapFreeShare {
		return "", nil
	}
	if os == "darwin" {
		if float64(swapUsed)*100*DarwinSwapBudgetDen <
			maxSwap*DarwinSwapBudgetNum*float64(memTotal) {
			return "", nil
		}
		limit := int64(math.Round(float64(memTotal) * DarwinSwapBudgetNum * maxSwap / (100 * DarwinSwapBudgetDen)))
		return "assistant-tasks.admission_swap_memory", i18n.Args{
			"used":      HumanBytes(swapUsed),
			"percent":   int(swapUsed * 100 / memTotal),
			"memory":    HumanBytes(memTotal),
			"limit":     HumanBytes(limit),
			"available": HumanBytes(available),
		}
	}
	if float64(swapUsed)*100 < maxSwap*float64(swapTotal) {
		return "", nil
	}
	return "assistant-tasks.admission_swap", i18n.Args{
		"percent":   int(swapUsed * 100 / swapTotal),
		"used":      HumanBytes(swapUsed),
		"total":     HumanBytes(swapTotal),
		"available": HumanBytes(available),
	}
}

// HumanBytes renders a byte size with binary units for the denial sentences; units are language-neutral.
func HumanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	value, symbol := float64(n), ""
	for _, s := range []string{"KiB", "MiB", "GiB", "TiB"} {
		value /= unit
		symbol = s
		if value < unit {
			break
		}
	}
	return fmt.Sprintf("%.1f %s", value, symbol)
}
