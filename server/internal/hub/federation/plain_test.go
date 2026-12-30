package federation

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"testing"
	"time"
)

type plainTestHost struct {
	Host
	cfg      PlaintextLinkConfig
	gateways []netip.Addr
}

func (h *plainTestHost) PlaintextLinkConfig() PlaintextLinkConfig { return h.cfg }
func (h *plainTestHost) IsContainerGateway(ip netip.Addr) bool {
	return slices.Contains(h.gateways, ip.Unmap().WithZone(""))
}
func (h *plainTestHost) EndpointList() []EndpointInfo    { return nil }
func (h *plainTestHost) Logf(format string, args ...any) {}

func newPlainPeer(cfg PlaintextLinkConfig, gateways ...netip.Addr) *peer {
	return NewPeer(&plainTestHost{cfg: cfg, gateways: gateways}, &TunnelState{}, nil, nil)
}

// parsePlainRules keeps the exact accepted and rejected rule grammar the root
// suite pinned before the policy moved into the federation owner.
func TestPlainRules(t *testing.T) {
	r, err := parsePlainRules([]string{"192.0.2.*", "198.51.*.*", "198.51.100.7", "2001:db8::/32", "*.Example.com", "hub.example.org."})
	if err != nil {
		t.Fatal(err)
	}
	want := []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("198.51.0.0/16"),
		netip.MustParsePrefix("198.51.100.7/32"), netip.MustParsePrefix("2001:db8::/32")}
	if !slices.Equal(r.prefixes, want) || r.any || !slices.Equal(r.names, []string{"*.example.com", "hub.example.org"}) {
		t.Fatalf("parsed %+v", r)
	}
	for host, ok := range map[string]bool{"a.example.com": true, "a.b.EXAMPLE.com.": true, "example.com": false,
		"badexample.com": false, "hub.example.org": true, "x.hub.example.org": false} {
		if r.matchName(host) != ok {
			t.Errorf("%s matched: %v", host, !ok)
		}
	}
	for _, bad := range []string{"192.*.2.*", "192.0.2", "300.*.*.*", "*.com", "a_b.example.com", "*foo", "192.0.02.*"} {
		if _, err := parsePlainRules([]string{bad}); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if r, _ := parsePlainRules([]string{"*"}); !r.any || !r.on() {
		t.Fatal("* is not everything")
	}
	gw := netip.MustParseAddr("192.0.2.10")
	p := newPlainPeer(PlaintextLinkConfig{Allow: []string{"*"}}, gw)
	if !p.PlainPeerAllowed(netip.MustParseAddr("203.0.113.5")) || p.PlainPeerAllowed(gw) {
		t.Fatal("* should allow any address but a container's gateway")
	}
	// Names are for dialing only: an incoming connection never matches one.
	p = newPlainPeer(PlaintextLinkConfig{Allow: []string{"*.example.com"}})
	if !p.PlainPeersOn() || p.PlainPeerAllowed(netip.MustParseAddr("203.0.113.5")) {
		t.Fatal("a name rule allowed an address")
	}
}

func TestPlainEndpointsRankAndDial(t *testing.T) {
	got := RankEndpoints([]string{"http://[2001:db8::5]:18660/", "https://hub.example.com:18662", "http://hub.example.com:18660",
		"https://[2001:db8::5]:18662", "ftp://x", "http://[2001:db8::5]:18660"})
	want := []string{"https://[2001:db8::5]:18662", "https://hub.example.com:18662", "http://[2001:db8::5]:18660", "http://hub.example.com:18660"}
	if !slices.Equal(got, want) {
		t.Fatalf("ranked %q", got)
	}
	for _, tc := range []struct {
		allow, dialable []string
	}{
		{nil, want[:2]},
		{[]string{"2001:db8::/32"}, want},
		{[]string{"203.0.113.0/24"}, []string{want[0], want[1], want[3]}},
	} {
		p := newPlainPeer(PlaintextLinkConfig{Allow: tc.allow})
		if dialable := p.PeerDialable(got); !slices.Equal(dialable, tc.dialable) {
			t.Fatalf("allowed %v: dialable %q, want %q", tc.allow, dialable, tc.dialable)
		}
	}
	// The loop leaves the last allow list (203.0.113.0/24) in place, so the IPv6
	// address is rejected before the nil dialer would be used.
	p := newPlainPeer(PlaintextLinkConfig{Allow: []string{"203.0.113.0/24"}})
	if _, err := p.PlainPeerDial(context.Background(), nil, "tcp", "[2001:db8::5]:18660"); !errors.Is(err, ErrPlainNotAllowed) {
		t.Fatalf("dialed an address not allowed: %v", err)
	}
	meshEqual(t, "plaintext WebSocket", PeerWSURL("http://192.0.2.1:18660", PeerPath), "ws://192.0.2.1:18660/api/v1/peer")
	meshEqual(t, "TLS WebSocket", PeerWSURL("https://192.0.2.1:18662", PeerPath), "wss://192.0.2.1:18662/api/v1/peer")
	// The same hub still carries the loop's last Allow entry, so plaintext is on while only Advertise changed.
	p = newPlainPeer(PlaintextLinkConfig{
		Allow:     []string{"203.0.113.0/24"},
		Advertise: []string{"http://hub.example.com:18660/", "https://hub.example.com", "http://u@x:1", "http://x:1/path"},
	})
	if e := p.PlainEndpoints(); !slices.Equal(e, []string{"http://hub.example.com:18660"}) {
		t.Fatalf("advertised %q", e)
	}
}

// A host name rule lets the dial go to whatever the name resolves to; without one the resolved address must be
// allowed itself.
func TestPlainPeerDialByName(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	port := strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
	d := &net.Dialer{Timeout: 2 * time.Second}
	ctx := context.Background()
	p := newPlainPeer(PlaintextLinkConfig{Allow: []string{"192.0.2.0/24"}})
	if _, err := p.PlainPeerDial(ctx, d, "tcp", "localhost:"+port); !errors.Is(err, ErrPlainNotAllowed) {
		t.Fatalf("dialed a name resolving outside the list: %v", err)
	}
	p = newPlainPeer(PlaintextLinkConfig{Allow: []string{"localhost"}})
	c, err := p.PlainPeerDial(ctx, d, "tcp", "localhost:"+port)
	if err != nil {
		t.Fatalf("a listed name: %v", err)
	}
	c.Close()
	if _, err := p.PlainPeerDial(ctx, d, "tcp", "127.0.0.1:"+port); !errors.Is(err, ErrPlainNotAllowed) {
		t.Fatalf("a name rule allowed its address: %v", err)
	}
}
