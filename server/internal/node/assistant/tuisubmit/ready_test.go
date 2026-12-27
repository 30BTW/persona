package tuisubmit

import (
	"context"
	"testing"
	"time"

	"pgregory.net/rapid"
)

type recordingPane struct {
	keys [][]string
}

func (p *recordingPane) SendText(_ context.Context, _, _ string) error { return nil }

func (p *recordingPane) Keys(_ context.Context, _ string, keys ...string) error {
	p.keys = append(p.keys, append([]string(nil), keys...))
	return nil
}

func TestWaitTypeableResetsDraftGraceOnNonDraft(t *testing.T) {
	pane := &recordingPane{}
	// Sequence: initial draft, then 6 polls of a different refusal code (exceeding
	// the 40ms grace by >= 60ms), then a fresh draft on a single poll, then ready.
	codes := []string{
		"input_draft",
		"busy", "busy", "busy", "busy", "busy", "busy",
		"input_draft",
		"",
	}
	idx := 0
	check := func(context.Context) (string, error) {
		if idx >= len(codes) {
			return "", nil
		}
		c := codes[idx]
		idx++
		return c, nil
	}
	if err := waitTypeable(t.Context(), pane, "%1", check, 5*time.Second, 40*time.Millisecond, 10*time.Millisecond); err != nil {
		t.Fatalf("waitTypeable returned error: %v", err)
	}
	if len(pane.keys) != 0 {
		t.Fatalf("waitTypeable sent unexpected keys %v on a fresh draft after non-draft polls", pane.keys)
	}
}

func TestWaitTypeableDraftGraceProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		grace := time.Duration(rapid.IntRange(1, 5).Draw(rt, "graceSteps")) * 100 * time.Millisecond
		poll := 100 * time.Millisecond
		n := rapid.IntRange(1, 25).Draw(rt, "steps")
		codes := make([]string, n+1)
		for i := 0; i < n; i++ {
			codes[i] = rapid.SampledFrom([]string{"input_draft", "busy", "dialog", "permission"}).Draw(rt, "code")
		}
		codes[n] = ""

		// Compute expected Enter count under the contract: Enter fires only when
		// input_draft has held continuously for strictly more than grace since the
		// start of the current unbroken draft streak (or after a previous Enter).
		cur := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
		wantEnters := 0
		var streakStart time.Time
		simTime := cur
		for _, c := range codes {
			if c == "" {
				break
			}
			if c == "input_draft" {
				if streakStart.IsZero() {
					streakStart = simTime
				} else if simTime.Sub(streakStart) > grace {
					wantEnters++
					streakStart = time.Time{}
				}
			} else {
				streakStart = time.Time{}
			}
			simTime = simTime.Add(poll)
		}

		pane := &recordingPane{}
		idx := 0
		clock := cur
		err := waitTypeableWithClock(
			t.Context(),
			pane,
			"%1",
			func(context.Context) (string, error) {
				c := codes[idx]
				idx++
				return c, nil
			},
			time.Hour,
			grace,
			poll,
			func() time.Time { return clock },
			func(_ context.Context, d time.Duration) error {
				clock = clock.Add(d)
				return nil
			},
		)
		if err != nil {
			rt.Fatalf("waitTypeableWithClock failed: %v", err)
		}
		if len(pane.keys) != wantEnters {
			rt.Fatalf("enters = %d, want %d (grace=%v, codes=%v)", len(pane.keys), wantEnters, grace, codes)
		}
	})
}
