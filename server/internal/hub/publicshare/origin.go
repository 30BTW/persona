package publicshare

import (
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"golang.org/x/net/idna"
)

// CanonicalOrigin validates and canonicalizes an HTTP(S) origin: lowercase host,
// default ports stripped and IPv6 bracketed. It returns "" for anything that is
// not a single canonical origin (userinfo, path, query, fragment, backslashes,
// whitespace or an out-of-range port).
func CanonicalOrigin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.Path != "" || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.ContainsAny(u.Host, "\\ \t\r\n") {
		return ""
	}
	hostname := strings.ToLower(u.Hostname())
	if hostname == "" || strings.HasSuffix(u.Host, ":") {
		return ""
	}
	port := 0
	if rawPort := u.Port(); rawPort != "" {
		var ok bool
		port, ok = parsePort(rawPort)
		if !ok {
			return ""
		}
	}
	host := hostname
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != 0 && !((u.Scheme == "http" && port == 80) || (u.Scheme == "https" && port == 443)) {
		host += ":" + strconv.Itoa(port)
	}
	return u.Scheme + "://" + host
}

// MatchesOriginHost reports whether the request's Host header canonicalizes to origin.
func MatchesOriginHost(r *http.Request, origin string) bool {
	if r == nil {
		return false
	}
	canon := CanonicalOrigin(origin)
	if canon == "" {
		return false
	}
	scheme, _, ok := strings.Cut(canon, "://")
	if !ok {
		return false
	}
	return CanonicalOrigin(scheme+"://"+r.Host) == canon
}

// PublicIP classifies a literal IP address as reachable on the public internet:
// it rejects invalid, non-global-unicast (loopback, link-local, multicast,
// limited broadcast, unspecified), RFC1918/ULA private, CGNAT (RFC 6598), and
// this-network (RFC 1122/6890) addresses. Interface zones are stripped before
// classification so zoned global unicast IPv6 endpoints still classify as
// public; the returned address is unmapped and zoneless.
func PublicIP(ip netip.Addr) (netip.Addr, bool) {
	ip = ip.Unmap().WithZone("")
	if !ip.IsValid() || !ip.IsGlobalUnicast() ||
		ip.IsPrivate() || sharedCarrier.Contains(ip) || thisNetwork.Contains(ip) {
		return netip.Addr{}, false
	}
	return ip, true
}

var (
	// sharedCarrier is the RFC 6598 CGNAT range many VPNs hand out.
	sharedCarrier = netip.MustParsePrefix("100.64.0.0/10")
	// thisNetwork is the RFC 1122/6890 "this network" source-only IPv4 range.
	thisNetwork = netip.MustParsePrefix("0.0.0.0/8")
)

// IsPublicOrigin reports whether raw is a canonical HTTP(S) origin reachable from
// the internet (not a loopback, RFC1918/ULA private, CGNAT/VPN, link-local, or
// local-only hostname).
func IsPublicOrigin(raw string) bool {
	origin := CanonicalOrigin(raw)
	if origin == "" {
		return false
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	host := u.Hostname()
	if host == "" {
		return false
	}
	// Apply UTS #46 validation/folding for non-ASCII hosts and for punycode
	// A-labels (xn--). Invalid IDNA fails closed. Decoding A-labels back to
	// Unicode ensures encoded numeric/local labels are classified by their
	// decoded form rather than the "xn--" spelling. Ordinary ASCII hosts
	// without A-labels keep the existing fast path.
	if !isASCIIHost(host) || strings.Contains(host, "xn--") {
		ascii, err := idna.Lookup.ToASCII(host)
		if err != nil {
			return false
		}
		host = ascii
		if decoded, err := idna.Lookup.ToUnicode(ascii); err == nil {
			host = decoded
		}
	}
	host = strings.ToLower(strings.TrimRight(host, "."))
	if host == "" {
		return false
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.Zone() != "" {
			return false
		}
		_, ok := PublicIP(ip)
		return ok
	}
	if isAmbiguousIPv4Literal(host) {
		return false
	}
	if host == "localhost" || !strings.Contains(host, ".") || strings.HasPrefix(host, ".") || strings.Contains(host, "..") {
		return false
	}
	for _, suffix := range []string{".localhost", ".local", ".home.arpa", ".internal", ".lan", ".localdomain", ".invalid"} {
		if strings.HasSuffix(host, suffix) {
			return false
		}
	}
	return true
}

// isASCIIHost reports whether host contains only ASCII bytes.
func isASCIIHost(host string) bool {
	for i := 0; i < len(host); i++ {
		if host[i] >= 0x80 {
			return false
		}
	}
	return true
}

// isAmbiguousIPv4Literal reports whether host is a dotted, all-numeric literal
// that netip.ParseAddr rejects but URL parsers still interpret as an IPv4
// address using shorthand, octal or hexadecimal notation (e.g. "127.1",
// "192.168.1", "0177.0.0.1", "0x7f.0.0.1"). Such hosts are never public DNS
// names and must fail closed instead of being accepted as hostnames.
func isAmbiguousIPv4Literal(host string) bool {
	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		return false
	}
	for _, label := range labels {
		if !isNumericIPv4Label(label) {
			return false
		}
	}
	return true
}

func isNumericIPv4Label(label string) bool {
	if label == "" {
		return false
	}
	if hex, ok := strings.CutPrefix(strings.ToLower(label), "0x"); ok {
		if hex == "" {
			return false
		}
		for _, c := range hex {
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
				return false
			}
		}
		return true
	}
	for _, c := range label {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// PublicURLOrigin parses an explicit http:// or https:// address whose path is empty or "/".
func PublicURLOrigin(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || !strings.Contains(raw, "://") {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return ""
	}
	return CanonicalOrigin(u.Scheme + "://" + u.Host)
}

// NormalizeSiteInput accepts what a person types: surrounding spaces, a missing scheme
// (https) and one trailing slash; the result is then held to CanonicalOrigin.
func NormalizeSiteInput(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	if u, err := url.Parse(raw); err == nil && u.Path == "/" && u.RawQuery == "" && u.Fragment == "" {
		raw = strings.TrimSuffix(raw, "/")
	}
	return raw
}

// RankOrigin orders candidate sharing origins for default selection: HTTPS, a
// non-IP hostname and a local configured origin rank lower (preferred).
func RankOrigin(origin string, local bool) int {
	u, err := url.Parse(origin)
	if err != nil {
		return 1 << 20
	}
	_, ipErr := netip.ParseAddr(u.Hostname())
	isIP := ipErr == nil
	rank := 0
	if u.Scheme != "https" {
		rank += 4
	}
	if isIP {
		rank += 2
	}
	if !local {
		rank++
	}
	return rank
}

// parsePort parses an all-digit decimal TCP port in 1..65535 without integer wraparound.
func parsePort(s string) (int, bool) {
	if s == "" {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	port, err := strconv.Atoi(s)
	if err != nil || port < 1 || port > 65535 {
		return 0, false
	}
	return port, true
}
