package db

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"
	"pgregory.net/rapid"
)

type fakeShareHoldServer struct {
	ln          net.Listener
	url         string
	mu          sync.Mutex
	cond        *sync.Cond
	conns       map[net.Conn]struct{}
	activeLocks atomic.Int32
	totalDials  atomic.Int32

	// Optional hooks for deterministic race reproduction.
	blockPingOnce   atomic.Bool
	pingEntered     chan struct{}
	releasePing     chan struct{}
	failNextPing    atomic.Bool
	blockLockOnce   atomic.Bool
	lockEntered     chan struct{}
	releaseLock     chan struct{}
	dropOnNextQuery atomic.Bool
}

func newFakeShareHoldServer(t testing.TB) *fakeShareHoldServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	s := &fakeShareHoldServer{
		ln:          ln,
		url:         fmt.Sprintf("postgres://test@%s/persona?sslmode=disable&default_query_exec_mode=simple_protocol", ln.Addr().String()),
		conns:       make(map[net.Conn]struct{}),
		pingEntered: make(chan struct{}, 4),
		releasePing: make(chan struct{}),
		lockEntered: make(chan struct{}, 4),
		releaseLock: make(chan struct{}),
	}
	s.cond = sync.NewCond(&s.mu)
	go s.acceptLoop()
	t.Cleanup(func() {
		_ = ln.Close()
		s.closeAllConns()
	})
	return s
}

func (s *fakeShareHoldServer) closeAllConns() {
	s.mu.Lock()
	list := make([]net.Conn, 0, len(s.conns))
	for c := range s.conns {
		list = append(list, c)
	}
	s.mu.Unlock()
	for _, c := range list {
		_ = c.Close()
	}
}

func (s *fakeShareHoldServer) activeConnCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.conns)
}

func (s *fakeShareHoldServer) acceptLoop() {
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.totalDials.Add(1)
		s.mu.Lock()
		s.conns[conn] = struct{}{}
		s.mu.Unlock()
		go s.serveConn(conn)
	}
}

func (s *fakeShareHoldServer) serveConn(conn net.Conn) {
	heldLock := false
	defer func() {
		if heldLock {
			s.activeLocks.Add(-1)
		}
		s.mu.Lock()
		delete(s.conns, conn)
		s.cond.Broadcast()
		s.mu.Unlock()
		_ = conn.Close()
	}()

	backend := pgproto3.NewBackend(conn, conn)
	msg, err := backend.ReceiveStartupMessage()
	if err != nil {
		return
	}
	if _, ok := msg.(*pgproto3.StartupMessage); !ok {
		return
	}
	backend.Send(&pgproto3.AuthenticationOk{})
	backend.Send(&pgproto3.ParameterStatus{Name: "standard_conforming_strings", Value: "on"})
	backend.Send(&pgproto3.ParameterStatus{Name: "client_encoding", Value: "UTF8"})
	backend.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
	if backend.Flush() != nil {
		return
	}

	for {
		msg, err := backend.Receive()
		if err != nil {
			return
		}
		switch m := msg.(type) {
		case *pgproto3.Terminate:
			return
		case *pgproto3.Sync:
			if s.blockPingOnce.CompareAndSwap(true, false) {
				select {
				case s.pingEntered <- struct{}{}:
				default:
				}
				<-s.releasePing
			}
			if s.failNextPing.CompareAndSwap(true, false) {
				return
			}
			backend.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
			if backend.Flush() != nil {
				return
			}
		case *pgproto3.Query:
			if s.dropOnNextQuery.CompareAndSwap(true, false) {
				return
			}
			q := strings.TrimSpace(m.String)
			if q == "" || q == ";" || strings.HasPrefix(q, "--") {
				if s.blockPingOnce.CompareAndSwap(true, false) {
					select {
					case s.pingEntered <- struct{}{}:
					default:
					}
					<-s.releasePing
				}
				if s.failNextPing.CompareAndSwap(true, false) {
					return
				}
				backend.Send(&pgproto3.EmptyQueryResponse{})
				backend.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
				if backend.Flush() != nil {
					return
				}
				continue
			}
			if strings.Contains(q, "pg_advisory_lock_shared") {
				if s.blockLockOnce.CompareAndSwap(true, false) {
					select {
					case s.lockEntered <- struct{}{}:
					default:
					}
					<-s.releaseLock
				}
				if !heldLock {
					heldLock = true
					s.activeLocks.Add(1)
				}
				backend.Send(&pgproto3.CommandComplete{CommandTag: []byte("SELECT 1")})
				backend.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
				if backend.Flush() != nil {
					return
				}
				continue
			}
			backend.Send(&pgproto3.CommandComplete{CommandTag: []byte("SELECT 0")})
			backend.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
			if backend.Flush() != nil {
				return
			}
		}
	}
}

func waitForZeroLocks(t testing.TB, srv *fakeShareHoldServer) {
	t.Helper()
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		srv.mu.Lock()
		for len(srv.conns) > 0 || srv.activeLocks.Load() > 0 {
			select {
			case <-stop:
				srv.mu.Unlock()
				return
			default:
			}
			srv.cond.Wait()
		}
		srv.mu.Unlock()
	}()
	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
		close(stop)
		srv.mu.Lock()
		srv.cond.Broadcast()
		srv.mu.Unlock()
		<-done
	}
}

func TestShareHoldReleaseDuringInFlightCheckDoesNotLeakAdvisoryLock(t *testing.T) {
	srv := newFakeShareHoldServer(t)
	ctx := context.Background()

	hold, err := HoldManagerShare(ctx, srv.url)
	if err != nil {
		t.Fatalf("HoldManagerShare: %v", err)
	}
	if got := srv.activeLocks.Load(); got != 1 {
		t.Fatalf("activeLocks after HoldManagerShare = %d, want 1", got)
	}

	// Block the next Ping inside Check so Release races with an in-flight Check.
	srv.blockPingOnce.Store(true)
	checkDone := make(chan error, 1)
	go func() {
		checkDone <- hold.Check(ctx)
	}()

	select {
	case <-srv.pingEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("Check did not reach Ping")
	}

	releaseDone := make(chan struct{})
	go func() {
		hold.Release()
		close(releaseDone)
	}()

	close(srv.releasePing)

	select {
	case err := <-checkDone:
		if !errors.Is(err, ErrShareHoldReleased) {
			t.Fatalf("Check during Release = %v, want ErrShareHoldReleased", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Check did not return after Release")
	}
	select {
	case <-releaseDone:
	case <-time.After(3 * time.Second):
		t.Fatal("Release did not return")
	}

	waitForZeroLocks(t, srv)
	if got := srv.activeLocks.Load(); got != 0 {
		t.Fatalf("leaked advisory locks after Release = %d, want 0 (dials=%d)", got, srv.totalDials.Load())
	}
	if err := hold.Check(ctx); !errors.Is(err, ErrShareHoldReleased) {
		t.Fatalf("Check after Release = %v, want ErrShareHoldReleased", err)
	}
}

func TestShareHoldConcurrentCheckReconnectDoesNotLeakConnection(t *testing.T) {
	srv := newFakeShareHoldServer(t)
	ctx := context.Background()

	hold, err := HoldManagerShare(ctx, srv.url)
	if err != nil {
		t.Fatalf("HoldManagerShare: %v", err)
	}
	defer hold.Release()

	// Drop the active session so Check must reconnect.
	srv.closeAllConns()
	srv.blockLockOnce.Store(true)

	errCh := make(chan error, 2)
	go func() { errCh <- hold.Check(ctx) }()

	select {
	case <-srv.lockEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("first Check did not reach advisory lock reconnect")
	}

	go func() { errCh <- hold.Check(ctx) }()
	close(srv.releaseLock)

	for range 2 {
		select {
		case err := <-errCh:
			if err != nil {
				t.Fatalf("concurrent Check error: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("concurrent Check timed out")
		}
	}

	if got := srv.activeLocks.Load(); got != 1 {
		t.Fatalf("activeLocks after concurrent reconnect = %d, want 1", got)
	}
}

func TestRapidShareHoldLifecycleInvariants(t *testing.T) {
	srv := newFakeShareHoldServer(t)
	rapid.Check(t, func(rt *rapid.T) {
		ctx := context.Background()
		hold, err := HoldManagerShare(ctx, srv.url)
		if err != nil {
			rt.Fatalf("HoldManagerShare: %v", err)
		}
		released := false
		defer func() {
			if !released {
				hold.Release()
			}
		}()

		steps := rapid.IntRange(2, 12).Draw(rt, "steps")
		for range steps {
			action := rapid.IntRange(0, 3).Draw(rt, "action")
			switch action {
			case 0:
				err := hold.Check(ctx)
				if released {
					if !errors.Is(err, ErrShareHoldReleased) {
						rt.Fatalf("Check after Release = %v, want ErrShareHoldReleased", err)
					}
				} else if err != nil {
					rt.Fatalf("Check while live = %v", err)
				}
			case 1:
				if !released {
					srv.closeAllConns()
					if err := hold.Check(ctx); err != nil {
						rt.Fatalf("Check reconnect = %v", err)
					}
					if got := srv.activeLocks.Load(); got != 1 {
						rt.Fatalf("activeLocks after reconnect = %d, want 1", got)
					}
				}
			case 2:
				if !released {
					var wg sync.WaitGroup
					wg.Add(2)
					errs := make([]error, 2)
					for i := range 2 {
						go func(idx int) {
							defer wg.Done()
							errs[idx] = hold.Check(ctx)
						}(i)
					}
					wg.Wait()
					for i, err := range errs {
						if err != nil {
							rt.Fatalf("parallel Check[%d] = %v", i, err)
						}
					}
					if got := srv.activeLocks.Load(); got != 1 {
						rt.Fatalf("activeLocks after parallel Check = %d, want 1", got)
					}
				}
			case 3:
				hold.Release()
				released = true
			}
		}
		hold.Release()
		released = true
		waitForZeroLocks(t, srv)
		if got := srv.activeLocks.Load(); got != 0 {
			rt.Fatalf("activeLocks after Release = %d, want 0", got)
		}
	})
}
