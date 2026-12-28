package cindy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

type cindyStartRefreshFixture struct {
	mu            sync.Mutex
	listed        []cindyDBRow
	runtimeRows   []map[string]any
	listEntered   chan struct{}
	releaseList   chan struct{}
	blockFirstLst bool
	enqueued      []string
	archived      []string
}

func (f *cindyStartRefreshFixture) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/providers":
			io.WriteString(w, `{"providers":[]}`)
		case "/api/project-aliases/list":
			io.WriteString(w, `[]`)
		case "/api/interactions/pending":
			io.WriteString(w, `[]`)
		case "/api/sessions/list":
			f.mu.Lock()
			block := f.blockFirstLst
			if block {
				f.blockFirstLst = false
			}
			snapshot := append([]cindyDBRow(nil), f.listed...)
			f.mu.Unlock()
			if block {
				close(f.listEntered)
				<-f.releaseList
			}
			_ = json.NewEncoder(w).Encode(snapshot)
		case "/api/runtime/sessions":
			f.mu.Lock()
			rows := append([]map[string]any(nil), f.runtimeRows...)
			f.mu.Unlock()
			if rows == nil {
				rows = []map[string]any{}
			}
			_ = json.NewEncoder(w).Encode(rows)
		case "/api/sessions/create":
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			id := "cindy-new-1"
			if reqID, _ := req["id"].(string); reqID != "" {
				id = reqID
			}
			cwd, _ := req["workingDir"].(string)
			row := cindyDBRow{
				ID:         id,
				Title:      "Fresh task",
				WorkingDir: cwd,
				AgentKind:  "claude-code",
				Status:     "active",
			}
			_ = json.NewEncoder(w).Encode(row)
		case "/api/input/steer":
			io.WriteString(w, `{"ok":false}`)
		case "/api/input/enqueue":
			var req struct {
				SessionID string `json:"sessionId"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			f.mu.Lock()
			f.enqueued = append(f.enqueued, req.SessionID)
			f.mu.Unlock()
			io.WriteString(w, `{"ok":true}`)
		case "/api/input/stop":
			io.WriteString(w, `{"ok":true}`)
		case "/api/sessions/update":
			var req struct {
				SessionID string         `json:"sessionId"`
				Patch     map[string]any `json:"patch"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			f.mu.Lock()
			if req.Patch["status"] == "archived" {
				f.archived = append(f.archived, req.SessionID)
			}
			f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(cindyDBRow{ID: req.SessionID, Status: "archived"})
		default:
			http.NotFound(w, r)
		}
	})
}

func newTestBridgeWithPeer(srv *httptest.Server) (*cindyBridge, func() [][]map[string]any, func()) {
	bridgeConn, hostConn := net.Pipe()
	var mu sync.Mutex
	var pushed [][]map[string]any
	hostPeer := rpc.New("h", hostConn)
	hostPeer.OnEvent = func(method string, params json.RawMessage) {
		if method != "runtime.sessions" {
			return
		}
		var body struct {
			Sessions []map[string]any `json:"sessions"`
		}
		if json.Unmarshal(params, &body) == nil {
			mu.Lock()
			pushed = append(pushed, body.Sessions)
			mu.Unlock()
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_ = hostPeer.Serve(ctx, hostConn)
	}()

	b := newCindyBridge(&cindyEndpoint{BaseURL: srv.URL, Token: "tok"}, bridgeConn, nil)
	b.http = srv.Client()
	b.peer = rpc.New("c", bridgeConn)
	go func() {
		defer wg.Done()
		_ = b.peer.Serve(ctx, bridgeConn)
	}()

	getPushed := func() [][]map[string]any {
		mu.Lock()
		defer mu.Unlock()
		return append([][]map[string]any(nil), pushed...)
	}
	cleanup := func() {
		cancel()
		_ = bridgeConn.Close()
		_ = hostConn.Close()
		wg.Wait()
	}
	return b, getPushed, cleanup
}

func TestCindyStartedSessionSurvivesStaleRefreshAndBlocksIdle(t *testing.T) {
	fx := &cindyStartRefreshFixture{
		listEntered:   make(chan struct{}),
		releaseList:   make(chan struct{}),
		blockFirstLst: true,
	}
	srv := httptest.NewServer(fx.handler())
	defer srv.Close()

	b, _, cleanup := newTestBridgeWithPeer(srv)
	defer cleanup()

	// Start a refresh that snapshots /api/sessions/list BEFORE the new session exists.
	refreshDone := make(chan error, 1)
	go func() {
		refreshDone <- b.refresh(t.Context())
	}()
	<-fx.listEntered

	// Concurrently launch a new session with a prompt.
	startParams, _ := json.Marshal(map[string]any{
		"cwd":    "/repo/app",
		"prompt": "run tests",
	})
	res, err := b.request(t.Context(), "session.start", startParams)
	if err != nil {
		t.Fatalf("session.start failed: %v", err)
	}
	sessMap := res.(map[string]any)["session"].(map[string]any)
	sid := sessMap["session_id"].(string)
	if sid == "" {
		t.Fatal("session.start returned empty session_id")
	}

	// Let the stale refresh finish overwriting state.
	close(fx.releaseList)
	if err := <-refreshDone; err != nil {
		t.Fatalf("stale refresh error: %v", err)
	}

	// 1. Follow-up session.send MUST still route to the started session (never fail with session_gone).
	sendParams, _ := json.Marshal(map[string]any{
		"session_id": sid,
		"text":       "follow-up message",
	})
	if _, err := b.request(t.Context(), "session.send", sendParams); err != nil {
		t.Fatalf("session.send after stale refresh failed: %v", err)
	}

	// 2. runtime.check_idle MUST report idle=false while the newly started session with a prompt is not yet in /api/runtime/sessions.
	idleRes, err := b.request(t.Context(), "runtime.check_idle", []byte(`{}`))
	if err != nil {
		t.Fatalf("runtime.check_idle failed: %v", err)
	}
	if idle := idleRes.(map[string]bool)["idle"]; idle {
		t.Fatal("runtime.check_idle reported idle=true while newly started prompt session was unlisted")
	}

	// 3. Once Cindy lists the session, it retires from pending-started tracking so a later archive removes it cleanly.
	fx.mu.Lock()
	fx.listed = []cindyDBRow{{ID: "cindy-new-1", Title: "Fresh task", WorkingDir: "/repo/app", AgentKind: "claude-code", Status: "active"}}
	fx.mu.Unlock()
	if err := b.refresh(t.Context()); err != nil {
		t.Fatalf("refresh with listed session failed: %v", err)
	}
	// Now Cindy archives/removes it from the active list.
	fx.mu.Lock()
	fx.listed = nil
	fx.mu.Unlock()
	if err := b.refresh(t.Context()); err != nil {
		t.Fatalf("refresh after removal failed: %v", err)
	}
	_, err = b.request(t.Context(), "session.send", sendParams)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != "session_gone" {
		t.Fatalf("after listing and removal, session.send err = %v, want session_gone", err)
	}
}

func TestCindyStartedSessionCloseBeforeFirstListingDoesNotResurrect(t *testing.T) {
	fx := &cindyStartRefreshFixture{}
	srv := httptest.NewServer(fx.handler())
	defer srv.Close()

	b, _, cleanup := newTestBridgeWithPeer(srv)
	defer cleanup()
	startParams, _ := json.Marshal(map[string]any{
		"cwd":    "/repo/app",
		"prompt": "short lived",
	})
	res, err := b.request(t.Context(), "session.start", startParams)
	if err != nil {
		t.Fatalf("session.start failed: %v", err)
	}
	sid := res.(map[string]any)["session"].(map[string]any)["session_id"].(string)

	closeParams, _ := json.Marshal(map[string]any{"session_id": sid})
	if _, err := b.request(t.Context(), "session.close", closeParams); err != nil {
		t.Fatalf("session.close failed: %v", err)
	}
	if err := b.refresh(t.Context()); err != nil {
		t.Fatalf("refresh after close failed: %v", err)
	}

	// Closed session must stay gone and runtime.check_idle must report idle=true.
	sendParams, _ := json.Marshal(map[string]any{"session_id": sid, "text": "late"})
	_, err = b.request(t.Context(), "session.send", sendParams)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != "session_gone" {
		t.Fatalf("closed session still routed: err = %v, want session_gone", err)
	}
	idleRes, err := b.request(t.Context(), "runtime.check_idle", []byte(`{}`))
	if err != nil || !idleRes.(map[string]bool)["idle"] {
		t.Fatalf("runtime.check_idle after close = (%v, %v), want idle=true", idleRes, err)
	}
}

func TestRapidCindyStartedSessionLifecycle(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var seq int
		fx := &cindyStartRefreshFixture{}
		mux := http.NewServeMux()
		mux.HandleFunc("/api/sessions/create", func(w http.ResponseWriter, r *http.Request) {
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			fx.mu.Lock()
			seq++
			id := fmt.Sprintf("cindy-r-%d", seq)
			fx.mu.Unlock()
			if reqID, _ := req["id"].(string); reqID != "" {
				id = reqID
			}
			cwd, _ := req["workingDir"].(string)
			_ = json.NewEncoder(w).Encode(cindyDBRow{ID: id, Title: "Task", WorkingDir: cwd, AgentKind: "claude-code", Status: "active"})
		})
		mux.Handle("/", fx.handler())
		srv := httptest.NewServer(mux)
		defer srv.Close()

		b, _, cleanup := newTestBridgeWithPeer(srv)
		defer cleanup()

		type modelSess struct {
			cindyID    string
			listed     bool
			everListed bool
			working    bool
			closed     bool
		}
		model := map[string]*modelSess{}
		var order []string

		steps := rapid.IntRange(1, 16).Draw(rt, "steps")
		for range steps {
			op := rapid.IntRange(0, 6).Draw(rt, "op")
			switch op {
			case 0: // start a new session (with or without prompt)
				withPrompt := rapid.Bool().Draw(rt, "prompt")
				prompt := ""
				if withPrompt {
					prompt = "work"
				}
				params, _ := json.Marshal(map[string]any{"cwd": "/repo", "prompt": prompt})
				res, err := b.request(context.Background(), "session.start", params)
				if err != nil {
					rt.Fatalf("session.start: %v", err)
				}
				sid := res.(map[string]any)["session"].(map[string]any)["session_id"].(string)
				b.mu.Lock()
				cid := b.cindyOf[sid]
				b.mu.Unlock()
				model[sid] = &modelSess{cindyID: cid, working: withPrompt}
				order = append(order, sid)

			case 1: // stale or updated refresh
				fx.mu.Lock()
				var listed []cindyDBRow
				for _, sid := range order {
					m := model[sid]
					if m != nil && m.listed && !m.closed {
						listed = append(listed, cindyDBRow{ID: m.cindyID, Title: "Task", WorkingDir: "/repo", AgentKind: "claude-code", Status: "active"})
					}
				}
				fx.listed = listed
				fx.mu.Unlock()
				if err := b.refresh(context.Background()); err != nil {
					rt.Fatalf("refresh: %v", err)
				}
				for _, m := range model {
					if m.listed && !m.closed {
						m.everListed = true
					}
				}

			case 2: // materialize one pending session in Cindy's list
				for _, sid := range order {
					m := model[sid]
					if !m.closed && !m.listed && !m.everListed {
						m.listed = true
						break
					}
				}

			case 3: // archive/remove an already-listed session on Cindy's side
				for _, sid := range order {
					m := model[sid]
					if !m.closed && m.listed && m.everListed {
						m.listed = false
						m.closed = true
						break
					}
				}

			case 4: // send or interrupt on an existing non-closed session
				for _, sid := range order {
					m := model[sid]
					if m.closed {
						continue
					}
					if rapid.Bool().Draw(rt, "send_or_int") {
						params, _ := json.Marshal(map[string]any{"session_id": sid, "text": "ping"})
						if _, err := b.request(context.Background(), "session.send", params); err != nil {
							rt.Fatalf("session.send on live %s (everListed=%v): %v", sid, m.everListed, err)
						}
						if !m.everListed {
							m.working = true
						}
					} else {
						params, _ := json.Marshal(map[string]any{"session_id": sid})
						if _, err := b.request(context.Background(), "session.interrupt", params); err != nil {
							rt.Fatalf("session.interrupt on live %s: %v", sid, err)
						}
						m.working = false
					}
					break
				}

			case 5: // close a live session via Persona
				for _, sid := range order {
					m := model[sid]
					if m.closed {
						continue
					}
					params, _ := json.Marshal(map[string]any{"session_id": sid})
					if _, err := b.request(context.Background(), "session.close", params); err != nil {
						rt.Fatalf("session.close on %s: %v", sid, err)
					}
					m.closed = true
					m.listed = false
					m.working = false
					break
				}

			case 6: // check_idle invariant
				wantIdle := true
				for _, m := range model {
					if !m.closed && !m.everListed && m.working {
						wantIdle = false
						break
					}
				}
				idleRes, err := b.request(context.Background(), "runtime.check_idle", []byte(`{}`))
				if err != nil {
					rt.Fatalf("check_idle: %v", err)
				}
				if got := idleRes.(map[string]bool)["idle"]; got != wantIdle {
					rt.Fatalf("check_idle = %v, want %v", got, wantIdle)
				}
			}
		}
	})
}
