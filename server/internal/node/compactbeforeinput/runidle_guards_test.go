package compactbeforeinput_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/compactbeforeinput"
	"pgregory.net/rapid"
)

func TestRunIdleRefusesManualAndReleaseCompaction(t *testing.T) {
	cases := []struct {
		name string
		view compactbeforeinput.View
	}{
		{"manual idle", fullView("claude").WithProcess(false, false, true, false, false)},
		{"manual busy", fullView("claude").WithProcess(true, false, true, false, false)},
		{"release idle", fullView("claude").WithProcess(false, false, false, true, false)},
		{"release busy", fullView("claude").WithProcess(true, false, false, true, false)},
		{"release write-blocked", fullView("claude").WithProcess(false, false, false, true, true)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeGate()
			f.idleWait = 20 * time.Millisecond
			f.view = tc.view
			err := compactbeforeinput.RunIdle(context.Background(), f, f, "sess-1", idleInput())
			if err == nil {
				t.Fatalf("%s: expected compacting refusal, got nil (claims=%d starts=%d)", tc.name, f.claimCount, f.startCount)
			}
			r := f.lastRefusal(t)
			if r.code != assistantwire.CodeConversationCompacting {
				t.Fatalf("%s: code = %q, want %q", tc.name, r.code, assistantwire.CodeConversationCompacting)
			}
			if f.claimCount != 0 || f.startCount != 0 {
				t.Fatalf("%s: claimed=%d started=%d, want 0 while compaction already in progress", tc.name, f.claimCount, f.startCount)
			}
		})
	}
}

func TestRunIdleSkipsWhenTurnBusyWithoutBusyFlag(t *testing.T) {
	cases := []struct {
		name string
		view compactbeforeinput.View
	}{
		{"write blocked", fullView("claude").WithProcess(false, false, false, false, true)},
		{"active turn id", fullView("claude").WithTurn("turn-active", 0)},
		{"pending asks", fullView("claude").WithTurn("", 2)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeGate()
			f.idleWait = 20 * time.Millisecond
			f.view = tc.view
			if err := compactbeforeinput.RunIdle(context.Background(), f, f, "sess-1", idleInput()); err != nil {
				t.Fatalf("%s: unexpected error %v", tc.name, err)
			}
			if f.claimCount != 0 || f.startCount != 0 {
				t.Fatalf("%s: claimed=%d started=%d, want 0 while turn is active", tc.name, f.claimCount, f.startCount)
			}
		})
	}
}

func TestRunIdlePreCanceledContextDoesNotClaimOrStart(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f := newFakeGate()
	f.idleWait = 20 * time.Millisecond
	err := compactbeforeinput.RunIdle(ctx, f, f, "sess-1", idleInput())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if f.claimCount != 0 || f.startCount != 0 {
		t.Fatalf("claimed=%d started=%d on pre-canceled ctx, want 0", f.claimCount, f.startCount)
	}
}

func TestRapidRunIdleProcessGuards(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		busy := rapid.Bool().Draw(rt, "busy")
		compacting := rapid.Bool().Draw(rt, "compacting")
		manual := rapid.Bool().Draw(rt, "manual")
		release := rapid.Bool().Draw(rt, "release")
		writeBlocked := rapid.Bool().Draw(rt, "writeBlocked")
		turnID := ""
		if rapid.Bool().Draw(rt, "hasTurnID") {
			turnID = "turn-1"
		}
		askCount := rapid.IntRange(0, 2).Draw(rt, "askCount")
		preCanceled := rapid.Bool().Draw(rt, "preCanceled")
		claimOK := rapid.Bool().Draw(rt, "claimOK")

		f := newFakeGate()
		f.idleWait = 10 * time.Millisecond
		f.claimOK = claimOK
		f.view = fullView("claude").
			WithProcess(busy, compacting, manual, release, writeBlocked).
			WithTurn(turnID, askCount)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		if preCanceled {
			cancel()
		}

		// When compaction starts in this model, release the flag immediately so the test does not sleep.
		done := make(chan error, 1)
		go func() {
			done <- compactbeforeinput.RunIdle(ctx, f, f, "sess-1", idleInput())
		}()

		hasCompaction := compacting || manual || release
		turnBusy := busy || writeBlocked || turnID != "" || askCount > 0

		if !hasCompaction && !turnBusy && !preCanceled && claimOK {
			select {
			case <-f.started:
				f.clearCompacting()
			case <-time.After(time.Second):
				rt.Fatal("expected StartCompaction call")
			}
		}

		var err error
		select {
		case err = <-done:
		case <-time.After(time.Second):
			rt.Fatal("RunIdle did not return")
		}

		switch {
		case hasCompaction:
			if err == nil || len(f.refusals) == 0 || f.refusals[len(f.refusals)-1].code != assistantwire.CodeConversationCompacting {
				rt.Fatalf("hasCompaction=true: err=%v refusals=%+v, want compacting refusal", err, f.refusals)
			}
			if f.claimCount != 0 || f.startCount != 0 {
				rt.Fatalf("hasCompaction=true: claims=%d starts=%d, want 0", f.claimCount, f.startCount)
			}
		case turnBusy:
			if err != nil {
				rt.Fatalf("turnBusy=true: err=%v, want nil", err)
			}
			if f.claimCount != 0 || f.startCount != 0 {
				rt.Fatalf("turnBusy=true: claims=%d starts=%d, want 0", f.claimCount, f.startCount)
			}
		case preCanceled:
			if !errors.Is(err, context.Canceled) {
				rt.Fatalf("preCanceled=true: err=%v, want context.Canceled", err)
			}
			if f.claimCount != 0 || f.startCount != 0 {
				rt.Fatalf("preCanceled=true: claims=%d starts=%d, want 0", f.claimCount, f.startCount)
			}
		case !claimOK:
			if err != nil {
				rt.Fatalf("claimOK=false: err=%v, want nil", err)
			}
			if f.claimCount != 1 || f.startCount != 0 {
				rt.Fatalf("claimOK=false: claims=%d starts=%d, want 1/0", f.claimCount, f.startCount)
			}
		default:
			if err != nil {
				rt.Fatalf("idle eligible: err=%v, want nil", err)
			}
			if f.claimCount != 1 || f.startCount != 1 || f.startOrigin != "auto" {
				rt.Fatalf("idle eligible: claims=%d starts=%d origin=%q, want 1/1/auto", f.claimCount, f.startCount, f.startOrigin)
			}
		}
	})
}
