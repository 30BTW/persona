package push

import (
	"net"
	"net/netip"
	"net/url"
	"strings"
)

const maxUnifiedPushEndpointLen = 1024

var cgnatPrefix = netip.MustParsePrefix("100.64.0.0/10")

// ValidRelayURL: an https URL (the phone's build config; the hub sends the grant and Live Activity contents there),
// or http to this machine (the end-to-end script's local relay).
func ValidRelayURL(s string) bool {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.RawQuery != "" {
		return false
	}
	switch u.Scheme {
	case "https":
		return true
	case "http":
		ip := net.ParseIP(u.Hostname())
		return u.Hostname() == "localhost" || (ip != nil && ip.IsLoopback())
	}
	return false
}

// IsPublicIP reports whether ip is a globally routable unicast address suitable for outbound UnifiedPush delivery.
func IsPublicIP(ip netip.Addr) bool {
	if !ip.IsValid() {
		return false
	}
	ip = ip.Unmap()
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() || ip.IsUnspecified() || cgnatPrefix.Contains(ip) {
		return false
	}
	return true
}

// ValidUnifiedPushEndpoint reports whether raw is a safe HTTPS UnifiedPush distributor endpoint URL.
// It rejects non-HTTPS schemes, userinfo, fragments, backslashes, localhost names, and non-public IP literals.
func ValidUnifiedPushEndpoint(raw string) bool {
	if raw == "" || len(raw) > maxUnifiedPushEndpointLen || strings.Contains(raw, "\\") {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" {
		return false
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" || host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return false
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return IsPublicIP(ip)
	}
	return true
}
