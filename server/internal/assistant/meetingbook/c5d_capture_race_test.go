package meetingbook

import (
	"context"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/recordingwire"
)

// raceCaptureBridge is a capture port fake that records Close and the audio frames its feeds receive.
type raceCaptureBridge struct {
	recordingwire.Capture

	mu     sync.Mutex
	audios [][]byte
	closed bool

	// closeEntered and closeRelease gate Close once it has been recorded, so a test can probe the locks while Close
	// is paused. Both are nil when no gate is wanted.
	closeEntered chan struct{}
	closeRelease chan struct{}
}

type raceCaptureFeed struct {
	recordingwire.CaptureFeed
	bridge *raceCaptureBridge

	mu     sync.Mutex
	done   chan struct{}
	closed bool
}

func newRaceCaptureBridge() *raceCaptureBridge {
	return &raceCaptureBridge{}
}

func (b *raceCaptureBridge) gateClose(entered, release chan struct{}) {
	b.closeEntered, b.closeRelease = entered, release
}

func (b *raceCaptureBridge) OpenFeed(_ context.Context, _ string, _ recordingwire.CaptureCallbacks) (recordingwire.CaptureFeed, error) {
	return &raceCaptureFeed{bridge: b, done: make(chan struct{})}, nil
}

func (b *raceCaptureBridge) RegisterMinutesHandler(recordingwire.CaptureKind, func(context.Context, recordingwire.Recording, recordingwire.Minutes) bool) {
}

func (b *raceCaptureBridge) RegisterDocReader(recordingwire.CaptureKind, recordingwire.CaptureDocReader) {
}

func (b *raceCaptureBridge) RegisterWaitStopper(recordingwire.CaptureKind, recordingwire.CaptureWaitStopper) {
}

func (b *raceCaptureBridge) DispatchMinutes(context.Context, recordingwire.CaptureKind, recordingwire.Recording, recordingwire.Minutes) bool {
	return false
}

func (b *raceCaptureBridge) ReadCaptureDoc(context.Context, recordingwire.CaptureKind, recordingwire.CaptureDocRead) (recordingwire.CaptureDoc, bool, error) {
	return recordingwire.CaptureDoc{}, false, nil
}

func (b *raceCaptureBridge) Close() error {
	b.mu.Lock()
	b.closed = true
	entered, release := b.closeEntered, b.closeRelease
	b.mu.Unlock()
	if entered != nil {
		close(entered)
		<-release
	}
	return nil
}

func (b *raceCaptureBridge) isClosed() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.closed
}

func (b *raceCaptureBridge) audioFrames() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.audios)
}

func (f *raceCaptureFeed) Audio(pcm []byte) error {
	f.bridge.mu.Lock()
	f.bridge.audios = append(f.bridge.audios, append([]byte(nil), pcm...))
	f.bridge.mu.Unlock()
	return nil
}

func (f *raceCaptureFeed) Done() <-chan struct{} { return f.done }

func (f *raceCaptureFeed) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.closed {
		f.closed = true
		close(f.done)
	}
	return nil
}

func alwaysLive() bool { return true }

// takeoverFromPaused lets the new process bind its run and capture while an old bind or clear is paused at its barrier.
// On code that released the runtime lock between the identity check and the facade change, the takeover finishes first.
// On code that keeps the lock across both, the takeover waits until the old operation releases it.
func takeoverFromPaused(t *testing.T, rt *RecordingRuntime, newRun string, newGeneration uint64,
	newBridge CaptureBridgePort, entered, release chan struct{},
) {
	t.Helper()
	<-entered
	held := !rt.mu.TryLock()
	if held {
		// The old operation owns the runtime lock until its check and facade change finish. Let it complete; the
		// takeover below waits for that lock.
		close(release)
	} else {
		rt.mu.Unlock()
	}
	// On code that released the lock before the facade change, the takeover runs while the old operation is paused.
	// On code that keeps both locks, it waits until the old operation finished.
	if !rt.BindCandidateRun(newRun, newGeneration, nil, alwaysLive) {
		t.Fatal("new run was not bound")
	}
	if err := rt.BindCandidateCapture(newRun, newGeneration, newBridge); err != nil {
		t.Fatalf("new capture bind failed: %v", err)
	}
	if !held {
		close(release)
	}
}

// The late old bind cannot swap its bridge back after the new run took over, and the bot still receives audio.
func TestCandidateCaptureBindCannotReplaceNewRun(t *testing.T) {
	rt := NewRecordingRuntime(true, true, nil)
	if !rt.BindCandidateRun("run-old", 1, nil, alwaysLive) {
		t.Fatal("old run was not bound")
	}
	oldBridge := newRaceCaptureBridge()
	newBridge := newRaceCaptureBridge()

	entered := make(chan struct{})
	release := make(chan struct{})
	rt.captureBarrier = func() {
		rt.captureBarrier = nil
		close(entered)
		<-release
	}
	done := make(chan error, 1)
	go func() { done <- rt.BindCandidateCapture("run-old", 1, oldBridge) }()

	takeoverFromPaused(t, rt, "run-new", 2, newBridge, entered, release)
	if err := <-done; err != nil {
		t.Fatalf("old bind returned %v", err)
	}

	current, err := rt.captureFacade.acquire()
	if err != nil {
		t.Fatalf("no current bridge: %v", err)
	}
	if current.port != newBridge {
		t.Fatal("the late old bind replaced the new run's capture bridge")
	}
	if newBridge.isClosed() {
		t.Fatal("the late old bind closed the new run's capture bridge")
	}

	feed, err := rt.Capture().OpenFeed(context.Background(), "meeting-1", recordingwire.CaptureCallbacks{})
	if err != nil {
		t.Fatalf("open audio feed: %v", err)
	}
	if err := feed.Audio([]byte{0, 0, 1, 1}); err != nil {
		t.Fatalf("audio through the new bridge failed: %v", err)
	}
	if frames := newBridge.audioFrames(); frames != 1 {
		t.Fatalf("audio reached the new bridge %d times, want 1", frames)
	}
	if err := feed.Close(); err != nil {
		t.Fatal(err)
	}
}

// A late clear of the old run cannot detach or close the bridge the new run bound, and the bot still receives audio.
func TestCandidateCaptureClearCannotCloseNewRun(t *testing.T) {
	rt := NewRecordingRuntime(true, true, nil)
	if !rt.BindCandidateRun("run-old", 1, nil, alwaysLive) {
		t.Fatal("old run was not bound")
	}
	oldBridge := newRaceCaptureBridge()
	newBridge := newRaceCaptureBridge()
	if err := rt.BindCandidateCapture("run-old", 1, oldBridge); err != nil {
		t.Fatal(err)
	}

	entered := make(chan struct{})
	release := make(chan struct{})
	rt.captureBarrier = func() {
		rt.captureBarrier = nil
		close(entered)
		<-release
	}
	done := make(chan struct{})
	go func() {
		rt.ClearCandidateCapture("run-old", 1)
		close(done)
	}()

	takeoverFromPaused(t, rt, "run-new", 2, newBridge, entered, release)
	<-done

	current, err := rt.captureFacade.acquire()
	if err != nil {
		t.Fatalf("the late old clear detached the new run's bridge: %v", err)
	}
	if current.port != newBridge {
		t.Fatal("the new run's bridge is not current after the old clear")
	}
	if newBridge.isClosed() {
		t.Fatal("the late old clear closed the new run's capture bridge")
	}

	feed, err := rt.Capture().OpenFeed(context.Background(), "meeting-1", recordingwire.CaptureCallbacks{})
	if err != nil {
		t.Fatalf("open audio feed after the old clear: %v", err)
	}
	if err := feed.Audio([]byte{0, 0, 1, 1}); err != nil {
		t.Fatalf("audio through the new bridge failed: %v", err)
	}
	if frames := newBridge.audioFrames(); frames != 1 {
		t.Fatalf("audio reached the new bridge %d times, want 1", frames)
	}
	if err := feed.Close(); err != nil {
		t.Fatal(err)
	}
}

// A bridge with an open feed stays open when a replacement is bound; it closes once the feed releases it.
func TestCandidateCaptureSwapKeepsInUseBridge(t *testing.T) {
	rt := NewRecordingRuntime(true, true, nil)
	if !rt.BindCandidateRun("run-1", 1, nil, alwaysLive) {
		t.Fatal("run 1 was not bound")
	}
	oldBridge := newRaceCaptureBridge()
	nextBridge := newRaceCaptureBridge()
	if err := rt.BindCandidateCapture("run-1", 1, oldBridge); err != nil {
		t.Fatal(err)
	}
	feed, err := rt.Capture().OpenFeed(context.Background(), "meeting-1", recordingwire.CaptureCallbacks{})
	if err != nil {
		t.Fatal(err)
	}

	if !rt.BindCandidateRun("run-2", 2, nil, alwaysLive) {
		t.Fatal("run 2 was not bound")
	}
	if err := rt.BindCandidateCapture("run-2", 2, nextBridge); err != nil {
		t.Fatal(err)
	}
	if oldBridge.isClosed() {
		t.Fatal("the bridge with an open feed was closed while in use")
	}
	if err := feed.Audio([]byte{0, 1, 2, 3}); err != nil {
		t.Fatalf("audio on the pinned feed failed: %v", err)
	}
	if frames := oldBridge.audioFrames(); frames != 1 {
		t.Fatalf("audio stopped reaching the in-use bridge: %d frames", frames)
	}
	if err := feed.Close(); err != nil {
		t.Fatal(err)
	}
	if !oldBridge.isClosed() {
		t.Fatal("the retired bridge was not closed after its feed released it")
	}
}

// Closing a retired bridge runs outside the runtime and facade locks, for both the swap and the clear path.
func TestCandidateCaptureCloseRunsOutsideLocks(t *testing.T) {
	for _, path := range []string{"swap", "clear"} {
		t.Run(path, func(t *testing.T) {
			rt := NewRecordingRuntime(true, true, nil)
			if !rt.BindCandidateRun("run-1", 1, nil, alwaysLive) {
				t.Fatal("run 1 was not bound")
			}
			oldBridge := newRaceCaptureBridge()
			nextBridge := newRaceCaptureBridge()
			if err := rt.BindCandidateCapture("run-1", 1, oldBridge); err != nil {
				t.Fatal(err)
			}
			closeEntered := make(chan struct{})
			closeRelease := make(chan struct{})
			oldBridge.gateClose(closeEntered, closeRelease)

			done := make(chan struct{})
			go func() {
				defer close(done)
				if path == "swap" {
					if !rt.BindCandidateRun("run-2", 2, nil, alwaysLive) {
						t.Error("run 2 was not bound")
						return
					}
					if err := rt.BindCandidateCapture("run-2", 2, nextBridge); err != nil {
						t.Errorf("bind run 2: %v", err)
					}
					return
				}
				rt.ClearCandidateCapture("run-1", 1)
			}()

			<-closeEntered
			if !rt.mu.TryLock() {
				t.Error("the runtime lock is held while a bridge is closed")
			} else {
				rt.mu.Unlock()
			}
			if !rt.captureFacade.mu.TryLock() {
				t.Error("the capture facade lock is held while a bridge is closed")
			} else {
				rt.captureFacade.mu.Unlock()
			}
			close(closeRelease)
			<-done
		})
	}
}
