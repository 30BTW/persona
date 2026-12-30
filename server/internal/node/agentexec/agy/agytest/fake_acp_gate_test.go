package agytest

import (
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

type stubGateListener struct {
	conns    chan net.Conn
	deadline time.Time
}

func (l *stubGateListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	default:
		if !l.deadline.IsZero() {
			if wait := time.Until(l.deadline); wait > 0 {
				timer := time.NewTimer(wait)
				defer timer.Stop()
				<-timer.C
			}
		}
		return nil, &stubTimeoutError{}
	}
}

func (l *stubGateListener) Close() error                  { return nil }
func (l *stubGateListener) Addr() net.Addr                { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }
func (l *stubGateListener) SetDeadline(t time.Time) error { l.deadline = t; return nil }

type stubTimeoutError struct{}

func (e *stubTimeoutError) Error() string   { return "i/o timeout" }
func (e *stubTimeoutError) Timeout() bool   { return true }
func (e *stubTimeoutError) Temporary() bool { return true }

type countingByteReader struct {
	b     byte
	count int
}

func (r *countingByteReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	p[0] = r.b
	r.count++
	return 1, nil
}

// Regression test (#25522): stray local connections hitting the ephemeral gate listener before the
// fake ACP helper dials in must be rejected rather than hijacking accept and stranding the helper.
func TestFakeAgyGateRejectsStrayConnections(t *testing.T) {
	t.Run("rejects wrong token silent and overlong strays before accepting helper", func(t *testing.T) {
		gate := NewFakeAgyGate(t)

		accepted := make(chan net.Conn)
		errCh := make(chan error, 1)
		done := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := gate.AcceptConn(5 * time.Second)
			if err != nil {
				select {
				case errCh <- err:
				case <-done:
				}
				return
			}
			select {
			case accepted <- c:
			case <-done:
				_ = c.Close()
			}
		}()
		t.Cleanup(func() {
			close(done)
			_ = gate.Close()
			wg.Wait()
		})

		wrong, err := net.Dial("tcp", gate.Addr())
		if err != nil {
			t.Fatal(err)
		}
		defer wrong.Close()
		_, _ = io.WriteString(wrong, "not-the-token\n")

		silent, err := net.Dial("tcp", gate.Addr())
		if err != nil {
			t.Fatal(err)
		}
		defer silent.Close()

		overlong, err := net.Dial("tcp", gate.Addr())
		if err != nil {
			t.Fatal(err)
		}
		defer overlong.Close()
		_, _ = io.WriteString(overlong, strings.Repeat("x", fakeAgyGateMaxHandshakeBytes+16))

		realConn, err := DialFakeAgyGate(gate.Addr(), gate.Token())
		if err != nil {
			t.Fatal(err)
		}
		defer realConn.Close()

		select {
		case err := <-errCh:
			t.Fatalf("AcceptConn failed despite authentic helper connecting: %v", err)
		case srvConn := <-accepted:
			// Verify the accepted connection is the authentic helper by releasing it and observing EOF.
			_ = srvConn.Close()
			_ = realConn.SetReadDeadline(time.Now().Add(time.Second))
			var b [1]byte
			if _, readErr := realConn.Read(b[:]); !errors.Is(readErr, io.EOF) {
				t.Fatalf("expected authentic helper connection to close with EOF after gate release, got %v", readErr)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for gate to accept authentic helper")
		}
	})

	t.Run("rejects partial token that stalls without newline before accepting helper", func(t *testing.T) {
		gate := NewFakeAgyGate(t)

		accepted := make(chan net.Conn)
		errCh := make(chan error, 1)
		done := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := gate.AcceptConn(5 * time.Second)
			if err != nil {
				select {
				case errCh <- err:
				case <-done:
				}
				return
			}
			select {
			case accepted <- c:
			case <-done:
				_ = c.Close()
			}
		}()
		t.Cleanup(func() {
			close(done)
			_ = gate.Close()
			wg.Wait()
		})

		partial, err := net.Dial("tcp", gate.Addr())
		if err != nil {
			t.Fatal(err)
		}
		defer partial.Close()
		if _, err := io.WriteString(partial, gate.Token()[:len(gate.Token())/2]); err != nil {
			t.Fatal(err)
		}
		_ = partial.SetReadDeadline(time.Now().Add(2 * time.Second))
		var pbuf [1]byte
		if _, readErr := partial.Read(pbuf[:]); !errors.Is(readErr, io.EOF) {
			t.Fatalf("expected stalled partial-token connection to be closed with EOF, got %v", readErr)
		}

		realConn, err := DialFakeAgyGate(gate.Addr(), gate.Token())
		if err != nil {
			t.Fatal(err)
		}
		defer realConn.Close()

		select {
		case err := <-errCh:
			t.Fatalf("AcceptConn failed after stalled partial-token stray: %v", err)
		case srvConn := <-accepted:
			_ = srvConn.Close()
			_ = realConn.SetReadDeadline(time.Now().Add(time.Second))
			var b [1]byte
			if _, readErr := realConn.Read(b[:]); !errors.Is(readErr, io.EOF) {
				t.Fatalf("expected authentic helper connection to close with EOF after gate release, got %v", readErr)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for gate to accept authentic helper after stalled partial token")
		}
	})

	t.Run("rejects full token without newline on EOF before accepting helper", func(t *testing.T) {
		gate := NewFakeAgyGate(t)

		accepted := make(chan net.Conn)
		errCh := make(chan error, 1)
		done := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := gate.AcceptConn(5 * time.Second)
			if err != nil {
				select {
				case errCh <- err:
				case <-done:
				}
				return
			}
			select {
			case accepted <- c:
			case <-done:
				_ = c.Close()
			}
		}()
		t.Cleanup(func() {
			close(done)
			_ = gate.Close()
			wg.Wait()
		})

		noNewline, err := net.Dial("tcp", gate.Addr())
		if err != nil {
			t.Fatal(err)
		}
		defer noNewline.Close()
		if _, err := io.WriteString(noNewline, gate.Token()); err != nil {
			t.Fatal(err)
		}
		if tcpConn, ok := noNewline.(*net.TCPConn); ok {
			if err := tcpConn.CloseWrite(); err != nil {
				t.Fatal(err)
			}
		} else {
			t.Fatal("expected *net.TCPConn from loopback dial")
		}
		_ = noNewline.SetReadDeadline(time.Now().Add(2 * time.Second))
		var nbuf [1]byte
		if _, readErr := noNewline.Read(nbuf[:]); !errors.Is(readErr, io.EOF) {
			t.Fatalf("expected full-token-without-newline connection to be closed with EOF, got %v", readErr)
		}

		realConn, err := DialFakeAgyGate(gate.Addr(), gate.Token())
		if err != nil {
			t.Fatal(err)
		}
		defer realConn.Close()

		select {
		case err := <-errCh:
			t.Fatalf("AcceptConn failed after full-token-without-newline stray: %v", err)
		case srvConn := <-accepted:
			_ = srvConn.Close()
			_ = realConn.SetReadDeadline(time.Now().Add(time.Second))
			var b [1]byte
			if _, readErr := realConn.Read(b[:]); !errors.Is(readErr, io.EOF) {
				t.Fatalf("expected authentic helper connection to close with EOF after gate release, got %v", readErr)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for gate to accept authentic helper after EOF without newline")
		}
	})

	t.Run("timeout reports at least sent stray connections on real TCP listener", func(t *testing.T) {
		gate := NewFakeAgyGate(t)
		stray, err := net.Dial("tcp", gate.Addr())
		if err != nil {
			t.Fatal(err)
		}
		defer stray.Close()
		_, _ = io.WriteString(stray, "bad\n")

		_, err = gate.AcceptConn(200 * time.Millisecond)
		if err == nil {
			t.Fatal("expected timeout error when only a stray connection dialed")
		}
		var rejected int
		idx := strings.Index(err.Error(), "rejected ")
		if idx < 0 {
			t.Fatalf("expected rejected stray count in error, got: %v", err)
		}
		if _, scanErr := fmt.Sscanf(err.Error()[idx:], "rejected %d stray", &rejected); scanErr != nil || rejected < 1 {
			t.Fatalf("expected rejected >= 1 stray connection in error, got %v (scan err: %v)", err, scanErr)
		}
	})

	t.Run("exact rejected stray count with in-memory listener", func(t *testing.T) {
		conns := make(chan net.Conn, 2)
		s1, c1 := net.Pipe()
		s2, c2 := net.Pipe()
		go func() {
			_, _ = io.WriteString(c1, "wrong-token\n")
			_ = c1.Close()
		}()
		go func() {
			_ = c2.Close()
		}()
		conns <- s1
		conns <- s2

		gate := &FakeAgyGate{
			ln:    &stubGateListener{conns: conns},
			token: "expected-token",
		}
		_, err := gate.AcceptConn(150 * time.Millisecond)
		if err == nil {
			t.Fatal("expected timeout error when only stray connections connected")
		}
		if !strings.Contains(err.Error(), "rejected 2 stray") {
			t.Fatalf("expected exact count 'rejected 2 stray' in error, got: %v", err)
		}
	})

	t.Run("readBoundedGateLine stops at byte cap without newline", func(t *testing.T) {
		r := &countingByteReader{b: 'x'}
		_, err := readBoundedGateLine(r, fakeAgyGateMaxHandshakeBytes)
		if err == nil || !strings.Contains(err.Error(), "handshake exceeded") {
			t.Fatalf("expected handshake exceeded error, got %v", err)
		}
		if r.count != fakeAgyGateMaxHandshakeBytes {
			t.Fatalf("expected readBoundedGateLine to stop after %d bytes, read %d", fakeAgyGateMaxHandshakeBytes, r.count)
		}
	})
}
