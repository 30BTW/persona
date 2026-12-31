package localport_test

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/localport"
)

func listenRaw(t *testing.T, handle func(net.Conn)) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	done := make(chan struct{})
	t.Cleanup(func() {
		close(done)
		_ = ln.Close()
	})
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				handle(conn)
				<-done
			}(c)
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

func TestProbeHonorsContextCancelAfterDial(t *testing.T) {
	requestRead := make(chan struct{}, 1)
	port := listenRaw(t, func(c net.Conn) {
		buf := make([]byte, 1024)
		if n, _ := c.Read(buf); n > 0 {
			select {
			case requestRead <- struct{}{}:
			default:
			}
		}
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-requestRead
		cancel()
	}()

	start := time.Now()
	got := localport.Probe(ctx, port, "127.0.0.1")
	elapsed := time.Since(start)

	if elapsed >= localport.Wait/2 {
		t.Fatalf("Probe blocked for %v after context cancel (want < %v)", elapsed, localport.Wait/2)
	}
	if got.HTTP() || got.Pending() {
		t.Fatalf("Probe on canceled context = %+v, want empty Result", got)
	}
}

func TestProbeHonorsShorterContextDeadlineAfterDial(t *testing.T) {
	port := listenRaw(t, func(c net.Conn) {})

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel()

	start := time.Now()
	got := localport.Probe(ctx, port, "127.0.0.1")
	elapsed := time.Since(start)

	if elapsed >= localport.Wait/2 {
		t.Fatalf("Probe blocked for %v past 120ms deadline (want < %v)", elapsed, localport.Wait/2)
	}
	if got.HTTP() || got.Pending() {
		t.Fatalf("Probe with expired shorter deadline = %+v, want empty Result", got)
	}
}

func TestProbeHonorsContextCancelDuringBodyRead(t *testing.T) {
	headersSent := make(chan struct{}, 1)
	port := listenRaw(t, func(c net.Conn) {
		buf := make([]byte, 1024)
		_, _ = c.Read(buf)
		_, _ = fmt.Fprint(c, "HTTP/1.1 200 OK\r\nContent-Type: text/html; charset=utf-8\r\n\r\n<html><head><title>Partial")
		select {
		case headersSent <- struct{}{}:
		default:
		}
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-headersSent
		cancel()
	}()

	start := time.Now()
	got := localport.Probe(ctx, port, "127.0.0.1")
	elapsed := time.Since(start)

	if elapsed >= localport.Wait/2 {
		t.Fatalf("Probe blocked for %v during stalled body read after cancel (want < %v)", elapsed, localport.Wait/2)
	}
	if got.HTTP() || got.Title() != "" {
		t.Fatalf("Probe canceled mid-body = %+v, want empty Result", got)
	}
}

func TestProbeReturnsTitleAndPendingWhenUncanceled(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, "<title>Local Preview</title>")
	}))
	defer srv.Close()
	port := srv.Listener.Addr().(*net.TCPAddr).Port

	got := localport.Probe(context.Background(), port, "127.0.0.1")
	if !got.HTTP() || got.Pending() || got.Title() != "Local Preview" {
		t.Fatalf("Probe(html) = %+v, want HTTP=true Pending=false Title=%q", got, "Local Preview")
	}

	silentPort := listenRaw(t, func(c net.Conn) {})
	pctx, cancel := context.WithTimeout(context.Background(), localport.Wait+time.Second)
	defer cancel()
	pending := localport.Probe(pctx, silentPort, "127.0.0.1")
	if !pending.HTTP() || !pending.Pending() {
		t.Fatalf("Probe(silent, longer ctx) = %+v, want HTTP=true Pending=true", pending)
	}
}

// TestProbePort is the scenario set the node root package used to cover for the
// port probe: HTML title, JSON API without a title, an SSH banner, a silent
// pending socket and a closed port. It moved here with its owner (#33387).
func TestProbePort(t *testing.T) {
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Host, "localhost:") {
			http.Error(w, "blocked host "+r.Host, http.StatusForbidden) // vite's host check
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, "<!doctype html><title>Dev page</title>")
	}))
	defer page.Close()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{}`)
	}))
	defer api.Close()
	other := listenRaw(t, func(c net.Conn) { _, _ = c.Write([]byte("SSH-2.0-OpenSSH_9\r\n")) })
	// The handler returns but listenRaw keeps the connection open until cleanup, so the probe sees a silent pending socket.
	silent := listenRaw(t, func(c net.Conn) {})

	ctx := context.Background()
	pagePort := page.Listener.Addr().(*net.TCPAddr).Port
	apiPort := api.Listener.Addr().(*net.TCPAddr).Port
	if got := localport.Probe(ctx, pagePort, "127.0.0.1"); !got.HTTP() || got.Title() != "Dev page" {
		t.Errorf("page: %+v", got)
	}
	if got := localport.Probe(ctx, apiPort, "127.0.0.1"); !got.HTTP() || got.Title() != "" {
		t.Errorf("api: %+v", got)
	}
	if got := localport.Probe(ctx, other, "0.0.0.0"); got.HTTP() {
		t.Errorf("ssh: %+v", got)
	}
	if got := localport.Probe(ctx, silent, "127.0.0.1"); !got.HTTP() || !got.Pending() {
		t.Errorf("silent: %+v", got)
	}
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	closed := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	if got := localport.Probe(ctx, closed, ""); got.HTTP() {
		t.Errorf("closed: %+v", got)
	}
}
