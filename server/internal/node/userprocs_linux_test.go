//go:build linux

package node

import (
	"github.com/nwverse/persona/server/internal/node/machineops"
	"runtime"
	"syscall"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
)

// BenchmarkScanProcesses is one 30 s discovery round on this machine's real /proc: the Claude scan
// walks, the Codex scan reuses the walk. cpu-ns/op is the thread's user+system CPU time, steadier
// than wall time on a loaded machine.
func BenchmarkScanProcesses(b *testing.B) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	b.ReportAllocs()
	start := threadCPU(b)
	for b.Loop() {
		hostproc.InvalidateProcSnapshot()
		machineops.ScanClaudeProcesses()
		scanCodexProcesses()
	}
	b.ReportMetric(float64(threadCPU(b)-start)/float64(b.N), "cpu-ns/op")
}

// threadCPU is the calling thread's user+system CPU time in nanoseconds.
func threadCPU(b *testing.B) int64 {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_THREAD, &ru); err != nil {
		b.Fatal(err)
	}
	return ru.Utime.Nano() + ru.Stime.Nano()
}
