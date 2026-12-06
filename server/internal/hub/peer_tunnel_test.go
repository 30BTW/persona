package hub

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/proxyproto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

// tunnelTestCerts generates a test root CA and a CA-signed ECDSA P-256 leaf certificate for 127.0.0.1 / localhost.
type tunnelTestCerts struct {
	rootPool *x509.CertPool
	certFile string
	keyFile  string
	cert     tls.Certificate
}

func makeTunnelTestCerts(t *testing.T, cn string) tunnelTestCerts {
	t.Helper()
	now := time.Now()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Persona Test CA " + cn},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}

	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leafTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(2),
		Subject:               pkix.Name{CommonName: cn},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              []string{"localhost"},
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certPEM := append(
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER}),
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})...,
	)
	keyDER, err := x509.MarshalPKCS8PrivateKey(leafKey)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	certFile := filepath.Join(dir, "server.crt")
	keyFile := filepath.Join(dir, "server.key")
	if err := os.WriteFile(certFile, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(caCert)
	return tunnelTestCerts{rootPool: pool, certFile: certFile, keyFile: keyFile, cert: cert}
}

// startL4ProxyV2Forwarder simulates a layer-4 forwarder that prepends PROXY protocol v2 with a public client IP
// and relays raw TCP bytes to target without terminating TLS. If observer is non-nil, every raw relayed byte is copied to it.
func startL4ProxyV2Forwarder(t *testing.T, target string, clientIP netip.Addr, observer io.Writer) (addr string, closeFn func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	conns := map[net.Conn]struct{}{}
	track := func(c net.Conn) {
		mu.Lock()
		conns[c] = struct{}{}
		mu.Unlock()
	}
	untrack := func(c net.Conn) {
		mu.Lock()
		delete(conns, c)
		mu.Unlock()
	}
	go func() {
		for {
			in, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func(in net.Conn) {
				defer wg.Done()
				track(in)
				defer func() {
					untrack(in)
					_ = in.Close()
				}()
				out, err := net.DialTimeout("tcp", target, 5*time.Second)
				if err != nil {
					return
				}
				track(out)
				defer func() {
					untrack(out)
					_ = out.Close()
				}()
				srcPort := uint16(40000)
				if ta, ok := in.RemoteAddr().(*net.TCPAddr); ok && ta.Port > 0 && ta.Port <= 65535 {
					srcPort = uint16(ta.Port)
				}
				dstAP := netip.MustParseAddrPort("127.0.0.1:443")
				if ta, ok := out.RemoteAddr().(*net.TCPAddr); ok {
					if ip, ok := netip.AddrFromSlice(ta.IP); ok {
						dstAP = netip.AddrPortFrom(ip.Unmap(), uint16(ta.Port))
					}
				}
				hdr := proxyproto.AppendV2(nil, netip.AddrPortFrom(clientIP, srcPort), dstAP)
				if _, err := out.Write(hdr); err != nil {
					return
				}
				var wIn io.Writer = out
				var wOut io.Writer = in
				if observer != nil {
					wIn = io.MultiWriter(out, observer)
					wOut = io.MultiWriter(in, observer)
				}
				done := make(chan struct{}, 2)
				go func() { _, _ = io.Copy(wIn, in); done <- struct{}{} }()
				go func() { _, _ = io.Copy(wOut, out); done <- struct{}{} }()
				<-done
				_ = in.Close()
				_ = out.Close()
				<-done
			}(in)
		}
	}()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			_ = ln.Close()
			mu.Lock()
			for c := range conns {
				_ = c.Close()
			}
			mu.Unlock()
			wg.Wait()
		})
	}
	t.Cleanup(stop)
	return ln.Addr().String(), stop
}

type realTunnelHub struct {
	h          *Hub
	plainAddr  string
	tlsAddr    string
	l4Addr     string
	dir        string
	cancel     context.CancelFunc
	serveDone  chan error
	certs      tunnelTestCerts
	stopL4     func()
	byteTap    *syncBuffer
	adminToken string
}

type realTunnelHubOpts struct {
	id            string
	name          string
	store         Store
	certs         *tunnelTestCerts // non-nil: use CA-signed cert + L4 PROXY v2 forwarder
	sharingOrigin string
	unreachable   bool // primary in private network: advertise unreachable endpoint so entry cannot dial it
	tapL4Bytes    bool
}

func startRealTunnelHub(t *testing.T, opts realTunnelHubOpts) *realTunnelHub {
	t.Helper()
	dir := t.TempDir()
	cfg := defaultConfig()
	cfg.dir = dir
	cfg.Name = opts.name
	cfg.Machines = []MachineConfig{}
	cfg.Token = "tok-" + randomHex(12)
	cfg.Listen = "127.0.0.1:0"
	cfg.Public.TLSListen = "127.0.0.1:0"
	off := false
	cfg.Mesh.Discovery = &off
	cfg.Mesh.PathSwitchSeconds = 1
	if opts.certs != nil {
		cfg.Public.CertFile = opts.certs.certFile
		cfg.Public.KeyFile = opts.certs.keyFile
		cfg.Security.ProxyProtocol = &ProxyProtocolConfig{
			From:      []string{"127.0.0.1/32"},
			Listeners: []string{"tls"},
			Public:    true,
		}
	}
	if opts.sharingOrigin != "" {
		cfg.Sharing = &SharingConfig{PublicOrigin: opts.sharingOrigin}
		shareDir := filepath.Join(dir, "web", "public-share")
		if err := os.MkdirAll(shareDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(shareDir, "index.html"), []byte("<!doctype html><html><body>share-viewer</body></html>"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Write hub.json so admin machine additions/deletions work cleanly on disk.
	rawCfg, err := json.Marshal(map[string]any{
		"token":    cfg.Token,
		"name":     cfg.Name,
		"machines": []any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "hub.json"), rawCfg, 0o600); err != nil {
		t.Fatal(err)
	}

	plainLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	plainAddr := plainLn.Addr().String()
	cfg.Listen = plainAddr
	cfg.PublicURL = "http://" + plainAddr

	logger := log.New(io.Discard, "", 0)
	if meshLogs {
		logger = log.New(os.Stderr, "["+opts.name+"] ", log.Lmicroseconds)
	}
	h := &Hub{
		cfg:     cfg,
		version: "test",
		logger:  logger,
		byID:    map[string]*Machine{},
		clients: map[*client]struct{}{},
		calls:   map[string]chan proto.ToolResult{},
		push:    newPusher(dir, nil, func(string, ...any) {}),
		store:   opts.store,
	}
	h.live = newLiveActivities(h)
	h.push.hubID = h.hubID
	h.public.id = opts.id
	h.public.testPlaintext = plainLn
	h.public.addresses = func() ([]localAddress, error) { return nil, nil }
	h.linkPing = [2]time.Duration{300 * time.Millisecond, 2 * time.Second}

	ctx, cancel := context.WithCancel(context.Background())
	if err := h.startPublic(ctx); err != nil {
		cancel()
		_ = plainLn.Close()
		t.Fatalf("startPublic(%s): %v", opts.name, err)
	}
	tlsAddr := h.public.listener.Addr().String()
	rh := &realTunnelHub{
		h:          h,
		plainAddr:  plainAddr,
		tlsAddr:    tlsAddr,
		dir:        dir,
		cancel:     cancel,
		serveDone:  make(chan error, 1),
		adminToken: cfg.Token,
	}
	if opts.certs != nil {
		rh.certs = *opts.certs
		var obs io.Writer
		if opts.tapL4Bytes {
			rh.byteTap = &syncBuffer{}
			obs = rh.byteTap
		}
		rh.l4Addr, rh.stopL4 = startL4ProxyV2Forwarder(t, tlsAddr, netip.MustParseAddr("203.0.113.42"), obs)
		_, l4PortStr, _ := net.SplitHostPort(rh.l4Addr)
		l4Port, _ := strconv.Atoi(l4PortStr)
		h.cfg.Public.Advertise = []string{"https://" + rh.l4Addr}
		h.public.mu.Lock()
		h.public.endpoints = []Endpoint{{URL: "https://" + rh.l4Addr, Kind: "ipv4", Port: l4Port, Scheme: "https"}}
		h.public.mu.Unlock()
	} else if opts.unreachable {
		// Simulate a primary hub inside a private network that cannot be dialed by the entry hub.
		h.cfg.Public.Advertise = []string{"https://127.0.0.1:1"}
		h.public.mu.Lock()
		h.public.endpoints = []Endpoint{{URL: "https://127.0.0.1:1", Kind: "lan", Port: 1, Scheme: "https"}}
		h.public.mu.Unlock()
	} else {
		port, _ := h.tlsPin()
		h.cfg.Public.Advertise = []string{"https://" + tlsAddr}
		h.public.mu.Lock()
		h.public.endpoints = []Endpoint{{URL: "https://" + tlsAddr, Kind: "lan", Port: port, Scheme: "https"}}
		h.public.mu.Unlock()
	}

	h.initMesh(ctx)
	h.mesh.mu.Lock()
	h.mesh.ping = [2]time.Duration{300 * time.Millisecond, 2 * time.Second}
	h.mesh.mu.Unlock()
	h.startMesh(ctx)
	h.startDevices(ctx)

	go func() {
		rh.serveDone <- h.serveHTTP(ctx)
	}()

	// Wait until plaintext listener responds to /api/v1/health.
	eventually(t, 10*time.Second, opts.name+" HTTP ready", func() bool {
		resp, err := http.Get("http://" + plainAddr + "/api/v1/health")
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})

	t.Cleanup(func() {
		h.stopPeerLinks()
		cancel()
		select {
		case <-rh.serveDone:
		case <-time.After(10 * time.Second):
			t.Errorf("%s serveHTTP did not exit", opts.name)
		}
	})
	return rh
}

// pairPrimaryToEntry pairs primary and entry so that primary dials outbound to entry (through entry's L4 PROXY v2 forwarder)
// and becomes the primary hub of the mesh group.
func pairPrimaryToEntry(t *testing.T, primary, entry *realTunnelHub) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	code, err := entry.h.newPeerCode(ctx)
	if err != nil {
		t.Fatalf("entry newPeerCode: %v", err)
	}
	if _, err := primary.h.joinPeer(ctx, code.Code); err != nil {
		t.Fatalf("primary joinPeer: %v", err)
	}
	eventually(t, 15*time.Second, "primary-dialed mesh link and mesh view established", func() bool {
		pl := primary.h.peerLinkTo(entry.h.hubID())
		el := entry.h.peerLinkTo(primary.h.hubID())
		return pl != nil && el != nil && primary.h.meshView().reachable(entry.h.hubID())
	})
	if _, err := primary.h.setCenter(ctx, primary.h.hubID(), false); err != nil {
		t.Fatalf("primary setCenter: %v", err)
	}
	eventually(t, 15*time.Second, "entry recognizes primary as center and has primary record", func() bool {
		if !entry.h.isMember() || entry.h.centerID() != primary.h.hubID() {
			return false
		}
		rec := entry.h.recordOf(primary.h.hubID())
		return rec != nil && rec.TLSPort > 0 && rec.FP != "" && entry.h.meshView().reachable(primary.h.hubID())
	})
	pl := primary.h.peerLinkTo(entry.h.hubID())
	el := entry.h.peerLinkTo(primary.h.hubID())
	if pl == nil || el == nil || pl.dialer != primary.h.hubID() || el.dialer != primary.h.hubID() {
		t.Fatalf("mesh link must be dialed outbound by primary: primary=%v entry=%v", pl, el)
	}
}

// startPostgresDevicesManager attaches a real Postgres-backed devices.Devices manager to primary over /api/v1/bus.
func startPostgresDevicesManager(t *testing.T, primary *realTunnelHub, pg *db.DB) {
	t.Helper()
	var mu sync.Mutex
	over := false
	logf := func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		if !over {
			t.Logf("pg-manager: "+format, args...)
		}
	}
	t.Cleanup(func() { mu.Lock(); over = true; mu.Unlock() })
	host := &busHost{}
	var tok string
	httpClient := &http.Client{Timeout: 15 * time.Second}
	var svc atomic.Pointer[assistant.Service]
	d := devices.New(devices.Options{
		Hub:   host,
		Logf:  logf,
		Store: pg,
		Answer: func(ctx context.Context, machine, method string, params json.RawMessage) (any, bool, error) {
			s := svc.Load()
			if s == nil {
				return nil, false, nil
			}
			if out, ok, err := s.NodeAnswer(ctx, machine, method, params); ok {
				return out, ok, err
			}
			return s.NodeRequest(ctx, machine, method, params)
		},
		Event: func(machine, event string, params json.RawMessage) bool {
			if s := svc.Load(); s != nil {
				return s.NodeEvent(machine, event, params)
			}
			return true
		},
		Detached: func(machine string) {
			if s := svc.Load(); s != nil {
				s.NodeDetached(machine)
			}
		},
		DialRelay: func(ctx context.Context, query string) (devices.Relay, error) {
			return bus.DialAt(ctx, "http://"+primary.plainAddr, tok, httpClient, devicewire.RelayPath, query)
		},
		Connected: func() bool { c := host.client(); return c != nil && c.Peer() != nil },
	})
	a := dialAssistantWithStore(t, primary.h, "http://"+primary.plainAddr, false, pg, func(o *assistant.BusOptions) {
		o.Devices = d
		o.HTTPClient = httpClient
		o.Logf = logf
	})
	tok = a.token
	svc.Store(a.svc)
	host.bh.Store(a.bh)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = d.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		a.stop()
		<-a.done
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("pg-manager did not stop")
		}
	})
	eventually(t, 10*time.Second, "sharing-capable manager connected on primary", func() bool {
		conn, cap := primary.h.shareManagerState(devicesOwner)
		return conn && cap
	})
}

// startFakeResidentNode serves Persona node JSON-line RPC over a real Unix socket for persona-link to dial.
func startFakeResidentNode(t *testing.T, uid, sessionID, sessionTitle string, transcriptLines []string) (sockPath string, gotSent func() []string) {
	t.Helper()
	sockPath = filepath.Join(t.TempDir(), "node-attach.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var sent []string
	rawTranscript := []byte(strings.Join(transcriptLines, "\n") + "\n")
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				p := rpc.New("test-resident-node", c)
				p.OnRequest = func(rctx context.Context, method string, params json.RawMessage) (any, error) {
					switch method {
					case "node.info":
						return proto.NodeInfo{
							MachineUID:   uid,
							Hostname:     "synthetic-mac",
							OS:           "darwin",
							Arch:         "arm64",
							Home:         "/synthetic",
							Version:      "test",
							Protocol:     nodeproto.Version,
							ProtocolMin:  nodeproto.MinManagerVersion,
							Capabilities: []string{nodeproto.Sessions, devicewire.CreationCapability, devicewire.ProjectionCapability},
						}, nil
					case "sessions.list":
						return map[string]any{
							"sessions": []proto.Session{{
								SessionID: sessionID,
								Title:     sessionTitle,
								Agent:     "antigravity",
								Status:    "idle",
								Cwd:       "/synthetic/work",
								UpdatedAt: time.Now().UTC(),
							}},
						}, nil
					case "session.send":
						var req struct {
							Text string `json:"text"`
						}
						_ = json.Unmarshal(params, &req)
						mu.Lock()
						sent = append(sent, req.Text)
						mu.Unlock()
						return map[string]any{"ok": true}, nil
					case devicewire.ProjectionMethod:
						var req devicewire.ShareProjectionRequest
						if err := json.Unmarshal(params, &req); err != nil {
							return nil, err
						}
						return transcript.ProjectShareBytes(rctx, rawTranscript, "source:"+string(req.SessionID), req.Incarnation, req.Previous)
					default:
						return map[string]any{}, nil
					}
				}
				_ = p.Serve(ctx, c)
			}(c)
		}
	}()
	t.Cleanup(func() {
		cancel()
		_ = ln.Close()
	})
	return sockPath, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string{}, sent...)
	}
}

func sendRawConnect(t *testing.T, addr string, tlsCfg *tls.Config, reqLine, hostHeader string) (int, net.Conn, *bufio.Reader) {
	t.Helper()
	raw, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	var conn net.Conn = raw
	if tlsCfg != nil {
		tc := tls.Client(raw, tlsCfg)
		if err := tc.Handshake(); err != nil {
			_ = raw.Close()
			t.Fatalf("TLS handshake %s: %v", addr, err)
		}
		conn = tc
	}
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	rawReq := fmt.Sprintf("CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", reqLine, hostHeader)
	if _, err := io.WriteString(conn, rawReq); err != nil {
		_ = conn.Close()
		t.Fatalf("write CONNECT: %v", err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		_ = conn.Close()
		t.Fatalf("read CONNECT response: %v", err)
	}
	_ = conn.SetDeadline(time.Time{})
	return resp.StatusCode, conn, br
}

// Test 4 + h2 ALPN / PROXY v2 check: CONNECT to any target other than the primary hub is refused,
// while CONNECT to <primary_hub_id>.persona.invalid:<primary_tls_port> succeeds even on an h2-ALPN TLS listener.
func TestMeshLinkTunnelConnectTargetRefused(t *testing.T) {
	entryCerts := makeTunnelTestCerts(t, "entry.example.test")
	restoreRoots := link.UseRootsForTesting(entryCerts.rootPool)
	defer restoreRoots()

	primary := startRealTunnelHub(t, realTunnelHubOpts{
		id:          hubB,
		name:        "Primary",
		store:       newMeshStore(),
		unreachable: true,
	})
	entry := startRealTunnelHub(t, realTunnelHubOpts{
		id:    hubA,
		name:  "Entry",
		store: newMeshStore(),
		certs: &entryCerts,
	})
	pairPrimaryToEntry(t, primary, entry)

	// Confirm the entry hub's TLS listener negotiates HTTP/2 via ALPN for standard clients (matching production).
	h2Client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			ForceAttemptHTTP2: true,
			TLSClientConfig:   &tls.Config{RootCAs: entryCerts.rootPool, ServerName: "127.0.0.1"},
		},
	}
	resp, err := h2Client.Get("https://" + entry.l4Addr + "/api/v1/health")
	if err != nil {
		t.Fatalf("h2 health via entry: %v", err)
	}
	_ = resp.Body.Close()
	if resp.ProtoMajor != 2 {
		t.Fatalf("expected entry hub TLS listener to negotiate h2 via ALPN, got HTTP/%d.%d", resp.ProtoMajor, resp.ProtoMinor)
	}

	primaryPort, primaryFP := primary.h.tlsPin()
	entryPort, _ := entry.h.tlsPin()
	validTarget := fmt.Sprintf("%s.persona.invalid:%d", hubB, primaryPort)
	wrongPortTarget := fmt.Sprintf("%s.persona.invalid:%d", hubB, primaryPort+1)
	entryTarget := fmt.Sprintf("%s.persona.invalid:%d", hubA, entryPort)

	// No ALPN (matches persona-link proxyDial).
	proxyTLS := &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: entryCerts.rootPool, ServerName: "127.0.0.1"}

	refused := []struct {
		name    string
		reqLine string
		host    string
	}{
		{"arbitrary external host", "example.com:443", "example.com:443"},
		{"entry hub synthetic target", entryTarget, entryTarget},
		{"entry hub loopback", entry.tlsAddr, entry.tlsAddr},
		{"primary hub literal IP", primary.tlsAddr, primary.tlsAddr},
		{"primary hub wrong port", wrongPortTarget, wrongPortTarget},
		{"unknown hub synthetic host", fmt.Sprintf("00000000-0000-4000-8000-000000000099.persona.invalid:%d", primaryPort), fmt.Sprintf("00000000-0000-4000-8000-000000000099.persona.invalid:%d", primaryPort)},
		{"host header smuggling", "example.com:443", validTarget},
		{"ipv6 loopback target", fmt.Sprintf("[::1]:%d", primaryPort), fmt.Sprintf("[::1]:%d", primaryPort)},
		{"leading zero port", fmt.Sprintf("%s.persona.invalid:0%d", hubB, primaryPort), fmt.Sprintf("%s.persona.invalid:0%d", hubB, primaryPort)},
	}
	for _, tc := range refused {
		t.Run(tc.name, func(t *testing.T) {
			status, conn, _ := sendRawConnect(t, entry.l4Addr, proxyTLS, tc.reqLine, tc.host)
			_ = conn.Close()
			if status != http.StatusForbidden {
				t.Fatalf("CONNECT %s (Host: %s) = %d, want 403", tc.reqLine, tc.host, status)
			}
		})
	}

	// CONNECT sent directly to the primary hub (not a member) is refused.
	t.Run("connect on primary hub refused", func(t *testing.T) {
		status, conn, _ := sendRawConnect(t, primary.tlsAddr, &tls.Config{InsecureSkipVerify: true}, validTarget, validTarget)
		_ = conn.Close()
		if status != http.StatusForbidden {
			t.Fatalf("CONNECT on primary hub = %d, want 403", status)
		}
	})

	// Plaintext CONNECT to entry hub from a public source is refused.
	t.Run("plaintext connect from public source refused", func(t *testing.T) {
		r := &http.Request{
			Method:     http.MethodConnect,
			Host:       validTarget,
			URL:        &url.URL{Host: validTarget},
			ProtoMajor: 1,
			ProtoMinor: 1,
			RemoteAddr: "203.0.113.55:44444",
			Header:     http.Header{},
		}
		w := newSimpleRecorder()
		entry.h.routes().ServeHTTP(w, r)
		if w.code != http.StatusForbidden {
			t.Fatalf("plaintext public CONNECT = %d, want 403", w.code)
		}
	})

	// Tunneled connections on the primary hub always classify as sourcePublic even if a compromised member
	// supplies a loopback client IP in X-Persona-Peer-Client (master token must be refused on /api/v1/auth/tokens).
	t.Run("compromised member cannot spoof loopback source on tunnel", func(t *testing.T) {
		pipe, status, err := entry.h.openLinkTunnel(context.Background(), hubB, netip.MustParseAddr("127.0.0.1"))
		if err != nil || status != http.StatusSwitchingProtocols {
			t.Fatalf("openLinkTunnel with loopback client IP: status=%d err=%v", status, err)
		}
		defer pipe.close()
		inner := tls.Client(&pipeNetConn{pipe: pipe}, &tls.Config{
			MinVersion:         tls.VersionTLS12,
			NextProtos:         []string{"http/1.1"},
			ServerName:         hubB + ".persona.invalid",
			InsecureSkipVerify: true,
		})
		if err := inner.Handshake(); err != nil {
			t.Fatalf("inner handshake: %v", err)
		}
		body := `{"name":"spoof","kind":"phone"}`
		reqStr := fmt.Sprintf("POST /api/v1/auth/tokens HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s",
			validTarget, primary.adminToken, len(body), body)
		if _, err := io.WriteString(inner, reqStr); err != nil {
			t.Fatalf("write spoofed auth request: %v", err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(inner), &http.Request{Method: http.MethodPost})
		if err != nil {
			t.Fatalf("read spoofed auth response: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized && resp.StatusCode != http.StatusForbidden {
			t.Fatalf("master token over tunnel with spoofed loopback IP = %d, want 401/403", resp.StatusCode)
		}
	})

	// Valid primary target establishes raw inner TLS tunnel.
	t.Run("connect valid primary target establishes raw inner TLS tunnel", func(t *testing.T) {
		status, conn, br := sendRawConnect(t, entry.l4Addr, proxyTLS, validTarget, validTarget)
		defer conn.Close()
		if status != http.StatusOK {
			t.Fatalf("CONNECT %s = %d, want 200", validTarget, status)
		}
		if br.Buffered() != 0 {
			t.Fatalf("proxy sent %d unexpected bytes before inner TLS ClientHello", br.Buffered())
		}
		inner := tls.Client(conn, &tls.Config{
			MinVersion:         tls.VersionTLS12,
			NextProtos:         []string{"http/1.1"},
			ServerName:         hubB + ".persona.invalid",
			InsecureSkipVerify: true,
		})
		if err := inner.Handshake(); err != nil {
			t.Fatalf("inner TLS handshake through mesh tunnel failed: %v", err)
		}
		cs := inner.ConnectionState()
		if len(cs.PeerCertificates) == 0 || link.Pin(cs.PeerCertificates[0]) != primaryFP {
			t.Fatalf("inner TLS presented wrong certificate pin")
		}
		// Inside the tunnel, only link endpoints are exposed; admin and unrelated routes return 404.
		_, _ = io.WriteString(inner, "GET /api/v1/admin/state HTTP/1.1\r\nHost: "+validTarget+"\r\n\r\n")
		resp, err := http.ReadResponse(bufio.NewReader(inner), &http.Request{Method: http.MethodGet})
		if err != nil {
			t.Fatalf("read inner response: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("non-link route /api/v1/admin/state inside tunnel = %d, want 404", resp.StatusCode)
		}
	})
}

// Tests 1 & 3:
// 1) A tampered or substituted certificate on the entry-hub path causes persona-link to fail with pin_mismatch and not connect.
// 3) The entry hub relays only opaque TLS ciphertext and never sees inner plaintext.
func TestMeshLinkTunnelPinMismatchAndOpaqueRelay(t *testing.T) {
	entryCerts := makeTunnelTestCerts(t, "entry.example.test")
	mitmCerts := makeTunnelTestCerts(t, "mitm.example.test")
	restoreRoots := link.UseRootsForTesting(entryCerts.rootPool)
	defer restoreRoots()

	primaryStore := newMeshStore()
	primary := startRealTunnelHub(t, realTunnelHubOpts{
		id:          hubB,
		name:        "Primary",
		store:       primaryStore,
		unreachable: true,
	})
	entry := startRealTunnelHub(t, realTunnelHubOpts{
		id:         hubA,
		name:       "Entry",
		store:      newMeshStore(),
		certs:      &entryCerts,
		tapL4Bytes: true,
	})
	pairPrimaryToEntry(t, primary, entry)

	// Register a link computer on primary and generate a pairing link.
	primary.h.cfg.Machines = []MachineConfig{{ID: "mac-sec", Name: "Mac Sec", Kind: kindLink}}
	primary.h.addMachineLive(primary.h.cfg.Machines[0])
	pairCode, err := primary.h.newPairCode(context.Background(), "mac-sec")
	if err != nil {
		t.Fatalf("newPairCode: %v", err)
	}
	primaryPort, _ := primary.h.tlsPin()
	wantAlt := fmt.Sprintf("https://%s.persona.invalid:%d", hubB, primaryPort)
	if !slices.Contains(pairCode.Alt, wantAlt) {
		t.Fatalf("primary computer pair code missing tunnel alt %q: alt=%v", wantAlt, pairCode.Alt)
	}

	// Subtest 1: Tampered / MITM entry hub that terminates inner TLS with a substituted certificate fails with pin_mismatch.
	t.Run("tampered entry hub cert triggers pin_mismatch and does not connect", func(t *testing.T) {
		var mitmSawHTTP atomic.Bool
		mitmSrv := &http.Server{
			TLSConfig: &tls.Config{
				MinVersion:   tls.VersionTLS12,
				Certificates: []tls.Certificate{entryCerts.cert},
			},
			Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodConnect {
					http.Error(w, "method", http.StatusMethodNotAllowed)
					return
				}
				conn, _, err := http.NewResponseController(w).Hijack()
				if err != nil {
					return
				}
				defer conn.Close()
				_, _ = io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n")
				// Malicious entry hub attempts to terminate inner TLS using a substituted certificate.
				inner := tls.Server(conn, &tls.Config{
					MinVersion:   tls.VersionTLS12,
					NextProtos:   []string{"http/1.1"},
					Certificates: []tls.Certificate{mitmCerts.cert},
				})
				if err := inner.Handshake(); err != nil {
					return
				}
				var buf [64]byte
				if n, _ := inner.Read(buf[:]); n > 0 {
					mitmSawHTTP.Store(true)
				}
			}),
		}
		mitmLn, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		go func() { _ = mitmSrv.ServeTLS(mitmLn, "", "") }()
		t.Cleanup(func() { _ = mitmSrv.Close() })

		linkPath := filepath.Join(t.TempDir(), "link.json")
		if err := link.SetProxy(linkPath, "https://"+mitmLn.Addr().String()); err != nil {
			t.Fatal(err)
		}
		if err := link.SetProxyAlways(linkPath, true); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, err = link.Pair(ctx, pairCode.PairURL, "", "", linkPath)
		if err == nil {
			t.Fatal("pairing succeeded against MITM entry hub with substituted certificate")
		}
		wantPinMsg := i18n.T(i18n.Default, "link-errors.pin_mismatch")
		if got := err.Error(); !strings.Contains(got, wantPinMsg) {
			t.Fatalf("expected pin_mismatch (%q), got: %q", wantPinMsg, got)
		}
		if mitmSawHTTP.Load() {
			t.Fatal("persona-link sent plaintext HTTP data to MITM entry hub after pin mismatch")
		}
		// Pairing token must still be unredeemed on primary hub.
		pt, err := primaryStore.PairTokenByHash(context.Background(), hashToken(pairCode.Token))
		if err != nil || pt == nil || pt.UsedAt != nil {
			t.Fatalf("pair token should remain unused after MITM refusal: pt=%+v err=%v", pt, err)
		}

		// Also verify an already-paired persona-link daemon fails with pin_mismatch and never connects against the MITM entry hub.
		runLinkPath := filepath.Join(t.TempDir(), "link.json")
		_, primaryFP := primary.h.tlsPin()
		pairedCfg := link.Config{
			Hub:         hubB,
			Machine:     "mac-sec",
			FP:          primaryFP,
			Token:       "jd_synthetic_unused_token",
			Endpoints:   []link.Endpoint{{URL: wantAlt, Kind: "name"}},
			Proxy:       "https://" + mitmLn.Addr().String(),
			ProxyAlways: true,
		}
		rawPaired, err := json.Marshal(pairedCfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(runLinkPath, rawPaired, 0o600); err != nil {
			t.Fatal(err)
		}
		runCtx, runCancel := context.WithCancel(context.Background())
		runDone := make(chan struct{})
		var gotPinStatus atomic.Bool
		var gotConnected atomic.Bool
		go func() {
			defer close(runDone)
			_ = link.Run(runCtx, link.Options{
				Path:        runLinkPath,
				Target:      filepath.Join(t.TempDir(), "unused.sock"),
				Version:     "test",
				PingEvery:   300 * time.Millisecond,
				PingTimeout: 2 * time.Second,
				Status: func(s link.Status) {
					if s.State == "connected" {
						gotConnected.Store(true)
					}
					if strings.Contains(s.Error, wantPinMsg) {
						gotPinStatus.Store(true)
					}
				},
			})
		}()
		eventually(t, 10*time.Second, "persona-link reports pin_mismatch against tampered entry hub", gotPinStatus.Load)
		runCancel()
		<-runDone
		if gotConnected.Load() {
			t.Fatal("persona-link connected despite tampered entry-hub certificate")
		}
		if mitmSawHTTP.Load() {
			t.Fatal("persona-link sent link token to MITM entry hub after pin mismatch")
		}
	})

	// Subtest 2: Real entry hub relays only opaque ciphertext; plaintext tokens and payloads never appear on the entry-hub tunnel.
	t.Run("entry hub relays only opaque TLS ciphertext and never sees plaintext", func(t *testing.T) {
		const secretSentinel = "SYNTHETIC_TUNNEL_SECRET_PLAINTEXT_MARKER_94821"
		// Tap raw bytes flowing over the entry hub's peer link (in addition to L4 tap).
		linkPath := filepath.Join(t.TempDir(), "link.json")
		if err := link.SetProxy(linkPath, "https://"+entry.l4Addr); err != nil {
			t.Fatal(err)
		}
		if err := link.SetProxyAlways(linkPath, true); err != nil {
			t.Fatal(err)
		}

		// Record raw bytes sent from entry hub's CONNECT handler to primary hub via an HTTP-level tunnel observer:
		// we inspect the entry hub's peerLink stream bytes through a dedicated probe + full pair flow.
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		cfg, err := link.Pair(ctx, pairCode.PairURL, "", "", linkPath)
		if err != nil {
			t.Fatalf("link.Pair through entry hub failed: %v", err)
		}
		if cfg.Token == "" || cfg.Machine != "mac-sec" {
			t.Fatalf("unexpected paired config: %+v", cfg)
		}

		// Verify raw bytes observed on the entry hub's outer L4 path never contain inner plaintext tokens or paths.
		outerBytes := entry.byteTap.String()
		for _, secret := range []string{pairCode.Token, cfg.Token, "/api/v1/auth/tokens", secretSentinel} {
			if strings.Contains(outerBytes, secret) {
				t.Fatalf("secret %q appeared in plaintext on outer entry-hub wire", secret)
			}
		}

		// Also verify directly at the entry-hub CONNECT -> mesh Upgrade boundary that bytes entering the primary-dialed
		// mesh stream are strictly TLS records (0x16 0x03 ... ClientHello) and contain zero HTTP/token plaintext.
		proxyTLS := &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: entryCerts.rootPool, ServerName: "127.0.0.1"}
		validTarget := fmt.Sprintf("%s.persona.invalid:%d", hubB, primaryPort)
		status, rawTunnel, _ := sendRawConnect(t, entry.l4Addr, proxyTLS, validTarget, validTarget)
		defer rawTunnel.Close()
		if status != http.StatusOK {
			t.Fatalf("CONNECT %s = %d, want 200", validTarget, status)
		}
		var c2sBuf, s2cBuf bytes.Buffer
		tapped := &tapConn{Conn: rawTunnel, writeTap: &c2sBuf, readTap: &s2cBuf}
		inner := tls.Client(tapped, &tls.Config{
			MinVersion:         tls.VersionTLS12,
			NextProtos:         []string{"http/1.1"},
			ServerName:         hubB + ".persona.invalid",
			InsecureSkipVerify: true,
		})
		if err := inner.Handshake(); err != nil {
			t.Fatalf("inner TLS handshake: %v", err)
		}
		reqStr := "GET /api/v1/health?probe=" + secretSentinel + " HTTP/1.1\r\nHost: " + validTarget + "\r\nAuthorization: Bearer " + cfg.Token + "\r\n\r\n"
		if _, err := io.WriteString(inner, reqStr); err != nil {
			t.Fatalf("write inner health: %v", err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(inner), &http.Request{Method: http.MethodGet})
		if err != nil {
			t.Fatalf("read inner health: %v", err)
		}
		respBody, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !bytes.Contains(respBody, []byte(`"ok":true`)) {
			t.Fatalf("inner /api/v1/health = %d %s, want 200 ok", resp.StatusCode, respBody)
		}
		relayedUp := c2sBuf.Bytes()
		relayedDown := s2cBuf.Bytes()
		if len(relayedUp) < 5 || relayedUp[0] != 0x16 || relayedUp[1] != 0x03 {
			t.Fatalf("expected TLS ClientHello record header (0x16 0x03) on entry-hub tunnel, got %x", relayedUp[:min(len(relayedUp), 8)])
		}
		if len(relayedDown) < 5 || relayedDown[0] != 0x16 || relayedDown[1] != 0x03 {
			t.Fatalf("expected TLS ServerHello record header (0x16 0x03) from primary hub, got %x", relayedDown[:min(len(relayedDown), 8)])
		}
		for _, forbidden := range []string{secretSentinel, cfg.Token, "/api/v1/health", "Authorization", "HTTP/1.1 200", `"ok":true`} {
			if bytes.Contains(relayedUp, []byte(forbidden)) || bytes.Contains(relayedDown, []byte(forbidden)) {
				t.Fatalf("inner plaintext %q leaked into entry-hub tunnel bytes", forbidden)
			}
		}
	})
}

type tapConn struct {
	net.Conn
	writeTap *bytes.Buffer
	readTap  *bytes.Buffer
	mu       sync.Mutex
}

func (c *tapConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 && c.readTap != nil {
		c.mu.Lock()
		c.readTap.Write(p[:n])
		c.mu.Unlock()
	}
	return n, err
}

func (c *tapConn) Write(p []byte) (int, error) {
	if c.writeTap != nil {
		c.mu.Lock()
		c.writeTap.Write(p)
		c.mu.Unlock()
	}
	return c.Conn.Write(p)
}

type simpleRecorder struct {
	hdr  http.Header
	code int
	buf  bytes.Buffer
}

func newSimpleRecorder() *simpleRecorder {
	return &simpleRecorder{hdr: make(http.Header), code: http.StatusOK}
}

func (r *simpleRecorder) Header() http.Header         { return r.hdr }
func (r *simpleRecorder) WriteHeader(code int)        { r.code = code }
func (r *simpleRecorder) Write(p []byte) (int, error) { return r.buf.Write(p) }

type pipeNetConn struct{ pipe *nodePipe }

func (p *pipeNetConn) Read(b []byte) (int, error)       { return p.pipe.r.Read(b) }
func (p *pipeNetConn) Write(b []byte) (int, error)      { return p.pipe.w.Write(b) }
func (p *pipeNetConn) Close() error                     { p.pipe.close(); return nil }
func (p *pipeNetConn) LocalAddr() net.Addr              { return pipeAddr{} }
func (p *pipeNetConn) RemoteAddr() net.Addr             { return pipeAddr{} }
func (p *pipeNetConn) SetDeadline(time.Time) error      { return nil }
func (p *pipeNetConn) SetReadDeadline(time.Time) error  { return nil }
func (p *pipeNetConn) SetWriteDeadline(time.Time) error { return nil }

// Tests 2 & 5 (Real Postgres 18):
// End-to-end: Mac paired through entry hub (CA ECDSA TLS + h2 ALPN + L4 PROXY v2) over primary-dialed mesh link
// becomes a direct known computer on primary, gets ShareAuthority, admin claim + catalog + preview + create + public page work,
// existing via= phone relay still works, and deleting the computer on primary invalidates old public share links (404).
func TestMeshLinkTunnelEndToEndSharingAndDeletionPostgres(t *testing.T) {
	pg := setupTestDB(t)
	entryCerts := makeTunnelTestCerts(t, "entry.example.test")
	restoreRoots := link.UseRootsForTesting(entryCerts.rootPool)
	defer restoreRoots()

	const shareOrigin = "http://share.example.test:18081"
	primary := startRealTunnelHub(t, realTunnelHubOpts{
		id:            hubB,
		name:          "Primary",
		store:         pg,
		sharingOrigin: shareOrigin,
		unreachable:   true,
	})
	entry := startRealTunnelHub(t, realTunnelHubOpts{
		id:    hubA,
		name:  "Entry",
		store: newMeshStore(),
		certs: &entryCerts,
	})
	startPostgresDevicesManager(t, primary, pg)
	pairPrimaryToEntry(t, primary, entry)

	// Set up an admin session on primary hub (loopback).
	adminHTTP := &http.Client{Timeout: 15 * time.Second}
	var adminCookie *http.Cookie
	var adminCSRF string
	adminReq := func(method, path, body string) (int, []byte) {
		t.Helper()
		req, err := http.NewRequest(method, "http://"+primary.plainAddr+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://"+primary.plainAddr)
		if adminCookie != nil {
			req.AddCookie(adminCookie)
		}
		if adminCSRF != "" && method != http.MethodGet && method != http.MethodHead {
			req.Header.Set("X-Persona-CSRF", adminCSRF)
		}
		resp, err := adminHTTP.Do(req)
		if err != nil {
			t.Fatalf("admin %s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		for _, ck := range resp.Cookies() {
			if strings.Contains(ck.Name, "admin") {
				adminCookie = ck
			}
		}
		b, _ := io.ReadAll(resp.Body)
		if csrf := resp.Header.Get("X-Persona-CSRF"); csrf != "" {
			adminCSRF = csrf
		}
		return resp.StatusCode, b
	}
	setupCodeReq, err := http.NewRequest(http.MethodPost, "http://"+primary.plainAddr+"/api/v1/admin/setup-code", nil)
	if err != nil {
		t.Fatal(err)
	}
	setupCodeReq.Header.Set("Authorization", "Bearer "+primary.adminToken)
	setupCodeReq.Header.Set("Content-Type", "application/json")
	setupCodeResp, err := adminHTTP.Do(setupCodeReq)
	if err != nil {
		t.Fatalf("admin setup-code: %v", err)
	}
	setupCodeRaw, _ := io.ReadAll(setupCodeResp.Body)
	_ = setupCodeResp.Body.Close()
	if setupCodeResp.StatusCode != http.StatusOK {
		t.Fatalf("admin setup-code: %d %s", setupCodeResp.StatusCode, setupCodeRaw)
	}
	var setupCode struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(setupCodeRaw, &setupCode); err != nil || setupCode.Code == "" {
		t.Fatalf("decode setup-code: %v %s", err, setupCodeRaw)
	}
	if code, b := adminReq(http.MethodPost, "/api/v1/admin/setup", fmt.Sprintf(`{"password":"synthetic-admin-password-123","setup_code":%q}`, setupCode.Code)); code != http.StatusOK {
		t.Fatalf("admin setup: %d %s", code, b)
	}
	if code, b := adminReq(http.MethodGet, "/api/v1/admin/state", ""); code != http.StatusOK {
		t.Fatalf("admin state: %d %s", code, b)
	} else {
		var st struct {
			CSRF string `json:"csrf"`
		}
		_ = json.Unmarshal(b, &st)
		if st.CSRF != "" {
			adminCSRF = st.CSRF
		}
	}

	// 1. Add the Mac on the primary hub (kind=link) and generate its pairing link.
	const machineID = "mac-tunnel"
	const sessionID = "agy-e1000000-0000-4000-8000-000000000001"
	if code, b := adminReq(http.MethodPost, "/api/v1/admin/machines", `{"id":"`+machineID+`","name":"Tunnel Mac","kind":"link"}`); code != http.StatusOK {
		t.Fatalf("admin add machine: %d %s", code, b)
	}
	code, pairRaw := adminReq(http.MethodPost, "/api/v1/admin/machines/"+machineID+"/link-pair", "")
	if code != http.StatusOK {
		t.Fatalf("admin link-pair: %d %s", code, pairRaw)
	}
	var pc pairCode
	if err := json.Unmarshal(pairRaw, &pc); err != nil || pc.PairURL == "" {
		t.Fatalf("decode pairCode: %v (%s)", err, pairRaw)
	}
	if len(pc.Via) != 0 {
		t.Fatalf("computer pair code must not include via: %v", pc.Via)
	}

	// 2. Start fake resident node on the Mac and pair + run unmodified persona-link with --proxy + --proxy-always.
	nodeSock, _ := startFakeResidentNode(t, "uid-mac-tunnel", sessionID, "Tunnel Antigravity Session", []string{
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-02-01T00:00:00Z","content":"<USER_REQUEST>\nDirect question\n</USER_REQUEST>"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:00:01Z","content":"Synthetic tunnel share reply"}`,
	})
	linkPath := filepath.Join(t.TempDir(), "link.json")
	if err := link.SetProxy(linkPath, "https://"+entry.l4Addr); err != nil {
		t.Fatal(err)
	}
	if err := link.SetProxyAlways(linkPath, true); err != nil {
		t.Fatal(err)
	}
	pairCtx, pairCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer pairCancel()
	if _, err := link.Pair(pairCtx, pc.PairURL, "", "", linkPath); err != nil {
		t.Fatalf("link.Pair via entry hub tunnel failed: %v", err)
	}
	linkCtx, linkCancel := context.WithCancel(context.Background())
	linkDone := make(chan struct{})
	var lastStatus atomic.Value
	go func() {
		defer close(linkDone)
		_ = link.Run(linkCtx, link.Options{
			Path:        linkPath,
			Target:      nodeSock,
			Version:     "test",
			PingEvery:   300 * time.Millisecond,
			PingTimeout: 2 * time.Second,
			Status:      func(s link.Status) { lastStatus.Store(s) },
		})
	}()
	t.Cleanup(func() {
		linkCancel()
		<-linkDone
	})

	// 3. Create an owner subject and enroll a phone credential on primary hub.
	code, subRaw := adminReq(http.MethodPost, "/api/v1/admin/owner-subjects", `{"label":"Owner","reason":"E1 e2e test"}`)
	if code != http.StatusCreated {
		t.Fatalf("create owner subject: %d %s", code, subRaw)
	}
	var sub struct {
		OwnerSubject string `json:"owner_subject"`
	}
	if err := json.Unmarshal(subRaw, &sub); err != nil || sub.OwnerSubject == "" {
		t.Fatalf("decode owner subject: %v %s", err, subRaw)
	}
	phoneToken := "jd_" + randomHex(24)
	phoneCredID := "dev_" + randomHex(6)
	if err := pg.CreateDeviceToken(context.Background(), db.DeviceToken{
		ID: phoneCredID, Name: "Phone", Kind: "phone", Role: roleFull,
	}, hashToken(phoneToken)); err != nil {
		t.Fatalf("create phone token: %v", err)
	}
	if code, b := adminReq(http.MethodPut, "/api/v1/admin/devices/"+phoneCredID+"/owner",
		fmt.Sprintf(`{"owner_subject":%q,"expected_revision":0,"reason":"Enroll phone"}`, sub.OwnerSubject)); code != http.StatusOK {
		t.Fatalf("enroll phone owner: %d %s", code, b)
	}

	// Wait until mac-tunnel is online as a direct known computer on primary and its session is listed.
	phoneViaEntry := &http.Client{
		Timeout: 15 * time.Second,
		Transport: &http.Transport{
			ForceAttemptHTTP2: true,
			TLSClientConfig:   &tls.Config{RootCAs: entryCerts.rootPool, ServerName: "127.0.0.1"},
		},
	}
	phoneDo := func(baseURL string, client *http.Client, method, path, body string) (int, []byte) {
		t.Helper()
		req, err := http.NewRequest(method, baseURL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+phoneToken)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(ManagerHeader, devicesOwner)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("phone %s %s%s: %v", method, baseURL, path, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, b
	}

	eventually(t, 20*time.Second, "mac-tunnel online directly on primary with session", func() bool {
		code, b := phoneDo("http://"+primary.plainAddr, adminHTTP, http.MethodGet, "/api/v1/machines", "")
		if code != http.StatusOK {
			return false
		}
		var out struct {
			Machines []proto.Machine `json:"machines"`
		}
		if json.Unmarshal(b, &out) != nil {
			return false
		}
		var found *proto.Machine
		for i := range out.Machines {
			if out.Machines[i].ID == machineID {
				found = &out.Machines[i]
				break
			}
		}
		if found == nil || !found.Online || found.HubID != hubB || found.Route == nil || found.Route.Via != kindLink {
			return false
		}
		code, sb := phoneDo("http://"+primary.plainAddr, adminHTTP, http.MethodGet, "/api/v1/sessions", "")
		return code == http.StatusOK && strings.Contains(string(sb), sessionID)
	})

	// Confirm ShareAuthority was issued on primary for mac-tunnel.
	route, err := pg.ShareRouting(context.Background(), hubB, machineID, devicesOwner)
	if err != nil || route.Authority.Machine != machineID || route.Authority.Generation == "" {
		t.Fatalf("expected valid ShareAuthority on primary for %s: route=%+v err=%v", machineID, route, err)
	}

	// 4. Admin claim on primary hub (list sessions -> inspect -> attribute owner).
	code, adminSessRaw := adminReq(http.MethodGet, "/api/v1/admin/sessions?machine_id="+machineID, "")
	if code != http.StatusOK || !strings.Contains(string(adminSessRaw), sessionID) {
		t.Fatalf("admin list sessions: %d %s", code, adminSessRaw)
	}
	code, inspRaw := adminReq(http.MethodGet, "/api/v1/admin/sessions/"+machineID+"/"+sessionID+"/ownership-inspection", "")
	if code != http.StatusOK {
		t.Fatalf("admin ownership-inspection: %d %s", code, inspRaw)
	}
	var insp struct {
		VerificationID      string `json:"verification_id"`
		VerificationVersion string `json:"verification_version"`
		Complete            bool   `json:"complete"`
		MessageCount        int    `json:"message_count"`
	}
	if err := json.Unmarshal(inspRaw, &insp); err != nil || !insp.Complete || insp.MessageCount != 1 {
		t.Fatalf("unexpected inspection: %v %s", err, inspRaw)
	}
	claimBody := fmt.Sprintf(`{"verification_id":%q,"verification_version":%q,"owner_subject":%q,"expected_owner_revision":0,"confirmed":true,"reason":"Claim tunnel Mac session"}`,
		insp.VerificationID, insp.VerificationVersion, sub.OwnerSubject)
	if code, b := adminReq(http.MethodPost, "/api/v1/admin/sessions/"+machineID+"/"+sessionID+"/owner", claimBody); code != http.StatusOK {
		t.Fatalf("admin claim session: %d %s", code, b)
	}

	// 5. Phone uses via= relay through the entry hub (same L4 PROXY v2 + h2 TLS + primary-dialed mesh link!)
	//    to verify existing via= phone relay still works AND drives catalog / preview / create.
	entryBase := "https://" + entry.l4Addr
	if code, b := phoneDo(entryBase, phoneViaEntry, http.MethodGet, "/api/v1/machines", ""); code != http.StatusOK || !strings.Contains(string(b), machineID) {
		t.Fatalf("via= phone GET /api/v1/machines: %d %s", code, b)
	}
	code, catRaw := phoneDo(entryBase, phoneViaEntry, http.MethodGet, "/api/v1/sessions/"+machineID+"/"+sessionID+"/share-catalog?limit=100", "")
	if code != http.StatusOK {
		t.Fatalf("share-catalog via entry hub: %d %s", code, catRaw)
	}
	var cat struct {
		CanShare        bool   `json:"can_share"`
		SnapshotID      string `json:"snapshot_id"`
		SnapshotVersion string `json:"snapshot_version"`
		TotalMessages   int    `json:"total_messages"`
	}
	if err := json.Unmarshal(catRaw, &cat); err != nil || !cat.CanShare || cat.TotalMessages != 1 {
		t.Fatalf("unexpected share-catalog: %v %s", err, catRaw)
	}

	previewBody := fmt.Sprintf(`{"operation":"create","snapshot_id":%q,"snapshot_version":%q,"selection":{"mode":"all"},"include_future":false,"show_tools":false,"expires_in_days":3}`,
		cat.SnapshotID, cat.SnapshotVersion)
	code, prevRaw := phoneDo(entryBase, phoneViaEntry, http.MethodPost, "/api/v1/sessions/"+machineID+"/"+sessionID+"/share-preview", previewBody)
	if code != http.StatusOK {
		t.Fatalf("share-preview: %d %s", code, prevRaw)
	}
	var prev struct {
		PreviewID                    string `json:"preview_id"`
		RequiresInsecureTransportAck bool   `json:"requires_insecure_transport_ack"`
	}
	if err := json.Unmarshal(prevRaw, &prev); err != nil || prev.PreviewID == "" {
		t.Fatalf("decode share-preview: %v %s", err, prevRaw)
	}

	createBody := fmt.Sprintf(`{"client_request_id":"11111111-1111-4111-8111-111111111111","machine":%q,"session_id":%q,"snapshot_id":%q,"snapshot_version":%q,"selection":{"mode":"all"},"include_future":false,"show_tools":false,"expires_in_days":3,"acknowledgement":{"sensitive_content":true,"policy_version":1,"preview_id":%q,"insecure_transport":%t}}`,
		machineID, sessionID, cat.SnapshotID, cat.SnapshotVersion, prev.PreviewID, prev.RequiresInsecureTransportAck)
	code, createRaw := phoneDo(entryBase, phoneViaEntry, http.MethodPost, "/api/v1/agent-shares", createBody)
	if code != http.StatusCreated {
		t.Fatalf("create agent-share: %d %s", code, createRaw)
	}
	var created struct {
		PublicURL string `json:"public_url"`
	}
	if err := json.Unmarshal(createRaw, &created); err != nil || created.PublicURL == "" {
		t.Fatalf("decode created share: %v %s", err, createRaw)
	}
	pubURL, err := url.Parse(created.PublicURL)
	if err != nil {
		t.Fatalf("parse public_url %q: %v", created.PublicURL, err)
	}
	shareToken := strings.TrimPrefix(pubURL.Path, "/share/")
	if shareToken == "" || shareToken == pubURL.Path {
		t.Fatalf("unexpected public_url path: %s", created.PublicURL)
	}

	// 6. Public page and public API are readable on primary's sharing.public_origin.
	fetchPublic := func(path string) (int, []byte) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, "http://"+primary.plainAddr+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = pubURL.Host
		resp, err := adminHTTP.Do(req)
		if err != nil {
			t.Fatalf("public GET %s: %v", path, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, b
	}
	if code, b := fetchPublic("/share/" + shareToken); code != http.StatusOK || !strings.Contains(string(b), "share-viewer") {
		t.Fatalf("public share page: %d %s", code, b)
	}
	if code, b := fetchPublic("/api/public/agent-shares/" + shareToken); code != http.StatusOK || !strings.Contains(string(b), "Synthetic tunnel share reply") {
		t.Fatalf("public share API: %d %s", code, b)
	}

	// 7. Test 2: Deleting the computer on the primary hub makes its old public share link stop working (404)
	//    and revokes its live Persona Link connection.
	if code, b := adminReq(http.MethodDelete, "/api/v1/admin/machines/"+machineID, ""); code != http.StatusOK {
		t.Fatalf("delete machine on primary: %d %s", code, b)
	}
	if code, b := fetchPublic("/api/public/agent-shares/" + shareToken); code != http.StatusNotFound {
		t.Fatalf("public share API after deleting computer = %d (%s), want 404", code, b)
	}
	eventually(t, 10*time.Second, "persona-link disconnected after computer deletion", func() bool {
		s, ok := lastStatus.Load().(link.Status)
		return ok && s.State != "connected"
	})
}
