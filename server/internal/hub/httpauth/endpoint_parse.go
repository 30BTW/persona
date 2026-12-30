package httpauth

import (
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// endpointRecord is one hub URL, ordered by the preferred connection path. The wire
// record (with its JSON tags) is shared with the root's discovery response
// through an exported alias so both sides encode the same shape.
type endpointRecord struct {
	URL    string    `json:"url"`
	Kind   string    `json:"kind"` // ipv6 | name | lan | ipv4
	Port   int       `json:"port"`
	Scheme string    `json:"scheme"`
	SeenAt time.Time `json:"seen_at"`
}

// EndpointWire is the exported alias over the unexported record.
type EndpointWire = endpointRecord

// Parse validates one configured advertise address and returns its canonical
// URL and scope. Bare hosts and addresses take scheme and port; paths are
// preserved for reverse-proxy prefixes. Invalid, non-global, zoned or
// credential-bearing candidates are rejected.
func ParseEndpoint(raw, scheme string, port int, now time.Time) (EndpointWire, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return EndpointWire{}, false
	}
	if !strings.Contains(raw, "://") {
		if strings.ContainsAny(raw, "/?#@") {
			return EndpointWire{}, false
		}
		host := raw
		if ip, err := netip.ParseAddr(strings.Trim(raw, "[]")); err == nil {
			host = net.JoinHostPort(ip.String(), strconv.Itoa(port))
		} else if !strings.Contains(raw, ":") {
			host = net.JoinHostPort(raw, strconv.Itoa(port))
		}
		raw = scheme + "://" + host
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return EndpointWire{}, false
	}
	port = 80
	if u.Scheme == "https" {
		port = 443
	}
	if u.Port() != "" {
		port, err = strconv.Atoi(u.Port())
	}
	if err != nil || port < 1 || port > 65535 || strings.HasSuffix(u.Host, ":") {
		return EndpointWire{}, false
	}
	kind, host := "name", strings.ToLower(u.Hostname())
	if ip, err := netip.ParseAddr(u.Hostname()); err == nil {
		ip = ip.Unmap()
		if !ip.IsGlobalUnicast() || ip.Zone() != "" {
			return EndpointWire{}, false
		}
		host = ip.String()
		switch {
		case ip.IsPrivate():
			kind = "lan"
		case ip.Is6():
			kind = "ipv6"
		default:
			kind = "ipv4"
		}
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = net.JoinHostPort(host, strconv.Itoa(port))
	u.Path = strings.TrimRight(u.Path, "/")
	return EndpointWire{URL: u.String(), Kind: kind, Scheme: u.Scheme, Port: port, SeenAt: now}, true
}
