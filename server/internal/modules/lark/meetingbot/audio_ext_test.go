package meetingbot

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/larkmeetingwire"
	"github.com/nwverse/persona/server/internal/modules/lark/feishubot"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

type testWSMeetingAudioConn struct {
	conn *websocket.Conn
}

func (c *testWSMeetingAudioConn) Read(ctx context.Context) (bool, []byte, error) {
	typ, data, err := c.conn.Read(ctx)
	return typ == websocket.MessageBinary, data, err
}

func (c *testWSMeetingAudioConn) WriteText(ctx context.Context, data []byte) error {
	return c.conn.Write(ctx, websocket.MessageText, data)
}

func (c *testWSMeetingAudioConn) Close() error { return c.conn.CloseNow() }

func TestAudioExtensionStreamEndpointsPCMSeekStopAndNoURLLogged(t *testing.T) {
	feishu := newFakeFeishuServer(t)
	const secretTicket = "super-secret-ticket-never-log"
	feishu.realtimeEndpoint = "wss://realtime.example.com/ws?ticket=" + secretTicket

	var (
		mu             sync.Mutex
		gotStart       extwire.MeetingAudioFrame
		gotEndpointURL string
		gotStop        atomic.Bool
		pcmSent        atomic.Bool
	)
	extSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
		var start extwire.MeetingAudioFrame
		if err := json.Unmarshal(raw, &start); err != nil {
			return
		}
		mu.Lock()
		gotStart = start
		mu.Unlock()

		// Request a fresh endpoint from the manager.
		reqRaw, _ := json.Marshal(extwire.MeetingAudioFrame{Type: extwire.MAFGetEndpoint, RequestID: "ep-1"})
		if err := c.Write(ctx, websocket.MessageText, reqRaw); err != nil {
			return
		}
		_, raw, err = c.Read(ctx)
		if err != nil {
			return
		}
		var epResp extwire.MeetingAudioFrame
		if err := json.Unmarshal(raw, &epResp); err != nil {
			return
		}
		mu.Lock()
		gotEndpointURL = epResp.URL
		mu.Unlock()

		readyRaw, _ := json.Marshal(extwire.MeetingAudioFrame{Type: extwire.MAFReady, Protocol: extwire.MeetingAudioProtocol})
		_ = c.Write(ctx, websocket.MessageText, readyRaw)

		// Stream two 100ms 16 kHz mono PCM16LE chunks separated by a seek.
		chunk := make([]byte, 3200)
		chunk[0], chunk[1] = 0x10, 0x20
		_ = c.Write(ctx, websocket.MessageBinary, chunk)
		seekPos := 5.5
		seekRaw, _ := json.Marshal(extwire.MeetingAudioFrame{Type: extwire.MAFSeek, At: &seekPos})
		_ = c.Write(ctx, websocket.MessageText, seekRaw)
		_ = c.Write(ctx, websocket.MessageBinary, chunk)
		pcmSent.Store(true)

		// Wait for graceful stop and reply done.
		for {
			_, raw, err := c.Read(ctx)
			if err != nil {
				return
			}
			var msg extwire.MeetingAudioFrame
			if json.Unmarshal(raw, &msg) == nil && msg.Type == extwire.MAFStop {
				gotStop.Store(true)
				doneRaw, _ := json.Marshal(extwire.MeetingAudioFrame{Type: extwire.MAFDone})
				_ = c.Write(ctx, websocket.MessageText, doneRaw)
				return
			}
		}
	}))
	t.Cleanup(extSrv.Close)

	capPort := newFakeCapturePort(true)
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
		dialAudio: func(dctx context.Context, kind string) (meetingAudioConn, error) {
			wsURL := "ws" + strings.TrimPrefix(extSrv.URL, "http")
			c, _, err := websocket.Dial(dctx, wsURL, nil)
			if err != nil {
				return nil, err
			}
			return &testWSMeetingAudioConn{conn: c}, nil
		},
	}

	svc := NewService(host)
	svc.SetIntervals(20*time.Millisecond, 50*time.Millisecond)
	svc.SetAudioRetryDelay(20 * time.Millisecond)
	svc.Start(ctx)

	svc.OnInvite(ctx, larkmeetingwire.Invite{
		EventID:       "evt_audio_1",
		MeetingNo:     "123456789",
		CallID:        "call_audio_1",
		Topic:         "Audio Ext Sync",
		InviterOpenID: "ou_owner",
		InviterName:   "Alex",
	})

	feed := <-capPort.lastFeedOpened
	waitUntil(t, "PCM and seek forwarded to capture feed", func() bool {
		feed.mu.Lock()
		defer feed.mu.Unlock()
		return pcmSent.Load() && len(feed.audio) >= 2 && len(feed.seeks) == 1
	})

	svc.OnEnded(ctx, larkmeetingwire.Ended{MeetingID: larkmeetingwire.MeetingID(feishu.joinMeetingID)})
	if err := svc.Wait(ctx); err != nil {
		t.Fatalf("svc.Wait: %v", err)
	}

	mu.Lock()
	start := gotStart
	epURL := gotEndpointURL
	mu.Unlock()
	if start.Type != extwire.MAFStart || start.Protocol != extwire.MeetingAudioProtocol ||
		string(start.Kind) != string(recordingwire.CaptureKindLark) || start.SampleRate != 16000 ||
		string(start.MeetingID) != feishu.joinMeetingID {
		t.Fatalf("unexpected start frame: %+v", start)
	}
	if epURL != feishu.realtimeEndpoint {
		t.Fatalf("endpoint URL = %q, want %q", epURL, feishu.realtimeEndpoint)
	}
	if !gotStop.Load() {
		t.Fatal("extension did not receive graceful stop frame on wrap-up")
	}

	feed.mu.Lock()
	audioCount := len(feed.audio)
	seeks := append([]float64(nil), feed.seeks...)
	ended := feed.ended
	feed.mu.Unlock()
	if audioCount < 2 {
		t.Fatalf("feed audio chunks = %d, want >= 2", audioCount)
	}
	if len(seeks) != 1 || seeks[0] != 5.5 {
		t.Fatalf("feed seeks = %v, want [5.5]", seeks)
	}
	if !ended {
		t.Fatal("capture feed was not ended on wrap-up")
	}

	host.logMu.Lock()
	allLogs := strings.Join(host.logs, "\n")
	host.logMu.Unlock()
	if strings.Contains(allLogs, secretTicket) || strings.Contains(allLogs, "realtime.example.com") {
		t.Fatalf("realtime endpoint URL leaked into logs:\n%s", allLogs)
	}
}

func TestAudioExtensionReconnectsAfterTransientDrop(t *testing.T) {
	feishu := newFakeFeishuServer(t)
	var dials atomic.Int32
	extSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := dials.Add(1)
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		ctx := r.Context()
		if _, _, err := c.Read(ctx); err != nil {
			return
		}
		chunk := make([]byte, 3200)
		chunk[0] = byte(n)
		_ = c.Write(ctx, websocket.MessageBinary, chunk)
		if n == 1 {
			// Simulate unexpected drop on first connection.
			return
		}
		for {
			_, raw, err := c.Read(ctx)
			if err != nil {
				return
			}
			var msg extwire.MeetingAudioFrame
			if json.Unmarshal(raw, &msg) == nil && msg.Type == extwire.MAFStop {
				doneRaw, _ := json.Marshal(extwire.MeetingAudioFrame{Type: extwire.MAFDone})
				_ = c.Write(ctx, websocket.MessageText, doneRaw)
				return
			}
		}
	}))
	t.Cleanup(extSrv.Close)

	capPort := newFakeCapturePort(true)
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
		dialAudio: func(dctx context.Context, kind string) (meetingAudioConn, error) {
			wsURL := "ws" + strings.TrimPrefix(extSrv.URL, "http")
			c, _, err := websocket.Dial(dctx, wsURL, nil)
			if err != nil {
				return nil, err
			}
			return &testWSMeetingAudioConn{conn: c}, nil
		},
	}

	svc := NewService(host)
	svc.SetIntervals(20*time.Millisecond, 50*time.Millisecond)
	svc.SetAudioRetryDelay(20 * time.Millisecond)
	svc.Start(ctx)

	svc.OnInvite(ctx, larkmeetingwire.Invite{
		EventID:       "evt_reconnect_1",
		MeetingNo:     "222333444",
		CallID:        "call_reconnect_1",
		InviterOpenID: "ou_owner",
	})

	feed := <-capPort.lastFeedOpened
	waitUntil(t, "second extension connection delivers audio", func() bool {
		feed.mu.Lock()
		defer feed.mu.Unlock()
		return dials.Load() >= 2 && len(feed.audio) >= 2
	})

	svc.OnEnded(ctx, larkmeetingwire.Ended{MeetingID: larkmeetingwire.MeetingID(feishu.joinMeetingID)})
	if err := svc.Wait(ctx); err != nil {
		t.Fatalf("svc.Wait: %v", err)
	}
}

func TestNoMeetingAudioExtensionFallsBackToDeviceCaptions(t *testing.T) {
	feishu := newFakeFeishuServer(t)
	capPort := newFakeCapturePort(true)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	host := &fakeHost{
		t:              t,
		runCtx:         ctx,
		client:         feishu.client(),
		ownerOpenID:    "ou_owner",
		botOpenID:      "ou_bot_self",
		enabled:        true,
		cap:            capPort,
		prefTr:         recordingwire.TranscriptionHub,
		noMeetingAudio: true,
	}

	svc := NewService(host)
	svc.SetIntervals(20*time.Millisecond, 50*time.Millisecond)
	svc.Start(ctx)

	svc.OnInvite(ctx, larkmeetingwire.Invite{
		EventID:       "evt_fallback_noext",
		MeetingNo:     "555666777",
		CallID:        "call_fallback_noext",
		InviterOpenID: "ou_owner",
	})

	waitUntil(t, "initial upload completed", func() bool {
		return len(capPort.allPuts()) >= 1
	})

	first := capPort.allPuts()[0]
	if first.Transcription != recordingwire.TranscriptionDevice {
		t.Fatalf("initial transcription = %q, want device fallback without meeting_audio extension", first.Transcription)
	}

	svc.OnEnded(ctx, larkmeetingwire.Ended{MeetingID: larkmeetingwire.MeetingID(feishu.joinMeetingID)})
	if err := svc.Wait(ctx); err != nil {
		t.Fatalf("svc.Wait: %v", err)
	}
}

func TestFormatRealtimeEndpointFailureSanitized(t *testing.T) {
	const secret = "secret-live-ticket-xyz"
	const secretHost = "wss://secret.example.com/ws?token=" + secret
	cases := []struct {
		name string
		ep   larkmeetingwire.RealtimeEndpoint
		err  error
		want string
	}{
		{
			name: "permission denied api code",
			err:  &botcard.APIError{Op: "realtime endpoint", Code: 99991672, Msg: "missing scope " + secretHost},
			want: " category=permission_denied code=99991672",
		},
		{
			name: "token invalid api code",
			err:  &botcard.APIError{Op: "realtime endpoint", Code: 99991663, Msg: "token expired " + secret},
			want: " category=token_invalid code=99991663",
		},
		{
			name: "rate limited api code",
			err:  &botcard.APIError{Op: "realtime endpoint", Code: 99991400, Msg: "rate limit"},
			want: " category=rate_limited code=99991400",
		},
		{
			name: "meeting state api code",
			err:  &botcard.APIError{Op: "realtime endpoint", Code: 121104, Msg: "bot not in meeting"},
			want: " category=meeting_state code=121104",
		},
		{
			name: "other api code",
			err:  &botcard.APIError{Op: "realtime endpoint", Code: 125432, Msg: "tenant policy " + secretHost},
			want: " category=api_error code=125432",
		},
		{
			name: "http 403",
			err:  &feishubot.HTTPStatusError{Op: "realtime endpoint", Status: http.StatusForbidden},
			want: " category=permission_denied http_status=403",
		},
		{
			name: "http 429",
			err:  &feishubot.HTTPStatusError{Op: "realtime endpoint", Status: http.StatusTooManyRequests},
			want: " category=rate_limited http_status=429",
		},
		{
			name: "http 502",
			err:  &feishubot.HTTPStatusError{Op: "realtime endpoint", Status: http.StatusBadGateway},
			want: " category=http_error http_status=502",
		},
		{
			name: "http decode error",
			err:  &feishubot.HTTPStatusError{Op: "realtime endpoint", Status: http.StatusOK, Err: &json.SyntaxError{Offset: 1}},
			want: " category=decode http_status=200",
		},
		{
			name: "timeout",
			err:  context.DeadlineExceeded,
			want: " category=timeout",
		},
		{
			name: "canceled",
			err:  context.Canceled,
			want: " category=canceled",
		},
		{
			name: "network url error does not leak url",
			err:  &url.Error{Op: "Get", URL: secretHost, Err: errors.New("connection refused " + secret)},
			want: " category=network",
		},
		{
			name: "missing url reports safe keys only",
			err:  &feishubot.MissingRealtimeEndpointError{Keys: []string{"endpoint_status", secretHost, "expire_at"}},
			want: " category=empty_url keys=endpoint_status,expire_at",
		},
		{
			name: "empty endpoint with nil error",
			ep:   larkmeetingwire.NewRealtimeEndpoint("   "),
			want: " category=empty_url",
		},
		{
			name: "unknown error never leaks text",
			err:  errors.New("unexpected " + secretHost),
			want: " category=unknown",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := formatRealtimeEndpointFailure(tc.ep, tc.err)
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
			if strings.Contains(got, secret) || strings.Contains(got, "secret.example.com") {
				t.Fatalf("sanitized failure leaked secret: %q", got)
			}
		})
	}
}

func TestAudioExtensionLogsSanitizedRealtimeEndpointError(t *testing.T) {
	feishu := newFakeFeishuServer(t)
	const secretMsg = "access denied for wss://leak.example.com/ws?ticket=secret-token-999"
	feishu.realtimeEndpoint = ""
	feishu.realtimeErrCode = 99991672
	feishu.realtimeErrMsg = secretMsg

	var gotCode atomic.Value
	extSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		ctx := r.Context()
		if _, _, err := c.Read(ctx); err != nil {
			return
		}
		reqRaw, _ := json.Marshal(extwire.MeetingAudioFrame{Type: extwire.MAFGetEndpoint, RequestID: "ep-fail"})
		if err := c.Write(ctx, websocket.MessageText, reqRaw); err != nil {
			return
		}
		_, raw, err := c.Read(ctx)
		if err != nil {
			return
		}
		var epResp extwire.MeetingAudioFrame
		if json.Unmarshal(raw, &epResp) == nil {
			gotCode.Store(epResp.Code)
		}
		for {
			_, raw, err := c.Read(ctx)
			if err != nil {
				return
			}
			var msg extwire.MeetingAudioFrame
			if json.Unmarshal(raw, &msg) == nil && msg.Type == extwire.MAFStop {
				doneRaw, _ := json.Marshal(extwire.MeetingAudioFrame{Type: extwire.MAFDone})
				_ = c.Write(ctx, websocket.MessageText, doneRaw)
				return
			}
		}
	}))
	t.Cleanup(extSrv.Close)

	capPort := newFakeCapturePort(true)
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
		dialAudio: func(dctx context.Context, kind string) (meetingAudioConn, error) {
			wsURL := "ws" + strings.TrimPrefix(extSrv.URL, "http")
			c, _, err := websocket.Dial(dctx, wsURL, nil)
			if err != nil {
				return nil, err
			}
			return &testWSMeetingAudioConn{conn: c}, nil
		},
	}

	svc := NewService(host)
	svc.SetIntervals(20*time.Millisecond, 50*time.Millisecond)
	svc.SetAudioRetryDelay(20 * time.Millisecond)
	svc.Start(ctx)

	svc.OnInvite(ctx, larkmeetingwire.Invite{
		EventID:       "evt_audio_err_1",
		MeetingNo:     "777888999",
		CallID:        "call_audio_err_1",
		Topic:         "Permission Check",
		InviterOpenID: "ou_owner",
	})

	waitUntil(t, "endpoint_unavailable returned", func() bool {
		v := gotCode.Load()
		return v != nil && v.(extwire.MeetingAudioCode) == extwire.MACodeEndpointUnavailable
	})

	svc.OnEnded(ctx, larkmeetingwire.Ended{MeetingID: larkmeetingwire.MeetingID(feishu.joinMeetingID)})
	if err := svc.Wait(ctx); err != nil {
		t.Fatalf("svc.Wait: %v", err)
	}

	host.logMu.Lock()
	allLogs := strings.Join(host.logs, "\n")
	host.logMu.Unlock()
	if !strings.Contains(allLogs, "meetingbot: fetch realtime endpoint failed") ||
		!strings.Contains(allLogs, "category=permission_denied code=99991672") {
		t.Fatalf("expected sanitized category and code in logs:\n%s", allLogs)
	}
	if strings.Contains(allLogs, "secret-token-999") || strings.Contains(allLogs, "leak.example.com") {
		t.Fatalf("logs leaked raw upstream error message or URL:\n%s", allLogs)
	}
}
