package appserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"testing"
	"time"
)

// TestStdioTransportOverPipe exercises the real line transport over os.Pipe
// ends the way a subprocess stdin/stdout pair is wired.
func TestStdioTransportOverPipe(t *testing.T) {
	// Client side writes to inW; the fake server reads inR. Server writes to
	// outW; the client reads outR.
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer inR.Close()
	defer inW.Close()
	defer outR.Close()
	defer outW.Close()

	clientTr := NewStdioTransport(outR, inW)
	c := NewClient(clientTr)
	runErr := make(chan error, 1)
	go func() { runErr <- c.Run() }()

	// Issue the call first, then act as the fake server reading the request.
	callErr := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		callErr <- c.Call(ctx, MethodInitialize, InitializeParams{ClientInfo: ClientInfo{Name: "t", Version: "1"}}, nil)
	}()

	serverR := NewStdioTransport(inR, outW)
	line, err := serverR.ReadFrame()
	if err != nil {
		t.Fatal(err)
	}
	var req Request
	if err := json.Unmarshal(line, &req); err != nil {
		t.Fatal(err)
	}
	if req.Method != MethodInitialize {
		t.Fatalf("method = %q", req.Method)
	}
	resp := Response{JSONRPC: JSONRPCVersion, ID: req.ID, Result: json.RawMessage(`{}`)}
	b, _ := json.Marshal(resp)
	if err := serverR.WriteFrame(b); err != nil {
		t.Fatal(err)
	}

	select {
	case err := <-callErr:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("call did not return")
	}
	// Close the server write end so the client read loop observes EOF.
	_ = outW.Close()
	_ = c.Close()
	select {
	case err := <-runErr:
		// EOF is the clean shutdown; ErrClosed may race with Close.
		if err != nil && err != io.EOF && err != ErrClosed {
			t.Fatalf("run err = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("run loop did not stop")
	}
}

// TestStdioTransportSkipsBlankAndOversizedFrames checks framing edge cases.
func TestStdioTransportSkipsBlankLines(t *testing.T) {
	r, w := io.Pipe()
	tr := NewStdioTransport(r, io.Discard)
	go func() {
		_, _ = w.Write([]byte("\n   \n"))
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","method":"ping"}` + "\n"))
	}()
	line, err := tr.ReadFrame()
	if err != nil {
		t.Fatal(err)
	}
	var n Notification
	if err := json.Unmarshal(line, &n); err != nil || n.Method != "ping" {
		t.Fatalf("line=%s err=%v", line, err)
	}
}

// nonConcurrentWriteCloser intentionally mutates unsynchronized state in both
// Write and Close so -race (and explicit overlap checks) fail if stdioTransport
// ever calls Close concurrently with an in-flight WriteFrame.
type nonConcurrentWriteCloser struct {
	entered chan struct{}
	release chan struct{}
	inWrite bool
	closed  bool
	overlap bool
	buf     bytes.Buffer
}

func (w *nonConcurrentWriteCloser) Write(p []byte) (int, error) {
	if w.closed {
		return 0, io.ErrClosedPipe
	}
	w.inWrite = true
	select {
	case w.entered <- struct{}{}:
	default:
	}
	<-w.release
	n, err := w.buf.Write(p)
	w.inWrite = false
	return n, err
}

func (w *nonConcurrentWriteCloser) Close() error {
	if w.inWrite {
		w.overlap = true
	}
	w.closed = true
	w.buf.WriteString("")
	return nil
}

func TestStdioTransportCloseSerializesGenericWriterAndInterruptsPipe(t *testing.T) {
	t.Run("serializes generic io.WriteCloser against in-flight WriteFrame", func(t *testing.T) {
		w := &nonConcurrentWriteCloser{
			entered: make(chan struct{}, 1),
			release: make(chan struct{}),
		}
		tr := NewStdioTransport(bytes.NewReader(nil), w)

		writeErrCh := make(chan error, 1)
		go func() {
			writeErrCh <- tr.WriteFrame([]byte(`{"jsonrpc":"2.0","method":"ping"}`))
		}()

		select {
		case <-w.entered:
		case <-time.After(2 * time.Second):
			t.Fatal("WriteFrame did not enter writer")
		}

		closeErrCh := make(chan error, 1)
		go func() {
			closeErrCh <- tr.Close()
		}()

		// Release the in-flight Write so serialized Close can complete cleanly.
		close(w.release)

		select {
		case err := <-writeErrCh:
			if err != nil {
				t.Fatalf("in-flight WriteFrame err = %v, want nil", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("in-flight WriteFrame did not finish")
		}
		select {
		case err := <-closeErrCh:
			if err != nil {
				t.Fatalf("Close err = %v, want nil", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Close did not finish")
		}
		if w.overlap {
			t.Fatal("Close overlapped with in-flight Write on generic io.WriteCloser")
		}
		if !w.closed {
			t.Fatal("generic writer was not closed")
		}
		if err := tr.WriteFrame([]byte(`{"jsonrpc":"2.0","method":"after"}`)); !errors.Is(err, ErrClosed) {
			t.Fatalf("WriteFrame after Close err = %v, want ErrClosed", err)
		}
	})

	t.Run("interrupts blocked io.PipeWriter without waiting on writeMu", func(t *testing.T) {
		pr, pw := io.Pipe()
		defer pr.Close()
		tr := NewStdioTransport(bytes.NewReader(nil), pw)

		writeErrCh := make(chan error, 1)
		go func() {
			writeErrCh <- tr.WriteFrame([]byte(`{"jsonrpc":"2.0","method":"blocked"}`))
		}()

		// Reading a single byte from the synchronous io.Pipe proves WriteFrame
		// has acquired writeMu and is now blocked mid-write inside pw.Write
		// waiting for the remaining bytes to be consumed.
		var one [1]byte
		if n, err := pr.Read(one[:]); err != nil || n != 1 {
			t.Fatalf("pr.Read(1 byte) = %d, %v; want 1, nil", n, err)
		}

		closeDone := make(chan error, 1)
		go func() { closeDone <- tr.Close() }()

		select {
		case err := <-closeDone:
			if err != nil {
				t.Fatalf("Close on pipe writer err = %v, want nil", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Close deadlocked waiting on blocked io.PipeWriter")
		}

		select {
		case err := <-writeErrCh:
			if !errors.Is(err, io.ErrClosedPipe) {
				t.Fatalf("blocked WriteFrame err = %v, want io.ErrClosedPipe", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("blocked WriteFrame did not unblock after Close")
		}
	})

	t.Run("interrupts blocked net.Conn without waiting on writeMu", func(t *testing.T) {
		clientConn, serverConn := net.Pipe()
		defer serverConn.Close()
		tr := NewStdioTransport(bytes.NewReader(nil), clientConn)

		writeErrCh := make(chan error, 1)
		go func() {
			writeErrCh <- tr.WriteFrame([]byte(`{"jsonrpc":"2.0","method":"blocked-conn"}`))
		}()

		var one [1]byte
		if n, err := serverConn.Read(one[:]); err != nil || n != 1 {
			t.Fatalf("serverConn.Read(1 byte) = %d, %v; want 1, nil", n, err)
		}

		closeDone := make(chan error, 1)
		go func() { closeDone <- tr.Close() }()

		select {
		case err := <-closeDone:
			if err != nil {
				t.Fatalf("Close on net.Conn err = %v, want nil", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Close deadlocked waiting on blocked net.Conn")
		}

		select {
		case err := <-writeErrCh:
			if !errors.Is(err, io.ErrClosedPipe) && !errors.Is(err, net.ErrClosed) {
				t.Fatalf("blocked net.Conn WriteFrame err = %v, want closed error", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("blocked net.Conn WriteFrame did not unblock after Close")
		}
	})
}
