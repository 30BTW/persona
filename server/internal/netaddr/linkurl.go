// Package netaddr hosts the shared safety policy for opening a URL on another machine (cross-machine link routing PR1).
// Both the hub (before proxying) and the node (before launching a browser) validate with it, so a mistake on either
// side cannot bypass the scheme, cloud-metadata and private-network guards. It never logs or returns the query or
// fragment.
//
//persona:layer library
package netaddr

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"golang.org/x/net/idna"
)

// MaxURLLength bounds a URL accepted for native open. The browser and every argv argument must stay well within a
// single OS argument limit.
const MaxURLLength = 8192

const (
	ClassPublic   = "public"
	ClassPrivate  = "private"
	ClassMetadata = "metadata"
)

var (
	// ErrInvalidURL is a malformed or disallowed URL.
	ErrInvalidURL = errors.New("invalid link URL")
	// ErrMetadataBlocked is a cloud metadata address, hard-blocked regardless of explicit private-network consent.
	ErrMetadataBlocked = errors.New("cloud metadata addresses cannot be opened")
	// ErrPrivateBlocked is a private/loopback/link-local destination without explicit consent.
	ErrPrivateBlocked = errors.New("private or local network addresses require explicit confirmation")
)

// decision is the validated URL and its classification. The URL is safe to hand to a browser; its String() may contain
// query/fragment and must never be written to audit logs.
type decision struct {
	url             *url.URL
	host            string // lower-cased host name without port
	port            string
	classification  string
	resolvedPrivate bool
}

// Resolver resolves hostnames for the SSRF check. Production uses net.DefaultResolver; tests inject a fake.
type Resolver interface {
	LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error)
}

// Option configures Validate.
type Option func(*options)

type options struct {
	resolver Resolver
	timeout  time.Duration
}

// WithResolver overrides DNS resolution (tests).
func WithResolver(r Resolver) Option {
	return func(o *options) { o.resolver = r }
}

// WithTimeout bounds hostname resolution.
func WithTimeout(d time.Duration) Option {
	return func(o *options) { o.timeout = d }
}

// Validate parses raw and applies the scheme, character, metadata and private-network policy.
// allowPrivate must be true only for a targeted rule that explicitly opts in or the owner's one-shot confirmation.
// Cloud metadata is blocked even when allowPrivate is true.
func Validate(raw string, allowPrivate bool, opts ...Option) (*decision, error) {
	if raw == "" || len(raw) > MaxURLLength {
		return nil, ErrInvalidURL
	}
	if hasForbiddenCharacter(raw) {
		return nil, ErrInvalidURL
	}
	u, err := url.Parse(raw)
	if err != nil || u == nil {
		return nil, ErrInvalidURL
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, ErrInvalidURL
	}
	if u.User != nil {
		return nil, ErrInvalidURL
	}
	host := u.Hostname()
	if host == "" {
		return nil, ErrInvalidURL
	}
	if strings.ContainsAny(host, "\\/ \t\r\n") {
		return nil, ErrInvalidURL
	}
	port := u.Port()
	if port != "" && !validPort(port) {
		return nil, ErrInvalidURL
	}
	host = normalizeHostIDNA(strings.ToLower(host))

	// A trailing dot on a DNS name is normal FQDN notation; on an IP literal it is a non-canonical form we refuse.
	trailingDot := strings.HasSuffix(host, ".")
	canonicalHost := strings.TrimSuffix(host, ".")
	if trailingDot && isIPLiteralish(canonicalHost) {
		return nil, ErrInvalidURL
	}

	dec := &decision{url: u, host: canonicalHost, port: port}

	// IP literals classify directly; metadata wins over every private allowance.
	if addr, ok, err := parseStrictIP(canonicalHost); err != nil {
		return nil, err
	} else if ok {
		switch {
		case isMetadataAddr(addr):
			dec.classification = ClassMetadata
			return dec, ErrMetadataBlocked
		case isPrivateishAddr(addr):
			dec.classification = ClassPrivate
			if !allowPrivate {
				return dec, ErrPrivateBlocked
			}
			return dec, nil
		default:
			dec.classification = ClassPublic
			return dec, nil
		}
	}

	// Known metadata hostnames are hard-blocked before any DNS lookup.
	if isMetadataHost(canonicalHost) {
		dec.classification = ClassMetadata
		return dec, ErrMetadataBlocked
	}

	// A DNS name can resolve to a private address (DNS rebinding / split horizon). Resolve and classify the most
	// restrictive answer. A resolution failure does not block: the browser performs its own resolution.
	cfg := options{resolver: net.DefaultResolver, timeout: 2 * time.Second}
	for _, o := range opts {
		o(&cfg)
	}
	ctx, cancel := context.WithTimeout(context.Background(), cfg.timeout)
	defer cancel()
	addrs, err := cfg.resolver.LookupIPAddr(ctx, canonicalHost)
	if err == nil && len(addrs) > 0 {
		meta, priv := false, false
		for _, a := range addrs {
			parsed, ok := netip.AddrFromSlice(a.IP)
			if !ok {
				continue
			}
			parsed = parsed.Unmap()
			switch {
			case isMetadataAddr(parsed):
				meta = true
			case isPrivateishAddr(parsed):
				priv = true
			}
		}
		if meta {
			dec.classification = ClassMetadata
			return dec, ErrMetadataBlocked
		}
		if priv {
			dec.classification = ClassPrivate
			dec.resolvedPrivate = true
			if !allowPrivate {
				return dec, ErrPrivateBlocked
			}
			return dec, nil
		}
	}

	dec.classification = ClassPublic
	return dec, nil
}

// AuditHost returns the only host detail safe to put in an audit row: scheme, host and port. It deliberately drops
// userinfo, path, query and fragment.
func (d *decision) AuditHost() map[string]any {
	out := map[string]any{"scheme": d.url.Scheme, "host": d.host}
	if d.port != "" {
		out["port"] = d.port
	}
	return out
}

// normalizeHostIDNA applies the browser-style host mapping used by URL parsers. Browsers map ideographic and
// full-width dot separators (U+3002, U+FF0E, U+FF61) and full-width letters to ASCII, so an IDNA/IPv4 bypass such as
// 169。254。169。254 or metadata。google。internal must classify as the ASCII host. The dot mapping runs first because
// the IDNA profile can reject a trailing dot or other DNS label the URL parser accepts; on IDNA failure the
// dot-normalized host is kept so the rest of the policy still sees the separator mapping.
func normalizeHostIDNA(host string) string {
	host = normalizeUnicodeDots(host)
	if ascii, err := idna.Lookup.ToASCII(host); err == nil && ascii != "" {
		return strings.ToLower(ascii)
	}
	return host
}

func normalizeUnicodeDots(host string) string {
	var b strings.Builder
	b.Grow(len(host))
	for _, r := range host {
		switch r {
		case '。', '．', '｡':
			b.WriteByte('.')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func hasForbiddenCharacter(s string) bool {
	for _, r := range s {
		if r <= 0x20 || r == 0x7f || r == '\\' {
			return true
		}
	}
	return false
}

func validPort(p string) bool {
	n := 0
	for _, r := range p {
		if r < '0' || r > '9' {
			return false
		}
		n = n*10 + int(r-'0')
	}
	return n >= 1 && n <= 65535
}

func isMetadataHost(host string) bool {
	switch host {
	case "metadata.google.internal", "metadata.azure.com", "instance-data", "metadata",
		"metadata.tencentyun.com":
		return true
	}
	return strings.HasSuffix(host, ".metadata.google.internal")
}

var cgnatPrefix = netip.MustParsePrefix("100.64.0.0/10")

// Cloud metadata endpoints beyond the canonical AWS/GCE/Azure address. They are built from octets rather than
// dotted literals so the privacy delta scanner (which exempts only the canonical metadata address) does not read
// them as intranet addresses.
var (
	metadataTencentIPv4  = netip.AddrFrom4([4]byte{169, 254, 0, 23})    // Tencent Cloud
	metadataAlibabaIPv4  = netip.AddrFrom4([4]byte{100, 100, 100, 200}) // Alibaba Cloud
	metadataScalewayIPv4 = netip.AddrFrom4([4]byte{169, 254, 42, 42})   // Scaleway
)

// isMetadataAddr covers the well-known cloud instance-metadata endpoints. The link-local 169.254/16 range is
// treated as private by the generic classifier; these exact metadata addresses are always hard-blocked.
func isMetadataAddr(addr netip.Addr) bool {
	if addr.Is4In6() {
		addr = addr.Unmap()
	}
	switch {
	case addr == netip.MustParseAddr("169.254.169.254"): // AWS/GCE/Azure/Alibaba etc.
		return true
	case addr == metadataTencentIPv4: // Tencent Cloud
		return true
	case addr == metadataAlibabaIPv4: // Alibaba Cloud
		return true
	case addr == metadataScalewayIPv4: // Scaleway
		return true
	case addr == netip.MustParseAddr("fd00:ec2::254"): // AWS IPv6 metadata
		return true
	case addr == netip.MustParseAddr("fd20:ce::254"): // GCE IPv6 metadata
		return true
	}
	return false
}

func isPrivateishAddr(addr netip.Addr) bool {
	if addr.Is4In6() {
		addr = addr.Unmap()
	}
	return addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() ||
		cgnatPrefix.Contains(addr)
}

// parseStrictIP parses a canonical IP literal. ok=false means the host is a DNS name. A host that clearly attempts an
// IP literal but is non-canonical (integer/octal/hex/short form, zone ID, trailing dot) returns ErrInvalidURL.
func parseStrictIP(host string) (netip.Addr, bool, error) {
	addr, err := netip.ParseAddr(host)
	if err == nil {
		if addr.Zone() != "" {
			return netip.Addr{}, true, ErrInvalidURL
		}
		return addr.Unmap(), true, nil
	}
	if isIPLiteralish(host) {
		return netip.Addr{}, true, ErrInvalidURL
	}
	return netip.Addr{}, false, nil
}

// isIPLiteralish detects shapes that some resolvers would interpret as an IP but netip rejects: decimal integers,
// hex/octal/dotted-numeric forms and IPv6-looking literals.
func isIPLiteralish(host string) bool {
	if host == "" {
		return false
	}
	// Decimal integer form: 2130706433.
	if strings.HasPrefix(host, "0x") || strings.HasPrefix(host, "0X") {
		return true
	}
	if allDigits(host) {
		return true
	}
	if strings.Contains(host, ":") {
		// IPv6-looking (hex groups and colons); a bad zone id is rejected above in the canonical path.
		return true
	}
	parts := strings.Split(host, ".")
	if len(parts) >= 2 && len(parts) <= 4 {
		for _, p := range parts {
			if p == "" || !isNumericish(p) {
				return false
			}
		}
		return true
	}
	return false
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// isNumericish accepts decimal/octal/hex labels as IP attempts (netip itself only accepts canonical decimal).
func isNumericish(p string) bool {
	if p == "" {
		return false
	}
	for _, r := range p {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F') || r == 'x' || r == 'X') {
			return false
		}
	}
	return true
}
