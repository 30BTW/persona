package hub

import (
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"maps"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/link"
)

// Authenticated peer streams carry node upgrades and member HTTP requests toward their destination.
const (
	hdrPeerTTL    = "X-Persona-Peer-Ttl"
	hdrPeerSource = "X-Persona-Peer-Source" // a forwarded app request: "<lan|public> <client address> <tls|plain>"
	hdrPeerNode   = "X-Persona-Peer-Node"   // a node stream: "<hub_id>/<machine id>", asked by hdrPeerFrom
	hdrPeerTunnel = "X-Persona-Peer-Tunnel" // a raw-TLS Persona Link tunnel: "<primary hub_id>", asked by hdrPeerFrom
	hdrPeerClient = "X-Persona-Peer-Client" // the observed client IP for a tunneled Persona Link connection
	hdrPeerFrom   = "X-Persona-Peer-From"
)

type meshTTLKey struct{}
type incomingPeerKey struct{}

// Only acceptPeerStream can put a connection on the peer listener.
type incomingPeerConn struct {
	net.Conn
	link *peerLink
}

// forwardedKey marks a request a member passed on: the source it judged (ingress.go reads it).
type forwardedKey struct{}

type forwardedSource struct {
	src source
	ip  netip.Addr
	tls bool
}

func forwardedOf(r *http.Request) (forwardedSource, bool) {
	f, ok := r.Context().Value(forwardedKey{}).(forwardedSource)
	return f, ok
}

// peerServer serves the streams other hubs open: each is one HTTP connection to this hub.
type peerServer struct{ ln *chanListener }

type chanListener struct {
	ch   chan net.Conn
	done chan struct{}
	once sync.Once
}

func (l *chanListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *chanListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

func (l *chanListener) Addr() net.Addr { return pipeAddr{} }

type pipeAddr struct{}

func (pipeAddr) Network() string { return "pipe" }
func (pipeAddr) String() string  { return "peer" }

func (h *Hub) startPeerServer(ctx context.Context) {
	ms := &h.mesh
	ms.mu.Lock()
	if ms.server != nil {
		ms.mu.Unlock()
		return
	}
	ps := &peerServer{ln: &chanListener{ch: make(chan net.Conn), done: make(chan struct{})}}
	srv := &http.Server{Handler: http.HandlerFunc(h.servePeerHTTP), ReadHeaderTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute,
		BaseContext: func(net.Listener) context.Context { return context.WithoutCancel(ctx) },
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			return context.WithValue(ctx, incomingPeerKey{}, c.(incomingPeerConn).link)
		}}
	ms.server = ps
	ms.mu.Unlock()
	context.AfterFunc(ctx, func() { _ = srv.Close() })
	go srv.Serve(ps.ln)
}

// acceptPeerStream takes a stream the other hub opened: one connection to this hub's peer server.
func (h *Hub) acceptPeerStream(l *peerLink, id string) error {
	ms := &h.mesh
	ms.mu.Lock()
	ps := ms.server
	ms.mu.Unlock()
	if ps == nil {
		return errors.New("not serving other hubs")
	}
	if err := l.mux.Open(id); err != nil {
		return err
	}
	mine, theirs := net.Pipe()
	l.mux.Start(id, theirs)
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case ps.ln.ch <- incomingPeerConn{mine, l}:
		return nil
	case <-ps.ln.done:
	case <-l.ctx.Done():
	case <-timer.C:
	}
	_ = mine.Close()
	return errors.New("not serving other hubs")
}

// dialStream opens a stream to the other hub's peer server.
func (l *peerLink) dialStream(ctx context.Context) (net.Conn, error) {
	side := "a"
	if l.dialer == l.h.hubID() {
		side = "d"
	}
	id := side + strconv.FormatInt(l.streamN.Add(1), 10) + "_" + randomHex(4)
	if err := l.mux.Open(id); err != nil {
		return nil, err
	}
	if _, err := buswire.Call(ctx, l.rpc, peerStreamMethod, peerStreamOpen{ID: id}); err != nil {
		l.mux.Abort(id, err)
		return nil, err
	}
	mine, theirs := net.Pipe()
	l.mux.Start(id, theirs)
	return mine, nil
}

type peerCopyPool struct{ pool sync.Pool }

var peerCopyBuffers = peerCopyPool{pool: sync.Pool{New: func() any { return new([32 << 10]byte) }}}

func (p *peerCopyPool) Get() []byte  { return p.pool.Get().(*[32 << 10]byte)[:] }
func (p *peerCopyPool) Put(b []byte) { p.pool.Put((*[32 << 10]byte)(b)) }

// Proxy HTTP/1.1 over streams opened on this link.
func (h *Hub) setupPeerHTTP(l *peerLink) {
	l.transport = &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return l.dialStream(ctx)
		},
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     90 * time.Second,
		DisableCompression:  true,
	}
	l.proxy = &httputil.ReverseProxy{
		BufferPool: &peerCopyBuffers,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme, pr.Out.URL.Host, pr.Out.Host = "http", "peer", "peer"
			compat.SetHeader(pr.Out.Header, hdrPeerTTL, strconv.Itoa(meshTTLOf(pr.In.Context())-1))
			pr.Out.Header.Del("X-Forwarded-For")
		},
		Transport:     l.transport,
		FlushInterval: -1,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if r.Context().Err() != nil {
				return
			}
			if strings.HasPrefix(r.URL.Path, publicSharePrefix) {
				shareHeaders(w)
				shareNotFound(w)
				return
			}
			if isPublicArtifactStateRoute(r.URL.Path) {
				h.artifactStateUnavailable(w, r) // the page retries; a 404 would say the page is gone
				return
			}
			if isPublicArtifactRoute(r.URL.Path) {
				artifactNotFound(w, r)
				return
			}
			if isArtifactAPIRoute(r.URL.Path) {
				h.artifactErr(w, r, http.StatusServiceUnavailable, "unavailable", "artifacts.unavailable")
				return
			}
			writeCode(w, http.StatusBadGateway, "hub_unreachable", i18n.T(h.requestLang(r), "hub-peer_http.forward_failed", i18n.Args{"err": err.Error()}), nil)
		},
	}
}

func (h *Hub) meshLoopError(w http.ResponseWriter, r *http.Request) {
	writeCode(w, http.StatusLoopDetected, "mesh_loop", i18n.T(h.requestLang(r), "hub-peer_http.loop"), nil)
}

func meshTTLOf(ctx context.Context) int {
	if n, ok := ctx.Value(meshTTLKey{}).(int); ok {
		return n
	}
	return meshTTL
}

// Only the authenticated peer listener accepts these forwarding headers.
func (h *Hub) servePeerHTTP(w http.ResponseWriter, r *http.Request) {
	for _, header := range [...]string{hdrPeerTTL, hdrPeerSource, hdrPeerNode, hdrPeerTunnel, hdrPeerClient, hdrPeerFrom, hdrPeerLocal, hdrPeerAuth} {
		if compat.HeaderConflict(r.Header, header) {
			writeErr(w, http.StatusBadRequest, errors.New("conflicting peer headers"))
			return
		}
	}
	incoming, _ := r.Context().Value(incomingPeerKey{}).(*peerLink)
	if incoming != nil && !h.activePeer(incoming) {
		writeErr(w, http.StatusForbidden, errLinkUnpaired)
		return
	}
	ttl, err := strconv.Atoi(compat.Header(r.Header, hdrPeerTTL))
	if err != nil || ttl <= 0 || ttl > meshTTL {
		h.meshLoopError(w, r)
		return
	}
	r = r.WithContext(context.WithValue(r.Context(), meshTTLKey{}, ttl))
	if target := compat.Header(r.Header, hdrPeerNode); target != "" {
		// Reject a node stream that has returned to its opener, including requests from legacy members.
		if compat.Header(r.Header, hdrPeerFrom) == h.hubID() {
			h.meshLoopError(w, r)
			return
		}
		hub, mid, _ := strings.Cut(target, "/")
		if hub != h.hubID() {
			if !h.meshForwardTo(w, r, hub) {
				writeCode(w, http.StatusServiceUnavailable, "hub_unreachable", i18n.T(h.requestLang(r), "hub-peer_http.unreachable"), nil)
			}
			return
		}
		h.serveNodeOpen(w, r, compat.Header(r.Header, hdrPeerFrom), mid)
		return
	}
	if target := compat.Header(r.Header, hdrPeerTunnel); target != "" {
		if compat.Header(r.Header, hdrPeerFrom) == h.hubID() {
			h.meshLoopError(w, r)
			return
		}
		if target != h.hubID() {
			if !h.meshForwardTo(w, r, target) {
				writeCode(w, http.StatusServiceUnavailable, "hub_unreachable", i18n.T(h.requestLang(r), "hub-peer_http.unreachable"), nil)
			}
			return
		}
		h.serveTunnelOpen(w, r, compat.Header(r.Header, hdrPeerFrom))
		return
	}
	fs, ok := parseForwardedSource(compat.Header(r.Header, hdrPeerSource))
	if !ok || !strings.HasPrefix(r.URL.Path, "/api/") {
		writeErr(w, http.StatusBadRequest, errors.New("not a request another hub may pass on"))
		return
	}
	if !h.isCenter() {
		compat.DelHeader(r.Header, hdrPeerLocal)
		compat.DelHeader(r.Header, hdrPeerAuth)
		h.forwardToCenter(w, r) // on the way to the center
		return
	}
	api, _ := h.mesh.centerAPI.Load().(http.Handler)
	if api == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("not serving yet"))
		return
	}
	localHub := compat.Header(r.Header, hdrPeerLocal)
	compat.DelHeader(r.Header, hdrPeerSource)
	compat.DelHeader(r.Header, hdrPeerTTL)
	compat.DelHeader(r.Header, hdrPeerLocal)
	compat.DelHeader(r.Header, hdrPeerAuth)
	r.RemoteAddr = net.JoinHostPort(fs.ip.String(), "0")
	if fs.tls {
		r.TLS = &tls.ConnectionState{HandshakeComplete: true} // it reached the member over TLS
	}
	r = r.WithContext(context.WithValue(r.Context(), forwardedKey{}, fs))
	if localHub != "" && fs.src == sourceLAN && incoming != nil && localHub == incoming.hubID && r.Header.Get("Authorization") == "" {
		if rec := h.recordOf(localHub); rec != nil && rec.Center == h.hubID() {
			r = r.WithContext(context.WithValue(r.Context(), forwardedLocalKey{}, true))
		}
	}
	verdict := &peerAuthVerdict{}
	r = r.WithContext(context.WithValue(r.Context(), peerAuthVerdictKey{}, verdict))
	h.privateNetworkOnly(api).ServeHTTP(&peerAuthWriter{ResponseWriter: w, verdict: verdict}, r)
}

func parseForwardedSource(v string) (forwardedSource, bool) {
	f := strings.Fields(v)
	if len(f) != 3 || f[2] != "tls" && f[2] != "plain" {
		return forwardedSource{}, false
	}
	if f[0] != "lan" && f[0] != "public" {
		return forwardedSource{}, false
	}
	ip, err := netip.ParseAddr(f[1])
	if err != nil {
		return forwardedSource{}, false
	}
	src := sourceLAN
	if f[0] == "public" {
		src = sourcePublic
	}
	return forwardedSource{src: src, ip: ip, tls: f[2] == "tls"}, true
}

// meshForwardTo passes the request on toward hub `to`; false (nothing written) when there is no way there.
func (h *Hub) meshForwardTo(w http.ResponseWriter, r *http.Request, to string) bool {
	l := h.nextLink(to)
	if l == nil || l.proxy == nil {
		return false
	}
	from, _ := r.Context().Value(incomingPeerKey{}).(*peerLink)
	if meshTTLOf(r.Context()) <= 1 || from != nil && from.hubID == l.hubID {
		h.meshLoopError(w, r)
		return true
	}
	// Go's HTTP/1 server would close the body as the answer starts, while the proxy may still read it:
	// docs/lessons/server.md, "A reverse proxy behind an HTTP/1 server enables full duplex".
	_ = http.NewResponseController(w).EnableFullDuplex()
	l.proxy.ServeHTTP(w, r)
	return true
}

// Members serve health, administration, mesh links, and their own machine pairing endpoints.
func (h *Hub) servedByMember(r *http.Request) bool {
	switch r.URL.Path {
	case "/api/v1/health", "/api/v1/ready", "/api/v1/health/deep", link.Path, link.StreamPath, peerPath, peerPairPath, "/api/v1/auth/pair-codes":
		return true
	case "/api/v1/auth/tokens":
		// A persona-link trading this hub's code for its credential (a code made for one of its link machines).
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if strings.HasPrefix(tok, "jp_") && h.store != nil {
			pt, err := h.store.PairTokenByHash(r.Context(), hashToken(tok))
			return err == nil && pt != nil && pt.MachineID != ""
		}
		return false
	}
	return strings.HasPrefix(r.URL.Path, "/api/v1/admin/")
}

// Pass the observed source to the primary and charge public authentication failures at ingress.
func (h *Hub) memberForward(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !h.isMember() || h.servedByMember(r) {
			next.ServeHTTP(w, r)
			return
		}
		if h.isWebBundleOwnerRoute(r) {
			refuseWebBundleOwner(w)
			return
		}
		if isShareClaimRoute(r) {
			h.shareTransportError(w, r, http.StatusConflict, "member_hub")
			return
		}
		public := h.sourceOf(r) == sourcePublic
		kind := "lan"
		if public {
			kind = "public"
			if retry := h.devtok.failures.retry(authSourceKey(r), time.Now(), h.cfg.Security); retry > 0 {
				retryAfter(w, retry)
				h.securityError(w, r, http.StatusTooManyRequests, "rate_limited", 0)
				return
			}
		}
		ip := remoteIP(r)
		if !ip.IsValid() {
			ip = netip.IPv4Unspecified()
		}
		tlsWord := "plain"
		if r.TLS != nil {
			tlsWord = "tls"
		}
		ctx, cancel := context.WithCancel(r.Context())
		ms := &h.mesh
		ms.mu.Lock()
		meshPut(&ms.proxied, &cancel, struct{}{})
		ms.mu.Unlock()
		defer func() {
			ms.mu.Lock()
			delete(ms.proxied, &cancel)
			ms.mu.Unlock()
			cancel()
		}()
		forward := r.WithContext(ctx)
		// Replace whole header entries before any proxy sees them. The proxy clones their values before writing.
		forward.Header = maps.Clone(r.Header)
		compat.DelHeader(forward.Header, hdrPeerNode)
		compat.DelHeader(forward.Header, hdrPeerTunnel)
		compat.DelHeader(forward.Header, hdrPeerClient)
		compat.DelHeader(forward.Header, hdrPeerFrom)
		compat.DelHeader(forward.Header, hdrPeerLocal)
		compat.DelHeader(forward.Header, hdrPeerAuth)
		compat.SetHeader(forward.Header, hdrPeerSource, kind+" "+ip.Unmap().String()+" "+tlsWord)
		if h.fromThisMachine(r) {
			// The primary can verify this member's mesh identity. The member keeps its own master token local.
			compat.SetHeader(forward.Header, hdrPeerLocal, h.hubID())
			forward.Header.Del("Authorization")
		}
		tok := requestToken(r)
		cw := &codeWriter{
			ResponseWriter: w,
			onPeerAuth: func(p principal) {
				h.cachePeerAuth(tok, p)
			},
		}
		if extID, leaf, ok := isVoiceExtensionPath(r.URL.Path); ok {
			h.serveMemberVoiceRoute(cw, r, forward, next, extID, leaf)
		} else if key, ok := isExtensionListRequest(r); ok {
			h.serveMemberExtensionList(cw, r, forward, key)
		} else {
			h.forwardToCenter(cw, forward)
		}
		// A published page's routes answer 401 to visitors with an ended sign-in: that is no device-token guess.
		if public && cw.code == http.StatusUnauthorized && !isPublicArtifactRoute(r.URL.Path) {
			h.devtok.failures.fail(authSourceKey(r), time.Now(), h.cfg.Security)
		}
	})
}

// forwardToCenter passes a request on toward the center, or answers 503 center_unreachable.
func (h *Hub) forwardToCenter(w http.ResponseWriter, r *http.Request) {
	c := h.centerID()
	if h.meshForwardTo(w, r, c) {
		return
	}
	if strings.HasPrefix(r.URL.Path, publicSharePrefix) {
		shareHeaders(w)
		shareNotFound(w)
		return
	}
	if isPublicArtifactStateRoute(r.URL.Path) {
		h.artifactStateUnavailable(w, r)
		return
	}
	if isPublicArtifactRoute(r.URL.Path) {
		artifactNotFound(w, r)
		return
	}
	if isArtifactAPIRoute(r.URL.Path) {
		h.artifactErr(w, r, http.StatusServiceUnavailable, "unavailable", "artifacts.unavailable")
		return
	}
	name := cmp.Or(h.hubNameOf(c), shortID(c))
	writeCode(w, http.StatusServiceUnavailable, "center_unreachable", i18n.T(h.requestLang(r), "hub-peer_http.center_unreachable", i18n.Args{"name": name}),
		map[string]any{"center": map[string]any{"hub_id": c, "name": name}})
}

func isArtifactAPIRoute(path string) bool {
	return path == "/api/v1/artifacts" ||
		strings.HasPrefix(path, "/api/v1/artifacts/") ||
		path == "/api/v1/artifact-drafts" ||
		strings.HasPrefix(path, "/api/v1/artifact-drafts/")
}

func isPublicArtifactRoute(path string) bool {
	return strings.HasPrefix(path, publicArtifactSitePrefix) ||
		strings.HasPrefix(path, publicArtifactPreviewPrefix)
}

// isPublicArtifactStateRoute is a page's (or preview's) __state route as the dispatcher passes it on.
func isPublicArtifactStateRoute(path string) bool {
	rest, ok := strings.CutPrefix(path, publicArtifactSitePrefix)
	if !ok {
		rest, ok = strings.CutPrefix(path, publicArtifactPreviewPrefix)
	}
	_, rel, _ := strings.Cut(rest, "/")
	return ok && strings.HasPrefix(rel, "__state/")
}

// codeWriter remembers the status written (and lets WebSocket upgrades through), stripping the peer-only auth
// verdict header before any response reaches a client.
type codeWriter struct {
	http.ResponseWriter
	code       int
	onPeerAuth func(principal)
}

func (c *codeWriter) WriteHeader(code int) {
	if raw := c.Header().Get(hdrPeerAuth); raw != "" {
		c.Header().Del(hdrPeerAuth)
		if c.onPeerAuth != nil {
			if p, ok := decodePeerAuth(raw); ok {
				c.onPeerAuth(p)
			}
		}
	}
	if c.code == 0 {
		c.code = code
	}
	c.ResponseWriter.WriteHeader(code)
}

func (c *codeWriter) Write(b []byte) (int, error) {
	if c.code == 0 {
		c.WriteHeader(http.StatusOK)
	}
	return c.ResponseWriter.Write(b)
}

func (c *codeWriter) Unwrap() http.ResponseWriter { return c.ResponseWriter }

// ResponseController follows Unwrap to flush the underlying stream.
func (c *codeWriter) Flush() { _ = http.NewResponseController(c.ResponseWriter).Flush() }

// dropProxiedApps cuts every request this hub is passing on (the center changed).
func (h *Hub) dropProxiedApps() {
	ms := &h.mesh
	ms.mu.Lock()
	proxied := ms.proxied
	ms.proxied = nil
	ms.mu.Unlock()
	for cancel := range proxied {
		(*cancel)()
	}
}
