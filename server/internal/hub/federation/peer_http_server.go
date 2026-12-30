package federation

import (
	"context"
	"errors"
	"net"
	"net/http"
	"time"
)

// IncomingPeerLinkKey is the request context value carrying the authenticated
// peer link that delivered a request on the internal peer HTTP listener.
type IncomingPeerLinkKey struct{}

// IncomingLinkFromRequest returns the authenticated peer link that delivered
// r on the internal peer HTTP listener, if any.
func IncomingLinkFromRequest(r *http.Request) *Link {
	l, _ := r.Context().Value(IncomingPeerLinkKey{}).(*peerLink)
	return l
}

type incomingPeerConn struct {
	net.Conn
	link *peerLink
}

// StartPeerHTTPServer serves streams other hubs open on this hub. The handler
// is the root's peer-facing HTTP entry; federation owns the listener and
// connection lifecycle.
func (p *peer) StartPeerHTTPServer(ctx context.Context, handler http.Handler) {
	p.peerServerMu.Lock()
	defer p.peerServerMu.Unlock()
	if p.peerServer != nil {
		return
	}
	ln := &chanListener{ch: make(chan net.Conn), done: make(chan struct{})}
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 30 * time.Second,
		IdleTimeout:       2 * time.Minute,
		BaseContext: func(net.Listener) context.Context {
			return context.WithoutCancel(ctx)
		},
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			return context.WithValue(ctx, IncomingPeerLinkKey{}, c.(incomingPeerConn).link)
		},
	}
	server := &peerHTTPServer{ln: ln, srv: srv}
	p.peerServer = server
	context.AfterFunc(ctx, func() { _ = srv.Close() })
	go func() { _ = srv.Serve(ln) }()
}

type peerHTTPServer struct {
	ln  *chanListener
	srv *http.Server
}

// AcceptPeerStream takes a stream the other hub opened: one connection to this
// hub's peer server.
func (p *peer) AcceptPeerStream(l *Link, id string) error {
	p.peerServerMu.Lock()
	ps := p.peerServer
	p.peerServerMu.Unlock()
	if ps == nil {
		return errors.New("not serving other hubs")
	}
	if err := l.Mux.Open(id); err != nil {
		return err
	}
	mine, theirs := net.Pipe()
	l.Mux.Start(id, theirs)
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case ps.ln.ch <- incomingPeerConn{mine, l}:
		return nil
	case <-ps.ln.done:
	case <-l.Ctx.Done():
	case <-timer.C:
	}
	_ = mine.Close()
	return errors.New("not serving other hubs")
}
