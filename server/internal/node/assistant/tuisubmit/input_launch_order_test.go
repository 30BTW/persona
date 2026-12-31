//go:build unix

package tuisubmit

import (
	"crypto/sha256"
	"os"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestSameLaunchEarlierReadOrder(t *testing.T) {
	f := newInputFixture(t)
	now := time.Now()
	a := f.timedFor("first", "A", now.Add(time.Hour), now)
	f.queue(a, false)
	f.takeBack("A")
	f.want(f.recover(true), "cancelled A")
	f.reports("cancelled A")
	again := resend(t, a, now)
	if err := AcceptBridgeInput(f.journal, again, "second"); err != nil {
		t.Fatal(err)
	}
	f.queue(again, false)
	f.timedFor("second", "B", now.Add(time.Second), time.Time{})
	f.read("A")
	f.want(f.recover(true), "replay B, read A")
}

// No resend has moved the original attempt into Earlier yet.
func TestLateReadBeforeResend(t *testing.T) {
	f := newInputFixture(t)
	now := time.Now()
	f.queue(f.timedFor("first", "A", now.Add(time.Hour), now), false)
	f.takeBack("A")
	f.want(f.recover(true), "cancelled A")
	f.reports("cancelled A")
	f.timedFor("second", "B", now, time.Time{})
	f.read("A")
	f.want(f.recover(true), "replay B, read A")
}

// Simulate a fresh node process keeping the same bridge launch.
func forgetInputClock(path string) {
	slot := &inputClocks[sha256.Sum256([]byte(path))[0]%64]
	slot.Lock()
	defer slot.Unlock()
	if slot.path == path {
		slot.path, slot.launch, slot.last = "", "", time.Time{}
	}
}

func lateReadLaunch(t *testing.T, state, launch string, step time.Duration, queued bool) string {
	t.Helper()
	f := newInputFixture(t)
	now := time.Now()
	a := f.timedFor("first", "A", now, now)
	f.queue(a, false)
	switch state {
	case "cancelled":
		f.takeBack("A")
		f.want(f.recover(true), "cancelled A")
		f.reports("cancelled A")
	case "unconfirmed":
		j := f.open()
		if _, err := j.Settle([][]byte{a}); err != nil {
			t.Fatal(err)
		}
		j.Close()
		f.reports("unconfirmed A")
	case "read":
		f.read("A")
		f.want(f.recover(true), "read A")
	}
	again := resend(t, a, now.Add(step))
	if err := AcceptBridgeInput(f.journal, again, "second"); err != nil {
		t.Fatal(err)
	}
	if state == "cancelled" || state == "unconfirmed" {
		f.queue(again, false)
	} else {
		j := f.open()
		if _, send, err := j.StageLine(again, f.session, CaptureInputPane(41), false); err != nil || send {
			t.Fatalf("duplicate A: send=%v err=%v", send, err)
		}
		j.Close()
	}
	if launch == "restart" {
		forgetInputClock(f.journal)
		launch = "second"
	}
	b := f.timedFor(launch, "B", now.Add(step+time.Second), time.Time{})
	if queued {
		f.queue(b, false)
	}
	if state != "read" {
		f.read("A")
	}
	return f.recover(true)
}

func TestLateReadLaunchMatrix(t *testing.T) {
	for _, state := range []string{"cancelled", "unconfirmed", "read", "pending"} {
		for _, launch := range []string{"second", "third", "restart"} {
			t.Run(state+"/"+launch, func(t *testing.T) {
				if got := lateReadLaunch(t, state, launch, -time.Hour, false); got != "replay B, read A" {
					t.Fatalf("got %q, want replay B, read A", got)
				}
			})
		}
	}
}

// Generate intact acceptances only. Rebuilding a damaged record after a
// failed withdrawal loses its original queue position, so a later read of
// the rebuilt resend can leave a previously queued message unconfirmed.
func TestLateReadLaunchProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		state := rapid.SampledFrom([]string{"cancelled", "unconfirmed", "read", "pending"}).Draw(rt, "state")
		launch := rapid.SampledFrom([]string{"second", "third", "restart"}).Draw(rt, "launch")
		step := time.Duration(rapid.IntRange(-3600, 3600).Draw(rt, "step")) * time.Second
		queued := rapid.Bool().Draw(rt, "queued")
		if got := lateReadLaunch(t, state, launch, step, queued); got != "replay B, read A" {
			rt.Fatalf("got %q, want replay B, read A", got)
		}
	})
}

func TestLateReadOrderLimits(t *testing.T) {
	f := newInputFixture(t)
	now := time.Now()
	limit := time.Date(9999, 12, 31, 23, 59, 59, 999999999, time.UTC)
	f.queue(f.timedFor("first", "A", limit, now), false)
	f.takeBack("A")
	f.want(f.recover(true), "cancelled A")
	f.timedFor("second", "B", now, time.Time{})
	if b, ok := readAccepted(f.journal, "B"); !ok || !b.orderTime().Equal(limit) {
		t.Fatalf("expected saturated order, got %v", b.orderTime())
	}
	bad := newInputFixture(t)
	if err := os.Mkdir(bad.journal, 0700); err != nil {
		t.Fatal(err)
	}
	bad.timedFor("second", "B", now, time.Time{})
	bad.wantHeld("B", "token-B", "second")
}
