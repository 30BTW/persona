package runtimerelay

import (
	"context"
	"errors"
	"io"
	"net"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// gatedReadConn wraps a net.Conn so a test can hold Read open across Close and
// verify whether Relay.Close waits for both copy goroutines to unwind.
type gatedReadConn struct {
	net.Conn
	readEntered chan struct{}
	releaseRead chan struct{}
	readExited  chan struct{}
	closeCalled chan struct{}
	enterOnce   sync.Once
	exitOnce    sync.Once
	closeOnce   sync.Once
}

func newGatedReadConn(inner net.Conn) *gatedReadConn {
	return &gatedReadConn{
		Conn:        inner,
		readEntered: make(chan struct{}),
		releaseRead: make(chan struct{}),
		readExited:  make(chan struct{}),
		closeCalled: make(chan struct{}),
	}
}

func (g *gatedReadConn) Read(p []byte) (int, error) {
	g.enterOnce.Do(func() { close(g.readEntered) })
	<-g.releaseRead
	g.exitOnce.Do(func() { close(g.readExited) })
	return 0, io.EOF
}

func (g *gatedReadConn) Close() error {
	g.closeOnce.Do(func() { close(g.closeCalled) })
	return g.Conn.Close()
}

// blockingUpstreamConn blocks both Read and Write until Close is called.
type blockingUpstreamConn struct {
	net.Conn
	readEntered  chan struct{}
	writeEntered chan struct{}
	closed       chan struct{}
	readOnce     sync.Once
	writeOnce    sync.Once
	closeOnce    sync.Once
}

func newBlockingUpstreamConn(inner net.Conn) *blockingUpstreamConn {
	return &blockingUpstreamConn{
		Conn:         inner,
		readEntered:  make(chan struct{}),
		writeEntered: make(chan struct{}),
		closed:       make(chan struct{}),
	}
}

func (b *blockingUpstreamConn) Read(p []byte) (int, error) {
	b.readOnce.Do(func() { close(b.readEntered) })
	<-b.closed
	return 0, net.ErrClosed
}

func (b *blockingUpstreamConn) Write(p []byte) (int, error) {
	b.writeOnce.Do(func() { close(b.writeEntered) })
	<-b.closed
	return 0, net.ErrClosed
}

func (b *blockingUpstreamConn) Close() error {
	b.closeOnce.Do(func() { close(b.closed) })
	return b.Conn.Close()
}

func TestServeConnWaitsForBothCopyGoroutinesOnClose(t *testing.T) {
	dir := shortDir(t)
	sock := filepath.Join(dir, "r.sock")

	upRaw, upPeer := net.Pipe()
	t.Cleanup(func() {
		_ = upRaw.Close()
		_ = upPeer.Close()
	})
	up := newGatedReadConn(upRaw)
	t.Cleanup(func() {
		select {
		case <-up.releaseRead:
		default:
			close(up.releaseRead)
		}
	})

	relay, _, err := Start(Config{
		extID:      "ext.unwind",
		socketPath: sock,
		auth:       NewAuthority(),
		pool:       NewPool(GlobalConns),
		target: func(ctx context.Context) (net.Conn, error) {
			return up, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	client := dialRelay(t, sock)
	defer client.Close()

	select {
	case <-up.readEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for upstream Read to start")
	}

	closeDone := make(chan error, 1)
	go func() {
		closeDone <- relay.Close()
	}()

	select {
	case <-up.closeCalled:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for upstream Close during Relay.Close")
	}

	// While the second copy goroutine is still inside up.Read, Relay.Close
	// must NOT have returned yet.
	select {
	case err := <-closeDone:
		t.Fatalf("Relay.Close returned before second copy goroutine unwound (err=%v)", err)
	case <-time.After(50 * time.Millisecond):
	}

	close(up.releaseRead)

	select {
	case err := <-closeDone:
		if err != nil {
			t.Fatalf("Relay.Close failed: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Relay.Close after releasing upstream Read")
	}

	select {
	case <-up.readExited:
	default:
		t.Fatal("expected upstream Read goroutine to have exited before Relay.Close returned")
	}
}

func TestServeConnCancelsUpstreamDialOnRelayClose(t *testing.T) {
	dir := shortDir(t)
	sock := filepath.Join(dir, "r.sock")

	dialEntered := make(chan struct{})
	dialErrCh := make(chan error, 1)
	unblockDial := make(chan struct{})
	t.Cleanup(func() { close(unblockDial) })

	relay, _, err := Start(Config{
		extID:      "ext.dialcancel",
		socketPath: sock,
		auth:       NewAuthority(),
		pool:       NewPool(GlobalConns),
		target: func(ctx context.Context) (net.Conn, error) {
			close(dialEntered)
			select {
			case <-ctx.Done():
				dialErrCh <- ctx.Err()
				return nil, ctx.Err()
			case <-unblockDial:
				err := errors.New("test aborted dial")
				dialErrCh <- err
				return nil, err
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	client := dialRelay(t, sock)
	defer client.Close()

	select {
	case <-dialEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for upstream dial to start")
	}

	closeDone := make(chan error, 1)
	go func() {
		closeDone <- relay.Close()
	}()

	select {
	case err := <-closeDone:
		if err != nil {
			t.Fatalf("Relay.Close failed: %v", err)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("Relay.Close blocked on in-flight upstream dial instead of canceling dial context")
	}

	select {
	case dialErr := <-dialErrCh:
		if !errors.Is(dialErr, context.Canceled) {
			t.Fatalf("dial ctx error = %v, want context.Canceled", dialErr)
		}
	case <-time.After(time.Second):
		t.Fatal("missing dial error")
	}
}

func TestServeConnUnblocksWhenBothPipesBlockedOnUpstream(t *testing.T) {
	dir := shortDir(t)
	sock := filepath.Join(dir, "r.sock")

	upRaw, upPeer := net.Pipe()
	t.Cleanup(func() {
		_ = upRaw.Close()
		_ = upPeer.Close()
	})
	up := newBlockingUpstreamConn(upRaw)
	t.Cleanup(func() { _ = up.Close() })

	relay, _, err := Start(Config{
		extID:      "ext.bothblocked",
		socketPath: sock,
		auth:       NewAuthority(),
		pool:       NewPool(GlobalConns),
		target: func(ctx context.Context) (net.Conn, error) {
			return up, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	client := dialRelay(t, sock)
	defer client.Close()

	if _, err := client.Write([]byte("x")); err != nil {
		t.Fatalf("client write failed: %v", err)
	}

	select {
	case <-up.readEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for upstream Read")
	}
	select {
	case <-up.writeEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for upstream Write")
	}

	closeDone := make(chan error, 1)
	go func() {
		closeDone <- relay.Close()
	}()

	select {
	case err := <-closeDone:
		if err != nil {
			t.Fatalf("Relay.Close failed: %v", err)
		}
	case <-time.After(1 * time.Second):
		_ = up.Close()
		<-closeDone
		t.Fatal("Relay.Close deadlocked when both copy goroutines were blocked on upstream conn")
	}
}
