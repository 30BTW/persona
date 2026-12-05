package link

import (
	"bufio"
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

// Passive TLS renews its certificate under the same pinned ECDSA P-256 key.

// tlsName avoids disclosing the host's name or addresses to unauthenticated peers.
const tlsName = "connector.persona.invalid"

// Settings, not measurements: how long a certificate is valid and how long before its end it is renewed.
const (
	certLife  = 365 * 24 * time.Hour
	certRenew = 30 * 24 * time.Hour
)

// TLSDir is where the connector of the link.json at path keeps its identity: link-tls/ beside it.
func TLSDir(path string) string { return filepath.Join(filepath.Dir(path), "link-tls") }

// Pin is the fingerprint of a certificate's key.
func Pin(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// identity is the key and certificate in dir, renewed when it is about to run out (a listener lives that long).
type identity struct {
	dir string
	mu  sync.Mutex
	key *ecdsa.PrivateKey
	crt *tls.Certificate
	fp  string
}

// Identity loads the connector's identity from dir, making the key the first time; fp is its pin.
func Identity(dir string) (fp string, err error) {
	id, err := loadIdentity(dir, time.Now())
	if err != nil {
		return "", err
	}
	return id.fp, nil
}

// ReadPin returns the public certificate's pin without creating an identity.
func ReadPin(dir string) string {
	if leaf := readCertificate(filepath.Join(dir, "link.crt")); leaf != nil {
		return Pin(leaf)
	}
	return ""
}

func readCertificate(path string) *x509.Certificate {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	block, _ := pem.Decode(b)
	if block == nil {
		return nil
	}
	leaf, _ := x509.ParseCertificate(block.Bytes)
	return leaf
}

func loadIdentity(dir string, now time.Time) (*identity, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, err
	}
	key, err := loadOrMakeKey(filepath.Join(dir, "link.key"))
	if err != nil {
		return nil, err
	}
	id := &identity{dir: dir, key: key}
	if err := id.renew(now); err != nil {
		return nil, err
	}
	return id, nil
}

func loadOrMakeKey(file string) (*ecdsa.PrivateKey, error) {
	b, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return nil, err
		}
		der, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			return nil, err
		}
		// Linked into place, never over an existing key: two processes making one at once end up with the same.
		if err := WritePrivate(file, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), false); err != nil && !os.IsExist(err) {
			return nil, err
		}
		if b, err = os.ReadFile(file); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	if err := os.Chmod(file, 0o600); err != nil {
		return nil, err
	}
	block, _ := pem.Decode(b)
	if block == nil {
		return nil, fmt.Errorf("%s: not a PEM key", file)
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, fmt.Errorf("%s: the identity key must be ECDSA P-256", file)
	}
	return key, nil
}

// renew reuses a valid certificate for this key or issues its replacement.
func (id *identity) renew(now time.Time) error {
	file := filepath.Join(id.dir, "link.crt")
	leaf := readCertificate(file)
	if leaf == nil || leaf.PublicKey == nil || !id.key.PublicKey.Equal(leaf.PublicKey) ||
		now.Before(leaf.NotBefore) || !leaf.NotAfter.After(now.Add(certRenew)) {
		var err error
		leaf, err = id.issueCertificate(file, now)
		if err != nil {
			return err
		}
	}
	id.crt = &tls.Certificate{Certificate: [][]byte{leaf.Raw}, PrivateKey: id.key, Leaf: leaf}
	id.fp = Pin(leaf)
	return nil
}

func (id *identity) issueCertificate(file string, now time.Time) (*x509.Certificate, error) {

	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: "Persona connector"},
		NotBefore: now.Add(-5 * time.Minute), NotAfter: now.Add(certLife),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true, DNSNames: []string{tlsName},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &id.key.PublicKey, id.key)
	if err != nil {
		return nil, err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return leaf, WritePrivate(file, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), true)

}

// certificate is the certificate to serve now, renewed first when it is running out.
func (id *identity) certificate(now time.Time) (*tls.Certificate, error) {
	id.mu.Lock()
	defer id.mu.Unlock()
	if id.crt == nil || !id.crt.Leaf.NotAfter.After(now.Add(certRenew)) {
		if err := id.renew(now); err != nil {
			return nil, err
		}
	}
	return id.crt, nil
}

// WritePrivate publishes a complete 0600 file. With replace false, the first concurrent writer wins.
func WritePrivate(path string, data []byte, replace bool) error {
	return publishPrivate(path, data, replace, true)
}

func publishPrivate(path string, data []byte, replace, durable bool) error {
	f, err := os.CreateTemp(filepath.Dir(path), stagePrefix(path)+"*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err := f.Chmod(0o600); err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	if durable {
		if err := f.Sync(); err != nil {
			return err
		}
	}
	if err := f.Close(); err != nil {
		return err
	}
	if replace {
		return os.Rename(f.Name(), path)
	}
	return os.Link(f.Name(), path)
}

// Pinned creates an HTTP/1.1 client that authenticates the hub by its SPKI hash.
func Pinned(fp string) *http.Client { return tlsClient(pinnedTLSConfig(fp), directDial(nil), nil) }

func pinnedTLSConfig(fp string) *tls.Config {
	var want [sha256.Size]byte
	encoding := base64.RawURLEncoding.Strict()
	valid := len(fp) == encoding.EncodedLen(len(want))
	if valid {
		n, err := encoding.Decode(want[:], []byte(fp))
		valid = err == nil && n == len(want)
	}
	return &tls.Config{MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"},
		InsecureSkipVerify: true, // the pin below is the check
		VerifyConnection: func(cs tls.ConnectionState) error {
			if !valid || len(cs.PeerCertificates) == 0 || sha256.Sum256(cs.PeerCertificates[0].RawSubjectPublicKeyInfo) != want {
				return errPin
			}
			return nil
		}}
}

// systemRoots replaces the system's CAs for systemTLSConfig and an https proxy (UseRootsForTesting); nil means the system's.
var systemRoots atomic.Pointer[x509.CertPool]

// UseRootsForTesting temporarily supplies test CAs for system trust.
func UseRootsForTesting(pool *x509.CertPool) (restore func()) {
	old := systemRoots.Swap(pool)
	return func() { systemRoots.Store(old) }
}

// systemTLSConfig verifies the HTTPS reverse proxy against system roots and the requested hostname.
func systemTLSConfig() *tls.Config {
	return &tls.Config{MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"}, RootCAs: systemRoots.Load()}
}

// tlsClient applies the hub's TLS policy after dialing its route and bounds each handshake.
func tlsClient(cfg *tls.Config, dial func(context.Context, string, string) (net.Conn, error), tunnel *sshTunnel) *http.Client {
	maxIdle := 1
	if tunnel != nil {
		maxIdle = 2
	}
	return &http.Client{
		Transport: &http.Transport{
			Proxy: nil, // an outbound proxy is dial's (proxyDial), never one the transport picks itself
			// HTTPS uses DialTLSContext. Refuse plaintext requests before opening any socket.
			DialContext: func(context.Context, string, string) (net.Conn, error) {
				return nil, errors.New("link: HTTPS required")
			},
			DialTLSContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				raw, err := dial(ctx, network, addr)
				if err != nil {
					return nil, err
				}
				host, _, _ := net.SplitHostPort(addr)
				tlsCfg := cfg.Clone()
				if tlsCfg.ServerName == "" {
					tlsCfg.ServerName = host
				}
				c := tls.Client(raw, tlsCfg)
				hctx, cancel := tunnel.dialBudget(ctx)
				defer cancel()
				stop := context.AfterFunc(hctx, func() { _ = raw.Close() })
				err = tracedHandshake(hctx, c)
				if !stop() {
					err = hctx.Err()
				}
				if err != nil {
					raw.Close()
					if tunnel != nil {
						err = tunnel.wrapHandshakeError(ctx, err)
					}
					return nil, err
				}
				return c, nil
			},
			TLSHandshakeTimeout:   dialTimeout, // the transport dials under a context a given-up request does not end
			ResponseHeaderTimeout: dialTimeout,
			MaxIdleConns:          maxIdle,
			IdleConnTimeout:       30 * time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// directDial dials the hub straight; onConn sees each new connection.
func directDial(onConn func(net.Conn)) func(context.Context, string, string) (net.Conn, error) {
	d := &net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}
	if onConn == nil {
		return d.DialContext
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		raw, err := d.DialContext(ctx, network, addr)
		if err == nil {
			onConn(raw)
		}
		return raw, err
	}
}

// hubTLSConfig gives a configured pin precedence over system trust.
func hubTLSConfig(c *Config) *tls.Config {
	if c.FP != "" {
		return pinnedTLSConfig(c.FP)
	}
	return systemTLSConfig()
}

// hubClient applies the same hub identity check on direct and CONNECT routes.
func hubClient(c *Config, p *url.URL, onConn func(net.Conn)) *http.Client {
	cfg := hubTLSConfig(c)
	if p != nil {
		return tlsClient(cfg, proxyDial(p, onConn), nil)
	}
	return tlsClient(cfg, directDial(onConn), nil)
}

// trustOf is Status.Trust for c.
func trustOf(c *Config) string {
	if c.FP == "" {
		return TrustSystem
	}
	return ""
}

// wsURL joins path under base: base keeps the path a reverse proxy puts the hub under.
func wsURL(base, path string) string {
	return "wss" + strings.TrimPrefix(base, "https") + path
}

func bearer(token string) http.Header { return http.Header{"Authorization": {"Bearer " + token}} }

type diagnosticLogKey struct{}
type diagnosticTLSKey struct{}

var dialSequence atomic.Uint64

// diagnosticDial logs only bounded categories and durations, even when a peer returns sensitive text.
func diagnosticDial(ctx context.Context, url string, options *websocket.DialOptions, role, kind string, ordinal int) (*websocket.Conn, *http.Response, error) {
	logf, _ := ctx.Value(diagnosticLogKey{}).(func(string, ...any))
	if logf == nil {
		return websocket.Dial(ctx, url, options)
	}
	switch kind {
	case "lan", "ipv6", "ipv4", "name", KindSSH, KindProxy:
	default:
		kind = "other"
	}
	if role != "stream" {
		role = "control"
	}
	id, start := dialSequence.Add(1), time.Now()
	var mu sync.Mutex
	var dnsStart, tlsStart, upgradeStart time.Time
	tcpStarts := make(map[[2]string]time.Time)
	var dns, tcp, tlsTime, upgrade time.Duration
	var tlsDone bool
	phase := "dial"
	trace := &httptrace.ClientTrace{
		DNSStart: func(httptrace.DNSStartInfo) {
			mu.Lock()
			dnsStart = time.Now()
			if phase == "dial" {
				phase = "dns"
			}
			mu.Unlock()
		},
		DNSDone: func(httptrace.DNSDoneInfo) { mu.Lock(); dns += time.Since(dnsStart); mu.Unlock() },
		ConnectStart: func(network, addr string) {
			mu.Lock()
			tcpStarts[[2]string{network, addr}] = time.Now()
			if phase == "dial" || phase == "dns" || phase == "tcp" {
				phase = "tcp"
			}
			mu.Unlock()
		},
		ConnectDone: func(network, addr string, _ error) {
			mu.Lock()
			key := [2]string{network, addr}
			if start, ok := tcpStarts[key]; ok {
				tcp += time.Since(start)
				delete(tcpStarts, key)
			}
			mu.Unlock()
		},
		TLSHandshakeStart: func() {
			mu.Lock()
			// net/http may announce the already-complete custom handshake again.
			if tlsStart.IsZero() {
				tlsStart = time.Now()
				if phase != "upgrade" {
					phase = "tls"
				}
			}
			mu.Unlock()
		},
		TLSHandshakeDone: func(tls.ConnectionState, error) {
			mu.Lock()
			if !tlsDone && !tlsStart.IsZero() {
				tlsTime = time.Since(tlsStart)
				tlsDone = true
			}
			mu.Unlock()
		},
		GotConn: func(httptrace.GotConnInfo) { mu.Lock(); upgradeStart = time.Now(); phase = "upgrade"; mu.Unlock() },
	}
	// WithClientTrace composes hooks in place. Keep the custom handshake observer private to avoid double callbacks.
	tlsTrace := &httptrace.ClientTrace{
		TLSHandshakeStart: trace.TLSHandshakeStart,
		TLSHandshakeDone:  trace.TLSHandshakeDone,
	}
	ctx = context.WithValue(ctx, diagnosticTLSKey{}, tlsTrace)
	conn, resp, err := websocket.Dial(httptrace.WithClientTrace(ctx, trace), url, options)
	mu.Lock()
	now := time.Now()
	// Include elapsed time for phases interrupted before their Done callback.
	if phase == "dns" && dns == 0 && !dnsStart.IsZero() {
		dns = now.Sub(dnsStart)
	}
	for _, start := range tcpStarts {
		tcp += now.Sub(start)
	}
	if phase == "tls" && tlsTime == 0 && !tlsStart.IsZero() {
		tlsTime = now.Sub(tlsStart)
	}
	if !upgradeStart.IsZero() {
		upgrade = now.Sub(upgradeStart)
	}
	outcome := "success"
	if err != nil {
		outcome = "error"
		var ne net.Error
		switch {
		case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
			outcome = "timeout"
		case errors.Is(err, context.Canceled):
			outcome = "canceled"
		case resp != nil:
			outcome = "http_refused"
		}
	}
	line := fmt.Sprintf("link: dial attempt=%d role=%s candidate=%d kind=%s phase=%s outcome=%s dns_us=%d tcp_us=%d tls_us=%d upgrade_us=%d total_us=%d", id, role, ordinal, kind, phase, outcome, dns.Microseconds(), tcp.Microseconds(), tlsTime.Microseconds(), upgrade.Microseconds(), now.Sub(start).Microseconds())
	mu.Unlock()
	logf("%s", line)
	return conn, resp, err
}

// Observe the real custom handshake, including failures before net/http receives a connection.
func tracedHandshake(ctx context.Context, c *tls.Conn) error {
	trace, _ := ctx.Value(diagnosticTLSKey{}).(*httptrace.ClientTrace)
	if trace == nil {
		return c.HandshakeContext(ctx)
	}
	trace.TLSHandshakeStart()
	err := c.HandshakeContext(ctx)
	trace.TLSHandshakeDone(c.ConnectionState(), err)
	return err
}

// proxyDial verifies an HTTPS proxy separately from the inner hub connection.
func proxyDial(p *url.URL, onConn func(net.Conn)) func(context.Context, string, string) (net.Conn, error) {
	d := &net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}
	defaultPort := "80"
	var secure *tls.Config // an https proxy's check; its session cache spares each stream a full handshake
	if p.Scheme == "https" {
		defaultPort = "443"
		secure = &tls.Config{MinVersion: tls.VersionTLS12, ServerName: p.Hostname(), RootCAs: systemRoots.Load(),
			ClientSessionCache: tls.NewLRUClientSessionCache(4)}
	}
	at := net.JoinHostPort(p.Hostname(), cmp.Or(p.Port(), defaultPort))
	var authorization string
	if p.User != nil {
		password, _ := p.User.Password()
		authorization = "Basic " + base64.StdEncoding.EncodeToString([]byte(p.User.Username()+":"+password))
	}
	return func(ctx context.Context, _, addr string) (net.Conn, error) {
		raw, err := d.DialContext(ctx, "tcp", at)
		if err != nil {
			return nil, &proxyError{key: "link-errors.proxy_unreachable", cause: err}
		}
		// Canceling the dial closes the outer socket, including a stalled CONNECT handshake.
		stop := context.AfterFunc(ctx, func() { _ = raw.Close() })
		conn, err := connectThrough(ctx, raw, authorization, secure, addr)
		if !stop() {
			return nil, &proxyError{key: "link-errors.proxy_unreachable", cause: ctx.Err()}
		}
		if err != nil {
			_ = raw.Close()
			return nil, err
		}
		if onConn != nil {
			onConn(raw)
		}
		return tunnel{conn}, nil
	}
}

// connectThrough completes proxy TLS and HTTP CONNECT under the outer socket deadline.
func connectThrough(ctx context.Context, raw net.Conn, authorization string, secure *tls.Config, addr string) (net.Conn, error) {
	_ = raw.SetDeadline(time.Now().Add(dialTimeout))
	conn := raw
	if secure != nil {
		t := tls.Client(raw, secure)
		if err := t.HandshakeContext(ctx); err != nil {
			key := "link-errors.proxy_tls_handshake" // not TLS at all (an http:// proxy given as https://), say
			var cv *tls.CertificateVerificationError
			var ne net.Error
			switch {
			case errors.As(err, &cv):
				key = "link-errors.proxy_tls_failed"
			case errors.As(err, &ne) && ne.Timeout():
				key = "link-errors.proxy_unreachable"
			}
			return nil, &proxyError{key: key, cause: err}
		}
		conn = t
	}
	req := &http.Request{Method: http.MethodConnect, URL: &url.URL{Opaque: addr}, Host: addr, Header: http.Header{}}
	if authorization != "" {
		req.Header.Set("Proxy-Authorization", authorization)
	}
	if err := req.Write(conn); err != nil {
		return nil, &proxyError{key: "link-errors.proxy_connect_failed", cause: err}
	}
	br := bufio.NewReader(io.LimitReader(conn, 16<<10))
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		return nil, &proxyError{key: "link-errors.proxy_connect_failed", cause: err}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &proxyError{key: "link-errors.proxy_rejected", status: resp.StatusCode}
	}
	// The hub's TLS starts with this side's hello: a proxy that already sent tunnel bytes is not one to trust.
	if br.Buffered() != 0 {
		return nil, &proxyError{key: "link-errors.proxy_connect_failed"}
	}
	_ = raw.SetDeadline(time.Time{})
	return conn, nil
}

// tunnel preserves network error causes while hiding proxy addresses.
type tunnel struct{ net.Conn }

func (t tunnel) Read(b []byte) (int, error) {
	n, err := t.Conn.Read(b)
	return n, withoutAddrs(err)
}

func (t tunnel) Write(b []byte) (int, error) {
	n, err := t.Conn.Write(b)
	return n, withoutAddrs(err)
}

func withoutAddrs(err error) error {
	if err == nil {
		return nil
	}
	var oe *net.OpError
	if errors.As(err, &oe) && (oe.Source != nil || oe.Addr != nil) {
		return &net.OpError{Op: oe.Op, Net: oe.Net, Err: oe.Err}
	}
	return err
}
