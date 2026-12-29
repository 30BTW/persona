package voice

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"testing"
	"testing/synctest"
	"time"
)

func newSoftGateTestConv(ctx context.Context, cancel context.CancelFunc) (*conversation, *tracker) {
	c := &conversation{
		pl:          &Plugin{logger: log.New(io.Discard, "", 0)},
		ctx:         ctx,
		cancel:      cancel,
		version:     2,
		lang:        "en",
		target:      &boundTarget{MachineID: "m1", SessionID: "s1", Kind: "agent", Label: "Codex"},
		out:         make(chan outFrame, 64),
		wake:        make(chan struct{}, 1),
		delegations: map[string]int{},
		sendsAnyway: true,
	}
	tr := &tracker{
		c:       c,
		ops:     make(chan func(), 32),
		ended:   map[linkKey]time.Time{},
		refused: map[string]*voiceRun{},
	}
	c.runs = tr
	return c, tr
}

func runTrackerOps(ctx context.Context, tr *tracker) {
	for {
		select {
		case <-ctx.Done():
			return
		case op := <-tr.ops:
			op()
		}
	}
}

func drainRunFrames(c *conversation) []map[string]any {
	var frames []map[string]any
	for {
		select {
		case f := <-c.out:
			if len(f.text) == 0 {
				continue
			}
			var m map[string]any
			if json.Unmarshal(f.text, &m) == nil && m["type"] == "run" {
				frames = append(frames, m)
			}
		default:
			return frames
		}
	}
}

func TestSoftGateOnlyHoldsWhenSoftConditionTrue(t *testing.T) {
	cases := []struct {
		name     string
		setup    func(c *conversation, at time.Time)
		wantHeld bool
	}{
		{
			name: "no user voice refuses immediately without soft hold",
			setup: func(c *conversation, at time.Time) {
				c.gate.agent = at
			},
			wantHeld: false,
		},
		{
			name: "voice before agent words refuses immediately without soft hold",
			setup: func(c *conversation, at time.Time) {
				c.gate.agent = at
				c.pace.voice = at.Add(-time.Second)
			},
			wantHeld: false,
		},
		{
			name: "echoes enabled refuses immediately without soft hold",
			setup: func(c *conversation, at time.Time) {
				c.gate.agent = at
				c.pace.voice = at.Add(500 * time.Millisecond)
				c.gate.echoes = true
			},
			wantHeld: false,
		},
		{
			name: "strict gate extension role refuses immediately without soft hold",
			setup: func(c *conversation, at time.Time) {
				c.gate.agent = at
				c.pace.voice = at.Add(500 * time.Millisecond)
				c.role = roleExtension
			},
			wantHeld: false,
		},
		{
			name: "voiced after agent words on soft-gate call holds for late caption",
			setup: func(c *conversation, at time.Time) {
				c.gate.agent = at
				c.pace.voice = at.Add(500 * time.Millisecond)
			},
			wantHeld: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()

				c, tr := newSoftGateTestConv(ctx, cancel)
				go runTrackerOps(ctx, tr)

				at := time.Now()
				tc.setup(c, at)
				// Advance past agent words so acted > at while keeping voice outside captionDue window if needed.
				<-time.After(captionLateMost + time.Second)

				c.mu.Lock()
				c.handOverBoundAs("d1", "", "deploy staging", "deploy staging", "del-1", 0, at, "")
				c.mu.Unlock()

				// Advance past gateWait (2.5s) but well before lateWordsMost (5s).
				<-time.After(gateWait + 200*time.Millisecond)
				synctest.Wait()

				tr.lateMu.Lock()
				lateID := tr.late.id
				tr.lateMu.Unlock()
				frames := drainRunFrames(c)

				if tc.wantHeld {
					if lateID == "" {
						t.Fatalf("expected run to be held in soft gate, got empty late.id (frames=%v)", frames)
					}
					if len(frames) != 0 {
						t.Fatalf("expected refusal frame to wait for lateWordsMost, got %v", frames)
					}
					// Expire the soft-gate timer so synctest completes cleanly.
					<-time.After(lateWordsMost + time.Second)
					synctest.Wait()
					if got := drainRunFrames(c); len(got) != 1 || got[0]["state"] != runRefused {
						t.Fatalf("expected refusal after lateWordsMost, got %v", got)
					}
					return
				}

				if lateID != "" {
					t.Fatalf("unprompted run was wrongly held in t.late (%q) despite soft=false", lateID)
				}
				if len(frames) != 1 || frames[0]["state"] != runRefused || frames[0]["code"] != "unprompted" {
					t.Fatalf("expected immediate unprompted refusal frame, got %v", frames)
				}
				if frames[0]["resendable"] != true {
					t.Fatalf("expected resendable=true for sendsAnyway app, got %v", frames[0])
				}
			})
		})
	}
}

func TestNotSentDisplacedKeptRunFlushesNotifyAndCleansNonResendable(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		c, tr := newSoftGateTestConv(ctx, cancel)
		go runTrackerOps(ctx, tr)

		at := time.Now()
		r1 := c.newBoundRun("first task", "del-1", 0)
		r2 := c.newBoundRun("second task", "del-2", 0)

		tr.notSent(r1, sendFail{state: runRefused, code: "unprompted", prompt: "unprompted", kept: true, resendable: false, lateAfter: at})
		synctest.Wait()

		// Before r1 expires, a second kept run arrives and displaces r1 from t.late.
		<-time.After(time.Second)
		tr.notSent(r2, sendFail{state: runRefused, code: "unprompted", prompt: "unprompted", kept: true, resendable: false, lateAfter: at.Add(time.Second)})
		synctest.Wait()

		// r1 must be notified immediately upon displacement, never silently dropped.
		frames := drainRunFrames(c)
		if len(frames) != 1 || frames[0]["id"] != r1.ID || frames[0]["state"] != runRefused {
			t.Fatalf("displaced run r1 was not notified immediately: %v", frames)
		}

		// Non-resendable r1 must not remain in tr.refused after displacement.
		checked := make(chan bool, 1)
		tr.ops <- func() { checked <- tr.refused[r1.ID] != nil }
		if <-checked {
			t.Fatalf("non-resendable displaced run %s leaked in tr.refused", r1.ID)
		}

		// Advance past lateWordsMost for both r1 and r2: r2 notifies once, r1 must NOT notify a second time.
		<-time.After(lateWordsMost + time.Second)
		synctest.Wait()

		frames2 := drainRunFrames(c)
		if len(frames2) != 1 || frames2[0]["id"] != r2.ID || frames2[0]["state"] != runRefused {
			t.Fatalf("expected exactly one refusal for expired r2, got %v", frames2)
		}

		// Non-resendable r2 must also be removed from tr.refused once expired.
		tr.ops <- func() { checked <- tr.refused[r2.ID] != nil }
		if <-checked {
			t.Fatalf("non-resendable expired run %s leaked in tr.refused", r2.ID)
		}

		c.mu.Lock()
		queued := len(c.queue)
		c.mu.Unlock()
		if queued != 2 {
			t.Fatalf("expected 2 refusal deliveries to model (r1 and r2), got %d", queued)
		}
	})
}
