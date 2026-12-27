package capturelive

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

// replace has the host end the running job, as it does once another service is
// chosen, and returns that job's connection.
func (r *liveRig) replace(t *testing.T, n int) *providerSession {
	t.Helper()
	sess, lt := r.job(t, n), storedLiveRun(r.s, "rec")
	sess.frames <- wire.TranscriptionFrame{Type: wire.TFEnd}
	for deadline := time.Now().Add(5 * time.Second); !lt.wasReplaced(); {
		if time.Now().After(deadline) {
			t.Fatal("the job was not seen ended")
		}
		<-time.After(time.Millisecond)
	}
	return sess
}

func (s *providerSession) heard() int64 {
	s.p.mu.Lock()
	defer s.p.mu.Unlock()
	return s.samples
}

func sentence(start, end float64, text string) wire.TranscriptionFrame {
	return wire.TranscriptionFrame{Type: wire.TFSentence, Start: &start, End: &end, Text: &text}
}

// Another service chosen in the middle of a meeting is no failure: the next audio goes to it at once, however short
// the job before it was, and the last sentence of the service before is kept.
func TestTheNextAudioGoesToTheServiceChosenNow(t *testing.T) {
	r := newLiveRig(t, &liveProvider{silent: true})
	r.hear(2)
	old := r.replace(t, 0)
	r.hear(3)
	next := r.job(t, 1)
	if at := next.frame(t, wire.TFStart).At; at == nil || *at != 2 {
		t.Fatalf("the next job starts at %v, want second 2", at)
	}
	if old.heard() != 2*audioRate || next.heard() != 3*audioRate {
		t.Fatalf("heard %d and %d samples, want 2 and 3 seconds", old.heard(), next.heard())
	}
	old.frames <- sentence(1, 2, "the last one of the service before")
	if ev := r.w.waitEvent(t, "line"); ev.Text != "the last one of the service before" {
		t.Fatalf("line = %+v", ev)
	}
	old.frames <- wire.TranscriptionFrame{Type: wire.TFDone}
	waitClosed(t, old)
	r.hear(1)
	if problem, _, _ := r.docs.standing(); problem != "" || next.heard() != 4*audioRate {
		t.Fatalf("problem = %q, heard %d; want none and the job going on", problem, next.heard())
	}
}

// The end of the meeting waits for the last sentence of the service before too.
func TestTheEndWaitsForTheServiceBefore(t *testing.T) {
	r := newLiveRig(t, &liveProvider{})
	r.hear(1)
	old := r.replace(t, 0)
	r.hear(1)
	ended := make(chan error, 1)
	go func() { ended <- r.s.CloseLiveTranscription(context.Background(), "rec") }()
	if ev := r.w.waitEvent(t, "line"); ev.Text != "last words" {
		t.Fatalf("line = %+v", ev)
	}
	select {
	case err := <-ended:
		t.Fatalf("the meeting ended (%v) while the service before still had a sentence", err)
	case <-time.After(50 * time.Millisecond):
	}
	old.frames <- sentence(0, 1, "said before the change")
	old.frames <- wire.TranscriptionFrame{Type: wire.TFDone}
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
	if lines := liveLines(r.s, "rec"); len(lines) != 2 || lines[1].Text != "said before the change" {
		t.Fatalf("lines = %+v", lines)
	}
}

func TestAChosenServiceOutOfReachHasThePhonesTextFillIn(t *testing.T) {
	r := newLiveRig(t, &liveProvider{})
	r.hear(1)
	r.replace(t, 0)
	r.p.mu.Lock()
	r.p.dialErr = errors.New("503")
	r.p.mu.Unlock()
	r.hear(1)
	r.wantProblem(t, problemUnavailable)
	r.pass(29 * time.Second)
	r.wantFallback(t, false)
	r.pass(time.Second)
	r.wantFallback(t, true)
}

// toBrokenService has another service chosen that is out of reach: its problem stands from now on.
func (r *liveRig) toBrokenService(t *testing.T) (old *providerSession) {
	t.Helper()
	old = r.replace(t, 0)
	r.p.mu.Lock()
	r.p.dialErr = errors.New("503")
	r.p.mu.Unlock()
	r.hear(1)
	r.wantProblem(t, problemUnavailable)
	return old
}

// A sentence that waited for the end of an answer, and is stored once its service is no longer the chosen one, says
// nothing of the one chosen now.
func TestAHeldSentenceOfTheServiceBeforeEndsNoProblem(t *testing.T) {
	r := newLiveRig(t, &liveProvider{silent: true})
	r.hear(2)
	r.s.Speaking(context.Background(), "rec", r, true, 0, "Noted.")
	r.job(t, 0).frames <- sentence(1, 2, "said before the change")
	r.toBrokenService(t)
	r.s.Speaking(context.Background(), "rec", r, false, 0.5, "")
	if ev := r.w.waitEvent(t, "line"); ev.Text != "said before the change" {
		t.Fatalf("line = %+v", ev)
	}
	if problem, _, _ := r.docs.standing(); problem != problemUnavailable {
		t.Fatalf("problem = %q, want the one of the service chosen now", problem)
	}
	r.pass(30 * time.Second)
	r.wantFallback(t, true)
}

// The service is replaced while a sentence of its own ends a problem that stood: the next one's, of the same kind, comes
// after that and stands.
func TestAProblemOfTheNextServiceComesAfterWhatIsBeingCleared(t *testing.T) {
	p := &liveProvider{dialErr: errors.New("503")}
	r := newLiveRig(t, p)
	r.hear(1)
	r.wantProblem(t, problemUnavailable)
	p.mu.Lock()
	p.dialErr, p.silent = nil, true
	p.mu.Unlock()
	r.clock.add(liveRedialWait)
	r.hear(1)
	r.job(t, 0)
	r.s.Speaking(context.Background(), "rec", r, true, 1, "Noted.")
	p.session(t, 0).frames <- sentence(1, 2, "said before the change")
	failed := make(chan struct{})
	r.docs.clearing = func() {
		go func() {
			defer close(failed)
			r.replace(t, 0)
			p.mu.Lock()
			p.dialErr = errors.New("503")
			p.mu.Unlock()
			r.hear(1)
		}()
		select {
		case <-failed:
		case <-time.After(50 * time.Millisecond): // its problem waits for the clearing
		}
	}
	for deadline := time.Now().Add(5 * time.Second); ; <-time.After(time.Millisecond) { // the sentence waits
		unlock := r.s.lockSentences("rec")
		n := len(r.s.openSpan("rec").held)
		unlock()
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the sentence does not wait for the end of the answer")
		}
	}
	r.s.Speaking(context.Background(), "rec", r, false, 1.5, "")
	<-failed
	r.wantProblem(t, "")
	r.wantProblem(t, problemUnavailable)
	if problem, on, _ := r.docs.standing(); problem != problemUnavailable || on {
		t.Fatalf("problem = %q, fallback = %v; want the next service's problem alone", problem, on)
	}
	r.pass(30 * time.Second)
	r.wantFallback(t, true)
}

// Nor does one that could not be stored take the place of the problem that stands.
func TestALostSentenceOfTheServiceBeforeIsNoProblemOfTheNext(t *testing.T) {
	r := newLiveRig(t, &liveProvider{silent: true})
	r.hear(2)
	old := r.toBrokenService(t)
	r.docs.mu.Lock()
	r.docs.cmdErr = errors.New("disk full")
	r.docs.mu.Unlock()
	old.frames <- sentence(1, 2, "lost")
	old.frames <- wire.TranscriptionFrame{Type: wire.TFDone}
	waitClosed(t, old)
	if problem, _, _ := r.docs.standing(); problem != problemUnavailable {
		t.Fatalf("problem = %q, want the one of the service chosen now", problem)
	}
}

// How the service before ends is not held against the one chosen now: no problem, and no wait before it is dialed.
func TestAFailureOfTheServiceBeforeIsNotTheNextOnes(t *testing.T) {
	r := newLiveRig(t, &liveProvider{silent: true})
	r.hear(1)
	old := r.replace(t, 0)
	old.frames <- wire.TranscriptionFrame{Type: wire.TFError, Code: wire.TEUpstreamBusy, Fatal: true}
	waitClosed(t, old)
	r.hear(2)
	if dials, _, _ := r.p.counts(); dials != 2 {
		t.Fatalf("dials = %d, want the service chosen now dialed at once", dials)
	}
	if got := r.job(t, 1).heard(); got != 2*audioRate {
		t.Fatalf("the service chosen now heard %d samples, want 2 seconds", got)
	}
	if problem, on, _ := r.docs.standing(); problem != "" || on {
		t.Fatalf("problem = %q, fallback = %v; want neither", problem, on)
	}
}
