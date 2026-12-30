package telegram

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"
)

type recordingConn struct {
	net.Conn
	mu        sync.Mutex
	deadlines []time.Time
	written   int
	closed    bool
}

func (r *recordingConn) Write(p []byte) (int, error) {
	n, err := r.Conn.Write(p)
	r.mu.Lock()
	r.written += n
	r.mu.Unlock()
	return n, err
}

func (r *recordingConn) SetDeadline(t time.Time) error {
	r.mu.Lock()
	r.deadlines = append(r.deadlines, t)
	r.mu.Unlock()
	return r.Conn.SetDeadline(t)
}

func (r *recordingConn) Close() error {
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()
	return r.Conn.Close()
}

func (r *recordingConn) snapshot() (deadlines []time.Time, written int, closed bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]time.Time(nil), r.deadlines...), r.written, r.closed
}

func TestConnectTunnelCancelDuringStalledHandshakeReturnsCanceled(t *testing.T) {
	proxyLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer proxyLn.Close()

	gotConnect := make(chan struct{})
	go func() {
		c, err := proxyLn.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		_, _ = http.ReadRequest(bufio.NewReader(c))
		close(gotConnect)
		// Stall without replying until test ends.
		<-t.Context().Done()
	}()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		select {
		case <-gotConnect:
			cancel()
		case <-t.Context().Done():
		}
	}()

	pu, _ := url.Parse("http://" + proxyLn.Addr().String())
	start := time.Now()
	c, err := connectTunnel(ctx, &net.Dialer{Timeout: 5 * time.Second}, pu, "149.154.167.50:443")
	elapsed := time.Since(start)
	if c != nil {
		c.Close()
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("connectTunnel err = %v, want context.Canceled (elapsed=%v)", err, elapsed)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("connectTunnel took %v after cancel", elapsed)
	}
}

func TestConnectTunnelRespectsDialerTimeoutBelowLongContextDeadline(t *testing.T) {
	proxyLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer proxyLn.Close()

	go func() {
		c, err := proxyLn.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		_, _ = http.ReadRequest(bufio.NewReader(c))
		<-t.Context().Done()
	}()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()
	pu, _ := url.Parse("http://" + proxyLn.Addr().String())

	start := time.Now()
	c, err := connectTunnel(ctx, &net.Dialer{Timeout: 150 * time.Millisecond}, pu, "149.154.167.50:443")
	elapsed := time.Since(start)
	if c != nil {
		c.Close()
	}
	if err == nil {
		t.Fatal("expected timeout error from stalled proxy")
	}
	if elapsed > 2*time.Second {
		t.Fatalf("stalled proxy handshake ignored dialer timeout and took %v", elapsed)
	}
}

func TestConnectTunnelOnConnPreCanceledNeverWritesOrOverwritesDeadline(t *testing.T) {
	clientRaw, serverRaw := net.Pipe()
	defer serverRaw.Close()
	rec := &recordingConn{Conn: clientRaw}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	pu, _ := url.Parse("http://alice:proxy-secret@proxy.example:8080")
	c, err := connectTunnelOnConn(ctx, rec, "proxy.example:8080", pu, "149.154.167.50:443", 30*time.Second)
	if c != nil {
		c.Close()
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-canceled connectTunnelOnConn err = %v, want context.Canceled", err)
	}
	if strings.Contains(err.Error(), "proxy-secret") {
		t.Fatalf("error leaked proxy secret: %v", err)
	}

	deadlines, written, closed := rec.snapshot()
	if written != 0 {
		t.Fatalf("pre-canceled handshake wrote %d bytes to proxy, want 0", written)
	}
	if !closed {
		t.Fatal("pre-canceled handshake did not close underlying conn")
	}
	if len(deadlines) < 1 {
		t.Fatal("expected handshake deadline to be recorded")
	}
	// If AfterFunc set a past deadline, no later SetDeadline may overwrite it with a future time.
	sawPast := false
	for _, dl := range deadlines {
		if !dl.IsZero() && dl.Before(time.Now().Add(-time.Hour)) {
			sawPast = true
		} else if sawPast && dl.After(time.Now()) {
			t.Fatalf("future deadline %v overwrote cancellation deadline in %v", dl, deadlines)
		}
	}
}

func TestConnectTunnelHandshakeInvariantsRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		timeoutMs := rapid.IntRange(100, 30000).Draw(rt, "timeoutMs")
		timeout := time.Duration(timeoutMs) * time.Millisecond
		ctxKind := rapid.IntRange(0, 3).Draw(rt, "ctxKind")   // 0=bg, 1=short dl, 2=long dl, 3=pre-canceled
		respKind := rapid.IntRange(0, 3).Draw(rt, "respKind") // 0=200, 1=200+extra, 2=407, 3=cancel-mid-read
		withCreds := rapid.Bool().Draw(rt, "withCreds")

		var (
			ctx    context.Context
			cancel context.CancelFunc
		)
		baseNow := time.Now()
		switch ctxKind {
		case 0:
			ctx, cancel = context.WithCancel(context.Background())
		case 1:
			ctx, cancel = context.WithTimeout(context.Background(), 200*time.Millisecond)
		case 2:
			ctx, cancel = context.WithTimeout(context.Background(), 5*time.Minute)
		case 3:
			ctx, cancel = context.WithCancel(context.Background())
			cancel()
		}
		defer cancel()

		pu, _ := url.Parse("http://proxy.example:8080")
		if withCreds {
			pu.User = url.UserPassword("alice", "s3cr3t@pw")
		}

		clientRaw, serverRaw := net.Pipe()
		rec := &recordingConn{Conn: clientRaw}
		serverDone := make(chan struct{})
		gotReq := make(chan struct{})
		go func() {
			defer close(serverDone)
			defer serverRaw.Close()
			if ctxKind == 3 {
				return
			}
			_, err := http.ReadRequest(bufio.NewReader(serverRaw))
			if err != nil {
				return
			}
			close(gotReq)
			switch respKind {
			case 0:
				_, _ = serverRaw.Write([]byte("HTTP/1.1 200 OK\r\n\r\n"))
			case 1:
				_, _ = serverRaw.Write([]byte("HTTP/1.1 200 OK\r\n\r\nhello"))
			case 2:
				_, _ = serverRaw.Write([]byte("HTTP/1.1 407 Proxy Auth Required\r\nContent-Length: 0\r\n\r\n"))
			case 3:
				cancel()
			}
		}()

		conn, err := connectTunnelOnConn(ctx, rec, "proxy.example:8080", pu, "149.154.167.50:443", timeout)
		if conn != nil {
			defer conn.Close()
		}
		if ctxKind != 3 && respKind != 3 {
			<-serverDone
		}

		deadlines, written, closed := rec.snapshot()
		if len(deadlines) == 0 {
			rt.Fatal("expected at least one SetDeadline call")
		}
		// First deadline must never exceed now+timeout+slack or ctx.Deadline()+slack.
		firstDL := deadlines[0]
		maxBound := time.Now().Add(timeout + 2*time.Second)
		if dl, ok := ctx.Deadline(); ok && dl.Add(2*time.Second).Before(maxBound) {
			maxBound = dl.Add(2 * time.Second)
		}
		if firstDL.After(maxBound) {
			rt.Fatalf("initial deadline %v exceeded bound %v (baseNow=%v timeout=%v)", firstDL, maxBound, baseNow, timeout)
		}

		if err != nil && strings.Contains(err.Error(), "s3cr3t@pw") {
			rt.Fatalf("error leaked proxy password: %v", err)
		}

		switch {
		case ctxKind == 3:
			if !errors.Is(err, context.Canceled) || written != 0 || !closed {
				rt.Fatalf("pre-canceled mismatch: err=%v written=%d closed=%v", err, written, closed)
			}
		case respKind == 3:
			if !errors.Is(err, context.Canceled) || !closed {
				rt.Fatalf("mid-read cancel mismatch: err=%v closed=%v", err, closed)
			}
		case respKind == 2:
			if err == nil || !strings.Contains(err.Error(), "407") || !closed {
				rt.Fatalf("407 mismatch: err=%v closed=%v", err, closed)
			}
		case respKind == 0 || respKind == 1:
			if err != nil {
				// Short deadline (200ms) could theoretically expire under heavy load; only allow deadline exceeded in that case.
				if ctxKind == 1 && errors.Is(err, context.DeadlineExceeded) {
					return
				}
				rt.Fatalf("200 OK failed unexpectedly: %v", err)
			}
			if !deadlines[len(deadlines)-1].IsZero() {
				rt.Fatalf("successful tunnel did not clear deadline: %v", deadlines)
			}
			if respKind == 1 {
				buf := make([]byte, 5)
				if _, rerr := io.ReadFull(conn, buf); rerr != nil || string(buf) != "hello" {
					rt.Fatalf("buffered extra bytes lost: got %q err=%v", buf, rerr)
				}
			}
		}
		serverRaw.Close()
		<-serverDone
	})
}
