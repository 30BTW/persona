package recordingext

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Audio in hand while its job is only being opened is not sent once the recording is deleted: the connection closes
// without any. A phone's frame holds the phone's lock meanwhile, which the news of the deletion must not wait for.
func TestARecordingDeletedWhileItsJobOpensSendsNoAudio(t *testing.T) {
	for name, phone := range map[string]bool{"a bot's frame": false, "a phone's frame": true} {
		t.Run(name, func(t *testing.T) {
			host, speech := newCaptureHost(t), newSpeechHost(t)
			speech.opening = make(chan chan struct{}, 8)
			app := host.start(t)
			upload(t, app, botMeeting, phoneSays(1))
			sent := make(chan struct{})
			go func() {
				defer close(sent)
				if phone {
					defer app.lockPhoneID(botMeeting)()
				}
				hear(app, 0)
			}()
			open := <-speech.opening
			host.mu.Lock()
			delete(host.recs, botMeeting)
			host.mu.Unlock()
			told := make(chan struct{})
			go func() { defer close(told); changed(t, app, botMeeting) }()
			if phone {
				waitUntil(t, 10*time.Second, "the news to reach the phone's lock", func() bool {
					app.phoneLockMu.Lock()
					defer app.phoneLockMu.Unlock()
					return app.phoneLocks[botMeeting].refs > 1
				})
			} else {
				<-told
			}
			close(open)
			<-sent
			<-told
			select {
			case job := <-speech.jobs:
				select {
				case <-job.gone:
				case <-time.After(10 * time.Second):
					t.Error("the connection is still open")
				}
			case <-time.After(100 * time.Millisecond): // it closed before its start
			}
			hear(app, 1) // a frame that was stored before the deletion and comes to the job after it
			select {
			case open := <-speech.opening:
				close(open)
				t.Error("another job was opened")
			default:
			}
			speech.mu.Lock()
			defer speech.mu.Unlock()
			if speech.audio != 0 {
				t.Errorf("%d frames of the deleted recording were sent", speech.audio)
			}
		})
	}
}

// A change of a recording that nothing sends the audio of costs no look at it.
func TestAChangeOfAnIdleRecordingIsNotRead(t *testing.T) {
	host := newCaptureHost(t)
	newSpeechHost(t)
	app := host.start(t)
	upload(t, app, botMeeting, phoneSays(1))
	host.mu.Lock()
	clear(host.reads)
	host.mu.Unlock()
	app.stopIfGone(t.Context(), botMeeting)
	host.mu.Lock()
	defer host.mu.Unlock()
	if n := host.reads[botMeeting]; n != 0 {
		t.Errorf("it was read %d times", n)
	}
}

// A phone that does not read what it is told does not use up the time a drain has.
func TestAPhoneThatDoesNotReadHoldsUpNoDrain(t *testing.T) {
	docs := audioRecordMeta(audioTestID, docwriter.KindMeeting, 0)
	_, client := newFakeAudio(t)
	app := &runtimeApp{docs: docs, audio: client, capture: newReviewCapture(t, newReviewTranscriptionSession())}
	p := dialAudioWS(t, startAudioServer(t, app), audioTestID)
	p.writeText(`{"type":"start"}`)
	_, _ = p.readRaw()
	app.phoneMu.Lock()
	phone := app.phones[audioTestID]
	app.phoneMu.Unlock()
	go func() { _ = phone.writeJSON(strings.Repeat("x", 16<<20)) }() // more than the connection takes unread
	waitUntil(t, 30*time.Second, "the write to begin", func() bool {
		if !phone.writeMu.TryLock() {
			return true
		}
		phone.writeMu.Unlock()
		return false
	})
	from := time.Now()
	if err := drainForRestart(t, app, 12*time.Second); err != nil || time.Since(from) > 5*time.Second {
		t.Fatalf("drain = %v after %v", err, time.Since(from))
	}
}

// The frame that is being stored as a drain begins is stored and heard before the live job ends, and none after it.
func TestADrainWaitsForTheFrameBeingStored(t *testing.T) {
	docs := audioRecordMeta(audioTestID, docwriter.KindMeeting, 0)
	fa, client := newFakeAudio(t)
	session := newReviewTranscriptionSession()
	app := &runtimeApp{docs: docs, audio: client, capture: newReviewCapture(t, session)}
	p := dialAudioWS(t, startAudioServer(t, app), audioTestID)
	p.writeText(`{"type":"start"}`)
	_, _ = p.readRaw()
	p.writeBinary([]byte{1, 0, 2, 0})
	waitUntil(t, 5*time.Second, "the first frame", func() bool { return session.sentCount() == 1 })
	entered, stored := make(chan struct{}), make(chan struct{})
	fa.mu.Lock()
	fa.appendEntered, fa.appendGate = entered, stored
	fa.mu.Unlock()
	p.writeBinary([]byte{3, 0, 4, 0})
	<-entered
	drained := make(chan error, 1)
	go func() { drained <- drainForRestart(t, app, 2*time.Second) }()
	waitUntil(t, 5*time.Second, "the drain to wait for the frame", func() bool {
		app.phoneLockMu.Lock()
		defer app.phoneLockMu.Unlock()
		return app.phoneLocks[audioTestID].refs > 1
	})
	close(stored)
	if err := <-drained; err != nil {
		t.Fatal(err)
	}
	fa.mu.Lock()
	defer fa.mu.Unlock()
	if len(fa.appendCalls) != 2 || session.sentCount() != 2 {
		t.Fatalf("%d frames stored, %d heard; want 2 of each", len(fa.appendCalls), session.sentCount())
	}
}

func drainForRestart(t *testing.T, app *runtimeApp, limit time.Duration) error {
	g := newRecordingGateway()
	g.app.Store(app)
	_, err := g.drainRPC(t.Context(), wire.DrainParams{Action: wire.DrainActionDrain, Reason: drainRestart, TimeoutMS: int(limit.Milliseconds())})
	return err
}
