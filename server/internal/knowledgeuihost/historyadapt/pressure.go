package historyadapt

import (
	"context"
	"os"
	"runtime"
	"strconv"
	"strings"
)

// Graded infrastructure backpressure tiers for cooperative background yielding.
// Infrastructure pressure never stops the import permanently; it only stretches
// pacing (L1) or yields in bounded cancellable steps until host pressure recovers (L2).

// pressureSnapshot carries real infrastructure pressure indicators from the host
// (database foreground pool contention, interactive foreground request count)
// and/or local OS probes (Linux PSI IO/CPU stall averages and load average).
// Request latency from a single slow route is intentionally never included.
type pressureSnapshot struct {
	DBForegroundWaiting     int64   // acquires currently waiting on the foreground DB pool
	DBForegroundUtilization int     // 0-100 percentage of foreground DB pool acquired
	DBPoolSaturatedDelta    int64   // newly observed pool saturation events since previous sample
	DBLockContentionDelta   int64   // newly observed Postgres 55P03 lock-not-available events since previous sample
	ForegroundActive        int64   // active interactive foreground requests
	IOFullAvg10             float64 // Linux /proc/pressure/io full avg10 percentage (0-100)
	IOSomeAvg10             float64 // Linux /proc/pressure/io some avg10 percentage (0-100)
	CPUSomeAvg10            float64 // Linux /proc/pressure/cpu some avg10 percentage (0-100)
	LoadPerCPU              float64 // 1-minute load average divided by CPU count
}

// probeSystemPressure reads lightweight local OS pressure indicators from Linux
// procfs (/proc/pressure/io, /proc/pressure/cpu, /proc/loadavg). Missing or
// unreadable files degrade cleanly to zero (L0) on non-Linux or restricted hosts.
func probeSystemPressure(_ context.Context) pressureSnapshot {
	return probeSystemPressureFiles("/proc/pressure/io", "/proc/pressure/cpu", "/proc/loadavg", max(runtime.NumCPU(), 1))
}

func probeSystemPressureFiles(ioPath, cpuPath, loadPath string, numCPU int) pressureSnapshot {
	var snap pressureSnapshot
	if raw, err := os.ReadFile(ioPath); err == nil {
		snap.IOSomeAvg10, snap.IOFullAvg10 = parsePSIAvg10(raw)
	}
	if raw, err := os.ReadFile(cpuPath); err == nil {
		snap.CPUSomeAvg10, _ = parsePSIAvg10(raw)
	}
	if raw, err := os.ReadFile(loadPath); err == nil {
		if load1, ok := parseLoadAvg1(raw); ok && numCPU > 0 {
			snap.LoadPerCPU = load1 / float64(numCPU)
		}
	}
	return snap
}

// parsePSIAvg10 extracts the avg10 percentages from a Linux /proc/pressure/* file.
func parsePSIAvg10(raw []byte) (someAvg10, fullAvg10 float64) {
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		kind := fields[0]
		if kind != "some" && kind != "full" {
			continue
		}
		for _, field := range fields[1:] {
			val, ok := strings.CutPrefix(field, "avg10=")
			if !ok {
				continue
			}
			n, err := strconv.ParseFloat(val, 64)
			if err != nil || n < 0 {
				continue
			}
			if kind == "some" {
				someAvg10 = n
			} else {
				fullAvg10 = n
			}
			break
		}
	}
	return someAvg10, fullAvg10
}

// parseLoadAvg1 extracts the 1-minute load average from a Linux /proc/loadavg file.
func parseLoadAvg1(raw []byte) (float64, bool) {
	fields := strings.Fields(string(raw))
	if len(fields) == 0 {
		return 0, false
	}
	v, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || v < 0 {
		return 0, false
	}
	return v, true
}
