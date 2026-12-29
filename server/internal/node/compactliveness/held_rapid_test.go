package compactliveness

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"pgregory.net/rapid"
)

func TestClassifyError(t *testing.T) {
	if ClassifyError(ErrTurnActive) != ClassHoldTurn {
		t.Fatal("ErrTurnActive must classify as ClassHoldTurn")
	}
	if ClassifyError(NewConfirmedQuitError(nil)) != ClassQuit {
		t.Fatal("ConfirmedQuitError must classify as ClassQuit")
	}
	if ClassifyError(errors.New("no compaction record within 10m0s")) != ClassOther {
		t.Fatal("generic error must classify as ClassOther")
	}
}

// TestRapidHeldSendStateMachine models arbitrary sequences of wait-turn-end and
// compaction/delivery transitions (retries on ErrTurnActive, terminal failures,
// cancellations, and eventual delivery) and verifies RunHeldSend + CompactDeliveryEvent
// never emit a false Delivered=true, retry indefinitely on non-turn-active errors,
// or drop failure reasons.
func TestRapidHeldSendStateMachine(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		steps := rapid.IntRange(1, 20).Draw(t, "steps")
		type step struct {
			waitErr    string // "", "stopped", "timeout"
			attemptErr string // "", "turn_active", "compact_failed", "quit"
		}
		plan := make([]step, steps)
		for i := range plan {
			plan[i] = step{
				waitErr:    rapid.SampledFrom([]string{"", "", "", "stopped", "timeout"}).Draw(t, "waitErr"),
				attemptErr: rapid.SampledFrom([]string{"", "turn_active", "turn_active", "compact_failed", "quit"}).Draw(t, "attemptErr"),
			}
		}

		var idx int
		var retries int
		var attemptCalls int
		waitFn := func(context.Context) error {
			if idx >= len(plan) {
				return errors.New("exhausted")
			}
			switch plan[idx].waitErr {
			case "stopped":
				return errors.New("the agent stopped before its turn ended")
			case "timeout":
				return errors.New("its turn did not end")
			default:
				return nil
			}
		}
		attemptFn := func(context.Context) error {
			attemptCalls++
			s := plan[idx]
			idx++
			switch s.attemptErr {
			case "turn_active":
				return ErrTurnActive
			case "compact_failed":
				return errors.New("no compaction record within 10m0s")
			case "quit":
				return NewConfirmedQuitError(errors.New("agent quit"))
			default:
				return nil
			}
		}

		// Compute the expected outcome from the reference model.
		var wantErr bool
		var wantDelivered bool
		var wantRetries int
		var wantAttempts int
		for i := 0; i < len(plan); i++ {
			if plan[i].waitErr != "" {
				wantErr = true
				break
			}
			wantAttempts++
			if plan[i].attemptErr == "" {
				wantDelivered = true
				break
			}
			if plan[i].attemptErr != "turn_active" {
				wantErr = true
				break
			}
			wantRetries++
			if i == len(plan)-1 {
				// Next waitFn sees idx == len(plan) -> "exhausted".
				wantErr = true
			}
		}

		err := RunHeldSend(context.Background(), waitFn, attemptFn, func() { retries++ })
		if (err != nil) != wantErr {
			t.Fatalf("err=%v, wantErr=%v (plan=%+v)", err, wantErr, plan)
		}
		if retries != wantRetries {
			t.Fatalf("retries=%d, want=%d (plan=%+v)", retries, wantRetries, plan)
		}
		if attemptCalls != wantAttempts {
			t.Fatalf("attempts=%d, want=%d (plan=%+v)", attemptCalls, wantAttempts, plan)
		}

		ev := CompactDeliveryEvent("sess-1", "msg-1", err)
		if ev.SessionID != nodeproto.CompactSessionID("sess-1") || ev.ClientMsgID != nodeproto.CompactClientMsgID("msg-1") {
			t.Fatalf("unexpected IDs in event: %+v", ev)
		}
		if ev.Delivered != wantDelivered {
			t.Fatalf("Delivered=%v, want=%v (err=%v)", ev.Delivered, wantDelivered, err)
		}
		if !wantDelivered && ev.Error == "" {
			t.Fatalf("failed event missing Error: %+v", ev)
		}
		if wantDelivered && ev.Error != "" {
			t.Fatalf("delivered event carried unexpected Error: %+v", ev)
		}
	})
}

// TestRapidWaitTurnEndTransitions models consecutive live/missing/busy/collision
// probes and verifies WaitTurnEnd's gone-tick debounce reset and clean return on
// idle+no-collision.
func TestRapidWaitTurnEndTransitions(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		goneTicks := rapid.IntRange(1, 5).Draw(rt, "goneTicks")
		type probeStep struct {
			live      bool
			busy      bool
			collision bool
		}
		n := rapid.IntRange(1, 25).Draw(rt, "steps")
		seq := make([]probeStep, n)
		for i := range seq {
			seq[i] = probeStep{
				live:      rapid.Bool().Draw(rt, "live"),
				busy:      rapid.Bool().Draw(rt, "busy"),
				collision: rapid.Bool().Draw(rt, "collision"),
			}
		}

		// Reference model.
		missing := 0
		wantResult := "timeout"
		for _, s := range seq {
			if !s.live {
				missing++
				if missing >= goneTicks {
					wantResult = "stopped"
					break
				}
				continue
			}
			missing = 0
			if !s.busy && !s.collision {
				wantResult = "ok"
				break
			}
		}

		synctest.Test(t, func(t *testing.T) {
			i := 0
			poll := 10 * time.Millisecond
			turnWait := time.Duration(len(seq)-1)*poll + 5*time.Millisecond
			if len(seq) == 1 {
				turnWait = 5 * time.Millisecond
			}
			err := WaitTurnEnd(t.Context(), poll, turnWait, goneTicks, func(context.Context) (bool, bool, bool) {
				if i >= len(seq) {
					return true, true, false
				}
				s := seq[i]
				i++
				return s.busy, s.live, s.collision
			})
			switch wantResult {
			case "ok":
				if err != nil {
					t.Fatalf("WaitTurnEnd=%v, want nil (goneTicks=%d seq=%+v)", err, goneTicks, seq)
				}
			case "stopped":
				if err == nil || !strings.Contains(err.Error(), "stopped before its turn ended") {
					t.Fatalf("WaitTurnEnd=%v, want stopped error (goneTicks=%d seq=%+v)", err, goneTicks, seq)
				}
			case "timeout":
				if err == nil || !strings.Contains(err.Error(), "did not end within") {
					t.Fatalf("WaitTurnEnd=%v, want timeout error (goneTicks=%d seq=%+v)", err, goneTicks, seq)
				}
			}
		})
	})
}

func TestClaudeRolloutFreshAndRecentlyCompacted(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	if !ClaudeRolloutFresh(true, false, now.Add(-30*time.Second), now, time.Minute) {
		t.Fatal("expected open turn within window to be fresh")
	}
	if ClaudeRolloutFresh(true, true, now.Add(-10*time.Second), now, time.Minute) {
		t.Fatal("closed turn must not be fresh")
	}
	if !ClaudeRecentlyCompacted("", -1, true, time.Time{}, now, ClaudeRecentCompactWindow) {
		t.Fatal("contextCompacted=true should count as recently compacted")
	}
	if ClaudeRecentlyCompacted("", -1, false, now.Add(-3*time.Minute), now, ClaudeRecentCompactWindow) {
		t.Fatal("stale compact timestamp must not count as recent")
	}
	if !SupportsNativeCompaction("claude") || SupportsNativeCompaction("codex") {
		t.Fatal("unexpected native compaction support")
	}
	if !ProbeRuntimeTurnCollision(t.Context(), "claude", false, false, false, func(context.Context) bool { return true }, nil) {
		t.Fatal("expected claude screen signal to count as turn collision")
	}
	if ProbeRuntimeTurnCollision(t.Context(), "codex", false, false, false, nil, func(context.Context) (bool, bool) { return true, true }) {
		t.Fatal("active codex compaction should not count as turn collision")
	}
	if obs := ObserveRuntimeLiveness(t.Context(), "claude", false, func(context.Context) (bool, bool) { return false, true }, nil); NewTracker(1).Observe(obs) {
		t.Fatal("expected claude live evidence to prevent confirmed gone")
	}
}
