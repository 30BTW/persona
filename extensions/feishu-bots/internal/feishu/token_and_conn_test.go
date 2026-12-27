package feishu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestClientTenantTokenSingleflightAndNoStaleOverwrite(t *testing.T) {
	t.Run("coalesces concurrent cache misses into one exchange", func(t *testing.T) {
		var tokenCalls atomic.Int32
		var inFlight atomic.Int32
		var maxInFlight atomic.Int32
		firstEntered := make(chan struct{}, 1)
		releaseFirst := make(chan struct{})

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/open-apis/auth/v3/tenant_access_token/internal" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			defer inFlight.Add(-1)

			n := tokenCalls.Add(1)
			if n == 1 {
				select {
				case firstEntered <- struct{}{}:
				default:
				}
				<-releaseFirst
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":                0,
				"tenant_access_token": fmt.Sprintf("tok_%d", n),
				"expire":              7200,
			})
		}))
		defer srv.Close()

		c := NewClient("cli_sf", "sec_sf", "feishu").WithBaseURL(srv.URL)

		var wg sync.WaitGroup
		results := make([]string, 6)
		errs := make([]error, 6)

		wg.Add(1)
		go func() {
			defer wg.Done()
			results[0], errs[0] = c.tenantToken(context.Background(), false)
		}()
		<-firstEntered

		for i := 1; i < len(results); i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				results[idx], errs[idx] = c.tenantToken(context.Background(), false)
			}(i)
		}

		close(releaseFirst)
		wg.Wait()

		if got := tokenCalls.Load(); got != 1 {
			t.Fatalf("expected 1 coalesced token request, got %d", got)
		}
		if got := maxInFlight.Load(); got != 1 {
			t.Fatalf("expected max 1 concurrent token exchange, got %d", got)
		}
		for i, err := range errs {
			if err != nil || results[i] != "tok_1" {
				t.Fatalf("caller %d = (%q, %v), want (tok_1, nil)", i, results[i], err)
			}
		}
	})

	t.Run("leader cancellation hands over cleanly to waiting caller", func(t *testing.T) {
		var calls atomic.Int32
		firstEntered := make(chan struct{}, 1)
		firstCanceled := make(chan struct{})
		testDone := make(chan struct{})
		defer close(testDone)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Drain request body so net/http arms background read for client disconnect detection.
			_, _ = io.Copy(io.Discard, r.Body)
			n := calls.Add(1)
			if n == 1 {
				select {
				case firstEntered <- struct{}{}:
				default:
				}
				select {
				case <-r.Context().Done():
					close(firstCanceled)
				case <-testDone:
				}
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":                0,
				"tenant_access_token": "tok_takeover",
				"expire":              7200,
			})
		}))
		defer srv.Close()

		c := NewClient("cli_ho", "sec_ho", "feishu").WithBaseURL(srv.URL)
		ctx1, cancel1 := context.WithCancel(context.Background())

		err1Ch := make(chan error, 1)
		go func() {
			_, err := c.tenantToken(ctx1, false)
			err1Ch <- err
		}()
		<-firstEntered

		type res2 struct {
			tok string
			err error
		}
		res2Ch := make(chan res2, 1)
		go func() {
			tok, err := c.tenantToken(context.Background(), false)
			res2Ch <- res2{tok: tok, err: err}
		}()

		// Cancel leader; waiter must take over and succeed.
		cancel1()
		<-firstCanceled
		if err := <-err1Ch; !errors.Is(err, context.Canceled) {
			t.Fatalf("leader err = %v, want context.Canceled", err)
		}
		r2 := <-res2Ch
		if r2.err != nil || r2.tok != "tok_takeover" {
			t.Fatalf("waiter = (%q, %v), want (tok_takeover, nil)", r2.tok, r2.err)
		}
	})

	t.Run("forced retry after rotation reuses rotated generation without extra fetch", func(t *testing.T) {
		var tokenCalls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/open-apis/auth/v3/tenant_access_token/internal":
				n := tokenCalls.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code":                0,
					"tenant_access_token": fmt.Sprintf("tok_gen_%d", n),
					"expire":              7200,
				})
			case "/open-apis/bot/v3/info":
				if r.Header.Get("Authorization") == "Bearer tok_gen_1" {
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 99991663, "msg": "token expired"})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "bot": map[string]string{"open_id": "ou_ok", "app_name": "Bot"}})
			}
		}))
		defer srv.Close()

		c := NewClient("cli_rot", "sec_rot", "feishu").WithBaseURL(srv.URL)
		// Seed generation 1.
		tok1, gen1, err := c.tenantTokenGen(context.Background(), false, 0)
		if err != nil || tok1 != "tok_gen_1" || gen1 != 1 {
			t.Fatalf("seed = (%q, %d, %v)", tok1, gen1, err)
		}
		// Caller A hits 99991663 and rotates gen 1 -> gen 2.
		if _, err := c.BotInfo(context.Background()); err != nil {
			t.Fatalf("BotInfo failed: %v", err)
		}
		// Caller B (which also failed on gen 1) asks for forced refresh with failedGen=1 -> must reuse gen 2 with 0 new calls.
		tok2, gen2, err := c.tenantTokenGen(context.Background(), true, gen1)
		if err != nil || tok2 != "tok_gen_2" || gen2 != 2 {
			t.Fatalf("post-rotation forced fetch = (%q, %d, %v)", tok2, gen2, err)
		}
		if got := tokenCalls.Load(); got != 2 {
			t.Fatalf("expected exactly 2 token fetches total, got %d", got)
		}
	})
}

func TestClientTenantTokenShortExpireNotOverCached(t *testing.T) {
	cases := []struct {
		expire  int
		wantMax time.Duration
		wantMin time.Duration
	}{
		{expire: 20, wantMin: 10 * time.Second, wantMax: 20 * time.Second},
		{expire: 3, wantMin: 1 * time.Second, wantMax: 3 * time.Second},
		{expire: 7200, wantMin: 6899 * time.Second, wantMax: 6901 * time.Second},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("expire_%d", tc.expire), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code":                0,
					"tenant_access_token": "tok_ttl",
					"expire":              tc.expire,
				})
			}))
			defer srv.Close()

			fixedNow := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
			c := NewClient("cli_ttl", "sec_ttl", "feishu").WithBaseURL(srv.URL)
			c.now = func() time.Time { return fixedNow }
			if _, err := c.tenantToken(context.Background(), false); err != nil {
				t.Fatalf("tenantToken failed: %v", err)
			}
			c.mu.Lock()
			ttl := c.expires.Sub(fixedNow)
			c.mu.Unlock()
			if ttl < tc.wantMin || ttl > tc.wantMax {
				t.Fatalf("expire=%d cached TTL = %v, want [%v, %v]", tc.expire, ttl, tc.wantMin, tc.wantMax)
			}
		})
	}
}

func TestClientErrorRedactsPageTokenAndSecret(t *testing.T) {
	t.Run("transport url error redacts page_token while keeping io.EOF", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/open-apis/auth/v3/tenant_access_token/internal":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_secret_abc", "expire": 7200})
			default:
				if hj, ok := w.(http.Hijacker); ok {
					if conn, _, err := hj.Hijack(); err == nil {
						_ = conn.Close()
						return
					}
				}
				w.WriteHeader(http.StatusInternalServerError)
			}
		}))
		defer srv.Close()

		c := NewClient("cli_red", "sec_super_secret_val", "feishu").WithBaseURL(srv.URL)
		_, _, _, err := c.PollMeetingActivities(context.Background(), "mt_1", "cursor_secret_token_999")
		if err == nil {
			t.Fatal("expected transport error")
		}
		if strings.Contains(err.Error(), "cursor_secret_token_999") {
			t.Fatalf("transport error leaked raw page_token: %v", err)
		}
		if !errors.Is(err, io.EOF) {
			t.Fatalf("redaction broke errors.Is(io.EOF): %v", err)
		}
	})

	t.Run("api error redacts echoed app_secret and bearer token while keeping APIError type", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/open-apis/auth/v3/tenant_access_token/internal":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_echo_secret_123", "expire": 7200})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 99991672,
					"msg":  "denied for sec_echo_app_456 and tok_echo_secret_123",
				})
			}
		}))
		defer srv.Close()

		c := NewClient("cli_echo", "sec_echo_app_456", "feishu").WithBaseURL(srv.URL)
		_, err := c.BotInfo(context.Background())
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.Code != 99991672 {
			t.Fatalf("expected *APIError code 99991672, got %v", err)
		}
		if strings.Contains(err.Error(), "sec_echo_app_456") || strings.Contains(err.Error(), "tok_echo_secret_123") {
			t.Fatalf("APIError leaked secret: %v", err)
		}
	})
}

func TestConnRejectsEndpointRedirectDowngradeAndSSRF(t *testing.T) {
	t.Run("endpoint 302 with json body is rejected", func(t *testing.T) {
		var srv *httptest.Server
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", "https://evil.example/ws")
			w.WriteHeader(http.StatusFound)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{"URL": "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/v2?service_id=1"},
			})
		}))
		defer srv.Close()

		c := NewConn(NewClient("cli_1", "sec_1", "feishu").WithBaseURL(srv.URL), nil, nil)
		if _, _, err := c.fetchEndpoint(context.Background()); err == nil {
			t.Fatal("expected fetchEndpoint to reject HTTP 302 response even when body is JSON")
		}
	})

	t.Run("validateWSEndpoint allows official clouds and rejects downgrade or cross-host SSRF", func(t *testing.T) {
		feishuCloud := strings.TrimPrefix(strings.TrimPrefix(DomainFeishu, "https://"), "open.")
		larkCloud := strings.TrimPrefix(strings.TrimPrefix(DomainLark, "https://"), "open.")

		allowed := [][2]string{
			{DomainFeishu, "wss://ws." + feishuCloud + "/ws/v2?service_id=1"},
			{DomainLark, "wss://ws." + larkCloud + "/ws/v2?service_id=1"},
			{"https://api.example.invalid", "wss://ws.api.example.invalid/ws?service_id=1"},
			{"http://127.0.0.1:8080", "ws://127.0.0.1:8080/ws?service_id=1"},
		}
		for _, tc := range allowed {
			if _, err := validateWSEndpoint(tc[0], tc[1]); err != nil {
				t.Fatalf("validateWSEndpoint(%q, %q) unexpectedly failed: %v", tc[0], tc[1], err)
			}
		}

		rejected := [][2]string{
			{DomainFeishu, "ws://ws." + feishuCloud + "/ws/v2"},
			{DomainFeishu, "wss://127.0.0.1:8080/ws"},
			{DomainFeishu, "wss://evil.example.invalid/ws"},
			{DomainFeishu, "wss://" + feishuCloud + ".example.invalid/ws"},
			{DomainLark, "wss://ws." + feishuCloud + "/ws/v2"},
			{"http://127.0.0.1:8080", "ws://169.254.169.254/latest"},
			{DomainFeishu, "https://ws." + feishuCloud + "/ws/v2"},
		}
		for _, tc := range rejected {
			if _, err := validateWSEndpoint(tc[0], tc[1]); err == nil {
				t.Fatalf("validateWSEndpoint(%q, %q) unexpectedly succeeded", tc[0], tc[1])
			}
		}
	})

	t.Run("https official origin refuses ws downgrade before dialing", func(t *testing.T) {
		var dialed atomic.Int32
		ssrfTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			dialed.Add(1)
			ws, err := websocket.Accept(w, r, nil)
			if err == nil {
				_ = ws.Close(websocket.StatusNormalClosure, "")
			}
		}))
		defer ssrfTarget.Close()
		wsTargetURL := "ws" + strings.TrimPrefix(ssrfTarget.URL, "http") + "/ws?service_id=1"

		client := NewClient("cli_1", "sec_1", "feishu").WithHTTP(&http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.URL.Scheme+"://"+req.URL.Host == DomainFeishu && req.URL.Path == "/callback/ws/endpoint" {
					rec := httptest.NewRecorder()
					_ = json.NewEncoder(rec).Encode(map[string]any{
						"code": 0,
						"data": map[string]any{"URL": wsTargetURL},
					})
					return rec.Result(), nil
				}
				return http.DefaultTransport.RoundTrip(req)
			}),
		})
		conn := NewConn(client, nil, nil)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		err := conn.runOnce(ctx)
		if err == nil || dialed.Load() != 0 {
			t.Fatalf("expected SSRF/downgrade ws URL to be rejected before dial; err=%v dialed=%d", err, dialed.Load())
		}
	})
}

func TestConnCombinePartsMemoryBudgetAndPingClamp(t *testing.T) {
	now := time.Date(2026, 12, 27, 1, 0, 0, 0, time.UTC)
	c := NewConn(NewClient("cli_1", "sec_1", "feishu"), nil, nil)
	c.now = func() time.Time { return now }

	// PingInterval overflow and sub-minimum values must be clamped.
	c.setPing(&wsClientConfig{PingInterval: 1 << 55})
	if p := c.pingEvery(); p != maxPingInterval {
		t.Fatalf("pingEvery() overflow = %v, want %v", p, maxPingInterval)
	}
	c.setPing(&wsClientConfig{PingInterval: 1})
	if p := c.pingEvery(); p != minPingInterval {
		t.Fatalf("pingEvery() underflow = %v, want %v", p, minPingInterval)
	}

	// Single combined message exceeding 16 MiB must be rejected and dropped cleanly.
	chunk := make([]byte, 9<<20)
	_ = c.combineParts("oversize", 2, 0, chunk)
	if out := c.combineParts("oversize", 2, 1, chunk); out != nil {
		t.Fatalf("expected >16 MiB combined payload to be rejected, got %d bytes", len(out))
	}
	c.mu.Lock()
	if len(c.parts) != 0 || c.partialBytes != 0 {
		t.Fatalf("oversized partial left residual state: parts=%d bytes=%d", len(c.parts), c.partialBytes)
	}
	c.mu.Unlock()

	// Distinct partial message count must be bounded (<= maxPartialMessages).
	for i := 0; i < 100; i++ {
		_ = c.combineParts(fmt.Sprintf("msg-%03d", i), 2, 0, []byte("part0"))
	}
	c.mu.Lock()
	partCount := len(c.parts)
	c.mu.Unlock()
	if partCount > maxPartialMessages {
		t.Fatalf("partial frame map grew to %d entries (> %d)", partCount, maxPartialMessages)
	}

	// Sweeping after idle TTL must free every entry and restore partialBytes to 0.
	now = now.Add(partialIdleTTL + time.Second)
	c.sweepParts()
	c.mu.Lock()
	if len(c.parts) != 0 || c.partialBytes != 0 {
		t.Fatalf("sweepParts left residual state: parts=%d bytes=%d", len(c.parts), c.partialBytes)
	}
	c.mu.Unlock()
}

func TestConnRunClearsConnectedOnCancel(t *testing.T) {
	connected := make(chan struct{}, 1)
	var wsSrv *httptest.Server
	wsSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/callback/ws/endpoint":
			wsURL := "ws" + strings.TrimPrefix(wsSrv.URL, "http") + "/ws?service_id=1"
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{"URL": wsURL, "ClientConfig": map[string]int{"PingInterval": 60}},
			})
		case "/ws":
			ws, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer ws.CloseNow()
			select {
			case connected <- struct{}{}:
			default:
			}
			for {
				if _, _, err := ws.Read(r.Context()); err != nil {
					return
				}
			}
		}
	}))
	defer wsSrv.Close()

	conn := NewConn(NewClient("cli_1", "sec_1", "feishu").WithBaseURL(wsSrv.URL), nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn.Run(ctx)
	}()

	select {
	case <-connected:
	case <-time.After(3 * time.Second):
		cancel()
		t.Fatal("timed out waiting for websocket connect")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Conn.Run did not stop after cancel")
	}
	if st := conn.State(); st.Connected {
		t.Fatalf("expected Connected=false after Conn.Run exits on cancel, got %+v", st)
	}
}

// TestPropertyClientTokenSingleflightAndConnPartBudgets is a bounded seeded property
// test verifying the Client token singleflight state machine and Conn partial frame
// reassembly memory budgets with explicit anti-vacuity assertions.
func TestPropertyClientTokenSingleflightAndConnPartBudgets(t *testing.T) {
	// Part A: Seeded concurrent token refresh & rotation invariants.
	t.Run("client_token_singleflight_property", func(t *testing.T) {
		var (
			exchangeCount atomic.Int32
			inFlight      atomic.Int32
			maxInFlight   atomic.Int32
			maxSeenGen    atomic.Uint64
			forcedReused  atomic.Int32
			canceledHits  atomic.Int32
		)

		gate := make(chan struct{}, 1)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			defer inFlight.Add(-1)

			n := exchangeCount.Add(1)
			// Brief deterministic synchronization hook for first few exchanges.
			select {
			case <-gate:
			default:
			}
			if r.Context().Err() != nil {
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":                0,
				"tenant_access_token": fmt.Sprintf("tok_prop_%d", n),
				"expire":              600,
			})
		}))
		defer srv.Close()

		var clockMu sync.Mutex
		now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
		c := NewClient("cli_prop", "sec_prop", "feishu").WithBaseURL(srv.URL)
		c.now = func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}

		const workers = 8
		const stepsPerWorker = 40
		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func(workerID int) {
				defer wg.Done()
				rng := rand.New(rand.NewPCG(uint64(20261227+workerID), uint64(workerID+1)))
				var lastGen uint64
				for step := 0; step < stepsPerWorker; step++ {
					op := rng.IntN(5)
					switch op {
					case 0: // normal cached fetch
						tok, gen, err := c.tenantTokenGen(context.Background(), false, 0)
						if err != nil || tok == "" || gen == 0 {
							t.Errorf("worker %d step %d: normal fetch failed: (%q, %d, %v)", workerID, step, tok, gen, err)
							return
						}
						if gen < lastGen {
							t.Errorf("worker %d step %d: generation regressed %d < %d", workerID, step, gen, lastGen)
							return
						}
						lastGen = gen
						for {
							prev := maxSeenGen.Load()
							if gen <= prev || maxSeenGen.CompareAndSwap(prev, gen) {
								break
							}
						}
					case 1: // forced refresh with stale failedGen
						before := exchangeCount.Load()
						tok, gen, err := c.tenantTokenGen(context.Background(), true, lastGen)
						if err != nil || tok == "" {
							t.Errorf("worker %d step %d: forced fetch failed: (%q, %d, %v)", workerID, step, tok, gen, err)
							return
						}
						if lastGen > 0 && gen > lastGen && exchangeCount.Load() == before {
							forcedReused.Add(1)
						}
						lastGen = gen
					case 2: // advance fake clock past TTL to trigger expiry refresh
						clockMu.Lock()
						now = now.Add(5 * time.Minute)
						clockMu.Unlock()
					case 3: // pre-canceled context must never corrupt cache or leave refresh locked
						cctx, ccancel := context.WithCancel(context.Background())
						ccancel()
						if _, _, err := c.tenantTokenGen(cctx, false, 0); !errors.Is(err, context.Canceled) {
							t.Errorf("worker %d step %d: expected context.Canceled, got %v", workerID, step, err)
							return
						}
						canceledHits.Add(1)
					case 4: // forced unconditional refresh (failedGen=0)
						tok, gen, err := c.tenantTokenGen(context.Background(), true, 0)
						if err != nil || tok == "" {
							t.Errorf("worker %d step %d: unconditional refresh failed: %v", workerID, step, err)
							return
						}
						lastGen = gen
					}
				}
			}(w)
		}
		wg.Wait()

		if maxInFlight.Load() != 1 {
			t.Fatalf("violated singleflight exclusion: maxInFlight=%d, want 1", maxInFlight.Load())
		}
		if exchangeCount.Load() < 5 || maxSeenGen.Load() < 5 || canceledHits.Load() < 5 {
			t.Fatalf("anti-vacuity failed: exchanges=%d maxGen=%d canceled=%d", exchangeCount.Load(), maxSeenGen.Load(), canceledHits.Load())
		}
		_ = forcedReused.Load()
	})

	// Part B: Seeded Conn partial frame reassembly state-machine invariants.
	t.Run("conn_combine_parts_budget_property", func(t *testing.T) {
		rng := rand.New(rand.NewPCG(44275, 20261227))
		now := time.Date(2026, 12, 27, 2, 0, 0, 0, time.UTC)
		c := NewConn(NewClient("cli_p", "sec_p", "feishu"), nil, nil)
		c.now = func() time.Time { return now }

		var completedCount, rejectedCount, sweptCount int

		checkInvariants := func(step int) {
			t.Helper()
			c.mu.Lock()
			defer c.mu.Unlock()
			if len(c.parts) > maxPartialMessages {
				t.Fatalf("step %d: parts count %d > max %d", step, len(c.parts), maxPartialMessages)
			}
			if c.partialBytes < 0 || c.partialBytes > maxPartialTotalBytes {
				t.Fatalf("step %d: partialBytes %d out of [0, %d]", step, c.partialBytes, maxPartialTotalBytes)
			}
			exact := 0
			for id, p := range c.parts {
				partBytes := 0
				for _, b := range p.bufs {
					partBytes += len(b)
				}
				if partBytes != p.bytes {
					t.Fatalf("step %d: msg %q bytes mismatch: tracked=%d actual=%d", step, id, p.bytes, partBytes)
				}
				if p.bytes > maxCombinedBytes {
					t.Fatalf("step %d: msg %q exceeded maxCombinedBytes: %d", step, id, p.bytes)
				}
				exact += len(id) + p.bytes
			}
			if exact != c.partialBytes {
				t.Fatalf("step %d: aggregate partialBytes drift: tracked=%d exact=%d", step, c.partialBytes, exact)
			}
		}

		for step := 0; step < 300; step++ {
			switch rng.IntN(6) {
			case 0, 1: // insert valid multi-part slice
				msgID := fmt.Sprintf("m-%02d", rng.IntN(80))
				sum := 2 + rng.IntN(3)
				seq := rng.IntN(sum)
				payload := []byte(strings.Repeat("a", 1+rng.IntN(256)))
				if out := c.combineParts(msgID, sum, seq, payload); out != nil {
					completedCount++
				}
			case 2: // deterministic complete 2-part message
				msgID := fmt.Sprintf("ok-%d", step)
				_ = c.combineParts(msgID, 2, 0, []byte("hello-"))
				if out := c.combineParts(msgID, 2, 1, []byte("world")); string(out) == "hello-world" {
					completedCount++
				}
			case 3: // oversized part exceeding 16 MiB message budget
				msgID := fmt.Sprintf("big-%d", step)
				if out := c.combineParts(msgID, 2, 0, make([]byte, maxCombinedBytes+1)); out == nil {
					rejectedCount++
				}
			case 4: // fill to message cap and verify rejection
				before := len(c.parts)
				_ = c.combineParts(fmt.Sprintf("cap-%d", step), 2, 0, []byte("x"))
				if before >= maxPartialMessages && len(c.parts) == maxPartialMessages {
					rejectedCount++
				}
			case 5: // advance time and sweep expired entries
				now = now.Add(partialIdleTTL + time.Second)
				c.mu.Lock()
				before := len(c.parts)
				c.mu.Unlock()
				c.sweepParts()
				c.mu.Lock()
				after := len(c.parts)
				c.mu.Unlock()
				if before > after {
					sweptCount += before - after
				}
			}
			checkInvariants(step)
		}

		if completedCount < 10 || rejectedCount < 5 || sweptCount < 5 {
			t.Fatalf("anti-vacuity failed: completed=%d rejected=%d swept=%d", completedCount, rejectedCount, sweptCount)
		}
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }
