package light

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestPaseoBridgeArgs(t *testing.T) {
	got := PaseoBridgeArgs("/pkg", "/data/persona/runtime.sock", "/data/persona/mcp.json", "/home/u/.paseo")
	want := []string{
		filepath.FromSlash("/pkg/paseo/bridge.mjs"),
		"--socket", "/data/persona/runtime.sock",
		"--paseo-home", "/home/u/.paseo",
		"--mcp-config", "/data/persona/mcp.json",
		"--allow-tools", strings.Join(compat.MCPAllowedToolNames(assistantwire.AgentOwnTools), ","),
	}
	if !slices.Equal(got, want) {
		t.Fatalf("PaseoBridgeArgs:\n got %q\nwant %q", got, want)
	}
}

func TestPaseoFailureAndExited(t *testing.T) {
	base := errors.New("exit status 1")
	withSaid := NewPaseoExited(base, "SyntaxError: bad export")
	if withSaid.Error() != "exited: exit status 1" {
		t.Fatalf("Error = %q", withSaid.Error())
	}
	if !errors.Is(withSaid, base) {
		t.Fatal("Unwrap did not preserve inner error")
	}
	if got := PaseoFailure(withSaid); got != "SyntaxError: bad export" {
		t.Fatalf("PaseoFailure(withSaid) = %q", got)
	}
	silent := NewPaseoExited(nil, "")
	if silent.Error() != "exited" {
		t.Fatalf("silent Error = %q", silent.Error())
	}
	if got := PaseoFailure(silent); got != "exited" {
		t.Fatalf("PaseoFailure(silent) = %q", got)
	}
	if got := PaseoFailure(errors.New("no Node.js found")); got != "no Node.js found" {
		t.Fatalf("PaseoFailure(other) = %q", got)
	}
}

func TestPaseoMonitorNoteAndTailBounds(t *testing.T) {
	clock := newFakeCompanionClock()
	mon := NewPaseoMonitor()
	mon.SetClock(clock.Now, clock.After)
	mon.SetConnectWait(30 * time.Second)

	if got := mon.Note(false); got != "" {
		t.Fatalf("inactive note = %q, want empty", got)
	}
	mon.SetStatus("no Node.js found")
	wantUnreachable := i18n.T(i18n.Default, "node-engine.paseo_unreachable", i18n.Args{"reason": "no Node.js found"})
	if got := mon.Note(true); got != wantUnreachable {
		t.Fatalf("status note = %q, want %q", got, wantUnreachable)
	}

	mon.MarkRunning(true)
	for i := range 60 {
		mon.AddLine(strings.Repeat("x", 1) + "-" + string(rune('a'+i%26)))
	}
	if mon.TailLen() != paseoBridgeTail {
		t.Fatalf("TailLen = %d, want %d", mon.TailLen(), paseoBridgeTail)
	}
	mon.AddLine("paseo: refused 4401")
	// Before connectWait, running bridge still surfaces previous status (or "" after Reset).
	mon.SetStatus("")
	if got := mon.Note(true); got != "" {
		t.Fatalf("before connectWait note = %q, want empty", got)
	}

	clock.Advance(30 * time.Second)
	wantWhy := i18n.T(i18n.Default, "node-engine.paseo_not_connected_why", i18n.Args{"reason": "paseo: refused 4401"})
	if got := mon.Note(true); got != wantWhy {
		t.Fatalf("after connectWait note = %q, want %q", got, wantWhy)
	}
	mon.ClearTail()
	wantSilent := i18n.T(i18n.Default, "node-engine.paseo_not_connected")
	if got := mon.Note(true); got != wantSilent {
		t.Fatalf("silent bridge note = %q, want %q", got, wantSilent)
	}
}

func TestPaseoMonitorLoopBackoffAndSteadyReset(t *testing.T) {
	clock := newFakeCompanionClock()
	mon := NewPaseoMonitor()
	mon.SetClock(clock.Now, clock.After)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	runs := 0
	mon.Loop(ctx, func(context.Context) error {
		runs++
		if runs == 8 {
			clock.Advance(6 * time.Minute)
		}
		if runs >= 10 {
			cancel()
		}
		return NewPaseoExited(errors.New("exit status 1"), "SyntaxError: boom")
	}, nil)

	waits := clock.Recorded()
	if len(waits) != 9 {
		t.Fatalf("got %d waits (%v), want 9", len(waits), waits)
	}
	if waits[0] != time.Second || waits[6] != time.Minute || slices.Max(waits) != time.Minute {
		t.Fatalf("waits %v, want 1s doubling capped at 1m", waits)
	}
	if waits[7] != time.Second || waits[8] != 2*time.Second {
		t.Fatalf("steady run did not reset backoff: %v", waits)
	}
}
