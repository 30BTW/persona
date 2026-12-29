package recordingext

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"pgregory.net/rapid"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/capturelive"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona/sdk/go/wire"
)

type trackedLiveSession struct {
	mu        sync.Mutex
	sent      int
	closed    bool
	closedCh  chan struct{}
	closeOnce sync.Once
	audioCh   chan struct{}
	audioOnce sync.Once
}

func newTrackedLiveSession() *trackedLiveSession {
	return &trackedLiveSession{
		closedCh: make(chan struct{}),
		audioCh:  make(chan struct{}),
	}
}

func (s *trackedLiveSession) Send(_ context.Context, f wire.TranscriptionFrame) error {
	if f.Type == wire.TFEnd {
		s.closeOnce.Do(func() {
			s.mu.Lock()
			s.closed = true
			s.mu.Unlock()
			close(s.closedCh)
		})
	}
	return nil
}

func (s *trackedLiveSession) SendAudio(_ context.Context, _ []byte) error {
	s.mu.Lock()
	s.sent++
	s.mu.Unlock()
	s.audioOnce.Do(func() { close(s.audioCh) })
	return nil
}

func (s *trackedLiveSession) Read(ctx context.Context) (wire.TranscriptionFrame, error) {
	select {
	case <-s.closedCh:
		return wire.TranscriptionFrame{}, context.Canceled
	case <-ctx.Done():
		return wire.TranscriptionFrame{}, ctx.Err()
	}
}

func (s *trackedLiveSession) Close() error {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		s.mu.Unlock()
		close(s.closedCh)
	})
	return nil
}

func (s *trackedLiveSession) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

type trackedTranscriber struct {
	session *trackedLiveSession
}

func (tr *trackedTranscriber) Dial(context.Context) (capturelive.TranscriptionSession, error) {
	return tr.session, nil
}

func TestReplacedPhoneSocketSerializedAndFenced(t *testing.T) {
	t.Run("replacement waits for in-flight append and fences stale end", func(t *testing.T) {
		docs := audioRecordMeta(audioTestID, docwriter.KindMeeting, 0)
		fa, client := newFakeAudio(t)
		sess := newTrackedLiveSession()
		capSvc, err := capturelive.New(
			capturelive.WithToken("fence-token"),
			capturelive.WithTranscriber(&trackedTranscriber{session: sess}),
		)
		if err != nil {
			t.Fatal(err)
		}
		var finalKicks atomic.Int32
		app := &runtimeApp{
			docs:      docs,
			audio:     client,
			capture:   capSvc,
			finalKick: func(context.Context, string) { finalKicks.Add(1) },
		}
		srv := startAudioServer(t, app)

		p1 := dialAudioWS(t, srv, audioTestID)
		p1.writeText(`{"type":"start"}`)
		if _, raw := p1.readRaw(); !strings.Contains(string(raw), `"type":"ready"`) {
			t.Fatalf("p1 ready = %s", raw)
		}
		app.phoneMu.Lock()
		p1Server := app.phones[audioTestID]
		app.phoneMu.Unlock()
		if p1Server == nil {
			t.Fatal("p1 not registered in app.phones")
		}

		// Block p1's binary frame inside Append, and immediately queue an end frame
		// behind it on p1 so p1's read loop encounters it as soon as Append returns.
		entered := make(chan struct{})
		gate := make(chan struct{})
		fa.mu.Lock()
		fa.appendEntered, fa.appendGate = entered, gate
		fa.mu.Unlock()

		pcm := make([]byte, 3200) // 1600 samples = 0.1s
		p1.writeBinary(pcm)
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("p1 binary write did not enter Append")
		}
		p1.writeText(`{"type":"end","at":1}`)

		// Dial replacement socket p2 while p1's Append is still in flight.
		type readyRes struct {
			ready audioReadyWire
			err   error
		}
		p2Ready := make(chan readyRes, 1)
		p2Ch := make(chan *audioWSClient, 1)
		go func() {
			p2 := dialAudioWS(t, srv, audioTestID)
			p2Ch <- p2
			p2.writeText(`{"type":"start"}`)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, raw, err := p2.c.Read(ctx)
			if err != nil {
				p2Ready <- readyRes{err: err}
				return
			}
			var r audioReadyWire
			if uerr := json.Unmarshal(raw, &r); uerr != nil {
				p2Ready <- readyRes{err: uerr}
				return
			}
			p2Ready <- readyRes{ready: r}
		}()

		// Wait deterministically until p2 has entered attachPhone and fenced p1
		// before verifying that p2 still waits on p1's in-flight Append.
		waitDeadline := time.NewTimer(5 * time.Second)
		tick := time.NewTicker(time.Millisecond)
		for p1Server.stoppedCode() == "" {
			select {
			case res := <-p2Ready:
				waitDeadline.Stop()
				tick.Stop()
				close(gate)
				t.Fatalf("replacement socket sent ready before prior in-flight append finished: %+v (err=%v)", res.ready, res.err)
			case <-waitDeadline.C:
				tick.Stop()
				close(gate)
				t.Fatal("timed out waiting for replacement socket to enter attachPhone")
			case <-tick.C:
			}
		}
		waitDeadline.Stop()
		tick.Stop()

		// Replacement must wait for p1's in-flight Append before completing attach + ready.
		probe := time.NewTimer(40 * time.Millisecond)
		select {
		case res := <-p2Ready:
			probe.Stop()
			close(gate)
			t.Fatalf("replacement socket sent ready before prior in-flight append finished: %+v (err=%v)", res.ready, res.err)
		case <-probe.C:
		}

		close(gate)
		var res readyRes
		select {
		case res = <-p2Ready:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for replacement ready")
		}
		if res.err != nil {
			t.Fatalf("replacement ready error: %v", res.err)
		}
		if res.ready.Type != "ready" || res.ready.From != 0.1 {
			t.Fatalf("replacement ready = %+v, want type=ready from=0.1", res.ready)
		}

		// Wait for p1 to drain and close: p1 must receive fatal replaced, never an end ack.
		frames, status := p1.collectUntilClose()
		sawReplaced := false
		for _, f := range frames {
			if f == `{"code":"replaced","fatal":true,"type":"error"}` {
				sawReplaced = true
			}
			if strings.Contains(f, `"type":"ack"`) && strings.Contains(f, `"at":1`) {
				t.Fatalf("replaced socket forged end ack: frames=%v", frames)
			}
		}
		if !sawReplaced || status != websocket.StatusPolicyViolation {
			t.Fatalf("p1 close frames=%v status=%v, want replaced + 1008", frames, status)
		}

		// Stale end on p1 must not persist transcription end, kick final, or close live transcription.
		if len(docs.endSet) != 0 {
			t.Fatalf("replaced socket persisted SetTranscriptionEnd: %v", docs.endSet)
		}
		if kicks := finalKicks.Load(); kicks != 0 {
			t.Fatalf("replaced socket kicked final pass %d times, want 0", kicks)
		}
		if sess.isClosed() {
			t.Fatal("replaced socket closed live transcription session still owned by replacement")
		}
		if !capSvc.Transcribing(audioTestID) {
			t.Fatal("live transcription stopped after stale socket replacement")
		}

		// Cleanly close replacement socket.
		p2 := <-p2Ch
		_ = p2.c.CloseNow()
		_ = capSvc.CloseLiveTranscription(context.Background(), audioTestID)
	})

	t.Run("external stop via checkPhoneStopped closes live transcription", func(t *testing.T) {
		docs := audioRecordMeta(audioTestID, docwriter.KindMeeting, 0)
		_, client := newFakeAudio(t)
		sess := newTrackedLiveSession()
		capSvc, err := capturelive.New(
			capturelive.WithToken("stop-token"),
			capturelive.WithTranscriber(&trackedTranscriber{session: sess}),
		)
		if err != nil {
			t.Fatal(err)
		}
		app := &runtimeApp{docs: docs, audio: client, capture: capSvc}
		srv := startAudioServer(t, app)

		p := dialAudioWS(t, srv, audioTestID)
		p.writeText(`{"type":"start"}`)
		_, _ = p.readRaw()
		p.writeBinary(make([]byte, 3200))
		_, _ = p.readRaw()

		select {
		case <-sess.audioCh:
		case <-time.After(5 * time.Second):
			t.Fatal("live transcription never received audio")
		}

		// Another process stops the recording and triggers kb.changed -> checkPhoneStopped.
		docs.state.Meta.StoppedAt = time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
		docs.state.Stopped = true
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		app.checkPhoneStopped(ctx, audioTestID)

		frames, status := p.collectUntilClose()
		want := `{"code":"recording_stopped","fatal":true,"type":"error"}`
		if status != websocket.StatusPolicyViolation || len(frames) != 1 || frames[0] != want {
			t.Fatalf("frames=%v status=%v, want %s + 1008", frames, status, want)
		}
		select {
		case <-sess.closedCh:
		case <-time.After(5 * time.Second):
			t.Fatal("checkPhoneStopped leaked live transcription session after external stop")
		}
	})
}

func TestRapidPhoneSocketReplacementAndStopFence(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		docs := audioRecordMeta(audioTestID, docwriter.KindMeeting, 0)
		app := &runtimeApp{docs: docs}
		api := &recordingAPI{app: app}

		var all []*phoneAudioSocket
		detachedCleanly := map[*phoneAudioSocket]bool{}
		steps := rapid.IntRange(1, 20).Draw(rt, "steps")

		newStubSocket := func() *phoneAudioSocket {
			ctx, cancel := context.WithCancel(context.Background())
			p := &phoneAudioSocket{ctx: ctx, cancel: cancel, closed: true}
			// Mark failOnce/closeOnce done so background goroutine fail() does not touch nil conn.
			p.failOnce.Do(func() {})
			p.closeOnce.Do(func() {})
			return p
		}

		for range steps {
			op := rapid.IntRange(0, 3).Draw(rt, "op")
			switch op {
			case 0: // attach new socket
				p := newStubSocket()
				all = append(all, p)
				api.attachPhone(audioTestID, p)
			case 1: // detach a random previously attached socket
				if len(all) == 0 {
					continue
				}
				idx := rapid.IntRange(0, len(all)-1).Draw(rt, "detachIdx")
				target := all[idx]
				app.phoneMu.Lock()
				wasCurrent := app.phones[audioTestID] == target
				app.phoneMu.Unlock()
				api.detachPhone(audioTestID, target)
				if wasCurrent {
					detachedCleanly[target] = true
				}
			case 2: // hub stop
				app.stopPhoneAudio(audioTestID, "recording_stopped")
			case 3: // external stop via kb.changed
				stopped := rapid.Bool().Draw(rt, "stopped")
				docs.state.Stopped = stopped
				if stopped {
					docs.state.Meta.StoppedAt = time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
				} else {
					docs.state.Meta.StoppedAt = time.Time{}
				}
				app.checkPhoneStopped(context.Background(), audioTestID)
			}

			// Verify invariants after every transition.
			app.phoneMu.Lock()
			cur := app.phones[audioTestID]
			app.phoneMu.Unlock()
			if cur != nil && cur.stoppedCode() != "" {
				rt.Fatalf("active phone socket has non-empty stoppedCode %q", cur.stoppedCode())
			}
			for _, p := range all {
				if p == cur || detachedCleanly[p] {
					continue
				}
				if p.stoppedCode() == "" {
					rt.Fatalf("superseded or stopped phone socket still has empty stoppedCode")
				}
			}
		}
	})
}
