package meetingbot

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/larkmeetingwire"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

type testVoiceWSConn struct {
	conn *websocket.Conn
}

func (c *testVoiceWSConn) Read(ctx context.Context) (bool, []byte, error) {
	typ, data, err := c.conn.Read(ctx)
	return typ == websocket.MessageBinary, data, err
}

func (c *testVoiceWSConn) WriteText(ctx context.Context, data []byte) error {
	return c.conn.Write(ctx, websocket.MessageText, data)
}

func (c *testVoiceWSConn) WriteBinary(ctx context.Context, data []byte) error {
	return c.conn.Write(ctx, websocket.MessageBinary, data)
}

func (c *testVoiceWSConn) Close() error { return c.conn.CloseNow() }

func TestLinearPCMResampler16To24(t *testing.T) {
	r := newLinearPCMResampler(16000, 24000)
	// Feed 1600 samples (100 ms at 16 kHz) across two 50 ms chunks and verify 2400 samples (4800 B) output.
	chunk1 := make([]byte, 800*2)
	chunk2 := make([]byte, 800*2)
	for i := range 800 {
		binary.LittleEndian.PutUint16(chunk1[i*2:], uint16(int16(1000)))
		binary.LittleEndian.PutUint16(chunk2[i*2:], uint16(int16(1000)))
	}
	out1 := r.process(chunk1)
	out2 := r.process(chunk2)
	totalSamples := (len(out1) + len(out2)) / 2
	if totalSamples < 2398 || totalSamples > 2401 {
		t.Fatalf("resampled total samples = %d, want ~2400 (out1=%d B, out2=%d B)", totalSamples, len(out1), len(out2))
	}
	for i := 0; i+1 < len(out1); i += 2 {
		if v := int16(binary.LittleEndian.Uint16(out1[i : i+2])); v != 1000 {
			t.Fatalf("constant signal distorted at out1[%d]=%d", i/2, v)
		}
	}
}

func TestMeetingBotFullDuplexParticipantSpeakSilenceAndBargeIn(t *testing.T) {
	feishu := newFakeFeishuServer(t)
	feishu.realtimeEndpoint = "wss://realtime.example.com/ws"

	var (
		extMu        sync.Mutex
		speakStarts  []extwire.MeetingAudioFrame
		speakEnds    []extwire.MeetingAudioFrame
		clears       []extwire.MeetingAudioFrame
		uplinkAudio  int
		extConnReady = make(chan struct{}, 1)
		sendDownlink = make(chan []byte, 4)
	)
	extSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		ctx := r.Context()

		_, _, err = c.Read(ctx) // start frame
		if err != nil {
			return
		}
		readyRaw, _ := json.Marshal(extwire.MeetingAudioFrame{
			Type:             extwire.MAFReady,
			Protocol:         extwire.MeetingAudioProtocolV2,
			UplinkSampleRate: 24000,
			UplinkFrameMs:    20,
		})
		if err := c.Write(ctx, websocket.MessageText, readyRaw); err != nil {
			return
		}
		select {
		case extConnReady <- struct{}{}:
		default:
		}

		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case pcm := <-sendDownlink:
					_ = c.Write(ctx, websocket.MessageBinary, pcm)
				}
			}
		}()

		var activeUtt extwire.MeetingAudioUtteranceID
		for {
			typ, raw, err := c.Read(ctx)
			if err != nil {
				return
			}
			if typ == websocket.MessageBinary {
				extMu.Lock()
				uplinkAudio += len(raw)
				extMu.Unlock()
				continue
			}
			var f extwire.MeetingAudioFrame
			if json.Unmarshal(raw, &f) != nil {
				continue
			}
			switch f.Type {
			case extwire.MAFSpeakStart:
				activeUtt = f.UtteranceID
				extMu.Lock()
				speakStarts = append(speakStarts, f)
				extMu.Unlock()
				ev, _ := json.Marshal(extwire.MeetingAudioFrame{
					Type:        extwire.MAFSpeakingStart,
					UtteranceID: f.UtteranceID,
				})
				_ = c.Write(ctx, websocket.MessageText, ev)
			case extwire.MAFSpeakEnd:
				extMu.Lock()
				speakEnds = append(speakEnds, f)
				extMu.Unlock()
				ev, _ := json.Marshal(extwire.MeetingAudioFrame{
					Type:        extwire.MAFSpeakingEnd,
					UtteranceID: f.UtteranceID,
					DurationMs:  400,
				})
				_ = c.Write(ctx, websocket.MessageText, ev)
				activeUtt = ""
			case extwire.MAFClear:
				extMu.Lock()
				clears = append(clears, f)
				extMu.Unlock()
				if activeUtt != "" {
					ev, _ := json.Marshal(extwire.MeetingAudioFrame{
						Type:        extwire.MAFSpeakingEnd,
						UtteranceID: activeUtt,
						Reason:      extwire.MAClearBargeIn,
					})
					_ = c.Write(ctx, websocket.MessageText, ev)
					activeUtt = ""
				}
			case extwire.MAFStop:
				doneRaw, _ := json.Marshal(extwire.MeetingAudioFrame{Type: extwire.MAFDone})
				_ = c.Write(ctx, websocket.MessageText, doneRaw)
				return
			}
		}
	}))
	t.Cleanup(extSrv.Close)

	var (
		voiceMu        sync.Mutex
		gotVoiceStart  voiceStartFrame
		voiceDownBytes atomic.Int64
		voiceCmd       = make(chan func(*websocket.Conn), 8)
		voiceConnected = make(chan struct{}, 2)
	)
	voiceSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		ctx := r.Context()

		_, raw, err := c.Read(ctx)
		if err != nil {
			return
		}
		var st voiceStartFrame
		_ = json.Unmarshal(raw, &st)
		voiceMu.Lock()
		gotVoiceStart = st
		voiceMu.Unlock()

		readyRaw, _ := json.Marshal(map[string]any{
			"type":        "ready",
			"input_rate":  24000,
			"output_rate": 24000,
		})
		if err := c.Write(ctx, websocket.MessageText, readyRaw); err != nil {
			return
		}
		select {
		case voiceConnected <- struct{}{}:
		default:
		}

		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case fn := <-voiceCmd:
					fn(c)
				}
			}
		}()

		for {
			typ, data, err := c.Read(ctx)
			if err != nil {
				return
			}
			if typ == websocket.MessageBinary {
				voiceDownBytes.Add(int64(len(data)))
			}
		}
	}))
	t.Cleanup(voiceSrv.Close)

	capPort := newFakeCapturePort(true)
	recID := RecordingID(feishu.joinMeetingID)
	capPort.liveRooms[recID] = &recordingwire.RoomView{
		State:     recordingwire.RoomReady,
		MachineID: "m1",
		SessionID: "room-sess-1",
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	host := &fakeHost{
		t:           t,
		runCtx:      ctx,
		client:      feishu.client(),
		ownerOpenID: "ou_owner",
		botOpenID:   "ou_bot_self",
		enabled:     true,
		cap:         capPort,
		prefTr:      recordingwire.TranscriptionHub,
		prefAtt:     recordingwire.AttendanceParticipant,
		dialAudio: func(dctx context.Context, _ string) (meetingAudioConn, error) {
			c, _, err := websocket.Dial(dctx, "ws"+strings.TrimPrefix(extSrv.URL, "http"), nil)
			if err != nil {
				return nil, err
			}
			return &testWSMeetingAudioConn{conn: c}, nil
		},
		dialVoice: func(dctx context.Context) (meetingVoiceConn, error) {
			c, _, err := websocket.Dial(dctx, "ws"+strings.TrimPrefix(voiceSrv.URL, "http"), nil)
			if err != nil {
				return nil, err
			}
			return &testVoiceWSConn{conn: c}, nil
		},
	}

	svc := NewService(host)
	svc.SetIntervals(20*time.Millisecond, 50*time.Millisecond)
	svc.SetAudioRetryDelay(20 * time.Millisecond)
	svc.SetVoiceTimings(20*time.Millisecond, 20*time.Millisecond)
	svc.Start(ctx)

	svc.OnInvite(ctx, larkmeetingwire.Invite{
		EventID:       "evt_duplex_1",
		MeetingNo:     "111222333",
		CallID:        "call_duplex_1",
		Topic:         "Duplex Standup",
		InviterOpenID: "ou_owner",
		InviterName:   "Alex",
	})

	feed := <-capPort.lastFeedOpened
	select {
	case <-voiceConnected:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for voice session to connect in participant mode")
	}

	// Verify start frame requested continuous meeting mode bound to the meeting room.
	voiceMu.Lock()
	st := gotVoiceStart
	voiceMu.Unlock()
	if st.Mode != voiceModeMeeting || !st.Continuous || st.RecordingID != recID ||
		st.Target == nil || st.Target.MachineID != "m1" || st.Target.SessionID != "room-sess-1" {
		t.Fatalf("unexpected voice start frame: %+v", st)
	}

	// Wait until the client has processed ready and installed the downlink audio tap.
	sess := svc.activeSessionForMeeting(feishu.joinMeetingID)
	waitUntil(t, "downlink audio tap installed", func() bool {
		return sess != nil && sess.audioTap() != nil
	})

	// Stream 100 ms of 16 kHz downlink PCM -> voice must receive ~24 kHz resampled PCM (4800 B).
	downChunk := make([]byte, 3200)
	for i := 0; i < len(downChunk); i += 2 {
		binary.LittleEndian.PutUint16(downChunk[i:], uint16(int16(500)))
	}
	sendDownlink <- downChunk
	waitUntil(t, "voice receives resampled downlink PCM", func() bool {
		return voiceDownBytes.Load() >= 4700
	})

	// 1) Normal spoken reply: reply:start -> transcript -> binary PCM -> reply:end.
	voiceCmd <- func(c *websocket.Conn) {
		_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"reply","state":"start"}`))
		_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"transcript","role":"assistant","text":"The launch is set for Friday.","final":false}`))
		_ = c.Write(ctx, websocket.MessageBinary, make([]byte, 1920))
		_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"transcript","role":"assistant","text":"The launch is set for Friday at 2 PM.","final":true}`))
		_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"reply","state":"end"}`))
	}
	waitUntil(t, "speaking_start and speaking_end recorded with full text", func() bool {
		feed.mu.Lock()
		defer feed.mu.Unlock()
		return len(feed.speaking) >= 2
	})
	feed.mu.Lock()
	sp0, sp1 := feed.speaking[0], feed.speaking[1]
	feed.mu.Unlock()
	if !sp0.on || sp1.on || sp1.text != "The launch is set for Friday at 2 PM." {
		t.Fatalf("speaking events = %+v, %+v", sp0, sp1)
	}

	// 2) Silent turn (remain_silent: reply:start + reply:end with zero audio) must NOT open speak_start.
	voiceCmd <- func(c *websocket.Conn) {
		_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"reply","state":"start"}`))
		_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"reply","state":"end"}`))
	}

	// 3) Barge-in turn: voice emits binary audio then clear -> audio_ext receives clear(barge_in).
	voiceCmd <- func(c *websocket.Conn) {
		_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"reply","state":"start"}`))
		_ = c.Write(ctx, websocket.MessageBinary, make([]byte, 960))
		_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"clear"}`))
		_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"reply","state":"end"}`))
	}
	waitUntil(t, "barge-in clear forwarded to audio_ext", func() bool {
		extMu.Lock()
		defer extMu.Unlock()
		return len(clears) >= 1 && len(speakStarts) == 2
	})
	extMu.Lock()
	if clears[0].Reason != extwire.MAClearBargeIn {
		t.Fatalf("clear reason = %q, want %q", clears[0].Reason, extwire.MAClearBargeIn)
	}
	if len(speakStarts) != 2 || len(speakEnds) != 1 || uplinkAudio != 1920+960 {
		t.Fatalf("speakStarts=%d speakEnds=%d uplinkAudio=%d", len(speakStarts), len(speakEnds), uplinkAudio)
	}
	extMu.Unlock()

	cancel()
	svc.Wait(t.Context())
}

func TestMeetingBotListenerModeAndMidMeetingAttendanceSwitch(t *testing.T) {
	feishu := newFakeFeishuServer(t)
	feishu.realtimeEndpoint = "wss://realtime.example.com/ws"

	var (
		extMu        sync.Mutex
		clears       []extwire.MeetingAudioFrame
		extReadyDone = make(chan struct{}, 1)
	)
	extSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		ctx := r.Context()

		_, _, err = c.Read(ctx)
		if err != nil {
			return
		}
		readyRaw, _ := json.Marshal(extwire.MeetingAudioFrame{
			Type:             extwire.MAFReady,
			Protocol:         extwire.MeetingAudioProtocolV2,
			UplinkSampleRate: 24000,
			UplinkFrameMs:    20,
		})
		_ = c.Write(ctx, websocket.MessageText, readyRaw)
		select {
		case extReadyDone <- struct{}{}:
		default:
		}

		for {
			typ, raw, err := c.Read(ctx)
			if err != nil {
				return
			}
			if typ == websocket.MessageBinary {
				continue
			}
			var f extwire.MeetingAudioFrame
			if json.Unmarshal(raw, &f) != nil {
				continue
			}
			if f.Type == extwire.MAFClear {
				extMu.Lock()
				clears = append(clears, f)
				extMu.Unlock()
			}
			if f.Type == extwire.MAFStop {
				doneRaw, _ := json.Marshal(extwire.MeetingAudioFrame{Type: extwire.MAFDone})
				_ = c.Write(ctx, websocket.MessageText, doneRaw)
				return
			}
		}
	}))
	t.Cleanup(extSrv.Close)

	var (
		voiceDials  atomic.Int32
		voiceClosed = make(chan struct{}, 2)
		voiceReady  = make(chan struct{}, 2)
	)
	voiceSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() {
			_ = c.CloseNow()
			select {
			case voiceClosed <- struct{}{}:
			default:
			}
		}()
		ctx := r.Context()
		_, _, err = c.Read(ctx)
		if err != nil {
			return
		}
		_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"ready","input_rate":16000,"output_rate":24000}`))
		select {
		case voiceReady <- struct{}{}:
		default:
		}
		// Start speaking immediately so switching to listener proves mid-utterance clear.
		_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"reply","state":"start"}`))
		_ = c.Write(ctx, websocket.MessageBinary, make([]byte, 960))
		for {
			if _, _, err := c.Read(ctx); err != nil {
				return
			}
		}
	}))
	t.Cleanup(voiceSrv.Close)

	capPort := newFakeCapturePort(true)
	recID := RecordingID(feishu.joinMeetingID)
	capPort.liveRooms[recID] = &recordingwire.RoomView{
		State:     recordingwire.RoomReady,
		MachineID: "m1",
		SessionID: "room-sess-2",
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	host := &fakeHost{
		t:           t,
		runCtx:      ctx,
		client:      feishu.client(),
		ownerOpenID: "ou_owner",
		botOpenID:   "ou_bot_self",
		enabled:     true,
		cap:         capPort,
		prefTr:      recordingwire.TranscriptionHub,
		prefAtt:     recordingwire.AttendanceListener,
		dialAudio: func(dctx context.Context, _ string) (meetingAudioConn, error) {
			c, _, err := websocket.Dial(dctx, "ws"+strings.TrimPrefix(extSrv.URL, "http"), nil)
			if err != nil {
				return nil, err
			}
			return &testWSMeetingAudioConn{conn: c}, nil
		},
		dialVoice: func(dctx context.Context) (meetingVoiceConn, error) {
			voiceDials.Add(1)
			c, _, err := websocket.Dial(dctx, "ws"+strings.TrimPrefix(voiceSrv.URL, "http"), nil)
			if err != nil {
				return nil, err
			}
			return &testVoiceWSConn{conn: c}, nil
		},
	}

	svc := NewService(host)
	svc.SetIntervals(20*time.Millisecond, 50*time.Millisecond)
	svc.SetAudioRetryDelay(20 * time.Millisecond)
	svc.SetVoiceTimings(20*time.Millisecond, 20*time.Millisecond)
	svc.Start(ctx)

	svc.OnInvite(ctx, larkmeetingwire.Invite{
		EventID:       "evt_switch_1",
		MeetingNo:     "444555666",
		CallID:        "call_switch_1",
		Topic:         "Switch Test",
		InviterOpenID: "ou_owner",
		InviterName:   "Alex",
	})

	feed := <-capPort.lastFeedOpened
	select {
	case <-extReadyDone:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for protocol 2 audio extension")
	}

	// Wait until session recognizes protocol 2 uplink; in listener mode it must NOT dial voice.
	sess := svc.activeSessionForMeeting(feishu.joinMeetingID)
	waitUntil(t, "protocol 2 uplink active", func() bool { return sess.SupportsSpeak() })
	select {
	case <-voiceReady:
		t.Fatal("listener mode must never dial voice")
	case <-time.After(100 * time.Millisecond):
	}
	if voiceDials.Load() != 0 {
		t.Fatalf("voiceDials in listener mode = %d, want 0", voiceDials.Load())
	}

	// Switch listener -> participant: emits Role frame and starts voice session.
	sess.setAttendance(recordingwire.AttendanceParticipant)
	select {
	case <-voiceReady:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for voice session after switching to participant")
	}

	// Switch participant -> listener: emits Role frame, immediately sends clear(listener), and closes voice.
	sess.setAttendance(recordingwire.AttendanceListener)
	select {
	case <-voiceClosed:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for voice session to close on listener switch")
	}
	waitUntil(t, "listener clear sent to audio_ext", func() bool {
		extMu.Lock()
		defer extMu.Unlock()
		return len(clears) >= 1 && clears[0].Reason == extwire.MAClearListener
	})
	feed.mu.Lock()
	roles := append([]fakeRoleEvent(nil), feed.roles...)
	feed.mu.Unlock()
	if len(roles) < 2 || roles[0].attendance != recordingwire.AttendanceParticipant || roles[1].attendance != recordingwire.AttendanceListener {
		t.Fatalf("mid-meeting role frames = %+v, want [participant listener]", roles)
	}

	cancel()
	svc.Wait(t.Context())
}

func TestMeetingBotProtocol1ExtensionNeverDialsVoice(t *testing.T) {
	feishu := newFakeFeishuServer(t)
	feishu.realtimeEndpoint = "wss://realtime.example.com/ws"

	extReadyDone := make(chan struct{}, 1)
	extSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		ctx := r.Context()
		_, _, err = c.Read(ctx)
		if err != nil {
			return
		}
		readyRaw, _ := json.Marshal(extwire.MeetingAudioFrame{
			Type:     extwire.MAFReady,
			Protocol: extwire.MeetingAudioProtocol,
		})
		_ = c.Write(ctx, websocket.MessageText, readyRaw)
		select {
		case extReadyDone <- struct{}{}:
		default:
		}
		for {
			_, raw, err := c.Read(ctx)
			if err != nil {
				return
			}
			var f extwire.MeetingAudioFrame
			if json.Unmarshal(raw, &f) == nil && f.Type == extwire.MAFStop {
				doneRaw, _ := json.Marshal(extwire.MeetingAudioFrame{Type: extwire.MAFDone})
				_ = c.Write(ctx, websocket.MessageText, doneRaw)
				return
			}
		}
	}))
	t.Cleanup(extSrv.Close)

	capPort := newFakeCapturePort(true)
	recID := RecordingID(feishu.joinMeetingID)
	capPort.liveRooms[recID] = &recordingwire.RoomView{
		State:     recordingwire.RoomReady,
		MachineID: "m1",
		SessionID: "room-sess-p1",
	}

	var voiceDials atomic.Int32
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	host := &fakeHost{
		t:           t,
		runCtx:      ctx,
		client:      feishu.client(),
		ownerOpenID: "ou_owner",
		botOpenID:   "ou_bot_self",
		enabled:     true,
		cap:         capPort,
		prefTr:      recordingwire.TranscriptionHub,
		prefAtt:     recordingwire.AttendanceParticipant,
		dialAudio: func(dctx context.Context, _ string) (meetingAudioConn, error) {
			c, _, err := websocket.Dial(dctx, "ws"+strings.TrimPrefix(extSrv.URL, "http"), nil)
			if err != nil {
				return nil, err
			}
			return &testWSMeetingAudioConn{conn: c}, nil
		},
		dialVoice: func(context.Context) (meetingVoiceConn, error) {
			voiceDials.Add(1)
			return nil, context.Canceled
		},
	}

	svc := NewService(host)
	svc.SetIntervals(20*time.Millisecond, 50*time.Millisecond)
	svc.SetAudioRetryDelay(20 * time.Millisecond)
	svc.SetVoiceTimings(20*time.Millisecond, 20*time.Millisecond)
	svc.Start(ctx)

	svc.OnInvite(ctx, larkmeetingwire.Invite{
		EventID:       "evt_p1_1",
		MeetingNo:     "777888999",
		CallID:        "call_p1_1",
		Topic:         "Protocol 1 Only",
		InviterOpenID: "ou_owner",
		InviterName:   "Alex",
	})

	<-capPort.lastFeedOpened
	select {
	case <-extReadyDone:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for protocol 1 audio extension")
	}
	sess := svc.activeSessionForMeeting(feishu.joinMeetingID)
	if sess.SupportsSpeak() {
		t.Fatal("protocol 1 extension must report SupportsSpeak() == false")
	}
	select {
	case <-time.After(100 * time.Millisecond):
	}
	if voiceDials.Load() != 0 {
		t.Fatalf("protocol 1 extension dialed voice %d times, want 0", voiceDials.Load())
	}

	cancel()
	svc.Wait(t.Context())
}

func (s *Service) activeSessionForMeeting(meetingID string) *session {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.byMeetingID[meetingID]
}

func TestMeetingBotCardSetAttendanceAndWebSync(t *testing.T) {
	feishu := newFakeFeishuServer(t)
	feishu.realtimeEndpoint = "wss://realtime.example.com/ws"

	var (
		extMu        sync.Mutex
		clears       []extwire.MeetingAudioFrame
		extReadyDone = make(chan struct{}, 1)
	)
	extSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		ctx := r.Context()
		_, _, err = c.Read(ctx)
		if err != nil {
			return
		}
		readyRaw, _ := json.Marshal(extwire.MeetingAudioFrame{
			Type:             extwire.MAFReady,
			Protocol:         extwire.MeetingAudioProtocolV2,
			UplinkSampleRate: 24000,
			UplinkFrameMs:    20,
		})
		_ = c.Write(ctx, websocket.MessageText, readyRaw)
		select {
		case extReadyDone <- struct{}{}:
		default:
		}
		for {
			typ, raw, err := c.Read(ctx)
			if err != nil {
				return
			}
			if typ == websocket.MessageBinary {
				continue
			}
			var f extwire.MeetingAudioFrame
			if json.Unmarshal(raw, &f) != nil {
				continue
			}
			if f.Type == extwire.MAFClear {
				extMu.Lock()
				clears = append(clears, f)
				extMu.Unlock()
			}
			if f.Type == extwire.MAFStop {
				doneRaw, _ := json.Marshal(extwire.MeetingAudioFrame{Type: extwire.MAFDone})
				_ = c.Write(ctx, websocket.MessageText, doneRaw)
				return
			}
		}
	}))
	t.Cleanup(extSrv.Close)

	voiceReady := make(chan struct{}, 2)
	voiceClosed := make(chan struct{}, 2)
	voiceSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() {
			_ = c.CloseNow()
			select {
			case voiceClosed <- struct{}{}:
			default:
			}
		}()
		ctx := r.Context()
		_, _, err = c.Read(ctx)
		if err != nil {
			return
		}
		_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"ready","input_rate":16000,"output_rate":24000}`))
		select {
		case voiceReady <- struct{}{}:
		default:
		}
		for {
			if _, _, err := c.Read(ctx); err != nil {
				return
			}
		}
	}))
	t.Cleanup(voiceSrv.Close)

	capPort := newFakeCapturePort(true)
	recID := RecordingID(feishu.joinMeetingID)
	capPort.liveRooms[recID] = &recordingwire.RoomView{
		State:     recordingwire.RoomReady,
		MachineID: "m1",
		SessionID: "room-card-1",
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	host := &fakeHost{
		t:           t,
		runCtx:      ctx,
		client:      feishu.client(),
		ownerOpenID: "ou_owner",
		ownerChatID: "oc_owner_dm",
		botOpenID:   "ou_bot_self",
		enabled:     true,
		cap:         capPort,
		prefTr:      recordingwire.TranscriptionHub,
		prefAtt:     recordingwire.AttendanceListener,
		webBase:     "https://hub.example.com",
		dialAudio: func(dctx context.Context, _ string) (meetingAudioConn, error) {
			c, _, err := websocket.Dial(dctx, "ws"+strings.TrimPrefix(extSrv.URL, "http"), nil)
			if err != nil {
				return nil, err
			}
			return &testWSMeetingAudioConn{conn: c}, nil
		},
		dialVoice: func(dctx context.Context) (meetingVoiceConn, error) {
			c, _, err := websocket.Dial(dctx, "ws"+strings.TrimPrefix(voiceSrv.URL, "http"), nil)
			if err != nil {
				return nil, err
			}
			return &testVoiceWSConn{conn: c}, nil
		},
	}

	svc := NewService(host)
	svc.SetIntervals(20*time.Millisecond, 50*time.Millisecond)
	svc.SetAudioRetryDelay(20 * time.Millisecond)
	svc.SetVoiceTimings(20*time.Millisecond, 20*time.Millisecond)
	svc.SetCardInterval(20 * time.Millisecond)
	svc.Start(ctx)

	svc.OnInvite(ctx, larkmeetingwire.Invite{
		EventID:       "evt_card_switch_1",
		MeetingNo:     "555666777",
		CallID:        "call_card_switch_1",
		Topic:         "Card Switch Sync",
		InviterOpenID: "ou_owner",
		InviterName:   "Alex",
	})

	feed := <-capPort.lastFeedOpened
	select {
	case <-extReadyDone:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for protocol 2 audio extension")
	}
	sess := svc.activeSessionForMeeting(feishu.joinMeetingID)
	waitUntil(t, "feed canSpeak propagated", func() bool {
		feed.mu.Lock()
		defer feed.mu.Unlock()
		return sess.SupportsSpeak() && feed.canSpeak
	})

	// 1) Owner clicks "Switch to Participant" on the Feishu DM card.
	resp, err := svc.SetAttendance(ctx, recID, recordingwire.AttendanceParticipant)
	if err != nil || resp == nil || resp.Toast == nil || resp.Toast.Type != "success" || resp.Card == nil {
		t.Fatalf("SetAttendance(participant) = %+v, err=%v", resp, err)
	}
	cardJSON, _ := json.Marshal(resp.Card.Data)
	if !strings.Contains(string(cardJSON), `"to":"listener"`) {
		t.Fatalf("updated card should offer switch back to listener: %s", cardJSON)
	}
	select {
	case <-voiceReady:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for voice to start after card switch to participant")
	}
	capPort.mu.Lock()
	persisted := capPort.attendanceSet[recID]
	capPort.mu.Unlock()
	if persisted != recordingwire.AttendanceParticipant {
		t.Fatalf("persisted attendance = %q, want participant", persisted)
	}

	// 2) Web meeting page switches back to listener via OnAttendance callback -> clears uplink + stops voice.
	if feed.cb.OnAttendance == nil {
		t.Fatal("CaptureCallbacks.OnAttendance was not wired")
	}
	feed.cb.OnAttendance(recordingwire.AttendanceListener)
	select {
	case <-voiceClosed:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for voice to stop after Web OnAttendance(listener)")
	}
	waitUntil(t, "listener clear sent after Web switch", func() bool {
		extMu.Lock()
		defer extMu.Unlock()
		return len(clears) >= 1 && clears[0].Reason == extwire.MAClearListener
	})

	cancel()
	svc.Wait(t.Context())
}
