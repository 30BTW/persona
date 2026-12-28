package capturelive

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

func waitAllOpenZero(t interface {
	Helper()
	Fatalf(string, ...any)
}, p *liveProvider) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		_, open, _ := p.counts()
		if open == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("leaked upstream transcription sessions: open=%d, want 0", open)
		}
		<-tick.C
	}
}

func TestReplacedBeforeChainClosedOnDropCloseAndDrain(t *testing.T) {
	t.Run("DropLiveTranscription closes replaced predecessor sessions", func(t *testing.T) {
		r := newLiveRig(t, &liveProvider{silent: true})
		r.hear(1)
		old := r.replace(t, 0)
		r.hear(1)
		cur := r.job(t, 1)

		r.s.DropLiveTranscription("rec")
		waitClosed(t, cur)
		waitClosed(t, old)
		waitAllOpenZero(t, r.p)
	})

	t.Run("CloseLiveTranscription closes hung replaced predecessor after liveEndWait", func(t *testing.T) {
		r := newLiveRig(t, &liveProvider{silent: true})
		r.s.liveEndWait = 20 * time.Millisecond
		r.hear(1)
		old := r.replace(t, 0)
		r.hear(1)
		cur := r.job(t, 1)

		if err := r.s.CloseLiveTranscription(context.Background(), "rec"); err != nil {
			t.Fatalf("CloseLiveTranscription: %v", err)
		}
		waitClosed(t, cur)
		waitClosed(t, old)
		waitAllOpenZero(t, r.p)
	})

	t.Run("EndLiveTranscriptions closes multi-hop replaced predecessor chain", func(t *testing.T) {
		r := newLiveRig(t, &liveProvider{silent: true})
		r.s.liveEndWait = 20 * time.Millisecond
		r.hear(1)
		first := r.replace(t, 0)
		r.hear(1)
		second := r.replace(t, 1)
		r.hear(1)
		third := r.job(t, 2)

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := r.s.EndLiveTranscriptions(ctx); err != nil {
			t.Fatalf("EndLiveTranscriptions: %v", err)
		}
		waitClosed(t, third)
		waitClosed(t, second)
		waitClosed(t, first)
		waitAllOpenZero(t, r.p)
	})

	t.Run("CloseLiveTranscription still closes predecessor after replacement run drops and redials", func(t *testing.T) {
		r := newLiveRig(t, &liveProvider{silent: true})
		r.s.liveEndWait = 20 * time.Millisecond
		r.hear(1)
		first := r.replace(t, 0)
		r.hear(1)
		second := r.job(t, 1)
		// Replacement fails fatally; redial opens a third run while first is still flushing.
		second.frames <- wire.TranscriptionFrame{Type: wire.TFError, Code: wire.TEUpstreamBusy, Fatal: true}
		waitClosed(t, second)
		r.clock.add(liveRedialWait)
		r.hear(1)
		third := r.job(t, 2)

		if err := r.s.CloseLiveTranscription(context.Background(), "rec"); err != nil {
			t.Fatalf("CloseLiveTranscription: %v", err)
		}
		waitClosed(t, third)
		waitClosed(t, first)
		waitAllOpenZero(t, r.p)
	})
}

func TestRapidReplacedChainNeverLeaksSessions(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		r := newLiveRig(t, &liveProvider{silent: true})
		r.s.liveEndWait = 10 * time.Millisecond

		r.hear(1)
		sessionIdx := 0
		steps := rapid.IntRange(1, 5).Draw(rt, "steps")
		for i := range steps {
			op := rapid.IntRange(0, 2).Draw(rt, "op")
			switch op {
			case 0: // host replaces current provider with another
				r.replace(t, sessionIdx)
				r.hear(1)
				sessionIdx++
				_ = r.job(t, sessionIdx)
			case 1: // current provider fails fatally and later redials
				cur := r.job(t, sessionIdx)
				cur.frames <- wire.TranscriptionFrame{Type: wire.TFError, Code: wire.TEUpstreamBusy, Fatal: true}
				waitClosed(t, cur)
				r.clock.add(liveRedialWait)
				r.hear(1)
				sessionIdx++
				_ = r.job(t, sessionIdx)
			case 2: // an earlier replaced session finishes naturally with TFDone
				if sessionIdx > 0 {
					pick := rapid.IntRange(0, sessionIdx-1).Draw(rt, "done_idx")
					s := r.job(t, pick)
					select {
					case <-s.closed:
					default:
						s.frames <- wire.TranscriptionFrame{Type: wire.TFDone}
					}
				}
				_ = i
			}
		}

		teardown := rapid.IntRange(0, 2).Draw(rt, "teardown")
		switch teardown {
		case 0:
			if err := r.s.CloseLiveTranscription(context.Background(), "rec"); err != nil {
				rt.Fatalf("CloseLiveTranscription: %v", err)
			}
		case 1:
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			err := r.s.EndLiveTranscriptions(ctx)
			cancel()
			if err != nil {
				rt.Fatalf("EndLiveTranscriptions: %v", err)
			}
		case 2:
			r.s.DropLiveTranscription("rec")
		}
		waitAllOpenZero(rt, r.p)
	})
}
