package deployhealthcheck

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

type recordingAddr string

func (a recordingAddr) Network() string { return "tcp" }
func (a recordingAddr) String() string  { return string(a) }

type recordingConn struct {
	name   string
	closed atomic.Bool
}

func (c *recordingConn) Read([]byte) (int, error)         { return 0, io.EOF }
func (c *recordingConn) Write(p []byte) (int, error)      { return len(p), nil }
func (c *recordingConn) Close() error                     { c.closed.Store(true); return nil }
func (c *recordingConn) LocalAddr() net.Addr              { return recordingAddr("local") }
func (c *recordingConn) RemoteAddr() net.Addr             { return recordingAddr(c.name) }
func (c *recordingConn) SetDeadline(time.Time) error      { return nil }
func (c *recordingConn) SetReadDeadline(time.Time) error  { return nil }
func (c *recordingConn) SetWriteDeadline(time.Time) error { return nil }

func dialPolicyContext(policy dialTargetPolicy) context.Context {
	return context.WithValue(context.Background(), dialContextKey{}, policy)
}

// environmentProxyLikeGo mirrors net/http's ProxyFromEnvironment for an
// environment that sets HTTP_PROXY without matching NO_PROXY entries: only the
// exact lowercase host "localhost" and parsed loopback IP literals bypass the
// proxy, while other spellings that resolve to loopback are sent to it.
func environmentProxyLikeGo(proxyURL *url.URL, calls *atomic.Int32) func(*http.Request) (*url.URL, error) {
	return func(req *http.Request) (*url.URL, error) {
		if calls != nil {
			calls.Add(1)
		}
		host := req.URL.Hostname()
		if host == "localhost" {
			return nil, nil
		}
		if ip, err := netip.ParseAddr(host); err == nil && ip.IsLoopback() {
			return nil, nil
		}
		return proxyURL, nil
	}
}

// TestLoopbackEndpointsBypassEnvironmentProxy covers accepted canonical loopback
// spellings whose names net/http's proxy bypass does not recognize. Plain HTTP is
// permitted only because the endpoint is local loopback, so the probe must never
// be routed through an environment proxy.
func TestLoopbackEndpointsBypassEnvironmentProxy(t *testing.T) {
	const sha = "0123456789abcdef0123456789abcdef01234567"
	cases := []struct {
		name     string
		hostForm string
	}{
		{name: "uppercase localhost", hostForm: "LOCALHOST:%s"},
		{name: "mixed case localhost", hostForm: "LocalHost:%s"},
		{name: "trailing root dot", hostForm: "localhost.:%s"},
		{name: "uppercase trailing root dot", hostForm: "LOCALHOST.:%s"},
	}
	loopbackProbes := 0
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var localHits, proxyHits, proxyCalls atomic.Int32
			local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				localHits.Add(1)
				_, _ = w.Write([]byte(`{"commit":"` + sha + `"}`))
			}))
			defer local.Close()
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				proxyHits.Add(1)
				w.WriteHeader(http.StatusBadGateway)
			}))
			defer proxy.Close()
			proxyURL, err := url.Parse(proxy.URL)
			if err != nil {
				t.Fatal(err)
			}
			_, port, err := net.SplitHostPort(local.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			endpoint := "http://" + fmt.Sprintf(tc.hostForm, port) + "/health"

			v := NewVerifier(map[string]target{
				"prod:github.com/acme/api": {EndpointURL: endpoint},
			}, nil)
			v.proxyFunc = environmentProxyLikeGo(proxyURL, &proxyCalls)
			v.lookupIP = func(context.Context, string) ([]netip.Addr, error) {
				return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
			}

			res, err := v.Check(context.Background(), wire.DeployCheckParams{
				Contribution: contributionID,
				Environment:  "prod",
				Repository:   "github.com/acme/api",
				Commit:       sha,
			})
			if err != nil || res.State != wire.DeployStateIn {
				t.Fatalf("Check(%s) = (%+v, %v), want in", endpoint, res, err)
			}
			if localHits.Load() != 1 || proxyHits.Load() != 0 {
				t.Fatalf("localHits=%d proxyHits=%d, want 1/0 for explicit loopback %s", localHits.Load(), proxyHits.Load(), endpoint)
			}
			if proxyCalls.Load() != 0 {
				t.Fatalf("proxy function consulted %d time(s) for explicit loopback %s, want 0", proxyCalls.Load(), endpoint)
			}
			loopbackProbes++
		})
	}
	if loopbackProbes != len(cases) {
		t.Fatalf("loopback probes = %d, want %d", loopbackProbes, len(cases))
	}

	t.Run("remote endpoint still uses configured proxy", func(t *testing.T) {
		var proxyHits, proxyCalls atomic.Int32
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			proxyHits.Add(1)
			w.WriteHeader(http.StatusBadGateway)
		}))
		defer proxy.Close()
		proxyURL, err := url.Parse(proxy.URL)
		if err != nil {
			t.Fatal(err)
		}
		v := NewVerifier(map[string]target{
			"prod:github.com/acme/api": {EndpointURL: "https://health.acme.test:8443/health"},
		}, nil)
		v.proxyFunc = environmentProxyLikeGo(proxyURL, &proxyCalls)
		v.lookupIP = func(context.Context, string) ([]netip.Addr, error) {
			return nil, errors.New("lookup must not run for proxied remote endpoint")
		}
		_, err = v.Check(context.Background(), wire.DeployCheckParams{
			Contribution: contributionID,
			Environment:  "prod",
			Repository:   "github.com/acme/api",
			Commit:       sha,
		})
		assertExtError(t, err, wire.DeployErrorCodeFailed, "health endpoint unreachable")
		if proxyHits.Load() != 1 || proxyCalls.Load() == 0 {
			t.Fatalf("remote proxy routing: proxyHits=%d proxyCalls=%d, want 1/>0", proxyHits.Load(), proxyCalls.Load())
		}
	})
}

// TestProxyForSkipsExplicitLoopbackPolicy pins the transport-side contract: a
// request carrying a loopback policy never resolves to a proxy, while requests
// without that policy keep using the configured proxy.
func TestProxyForSkipsExplicitLoopbackPolicy(t *testing.T) {
	proxyURL, err := url.Parse("http://proxy.example:8118")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name       string
		policy     dialTargetPolicy
		withPolicy bool
		wantProxy  bool
	}{
		{name: "no policy uses configured proxy", wantProxy: true},
		{name: "remote policy uses configured proxy", withPolicy: true, wantProxy: true},
		{name: "remote proxy policy uses configured proxy", withPolicy: true, policy: dialTargetPolicy{viaProxy: true, proxyHostPort: "proxy.example:8118"}, wantProxy: true},
		{name: "loopback policy skips proxy", withPolicy: true, policy: dialTargetPolicy{allowDirectLoopback: true}},
		{name: "loopback policy skips proxy even with proxy fields", withPolicy: true, policy: dialTargetPolicy{viaProxy: true, proxyHostPort: "proxy.example:8118", allowDirectLoopback: true}},
	}
	skipped, used := 0, 0
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			v := &Verifier{proxyFunc: func(*http.Request) (*url.URL, error) {
				calls.Add(1)
				return proxyURL, nil
			}}
			req, err := http.NewRequest(http.MethodGet, "http://LOCALHOST:8080/health", nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.withPolicy {
				req = req.WithContext(context.WithValue(req.Context(), dialContextKey{}, tc.policy))
			}
			got, err := v.proxyFor(req)
			if err != nil {
				t.Fatalf("proxyFor error = %v", err)
			}
			if tc.wantProxy {
				if got == nil || got.String() != proxyURL.String() {
					t.Fatalf("proxyFor = %v, want %s", got, proxyURL)
				}
				if calls.Load() != 1 {
					t.Fatalf("proxy function calls = %d, want 1", calls.Load())
				}
				used++
				return
			}
			if got != nil {
				t.Fatalf("proxyFor = %v, want nil for loopback policy", got)
			}
			if calls.Load() != 0 {
				t.Fatalf("proxy function calls = %d, want 0 for loopback policy", calls.Load())
			}
			skipped++
		})
	}
	if skipped == 0 || used == 0 || skipped+used != len(cases) {
		t.Fatalf("observation mismatch: skipped=%d used=%d cases=%d", skipped, used, len(cases))
	}
}

// TestHostNormalizationRejectsMultipleTrailingDots covers hostnames carrying
// empty labels beyond the single optional root dot. The guard must validate the
// host that is actually dialed, not a canonical form that silently strips them.
func TestHostNormalizationRejectsMultipleTrailingDots(t *testing.T) {
	rejected := []string{
		"https://api.acme.test../health",
		"https://api.acme.test.../health",
		"https://api.acme.test..:443/health",
		"https://localhost../health",
		"http://localhost../health",
		"http://localhost..:8080/health",
		"https://localhost.../health",
		"http://LOCALHOST../health",
	}
	for _, raw := range rejected {
		if _, err := validateEndpointURL(raw); !errors.Is(err, errInvalidEndpointURL) {
			t.Errorf("validateEndpointURL(%q) error = %v, want invalid endpoint url", raw, err)
		}
		if got := normalizeTargetURL(raw); got != "" {
			t.Errorf("normalizeTargetURL(%q) = %q, want empty", raw, got)
		}
	}
	allowed := []struct {
		raw                string
		wantDirectLoopback bool
		wantTargetKept     bool
	}{
		{raw: "https://api.acme.test./health", wantTargetKept: true},
		{raw: "http://localhost.:8080/health", wantDirectLoopback: true},
		{raw: "http://LOCALHOST:8080/health", wantDirectLoopback: true},
		{raw: "http://LocalHost.:8080/health", wantDirectLoopback: true},
		{raw: "https://localhost./health", wantDirectLoopback: true, wantTargetKept: true},
	}
	for _, tc := range allowed {
		ep, err := validateEndpointURL(tc.raw)
		if err != nil {
			t.Errorf("validateEndpointURL(%q) unexpected error: %v", tc.raw, err)
			continue
		}
		if ep.allowDirectLoopback != tc.wantDirectLoopback {
			t.Errorf("validateEndpointURL(%q) allowDirectLoopback = %v, want %v", tc.raw, ep.allowDirectLoopback, tc.wantDirectLoopback)
		}
		got := normalizeTargetURL(tc.raw)
		if tc.wantTargetKept && got == "" {
			t.Errorf("normalizeTargetURL(%q) = empty, want normalized URL", tc.raw)
		}
		if !tc.wantTargetKept && got != "" {
			t.Errorf("normalizeTargetURL(%q) = %q, want empty for non-https URL", tc.raw, got)
		}
	}

	dialCases := []struct {
		name     string
		addr     string
		wantErr  error
		wantDial string
	}{
		{name: "single trailing dot localhost dials loopback", addr: "localhost.:8080", wantDial: "127.0.0.1:8080"},
		{name: "uppercase trailing dot localhost dials loopback", addr: "LOCALHOST.:8080", wantDial: "127.0.0.1:8080"},
		{name: "double trailing dot localhost blocked", addr: "localhost..:8080", wantErr: errEndpointHostBlocked},
		{name: "triple trailing dot localhost blocked", addr: "localhost...:8080", wantErr: errEndpointHostBlocked},
	}
	dialedOK, dialedBlocked := 0, 0
	for _, tc := range dialCases {
		t.Run(tc.name, func(t *testing.T) {
			var dialed []string
			v := &Verifier{
				lookupIP: func(context.Context, string) ([]netip.Addr, error) {
					return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
				},
				dialRaw: func(_ context.Context, _ string, addr string) (net.Conn, error) {
					dialed = append(dialed, addr)
					return &recordingConn{name: addr}, nil
				},
			}
			conn, err := v.safeDialContext(dialPolicyContext(dialTargetPolicy{allowDirectLoopback: true}), "tcp", tc.addr)
			if tc.wantErr != nil {
				if conn != nil || !errors.Is(err, tc.wantErr) || len(dialed) != 0 {
					t.Fatalf("safeDialContext(%q) = (%#v, %v) dialed=%v, want blocked", tc.addr, conn, err, dialed)
				}
				dialedBlocked++
				return
			}
			if err != nil || conn == nil || len(dialed) != 1 || dialed[0] != tc.wantDial {
				t.Fatalf("safeDialContext(%q) = (%#v, %v) dialed=%v, want %s", tc.addr, conn, err, dialed, tc.wantDial)
			}
			dialedOK++
		})
	}
	if dialedOK == 0 || dialedBlocked == 0 || dialedOK+dialedBlocked != len(dialCases) {
		t.Fatalf("observation mismatch: ok=%d blocked=%d cases=%d", dialedOK, dialedBlocked, len(dialCases))
	}
}

// TestHostNormalizationAndLoopbackProxySeededProperties verifies host-name
// normalization, loopback plain-HTTP policy, proxy skipping and dial-time
// loopback handling over 16 deterministic seeds with post-call coverage gates.
func TestHostNormalizationAndLoopbackProxySeededProperties(t *testing.T) {
	const (
		seeds      = 16
		iterations = 32
		total      = seeds * iterations
	)
	proxyURL, err := url.Parse("http://proxy.example:8118")
	if err != nil {
		t.Fatal(err)
	}
	spellings := []string{"localhost", "LOCALHOST", "LocalHost", "localhost.", "LOCALHOST."}
	var (
		dnsAllowed, dnsRejected            int
		singleDotAllowed, multiDotRejected int
		loopbackHTTPAllowed                int
		loopbackProxySkipped               int
		remoteProxyUsed                    int
		dialAllowed, dialBlocked           int
	)
	for seedIdx := 0; seedIdx < seeds; seedIdx++ {
		rng := rand.New(rand.NewSource(20261230 + int64(seedIdx)*104729))
		for iter := 0; iter < iterations; iter++ {
			labelCount := 1 + rng.Intn(3)
			labels := make([]string, labelCount)
			for i := range labels {
				n := 1 + rng.Intn(12)
				var b strings.Builder
				for j := 0; j < n; j++ {
					b.WriteByte(byte('a' + rng.Intn(26)))
				}
				labels[i] = b.String()
			}
			base := strings.Join(labels, ".")
			if rng.Intn(2) == 0 {
				base = strings.ToUpper(base[:1]) + base[1:]
			}
			dots := rng.Intn(4)
			rawHost := base + strings.Repeat(".", dots)
			wantValid := dots <= 1
			canon, ok := canonicalEndpointHost(rawHost)
			if ok != wantValid {
				t.Fatalf("seed %d iter %d: canonicalEndpointHost(%q) ok = %v, want %v", seedIdx, iter, rawHost, ok, wantValid)
			}
			if ok && canon != strings.ToLower(base) {
				t.Fatalf("seed %d iter %d: canonicalEndpointHost(%q) = %q, want %q", seedIdx, iter, rawHost, canon, strings.ToLower(base))
			}
			_, valErr := validateEndpointURL("https://" + rawHost + "/health")
			target := normalizeTargetURL("https://" + rawHost + "/dash")
			if wantValid {
				if valErr != nil {
					t.Fatalf("seed %d iter %d: validateEndpointURL(%q) = %v, want nil", seedIdx, iter, rawHost, valErr)
				}
				if target != "https://"+rawHost+"/dash" {
					t.Fatalf("seed %d iter %d: normalizeTargetURL(%q) = %q", seedIdx, iter, rawHost, target)
				}
				dnsAllowed++
				if dots == 1 {
					singleDotAllowed++
				}
			} else {
				if !errors.Is(valErr, errInvalidEndpointURL) {
					t.Fatalf("seed %d iter %d: validateEndpointURL(%q) error = %v, want invalid endpoint url", seedIdx, iter, rawHost, valErr)
				}
				if target != "" {
					t.Fatalf("seed %d iter %d: normalizeTargetURL(%q) = %q, want empty", seedIdx, iter, rawHost, target)
				}
				dnsRejected++
				multiDotRejected++
			}

			spelling := spellings[rng.Intn(len(spellings))]
			ep, valErr := validateEndpointURL("http://" + spelling + ":8080/health")
			if valErr != nil || ep.url.Scheme != "http" || !ep.allowDirectLoopback {
				t.Fatalf("seed %d iter %d: loopback spelling %q -> ep=%+v err=%v", seedIdx, iter, spelling, ep, valErr)
			}
			loopbackHTTPAllowed++

			var proxyCalls atomic.Int32
			v := &Verifier{proxyFunc: func(*http.Request) (*url.URL, error) {
				proxyCalls.Add(1)
				return proxyURL, nil
			}}
			req, reqErr := http.NewRequest(http.MethodGet, "http://"+spelling+":8080/health", nil)
			if reqErr != nil {
				t.Fatal(reqErr)
			}
			req = req.WithContext(context.WithValue(req.Context(), dialContextKey{}, dialTargetPolicy{allowDirectLoopback: true, viaProxy: true, proxyHostPort: "proxy.example:8118"}))
			gotProxy, proxyErr := v.proxyFor(req)
			if proxyErr != nil || gotProxy != nil || proxyCalls.Load() != 0 {
				t.Fatalf("seed %d iter %d: loopback proxyFor(%q) = (%v, %v) calls=%d, want nil/0", seedIdx, iter, spelling, gotProxy, proxyErr, proxyCalls.Load())
			}
			loopbackProxySkipped++

			remoteReq, reqErr := http.NewRequest(http.MethodGet, "https://health.acme.test/health", nil)
			if reqErr != nil {
				t.Fatal(reqErr)
			}
			remoteReq = remoteReq.WithContext(context.WithValue(remoteReq.Context(), dialContextKey{}, dialTargetPolicy{}))
			gotProxy, proxyErr = v.proxyFor(remoteReq)
			if proxyErr != nil || gotProxy == nil || gotProxy.String() != proxyURL.String() || proxyCalls.Load() != 1 {
				t.Fatalf("seed %d iter %d: remote proxyFor = (%v, %v) calls=%d, want %s/1", seedIdx, iter, gotProxy, proxyErr, proxyCalls.Load(), proxyURL)
			}
			remoteProxyUsed++

			var dialed []string
			dv := &Verifier{
				lookupIP: func(context.Context, string) ([]netip.Addr, error) {
					return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
				},
				dialRaw: func(_ context.Context, _ string, addr string) (net.Conn, error) {
					dialed = append(dialed, addr)
					return &recordingConn{name: addr}, nil
				},
			}
			conn, dialErr := dv.safeDialContext(dialPolicyContext(dialTargetPolicy{allowDirectLoopback: true}), "tcp", spelling+":8080")
			if dialErr != nil || conn == nil || len(dialed) != 1 || dialed[0] != "127.0.0.1:8080" {
				t.Fatalf("seed %d iter %d: loopback dial %q = (%v, %v) dialed=%v", seedIdx, iter, spelling, conn, dialErr, dialed)
			}
			dialAllowed++
			badSpelling := "localhost" + strings.Repeat(".", 2+rng.Intn(2))
			conn, dialErr = dv.safeDialContext(dialPolicyContext(dialTargetPolicy{allowDirectLoopback: true}), "tcp", badSpelling+":8080")
			if conn != nil || !errors.Is(dialErr, errEndpointHostBlocked) || len(dialed) != 1 {
				t.Fatalf("seed %d iter %d: multi-dot dial %q = (%v, %v) dialed=%v, want blocked", seedIdx, iter, badSpelling, conn, dialErr, dialed)
			}
			dialBlocked++
		}
	}
	if dnsAllowed == 0 || dnsRejected == 0 || singleDotAllowed == 0 || multiDotRejected == 0 {
		t.Fatalf("dns coverage incomplete: allowed=%d rejected=%d singleDot=%d multiDot=%d", dnsAllowed, dnsRejected, singleDotAllowed, multiDotRejected)
	}
	if dnsAllowed+dnsRejected != total {
		t.Fatalf("dns total = %d, want %d", dnsAllowed+dnsRejected, total)
	}
	if loopbackHTTPAllowed != total || loopbackProxySkipped != total || remoteProxyUsed != total || dialAllowed != total || dialBlocked != total {
		t.Fatalf("loopback coverage incomplete: http=%d proxySkipped=%d remoteProxy=%d dialAllowed=%d dialBlocked=%d want %d each",
			loopbackHTTPAllowed, loopbackProxySkipped, remoteProxyUsed, dialAllowed, dialBlocked, total)
	}
}
