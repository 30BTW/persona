package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// newSilentWSServer completes the Home Assistant WebSocket auth handshake and then
// stops responding (ignoring subsequent writes and close frames) until release closes.
func newSilentWSServer(t *testing.T, authOK bool) (*httptest.Server, *atomic.Int32, chan struct{}) {
	t.Helper()
	var authHits atomic.Int32
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/websocket" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		if err := c.Write(ctx, websocket.MessageText, []byte(`{"type":"auth_required"}`)); err != nil {
			return
		}
		if _, _, err := c.Read(ctx); err != nil {
			return
		}
		authHits.Add(1)
		if !authOK {
			_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"auth_invalid","message":"Invalid access token"}`))
			return
		}
		if err := c.Write(ctx, websocket.MessageText, []byte(`{"type":"auth_ok"}`)); err != nil {
			return
		}
		// Never read or answer again until test cleanup closes release.
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() {
		close(release)
		srv.Close()
	})
	return srv, &authHits, release
}

func TestWSConnCloseDoesNotStallAgainstReadLoop(t *testing.T) {
	srv, _, _ := newSilentWSServer(t, true)
	h := newHA(srv.URL, "token-ok", false)
	w, err := h.dialWS(context.Background())
	if err != nil {
		t.Fatalf("dialWS: %v", err)
	}
	done := make(chan struct{})
	go func() {
		w.close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(1 * time.Second):
		t.Fatal("wsConn.close stalled waiting for peer close handshake while readLoop held readMu")
	}
	select {
	case <-w.done:
	case <-time.After(1 * time.Second):
		t.Fatal("wsConn.readLoop did not exit after close")
	}
}

func TestWSCloseDoesNotBlockConfigureDuringDial(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	accepted := make(chan net.Conn, 4)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			accepted <- c
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		for {
			select {
			case c := <-accepted:
				_ = c.Close()
			default:
				return
			}
		}
	})

	a := newApp(func(string, ...any) {})
	a.configure(Config{URL: "http://" + ln.Addr().String()}, "tok-hang")
	h, _, _ := a.client()

	wsErr := make(chan error, 1)
	dialCtx, dialCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer dialCancel()
	go func() {
		wsErr <- h.WS(dialCtx, "config/device_registry/list", nil, nil)
	}()

	select {
	case <-accepted:
	case <-time.After(2 * time.Second):
		t.Fatal("WS dial never connected to listener")
	}

	reconfDone := make(chan struct{})
	go func() {
		a.configure(Config{URL: "http://127.0.0.1:1"}, "tok-new")
		_ = a.status()
		close(reconfDone)
	}()

	select {
	case <-reconfDone:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("app.configure / app.status blocked on in-flight ha.WS dial")
	}

	select {
	case err := <-wsErr:
		if err == nil {
			t.Fatal("expected WS call on closed client to fail")
		}
	case <-time.After(1 * time.Second):
		t.Fatal("in-flight ha.WS dial was not canceled by closeWS")
	}
}

func TestWSClosedClientDoesNotLeakReDialedConn(t *testing.T) {
	srv, hits, _ := newSilentWSServer(t, true)
	h := newHA(srv.URL, "token-ok", false)
	h.closeWS()
	if err := h.WS(context.Background(), "config/device_registry/list", nil, nil); err == nil {
		t.Fatal("expected WS on already-closed ha client to fail")
	}
	if hits.Load() != 0 {
		t.Fatalf("closed ha client dialed WebSocket %d time(s), want 0", hits.Load())
	}
	h.wsMu.Lock()
	leaked := h.wsc
	h.wsMu.Unlock()
	if leaked != nil {
		leaked.close()
		t.Fatal("closed ha client stored a leaked wsConn in h.wsc")
	}
}

func TestWSAuthPauseAndStatusNotSignedIn(t *testing.T) {
	srv, hits, _ := newSilentWSServer(t, false)
	a := newApp(func(string, ...any) {})
	a.configure(Config{URL: srv.URL}, "wrong-token")
	h, _, _ := a.client()

	if err := h.WS(context.Background(), "config/device_registry/list", nil, nil); err != errWSAuth {
		t.Fatalf("first WS err = %v, want errWSAuth", err)
	}
	if st := a.status(); st["state"] != "not_signed_in" {
		t.Fatalf("status after errWSAuth = %v, want state=not_signed_in", st)
	}
	if err := h.WS(context.Background(), "config/device_registry/list", nil, nil); err != errWSAuth {
		t.Fatalf("second WS err = %v, want errWSAuth", err)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("WS auth hammered server %d times during authPause, want 1", got)
	}
}

func TestWSConnSendReturnsImmediatelyWhenDoneClosed(t *testing.T) {
	srv, _, _ := newSilentWSServer(t, true)
	h := newHA(srv.URL, "token-ok", false)
	w, err := h.dialWS(context.Background())
	if err != nil {
		t.Fatalf("dialWS: %v", err)
	}
	defer w.close()

	// Simulate the race where readLoop drained pending and closed w.done without closing a freshly inserted pending channel.
	// Send a command, then simulate close while waiting.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	errCh := make(chan error, 1)
	go func() {
		errCh <- w.send(ctx, "ping", nil, nil, nil)
	}()

	// Wait until pending has our command, remove it from pending (simulating send winning after drain), then close w.
	deadline := time.After(1 * time.Second)
	for {
		w.mu.Lock()
		n := len(w.pending)
		if n > 0 {
			clear(w.pending)
			w.mu.Unlock()
			break
		}
		w.mu.Unlock()
		select {
		case <-deadline:
			t.Fatal("command never entered pending map")
		default:
		}
	}
	w.close()
	select {
	case err := <-errCh:
		if err == nil || errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("send err = %v, want immediate disconnect error (not deadline)", err)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("wsConn.send hung after w.done closed because select ignores <-w.done")
	}
}

func TestWatcherRunDrainsTimersAndCancelsDeliveryOnShutdown(t *testing.T) {
	oldBatch, oldHold := batchFor, holdUnit
	batchFor, holdUnit = 80*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { batchFor, holdUnit = oldBatch, oldHold })

	var notified atomic.Int32
	hubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		notified.Add(1)
		_, _ = io.WriteString(w, `{"sent":true}`)
	}))
	defer hubSrv.Close()

	var subsMu sync.Mutex
	var pushEvent func(entity string, oldS, newS State)
	haSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/states":
			_, _ = io.WriteString(w, `[]`)
		case "/api/template":
			_, _ = io.WriteString(w, `[]`)
		case "/api/websocket":
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer c.CloseNow()
			ctx := r.Context()
			_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"auth_required"}`))
			_, _, _ = c.Read(ctx)
			_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"auth_ok"}`))
			for {
				_, raw, err := c.Read(ctx)
				if err != nil {
					return
				}
				var req struct {
					ID   int    `json:"id"`
					Type string `json:"type"`
				}
				_ = json.Unmarshal(raw, &req)
				if req.Type == "subscribe_events" {
					subID := req.ID
					subsMu.Lock()
					pushEvent = func(entity string, oldS, newS State) {
						msg, _ := json.Marshal(map[string]any{
							"id":   subID,
							"type": "event",
							"event": map[string]any{
								"data": map[string]any{
									"entity_id": entity,
									"old_state": oldS,
									"new_state": newS,
								},
							},
						})
						_ = c.Write(context.Background(), websocket.MessageText, msg)
					}
					subsMu.Unlock()
					resp, _ := json.Marshal(map[string]any{"id": req.ID, "type": "result", "success": true})
					_ = c.Write(ctx, websocket.MessageText, resp)
				}
			}
		}
	}))
	defer haSrv.Close()

	a := newApp(func(string, ...any) {})
	a.configure(Config{URL: haSrv.URL, Watches: []string{
		"binary_sensor.door =on for=2",
		"binary_sensor.leak =on",
	}}, "tok-ok")
	a.hub = newHubAPI(hubSrv.URL, "pext_test", []string{"notify"})

	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan struct{})
	go func() {
		a.watch.run(ctx)
		close(runDone)
	}()

	waitFor(t, "watcher connected", func() bool {
		a.watch.mu.Lock()
		defer a.watch.mu.Unlock()
		return a.watch.connected
	})

	subsMu.Lock()
	push := pushEvent
	subsMu.Unlock()
	push("binary_sensor.door", State{EntityID: "binary_sensor.door", State: "off"}, State{EntityID: "binary_sensor.door", State: "on"})
	push("binary_sensor.leak", State{EntityID: "binary_sensor.leak", State: "off"}, State{EntityID: "binary_sensor.leak", State: "on"})

	waitFor(t, "hold timer and batch queue armed", func() bool {
		a.watch.mu.Lock()
		defer a.watch.mu.Unlock()
		return len(a.watch.timers) == 1 && len(a.watch.queue) == 1
	})

	cancel()
	select {
	case <-runDone:
	case <-time.After(1 * time.Second):
		t.Fatal("watcher.run did not exit promptly on ctx cancel")
	}

	a.watch.mu.Lock()
	leftTimers, leftQueue, leftFlushing := len(a.watch.timers), len(a.watch.queue), a.watch.flushing
	a.watch.mu.Unlock()
	if leftTimers != 0 || leftQueue != 0 || leftFlushing {
		t.Fatalf("after watcher.run exit: timers=%d queue=%d flushing=%t, want all cleared", leftTimers, leftQueue, leftFlushing)
	}

	// Wait past both hold (40ms) and batch (80ms) using a timer channel (no time.Sleep).
	<-time.After(200 * time.Millisecond)
	if got := notified.Load(); got != 0 {
		t.Fatalf("watcher delivered %d notification(s) after shutdown", got)
	}
}

func TestWatcherReconfigureClearsStaleClientState(t *testing.T) {
	oldHold := holdUnit
	holdUnit = time.Hour // hold must never fire on its own; we inspect timer/state cleanup directly
	t.Cleanup(func() { holdUnit = oldHold })

	a := newApp(func(string, ...any) {})
	a.configure(Config{URL: "http://ha-one.example:8123", Watches: []string{"binary_sensor.door =on for=10"}}, "tok1")
	a.watch.change("binary_sensor.door",
		&State{EntityID: "binary_sensor.door", State: "off"},
		State{EntityID: "binary_sensor.door", State: "on"},
	)

	a.watch.mu.Lock()
	timersBefore, lastBefore := len(a.watch.timers), len(a.watch.last)
	a.watch.mu.Unlock()
	if timersBefore != 1 || lastBefore != 1 {
		t.Fatalf("before reconfigure: timers=%d last=%d, want 1/1", timersBefore, lastBefore)
	}

	// Reconfigure to a different HA server with the same watch rule.
	a.configure(Config{URL: "http://ha-two.example:8123", Watches: []string{"binary_sensor.door =on for=10"}}, "tok2")

	a.watch.mu.Lock()
	timersAfter, lastAfter := len(a.watch.timers), len(a.watch.last)
	a.watch.mu.Unlock()
	if timersAfter != 0 || lastAfter != 0 {
		t.Fatalf("after switching HA server: timers=%d last=%d, want 0/0", timersAfter, lastAfter)
	}
}

func TestWatcherRemovedRuleClearsCooldown(t *testing.T) {
	oldBatch := batchFor
	batchFor = time.Hour
	t.Cleanup(func() { batchFor = oldBatch })

	a := newApp(func(string, ...any) {})
	ruleLine := "binary_sensor.front_door =on"
	a.watch.setSettings([]string{ruleLine})
	a.watch.change("binary_sensor.front_door",
		&State{EntityID: "binary_sensor.front_door", State: "off"},
		State{EntityID: "binary_sensor.front_door", State: "on"},
	)
	a.watch.mu.Lock()
	firstQueued := len(a.watch.queue)
	a.watch.queue = nil
	a.watch.mu.Unlock()
	if firstQueued != 1 {
		t.Fatalf("first fire queued=%d, want 1", firstQueued)
	}

	// Remove the rule, then re-add the exact same rule.
	a.watch.setSettings(nil)
	a.watch.setSettings([]string{ruleLine})
	a.watch.change("binary_sensor.front_door",
		&State{EntityID: "binary_sensor.front_door", State: "off"},
		State{EntityID: "binary_sensor.front_door", State: "on"},
	)
	a.watch.mu.Lock()
	secondQueued := len(a.watch.queue)
	a.watch.mu.Unlock()
	if secondQueued != 1 {
		t.Fatalf("re-added rule was suppressed by stale cooldown of removed rule: queued=%d, want 1", secondQueued)
	}
}

func TestWatchWriteSaveFailureDoesNotMutateMemory(t *testing.T) {
	a := newApp(func(string, ...any) {})
	// No dataDir -> wt.save() fails.
	w, err := a.readWatch(json.RawMessage(`{"op":"add","entity_id":"binary_sensor.door","to":"on"}`))
	if err != nil {
		t.Fatalf("readWatch: %v", err)
	}
	if _, err := w.run(context.Background(), a); err == nil {
		t.Fatal("expected watchWrite.run to fail without dataDir")
	}
	if got := len(a.watch.rules()); got != 0 {
		t.Fatalf("watchWrite.run mutated in-memory rules despite save failure: len=%d", got)
	}
}

func TestIRMarksConcurrentWritesSafeAndRollbackOnFailure(t *testing.T) {
	dir := t.TempDir()
	var m irMarks
	m.load(dir, func(string, ...any) {})

	var wg sync.WaitGroup
	errs := make(chan error, 32)
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	for i := range 16 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if err := m.mark("button.ac_on", now.Add(time.Duration(i)*time.Second)); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent irMarks.mark failed: %v", err)
	}

	// Point file at a missing directory so persistence fails; in-memory mark must NOT change.
	badDir := filepath.Join(dir, "missing", "nested")
	var m2 irMarks
	m2.file = filepath.Join(badDir, irMarksFile)
	if err := m2.mark("button.tv_on", now); err == nil {
		t.Fatal("expected irMarks.mark to fail when parent dir does not exist")
	}
	if !m2.get("button.tv_on").IsZero() {
		t.Fatal("irMarks.mark mutated in-memory map despite disk save failure")
	}
	if _, err := os.Stat(m2.file); !os.IsNotExist(err) {
		t.Fatalf("unexpected file created: %v", err)
	}
}

func TestWatcherSubscribeTimeoutDoesNotHangForever(t *testing.T) {
	srv, _, _ := newSilentWSServer(t, true)
	a := newApp(func(string, ...any) {})
	a.configure(Config{URL: srv.URL, Watches: []string{"binary_sensor.door =on"}}, "tok-ok")
	h, _, _ := a.client()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	// Wake the watcher quickly after starting session: on unmodified main, c.send(ctx, "subscribe_events", ...)
	// ignores w.wake and has no per-call timeout, so session hangs until ctx expires.
	done := make(chan error, 1)
	go func() {
		done <- a.watch.session(ctx, h)
	}()

	// Clear rules and wake so session should abort promptly.
	<-time.After(100 * time.Millisecond)
	a.watch.setSettings(nil)

	select {
	case err := <-done:
		if errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("watcher.session hung on subscribe_events until outer deadline: %v", err)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("watcher.session hung on stalled subscribe_events even after rules cleared and poke")
	}
}

func TestWatcherSessionErrorLoggedWithoutToken(t *testing.T) {
	// Ensure wsConn error message does not echo the HA token when HA returns an error containing it.
	const secret = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.payloadsecretpayloadsecret.signaturesignaturesignature"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		ctx := r.Context()
		_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"auth_required"}`))
		_, _, _ = c.Read(ctx)
		_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"auth_ok"}`))
		_, raw, err := c.Read(ctx)
		if err != nil {
			return
		}
		var req struct {
			ID int `json:"id"`
		}
		_ = json.Unmarshal(raw, &req)
		resp, _ := json.Marshal(map[string]any{
			"id":      req.ID,
			"type":    "result",
			"success": false,
			"error": map[string]string{
				"code":    "unknown_error",
				"message": "upstream echoed Bearer " + secret,
			},
		})
		_ = c.Write(ctx, websocket.MessageText, resp)
	}))
	defer srv.Close()

	h := newHA(srv.URL, secret, false)
	defer h.closeWS()
	err := h.WS(context.Background(), "config/device_registry/list", nil, nil)
	if err == nil {
		t.Fatal("expected WS error")
	}
	if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "payloadsecret") {
		t.Fatalf("WS error leaked token: %v", err)
	}
}

func TestWatcherSessionHonorsWakeAbortAfterDialOrSubscribeSucceeds(t *testing.T) {
	t.Run("last_rule_removed_during_subscribe", func(t *testing.T) {
		for iter := range 40 {
			var a *app
			wsClosed := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/states":
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`[]`))
				case "/api/template":
					_, _ = w.Write([]byte(`[]`))
				case "/api/websocket":
					c, err := websocket.Accept(w, r, nil)
					if err != nil {
						return
					}
					defer func() {
						_ = c.CloseNow()
						close(wsClosed)
					}()
					ctx := r.Context()
					_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"auth_required"}`))
					if _, _, err := c.Read(ctx); err != nil {
						return
					}
					_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"auth_ok"}`))
					_, raw, err := c.Read(ctx)
					if err != nil {
						return
					}
					var req struct {
						ID int `json:"id"`
					}
					_ = json.Unmarshal(raw, &req)
					resp, _ := json.Marshal(map[string]any{"id": req.ID, "type": "result", "success": true})
					// Race successful subscribe result directly against removing the last rule:
					// if subscribe returns nil while startWakeGuard consumes the sole wake token,
					// session must still abort and close the connection instead of staying subscribed.
					if iter%2 == 0 {
						_ = c.Write(ctx, websocket.MessageText, resp)
						for range iter * 2 {
							runtime.Gosched()
						}
						a.watch.setSettings(nil)
					} else {
						a.watch.setSettings(nil)
						_ = c.Write(ctx, websocket.MessageText, resp)
					}
					// Hold open until client closes.
					for {
						if _, _, err := c.Read(ctx); err != nil {
							return
						}
					}
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))

			a = newApp(func(string, ...any) {})
			a.configure(Config{URL: srv.URL, Watches: []string{"binary_sensor.door =on"}}, "tok-ok")
			h, _, _ := a.client()

			ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
			err := a.watch.session(ctx, h)
			cancel()
			if err != nil {
				srv.Close()
				t.Fatalf("iter %d: session returned error instead of clean abort: %v", iter, err)
			}
			a.watch.mu.Lock()
			connected := a.watch.connected
			a.watch.mu.Unlock()
			if connected {
				srv.Close()
				t.Fatalf("iter %d: session left watcher marked connected with zero rules", iter)
			}
			select {
			case <-wsClosed:
			case <-time.After(1 * time.Second):
				srv.Close()
				t.Fatalf("iter %d: session did not close WebSocket connection on wake abort", iter)
			}
			srv.Close()
		}
	})

	t.Run("client_replaced_during_dial_or_home_fetch", func(t *testing.T) {
		for iter := range 15 {
			var a *app
			var subCalls atomic.Int32
			wsClosed := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/states":
					// Replace HA client right after dialWS succeeded.
					a.configure(Config{URL: "http://127.0.0.1:1", Watches: []string{"binary_sensor.door =on"}}, "tok-new")
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`[]`))
				case "/api/template":
					_, _ = w.Write([]byte(`[]`))
				case "/api/websocket":
					c, err := websocket.Accept(w, r, nil)
					if err != nil {
						return
					}
					defer func() {
						_ = c.CloseNow()
						close(wsClosed)
					}()
					ctx := r.Context()
					_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"auth_required"}`))
					if _, _, err := c.Read(ctx); err != nil {
						return
					}
					if iter%2 == 0 {
						// Race client replacement right against auth_ok delivery inside dialWS.
						a.configure(Config{URL: "http://127.0.0.1:1", Watches: []string{"binary_sensor.door =on"}}, "tok-new")
					}
					_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"auth_ok"}`))
					for {
						_, raw, err := c.Read(ctx)
						if err != nil {
							return
						}
						subCalls.Add(1)
						var req struct {
							ID int `json:"id"`
						}
						_ = json.Unmarshal(raw, &req)
						resp, _ := json.Marshal(map[string]any{"id": req.ID, "type": "result", "success": true})
						_ = c.Write(ctx, websocket.MessageText, resp)
					}
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))

			a = newApp(func(string, ...any) {})
			a.configure(Config{URL: srv.URL, Watches: []string{"binary_sensor.door =on"}}, "tok-old")
			h, _, _ := a.client()

			ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
			err := a.watch.session(ctx, h)
			cancel()
			if err != nil {
				srv.Close()
				t.Fatalf("iter %d: session returned error instead of clean abort after client replacement: %v", iter, err)
			}
			if got := subCalls.Load(); got != 0 {
				srv.Close()
				t.Fatalf("iter %d: stale session still sent %d subscribe_events after client replacement", iter, got)
			}
			select {
			case <-wsClosed:
			case <-time.After(1 * time.Second):
				srv.Close()
				t.Fatalf("iter %d: stale session did not close WebSocket connection", iter)
			}
			srv.Close()
		}
	})

	t.Run("run_switches_server_promptly_after_voluntary_abort", func(t *testing.T) {
		newSrvSubscribed := make(chan struct{}, 1)
		newSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/states", "/api/template":
				_, _ = w.Write([]byte(`[]`))
			case "/api/websocket":
				c, err := websocket.Accept(w, r, nil)
				if err != nil {
					return
				}
				defer c.CloseNow()
				ctx := r.Context()
				_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"auth_required"}`))
				if _, _, err := c.Read(ctx); err != nil {
					return
				}
				_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"auth_ok"}`))
				_, raw, err := c.Read(ctx)
				if err != nil {
					return
				}
				var req struct {
					ID int `json:"id"`
				}
				_ = json.Unmarshal(raw, &req)
				resp, _ := json.Marshal(map[string]any{"id": req.ID, "type": "result", "success": true})
				_ = c.Write(ctx, websocket.MessageText, resp)
				select {
				case newSrvSubscribed <- struct{}{}:
				default:
				}
				for {
					if _, _, err := c.Read(ctx); err != nil {
						return
					}
				}
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer newSrv.Close()

		var a *app
		var switched atomic.Bool
		oldSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/states":
				if switched.CompareAndSwap(false, true) {
					a.configure(Config{URL: newSrv.URL, Watches: []string{"binary_sensor.door =on"}}, "tok-new")
				}
				_, _ = w.Write([]byte(`[]`))
			case "/api/template":
				_, _ = w.Write([]byte(`[]`))
			case "/api/websocket":
				c, err := websocket.Accept(w, r, nil)
				if err != nil {
					return
				}
				defer c.CloseNow()
				ctx := r.Context()
				_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"auth_required"}`))
				if _, _, err := c.Read(ctx); err != nil {
					return
				}
				_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"auth_ok"}`))
				for {
					if _, _, err := c.Read(ctx); err != nil {
						return
					}
				}
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer oldSrv.Close()

		a = newApp(func(string, ...any) {})
		a.configure(Config{URL: oldSrv.URL, Watches: []string{"binary_sensor.door =on"}}, "tok-old")

		runCtx, runCancel := context.WithCancel(context.Background())
		runDone := make(chan struct{})
		go func() {
			defer close(runDone)
			a.watch.run(runCtx)
		}()

		select {
		case <-newSrvSubscribed:
		case <-time.After(2 * time.Second):
			runCancel()
			<-runDone
			t.Fatal("watcher.run did not reconnect promptly to new server after voluntary abort (stalled behind backoff)")
		}
		runCancel()
		<-runDone
	})
}
