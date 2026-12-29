package capturelive

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

type blockingTestSession struct {
	closed  atomic.Bool
	endSent atomic.Bool
}

func (s *blockingTestSession) Send(_ context.Context, frame wire.TranscriptionFrame) error {
	if frame.Type == wire.TFEnd {
		s.endSent.Store(true)
	}
	return nil
}
func (s *blockingTestSession) SendAudio(context.Context, []byte) error { return nil }
func (s *blockingTestSession) Read(ctx context.Context) (wire.TranscriptionFrame, error) {
	<-ctx.Done()
	return wire.TranscriptionFrame{}, ctx.Err()
}
func (s *blockingTestSession) Close() error {
	s.closed.Store(true)
	return nil
}

type queuedTestTranscriber struct {
	mu       sync.Mutex
	sessions []TranscriptionSession
}

func (q *queuedTestTranscriber) Dial(context.Context) (TranscriptionSession, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.sessions) == 0 {
		return nil, fmt.Errorf("unexpected Dial with no queued test session")
	}
	sess := q.sessions[0]
	q.sessions = q.sessions[1:]
	return sess, nil
}

func TestSweepIdleLiveTranscriptionsClosesDetachedAndIdleRuns(t *testing.T) {
	sess := &blockingTestSession{}
	svc, err := New(WithToken("tok"), WithTranscriber(&fakeTranscriber{session: sess}))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	svc.liveEndWait = 10 * time.Millisecond // this service never answers end
	const recID = "11111111-1111-4111-8111-111111111111"
	lt, err := svc.startLiveRun(context.Background(), recID, 0)
	if err != nil {
		t.Fatalf("startLiveRun: %v", err)
	}
	base := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	lt.mu.Lock()
	lt.lastAudioAt = base
	lt.mu.Unlock()

	// Attached phone stays alive before idleLimit (60s).
	if closed := svc.SweepIdleLiveTranscriptions(context.Background(), base.Add(30*time.Second), func(string) bool { return true }, time.Minute, 10*time.Second); closed != 0 {
		t.Fatalf("closed %d attached runs after 30s, want 0", closed)
	}
	// Detached phone closes once awayIdleLimit (10s) passes.
	if closed := svc.SweepIdleLiveTranscriptions(context.Background(), base.Add(15*time.Second), func(string) bool { return false }, time.Minute, 10*time.Second); closed != 1 {
		t.Fatalf("closed %d detached runs after 15s, want 1", closed)
	}
	if !sess.closed.Load() {
		t.Fatal("upstream live transcription session was not closed by idle sweep")
	}
	svc.liveMu.Lock()
	remaining := svc.liveRuns[recID]
	svc.liveMu.Unlock()
	if remaining != nil {
		t.Fatalf("liveRuns[%q] = %p after idle close, want nil", recID, remaining)
	}
}

func TestSweepIdleLiveTranscriptionsLeavesReplacementRunLive(t *testing.T) {
	t.Run("idle run replaced before cleanup starts", func(t *testing.T) {
		oldSess := &blockingTestSession{}
		newSess := &blockingTestSession{}
		svc, err := New(WithToken("tok"), WithTranscriber(&queuedTestTranscriber{
			sessions: []TranscriptionSession{oldSess, newSess},
		}))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		svc.liveEndWait = 10 * time.Millisecond
		const recID = "22222222-2222-4222-8222-222222222222"
		oldRun, err := svc.startLiveRun(context.Background(), recID, 0)
		if err != nil {
			t.Fatalf("startLiveRun(old): %v", err)
		}
		base := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
		oldRun.mu.Lock()
		oldRun.lastAudioAt = base
		oldRun.mu.Unlock()

		var newRun *LiveTranscriber
		var replaceErr error
		svc.beforeIdleSweepClose = func() {
			oldRun.mu.Lock()
			oldRun.ending, oldRun.replaced = true, true
			oldRun.mu.Unlock()
			newRun, replaceErr = svc.startLiveRun(context.Background(), recID, 160)
		}

		if closed := svc.SweepIdleLiveTranscriptions(context.Background(), base.Add(15*time.Second), func(string) bool { return false }, time.Minute, 10*time.Second); closed != 1 {
			t.Fatalf("closed %d runs, want 1", closed)
		}
		if replaceErr != nil {
			t.Fatalf("startLiveRun(replacement): %v", replaceErr)
		}
		if newRun == nil || newRun == oldRun {
			t.Fatalf("expected distinct replacement run, got %p (old %p)", newRun, oldRun)
		}
		if !oldSess.closed.Load() || !oldRun.doneClosed() {
			t.Fatal("selected idle run was not closed by idle sweep")
		}
		if newSess.closed.Load() || newSess.endSent.Load() || !newRun.usable() {
			t.Fatalf("replacement run was closed by stale idle sweep: closed=%v endSent=%v usable=%v",
				newSess.closed.Load(), newSess.endSent.Load(), newRun.usable())
		}
		svc.liveMu.Lock()
		current := svc.liveRuns[recID]
		svc.liveMu.Unlock()
		if current != newRun {
			t.Fatalf("liveRuns[%q] = %p, want replacement %p", recID, current, newRun)
		}

		// Explicit close still closes the active replacement run.
		if err := svc.CloseLiveTranscription(context.Background(), recID); err != nil {
			t.Fatalf("CloseLiveTranscription: %v", err)
		}
		if !newSess.closed.Load() || !newRun.doneClosed() {
			t.Fatal("explicit CloseLiveTranscription did not close replacement run")
		}
		svc.liveMu.Lock()
		afterClose := svc.liveRuns[recID]
		svc.liveMu.Unlock()
		if afterClose != nil {
			t.Fatalf("liveRuns[%q] = %p after explicit close, want nil", recID, afterClose)
		}
	})

	t.Run("closed run replaced before cleanup starts", func(t *testing.T) {
		oldSess := &blockingTestSession{}
		newSess := &blockingTestSession{}
		svc, err := New(WithToken("tok"), WithTranscriber(&queuedTestTranscriber{
			sessions: []TranscriptionSession{oldSess, newSess},
		}))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		svc.liveEndWait = 10 * time.Millisecond
		const recID = "33333333-3333-4333-8333-333333333333"
		oldRun, err := svc.startLiveRun(context.Background(), recID, 0)
		if err != nil {
			t.Fatalf("startLiveRun(old): %v", err)
		}
		if err := oldRun.Close(); err != nil {
			t.Fatalf("oldRun.Close: %v", err)
		}
		if err := oldRun.waitDone(context.Background()); err != nil {
			t.Fatalf("oldRun.waitDone: %v", err)
		}

		var newRun *LiveTranscriber
		var replaceErr error
		svc.beforeIdleSweepClose = func() {
			newRun, replaceErr = svc.startLiveRun(context.Background(), recID, 320)
		}

		if closed := svc.SweepIdleLiveTranscriptions(context.Background(), time.Now(), func(string) bool { return true }, time.Minute, 10*time.Second); closed != 1 {
			t.Fatalf("closed %d runs, want 1", closed)
		}
		if replaceErr != nil {
			t.Fatalf("startLiveRun(replacement): %v", replaceErr)
		}
		if newRun == nil || newRun == oldRun {
			t.Fatalf("expected distinct replacement run, got %p (old %p)", newRun, oldRun)
		}
		if newSess.closed.Load() || newSess.endSent.Load() || !newRun.usable() {
			t.Fatalf("replacement run was closed by stale closed-run sweep: closed=%v endSent=%v usable=%v",
				newSess.closed.Load(), newSess.endSent.Load(), newRun.usable())
		}
		svc.liveMu.Lock()
		current := svc.liveRuns[recID]
		svc.liveMu.Unlock()
		if current != newRun {
			t.Fatalf("liveRuns[%q] = %p, want replacement %p", recID, current, newRun)
		}

		if err := svc.CloseLiveTranscription(context.Background(), recID); err != nil {
			t.Fatalf("CloseLiveTranscription: %v", err)
		}
		if !newSess.closed.Load() || !newRun.doneClosed() {
			t.Fatal("explicit CloseLiveTranscription did not close replacement run")
		}
	})
}
