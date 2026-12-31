package netaddr

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

type fakeResolver struct {
	ips []net.IPAddr
	err error
}

func (f fakeResolver) LookupIPAddr(context.Context, string) ([]net.IPAddr, error) {
	return f.ips, f.err
}

func ip(s string) net.IPAddr { return net.IPAddr{IP: net.ParseIP(s)} }

func TestValidateAcceptsPublicHTTP(t *testing.T) {
	for _, raw := range []string{
		"https://example.com/a?b=1#c",
		"http://example.com:8080/path",
		"HTTPS://Example.COM/",
		"https://93.184.216.34:443/", // public IPv4 literal
	} {
		d, err := Validate(raw, false, WithResolver(fakeResolver{err: errors.New("no dns")}))
		if err != nil {
			t.Fatalf("%q: %v", raw, err)
		}
		if d.classification != ClassPublic {
			t.Fatalf("%q: classification=%v", raw, d.classification)
		}
		if d.host == "" {
			t.Fatalf("%q: empty host", raw)
		}
	}
}

func TestValidateRejectsUnsafeSchemesAndCharacters(t *testing.T) {
	bad := []string{
		"file:///etc/passwd",
		"smb://host/share",
		"javascript:alert(1)",
		"data:text/html,<script>",
		"ftp://example.com",
		"https://user:pass@example.com/",
		"https://user@example.com/",
		"https://example.com/a b",
		"https://example.com/a\tb",
		"https://example.com/a\nb",
		"https://example.com\\@evil.com/",
		"https://",
		"not a url",
		"",
		"https://example.com:99999/",
		"https://example.com:abc/",
	}
	for _, raw := range bad {
		if _, err := Validate(raw, true, WithResolver(fakeResolver{})); !errors.Is(err, ErrInvalidURL) {
			t.Fatalf("%q: want ErrInvalidURL, got %v", raw, err)
		}
	}
}

func TestValidateLength(t *testing.T) {
	long := "https://example.com/" + string(make([]byte, MaxURLLength))
	if _, err := Validate(long, false); !errors.Is(err, ErrInvalidURL) {
		t.Fatalf("want invalid for overlong URL, got %v", err)
	}
}

func TestMetadataAlwaysBlocked(t *testing.T) {
	for _, raw := range []string{
		"http://169.254.169.254/latest/meta-data/",
		"http://169.254.169.254:8080/",
		"http://[fd00:ec2::254]/",
		"http://metadata.google.internal/computeMetadata/v1/",
		"https://metadata.azure.com/metadata/instance",
		"http://100.100.100.200/latest/meta-data/",
		"http://169.254.42.42/latest/meta-data/", // Scaleway
	} {
		_, err := Validate(raw, true) // explicit private opt-in must not unlock metadata
		if !errors.Is(err, ErrMetadataBlocked) {
			t.Fatalf("%q: want metadata block even with allowPrivate, got %v", raw, err)
		}
	}
}

func TestUnicodeDotHostNormalization(t *testing.T) {
	// Browsers apply IDNA/domain mapping to ideographic/full-width dots and full-width letters and digits, so these
	// must classify like their ASCII equivalents rather than as ordinary DNS names.
	for _, raw := range []string{
		"http://169。254。169。254/latest/meta-data/",
		"http://169．254．169．254/",
		"http://169｡254｡169｡254/",
		"http://169。254。0。23/",
		"http://metadata。google。internal/computeMetadata/v1/",
		"http://ｍｅｔａｄａｔａ。google。internal/",
	} {
		if _, err := Validate(raw, true); !errors.Is(err, ErrMetadataBlocked) {
			t.Fatalf("%q: want metadata block after Unicode normalization, got %v", raw, err)
		}
	}

	if _, err := Validate("http://10。0。0。5/", false); !errors.Is(err, ErrPrivateBlocked) {
		t.Fatalf("unicode-dot private literal should require consent, got %v", err)
	}
	d, err := Validate("http://10。0。0。5/", true)
	if err != nil || d.classification != ClassPrivate {
		t.Fatalf("consented unicode-dot literal should classify private, got %v %v", d, err)
	}
	if got := d.AuditHost()["host"]; got != "10.0.0.5" {
		t.Fatalf("audit host not normalized to ASCII: %v", got)
	}

	// A trailing ideographic dot is the same FQDN separator as ASCII: it is trimmed for DNS names and metadata is
	// still hard-blocked. On an IP literal it remains a non-canonical trailing-dot form and is refused.
	if _, err := Validate("http://169.254.169.254。/", true); !errors.Is(err, ErrInvalidURL) {
		t.Fatalf("trailing fullwidth dot on an IP literal should be invalid, got %v", err)
	}
	if _, err := Validate("http://metadata.google.internal。/", true); !errors.Is(err, ErrMetadataBlocked) {
		t.Fatalf("trailing fullwidth dot on a metadata host should be blocked, got %v", err)
	}
}

func TestHexOnlyDNSLabelsAreNotIPLiterals(t *testing.T) {
	for _, host := range []string{"face.cafe", "dead.beef", "cafe.face"} {
		if isIPLiteralish(host) {
			t.Fatalf("%s is a valid hex-letter DNS name and must not be treated as an IP literal", host)
		}
	}
	for _, host := range []string{"0x7f.0.0.1", "0177.0.0.1", "127.1", "2130706433"} {
		if !isIPLiteralish(host) {
			t.Fatalf("%s must be recognized as an IP attempt", host)
		}
	}
	r := fakeResolver{ips: []net.IPAddr{ip("93.184.216.34")}}
	d, err := Validate("http://face.cafe/", false, WithResolver(r))
	if err != nil {
		t.Fatalf("hex-only DNS label should resolve as a name, got %v", err)
	}
	if d.classification != ClassPublic {
		t.Fatalf("want public classification for face.cafe, got %q", d.classification)
	}
}

func TestRequireResolutionFailsClosed(t *testing.T) {
	for _, resolver := range []fakeResolver{{err: errors.New("nxdomain")}, {}} {
		_, err := Validate("https://example.com/", false, WithRequireResolution(), WithResolver(resolver))
		if !errors.Is(err, ErrResolutionFailed) {
			t.Fatalf("want ErrResolutionFailed, got %v", err)
		}
	}
	// Without the option, a lookup failure still allows the browser to resolve as before.
	d, err := Validate("https://example.com/", false, WithResolver(fakeResolver{err: errors.New("nxdomain")}))
	if err != nil || d.classification != ClassPublic {
		t.Fatalf("resolution failure should remain non-blocking, got %v %v", d, err)
	}
}

func TestCheckResolutionRejectsRebindingAndRestrictedAnswers(t *testing.T) {
	dec, err := Validate("https://example.com/", false,
		WithRequireResolution(), WithResolver(fakeResolver{ips: []net.IPAddr{ip("93.184.216.34")}}))
	if err != nil {
		t.Fatal(err)
	}
	if err := dec.CheckResolution([]net.IPAddr{ip("93.184.216.34")}, false); err != nil {
		t.Fatalf("same public set should pass, got %v", err)
	}
	if err := dec.CheckResolution([]net.IPAddr{ip("93.184.216.35")}, false); !errors.Is(err, ErrResolutionChanged) {
		t.Fatalf("changed set should be ErrResolutionChanged, got %v", err)
	}
	if err := dec.CheckResolution([]net.IPAddr{ip("10.0.0.9")}, false); !errors.Is(err, ErrPrivateBlocked) {
		t.Fatalf("private answer should be blocked, got %v", err)
	}
	if err := dec.CheckResolution([]net.IPAddr{ip("169.254.169.254")}, true); !errors.Is(err, ErrMetadataBlocked) {
		t.Fatalf("metadata answer must stay blocked even with consent, got %v", err)
	}
}

func TestCanonicalURLNormalizesUnicodeDots(t *testing.T) {
	d, err := Validate("http://face。cafe/path?q=1#f", false,
		WithResolver(fakeResolver{ips: []net.IPAddr{ip("93.184.216.34")}}))
	if err != nil {
		t.Fatal(err)
	}
	if got := d.CanonicalURL(); got != "http://face.cafe/path?q=1#f" {
		t.Fatalf("canonical URL = %q", got)
	}
}

func TestPrivateNetworkRequiresConsent(t *testing.T) {
	private := []string{
		"http://127.0.0.1:3000/",
		"http://localhost:3000/",
		"http://10.0.0.5/",
		"http://172.16.0.1/",
		"http://192.168.1.1/",
		"http://169.254.1.1/",
		"http://[fe80::1]/",
		"http://[::1]/",
	}
	for _, raw := range private {
		if _, err := Validate(raw, false); !errors.Is(err, ErrPrivateBlocked) {
			t.Fatalf("%q: want private block by default, got %v", raw, err)
		}
		d, err := Validate(raw, true)
		if err != nil || d.classification != ClassPrivate {
			t.Fatalf("%q: explicit consent should allow, got %v %v", raw, d, err)
		}
	}
}

func TestUnspecifiedULALinkLocalAndMulticastBlocked(t *testing.T) {
	private := []string{
		"http://0.0.0.0/",         // unspecified IPv4
		"http://[::]/",            // unspecified IPv6
		"http://[fd12::1]/",       // IPv6 unique-local (fc00::/7)
		"http://224.0.0.1/",       // IPv4 multicast
		"http://[ff02::1]/",       // IPv6 link-local multicast
		"http://239.255.255.255/", // IPv4 admin-scoped multicast
	}
	for _, raw := range private {
		if _, err := Validate(raw, false); !errors.Is(err, ErrPrivateBlocked) {
			t.Fatalf("%q: want private block by default, got %v", raw, err)
		}
		d, err := Validate(raw, true)
		if err != nil || d.classification != ClassPrivate {
			t.Fatalf("%q: explicit consent should allow, got %v %v", raw, d, err)
		}
	}
}

func TestDNSResolutionClassification(t *testing.T) {
	// A public name that resolves to a private address is treated as private (SSRF/DNS rebinding).
	r := fakeResolver{ips: []net.IPAddr{ip("10.1.2.3")}}
	if _, err := Validate("https://rebind.example/", false, WithResolver(r)); !errors.Is(err, ErrPrivateBlocked) {
		t.Fatalf("want private block for rebinding name, got %v", err)
	}
	d, err := Validate("https://rebind.example/", true, WithResolver(r))
	if err != nil || !d.resolvedPrivate {
		t.Fatalf("consent should allow and mark resolved private, got %v %v", d, err)
	}

	// A name resolving to metadata is hard-blocked even with consent.
	m := fakeResolver{ips: []net.IPAddr{ip("169.254.169.254")}}
	if _, err := Validate("http://metadata.example/", true, WithResolver(m)); !errors.Is(err, ErrMetadataBlocked) {
		t.Fatalf("want metadata block via DNS, got %v", err)
	}

	// A name resolving publicly is public.
	pub := fakeResolver{ips: []net.IPAddr{ip("93.184.216.34")}}
	if d, err := Validate("https://example.com/", false, WithResolver(pub)); err != nil || d.classification != ClassPublic {
		t.Fatalf("want public, got %v %v", d, err)
	}
}

func TestAuditHostOmitsSecrets(t *testing.T) {
	d, err := Validate("https://example.com:8443/path?q=1#frag", false, WithResolver(fakeResolver{err: errors.New("x")}))
	if err != nil {
		t.Fatal(err)
	}
	audit := d.AuditHost()
	if audit["host"] != "example.com" || audit["port"] != "8443" {
		t.Fatalf("unexpected audit %v", audit)
	}
	for k := range audit {
		if k == "error" || k == "query" || k == "fragment" {
			t.Fatalf("audit leaked %s", k)
		}
	}
}

func TestNonCanonicalAndZoneIPsRejected(t *testing.T) {
	bad := []string{
		"http://169.254.169.254./",
		"http://127.0.0.1./",
		"http://2130706433/",
		"http://0177.0.0.1/",
		"http://0x7f000001/",
		"http://0x7f.0.0.1/",
		"http://127.1/",
		"http://[fe80::1%eth0]/",
		"http://[fe80::1%25eth0]/",
	}
	for _, raw := range bad {
		if _, err := Validate(raw, true); !errors.Is(err, ErrInvalidURL) {
			t.Fatalf("%q: want ErrInvalidURL, got %v", raw, err)
		}
	}
}

func TestCGNATAndTencentMetadata(t *testing.T) {
	if _, err := Validate("http://100.64.0.1/", false); !errors.Is(err, ErrPrivateBlocked) {
		t.Fatalf("CGNAT default blocked: %v", err)
	}
	d, err := Validate("http://100.64.0.1/", true)
	if err != nil || d.classification != ClassPrivate {
		t.Fatalf("CGNAT explicit allow: %v %v", d, err)
	}
	for _, raw := range []string{
		"http://169.254.0.23/latest/meta-data/",
		"http://metadata.tencentyun.com/latest/meta-data/",
	} {
		if _, err := Validate(raw, true); !errors.Is(err, ErrMetadataBlocked) {
			t.Fatalf("%q metadata hard block even with consent: %v", raw, err)
		}
	}
}

// TestValidatePropertyInvariants is a property test over malformed, public, private, metadata and
// cloud-literal hosts and random URLs. Every generated input must satisfy the same policy invariants.
func TestValidatePropertyInvariants(t *testing.T) {
	validators := []string{"http", "https", "ftp", "file", "javascript"}
	publicHosts := []string{"example.com", "www.example.org", "8.8.8.8", "93.184.216.34"}
	privateHosts := []string{
		"127.0.0.1", "10.0.0.1", "172.16.4.4", "192.168.1.1", "169.254.10.10",
		"100.64.0.1", "100.127.255.255", "0.0.0.0", "[::1]", "[::]", "[fd12::1]",
		"[fe80::1]", "224.0.0.1", "[ff02::1]", "239.255.255.255",
	}
	metadataHosts := []string{
		"169.254.169.254", "169.254.0.23", "169.254.42.42", "100.100.100.200",
		"metadata.tencentyun.com", "metadata.google.internal", "[fd00:ec2::254]",
	}
	malformedHosts := []string{
		"2130706433", "0177.0.0.1", "0x7f000001", "127.1",
		"169.254.169.254.", "[fe80::1%eth0]",
	}
	pools := [][]string{publicHosts, privateHosts, metadataHosts, malformedHosts}

	rapid.Check(t, func(t *rapid.T) {
		scheme := rapid.SampledFrom(validators).Draw(t, "scheme")
		pool := rapid.IntRange(0, len(pools)-1).Draw(t, "pool")
		host := rapid.SampledFrom(pools[pool]).Draw(t, "host")
		allowPrivate := rapid.Bool().Draw(t, "allowPrivate")
		path := rapid.StringMatching(`/[a-z0-9/]{0,12}`).Draw(t, "path")
		query := rapid.StringMatching(`[a-z0-9]{0,10}`).Draw(t, "query")
		raw := fmt.Sprintf("%s://%s%s?secret=%s#frag", scheme, host, path, query)

		dec, err := Validate(raw, allowPrivate, WithResolver(fakeResolver{err: errors.New("no dns")}))

		if scheme != "http" && scheme != "https" {
			if !errors.Is(err, ErrInvalidURL) {
				t.Fatalf("%s: unsupported scheme must be invalid, got %v", raw, err)
			}
			return
		}
		switch pool {
		case 1: // private literals
			if !allowPrivate {
				if !errors.Is(err, ErrPrivateBlocked) {
					t.Fatalf("%s: want private block, got %v", raw, err)
				}
			} else if err != nil || dec == nil || dec.classification != ClassPrivate {
				t.Fatalf("%s: private host with consent should pass, dec=%v err=%v", raw, dec, err)
			}
		case 2: // metadata is hard-blocked regardless of consent
			if !errors.Is(err, ErrMetadataBlocked) {
				t.Fatalf("%s: metadata must be blocked even with consent, got %v", raw, err)
			}
			if dec == nil || dec.classification != ClassMetadata {
				t.Fatalf("%s: metadata decision must be classified", raw)
			}
		case 3: // non-canonical IP attempts fail closed
			if !errors.Is(err, ErrInvalidURL) {
				t.Fatalf("%s: malformed IP literal must be invalid, got %v", raw, err)
			}
		default: // public
			if err != nil {
				t.Fatalf("%s: public host should pass with fake resolver, got %v", raw, err)
			}
			if dec == nil || dec.classification != ClassPublic {
				t.Fatalf("%s: public classification expected, dec=%v", raw, dec)
			}
		}

		if dec != nil {
			audit := dec.AuditHost()
			for key := range audit {
				switch key {
				case "scheme", "host", "port":
				default:
					t.Fatalf("%s: audit host leaked field %q: %v", raw, key, audit)
				}
			}
			// The audit row may only carry scheme/host/port, and host is the bare hostname, never the URL with
			// path/query/fragment/userinfo. Compare structurally instead of substring matching (a short query token
			// can coincidentally occur inside a hostname).
			if host, ok := audit["host"].(string); ok {
				parsed, perr := url.Parse(raw)
				if perr == nil && host != strings.ToLower(parsed.Hostname()) {
					t.Fatalf("%s: audit host %q must equal hostname %q: %v", raw, host, parsed.Hostname(), audit)
				}
				if strings.ContainsAny(host, "/?#@") {
					t.Fatalf("%s: audit host contains URL delimiters: %v", raw, audit)
				}
			}
		}
	})
}
