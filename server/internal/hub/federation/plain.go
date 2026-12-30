package federation

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

// PlaintextLinkConfig is the mesh.plaintext subset the peer link admission
// policy reads. The root hub owns the authoritative config; the federation
// component sees a fresh value snapshot on every call.
type meshPlaintextConfig struct {
	Allow     []string
	Advertise []string
}

// PlaintextLinkConfig is the exported alias over the unexported record.
type PlaintextLinkConfig = meshPlaintextConfig

// plainRules are the parsed mesh.plaintext.allow entries.
type plainRules struct {
	any      bool
	prefixes []netip.Prefix
	names    []string
}

func (r plainRules) on() bool { return r.any || len(r.prefixes) > 0 || len(r.names) > 0 }

// parsePlainRules parses mesh.plaintext.allow. A typo makes the whole list
// invalid: callers then leave plaintext links off rather than opening only the
// entries that parsed.
func parsePlainRules(list []string) (plainRules, error) {
	var r plainRules
	for _, raw := range list {
		s := strings.ToLower(strings.TrimSpace(raw))
		switch {
		case s == "":
		case s == "*":
			r.any = true
		case strings.Contains(s, "*") && !strings.HasPrefix(s, "*."):
			p, err := octetWildcard(s)
			if err != nil {
				return plainRules{}, err
			}
			r.prefixes = append(r.prefixes, p)
		default:
			if ps, err := parsePlainCIDRs([]string{s}); err == nil {
				r.prefixes = append(r.prefixes, ps...)
			} else if validHostPattern(s) {
				r.names = append(r.names, strings.TrimSuffix(s, "."))
			} else {
				return plainRules{}, fmt.Errorf("not a network, an address or a host name: %q", raw)
			}
		}
	}
	return r, nil
}

// parsePlainCIDRs parses CIDR/address entries with the same normalization as
// the gateway's ParseCIDRs, without making the peer package depend on it.
func parsePlainCIDRs(list []string) ([]netip.Prefix, error) {
	out := make([]netip.Prefix, 0, len(list))
	for _, raw := range list {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if p, err := netip.ParsePrefix(s); err == nil {
			out = append(out, netip.PrefixFrom(p.Addr().Unmap(), min(p.Bits(), p.Addr().Unmap().BitLen())).Masked())
			continue
		}
		if a, err := netip.ParseAddr(s); err == nil {
			a = a.Unmap().WithZone("")
			out = append(out, netip.PrefixFrom(a, a.BitLen()))
		} else {
			return nil, fmt.Errorf("not a network: %q", s)
		}
	}
	return out, nil
}

// octetWildcard: "192.0.2.*" is 192.0.2.0/24, "198.51.*.*" 198.51.0.0/16; a * only after the fixed octets.
func octetWildcard(s string) (netip.Prefix, error) {
	parts := strings.Split(s, ".")
	bad := fmt.Errorf("a wildcard address is like 192.0.2.* (trailing * octets only): %q", s)
	if len(parts) != 4 {
		return netip.Prefix{}, bad
	}
	var b [4]byte
	fixed := 0
	for i, p := range parts {
		if p == "*" {
			continue
		}
		if fixed != i {
			return netip.Prefix{}, bad
		}
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || n > 255 || p != strconv.Itoa(n) {
			return netip.Prefix{}, bad
		}
		b[i] = byte(n)
		fixed++
	}
	return netip.PrefixFrom(netip.AddrFrom4(b), fixed*8), nil
}

// validHostPattern: a DNS name, optionally starting with "*." (and at least two labels after it).
func validHostPattern(s string) bool {
	s = strings.TrimSuffix(s, ".")
	if rest, ok := strings.CutPrefix(s, "*."); ok {
		if !strings.Contains(rest, ".") {
			return false // "*.com" would be most of the internet
		}
		s = rest
	}
	if s == "" || len(s) > 253 {
		return false
	}
	if last := s[strings.LastIndexByte(s, '.')+1:]; strings.Trim(last, "0123456789") == "" {
		return false // "192.0.2" is a mistyped address, not a name
	}
	for _, l := range strings.Split(s, ".") {
		if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return false
		}
		for _, c := range l {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

// matchName reports whether host (a name, not an address) matches one of the name patterns.
func (r plainRules) matchName(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	for _, n := range r.names {
		if rest, ok := strings.CutPrefix(n, "*"); ok {
			if strings.HasSuffix(host, rest) && len(host) > len(rest) {
				return true
			}
		} else if host == n {
			return true
		}
	}
	return false
}

func (h *peer) plainPeerRules() plainRules {
	cfg := h.Host.PlaintextLinkConfig()
	if len(cfg.Allow) == 0 {
		return plainRules{}
	}
	r, err := parsePlainRules(cfg.Allow)
	if err != nil {
		return plainRules{}
	}
	return r
}

// PlainPeersOn reports whether plaintext links are allowed with something.
func (h *peer) PlainPeersOn() bool { return h.plainPeerRules().on() }

// LogPlaintextConfig logs, once at start, what mesh.plaintext does.
func (h *peer) LogPlaintextConfig() {
	cfg := h.Host.PlaintextLinkConfig()
	if len(cfg.Allow) == 0 {
		return
	}
	r, err := parsePlainRules(cfg.Allow)
	if err != nil {
		h.logf("mesh.plaintext.allow: %v; links to other hubs stay TLS only until it is fixed", err)
		return
	}
	if r.any {
		h.logf("WARNING: mesh.plaintext.allow has \"*\": links with other hubs anywhere, the internet included, may go without TLS (unencrypted, unpinned)")
		return
	}
	h.logf("WARNING: mesh.plaintext.allow is set; links with other hubs at %s may go without TLS (unencrypted, unpinned)",
		strings.Join(cfg.Allow, ", "))
}

// PlainPeerAllowed reports whether ip is in mesh.plaintext.allow. A container's
// gateway never is: it relays connections from anywhere (admin_gateway.go), so
// allowing it would allow everyone.
func (h *peer) PlainPeerAllowed(ip netip.Addr) bool {
	ip = ip.Unmap().WithZone("")
	if !ip.IsValid() || h.Host.IsContainerGateway(ip) {
		return false
	}
	r := h.plainPeerRules()
	if r.any {
		return true
	}
	for _, p := range r.prefixes {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// PlainPeerRequest reports whether a plaintext request for pairing or a link
// (and nothing else) comes from an allowed address.
func (h *peer) PlainPeerRequest(r *http.Request) bool {
	if r.TLS != nil || (r.URL.Path != PeerPath && r.URL.Path != PeerPairPath) {
		return false
	}
	if h.Host.PeerRequestForwarded(r) { // a member's link stream: never a pairing or a link of its own
		return false
	}
	return h.PlainPeerAllowed(requestRemoteIP(r))
}

// IsPlainEndpoint reports whether e is an http:// endpoint.
func IsPlainEndpoint(e string) bool { return strings.HasPrefix(e, "http://") }

// plainBase returns raw as an http:// base URL (scheme and host only), if it is one.
func plainBase(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "http" || u.Host == "" || u.User != nil || strings.Trim(u.Path, "/") != "" ||
		u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	return "http://" + u.Host, true
}

// PlainEndpoints returns the http:// addresses other hubs may use to reach
// this one without TLS: mesh.plaintext.advertise and, with no TLS listener,
// this hub's own plaintext addresses. None while plaintext links are off.
func (h *peer) PlainEndpoints() []string {
	if !h.PlainPeersOn() {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	add := func(raw string) {
		if b, ok := plainBase(raw); ok && !seen[b] {
			seen[b] = true
			out = append(out, b)
		}
	}
	cfg := h.Host.PlaintextLinkConfig()
	for _, raw := range cfg.Advertise {
		add(raw)
	}
	for _, e := range h.endpointList() {
		if e.Scheme == "http" {
			add(e.URL)
		}
	}
	return out
}

// PeerDialable drops the http:// candidates this hub may not dial: all of them
// while plaintext links are off, and those at an address not allowed (a name
// not matching a name rule is checked once it is resolved, PlainPeerDial).
func (h *peer) PeerDialable(eps []string) []string {
	on := h.PlainPeersOn()
	var out []string
	for _, e := range eps {
		if IsPlainEndpoint(e) {
			if !on {
				continue
			}
			if u, err := url.Parse(e); err != nil {
				continue
			} else if ip, err := netip.ParseAddr(u.Hostname()); err == nil && !h.PlainPeerAllowed(ip) {
				continue
			}
		}
		out = append(out, e)
	}
	return out
}

// PlainPeerDial connects to a peer's http:// address, to an allowed one only.
// A name matching a name rule may go to whatever it resolves to (that rule
// trusts the name, and so the DNS answer); any other name is resolved here and
// only its allowed addresses are used.
func (h *peer) PlainPeerDial(ctx context.Context, d *net.Dialer, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	var ips []netip.Addr
	byName := false
	if ip, err := netip.ParseAddr(host); err == nil {
		ips = []netip.Addr{ip}
	} else {
		if !h.PlainPeersOn() {
			return nil, ErrPlainNotAllowed
		}
		byName = h.plainPeerRules().matchName(host)
		if ips, err = net.DefaultResolver.LookupNetIP(ctx, "ip", host); err != nil {
			return nil, err
		}
	}
	var errs []error
	for _, ip := range ips {
		if !byName && !h.PlainPeerAllowed(ip) {
			continue
		}
		c, err := d.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().WithZone("").String(), port))
		if err == nil {
			return c, nil
		}
		errs = append(errs, err)
	}
	if len(errs) == 0 {
		return nil, ErrPlainNotAllowed
	}
	return nil, errors.Join(errs...)
}

// requestRemoteIP parses the peer address from RemoteAddr the same way the
// root ingress helper does.
func requestRemoteIP(r *http.Request) netip.Addr {
	addr := r.RemoteAddr
	if host, _, err := net.SplitHostPort(addr); err == nil {
		addr = host
	}
	ip, _ := netip.ParseAddr(addr)
	return ip.Unmap().WithZone("")
}
