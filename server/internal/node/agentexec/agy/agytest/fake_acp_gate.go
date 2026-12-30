package agytest

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

const (
	// FakeAgyGateTimeout is the default wait timeout for an authenticated fake ACP gate connection.
	FakeAgyGateTimeout           = 10 * time.Second
	fakeAgyGateReadTimeout       = 250 * time.Millisecond
	fakeAgyGateMaxHandshakeBytes = 256
)

type fakeAgyGateListener interface {
	net.Listener
	SetDeadline(time.Time) error
}

// FakeAgyGate listens on a loopback TCP port and accepts only connections that present
// its per-test handshake token, rejecting stray local probes.
type FakeAgyGate struct {
	ln    fakeAgyGateListener
	token string
}

// NewFakeAgyGate starts a loopback TCP listener with a random per-test handshake token.
func NewFakeAgyGate(t *testing.T) *FakeAgyGate {
	t.Helper()
	ln, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		t.Fatal(err)
	}
	return &FakeAgyGate{
		ln:    ln,
		token: hex.EncodeToString(raw[:]),
	}
}

// Addr returns the listener address.
func (g *FakeAgyGate) Addr() string { return g.ln.Addr().String() }

// Token returns the per-test handshake token.
func (g *FakeAgyGate) Token() string { return g.token }

// Env returns the environment variables consumed by fake ACP helper subprocesses.
func (g *FakeAgyGate) Env() map[string]string {
	return map[string]string{
		"FAKE_ACP_GATE_ADDR":  g.Addr(),
		"FAKE_ACP_GATE_TOKEN": g.token,
	}
}

// Close closes the underlying listener.
func (g *FakeAgyGate) Close() error { return g.ln.Close() }

// AcceptConn waits up to timeout for a connection presenting the expected token line.
func (g *FakeAgyGate) AcceptConn(timeout time.Duration) (net.Conn, error) {
	deadline := time.Now().Add(timeout)
	rejected := 0
	var lastErr error
	for {
		if time.Until(deadline) <= 0 {
			return nil, fmt.Errorf("fake ACP gate timed out after %s waiting for matching token (rejected %d stray connections; last err: %v)", timeout, rejected, lastErr)
		}
		if err := g.ln.SetDeadline(deadline); err != nil {
			return nil, err
		}
		conn, err := g.ln.Accept()
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				return nil, fmt.Errorf("fake ACP gate timed out after %s waiting for matching token (rejected %d stray connections; last err: %v)", timeout, rejected, lastErr)
			}
			return nil, err
		}
		readTimeout := fakeAgyGateReadTimeout
		if r := time.Until(deadline); r < readTimeout {
			readTimeout = r
		}
		_ = conn.SetReadDeadline(time.Now().Add(readTimeout))
		line, err := readBoundedGateLine(conn, fakeAgyGateMaxHandshakeBytes)
		if err == nil && line == g.token {
			_ = conn.SetReadDeadline(time.Time{})
			return conn, nil
		}
		rejected++
		if err != nil {
			lastErr = err
		} else {
			lastErr = fmt.Errorf("unexpected token (%d bytes)", len(line))
		}
		_ = conn.Close()
	}
}

// Accept waits up to timeout for an authenticated connection and fails t on error.
func (g *FakeAgyGate) Accept(t *testing.T, timeout time.Duration) net.Conn {
	t.Helper()
	conn, err := g.AcceptConn(timeout)
	if err != nil {
		t.Fatal(err)
	}
	return conn
}

func readBoundedGateLine(r io.Reader, maxBytes int) (string, error) {
	buf := make([]byte, 0, 64)
	var b [1]byte
	for len(buf) < maxBytes {
		n, err := r.Read(b[:])
		if n > 0 {
			if b[0] == '\n' {
				return strings.TrimSuffix(string(buf), "\r"), nil
			}
			buf = append(buf, b[0])
		}
		if err != nil {
			return "", err
		}
	}
	return "", fmt.Errorf("handshake exceeded %d bytes", maxBytes)
}

// DialFakeAgyGate dials addr and writes token followed by a newline when token is non-empty.
func DialFakeAgyGate(addr, token string) (net.Conn, error) {
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		return nil, err
	}
	if token != "" {
		if _, err := io.WriteString(conn, token+"\n"); err != nil {
			_ = conn.Close()
			return nil, err
		}
	}
	return conn, nil
}
