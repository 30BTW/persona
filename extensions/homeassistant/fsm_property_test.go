package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/sdk/go/ext"
)

type fsmWSServer struct {
	srv *httptest.Server

	mu          sync.Mutex
	authOK      bool
	errEchoTok  bool
	conns       []*websocket.Conn
	stallCh     chan struct{}
	dialEntered chan struct{}

	authHits atomic.Int32
	cmdHits  atomic.Int32
}

func newFSMWSServer(t *testing.T, secret string) *fsmWSServer {
	t.Helper()
	s := &fsmWSServer{authOK: true}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/websocket" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		s.mu.Lock()
		stall := s.stallCh
		entered := s.dialEntered
		s.mu.Unlock()
		if entered != nil {
			select {
			case entered <- struct{}{}:
			default:
			}
		}
		if stall != nil {
			select {
			case <-stall:
			case <-r.Context().Done():
				return
			}
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()

		s.mu.Lock()
		s.conns = append(s.conns, c)
		s.mu.Unlock()

		ctx := r.Context()
		if err := c.Write(ctx, websocket.MessageText, []byte(`{"type":"auth_required"}`)); err != nil {
			return
		}
		if _, _, err := c.Read(ctx); err != nil {
			return
		}
		s.authHits.Add(1)
		s.mu.Lock()
		ok := s.authOK
		s.mu.Unlock()
		if !ok {
			_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"auth_invalid","message":"bad token"}`))
			return
		}
		if err := c.Write(ctx, websocket.MessageText, []byte(`{"type":"auth_ok"}`)); err != nil {
			return
		}
		for {
			_, raw, err := c.Read(ctx)
			if err != nil {
				return
			}
			var req struct {
				ID   int    `json:"id"`
				Type string `json:"type"`
			}
			if json.Unmarshal(raw, &req) != nil {
				continue
			}
			s.cmdHits.Add(1)
			s.mu.Lock()
			echo := s.errEchoTok
			s.mu.Unlock()
			var resp []byte
			if echo {
				resp, _ = json.Marshal(struct {
					ID      int    `json:"id"`
					Type    string `json:"type"`
					Success bool   `json:"success"`
					Error   struct {
						Code    string `json:"code"`
						Message string `json:"message"`
					} `json:"error"`
				}{
					ID: req.ID, Type: "result", Success: false,
					Error: struct {
						Code    string `json:"code"`
						Message string `json:"message"`
					}{Code: "fail", Message: "echoed Bearer " + secret},
				})
			} else {
				resp, _ = json.Marshal(struct {
					ID      int             `json:"id"`
					Type    string          `json:"type"`
					Success bool            `json:"success"`
					Result  json.RawMessage `json:"result"`
				}{ID: req.ID, Type: "result", Success: true, Result: json.RawMessage(`[]`)})
			}
			if err := c.Write(ctx, websocket.MessageText, resp); err != nil {
				return
			}
		}
	}))
	t.Cleanup(func() {
		s.dropAll()
		s.srv.Close()
	})
	return s
}

func (s *fsmWSServer) dropAll() {
	s.mu.Lock()
	conns := s.conns
	s.conns = nil
	if s.stallCh != nil {
		close(s.stallCh)
		s.stallCh = nil
	}
	s.mu.Unlock()
	for _, c := range conns {
		_ = c.CloseNow()
	}
}

// TestWSLifecycleFSMProperty exercises the WebSocket singleflight dial, drop/reconnect,
// authPause/retry, mid-dial closeWS, and token-redaction invariants across deterministic
// seeds with zero time.Sleep and strict anti-vacuity coverage gates.
func TestWSLifecycleFSMProperty(t *testing.T) {
	const secret = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.fsmpropertytokensecret12345.sig1234567890abcd"
	srv := newFSMWSServer(t, secret)

	type coverage struct {
		cmdOK              int
		cmdErrRedacted     int
		singleflightBurst  int
		reconnectAfterDrop int
		authRefused        int
		authPauseHit       int
		retryRecovered     int
		closedIdle         int
		closedMidDial      int
		rejectedAfterClose int
	}
	var cov coverage

	for seed := uint64(1); seed <= 8; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed^0x517cc1b727220a95))
		a := newApp(func(string, ...any) {})
		a.configure(Config{URL: srv.srv.URL}, secret)
		h, _, _ := a.client()
		clientClosed := false
		dropped := false

		for step := range 55 {
			op := rng.IntN(9)
			switch op {
			case 0, 1: // single command
				var devs []RegDevice
				err := h.WS(context.Background(), "config/device_registry/list", nil, &devs)
				if err != nil && (strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "fsmpropertytoken")) {
					t.Fatalf("seed=%d step=%d WS error leaked token: %v", seed, step, err)
				}
				if clientClosed {
					if err == nil {
						t.Fatalf("seed=%d step=%d closed ha client succeeded WS call", seed, step)
					}
					h.wsMu.Lock()
					leaked := h.wsc
					h.wsMu.Unlock()
					if leaked != nil {
						t.Fatalf("seed=%d step=%d closed ha client stored leaked wsConn", seed, step)
					}
					cov.rejectedAfterClose++
					continue
				}
				if err == nil {
					cov.cmdOK++
					if dropped {
						cov.reconnectAfterDrop++
						dropped = false
					}
				} else if err == errWSAuth {
					cov.authRefused++
					if st := a.status(); st["state"] != "not_signed_in" {
						t.Fatalf("seed=%d step=%d status after errWSAuth = %v, want not_signed_in", seed, step, st)
					}
				} else if strings.Contains(err.Error(), redactedSecret) {
					cov.cmdErrRedacted++
				}

			case 2: // concurrent burst (singleflight dial & shared connection safety)
				if clientClosed {
					continue
				}
				srv.mu.Lock()
				srv.authOK = true
				srv.errEchoTok = false
				srv.mu.Unlock()
				h.tryAgain()
				var wg sync.WaitGroup
				errs := make(chan error, 3)
				for range 3 {
					wg.Add(1)
					go func() {
						defer wg.Done()
						var devs []RegDevice
						errs <- h.WS(context.Background(), "config/device_registry/list", nil, &devs)
					}()
				}
				wg.Wait()
				close(errs)
				for err := range errs {
					if err != nil {
						t.Fatalf("seed=%d step=%d concurrent WS burst err: %v", seed, step, err)
					}
				}
				cov.singleflightBurst++

			case 3: // server-side drop while connected
				if clientClosed {
					continue
				}
				h.wsMu.Lock()
				w := h.wsc
				h.wsMu.Unlock()
				srv.dropAll()
				if w != nil {
					select {
					case <-w.done:
					case <-time.After(1 * time.Second):
						t.Fatalf("seed=%d step=%d readLoop did not exit after server drop", seed, step)
					}
					dropped = true
				}

			case 4: // auth invalid + authPause enforcement + tryAgain recovery
				if clientClosed {
					continue
				}
				h.wsMu.Lock()
				w := h.wsc
				h.wsMu.Unlock()
				srv.dropAll()
				if w != nil {
					<-w.done
				}
				srv.mu.Lock()
				srv.authOK = false
				srv.mu.Unlock()
				h.tryAgain()
				beforeHits := srv.authHits.Load()
				if err := h.WS(context.Background(), "config/device_registry/list", nil, nil); err != errWSAuth {
					t.Fatalf("seed=%d step=%d expected errWSAuth, got %v", seed, step, err)
				}
				cov.authRefused++
				afterFirst := srv.authHits.Load()
				if afterFirst != beforeHits+1 {
					t.Fatalf("seed=%d step=%d expected +1 auth hit, got %d -> %d", seed, step, beforeHits, afterFirst)
				}
				// Second attempt during authPause MUST NOT touch the network.
				if err := h.WS(context.Background(), "config/device_registry/list", nil, nil); err != errWSAuth {
					t.Fatalf("seed=%d step=%d expected paused errWSAuth, got %v", seed, step, err)
				}
				if srv.authHits.Load() != afterFirst {
					t.Fatalf("seed=%d step=%d authPause failed to block second dial", seed, step)
				}
				cov.authPauseHit++
				// Recovery via tryAgain once token is valid again.
				srv.mu.Lock()
				srv.authOK = true
				srv.errEchoTok = false
				srv.mu.Unlock()
				h.tryAgain()
				var devs []RegDevice
				if err := h.WS(context.Background(), "config/device_registry/list", nil, &devs); err != nil {
					t.Fatalf("seed=%d step=%d retry after authPause failed: %v", seed, step, err)
				}
				cov.retryRecovered++

			case 5: // toggle error echoing token
				srv.mu.Lock()
				srv.errEchoTok = !srv.errEchoTok
				srv.mu.Unlock()

			case 6: // closeWS while idle, verify immediate rejection, then rotate client
				h.closeWS()
				clientClosed = true
				cov.closedIdle++
				h.wsMu.Lock()
				if h.wsc != nil {
					h.wsMu.Unlock()
					t.Fatalf("seed=%d step=%d closeWS left non-nil wsc", seed, step)
				}
				h.wsMu.Unlock()

			case 7: // closeWS mid-dial must abort immediately without leaking wsConn
				if clientClosed {
					a.configure(Config{URL: srv.srv.URL}, secret)
					h, _, _ = a.client()
					clientClosed = false
				}
				h.closeWS()
				a.configure(Config{URL: srv.srv.URL}, secret)
				h, _, _ = a.client()

				stall := make(chan struct{})
				entered := make(chan struct{}, 1)
				srv.mu.Lock()
				srv.authOK = true
				srv.stallCh = stall
				srv.dialEntered = entered
				srv.mu.Unlock()

				wsRes := make(chan error, 1)
				go func() {
					wsRes <- h.WS(context.Background(), "config/device_registry/list", nil, nil)
				}()
				select {
				case <-entered:
				case <-time.After(1 * time.Second):
					t.Fatalf("seed=%d step=%d mid-dial never reached server", seed, step)
				}

				closeDone := make(chan struct{})
				go func() {
					h.closeWS()
					close(closeDone)
				}()
				select {
				case <-closeDone:
				case <-time.After(1 * time.Second):
					t.Fatalf("seed=%d step=%d closeWS blocked on stalled dial", seed, step)
				}
				srv.mu.Lock()
				if srv.stallCh == stall {
					close(stall)
					srv.stallCh = nil
				}
				srv.dialEntered = nil
				srv.mu.Unlock()

				select {
				case err := <-wsRes:
					if err == nil {
						t.Fatalf("seed=%d step=%d WS succeeded after mid-dial closeWS", seed, step)
					}
				case <-time.After(1 * time.Second):
					t.Fatalf("seed=%d step=%d mid-dial WS did not return after closeWS", seed, step)
				}
				h.wsMu.Lock()
				leaked := h.wsc
				h.wsMu.Unlock()
				if leaked != nil {
					t.Fatalf("seed=%d step=%d mid-dial closeWS leaked wsConn", seed, step)
				}
				clientClosed = true
				cov.closedMidDial++

			case 8: // rotate to fresh ha client if currently closed
				if clientClosed {
					a.configure(Config{URL: srv.srv.URL}, secret)
					h, _, _ = a.client()
					clientClosed = false
					dropped = false
				}
			}
		}
		h.closeWS()
	}

	// Anti-vacuity gates: every WebSocket lifecycle state & transition must be exercised.
	if cov.cmdOK == 0 || cov.cmdErrRedacted == 0 || cov.singleflightBurst == 0 ||
		cov.reconnectAfterDrop == 0 || cov.authRefused == 0 || cov.authPauseHit == 0 ||
		cov.retryRecovered == 0 || cov.closedIdle == 0 || cov.closedMidDial == 0 ||
		cov.rejectedAfterClose == 0 {
		t.Fatalf("WS FSM anti-vacuity gate failed: %+v", cov)
	}
}

// TestWatcherLifecycleFSMProperty exercises the watcher's rule, hold-timer, cooldown,
// batch-flush, server-reconfigure, and persistence-rollback state machine under deterministic
// seeds in synctest virtual time (zero real sleeps, zero time.Sleep) with anti-vacuity gates.
func TestWatcherLifecycleFSMProperty(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		type coverage struct {
			holdStarted       int
			holdFired         int
			holdClearedByDrop int
			holdCanceled      int
			reAddedAfterDel   int
			reconfigWiped     int
			saveSucceeded     int
			saveRollback      int
			shutdownDrained   int
		}
		var cov coverage

		ruleSpecs := []string{
			"binary_sensor.door_a =on for=30s",
			"binary_sensor.door_b =on",
			"sensor.hum >70 for=20s",
		}
		entities := []string{"binary_sensor.door_a", "binary_sensor.door_b", "sensor.hum"}

		checkInvariants := func(seed uint64, step int, w *watcher) {
			t.Helper()
			w.mu.Lock()
			defer w.mu.Unlock()
			for key := range w.timers {
				rid, _, _ := strings.Cut(key, "|")
				if !w.has(rid) {
					t.Fatalf("seed=%d step=%d orphan timer %q for removed rule", seed, step, key)
				}
			}
			for key := range w.sent {
				rid, _, _ := strings.Cut(key, "|")
				if !w.has(rid) {
					t.Fatalf("seed=%d step=%d stale cooldown %q for removed rule", seed, step, key)
				}
			}
			for _, f := range w.queue {
				if !w.has(f.Rule.ID) {
					t.Fatalf("seed=%d step=%d orphan queued firing for removed rule %q", seed, step, f.Rule.ID)
				}
			}
			if len(w.queue) == 0 && (w.flushing || w.flushTimer != nil) {
				t.Fatalf("seed=%d step=%d empty queue still has flushing=%t flushTimer=%v", seed, step, w.flushing, w.flushTimer != nil)
			}
		}

		for seed := uint64(1); seed <= 12; seed++ {
			rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
			dir := t.TempDir()
			a := newApp(func(string, ...any) {})
			a.hub = &hubAPI{} // no scopes: delivery records locally without network I/O
			a.configure(Config{URL: fmt.Sprintf("http://ha-%d.example:8123", seed), Watches: ruleSpecs[:2]}, "tok")
			a.watch.load(dir)
			w := a.watch

			// Track entity states so we generate realistic transitions.
			curState := map[string]State{
				"binary_sensor.door_a": {EntityID: "binary_sensor.door_a", State: "off"},
				"binary_sensor.door_b": {EntityID: "binary_sensor.door_b", State: "off"},
				"sensor.hum":           {EntityID: "sensor.hum", State: "50"},
			}
			hadFiredRuleB := false
			removedRuleB := false

			for step := range 100 {
				action := rng.IntN(10)
				switch action {
				case 0, 1, 2: // trigger state_changed event
					ent := entities[rng.IntN(len(entities))]
					prev := curState[ent]
					next := prev
					switch ent {
					case "sensor.hum":
						if prev.State == "50" {
							next.State = "85"
						} else {
							next.State = "50"
						}
					default:
						if prev.State == "off" {
							next.State = "on"
						} else {
							next.State = "off"
						}
					}
					w.mu.Lock()
					timersBefore := len(w.timers)
					queueBefore := len(w.queue)
					w.mu.Unlock()

					prevCopy := prev
					w.change(ent, &prevCopy, next)
					curState[ent] = next

					w.mu.Lock()
					if len(w.timers) > timersBefore {
						cov.holdStarted++
					} else if len(w.timers) < timersBefore {
						cov.holdCanceled++
					}
					if ent == "binary_sensor.door_b" && len(w.queue) > queueBefore {
						if removedRuleB {
							cov.reAddedAfterDel++
							removedRuleB = false
						}
						hadFiredRuleB = true
					}
					w.mu.Unlock()

				case 3: // advance virtual clock across hold / batch intervals (zero time.Sleep)
					w.mu.Lock()
					timersBefore := len(w.timers)
					logBefore := len(w.log)
					queueBefore := len(w.queue)
					w.mu.Unlock()
					dur := []time.Duration{5 * time.Second, 25 * time.Second, 35 * time.Second}[rng.IntN(3)]
					<-time.After(dur)
					synctest.Wait()
					w.mu.Lock()
					if timersBefore > 0 && (len(w.queue) > queueBefore || len(w.log) > logBefore) {
						cov.holdFired++
					}
					w.mu.Unlock()

				case 4: // toggle settings rules (exercises drop() clearing timers, sent, queue)
					w.mu.Lock()
					timersBefore := len(w.timers)
					w.mu.Unlock()
					if rng.IntN(2) == 0 {
						w.setSettings(nil)
						if hadFiredRuleB {
							removedRuleB = true
						}
						w.mu.Lock()
						if timersBefore > 0 && len(w.timers) == 0 {
							cov.holdClearedByDrop++
						}
						w.mu.Unlock()
					} else {
						w.setSettings(ruleSpecs)
					}

				case 5: // assistant watchWrite.run add/remove with writable disk
					w.mu.Lock()
					w.file = filepath.Join(dir, "watches.json")
					w.mu.Unlock()
					addRaw := json.RawMessage(`{"op":"add","entity_id":"binary_sensor.window","to":"on","for_seconds":10}`)
					if rw, err := a.readWatch(addRaw); err == nil {
						if _, err := rw.run(context.Background(), a); err == nil {
							cov.saveSucceeded++
						}
					} else {
						// Already added: remove it.
						for _, r := range w.rules() {
							if r.Source == "assistant" {
								rmRaw := json.RawMessage(fmt.Sprintf(`{"op":"remove","id":%q}`, r.ID))
								if rw, err := a.readWatch(rmRaw); err == nil {
									if _, err := rw.run(context.Background(), a); err == nil {
										cov.saveSucceeded++
									}
								}
								break
							}
						}
					}

				case 6: // assistant watchWrite.run with unwritable path -> rollback invariant
					w.mu.Lock()
					origFile := w.file
					mineBefore := len(w.mine)
					w.file = filepath.Join(dir, "no-such-dir", "watches.json")
					w.mu.Unlock()
					addRaw := json.RawMessage(`{"op":"add","entity_id":"binary_sensor.garage","to":"on"}`)
					if rw, err := a.readWatch(addRaw); err == nil {
						if _, err := rw.run(context.Background(), a); err == nil {
							t.Fatalf("seed=%d step=%d expected save failure on missing dir", seed, step)
						}
						w.mu.Lock()
						if len(w.mine) != mineBefore {
							w.mu.Unlock()
							t.Fatalf("seed=%d step=%d failed save mutated w.mine: %d -> %d", seed, step, mineBefore, len(w.mine))
						}
						w.mu.Unlock()
						cov.saveRollback++
					}
					w.mu.Lock()
					w.file = origFile
					w.mu.Unlock()

				case 7: // reconfigure to a different HA server -> must wipe timers, last, sent, queue
					w.mu.Lock()
					hadState := len(w.timers) > 0 || len(w.last) > 0 || len(w.sent) > 0 || len(w.queue) > 0
					w.mu.Unlock()
					newURL := fmt.Sprintf("http://ha-%d-%d.example:8123", seed, step)
					a.configure(Config{URL: newURL, Watches: ruleSpecs}, "tok2")
					w.mu.Lock()
					if len(w.timers) != 0 || len(w.last) != 0 || len(w.sent) != 0 || len(w.queue) != 0 || w.flushing {
						w.mu.Unlock()
						t.Fatalf("seed=%d step=%d server switch left stale watcher state", seed, step)
					}
					w.mu.Unlock()
					if hadState {
						cov.reconfigWiped++
					}
					for k, s := range curState {
						if k == "sensor.hum" {
							s.State = "50"
						} else {
							s.State = "off"
						}
						curState[k] = s
					}

				case 8, 9: // start watcher.run with unconfigured client, arm timers, cancel and verify complete drain
					a.configure(Config{URL: "", Watches: ruleSpecs}, "")
					rctx, rcancel := context.WithCancel(context.Background())
					done := make(chan struct{})
					go func() {
						w.run(rctx)
						close(done)
					}()
					synctest.Wait()
					w.change("binary_sensor.door_a", &State{EntityID: "binary_sensor.door_a", State: "off"}, State{EntityID: "binary_sensor.door_a", State: "on"})
					w.change("binary_sensor.door_b", &State{EntityID: "binary_sensor.door_b", State: "off"}, State{EntityID: "binary_sensor.door_b", State: "on"})
					rcancel()
					<-done
					w.mu.Lock()
					if len(w.timers) != 0 || len(w.queue) != 0 || w.flushing || w.scenePend || w.connected {
						w.mu.Unlock()
						t.Fatalf("seed=%d step=%d shutdown did not drain watcher state", seed, step)
					}
					w.stopped = false // reopen for next seed steps
					w.mu.Unlock()
					cov.shutdownDrained++
					a.configure(Config{URL: fmt.Sprintf("http://ha-%d-r%d.example:8123", seed, step), Watches: ruleSpecs}, "tok")
				}
				checkInvariants(seed, step, w)
			}
			// Final clean stop so synctest finishes with zero dangling timers.
			w.mu.Lock()
			w.stopTimersLocked()
			w.queue = nil
			w.mu.Unlock()
			synctest.Wait()
		}

		// Anti-vacuity gates: every watcher state machine transition must be genuinely exercised.
		if cov.holdStarted < 10 || cov.holdFired < 5 || cov.holdClearedByDrop < 3 ||
			cov.holdCanceled < 5 || cov.reAddedAfterDel < 2 || cov.reconfigWiped < 5 ||
			cov.saveSucceeded < 10 || cov.saveRollback < 5 || cov.shutdownDrained < 10 {
			t.Fatalf("Watcher FSM anti-vacuity gate failed: %+v", cov)
		}
	})
}

// TestActionIdempotencyAndPinFSMProperty exercises actions.describe pinning, JSON key
// canonicalization, request_id deduplication across stateful watch add/remove, conflict
// rejection on reused request_id, and bounded LRU/pin-cache eviction across deterministic seeds.
func TestActionIdempotencyAndPinFSMProperty(t *testing.T) {
	type coverage struct {
		watchAddOK       int
		watchAddRetry    int
		watchRemoveOK    int
		watchRemoveRetry int
		reqConflict      int
		pinMatchOK       int
		pinMismatch      int
		lruEvictions     int
	}
	var cov coverage

	for seed := uint64(1); seed <= 10; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed^0xa5a5a5a512345678))
		f := newFakeHA(t)
		a := newTestApp(t, f, Config{})
		a.mu.Lock()
		a.dataDir = t.TempDir()
		a.mu.Unlock()
		a.watch.load(a.dataDir)

		h, _, _ := a.client()
		if _, err := a.home(context.Background(), 0); err != nil {
			t.Fatal(err)
		}
		h.mu.Lock()
		h.reg = &Registry{
			Entities: map[string]RegEntity{
				"light.living": {EntityID: "light.living"},
				"light.extra":  {EntityID: "light.extra"},
			},
			Devices:  map[string]RegDevice{},
			ByDevice: map[string][]string{},
		}
		h.regAt = time.Now()
		h.mu.Unlock()

		type recordedReq struct {
			id   string
			name string
			args json.RawMessage
			text string
		}
		var history []recordedReq
		reqSeq := 0

		for step := range 80 {
			switch rng.IntN(6) {
			case 0: // stateful watch add + immediate idempotent retry
				reqSeq++
				rid := fmt.Sprintf("s%d-add-%d", seed, reqSeq)
				ent := fmt.Sprintf("binary_sensor.s%d_%d", seed, reqSeq)
				args := json.RawMessage(fmt.Sprintf(`{"op":"add","entity_id":%q,"to":"on"}`, ent))
				res1, err := a.doRequest(context.Background(), rid, watchAction, args)
				if err != nil {
					t.Fatalf("seed=%d step=%d watch add err: %v", seed, step, err)
				}
				txt1 := res1.(map[string]any)["text"].(string)
				cov.watchAddOK++

				// Retry with reformatted JSON (different whitespace/key order) and same request_id!
				reformatted := json.RawMessage(fmt.Sprintf(`{ "to": "on", "entity_id": %q, "op": "add" }`, ent))
				res2, err := a.doRequest(context.Background(), rid, watchAction, reformatted)
				if err != nil {
					t.Fatalf("seed=%d step=%d watch add idempotent retry failed: %v", seed, step, err)
				}
				if txt2 := res2.(map[string]any)["text"].(string); txt2 != txt1 {
					t.Fatalf("seed=%d step=%d retry text mismatch: %q vs %q", seed, step, txt1, txt2)
				}
				cov.watchAddRetry++
				history = append(history, recordedReq{id: rid, name: watchAction, args: args, text: txt1})

			case 1: // stateful watch remove + immediate idempotent retry
				rules := a.watch.rules()
				if len(rules) == 0 {
					continue
				}
				target := rules[rng.IntN(len(rules))]
				reqSeq++
				rid := fmt.Sprintf("s%d-rm-%d", seed, reqSeq)
				args := json.RawMessage(fmt.Sprintf(`{"op":"remove","id":%q}`, target.ID))
				res1, err := a.doRequest(context.Background(), rid, watchAction, args)
				if err != nil {
					t.Fatalf("seed=%d step=%d watch remove err: %v", seed, step, err)
				}
				txt1 := res1.(map[string]any)["text"].(string)
				cov.watchRemoveOK++

				res2, err := a.doRequest(context.Background(), rid, watchAction, args)
				if err != nil {
					t.Fatalf("seed=%d step=%d watch remove idempotent retry failed: %v", seed, step, err)
				}
				if res2.(map[string]any)["text"].(string) != txt1 {
					t.Fatalf("seed=%d step=%d remove retry text mismatch", seed, step)
				}
				cov.watchRemoveRetry++
				history = append(history, recordedReq{id: rid, name: watchAction, args: args, text: txt1})

			case 2: // reuse an earlier request_id with a different action -> MUST conflict
				if len(history) == 0 {
					continue
				}
				old := history[rng.IntN(len(history))]
				a.doneMu.Lock()
				_, stillCached := a.done[old.id]
				a.doneMu.Unlock()
				if !stillCached {
					continue
				}
				otherArgs := json.RawMessage(`{"entity_id":"light.living","service":"turn_off"}`)
				_, err := a.doRequest(context.Background(), old.id, callAction, otherArgs)
				var extErr *ext.Error
				if !errors.As(err, &extErr) || extErr.Code != "conflict" {
					t.Fatalf("seed=%d step=%d conflicting request_id err=%v, want conflict", seed, step, err)
				}
				cov.reqConflict++

			case 3: // area pin match vs mismatch with reformatted JSON keys
				descRaw := json.RawMessage(`{"contribution":"homeassistant","name":"homeassistant_call","args":{"area":"客厅","domain":"light","service":"turn_off"}}`)
				if _, err := a.connector(context.Background(), "actions.describe", descRaw); err != nil {
					t.Fatalf("seed=%d step=%d describe err: %v", seed, step, err)
				}
				mutate := rng.IntN(2) == 0
				if mutate {
					h.mu.Lock()
					hasExtra := false
					for _, st := range h.states {
						if st.EntityID == "light.extra" {
							hasExtra = true
						}
					}
					if !hasExtra {
						h.states = append(h.states, State{EntityID: "light.extra", State: "on"})
						for i := range h.areas {
							if h.areas[i].ID == "living" {
								h.areas[i].Entities = append(h.areas[i].Entities, "light.extra")
							}
						}
					} else {
						var kept []State
						for _, st := range h.states {
							if st.EntityID != "light.extra" {
								kept = append(kept, st)
							}
						}
						h.states = kept
						for i := range h.areas {
							if h.areas[i].ID == "living" {
								var ents []string
								for _, e := range h.areas[i].Entities {
									if e != "light.extra" {
										ents = append(ents, e)
									}
								}
								h.areas[i].Entities = ents
							}
						}
					}
					h.mu.Unlock()
				}
				reqSeq++
				doRaw := json.RawMessage(fmt.Sprintf(`{"contribution":"homeassistant","name":"homeassistant_call","request_id":"s%d-pin-%d","args":{ "service": "turn_off", "domain": "light", "area": "客厅" }}`, seed, reqSeq))
				_, err := a.connector(context.Background(), "actions.do", doRaw)
				if mutate {
					var extErr *ext.Error
					if !errors.As(err, &extErr) || extErr.Code != "conflict" {
						t.Fatalf("seed=%d step=%d mutated area with reformatted JSON err=%v, want conflict", seed, step, err)
					}
					cov.pinMismatch++
				} else {
					if err != nil {
						t.Fatalf("seed=%d step=%d unmutated pinned area err=%v", seed, step, err)
					}
					cov.pinMatchOK++
				}

			case 4, 5: // additional area/pin and watch traffic
				if len(history) > 0 {
					old := history[rng.IntN(len(history))]
					a.doneMu.Lock()
					_, stillCached := a.done[old.id]
					a.doneMu.Unlock()
					if stillCached {
						res, err := a.doRequest(context.Background(), old.id, old.name, old.args)
						if err != nil || res.(map[string]any)["text"].(string) != old.text {
							t.Fatalf("seed=%d step=%d delayed replay mismatch: %v %v", seed, step, res, err)
						}
					}
				}
			}

			// Deterministically drive LRU saturation once on seed 1 to verify bounded memory & eviction.
			if seed == 1 && step == 79 {
				for i := range actionDoneMost + 20 {
					id := fmt.Sprintf("lru-%d", i)
					_, err := a.do(context.Background(), id, actionWriteFunc(func(context.Context, *app) (string, error) {
						return id, nil
					}))
					if err != nil {
						t.Fatalf("lru fill %d: %v", i, err)
					}
				}
				cov.lruEvictions++
			}

			// Invariants after every step.
			a.doneMu.Lock()
			doneLen, orderLen := len(a.done), len(a.doneOrder)
			a.doneMu.Unlock()
			if doneLen > actionDoneMost || doneLen != orderLen {
				t.Fatalf("seed=%d step=%d done cache invariant violated: done=%d order=%d max=%d",
					seed, step, doneLen, orderLen, actionDoneMost)
			}
			pinMu.Lock()
			pLen := len(pins)
			pinMu.Unlock()
			if pLen > pinsMost {
				t.Fatalf("seed=%d step=%d pins map exceeded pinsMost: %d > %d", seed, step, pLen, pinsMost)
			}
		}
		// Keep watch rules count cleanly reset before next seed.
		a.watch.mu.Lock()
		a.watch.stopTimersLocked()
		a.watch.mu.Unlock()
	}

	if cov.watchAddOK < 20 || cov.watchAddRetry < 20 || cov.watchRemoveOK < 10 ||
		cov.watchRemoveRetry < 10 || cov.reqConflict < 15 || cov.pinMatchOK < 10 ||
		cov.pinMismatch < 10 || cov.lruEvictions == 0 {
		t.Fatalf("Action Idempotency & Pin FSM anti-vacuity gate failed: %+v", cov)
	}
}
