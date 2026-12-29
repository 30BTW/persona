package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestRequestTrailersAndExtraProxyHeadersStrippedWithoutMutatingCaller(t *testing.T) {
	var (
		capturedHeaders http.Header
		capturedTrailer http.Header
	)
	rl, counts, _ := newCaptureRelay(t, Config{AuthMode: "x-api-key"}, "sk-sealed-trailer", func(req *http.Request) (*http.Response, error) {
		capturedHeaders = req.Header.Clone()
		if req.Trailer != nil {
			capturedTrailer = req.Trailer.Clone()
		}
		return jsonUpstreamResponse(req, http.StatusOK, `{"ok":true}`), nil
	})

	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(anthropicBody))
	req.Header = http.Header{
		HeaderRole:           {"full"},
		"x-real-ip":          {"198.51.100.7"},
		"proxy-authenticate": {"Basic realm=internal"},
		"transfer-encoding":  {"chunked"},
		"Anthropic-Version":  {"2023-06-01"},
	}
	req.Trailer = http.Header{
		"Authorization":    {"Bearer smuggled-trailer-token"},
		"X-Api-Key":        {"sk-smuggled-trailer-key"},
		"Cookie":           {"sid=smuggled-cookie"},
		"X-Persona-Device": {"device-smuggled"},
		"X-Forwarded-For":  {"203.0.113.5"},
	}
	origTrailer := req.Trailer.Clone()

	rec := serveRecorder(rl, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if len(capturedTrailer) != 0 {
		t.Fatalf("request trailers leaked upstream: %v", capturedTrailer)
	}
	if len(req.Trailer) != len(origTrailer) || req.Trailer.Get("Authorization") != "Bearer smuggled-trailer-token" {
		t.Fatalf("caller request trailers were mutated: %v", req.Trailer)
	}
	for _, forbidden := range []string{"x-real-ip", "proxy-authenticate", "transfer-encoding", "trailer"} {
		if vals := headerValuesFold(capturedHeaders, forbidden); len(vals) != 0 {
			t.Fatalf("forbidden header %q leaked upstream: %v", forbidden, vals)
		}
	}
	if got := capturedHeaders.Get("X-Api-Key"); got != "sk-sealed-trailer" {
		t.Fatalf("X-Api-Key=%q want sk-sealed-trailer", got)
	}
	if got := capturedHeaders.Get("Anthropic-Version"); got != "2023-06-01" {
		t.Fatalf("Anthropic-Version=%q want 2023-06-01", got)
	}
	if _, denied, ue := counts.snapshot(); denied != 0 || ue != 0 {
		t.Fatalf("counters denied=%d upstreamErr=%d want 0/0", denied, ue)
	}
}

func TestResponseHeadersTrailersAnd1xxSanitized(t *testing.T) {
	t.Run("strips Alt-Svc, Set-Cookie2, and non-canonical hop-by-hop response headers", func(t *testing.T) {
		rl, _, _ := newCaptureRelay(t, Config{}, "sk-resp-hdr", func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header: http.Header{
					"Content-Type":       {"application/json"},
					"alt-svc":            {`h3="alt-a.example:443"; ma=86400`},
					"Alt-Svc":            {`h3="alt-b.example:443"`},
					"set-cookie2":        {"sid=legacy"},
					"proxy-authenticate": {"Basic realm=upstream"},
					"connection":         {"X-Secret-Hop"},
					"x-secret-hop":       {"should-drop"},
					"X-Request-Id":       {"ok-123"},
				},
				Body:    io.NopCloser(strings.NewReader(`{"ok":true}`)),
				Request: req,
			}, nil
		})

		rec := serveRecorder(rl, testRequest(http.MethodPost, "/v1/messages", anthropicBody, fullHeaders()))
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		for _, forbidden := range []string{"Alt-Svc", "Set-Cookie2", "Proxy-Authenticate", "Connection", "X-Secret-Hop"} {
			if vals := headerValuesFold(rec.Header(), forbidden); len(vals) != 0 {
				t.Fatalf("response leaked header %s=%v", forbidden, vals)
			}
		}
		if got := rec.Header().Get("X-Request-Id"); got != "ok-123" {
			t.Fatalf("safe header X-Request-Id=%q want ok-123", got)
		}
	})

	t.Run("strips announced and unannounced forbidden response trailers", func(t *testing.T) {
		// Populate unannounced forbidden trailers on Close, mirroring net/http's
		// chunked/H2 trailer population right before ReverseProxy copies res.Trailer.
		var respRef *http.Response
		var underlyingClosed atomic.Bool
		rl, _, _ := newCaptureRelay(t, Config{}, "sk-resp-trailer", func(req *http.Request) (*http.Response, error) {
			resp := &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/event-stream"}},
				Trailer: http.Header{
					"Set-Cookie":   nil,
					"location":     nil,
					"Alt-Svc":      nil,
					"X-Safe-Trace": nil,
				},
				Request: req,
			}
			respRef = resp
			resp.Body = &trailerInjectingBody{
				Reader: strings.NewReader("data: ok\n\n"),
				onClose: func() {
					underlyingClosed.Store(true)
					respRef.Trailer.Set("Set-Cookie", "sid=unannounced-evil")
					respRef.Trailer["set-cookie2"] = []string{"sid=legacy-evil"}
					respRef.Trailer.Set("Location", "https://evil.example/trailer")
					respRef.Trailer.Set("Alt-Svc", `h3="alt-trailer.example:443"`)
					respRef.Trailer.Set("X-Safe-Trace", "trace-42")
				},
			}
			return resp, nil
		})

		rec := serveRecorder(rl, testRequest(http.MethodPost, "/v1/messages", anthropicBody, fullHeaders()))
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		if !underlyingClosed.Load() {
			t.Fatal("underlying response body was not closed")
		}
		for k, vals := range rec.Header() {
			lower := strings.ToLower(strings.TrimPrefix(k, http.TrailerPrefix))
			switch lower {
			case "set-cookie", "set-cookie2", "location", "alt-svc":
				t.Fatalf("forbidden trailer header %q=%v leaked to client", k, vals)
			}
			if strings.EqualFold(k, "Trailer") {
				joined := strings.ToLower(strings.Join(vals, ","))
				for _, bad := range []string{"set-cookie", "location", "alt-svc"} {
					if strings.Contains(joined, bad) {
						t.Fatalf("Trailer announcement leaked %q: %v", bad, vals)
					}
				}
			}
		}
		if got := rec.Header().Get("X-Safe-Trace"); got != "trace-42" {
			t.Fatalf("safe trailer X-Safe-Trace=%q want trace-42", got)
		}
	})

	t.Run("strips forbidden headers from upstream 103 Early Hints over real HTTP", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		t.Cleanup(func() { _ = ln.Close() })

		serverDone := make(chan struct{})
		go func() {
			defer close(serverDone)
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			defer conn.Close()
			br := bufio.NewReader(conn)
			req, err := http.ReadRequest(br)
			if err != nil {
				return
			}
			_, _ = io.Copy(io.Discard, req.Body)
			_ = req.Body.Close()

			_, _ = io.WriteString(conn,
				"HTTP/1.1 103 Early Hints\r\n"+
					"Set-Cookie: sid=early-hint-evil\r\n"+
					"Location: https://evil.example/early\r\n"+
					"Alt-Svc: h3=\"alt-early.example:443\"\r\n"+
					"Link: </safe.json>; rel=preload\r\n"+
					"\r\n"+
					"HTTP/1.1 200 OK\r\n"+
					"Content-Type: application/json\r\n"+
					"Content-Length: 11\r\n"+
					"\r\n"+
					`{"ok":true}`)
		}()

		snap := buildSnapshot(Config{UpstreamBaseURL: "http://" + ln.Addr().String(), UpstreamTimeoutSeconds: 10}, "sk-early-hint")
		rl := newRelay(func() *snapshot { return snap }, &counters{}, "")
		rl.pool.factory = func(timeout time.Duration) pooledTransport {
			tr := newUpstreamTransport(timeout)
			tr.Proxy = nil
			return tr
		}
		t.Cleanup(rl.CloseIdleConnections)

		proxySrv := httptest.NewServer(rl)
		t.Cleanup(proxySrv.Close)

		// Read raw HTTP response from proxySrv so we can inspect the 103 Early Hints block too.
		rawConn, err := net.DialTimeout("tcp", proxySrv.Listener.Addr().String(), 3*time.Second)
		if err != nil {
			t.Fatalf("dial proxy: %v", err)
		}
		defer rawConn.Close()
		_ = rawConn.SetDeadline(time.Now().Add(5 * time.Second))
		reqRaw := fmt.Sprintf("POST /v1/messages HTTP/1.1\r\nHost: %s\r\n%s: full\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
			proxySrv.Listener.Addr().String(), HeaderRole, len(anthropicBody), anthropicBody)
		if _, err := io.WriteString(rawConn, reqRaw); err != nil {
			t.Fatalf("write proxy request: %v", err)
		}
		wireBytes, err := io.ReadAll(rawConn)
		if err != nil {
			t.Fatalf("read proxy response: %v", err)
		}
		wireText := string(wireBytes)
		if !strings.Contains(wireText, `{"ok":true}`) {
			t.Fatalf("proxy response missing body: %q", wireText)
		}
		lowerWire := strings.ToLower(wireText)
		for _, forbidden := range []string{"early-hint-evil", "evil.example", "alt-early.example", "set-cookie:", "location:", "alt-svc:"} {
			if strings.Contains(lowerWire, forbidden) {
				t.Fatalf("103 Early Hints leaked %q on wire:\n%s", forbidden, wireText)
			}
		}
		waitSignal(t, serverDone, "raw 103 upstream completion")
	})

	t.Run("direct 1xx response statuses rejected as bad gateway", func(t *testing.T) {
		for _, status := range []int{http.StatusContinue, http.StatusSwitchingProtocols, http.StatusProcessing, http.StatusEarlyHints} {
			t.Run(fmt.Sprintf("status_%d", status), func(t *testing.T) {
				body := &closeTrackingBody{Reader: strings.NewReader("unexpected")}
				rl, counts, _ := newCaptureRelay(t, Config{}, "sk-info-status", func(req *http.Request) (*http.Response, error) {
					return &http.Response{
						StatusCode: status,
						Header:     http.Header{"Set-Cookie": {"sid=1xx"}},
						Body:       body,
						Request:    req,
					}, nil
				})
				rec := serveRecorder(rl, testRequest(http.MethodPost, "/v1/messages", anthropicBody, fullHeaders()))
				if rec.Code != http.StatusBadGateway {
					t.Fatalf("status=%d want 502 body=%s", rec.Code, rec.Body.String())
				}
				if !body.closed.Load() {
					t.Fatalf("status %d response body not closed", status)
				}
				if _, _, ue := counts.snapshot(); ue != 1 {
					t.Fatalf("upstreamErr=%d want 1", ue)
				}
			})
		}
	})
}

type trailerInjectingBody struct {
	io.Reader
	onClose func()
}

func (b *trailerInjectingBody) Close() error {
	if b.onClose != nil {
		b.onClose()
	}
	return nil
}

func TestControlCharsRejectedInUpstreamAndRequestPaths(t *testing.T) {
	badURLs := []string{
		"https://api.example.com/v1%00",
		"https://api.example.com/v1%0d%0a",
		"https://api.example.com/%0a/v1",
		"https://api.example.com/v1%7f",
	}
	for _, raw := range badURLs {
		snap := buildSnapshot(Config{UpstreamBaseURL: raw}, "sk-ctrl")
		if snap.ready || snap.base != nil {
			t.Fatalf("upstream URL with control chars %q was accepted", raw)
		}
	}

	rl, counts, capture := newCaptureRelay(t, Config{}, "sk-ctrl", nil)
	badPaths := []string{
		"/v1/messages%00",
		"/v1/messages%0d%0a",
		"/v1/messages%7f",
	}
	for _, p := range badPaths {
		req := httptest.NewRequest(http.MethodPost, p, strings.NewReader(anthropicBody))
		req.Header.Set(HeaderRole, "full")
		rec := serveRecorder(rl, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("path %q code=%d want 400 body=%s", p, rec.Code, rec.Body.String())
		}
	}
	if len(capture.snapshot()) != 0 {
		t.Fatalf("control-char request reached upstream")
	}
	if _, denied, _ := counts.snapshot(); denied != int64(len(badPaths)) {
		t.Fatalf("denied=%d want %d", denied, len(badPaths))
	}
}

func TestStatusViewSanitizesHubURLAndNeverLeaksCredentials(t *testing.T) {
	a := newApp()
	cfgJSON, _ := json.Marshal(Config{UpstreamBaseURL: "https://api.example.com/v1"})
	if _, err := a.init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  cfgJSON,
		Secrets: map[string]string{"upstream_api_key": "sk-hub-secret"},
		Hub:     wire.HubInfo{URL: "  https://user:example-pass@hub.example.com:8443/prefix/?token=hub-tok#frag  "},
	}}, nil); err != nil {
		t.Fatalf("init: %v", err)
	}

	view, err := a.renderStatus(context.Background(), &ext.UIRequest{})
	if err != nil {
		t.Fatalf("renderStatus: %v", err)
	}
	if err := wire.CheckView(view); err != nil {
		t.Fatalf("CheckView: %v", err)
	}
	raw, _ := json.Marshal(view)
	text := string(raw)
	for _, secret := range []string{"user:example-pass", "example-pass", "hub-tok", "#frag", "sk-hub-secret"} {
		if strings.Contains(text, secret) {
			t.Fatalf("status view leaked %q: %s", secret, text)
		}
	}
	wantEndpoint := "https://hub.example.com:8443/prefix" + extensionPrefix
	if !strings.Contains(text, wantEndpoint) {
		t.Fatalf("status view missing sanitized endpoint %q: %s", wantEndpoint, text)
	}

	// Non-HTTP hub URL falls back to placeholder rather than rendering arbitrary schemes.
	if got := sanitizeHubURL("javascript:alert(1)"); got != "" {
		t.Fatalf("sanitizeHubURL(javascript) = %q, want empty", got)
	}
}

func TestStaleSnapshotCannotEvictNewerPoolOrInstallZombieTransport(t *testing.T) {
	t.Run("stale generation request does not evict newer generation transport", func(t *testing.T) {
		var (
			mu      sync.Mutex
			created []*trackedTransport
			nextID  int
		)
		a := newApp()
		a.relay.pool.factory = func(timeout time.Duration) pooledTransport {
			mu.Lock()
			defer mu.Unlock()
			nextID++
			tr := &trackedTransport{id: nextID, timeout: timeout}
			created = append(created, tr)
			return tr
		}

		initWith := func(origin, key string) {
			t.Helper()
			cfgJSON, _ := json.Marshal(Config{
				UpstreamBaseURL:        origin,
				AuthMode:               "x-api-key",
				UpstreamTimeoutSeconds: 30,
			})
			if _, err := a.init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{
				Config:  cfgJSON,
				Secrets: map[string]string{"upstream_api_key": key},
			}}, nil); err != nil {
				t.Fatalf("init: %v", err)
			}
		}

		initWith("https://old.example.com/v1", "sk-old")
		staleSnap := a.current() // captured gen 1 before rotation

		// Rotate to gen 2 and warm gen 2's pooled transport.
		initWith("https://new.example.com/v1", "sk-new")
		if rec := serveRecorder(a.relay, testRequest(http.MethodPost, "/v1/messages", anthropicBody, fullHeaders())); rec.Code != http.StatusOK {
			t.Fatalf("gen-2 request status=%d", rec.Code)
		}
		mu.Lock()
		if len(created) != 1 {
			mu.Unlock()
			t.Fatalf("created=%d want 1", len(created))
		}
		gen2Tr := created[0]
		mu.Unlock()

		// Simulate an in-flight request that read staleSnap (gen 1) before rotation
		// and now reaches pool.acquireForGen after gen 2 is active.
		rt, release := a.relay.pool.acquireForGen(staleSnap.transportKey(), staleSnap.gen)
		staleTr := rt.(*trackedTransport)
		if staleTr.id == gen2Tr.id {
			t.Fatal("stale gen-1 acquire reused gen-2 transport")
		}
		if a.relay.pool.current == nil || a.relay.pool.current.transport != gen2Tr {
			t.Fatal("stale gen-1 acquire evicted gen-2 live pool.current")
		}
		if _, closes, _ := gen2Tr.snapshot(); closes != 0 {
			t.Fatalf("stale gen-1 acquire closed gen-2 transport: closes=%d", closes)
		}
		release()
		release() // idempotent double release

		if act, closes, closedAfterZero := staleTr.snapshot(); act != 0 || closes != 1 || !closedAfterZero {
			t.Fatalf("stale ephemeral transport not closed on release: active=%d closes=%d closedAfterZero=%v",
				act, closes, closedAfterZero)
		}
		// Gen-2 traffic continues reusing gen2Tr cleanly.
		if rec := serveRecorder(a.relay, testRequest(http.MethodPost, "/v1/messages", anthropicBody, fullHeaders())); rec.Code != http.StatusOK {
			t.Fatalf("post-stale gen-2 request status=%d", rec.Code)
		}
		if _, closes, _ := gen2Tr.snapshot(); closes != 0 {
			t.Fatalf("gen-2 transport closed unexpectedly: closes=%d", closes)
		}
		a.relay.CloseIdleConnections()
	})

	t.Run("stale generation request after fail-closed init does not install zombie pool", func(t *testing.T) {
		var (
			mu      sync.Mutex
			created []*trackedTransport
			nextID  int
		)
		a := newApp()
		a.relay.pool.factory = func(timeout time.Duration) pooledTransport {
			mu.Lock()
			defer mu.Unlock()
			nextID++
			tr := &trackedTransport{id: nextID, timeout: timeout}
			created = append(created, tr)
			return tr
		}

		cfgJSON, _ := json.Marshal(Config{UpstreamBaseURL: "https://revoked.example.com/v1", UpstreamTimeoutSeconds: 30})
		if _, err := a.init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  cfgJSON,
			Secrets: map[string]string{"upstream_api_key": "sk-revoked"},
		}}, nil); err != nil {
			t.Fatalf("init: %v", err)
		}
		staleSnap := a.current()

		// Fail-closed re-init clears the active snapshot and advances the epoch.
		if _, err := a.init(context.Background(), nil, nil); err == nil {
			t.Fatal("nil init unexpectedly succeeded")
		}

		// Late request carrying staleSnap must not leave a zombie transport in pool.current.
		rt, release := a.relay.pool.acquireForGen(staleSnap.transportKey(), staleSnap.gen)
		staleTr := rt.(*trackedTransport)
		if a.relay.pool.current != nil {
			t.Fatal("stale acquire after fail-closed init installed a zombie pool.current")
		}
		release()
		if act, closes, closedAfterZero := staleTr.snapshot(); act != 0 || closes != 1 || !closedAfterZero {
			t.Fatalf("ephemeral transport after fail-closed init leaked: active=%d closes=%d closedAfterZero=%v",
				act, closes, closedAfterZero)
		}
	})
}

func TestDrainProtocolLifecycleAndStreamingCutover(t *testing.T) {
	t.Run("disabled when hub does not advertise extension_drain", func(t *testing.T) {
		a := newApp()
		cfgJSON, _ := json.Marshal(Config{UpstreamBaseURL: "https://api.example.com/v1"})
		if _, err := a.init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  cfgJSON,
			Secrets: map[string]string{"upstream_api_key": "sk-no-drain"},
		}}, nil); err != nil {
			t.Fatalf("init: %v", err)
		}
		_, err := a.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionDrain})
		if err == nil {
			t.Fatal("expected unknown_method error when hub lacks extension_drain capability")
		}
		var extErr *ext.Error
		if !errors.As(err, &extErr) || extErr.Code != wire.ErrorCodeUnknownMethod {
			t.Fatalf("unexpected drain error: %v", err)
		}
		if a.drain.isDraining() {
			t.Fatal("draining flag set when capability disabled")
		}
	})

	t.Run("drains active SSE stream, blocks new requests, preserves auth order, and resumes", func(t *testing.T) {
		streamStarted := make(chan struct{})
		releaseStream := make(chan struct{})
		var upstreamHits atomic.Int64

		upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hit := upstreamHits.Add(1)
			if hit == 1 {
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				fl := w.(http.Flusher)
				fmt.Fprint(w, "event: start\ndata: 1\n\n")
				fl.Flush()
				close(streamStarted)
				<-releaseStream
				fmt.Fprint(w, "event: end\ndata: 2\n\n")
				fl.Flush()
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		t.Cleanup(upSrv.Close)

		var (
			mu      sync.Mutex
			created []*http.Transport
		)
		a := newApp()
		a.relay.pool.factory = func(timeout time.Duration) pooledTransport {
			tr := newUpstreamTransport(timeout)
			tr.Proxy = nil
			mu.Lock()
			created = append(created, tr)
			mu.Unlock()
			return tr
		}
		t.Cleanup(a.relay.CloseIdleConnections)

		cfgJSON, _ := json.Marshal(Config{
			UpstreamBaseURL:        upSrv.URL,
			AllowedDevices:         "device-allowed",
			UpstreamTimeoutSeconds: 30,
		})
		if _, err := a.init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  cfgJSON,
			Secrets: map[string]string{"upstream_api_key": "sk-drain-live"},
			Hub: wire.HubInfo{
				URL:          "https://hub.example.com",
				Capabilities: []string{wire.HubCapabilityExtensionDrain},
			},
		}}, nil); err != nil {
			t.Fatalf("init: %v", err)
		}

		// Start one long-lived SSE stream.
		wStream := newChunkRecorder()
		streamReq := testRequest(http.MethodPost, "/v1/messages", anthropicBody, map[string]string{
			HeaderRole:   "full",
			HeaderDevice: "device-allowed",
		})
		streamDone := make(chan struct{})
		go func() {
			defer close(streamDone)
			a.httpHandler().ServeHTTP(wStream, streamReq)
		}()
		waitSignal(t, streamStarted, "in-flight SSE stream start")

		// Initiate drain while stream is active.
		res, err := a.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionDrain})
		if err != nil {
			t.Fatalf("drain: %v", err)
		}
		if res.Drained || res.SafeToCutover || res.Resumed {
			t.Fatalf("drain with active stream = %+v, want Drained=false SafeToCutover=false", res)
		}
		if a.counts.activeStreams() != 1 {
			t.Fatalf("activeStreams=%d want 1", a.counts.activeStreams())
		}

		// Status UI shows Draining and Active streams = 1.
		view, err := a.renderStatus(context.Background(), &ext.UIRequest{})
		if err != nil {
			t.Fatalf("renderStatus: %v", err)
		}
		if err := wire.CheckView(view); err != nil {
			t.Fatalf("CheckView while draining: %v", err)
		}
		if len(view.Sections) == 0 || view.Sections[0].Title != "Draining" {
			t.Fatalf("readiness section while draining = %+v, want Draining", view.Sections)
		}

		// New authorized request is rejected with 503 + Retry-After and does not hit upstream.
		drainingRec := serveRecorder(a.relay, testRequest(http.MethodPost, "/v1/messages", anthropicBody, map[string]string{
			HeaderRole:   "full",
			HeaderDevice: "device-allowed",
		}))
		if drainingRec.Code != http.StatusServiceUnavailable {
			t.Fatalf("draining request code=%d want 503 body=%s", drainingRec.Code, drainingRec.Body.String())
		}
		if got := drainingRec.Header().Get("Retry-After"); got != "5" {
			t.Fatalf("Retry-After=%q want 5", got)
		}
		var env relayErrorEnvelope
		if err := json.Unmarshal(drainingRec.Body.Bytes(), &env); err != nil {
			t.Fatalf("decode draining error: %v", err)
		}
		if env.Error.Type != "relay_draining" {
			t.Fatalf("error.type=%q want relay_draining", env.Error.Type)
		}

		// Auth-before-state: unauthorized callers still receive 403 while draining.
		unauthRec := serveRecorder(a.relay, testRequest(http.MethodPost, "/v1/messages", anthropicBody, map[string]string{
			HeaderRole: "extension",
		}))
		if unauthRec.Code != http.StatusForbidden {
			t.Fatalf("unauth while draining code=%d want 403", unauthRec.Code)
		}
		deniedDevRec := serveRecorder(a.relay, testRequest(http.MethodPost, "/v1/messages", anthropicBody, map[string]string{
			HeaderRole:   "full",
			HeaderDevice: "device-denied",
		}))
		if deniedDevRec.Code != http.StatusForbidden {
			t.Fatalf("denied device while draining code=%d want 403", deniedDevRec.Code)
		}
		if upstreamHits.Load() != 1 {
			t.Fatalf("upstreamHits=%d want 1 while draining", upstreamHits.Load())
		}
		if _, _, ue := a.counts.snapshot(); ue != 0 {
			t.Fatalf("upstreamErr=%d want 0 for drain rejections", ue)
		}

		// Finish active stream; status must flip to Drained + SafeToCutover.
		close(releaseStream)
		waitSignal(t, streamDone, "in-flight SSE stream finish")
		statusCode, _, streamBody := wStream.snapshot()
		if statusCode != http.StatusOK || !strings.Contains(streamBody, "event: end") {
			t.Fatalf("in-flight stream interrupted: status=%d body=%q", statusCode, streamBody)
		}

		statusRes, err := a.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionStatus})
		if err != nil {
			t.Fatalf("drain status: %v", err)
		}
		if !statusRes.Drained || !statusRes.SafeToCutover || statusRes.Resumed {
			t.Fatalf("drain status after finish = %+v, want Drained=true SafeToCutover=true", statusRes)
		}
		if a.counts.activeStreams() != 0 {
			t.Fatalf("activeStreams=%d want 0 after drain", a.counts.activeStreams())
		}

		// Resume admission and verify normal traffic succeeds again.
		resumeRes, err := a.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionResume})
		if err != nil {
			t.Fatalf("drain resume: %v", err)
		}
		if resumeRes.Drained || !resumeRes.SafeToCutover || !resumeRes.Resumed {
			t.Fatalf("drain resume = %+v, want Drained=false SafeToCutover=true Resumed=true", resumeRes)
		}
		okRec := serveRecorder(a.relay, testRequest(http.MethodPost, "/v1/messages", anthropicBody, map[string]string{
			HeaderRole:   "full",
			HeaderDevice: "device-allowed",
		}))
		if okRec.Code != http.StatusOK {
			t.Fatalf("post-resume request code=%d body=%s", okRec.Code, okRec.Body.String())
		}
		if upstreamHits.Load() != 2 {
			t.Fatalf("upstreamHits=%d want 2 after resume", upstreamHits.Load())
		}
	})

	t.Run("mid-stream abort panic releases drain lease and active stream count", func(t *testing.T) {
		a := newApp()
		cfgJSON, _ := json.Marshal(Config{UpstreamBaseURL: "https://api.example.com/v1", UpstreamTimeoutSeconds: 30})
		if _, err := a.init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  cfgJSON,
			Secrets: map[string]string{"upstream_api_key": "sk-abort-drain"},
			Hub:     wire.HubInfo{Capabilities: []string{wire.HubCapabilityExtensionDrain}},
		}}, nil); err != nil {
			t.Fatalf("init: %v", err)
		}
		a.relay.upstreamTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/event-stream"}},
				Body:       io.NopCloser(errReader{err: io.ErrUnexpectedEOF}),
				Request:    req,
			}, nil
		})

		req := testRequest(http.MethodPost, "/v1/messages", anthropicBody, fullHeaders())
		req = req.WithContext(context.WithValue(req.Context(), http.ServerContextKey, &http.Server{}))
		var recovered any
		func() {
			defer func() { recovered = recover() }()
			a.httpHandler().ServeHTTP(httptest.NewRecorder(), req)
		}()
		if recovered != http.ErrAbortHandler {
			t.Fatalf("recovered=%v want http.ErrAbortHandler", recovered)
		}
		if a.counts.activeStreams() != 0 {
			t.Fatalf("activeStreams=%d want 0 after abort panic", a.counts.activeStreams())
		}
		res, err := a.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionDrain})
		if err != nil {
			t.Fatalf("drain after abort: %v", err)
		}
		if !res.Drained || !res.SafeToCutover {
			t.Fatalf("drain after abort = %+v, want Drained=true SafeToCutover=true", res)
		}
	})

	t.Run("wire RPC drain protocol round-trip via ext.Serve", func(t *testing.T) {
		a := newApp()
		inR, inW := io.Pipe()
		outR, outW := io.Pipe()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		serveDone := make(chan error, 1)
		go func() {
			serveDone <- ext.Serve(ctx, inR, outW, a.program())
		}()

		enc := json.NewEncoder(inW)
		dec := json.NewDecoder(outR)
		call := func(id int, method string, params any) map[string]any {
			t.Helper()
			if err := enc.Encode(map[string]any{"id": fmt.Sprintf("%d", id), "method": method, "params": params}); err != nil {
				t.Fatalf("encode %s: %v", method, err)
			}
			var resp map[string]any
			if err := dec.Decode(&resp); err != nil {
				t.Fatalf("decode %s: %v", method, err)
			}
			return resp
		}

		initResp := call(1, wire.MethodInitialize, wire.InitializeParams{
			Protocol: ext.Protocol,
			Config:   json.RawMessage(`{"upstream_base_url":"https://api.example.com/v1"}`),
			Secrets:  map[string]string{"upstream_api_key": "sk-rpc-drain"},
			Hub:      wire.HubInfo{Capabilities: []string{wire.HubCapabilityExtensionDrain}},
		})
		if initResp["error"] != nil {
			t.Fatalf("initialize error: %v", initResp["error"])
		}

		drainResp := call(2, wire.MethodDrain, wire.DrainParams{Action: wire.DrainActionDrain})
		if drainResp["error"] != nil {
			t.Fatalf("drain error: %v", drainResp["error"])
		}
		rawRes, _ := json.Marshal(drainResp["result"])
		var dr wire.DrainResult
		if err := json.Unmarshal(rawRes, &dr); err != nil || !dr.Drained || !dr.SafeToCutover {
			t.Fatalf("drain result = %s err=%v", rawRes, err)
		}

		badResp := call(3, wire.MethodDrain, map[string]any{"action": "drain", "timeout_ms": -1})
		if badResp["error"] == nil {
			t.Fatalf("expected invalid_params error for negative timeout_ms: %v", badResp)
		}

		resumeResp := call(4, wire.MethodDrain, wire.DrainParams{Action: wire.DrainActionResume})
		if resumeResp["error"] != nil {
			t.Fatalf("resume error: %v", resumeResp["error"])
		}

		_ = inW.Close()
		cancel()
		_ = outR.Close()
		select {
		case <-serveDone:
		case <-time.After(3 * time.Second):
			t.Fatal("ext.Serve did not exit")
		}
	})
}

type blockingProbeBody struct {
	once    sync.Once
	started chan struct{}
	release <-chan struct{}
	payload []byte
	read    bool
	reads   atomic.Int64
}

func (b *blockingProbeBody) Read(p []byte) (int, error) {
	b.reads.Add(1)
	if b.started != nil {
		b.once.Do(func() { close(b.started) })
	}
	if b.release != nil {
		<-b.release
	}
	if b.read || len(b.payload) == 0 {
		return 0, io.EOF
	}
	b.read = true
	n := copy(p, b.payload)
	return n, nil
}

func (b *blockingProbeBody) Close() error { return nil }

func TestDrainWaitsForChunkedModelsBodyProbeAndRejectsNewModelsRequests(t *testing.T) {
	newDrainingApp := func(t *testing.T, upstreamHits *atomic.Int64) *app {
		t.Helper()
		a := newApp()
		cfgJSON, _ := json.Marshal(Config{
			UpstreamBaseURL:        "https://api.example.com/v1",
			UpstreamTimeoutSeconds: 30,
		})
		if _, err := a.init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  cfgJSON,
			Secrets: map[string]string{"upstream_api_key": "sk-drain-models"},
			Hub: wire.HubInfo{
				URL:          "https://hub.example.com",
				Capabilities: []string{wire.HubCapabilityExtensionDrain},
			},
		}}, nil); err != nil {
			t.Fatalf("init: %v", err)
		}
		a.relay.upstreamTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
			upstreamHits.Add(1)
			return jsonUpstreamResponse(req, http.StatusOK, `{"data":[]}`), nil
		})
		t.Cleanup(a.relay.CloseIdleConnections)
		return a
	}

	t.Run("chunked GET /v1/models blocked in body probe holds drain lease until EOF", func(t *testing.T) {
		var upstreamHits atomic.Int64
		a := newDrainingApp(t, &upstreamHits)

		probeStarted := make(chan struct{})
		releaseBody := make(chan struct{})
		req := httptest.NewRequest(http.MethodGet, "/v1/models", &blockingProbeBody{
			started: probeStarted,
			release: releaseBody,
		})
		req.ContentLength = -1
		req.Header.Set(HeaderRole, "full")

		rec := httptest.NewRecorder()
		done := make(chan struct{})
		go func() {
			defer close(done)
			a.httpHandler().ServeHTTP(rec, req)
		}()

		waitSignal(t, probeStarted, "chunked GET /v1/models body probe start")
		if upstreamHits.Load() != 0 {
			t.Fatalf("upstreamHits=%d want 0 while blocked in body probe", upstreamHits.Load())
		}
		if got := a.counts.activeStreams(); got != 1 {
			t.Fatalf("activeStreams=%d want 1 while blocked in body probe", got)
		}

		// Drain must report not drained / not safe to cutover while body probe is blocked.
		res, err := a.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionDrain})
		if err != nil {
			t.Fatalf("drain: %v", err)
		}
		if res.Drained || res.SafeToCutover || res.Resumed {
			t.Fatalf("drain during body probe = %+v, want Drained=false SafeToCutover=false", res)
		}

		statusRes, err := a.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionStatus})
		if err != nil {
			t.Fatalf("drain status: %v", err)
		}
		if statusRes.Drained || statusRes.SafeToCutover {
			t.Fatalf("drain status during body probe = %+v, want Drained=false SafeToCutover=false", statusRes)
		}

		// New GET /v1/models requests while draining must fail fast with 503 without probing body.
		for _, tc := range []struct {
			name    string
			chunked bool
		}{
			{name: "empty_get_models", chunked: false},
			{name: "chunked_get_models", chunked: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var newReq *http.Request
				var blockedBody *blockingProbeBody
				if tc.chunked {
					neverReleased := make(chan struct{})
					blockedBody = &blockingProbeBody{release: neverReleased}
					newReq = httptest.NewRequest(http.MethodGet, "/v1/models", blockedBody)
					newReq.ContentLength = -1
				} else {
					newReq = testRequest(http.MethodGet, "/v1/models", "", fullHeaders())
				}
				newReq.Header.Set(HeaderRole, "full")

				newRec := serveRecorder(a.relay, newReq)
				if newRec.Code != http.StatusServiceUnavailable {
					t.Fatalf("status=%d want 503 body=%s", newRec.Code, newRec.Body.String())
				}
				if got := newRec.Header().Get("Retry-After"); got != "5" {
					t.Fatalf("Retry-After=%q want 5", got)
				}
				var env relayErrorEnvelope
				if err := json.Unmarshal(newRec.Body.Bytes(), &env); err != nil {
					t.Fatalf("decode error envelope: %v", err)
				}
				if env.Error.Type != "relay_draining" {
					t.Fatalf("error.type=%q want relay_draining", env.Error.Type)
				}
				if blockedBody != nil && blockedBody.reads.Load() != 0 {
					t.Fatalf("draining GET /v1/models probed body %d times, want 0", blockedBody.reads.Load())
				}
			})
		}

		// Release the body probe to EOF: the admitted request finishes cleanly and drain completes.
		close(releaseBody)
		waitSignal(t, done, "admitted GET /v1/models completion")
		if rec.Code != http.StatusOK {
			t.Fatalf("admitted GET /v1/models status=%d body=%s", rec.Code, rec.Body.String())
		}
		if upstreamHits.Load() != 1 {
			t.Fatalf("upstreamHits=%d want 1 after admitted GET /v1/models completed", upstreamHits.Load())
		}
		if got := a.counts.activeStreams(); got != 0 {
			t.Fatalf("activeStreams=%d want 0 after completion", got)
		}
		if _, denied, ue := a.counts.snapshot(); denied != 0 || ue != 0 {
			t.Fatalf("counters denied=%d upstreamErr=%d want 0/0", denied, ue)
		}

		finalRes, err := a.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionStatus})
		if err != nil {
			t.Fatalf("final drain status: %v", err)
		}
		if !finalRes.Drained || !finalRes.SafeToCutover || finalRes.Resumed {
			t.Fatalf("final drain status = %+v, want Drained=true SafeToCutover=true", finalRes)
		}
	})

	t.Run("chunked GET /v1/models rejected for non-empty body still releases drain lease", func(t *testing.T) {
		var upstreamHits atomic.Int64
		a := newDrainingApp(t, &upstreamHits)

		probeStarted := make(chan struct{})
		releaseBody := make(chan struct{})
		req := httptest.NewRequest(http.MethodGet, "/v1/models", &blockingProbeBody{
			started: probeStarted,
			release: releaseBody,
			payload: []byte("x"),
		})
		req.ContentLength = -1
		req.Header.Set(HeaderRole, "full")

		rec := httptest.NewRecorder()
		done := make(chan struct{})
		go func() {
			defer close(done)
			a.httpHandler().ServeHTTP(rec, req)
		}()

		waitSignal(t, probeStarted, "chunked non-empty GET /v1/models probe start")
		res, err := a.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionDrain})
		if err != nil {
			t.Fatalf("drain: %v", err)
		}
		if res.Drained || res.SafeToCutover {
			t.Fatalf("drain during non-empty body probe = %+v, want Drained=false SafeToCutover=false", res)
		}

		close(releaseBody)
		waitSignal(t, done, "rejected GET /v1/models completion")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status=%d want 400 body=%s", rec.Code, rec.Body.String())
		}
		if upstreamHits.Load() != 0 {
			t.Fatalf("upstreamHits=%d want 0 for rejected non-empty GET /v1/models", upstreamHits.Load())
		}
		if got := a.counts.activeStreams(); got != 0 {
			t.Fatalf("activeStreams=%d want 0 after rejection", got)
		}

		finalRes, err := a.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionStatus})
		if err != nil {
			t.Fatalf("final drain status: %v", err)
		}
		if !finalRes.Drained || !finalRes.SafeToCutover {
			t.Fatalf("final drain status after 400 = %+v, want Drained=true SafeToCutover=true", finalRes)
		}
	})
}

func TestEpochFencedPoolAndDrainSeededProperty(t *testing.T) {
	origins := []string{
		"https://alpha.example.com/v1",
		"https://beta.example.com/v1",
	}
	keys := []string{"sk-prop-a", "sk-prop-b"}

	var (
		staleAcquires     int
		freshAcquires     int
		drainBlocks       int
		drainResumes      int
		failClosedReInits int
		statusChecks      int
	)

	const (
		seedCount    = 20
		stepsPerSeed = 60
	)
	for seed := uint64(1); seed <= seedCount; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed^0x517cc1b727220a95))
		var (
			mu      sync.Mutex
			created []*trackedTransport
			nextID  int
		)
		a := newApp()
		a.relay.pool.factory = func(timeout time.Duration) pooledTransport {
			mu.Lock()
			defer mu.Unlock()
			nextID++
			tr := &trackedTransport{id: nextID, timeout: timeout}
			created = append(created, tr)
			return tr
		}

		var savedSnaps []*snapshot
		draining := false
		ready := false

		initReady := func(origin, key string) {
			cfgJSON, _ := json.Marshal(Config{UpstreamBaseURL: origin, UpstreamTimeoutSeconds: 30})
			if _, err := a.init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{
				Config:  cfgJSON,
				Secrets: map[string]string{"upstream_api_key": key},
				Hub: wire.HubInfo{
					URL:          "https://hub.example.com",
					Capabilities: []string{wire.HubCapabilityExtensionDrain},
				},
			}}, nil); err != nil {
				t.Fatalf("seed=%d initReady: %v", seed, err)
			}
			ready = true
			savedSnaps = append(savedSnaps, a.current())
		}

		initReady(origins[0], keys[0])

		for step := 0; step < stepsPerSeed; step++ {
			switch rng.IntN(7) {
			case 0, 1: // rotate config
				initReady(origins[rng.IntN(len(origins))], keys[rng.IntN(len(keys))])
			case 2: // fail-closed re-init
				if _, err := a.init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{
					Config:  json.RawMessage(`{"upstream_timeout_seconds":"bad"}`),
					Secrets: map[string]string{"upstream_api_key": "sk-bad"},
					Hub:     wire.HubInfo{Capabilities: []string{wire.HubCapabilityExtensionDrain}},
				}}, nil); err == nil {
					t.Fatalf("seed=%d step=%d malformed init succeeded", seed, step)
				}
				ready = false
				failClosedReInits++
			case 3: // acquire with a possibly stale saved snapshot
				snap := savedSnaps[rng.IntN(len(savedSnaps))]
				curBefore := a.relay.pool.current
				rt, release := a.relay.pool.acquireForGen(snap.transportKey(), snap.gen)
				tr := rt.(*trackedTransport)
				curAfter := a.relay.pool.current
				isStale := snap.gen < a.initGen || !ready
				if isStale {
					staleAcquires++
					if curAfter != curBefore {
						t.Fatalf("seed=%d step=%d stale acquire mutated pool.current", seed, step)
					}
					release()
					if act, closes, closedAfterZero := tr.snapshot(); act != 0 || closes != 1 || !closedAfterZero {
						t.Fatalf("seed=%d step=%d stale ephemeral transport leaked: act=%d closes=%d closed=%v",
							seed, step, act, closes, closedAfterZero)
					}
				} else {
					freshAcquires++
					release()
				}
			case 4: // toggle drain or check status
				if !draining {
					res, err := a.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionDrain})
					if err != nil || !res.Drained || !res.SafeToCutover {
						t.Fatalf("seed=%d step=%d drain=%+v err=%v", seed, step, res, err)
					}
					draining = true
				} else {
					res, err := a.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionResume})
					if err != nil || !res.Resumed {
						t.Fatalf("seed=%d step=%d resume=%+v err=%v", seed, step, res, err)
					}
					draining = false
					drainResumes++
				}
			case 5: // send request through relay
				rec := serveRecorder(a.relay, testRequest(http.MethodPost, "/v1/messages", anthropicBody, fullHeaders()))
				switch {
				case !ready:
					if rec.Code != http.StatusServiceUnavailable {
						t.Fatalf("seed=%d step=%d unready code=%d want 503", seed, step, rec.Code)
					}
				case draining:
					if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "5" {
						t.Fatalf("seed=%d step=%d draining code=%d retry=%q", seed, step, rec.Code, rec.Header().Get("Retry-After"))
					}
					drainBlocks++
				default:
					if rec.Code != http.StatusOK {
						t.Fatalf("seed=%d step=%d ready code=%d body=%s", seed, step, rec.Code, rec.Body.String())
					}
				}
			default: // render status UI
				view, err := a.renderStatus(context.Background(), nil)
				if err != nil {
					t.Fatalf("seed=%d step=%d renderStatus: %v", seed, step, err)
				}
				if err := wire.CheckView(view); err != nil {
					t.Fatalf("seed=%d step=%d CheckView: %v", seed, step, err)
				}
				raw, _ := json.Marshal(view)
				for _, sec := range append(append([]string(nil), keys...), "sk-bad") {
					if bytes.Contains(raw, []byte(sec)) {
						t.Fatalf("seed=%d step=%d status UI leaked %q", seed, step, sec)
					}
				}
				statusChecks++
			}
		}

		a.relay.CloseIdleConnections()
		mu.Lock()
		for _, tr := range created {
			if act, closes, closedAfterZero := tr.snapshot(); act != 0 || closes == 0 || !closedAfterZero {
				mu.Unlock()
				t.Fatalf("seed=%d tr#%d leaked at end: active=%d closes=%d closedAfterZero=%v",
					seed, tr.id, act, closes, closedAfterZero)
			}
		}
		mu.Unlock()
	}

	if staleAcquires == 0 || freshAcquires == 0 || drainBlocks == 0 || drainResumes == 0 || failClosedReInits == 0 || statusChecks == 0 {
		t.Fatalf("anti-vacuity failed: stale=%d fresh=%d drainBlocks=%d drainResumes=%d failClosed=%d status=%d",
			staleAcquires, freshAcquires, drainBlocks, drainResumes, failClosedReInits, statusChecks)
	}
}

func TestConcurrentInitDrainProxyAndStatusRace(t *testing.T) {
	a := newApp()
	a.relay.pool.factory = func(timeout time.Duration) pooledTransport {
		return &trackedTransport{timeout: timeout}
	}
	t.Cleanup(a.relay.CloseIdleConnections)

	initCfg := func(origin, key, hubURL string) {
		cfgJSON, _ := json.Marshal(Config{UpstreamBaseURL: origin, UpstreamTimeoutSeconds: 30})
		_, _ = a.init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  cfgJSON,
			Secrets: map[string]string{"upstream_api_key": key},
			Hub: wire.HubInfo{
				URL:          hubURL,
				Capabilities: []string{wire.HubCapabilityExtensionDrain},
			},
		}}, nil)
	}
	initCfg("https://one.example.com/v1", "sk-race-a", "https://hub-a.example.com")

	var wg sync.WaitGroup
	// Concurrent config rotators.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 40; i++ {
			if i%2 == 0 {
				initCfg("https://one.example.com/v1", "sk-race-a", "https://hub-a.example.com")
			} else {
				initCfg("https://two.example.com/v1", "sk-race-b", "https://hub-b.example.com")
			}
		}
	}()

	// Concurrent drain/status/resume callers.
	wg.Add(1)
	go func() {
		defer wg.Done()
		actions := []wire.DrainAction{wire.DrainActionDrain, wire.DrainActionStatus, wire.DrainActionResume}
		for i := 0; i < 60; i++ {
			_, _ = a.handleDrain(context.Background(), wire.DrainParams{Action: actions[i%len(actions)]})
		}
		_, _ = a.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionResume})
	}()

	// Concurrent proxy callers.
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				rec := serveRecorder(a.relay, testRequest(http.MethodPost, "/v1/messages", anthropicBody, fullHeaders()))
				if rec.Code != http.StatusOK && rec.Code != http.StatusServiceUnavailable {
					t.Errorf("unexpected status=%d body=%s", rec.Code, rec.Body.String())
				}
			}
		}()
	}

	// Concurrent status UI renderers.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			view, err := a.renderStatus(context.Background(), nil)
			if err != nil {
				t.Errorf("renderStatus: %v", err)
				return
			}
			if err := wire.CheckView(view); err != nil {
				t.Errorf("CheckView: %v", err)
				return
			}
		}
	}()

	wg.Wait()
	if a.counts.activeStreams() != 0 {
		t.Fatalf("activeStreams=%d want 0 after concurrent test", a.counts.activeStreams())
	}
}
