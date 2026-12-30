package resident

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/sessionhost"
)

// The test process stands in for a live child. No runner metadata or
// sockets exist on disk, so no process can receive a signal. A valid
// receipt reaches the missing runner, and cleanup must still await exit.
func TestCompanionInventoryModel(t *testing.T) {
	transfer := CompanionTransfer{DataDir: t.TempDir()}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	pid, runner := os.Getpid(), os.Getppid()
	host := osproc.Identify(runner).Start
	start := osproc.Identify(pid).Start
	legacy := "ticks:" + strings.TrimPrefix(start, "linux:")
	events := rapid.SampledFrom([]string{"legacy", "canonical", "expire", "lose PID", "lose mark", "lose inventory", "restore", "reuse PID"})
	rapid.Check(t, func(rt *rapid.T) {
		rec := companionRecord{Conv: "test", Runtime: "agy", RunnerPID: runner, RunnerStart: host, ChildPID: pid, ChildStart: start,
			Slot: &SlotReceipt{Version: 1, At: time.Now()}}
		full := sessionhost.Hosted{Conv: "test", Runtime: rec.Runtime, HostPID: runner, HostStart: host, ChildPID: pid, ChildStart: start}
		entry := full
		accounted, fresh := true, true
		for _, event := range rapid.SliceOfN(events, 1, 12).Draw(rt, "events") {
			switch event {
			case "legacy":
				rec.ChildStart = legacy
			case "canonical":
				rec.ChildStart = start
			case "expire":
				rec.Slot.At = time.Now().Add(-time.Minute)
				fresh = false
			case "lose PID":
				entry.ChildPID = 0
				accounted = false
			case "lose mark":
				entry.ChildStart = ""
				accounted = false
			case "reuse PID":
				entry.ChildStart = "linux:0"
				accounted = false
			case "lose inventory":
				entry = sessionhost.Hosted{Conv: full.Conv}
				accounted = false
			case "restore":
				entry, accounted = full, true
			}
			err := transfer.adopt(t.Context(), entry, rec, nil)
			if err == nil || errors.Is(err, os.ErrNotExist) != (accounted && fresh) {
				rt.Fatalf("after %s: accounted=%v fresh=%v adopt=%v", event, accounted, fresh, err)
			}
			err = transfer.cleanup(ctx, entry, rec)
			var pending *pendingExit
			if accounted {
				if !errors.Is(err, context.Canceled) {
					rt.Fatalf("after %s: expected to wait for child exit, got %v", event, err)
				}
			} else if !errors.As(err, &pending) || pending.exited() {
				rt.Fatalf("after %s: lost evidence of live child: %v", event, err)
			}
		}
	})
}
