// Package netproxy holds pure proxy validation shared by the node and execution domains.
package netproxy

import (
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"unicode"
)

// LoopbackNoProxy is the loopback bypass list shared by shell proxy discovery.
const LoopbackNoProxy = "localhost,127.0.0.1,::1"

func MergeNoProxy(a, b string) string {
	var out []string
	seen := map[string]bool{}
	for _, h := range strings.FieldsFunc(a+","+b, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) {
		if h == "*" {
			return "*"
		}
		if k := strings.ToLower(h); !seen[k] {
			seen[k] = true
			out = append(out, h)
		}
	}
	return strings.Join(out, ",")
}

func HasUnsafeASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b <= 0x20 || b >= 0x7f {
			return true
		}
	}
	return false
}

func NormalizeNoProxyToken(raw string, allowBareHost bool) string {
	s := strings.Trim(raw, " \t")
	if s == "" || strings.EqualFold(s, "<local>") {
		return ""
	}
	if s == "*" {
		return "*"
	}
	if HasUnsafeASCII(s) || strings.ContainsAny(s, ",;'\"\\<>@?=#") {
		return ""
	}
	if strings.Contains(s, "/") {
		if _, err := netip.ParsePrefix(s); err == nil {
			return s
		}
		if expanded, ok := ExpandShorthandIPv4CIDR(s); ok {
			return expanded
		}
		return ""
	}
	if strings.HasPrefix(s, "*.") {
		s = s[1:]
	}
	if strings.Contains(s, "*") {
		return ""
	}
	validHost := func(h string) bool {
		if allowBareHost {
			return IsValidShellNoProxyHost(h)
		}
		return IsValidNoProxySuffixOrLocalhost(h)
	}
	if strings.HasPrefix(s, "[") {
		if strings.HasSuffix(s, "]") {
			inner := s[1 : len(s)-1]
			if addr, err := netip.ParseAddr(inner); err == nil && addr.Is6() && addr.Zone() == "" {
				return addr.String()
			}
			return ""
		}
		host, port, err := net.SplitHostPort(s)
		if err != nil {
			return ""
		}
		portStr, ok := ParseValidPort(port)
		if !ok {
			return ""
		}
		if addr, err := netip.ParseAddr(host); err == nil && addr.Is6() && addr.Zone() == "" {
			return net.JoinHostPort(addr.String(), portStr)
		}
		return ""
	}
	if addr, err := netip.ParseAddr(s); err == nil {
		if addr.Zone() != "" {
			return ""
		}
		return addr.String()
	}
	if strings.Contains(s, ":") {
		host, port, err := net.SplitHostPort(s)
		if err != nil {
			return ""
		}
		portStr, ok := ParseValidPort(port)
		if !ok {
			return ""
		}
		if addr, err := netip.ParseAddr(host); err == nil && addr.Is4() {
			return net.JoinHostPort(addr.String(), portStr)
		}
		if validHost(host) {
			return host + ":" + portStr
		}
		return ""
	}
	if validHost(s) {
		return s
	}
	return ""
}

func ExpandShorthandIPv4CIDR(raw string) (string, bool) {
	host, maskStr, ok := strings.Cut(raw, "/")
	if !ok || host == "" || !IsASCIIUint(maskStr) {
		return "", false
	}
	mask, err := strconv.Atoi(maskStr)
	if err != nil || mask < 0 || mask > 32 {
		return "", false
	}
	parts := strings.Split(host, ".")
	if len(parts) < 1 || len(parts) > 3 {
		return "", false
	}
	octets := make([]string, 0, 4)
	for _, part := range parts {
		if !IsASCIIUint(part) || (len(part) > 1 && part[0] == '0') {
			return "", false
		}
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 || n > 255 {
			return "", false
		}
		octets = append(octets, strconv.Itoa(n))
	}
	for len(octets) < 4 {
		octets = append(octets, "0")
	}
	candidate := strings.Join(octets, ".") + "/" + strconv.Itoa(mask)
	if _, err := netip.ParsePrefix(candidate); err != nil {
		return "", false
	}
	return candidate, true
}

func IsValidNoProxySuffixOrLocalhost(s string) bool {
	if strings.EqualFold(s, "localhost") {
		return true
	}
	if !strings.HasPrefix(s, ".") || s == "." {
		return false
	}
	return IsValidHostname(s[1:])
}

func IsValidShellNoProxyHost(s string) bool {
	if s == "" || s == "." {
		return false
	}
	if strings.HasPrefix(s, ".") {
		return IsValidHostname(s[1:])
	}
	return IsValidHostname(s)
}

func IsValidHostname(host string) bool {
	h := strings.TrimSuffix(host, ".")
	if h == "" || len(h) > 253 {
		return false
	}
	labels := strings.Split(h, ".")
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 {
			return false
		}
		if !IsASCIIAlnum(label[0]) || !IsASCIIAlnum(label[len(label)-1]) {
			return false
		}
		for i := 0; i < len(label); i++ {
			b := label[i]
			if !IsASCIIAlnum(b) && b != '-' {
				return false
			}
		}
	}
	// Reject numeric-only TLDs / bogus dotted-quad IPs (valid IPv4 literals are handled via netip.ParseAddr).
	return !IsASCIIUint(labels[len(labels)-1])
}

func IsValidIPv6Zone(zone string) bool {
	if zone == "" {
		return false
	}
	for i := 0; i < len(zone); i++ {
		b := zone[i]
		if !IsASCIIAlnum(b) && b != '.' && b != '-' && b != '_' {
			return false
		}
	}
	return true
}

func ParseValidPort(s string) (string, bool) {
	if !IsASCIIUint(s) || (len(s) > 1 && s[0] == '0') {
		return "", false
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > 65535 {
		return "", false
	}
	return strconv.Itoa(n), true
}

func IsASCIIUint(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func IsASCIIAlnum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func ValidateShellProxyURL(raw string) string {
	s := strings.Trim(raw, " \t")
	if s == "" || HasUnsafeASCII(s) {
		return ""
	}
	parseTarget := s
	if !strings.Contains(s, "://") {
		host, port, err := net.SplitHostPort(s)
		if err != nil || host == "" || strings.Contains(host, "@") {
			return ""
		}
		if _, ok := ParseValidPort(port); !ok {
			return ""
		}
		parseTarget = "http://" + s
	}
	u, err := url.Parse(parseTarget)
	if err != nil || u.Host == "" || strings.HasSuffix(u.Host, ":") {
		return ""
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "socks", "socks4", "socks4a", "socks5", "socks5h":
	default:
		return ""
	}
	if (u.Path != "" && u.Path != "/") || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" || strings.Contains(s, "#") {
		return ""
	}
	if port := u.Port(); port != "" {
		if _, ok := ParseValidPort(port); !ok {
			return ""
		}
	}
	host := u.Hostname()
	if host == "" {
		return ""
	}
	bracketed := strings.HasPrefix(u.Host, "[")
	if addr, err := netip.ParseAddr(host); err == nil {
		if bracketed && !addr.Is6() {
			return ""
		}
		if addr.Is6() && addr.Zone() != "" && !IsValidIPv6Zone(addr.Zone()) {
			return ""
		}
	} else if bracketed || !IsValidHostname(host) {
		return ""
	}
	return s
}

func SanitizeShellNoProxy(raw string) string {
	var out []string
	seen := map[string]bool{}
	for _, part := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' }) {
		norm := NormalizeNoProxyToken(part, true)
		if norm == "" {
			continue
		}
		if norm == "*" {
			return "*"
		}
		low := strings.ToLower(norm)
		if !seen[low] {
			seen[low] = true
			out = append(out, norm)
		}
	}
	return strings.Join(out, ",")
}
