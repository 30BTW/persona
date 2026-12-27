package wecom

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/coder/websocket"

	"github.com/nwverse/persona-extensions/extensions/wecom/internal/wecom/api"
	"github.com/nwverse/persona-extensions/extensions/wecom/internal/wecom/api/apitest"
	"github.com/nwverse/persona/sdk/go/wire"
)

type failingSecrets struct {
	mu         sync.Mutex
	data       []byte
	failSave   error
	failDelete error
}

func (s *failingSecrets) Load(context.Context) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.data), nil
}

func (s *failingSecrets) Save(_ context.Context, d []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failSave != nil {
		return s.failSave
	}
	s.data = slices.Clone(d)
	return nil
}

func (s *failingSecrets) Delete(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failDelete != nil {
		return s.failDelete
	}
	s.data = nil
	return nil
}

type blockingErrHub struct {
	started chan struct{}
	release chan struct{}
	mu      sync.Mutex
	err     error
	msgs    []wire.ChannelMessage
}

func (h *blockingErrHub) Receive(_ context.Context, m wire.ChannelMessage) error {
	select {
	case h.started <- struct{}{}:
	default:
	}
	<-h.release
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.err != nil {
		return h.err
	}
	h.msgs = append(h.msgs, m)
	return nil
}

func (h *blockingErrHub) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.msgs)
}

func TestLogoutCancelsInFlightMediaDownloadAndBlocksLateHubDelivery(t *testing.T) {
	f := apitest.New(t)
	downloadStarted := make(chan struct{}, 1)
	releaseDownload := make(chan struct{})
	downloadCanceled := make(chan bool, 1)

	plain := []byte("\x89PNG\r\n\x1a\nprivate-owner-image")
	keyStr, keyBytes := apitest.Key("blocked-img")
	enc := api.Encrypt(plain, keyBytes)

	mediaSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case downloadStarted <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
			select {
			case downloadCanceled <- true:
			default:
			}
			return
		case <-releaseDownload:
			select {
			case downloadCanceled <- false:
			default:
			}
		}
		_, _ = w.Write(enc)
	}))
	t.Cleanup(func() {
		select {
		case <-releaseDownload:
		default:
			close(releaseDownload)
		}
		mediaSrv.Close()
	})

	pool := x509.NewCertPool()
	pool.AddCert(f.Server.Certificate())
	pool.AddCert(mediaSrv.Certificate())
	sharedClient := &http.Client{
		Transport: &http.Transport{
			TLSClientConfig:     &tls.Config{RootCAs: pool},
			TLSHandshakeTimeout: 5 * time.Second,
		},
	}

	hub := &memHub{}
	sec := &memSecrets{}
	bot := New(Options{
		Hub:        hub,
		KickedWait: time.Hour,
		Code:       func() string { return code },
		NewClient: func(id, secret string) (*api.Client, error) {
			opt := f.Options(id, secret)
			opt.HTTP = sharedClient
			opt.MediaHosts = []string{"127.0.0.1"}
			return api.New(opt)
		},
	}, sec)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		bot.Run(ctx)
	}()

	if _, err := bot.LoginStep(ctx, stepCreds, map[string]string{"bot_id": apitest.BotID, "secret": apitest.Secret}); err != nil {
		t.Fatal(err)
	}
	f.WaitConnected(t)
	f.WaitConnected(t)
	apitest.Eventually(t, "session", func() bool {
		bot.mu.Lock()
		defer bot.mu.Unlock()
		return bot.session != nil
	})
	f.Text(t, "m-pair", ownerID, code)
	apitest.Eventually(t, "paired", func() bool { return bot.Status(ctx).State == wire.ConnectorStateOk })

	f.Message(t, "m-media", ownerID, map[string]any{
		"msgtype": "image",
		"image":   map[string]string{"url": mediaSrv.URL + "/pic", "aeskey": keyStr},
	})

	select {
	case <-downloadStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("media download did not start")
	}

	if err := bot.Logout(ctx); err != nil {
		t.Fatal(err)
	}

	select {
	case canceled := <-downloadCanceled:
		if !canceled {
			t.Fatal("Logout did not cancel in-flight media download context")
		}
	case <-time.After(5 * time.Second):
		close(releaseDownload)
		t.Fatal("Logout did not cancel in-flight media download before timeout")
	}
	close(releaseDownload)

	cancel()
	select {
	case <-runDone:
	case <-time.After(5 * time.Second):
		t.Fatal("Bot.Run did not drain and exit after context cancellation")
	}

	if got := hub.messages(); len(got) != 0 {
		t.Fatalf("logged-out owner's message reached hub after Logout: %+v", got)
	}
	if raw, _ := sec.Load(context.Background()); len(raw) != 0 {
		t.Fatalf("Logout secret was resurrected: %s", string(raw))
	}
}

func TestStaleGenerationHubFailureDoesNotLeakIntoNewSession(t *testing.T) {
	f := apitest.New(t)
	hub := &blockingErrHub{
		started: make(chan struct{}, 1),
		release: make(chan struct{}),
		err:     errors.New("hub unavailable"),
	}
	sec := &memSecrets{}
	bot := New(Options{
		Hub:        hub,
		KickedWait: time.Hour,
		Code:       func() string { return code },
		NewClient:  func(id, secret string) (*api.Client, error) { return api.New(f.Options(id, secret)) },
	}, sec)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		bot.Run(ctx)
	}()

	if _, err := bot.LoginStep(ctx, stepCreds, map[string]string{"bot_id": apitest.BotID, "secret": apitest.Secret}); err != nil {
		t.Fatal(err)
	}
	f.WaitConnected(t)
	f.WaitConnected(t)
	apitest.Eventually(t, "gen1 session", func() bool {
		bot.mu.Lock()
		defer bot.mu.Unlock()
		return bot.session != nil
	})
	f.Text(t, "m-pair-1", ownerID, code)
	apitest.Eventually(t, "gen1 paired", func() bool { return bot.Status(ctx).State == wire.ConnectorStateOk })

	// Trigger an owner message that blocks inside Hub.Receive and will return an error.
	f.Text(t, "m-fail", ownerID, "hello")
	select {
	case <-hub.started:
	case <-time.After(5 * time.Second):
		t.Fatal("Hub.Receive did not start")
	}

	// Logout and rebind a new generation while the old Hub.Receive is still blocked.
	if err := bot.Logout(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := bot.LoginStep(ctx, stepCreds, map[string]string{"bot_id": apitest.BotID, "secret": apitest.Secret}); err != nil {
		t.Fatal(err)
	}
	f.WaitConnected(t)
	f.WaitConnected(t)
	apitest.Eventually(t, "gen2 session", func() bool {
		bot.mu.Lock()
		defer bot.mu.Unlock()
		return bot.session != nil
	})

	sentBeforeRelease := len(f.Sent())
	close(hub.release)

	// Send a fresh message on gen2 and wait for it to be processed so we know the worker drained the stale m-fail first.
	f.Text(t, "m-pair-2", "new-owner", code)
	apitest.Eventually(t, "gen2 paired", func() bool { return bot.Status(ctx).State == wire.ConnectorStateOk })

	for _, sent := range f.Sent()[sentBeforeRelease:] {
		if sent.Text == msg("chat.hub_error") {
			t.Fatalf("stale generation sent chat.hub_error on the new session: %+v", sent)
		}
	}
	bot.mu.Lock()
	leaked := bot.hubErrorTold["m-fail"]
	bot.mu.Unlock()
	if leaked {
		t.Fatal("stale generation polluted new generation's hubErrorTold map")
	}

	cancel()
	<-runDone
}

func TestLoginStepAndLogoutSecretPersistenceAtomic(t *testing.T) {
	f := apitest.New(t)
	sec := &failingSecrets{}
	hub := &memHub{}
	bot := New(Options{
		Hub:        hub,
		KickedWait: time.Hour,
		Code:       func() string { return code },
		NewClient:  func(id, secret string) (*api.Client, error) { return api.New(f.Options(id, secret)) },
	}, sec)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		bot.Run(ctx)
	}()

	// Initial valid bind + pair succeeds.
	if p, err := bot.LoginStep(ctx, stepCreds, map[string]string{"bot_id": apitest.BotID, "secret": apitest.Secret}); err != nil || p.Kind != wire.ConnectorPromptKindDeviceCode {
		t.Fatalf("initial LoginStep: %+v, %v", p, err)
	}
	f.WaitConnected(t)
	f.WaitConnected(t)
	apitest.Eventually(t, "session", func() bool {
		bot.mu.Lock()
		defer bot.mu.Unlock()
		return bot.session != nil
	})
	f.Text(t, "m-pair", ownerID, code)
	apitest.Eventually(t, "paired", func() bool { return bot.Status(ctx).State == wire.ConnectorStateOk })

	// 1. Re-binding when secrets.Save fails must return an error and keep the existing paired binding intact.
	sec.mu.Lock()
	sec.failSave = errors.New("sealed store unavailable")
	sec.mu.Unlock()
	if _, err := bot.LoginStep(ctx, stepCreds, map[string]string{"bot_id": apitest.BotID, "secret": apitest.Secret}); err == nil {
		t.Fatal("LoginStep succeeded even though secrets.Save failed")
	}
	f.WaitConnected(t) // check
	f.WaitConnected(t) // resumed previous session
	apitest.Eventually(t, "resumed ok", func() bool { return bot.Status(ctx).State == wire.ConnectorStateOk })
	bot.mu.Lock()
	ownerStillSet := bot.st.Owner != nil && bot.st.Owner.UserID == ownerID
	bot.mu.Unlock()
	if !ownerStillSet {
		t.Fatal("failed LoginStep wiped existing paired owner in memory")
	}

	// 2. Logout when secrets.Delete fails must return an error and NOT falsely claim NotSignedIn.
	sec.mu.Lock()
	sec.failSave = nil
	sec.failDelete = errors.New("delete failed")
	sec.mu.Unlock()
	if err := bot.Logout(ctx); err == nil {
		t.Fatal("Logout succeeded even though secrets.Delete failed")
	}
	if st := bot.Status(ctx); st.State == wire.ConnectorStateNotSignedIn {
		t.Fatalf("Logout reported NotSignedIn even though secrets.Delete failed: %+v", st)
	}

	cancel()
	<-runDone
}

func TestChannelSendCallerCancelDoesNotPoisonSharedInFlightOrRetry(t *testing.T) {
	// 1. Already-canceled channel.send must NOT poison sentRefs for subsequent retries.
	r := newRig(t)
	r.pair()
	p := &program{bot: r.bot}
	raw, _ := json.Marshal(wire.ChannelSendParams{Contribution: ID, Ref: "ref-pre-cancel", Text: "deliver me", Kind: wire.ChannelSendKindAnswer})
	canceledCtx, cancelReq := context.WithCancel(context.Background())
	cancelReq()

	nBefore := len(r.sentTo(ownerID))
	if _, err := p.channel(canceledCtx, "send", raw); err == nil {
		t.Fatal("channel.send with canceled ctx unexpectedly succeeded")
	}
	if _, err := p.channel(context.Background(), "send", raw); err != nil {
		t.Fatalf("retry after pre-canceled channel.send failed: %v", err)
	}
	if got := len(r.sentTo(ownerID)) - nBefore; got != 1 {
		t.Fatalf("delivered %d times after pre-canceled retry, want 1", got)
	}

	// 2. Canceling Caller 1 while WeCom ack is in flight must not abort Caller 2 waiting on the same ref.
	frameArrived := make(chan struct{}, 1)
	releaseAck := make(chan struct{})
	var deliveriesMu sync.Mutex
	deliveries := 0

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		conn, err := websocket.Accept(w, req, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		ctx := req.Context()
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			var fr api.Frame
			if json.Unmarshal(data, &fr) != nil {
				continue
			}
			zero := 0
			switch fr.Cmd {
			case "aibot_subscribe", "ping":
				ans, _ := json.Marshal(api.Frame{Headers: map[string]string{"req_id": fr.ReqID()}, ErrCode: &zero, ErrMsg: "ok"})
				_ = conn.Write(ctx, websocket.MessageText, ans)
			case "aibot_send_msg":
				deliveriesMu.Lock()
				deliveries++
				deliveriesMu.Unlock()
				select {
				case frameArrived <- struct{}{}:
				default:
				}
				select {
				case <-releaseAck:
				case <-ctx.Done():
					return
				}
				ans, _ := json.Marshal(api.Frame{Headers: map[string]string{"req_id": fr.ReqID()}, ErrCode: &zero, ErrMsg: "ok"})
				_ = conn.Write(ctx, websocket.MessageText, ans)
			}
		}
	}))
	t.Cleanup(func() {
		select {
		case <-releaseAck:
		default:
			close(releaseAck)
		}
		srv.Close()
	})

	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	wsClient := &http.Client{
		Transport: &http.Transport{
			TLSClientConfig:     &tls.Config{RootCAs: pool},
			TLSHandshakeTimeout: 5 * time.Second,
		},
	}

	bot2 := New(Options{
		Hub:        &memHub{},
		KickedWait: time.Hour,
		Code:       func() string { return code },
		NewClient: func(id, secret string) (*api.Client, error) {
			return api.New(api.Options{
				BotID:       id,
				Secret:      secret,
				URL:         "wss://" + strings.TrimPrefix(srv.URL, "https://") + "/",
				HTTP:        wsClient,
				DialTimeout: 3 * time.Second,
				AnswerWait:  3 * time.Second,
			})
		},
	}, &memSecrets{})
	bot2.mu.Lock()
	bot2.loaded = true
	bot2.st = state{BotID: "b1", Secret: "s1", Owner: &owner{UserID: ownerID}}
	bot2.mu.Unlock()

	runCtx, runCancel := context.WithCancel(context.Background())
	defer runCancel()
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		bot2.Run(runCtx)
	}()
	apitest.Eventually(t, "delayed server session", func() bool {
		bot2.mu.Lock()
		defer bot2.mu.Unlock()
		return bot2.session != nil
	})

	p2 := &program{bot: bot2}
	raw2, _ := json.Marshal(wire.ChannelSendParams{Contribution: ID, Ref: "ref-coalesce", Text: "once only", Kind: wire.ChannelSendKindAnswer})

	ctx1, cancel1 := context.WithCancel(context.Background())
	done1 := make(chan error, 1)
	go func() {
		_, err := p2.channel(ctx1, "send", raw2)
		done1 <- err
	}()

	select {
	case <-frameArrived:
	case <-time.After(5 * time.Second):
		t.Fatal("first send frame never arrived at fake server")
	}

	done2 := make(chan error, 1)
	go func() {
		_, err := p2.channel(context.Background(), "send", raw2)
		done2 <- err
	}()

	// Cancel Caller 1 while Caller 2 is coalescing on the in-flight ref; then release WeCom's ack.
	cancel1()
	select {
	case err := <-done1:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("caller 1 err = %v, want context.Canceled", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("caller 1 did not observe its own cancellation")
	}

	close(releaseAck)

	select {
	case err := <-done2:
		if err != nil {
			t.Fatalf("coalesced caller 2 failed after caller 1 canceled: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("caller 2 did not finish after ack release")
	}

	deliveriesMu.Lock()
	gotDeliveries := deliveries
	deliveriesMu.Unlock()
	if gotDeliveries != 1 {
		t.Fatalf("coalesced ref sent %d times, want 1", gotDeliveries)
	}

	runCancel()
	<-runDone
}

func TestStrictJSONEnvelopeAndLoadState(t *testing.T) {
	p := &program{}
	if _, err := p.init(context.Background(), nil, nil); err == nil {
		t.Fatal("program.init accepted nil Init and Hub")
	}

	r := newRig(t)
	r.pair()
	p = &program{bot: r.bot}
	ctx := context.Background()

	// Forward-compatible extra hub envelope fields must still be accepted (rolling-upgrade compatibility).
	if _, err := p.connector(ctx, "status", []byte(`{"contribution":"wecom","future_field":123}`)); err != nil {
		t.Fatalf("forward-compatible extra field rejected on status: %v", err)
	}
	if _, err := p.channel(ctx, "typing", []byte(`{"contribution":"wecom","future_flag":true}`)); err != nil {
		t.Fatalf("forward-compatible extra field rejected on typing: %v", err)
	}

	// Reject contribution shadowing, Unicode SimpleFold shadowing (long s U+017F -> s), duplicate keys,
	// non-object JSON, null, invalid JSON, and whitespace-only ref.
	badConnector := []struct {
		name   string
		method string
		raw    string
	}{
		{"contribution case shadow", "status", `{"contribution":"other","CONTRIBUTION":"wecom"}`},
		{"contribution duplicate", "status", `{"contribution":"other","contribution":"wecom"}`},
		{"status invalid json", "status", `not-json`},
		{"status array", "status", `[1,2]`},
		{"status null", "status", `null`},
		{"login unicode fold long s", "login.step", `{"step":"creds","\u017ftep":"pair","values":{"bot_id":"b","secret":"s"}}`},
		{"login duplicate nested key", "login.step", `{"step":"creds","values":{"bot_id":"a","bot_id":"b","secret":"s"}}`},
		{"login null", "login.step", `null`},
		{"logout invalid json", "logout", `{bad`},
	}
	for _, tt := range badConnector {
		t.Run("connector_"+tt.name, func(t *testing.T) {
			if _, err := p.connector(ctx, tt.method, []byte(tt.raw)); err == nil {
				t.Fatalf("connector(%s, %s) succeeded, want strict JSON rejection", tt.method, tt.raw)
			}
		})
	}

	badChannel := []struct {
		name   string
		method string
		raw    string
	}{
		{"send contribution case shadow", "send", `{"contribution":"other","CONTRIBUTION":"wecom","ref":"r1","text":"hi"}`},
		{"send ref case shadow", "send", `{"contribution":"wecom","ref":"r1","REF":"r2","text":"hi"}`},
		{"send unicode fold long s", "send", `{"contribution":"wecom","ref":"r1","text":"hi","ſ":"x","S":"y"}`},
		{"send whitespace ref", "send", `{"contribution":"wecom","ref":"   ","text":"hi"}`},
		{"send null", "send", `null`},
		{"typing non-object", "typing", `[]`},
	}
	for _, tt := range badChannel {
		t.Run("channel_"+tt.name, func(t *testing.T) {
			if _, err := p.channel(ctx, tt.method, []byte(tt.raw)); err == nil {
				t.Fatalf("channel(%s, %s) succeeded, want strict JSON rejection", tt.method, tt.raw)
			}
		})
	}

	// Sealed state containing JSON "null" must be treated as unreadable and preserved, not silently reset.
	sec := &memSecrets{data: []byte("null")}
	bot := New(Options{KickedWait: time.Hour}, sec)
	if err := bot.load(ctx); err != nil {
		t.Fatalf("load(null): %v", err)
	}
	if st := bot.Status(ctx); st.State != wire.ConnectorStateError {
		t.Fatalf("Status after loading 'null' secret = %+v, want ConnectorStateError", st)
	}
	if string(sec.data) != "null" {
		t.Fatalf("unreadable 'null' secret was modified: %q", string(sec.data))
	}
}

func TestStrictJSONUnicodeFoldOrbitCompleteness(t *testing.T) {
	checkedPairs := 0
	nonASCIIPairs := 0
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if !utf8.ValidRune(r) {
			continue
		}
		next := unicode.SimpleFold(r)
		if next == r {
			continue
		}
		checkedPairs++
		if foldKey(string(r)) != foldKey(string(next)) {
			t.Fatalf("foldKey mismatch for SimpleFold pair U+%04X -> U+%04X: %q vs %q", r, next, foldKey(string(r)), foldKey(string(next)))
		}
		if r >= utf8.RuneSelf || next >= utf8.RuneSelf {
			nonASCIIPairs++
		}
	}
	if checkedPairs < 2000 || nonASCIIPairs < 1000 {
		t.Fatalf("anti-vacuity: too few Unicode SimpleFold pairs checked (total=%d, nonASCII=%d)", checkedPairs, nonASCIIPairs)
	}

	// Representative cross-ASCII / multi-element Unicode fold collisions must be rejected.
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"latin long s vs s", `{"step":"creds","ſtep":"pair"}`},
		{"kelvin sign vs k", `{"k":1,"K":2}`},
		{"greek sigma variants", `{"σ":1,"ς":2}`},
		{"nested kelvin collision", `{"values":{"k":"a","K":"b"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out map[string]any
			if err := decodeStrictEnvelope([]byte(tc.raw), &out, maxConnectorParamBytes, false); err == nil {
				t.Fatalf("decodeStrictEnvelope accepted Unicode fold collision %s", tc.raw)
			}
		})
	}
}

func TestServeStaleGenerationDoesNotClobberProblemOrSession(t *testing.T) {
	// Verify that when a connection drops (e.g. kicked) right as Logout/rebind advances sessionGen,
	// the dying serve loop never leaves a stale problem or wipes the newer generation's session.
	r := newRig(t)
	r.pair()
	r.f.Kick(t)
	apitest.Eventually(t, "kicked problem recorded", func() bool {
		return r.bot.Status(context.Background()).Error == msg("wecom.kicked")
	})
	if err := r.bot.Logout(context.Background()); err != nil {
		t.Fatal(err)
	}
	r.bot.mu.Lock()
	problemAfterLogout := r.bot.problem
	sessionAfterLogout := r.bot.session
	r.bot.mu.Unlock()
	if problemAfterLogout != "" || sessionAfterLogout != nil {
		t.Fatalf("after Logout: problem=%q session=%v, want empty and nil", problemAfterLogout, sessionAfterLogout)
	}

	// Re-bind and confirm the bot reaches Ok with no stale problem from the kicked generation.
	if p := r.login(apitest.Secret); p.Kind != wire.ConnectorPromptKindDeviceCode {
		t.Fatalf("re-login after logout: %+v", p)
	}
	r.f.WaitConnected(t)
	r.f.WaitConnected(t)
	apitest.Eventually(t, "re-bound session", func() bool {
		r.bot.mu.Lock()
		defer r.bot.mu.Unlock()
		return r.bot.session != nil
	})
	sentBefore := len(r.sentTo(ownerID))
	r.f.Text(t, "m-pair-rebound", ownerID, code)
	apitest.Eventually(t, "re-paired reply", func() bool { return len(r.sentTo(ownerID)) > sentBefore })
	if st := r.bot.Status(context.Background()); st.State != wire.ConnectorStateOk || st.Error != "" {
		t.Fatalf("status after re-pair = %+v, want Ok with empty error", st)
	}
}

type hookedSecrets struct {
	mu     sync.Mutex
	data   []byte
	onSave func(data []byte) error
	saves  int
}

func (s *hookedSecrets) Load(context.Context) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.data), nil
}

func (s *hookedSecrets) Save(_ context.Context, d []byte) error {
	s.mu.Lock()
	hook := s.onSave
	s.mu.Unlock()
	if hook != nil {
		if err := hook(slices.Clone(d)); err != nil {
			return err
		}
	}
	s.mu.Lock()
	s.data = slices.Clone(d)
	s.saves++
	s.mu.Unlock()
	return nil
}

func (s *hookedSecrets) Delete(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data = nil
	return nil
}

func (s *hookedSecrets) setHook(fn func(data []byte) error) {
	s.mu.Lock()
	s.onSave = fn
	s.mu.Unlock()
}

type gatingHub struct {
	mu      sync.Mutex
	gateID  string
	started chan struct{}
	release chan struct{}
	msgs    []wire.ChannelMessage
}

func (h *gatingHub) Receive(_ context.Context, m wire.ChannelMessage) error {
	h.mu.Lock()
	gate := h.gateID != "" && m.ID == h.gateID
	started := h.started
	release := h.release
	h.mu.Unlock()
	if gate {
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
	}
	h.mu.Lock()
	h.msgs = append(h.msgs, m)
	h.mu.Unlock()
	return nil
}

func (h *gatingHub) countID(id string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, m := range h.msgs {
		if m.ID == id {
			n++
		}
	}
	return n
}

func TestRebindPreservesSeenIDsRecordedDuringSaveWindow(t *testing.T) {
	f := apitest.New(t)
	hub := &gatingHub{
		gateID:  "m-during-rebind",
		started: make(chan struct{}, 1),
		release: make(chan struct{}),
	}
	sec := &hookedSecrets{}
	bot := New(Options{
		Hub:        hub,
		KickedWait: time.Hour,
		Code:       func() string { return code },
		NewClient:  func(id, secret string) (*api.Client, error) { return api.New(f.Options(id, secret)) },
	}, sec)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		bot.Run(ctx)
	}()
	t.Cleanup(func() {
		select {
		case <-hub.release:
		default:
			close(hub.release)
		}
		cancel()
		<-runDone
	})

	// Initial bind, pair, and deliver m-before.
	if _, err := bot.LoginStep(ctx, stepCreds, map[string]string{"bot_id": apitest.BotID, "secret": apitest.Secret}); err != nil {
		t.Fatal(err)
	}
	f.WaitConnected(t)
	f.WaitConnected(t)
	apitest.Eventually(t, "initial session", func() bool {
		bot.mu.Lock()
		defer bot.mu.Unlock()
		return bot.session != nil
	})
	f.Text(t, "m-pair-1", ownerID, code)
	apitest.Eventually(t, "initial paired", func() bool { return bot.Status(ctx).State == wire.ConnectorStateOk })

	f.Text(t, "m-before", ownerID, "before rebind")
	apitest.Eventually(t, "m-before seen", func() bool {
		bot.mu.Lock()
		defer bot.mu.Unlock()
		return slices.Contains(bot.st.Seen, "m-before")
	})

	// Deliver m-during-rebind and hold it inside Hub.Receive before rebinding starts.
	f.Text(t, "m-during-rebind", ownerID, "in flight during rebind")
	select {
	case <-hub.started:
	case <-time.After(5 * time.Second):
		t.Fatal("m-during-rebind never reached Hub.Receive")
	}

	// Trap the first sealed-state Save of same-bot LoginStep(stepCreds).
	saveEntered := make(chan struct{}, 1)
	releaseSave := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-releaseSave:
		default:
			close(releaseSave)
		}
	})
	var hookOnce sync.Once
	sec.setHook(func(data []byte) error {
		var st state
		if json.Unmarshal(data, &st) == nil && st.Owner == nil && st.BotID == apitest.BotID {
			hookOnce.Do(func() {
				saveEntered <- struct{}{}
				<-releaseSave
			})
		}
		return nil
	})

	rebindDone := make(chan error, 1)
	go func() {
		_, err := bot.LoginStep(ctx, stepCreds, map[string]string{"bot_id": apitest.BotID, "secret": apitest.Secret})
		rebindDone <- err
	}()

	select {
	case <-saveEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("LoginStep did not reach secrets.Save")
	}

	// While LoginStep is blocked inside secrets.Save (after snapshotting next.Seen), let the
	// message worker finish Hub.Receive and record m-during-rebind into b.st.Seen.
	close(hub.release)
	apitest.Eventually(t, "m-during-rebind marked seen during rebind Save window", func() bool {
		bot.mu.Lock()
		defer bot.mu.Unlock()
		return slices.Contains(bot.st.Seen, "m-during-rebind")
	})

	// Release LoginStep's sealed-state Save and wait for rebinding to complete.
	close(releaseSave)
	select {
	case err := <-rebindDone:
		if err != nil {
			t.Fatalf("rebind LoginStep failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("rebind LoginStep did not finish")
	}

	// 1. In-memory Seen must preserve both m-before and m-during-rebind.
	bot.mu.Lock()
	memSeen := slices.Clone(bot.st.Seen)
	bot.mu.Unlock()
	if !slices.Contains(memSeen, "m-during-rebind") || !slices.Contains(memSeen, "m-before") {
		t.Fatalf("in-memory Seen lost IDs recorded during rebind: %v", memSeen)
	}

	// 2. Persisted sealed state (reloaded into a fresh Bot simulating restart) must also preserve both IDs.
	restarted := New(Options{KickedWait: time.Hour}, sec)
	if err := restarted.load(ctx); err != nil {
		t.Fatalf("restarted.load: %v", err)
	}
	restarted.mu.Lock()
	persistedSeen := slices.Clone(restarted.st.Seen)
	restarted.mu.Unlock()
	if !slices.Contains(persistedSeen, "m-during-rebind") || !slices.Contains(persistedSeen, "m-before") {
		t.Fatalf("persisted Seen lost IDs recorded during rebind: %v", persistedSeen)
	}

	// 3. Re-pair and redeliver m-during-rebind; hub must NOT receive a second copy.
	f.WaitConnected(t) // check
	f.WaitConnected(t) // resumed long connection
	apitest.Eventually(t, "post-rebind session", func() bool {
		bot.mu.Lock()
		defer bot.mu.Unlock()
		return bot.session != nil
	})
	sentBefore := len(f.Sent())
	f.Text(t, "m-pair-2", ownerID, code)
	apitest.Eventually(t, "re-paired", func() bool {
		return len(f.Sent()) > sentBefore && bot.Status(ctx).State == wire.ConnectorStateOk
	})

	f.Text(t, "m-during-rebind", ownerID, "redelivered copy")
	f.Text(t, "m-after-rebind", ownerID, "fresh message")
	apitest.Eventually(t, "m-after-rebind delivered", func() bool {
		return hub.countID("m-after-rebind") == 1
	})
	if got := hub.countID("m-during-rebind"); got != 1 {
		t.Fatalf("m-during-rebind forwarded %d times across rebind, want 1", got)
	}
}

func TestRebindPreservesSeenWhenHubCompletesAcrossCommit(t *testing.T) {
	// Even if Hub.Receive completes right after same-bot LoginStep commits and advances sessionGen,
	// the message ID already accepted by the hub must still be preserved in memory and persistence.
	f := apitest.New(t)
	hub := &gatingHub{
		gateID:  "m-across-commit",
		started: make(chan struct{}, 1),
		release: make(chan struct{}),
	}
	sec := &hookedSecrets{}
	bot := New(Options{
		Hub:        hub,
		KickedWait: time.Hour,
		Code:       func() string { return code },
		NewClient:  func(id, secret string) (*api.Client, error) { return api.New(f.Options(id, secret)) },
	}, sec)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		bot.Run(ctx)
	}()
	t.Cleanup(func() {
		select {
		case <-hub.release:
		default:
			close(hub.release)
		}
		cancel()
		<-runDone
	})

	if _, err := bot.LoginStep(ctx, stepCreds, map[string]string{"bot_id": apitest.BotID, "secret": apitest.Secret}); err != nil {
		t.Fatal(err)
	}
	f.WaitConnected(t)
	f.WaitConnected(t)
	apitest.Eventually(t, "session", func() bool {
		bot.mu.Lock()
		defer bot.mu.Unlock()
		return bot.session != nil
	})
	f.Text(t, "m-pair-1", ownerID, code)
	apitest.Eventually(t, "paired", func() bool { return bot.Status(ctx).State == wire.ConnectorStateOk })

	f.Text(t, "m-across-commit", ownerID, "delivered right as rebind commits")
	select {
	case <-hub.started:
	case <-time.After(5 * time.Second):
		t.Fatal("m-across-commit never reached Hub.Receive")
	}

	// Complete same-bot rebind before Hub.Receive returns.
	if _, err := bot.LoginStep(ctx, stepCreds, map[string]string{"bot_id": apitest.BotID, "secret": apitest.Secret}); err != nil {
		t.Fatalf("same-bot rebind: %v", err)
	}
	f.WaitConnected(t)
	f.WaitConnected(t)
	apitest.Eventually(t, "rebound session", func() bool {
		bot.mu.Lock()
		defer bot.mu.Unlock()
		return bot.session != nil
	})

	// Release Hub.Receive so the hub has accepted m-across-commit after sessionGen advanced.
	close(hub.release)

	// Verify m-across-commit is persisted by the post-rebind Seen save itself before any subsequent
	// pairing message triggers another Save.
	apitest.Eventually(t, "m-across-commit persisted before re-pair", func() bool {
		raw, err := sec.Load(ctx)
		if err != nil || len(raw) == 0 {
			return false
		}
		var st state
		return json.Unmarshal(raw, &st) == nil && slices.Contains(st.Seen, "m-across-commit")
	})

	// Re-pair and verify m-across-commit is recorded in memory and persisted state and not redelivered.
	sentBefore := len(f.Sent())
	f.Text(t, "m-pair-2", ownerID, code)
	apitest.Eventually(t, "re-paired", func() bool {
		return len(f.Sent()) > sentBefore && bot.Status(ctx).State == wire.ConnectorStateOk
	})

	bot.mu.Lock()
	memSeen := slices.Clone(bot.st.Seen)
	bot.mu.Unlock()
	if !slices.Contains(memSeen, "m-across-commit") {
		t.Fatalf("in-memory Seen missing m-across-commit: %v", memSeen)
	}
	restarted := New(Options{KickedWait: time.Hour}, sec)
	if err := restarted.load(ctx); err != nil {
		t.Fatalf("restarted.load: %v", err)
	}
	restarted.mu.Lock()
	persistedSeen := slices.Clone(restarted.st.Seen)
	restarted.mu.Unlock()
	if !slices.Contains(persistedSeen, "m-across-commit") {
		t.Fatalf("persisted Seen missing m-across-commit: %v", persistedSeen)
	}

	f.Text(t, "m-across-commit", ownerID, "redelivered")
	f.Text(t, "m-fence", ownerID, "fence")
	apitest.Eventually(t, "m-fence delivered", func() bool { return hub.countID("m-fence") == 1 })
	if got := hub.countID("m-across-commit"); got != 1 {
		t.Fatalf("m-across-commit forwarded %d times, want 1", got)
	}
}

func TestRebindMergeSeenCapsAtMaxSeenAndIsolatesDifferentBot(t *testing.T) {
	f := apitest.New(t)
	sec := &hookedSecrets{}
	bot := New(Options{
		Hub:        &memHub{},
		KickedWait: time.Hour,
		Code:       func() string { return code },
		NewClient: func(_, secret string) (*api.Client, error) {
			return api.New(f.Options(apitest.BotID, secret))
		},
	}, sec)

	ctx := context.Background()
	initialSeen := make([]string, maxSeen)
	for i := range initialSeen {
		initialSeen[i] = "old-" + strconv.Itoa(i)
	}
	bot.mu.Lock()
	bot.loaded = true
	bot.st = state{BotID: apitest.BotID, Secret: apitest.Secret, Owner: &owner{UserID: ownerID}, Seen: slices.Clone(initialSeen)}
	bot.mu.Unlock()

	// 1. Same-bot rebind when Save window receives a new Seen ID at maxSeen boundary must keep the cap.
	var injected sync.Once
	sec.setHook(func(data []byte) error {
		injected.Do(func() {
			bot.mu.Lock()
			bot.markSeenLocked("overflow-new")
			bot.mu.Unlock()
		})
		return nil
	})
	if _, err := bot.LoginStep(ctx, stepCreds, map[string]string{"bot_id": apitest.BotID, "secret": apitest.Secret}); err != nil {
		t.Fatalf("same-bot rebind: %v", err)
	}
	f.WaitConnected(t)

	bot.mu.Lock()
	gotSeen := slices.Clone(bot.st.Seen)
	bot.mu.Unlock()
	if len(gotSeen) != maxSeen {
		t.Fatalf("len(Seen) after maxSeen rebind merge = %d, want %d", len(gotSeen), maxSeen)
	}
	if !slices.Contains(gotSeen, "overflow-new") || slices.Contains(gotSeen, "old-0") {
		t.Fatalf("unexpected Seen window after maxSeen merge: first=%q last=%q", gotSeen[0], gotSeen[len(gotSeen)-1])
	}
	restarted := New(Options{KickedWait: time.Hour}, sec)
	if err := restarted.load(ctx); err != nil {
		t.Fatalf("restarted.load: %v", err)
	}
	restarted.mu.Lock()
	persistedSeen := slices.Clone(restarted.st.Seen)
	restarted.mu.Unlock()
	if !slices.Equal(persistedSeen, gotSeen) {
		t.Fatalf("persisted Seen len=%d != in-memory Seen len=%d", len(persistedSeen), len(gotSeen))
	}

	// 2. Switching to a different BotID must discard the previous robot's Seen IDs even if recorded during Save.
	var injectedOther sync.Once
	sec.setHook(func(data []byte) error {
		injectedOther.Do(func() {
			bot.mu.Lock()
			bot.markSeenLocked("old-bot-late-id")
			bot.mu.Unlock()
		})
		return nil
	})
	if _, err := bot.LoginStep(ctx, stepCreds, map[string]string{"bot_id": "other-bot", "secret": apitest.Secret}); err != nil {
		t.Fatalf("different-bot rebind: %v", err)
	}
	f.WaitConnected(t)

	bot.mu.Lock()
	otherSeen := slices.Clone(bot.st.Seen)
	bot.mu.Unlock()
	if len(otherSeen) != 0 {
		t.Fatalf("different-bot rebind leaked old Seen IDs: %v", otherSeen)
	}
}
