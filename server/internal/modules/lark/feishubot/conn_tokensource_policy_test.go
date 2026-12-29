package feishubot

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/extensions/lark/botcodec"
	"github.com/nwverse/persona/server/internal/botcard"
	"pgregory.net/rapid"
)

// metaTokenError mimics *extmgr.larkTokenError across the Core boundary without exporting extmgr internals.
type metaTokenError struct {
	msg        string
	code       int
	retryAfter time.Duration
}

func (e *metaTokenError) Error() string                     { return e.msg }
func (e *metaTokenError) FeishuCode() int                   { return e.code }
func (e *metaTokenError) RetryAfterDuration() time.Duration { return e.retryAfter }

type endpointConfigTokens struct {
	mu               sync.Mutex
	endpointCalls    int
	configCalls      int
	endpointConfigFn func(call int) (botcard.EndpointConfig, error)
}

var (
	_ botcard.TokenSource          = (*endpointConfigTokens)(nil)
	_ botcard.EndpointConfigSource = (*endpointConfigTokens)(nil)
)

func (s *endpointConfigTokens) TenantToken(context.Context) (string, time.Duration, error) {
	return sentinelTenant, time.Hour, nil
}

func (s *endpointConfigTokens) Endpoint(context.Context) (string, time.Duration, error) {
	s.mu.Lock()
	s.endpointCalls++
	s.mu.Unlock()
	return "", 0, errors.New("legacy Endpoint should not be called when EndpointConfigSource is implemented")
}

func (s *endpointConfigTokens) EndpointConfig(context.Context) (botcard.EndpointConfig, error) {
	s.mu.Lock()
	s.configCalls++
	n := s.configCalls
	fn := s.endpointConfigFn
	s.mu.Unlock()
	return fn(n)
}

func TestConnTokenSourceEndpointConfigPropagation(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		_ = ws.Close(websocket.StatusGoingAway, "restart")
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws?service_id=9"
	src := &endpointConfigTokens{
		endpointConfigFn: func(int) (botcard.EndpointConfig, error) {
			return botcard.NewEndpointConfig(wsURL, 30*time.Second, -1, 25, 12), nil
		},
	}

	conn := NewConn(NewWithTokens("cli_cfg", src, srv.URL).WithHTTP(srv.Client()), nil, t.Logf)

	raw, cfg, official, err := conn.endpoint(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if raw != wsURL || official {
		t.Fatalf("endpoint = (%q, official=%v), want (%q, false)", raw, official, wsURL)
	}
	wantCfg := clientConfig{PingInterval: 30, ReconnectCount: -1, ReconnectInterval: 25, ReconnectNonce: 12}
	if cfg == nil || *cfg != wantCfg {
		t.Fatalf("cfg = %+v, want %+v", cfg, wantCfg)
	}

	var gotNonceWindow atomic.Int64
	conn.randInt64N = func(n int64) int64 {
		gotNonceWindow.Store(n)
		return n / 2
	}
	waits := make(chan time.Duration, 2)
	conn.reconnectAfter = func(d time.Duration) <-chan time.Time {
		waits <- d
		return make(chan time.Time)
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn.Run(ctx)
	}()

	select {
	case d := <-waits:
		want := 25*time.Second + 6*time.Second
		if d != want {
			t.Fatalf("reconnect wait = %s, want %s (25s interval + 6s half-nonce)", d, want)
		}
	case <-time.After(5 * time.Second):
		cancel()
		<-done
		t.Fatal("timed out waiting for reconnect wait")
	}
	cancel()
	<-done

	if got := time.Duration(gotNonceWindow.Load()); got != 12*time.Second {
		t.Fatalf("nonce window = %s, want 12s", got)
	}
	if got := conn.pingEvery(); got != 30*time.Second {
		t.Fatalf("ping = %s, want 30s", got)
	}
	gotInterval, gotNonce := conn.reconnectPolicy()
	if gotInterval != 25*time.Second || gotNonce != 12*time.Second {
		t.Fatalf("reconnectPolicy = (%s, %s), want (25s, 12s)", gotInterval, gotNonce)
	}
	src.mu.Lock()
	legacyCalls := src.endpointCalls
	src.mu.Unlock()
	if legacyCalls != 0 {
		t.Fatalf("legacy Endpoint called %d times, want 0", legacyCalls)
	}
}

func TestConnTokenSourceLegacyEndpointCompatibility(t *testing.T) {
	src := &fakeTokens{
		url:  "wss://msg-frontier.feishu.cn/ws?service_id=7",
		ping: 45 * time.Second,
	}
	conn := NewConn(NewWithTokens("cli_legacy", src, DomainFeishu), nil, t.Logf)
	raw, cfg, official, err := conn.endpoint(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if raw != src.url || !official {
		t.Fatalf("endpoint = (%q, official=%v), want (%q, true)", raw, official, src.url)
	}
	if cfg == nil || cfg.PingInterval != 45 || cfg.ReconnectInterval != 0 || cfg.ReconnectNonce != 0 {
		t.Fatalf("cfg = %+v, want PingInterval=45 and zero reconnect fields", cfg)
	}
	conn.configure(cfg)
	if got := conn.pingEvery(); got != 45*time.Second {
		t.Fatalf("ping = %s, want 45s", got)
	}
	if interval, nonce := conn.reconnectPolicy(); interval != 0 || nonce != 0 {
		t.Fatalf("reconnectPolicy = (%s, %s), want (0, 0)", interval, nonce)
	}
}

func TestConnTokenSourceQuotaPauseFromPlatformCode(t *testing.T) {
	clk := newFakeConnClock(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))
	connected := make(chan struct{}, 1)
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		select {
		case connected <- struct{}{}:
		default:
		}
		_, _, _ = ws.Read(r.Context())
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws?service_id=9"
	src := &endpointConfigTokens{
		endpointConfigFn: func(call int) (botcard.EndpointConfig, error) {
			switch call {
			case 1:
				return botcard.EndpointConfig{}, &metaTokenError{
					msg:  "provider refused",
					code: botcodec.CodeMonthlyQuotaExceeded,
				}
			case 2:
				// Even when wrapped and paired with a short retry_after, 99991403 must escalate QuotaPause.
				return botcard.EndpointConfig{}, fmt.Errorf("wrapped: %w", &metaTokenError{
					msg:        "provider rate_limited",
					code:       botcodec.CodeMonthlyQuotaExceeded,
					retryAfter: 30 * time.Second,
				})
			default:
				return botcard.NewEndpointConfig(wsURL, 30*time.Second, 0, 0, 0), nil
			}
		},
	}

	client := NewWithTokens("cli_quota_ts", src, srv.URL).WithHTTP(srv.Client()).WithNow(clk.Now).WithLogf(t.Logf)
	conn := NewConn(client, nil, t.Logf)
	conn.now = clk.Now
	conn.randInt64N = func(int64) int64 { return 0 }
	waits := make(chan time.Duration, 8)
	resume := make(chan time.Time)
	conn.reconnectAfter = func(d time.Duration) <-chan time.Time {
		waits <- d
		return resume
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn.Run(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()

	select {
	case d := <-waits:
		if d != time.Hour {
			t.Fatalf("first quota wait = %s, want 1h", d)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for first quota pause")
	}

	// Mid-window wakeup must not re-poll the token source.
	clk.Advance(30 * time.Minute)
	resume <- clk.Now()
	select {
	case d := <-waits:
		if d != 30*time.Minute {
			t.Fatalf("mid-window wait = %s, want 30m", d)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for mid-window quota wait")
	}
	src.mu.Lock()
	callsDuringPause := src.configCalls
	src.mu.Unlock()
	if callsDuringPause != 1 {
		t.Fatalf("EndpointConfig calls during pause = %d, want 1", callsDuringPause)
	}

	// Second refusal after 1h escalates to 2h despite the 30s retryAfter on the error.
	clk.Advance(30 * time.Minute)
	resume <- clk.Now()
	select {
	case d := <-waits:
		if d != 2*time.Hour {
			t.Fatalf("second quota wait = %s, want 2h", d)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for second quota pause")
	}

	// Third attempt after 2h recovers and resets the quota ladder to 1h.
	clk.Advance(2 * time.Hour)
	resume <- clk.Now()
	select {
	case <-connected:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for recovery connection")
	}
	client.recordQuotaRefusal()
	if rem := client.quota().Remaining(); rem != time.Hour {
		t.Fatalf("quota pause after recovery = %s, want 1h", rem)
	}
}

func TestConnTokenSourceAuthCooldownFromPlatformCode(t *testing.T) {
	for _, code := range []int{1000040345, 10003, 10014, 99991660, 99991665} {
		t.Run(fmt.Sprintf("code_%d", code), func(t *testing.T) {
			src := &endpointConfigTokens{
				endpointConfigFn: func(int) (botcard.EndpointConfig, error) {
					return botcard.EndpointConfig{}, fmt.Errorf("provider: %w", &metaTokenError{
						msg:  "provider refused",
						code: code,
					})
				},
			}
			conn := NewConn(NewWithTokens("cli_auth_ts", src, DomainFeishu), nil, t.Logf)
			conn.randInt64N = func(int64) int64 { return 0 }
			waits := make(chan time.Duration, 2)
			conn.reconnectAfter = func(d time.Duration) <-chan time.Time {
				waits <- d
				return make(chan time.Time)
			}

			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() {
				defer close(done)
				conn.Run(ctx)
			}()

			select {
			case d := <-waits:
				if d != botcodec.WSAuthRejectionCooldown {
					t.Fatalf("auth rejection wait = %s, want %s", d, botcodec.WSAuthRejectionCooldown)
				}
			case <-time.After(5 * time.Second):
				cancel()
				<-done
				t.Fatal("timed out waiting for auth cooldown")
			}
			cancel()
			<-done
		})
	}
}

func TestConnTokenSourceRetryAfterHonored(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want time.Duration
	}{
		{
			name: "429 retry_after 45s",
			err:  &metaTokenError{msg: "rate limited", code: botcodec.CodeRateLimited, retryAfter: 45 * time.Second},
			want: 45 * time.Second,
		},
		{
			name: "wrapped retry_after 90s without platform code",
			err:  fmt.Errorf("wrapped: %w", &metaTokenError{msg: "rate limited", retryAfter: 90 * time.Second}),
			want: 90 * time.Second,
		},
		{
			name: "oversized retry_after capped at WSMaxRetryAfterWait",
			err:  &metaTokenError{msg: "rate limited", retryAfter: time.Duration(math.MaxInt64)},
			want: botcodec.WSMaxRetryAfterWait,
		},
		{
			name: "negative retry_after falls back to local minBackoff",
			err:  &metaTokenError{msg: "rate limited", retryAfter: -10 * time.Second},
			want: minBackoff,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := &endpointConfigTokens{
				endpointConfigFn: func(int) (botcard.EndpointConfig, error) {
					return botcard.EndpointConfig{}, tc.err
				},
			}
			conn := NewConn(NewWithTokens("cli_429_ts", src, DomainFeishu), nil, t.Logf)
			conn.randInt64N = func(int64) int64 { return 0 }
			waits := make(chan time.Duration, 2)
			conn.reconnectAfter = func(d time.Duration) <-chan time.Time {
				waits <- d
				return make(chan time.Time)
			}

			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() {
				defer close(done)
				conn.Run(ctx)
			}()

			select {
			case d := <-waits:
				if d != tc.want {
					t.Fatalf("wait = %s, want %s", d, tc.want)
				}
			case <-time.After(5 * time.Second):
				cancel()
				<-done
				t.Fatal("timed out waiting for retry_after delay")
			}
			cancel()
			<-done
		})
	}
}

func TestTokenSourceErrorCodeFallback(t *testing.T) {
	if got := tokenSourceErrorCode(nil); got != 0 {
		t.Fatalf("nil -> %d, want 0", got)
	}
	if got := tokenSourceErrorCode(&metaTokenError{msg: "feishu endpoint: 10014 bad secret"}); got != 10014 {
		t.Fatalf("zero FeishuCode fallback -> %d, want 10014", got)
	}
	if got := tokenSourceErrorCode(&metaTokenError{msg: "feishu endpoint: 10014 bad secret", code: 99991403}); got != 99991403 {
		t.Fatalf("non-zero FeishuCode -> %d, want 99991403", got)
	}
	if got := tokenSourceErrorCode(&APIError{Op: "endpoint", Code: 10003, Msg: "bad app"}); got != 10003 {
		t.Fatalf("APIError fallback -> %d, want 10003", got)
	}
}

func TestRapidConnTokenSourcePolicy(t *testing.T) {
	intBoundaries := []int{
		math.MinInt, -100, -1, 0, 1, 4, 5, 10, 25, 60, 61, 600, 601, math.MaxInt32, math.MaxInt,
	}
	codeSamples := []int{
		0, 1, 10003, 10014, 99991400, botcodec.CodeMonthlyQuotaExceeded,
		99991660, 99991665, 1000040345, -1, math.MaxInt32,
	}

	rapid.Check(t, func(rt *rapid.T) {
		drawInt := func(label string) int {
			if rapid.Bool().Draw(rt, label+"_b") {
				return rapid.SampledFrom(intBoundaries).Draw(rt, label+"_val")
			}
			return rapid.Int().Draw(rt, label+"_any")
		}

		pingSec := drawInt("pingSec")
		reconnectCount := drawInt("reconnectCount")
		reconnectInterval := drawInt("reconnectInterval")
		reconnectNonce := drawInt("reconnectNonce")

		var pingDur time.Duration
		if pingSec > 0 {
			pingDur = time.Duration(min(int64(pingSec), math.MaxInt64/int64(time.Second))) * time.Second
		}

		var platformCode int
		if rapid.Bool().Draw(rt, "sampleCode") {
			platformCode = rapid.SampledFrom(codeSamples).Draw(rt, "codeVal")
		} else {
			platformCode = rapid.Int().Draw(rt, "codeAny")
		}

		retryAfter := time.Duration(rapid.Int64().Draw(rt, "retryAfter"))
		backoff := time.Duration(rapid.Int64().Draw(rt, "backoff"))
		rawRand := rapid.Int64().Draw(rt, "rand")
		wrapErr := rapid.Bool().Draw(rt, "wrapErr")

		// 1. Compare EndpointConfig propagation against direct clientConfig configuration.
		epSrc := &endpointConfigTokens{
			endpointConfigFn: func(int) (botcard.EndpointConfig, error) {
				return botcard.NewEndpointConfig(
					"wss://msg-frontier.feishu.cn/ws?service_id=9",
					pingDur,
					reconnectCount,
					reconnectInterval,
					reconnectNonce,
				), nil
			},
		}
		tsClock := newFakeConnClock(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))
		directClock := newFakeConnClock(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))

		tsConn := NewConn(NewWithTokens("cli_ts", epSrc, DomainFeishu).WithNow(tsClock.Now), nil, nil)
		tsConn.now = tsClock.Now
		tsConn.randInt64N = func(int64) int64 { return rawRand }

		directConn := NewConn(New("cli_direct", "secret", DomainFeishu).WithNow(directClock.Now), nil, nil)
		directConn.now = directClock.Now
		directConn.randInt64N = func(int64) int64 { return rawRand }

		_, tsCfg, _, _, err := tsConn.endpointWithWait(context.Background())
		if err != nil {
			rt.Fatalf("unexpected endpointWithWait error: %v", err)
		}
		tsConn.configure(tsCfg)
		directConn.configure(&clientConfig{
			PingInterval:      pingSec,
			ReconnectCount:    reconnectCount,
			ReconnectInterval: reconnectInterval,
			ReconnectNonce:    reconnectNonce,
		})

		if tsConn.pingEvery() != directConn.pingEvery() {
			rt.Fatalf("ping mismatch: ts=%s direct=%s (pingSec=%d)", tsConn.pingEvery(), directConn.pingEvery(), pingSec)
		}
		tsInt, tsNonce := tsConn.reconnectPolicy()
		dirInt, dirNonce := directConn.reconnectPolicy()
		if tsInt != dirInt || tsNonce != dirNonce {
			rt.Fatalf("reconnectPolicy mismatch: ts=(%s,%s) direct=(%s,%s) for (%d,%d)",
				tsInt, tsNonce, dirInt, dirNonce, reconnectInterval, reconnectNonce)
		}
		if tsInt != 0 && (tsInt < botcodec.WSMinReconnectInterval || tsInt > botcodec.WSMaxReconnectInterval) {
			rt.Fatalf("reconnectInterval %s outside bounds", tsInt)
		}
		if tsNonce < 0 || tsNonce > botcodec.WSMaxReconnectNonce {
			rt.Fatalf("reconnectNonce %s outside bounds", tsNonce)
		}

		// 2. Compare error metadata handling (quota pause, auth cooldown, retry-after) against direct path.
		var tsErr error = &metaTokenError{msg: "provider error", code: platformCode, retryAfter: retryAfter}
		if wrapErr {
			tsErr = fmt.Errorf("rpc: %w", tsErr)
		}
		epSrc.endpointConfigFn = func(int) (botcard.EndpointConfig, error) {
			return botcard.EndpointConfig{}, tsErr
		}

		_, _, _, gotRetryAfter, gotErr := tsConn.endpointWithWait(context.Background())
		if gotErr == nil {
			rt.Fatal("expected error from endpointWithWait")
		}
		tsWait := tsConn.nextReconnectWait(backoff, gotRetryAfter, gotErr)

		// Direct path equivalent:
		var directRetryAfter time.Duration
		if platformCode == botcodec.CodeMonthlyQuotaExceeded {
			directConn.api.recordQuotaRefusal()
		} else if retryAfter > 0 {
			directRetryAfter = retryAfter
		}
		directErr := &APIError{Op: "endpoint", Code: platformCode, Msg: "direct error"}
		directWait := directConn.nextReconnectWait(backoff, directRetryAfter, directErr)

		if tsWait != directWait {
			rt.Fatalf("delay mismatch: ts=%s direct=%s (code=%d retryAfter=%s backoff=%s interval=%d nonce=%d)",
				tsWait, directWait, platformCode, retryAfter, backoff, reconnectInterval, reconnectNonce)
		}
		if platformCode == botcodec.CodeMonthlyQuotaExceeded {
			if tsWait != time.Hour {
				rt.Fatalf("quota pause wait = %s, want 1h", tsWait)
			}
			return
		}
		if tsWait < 0 || tsWait > botcodec.WSMaxReconnectDelay {
			rt.Fatalf("tsWait = %s outside [0, %s]", tsWait, botcodec.WSMaxReconnectDelay)
		}
		if botcodec.WSEndpointAuthRejected(platformCode) && tsWait < botcodec.WSAuthRejectionCooldown {
			rt.Fatalf("auth rejection wait = %s < %s", tsWait, botcodec.WSAuthRejectionCooldown)
		}
	})
}
