package component_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/archguard/domainrules"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/component"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestDomainRules(t *testing.T) { domainrules.Check(t) }

func TestBroadcastUsesDeclaredEvents(t *testing.T) {
	declaration := component.Declaration{ID: "reports", WSEvents: []string{"reports.changed"}}
	c, err := component.New("http://hub.example", "example-token", declaration, http.NotFoundHandler())
	if err != nil {
		t.Fatal(err)
	}
	declaration.WSEvents[0] = "changed"
	if err := c.Broadcast("reports.changed", nil); !errors.Is(err, bus.ErrOffline) {
		t.Fatalf("declared event while offline: %v", err)
	}
	if err := c.Broadcast("changed", nil); err == nil || errors.Is(err, bus.ErrOffline) {
		t.Fatalf("undeclared event: %v", err)
	}
}

func TestComponentRunReturnsErrSuperseded(t *testing.T) {
	t.Setenv(bus.EnvEpochMode, "enforce")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != bus.Path {
			http.NotFound(w, r)
			return
		}
		ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer ws.CloseNow()
		conn := bus.NewConn(ctx, ws)
		p := rpc.New("h", conn)
		helloed := make(chan struct{}, 1)
		p.OnRequest = func(context.Context, string, json.RawMessage) (any, error) {
			select {
			case helloed <- struct{}{}:
			default:
			}
			return map[string]any{"name": "comp", "role": bus.RoleComponent, "bus_epoch": 1}, nil
		}
		done := make(chan error, 1)
		go func() { done <- p.Serve(ctx, conn) }()
		select {
		case <-helloed:
			_ = ws.Close(bus.CloseReplaced, bus.FormatReplacedReason(2, 1, "other-comp", false))
		case <-ctx.Done():
		}
		<-done
	}))
	defer srv.Close()

	c, err := component.New(srv.URL, "jb_comp_test", component.Declaration{ID: "reports"}, http.NotFoundHandler(), component.WithLogf(func(string, ...any) {}))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Run(ctx); !errors.Is(err, bus.ErrSuperseded) {
		t.Fatalf("component.Run = %v, want bus.ErrSuperseded", err)
	}
}

func TestServeRelayCleanCloseAndClientDisconnect(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	var (
		mu      sync.Mutex
		peer    *rpc.Peer
		relays  = map[string]chan *websocket.Conn{}
		helloed = make(chan struct{}, 1)
	)
	relayCh := func(id string) chan *websocket.Conn {
		mu.Lock()
		defer mu.Unlock()
		ch := relays[id]
		if ch == nil {
			ch = make(chan *websocket.Conn, 1)
			relays[id] = ch
		}
		return ch
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case bus.Path:
			ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
			if err != nil {
				return
			}
			defer ws.CloseNow()
			conn := bus.NewConn(ctx, ws)
			p := rpc.New("h", conn)
			p.OnRequest = func(context.Context, string, json.RawMessage) (any, error) {
				mu.Lock()
				peer = p
				mu.Unlock()
				select {
				case helloed <- struct{}{}:
				default:
				}
				return map[string]any{"name": "comp", "role": bus.RoleComponent}, nil
			}
			_ = p.Serve(ctx, conn)
		case devicewire.RelayPath:
			ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
			if err != nil {
				return
			}
			relayCh(r.URL.Query().Get("id")) <- ws
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	sseOpen := make(chan struct{})
	sseCanceled := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("GET /stream-close", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "part-1-")
		_ = http.NewResponseController(w).Flush()
		_, _ = io.WriteString(w, "part-2")
	})
	mux.HandleFunc("GET /sse", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: open\n\n")
		_ = http.NewResponseController(w).Flush()
		close(sseOpen)
		<-r.Context().Done()
		close(sseCanceled)
	})

	c, err := component.New(srv.URL, "jb_comp_test", component.Declaration{ID: "reports"}, mux, component.WithLogf(func(string, ...any) {}))
	if err != nil {
		t.Fatal(err)
	}
	runCtx, stopRun := context.WithCancel(ctx)
	runDone := make(chan error, 1)
	go func() { runDone <- c.Run(runCtx) }()
	t.Cleanup(func() {
		stopRun()
		<-runDone
	})

	select {
	case <-helloed:
	case <-ctx.Done():
		t.Fatal("component did not complete hello")
	}

	openRelay := func(id string) *websocket.Conn {
		t.Helper()
		ch := relayCh(id)
		mu.Lock()
		p := peer
		mu.Unlock()
		if err := p.Call(ctx, extwire.MethodAccept, extwire.Accept{ID: extwire.RelayID(id)}, nil); err != nil {
			t.Fatalf("accept relay %s: %v", id, err)
		}
		select {
		case ws := <-ch:
			t.Cleanup(func() { _ = ws.CloseNow() })
			return ws
		case <-ctx.Done():
			t.Fatalf("timed out waiting for relay %s", id)
			return nil
		}
	}

	t.Run("close-delimited HTTP response reaches hub with clean EOF", func(t *testing.T) {
		for i := range 20 {
			ws := openRelay(fmt.Sprintf("close-delimited-%d", i))
			hubConn := websocket.NetConn(ctx, ws, websocket.MessageBinary)

			if _, err := io.WriteString(hubConn, "GET /stream-close HTTP/1.0\r\nHost: comp.example\r\n\r\n"); err != nil {
				_ = hubConn.Close()
				t.Fatalf("attempt %d: write request: %v", i, err)
			}
			resp, err := http.ReadResponse(bufio.NewReader(hubConn), nil)
			if err != nil {
				_ = hubConn.Close()
				t.Fatalf("attempt %d: read response: %v", i, err)
			}
			body, err := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			_ = hubConn.Close()
			if err != nil {
				t.Fatalf("attempt %d: read close-delimited body: %v (got %q)", i, err, string(body))
			}
			if string(body) != "part-1-part-2" {
				t.Fatalf("attempt %d: body = %q, want %q", i, string(body), "part-1-part-2")
			}
		}
	})

	t.Run("client disconnect cancels streaming handler promptly", func(t *testing.T) {
		ws := openRelay("sse-disconnect")
		hubConn := websocket.NetConn(ctx, ws, websocket.MessageBinary)

		if _, err := io.WriteString(hubConn, "GET /sse HTTP/1.1\r\nHost: comp.example\r\n\r\n"); err != nil {
			t.Fatalf("write request: %v", err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(hubConn), nil)
		if err != nil {
			t.Fatalf("read response: %v", err)
		}
		line, err := bufio.NewReader(resp.Body).ReadString('\n')
		if err != nil {
			t.Fatalf("read first sse line: %v", err)
		}
		if line != "data: open\n" {
			t.Fatalf("first sse line = %q, want %q", line, "data: open\n")
		}
		select {
		case <-sseOpen:
		case <-ctx.Done():
			t.Fatal("sse handler did not signal open")
		}
		_ = hubConn.Close()
		select {
		case <-sseCanceled:
		case <-ctx.Done():
			t.Fatal("sse handler context was not canceled after client closed relay")
		}
	})
}
