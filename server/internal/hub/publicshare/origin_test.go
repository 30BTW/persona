package publicshare

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestCanonicalOrigin(t *testing.T) {
	for _, origin := range []string{"http://share.example.test:18661", "https://share.example.test"} {
		if got := CanonicalOrigin(origin); got != origin {
			t.Fatalf("CanonicalOrigin(%q) = %q, want %q", origin, got, origin)
		}
	}
	for _, raw := range []string{
		"ftp://share.example.test",
		"http://user:password@share.example.test",
		"http://share.example.test/path",
		"http://share.example.test?token=x",
		"http://share.example.test#fragment",
		"http://share.example.test:",
		"http://share.example.test:70000",
		"http://share.example.test:0",
		"http://share.example.test:00",
		"http://share.example.test:abc",
		"https://share.example.test:18446744073709552059",
		"http://share.example.test:18446744073709551696",
		"http://share.example.test\\@evil.example",
		"http://share.example.test with space",
	} {
		if got := CanonicalOrigin(raw); got != "" {
			t.Fatalf("CanonicalOrigin(%q) = %q, want empty", raw, got)
		}
	}
	cases := []struct {
		raw  string
		want string
	}{
		{raw: "https://Share.Example.Test:443", want: "https://share.example.test"},
		{raw: "https://share.example.test:0443", want: "https://share.example.test"},
		{raw: "http://Share.Example.Test:80", want: "http://share.example.test"},
		{raw: "http://share.example.test:0080", want: "http://share.example.test"},
		{raw: "https://share.example.test:08443", want: "https://share.example.test:8443"},
		{raw: "https://[2001:DB8::1]:443", want: "https://[2001:db8::1]"},
		{raw: "https://[2001:DB8::1]:0443", want: "https://[2001:db8::1]"},
		{raw: "https://[2001:db8::1]:8443", want: "https://[2001:db8::1]:8443"},
		{raw: "https://[2001:DB8::1]:08443", want: "https://[2001:db8::1]:8443"},
	}
	for _, tc := range cases {
		if got := CanonicalOrigin(tc.raw); got != tc.want {
			t.Fatalf("CanonicalOrigin(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestMatchesOriginHost(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "https://share.example.test/admin", nil)
	r.Host = "Share.Example.Test:443"
	if !MatchesOriginHost(r, "https://share.example.test") {
		t.Fatal("mixed-case default-port Host must match canonical origin")
	}
	if !MatchesOriginHost(r, "https://Share.Example.Test:443") {
		t.Fatal("Host must match non-canonical equivalent origin")
	}
	if MatchesOriginHost(r, "https://other.example.test") {
		t.Fatal("unrelated origin matched")
	}
	for _, bad := range []string{"", "share.example.test", "ftp://share.example.test", "https://share.example.test/path"} {
		if MatchesOriginHost(r, bad) {
			t.Fatalf("invalid or empty origin %q must not match", bad)
		}
	}
	if MatchesOriginHost(nil, "https://share.example.test") {
		t.Fatal("nil request must not match")
	}
}

func TestIsPublicOrigin(t *testing.T) {
	private := []string{
		"",
		"http://127.0.0.1:18660",
		"http://localhost:18660",
		"http://" + netip.AddrFrom4([4]byte{192, 168, 1, 10}).String() + ":18660",
		"http://" + netip.AddrFrom4([4]byte{10, 0, 0, 5}).String() + ":18660",
		"http://" + netip.AddrFrom4([4]byte{172, 16, 4, 2}).String() + ":18660",
		"http://" + netip.AddrFrom4([4]byte{100, 64, 1, 2}).String() + ":18660",
		"http://[::1]:18660",
		"http://[fd00::1]:18660",
		"http://my-mac:18660",
		"https://my-mac.local",
		"https://hub.internal",
		"https://router.home.arpa",
		// Non-canonical numeric IPv4 literals that URL parsers resolve to private
		// addresses must fail closed instead of being treated as public hostnames.
		"http://127.1:18660",
		"http://127.0.1:18660",
		"http://10.1:18660",
		"http://192.168.1:18660",
		"http://0177.0.0.1:18660",
		"http://0x7f.0.0.1:18660",
		// UTS #46 compatibility dots and fullwidth digits normalize to loopback
		// or shorthand IPv4; the classifier must normalize before judging.
		"http://127。0.0.1:18660",
		"http://127．1:18660",
		"http://127｡0｡0｡1:18660",
		"http://１２７.０.０.１:18660",
		"http://０ｘ７ｆ．０．０．１:18660",
		"http://0x7f。0.0.1:18660",
		"http://localhost。local",
		"http://foo。local",
		// Trailing compatibility dots must be folded and trimmed after IDNA
		// normalization so a trailing root dot cannot hide the literal.
		"http://localhost。",
		"http://127.0.0.1。:18660",
		"http://foo.local。",
		"http://１２７．０．０．１．:18660",
		"http://０Ｘ７Ｆ．０．０．１:18660",
		// UTS #46 digit mappings beyond fullwidth ASCII (superscript/subscript).
		"http://1²7。0。0。1:18660",
		"http://127。0。0。₁:18660",
		"http://1²7。1:18660",
		// Invalid IDNA (empty label from a doubled compatibility dot) fails closed.
		"http://localhost。。",
		// Punycode A-labels that encode numeric/loopback labels must be validated
		// and decoded instead of skipped by the ASCII fast path.
		"http://xn--127-.xn--0-.xn--0-.xn--1:18660",
	}
	for _, raw := range private {
		if IsPublicOrigin(raw) {
			t.Fatalf("IsPublicOrigin(%q) = true, want false", raw)
		}
	}
	for _, raw := range []string{
		"https://share.example.test",
		"http://203.0.113.7:18660",
		"https://[2001:db8::1]",
		"https://xn--bcher-kva.example",
		"https://bücher.example",
	} {
		if !IsPublicOrigin(raw) {
			t.Fatalf("IsPublicOrigin(%q) = false, want true", raw)
		}
	}
}

func TestPublicURLOriginAndNormalize(t *testing.T) {
	if got := PublicURLOrigin(" https://share.example.test/ "); got != "https://share.example.test" {
		t.Fatalf("PublicURLOrigin slash = %q", got)
	}
	if got := PublicURLOrigin("https://share.example.test/path"); got != "" {
		t.Fatalf("PublicURLOrigin path = %q, want empty", got)
	}
	if got := NormalizeSiteInput(" share.example.test/ "); got != "https://share.example.test" {
		t.Fatalf("NormalizeSiteInput = %q", got)
	}
	if got := NormalizeSiteInput("https://share.example.test/"); got != "https://share.example.test" {
		t.Fatalf("NormalizeSiteInput trailing slash = %q", got)
	}
	if got := NormalizeSiteInput("   "); got != "" {
		t.Fatalf("NormalizeSiteInput blank = %q", got)
	}
}

func TestRankOrigin(t *testing.T) {
	httpsLocal := RankOrigin("https://share.example.test", true)
	httpRemoteIP := RankOrigin("http://203.0.113.7", false)
	if httpsLocal >= httpRemoteIP {
		t.Fatalf("preferred origin rank %d should be lower than %d", httpsLocal, httpRemoteIP)
	}
	if got := RankOrigin("http://[::1", true); got != 1<<20 {
		t.Fatalf("unparseable rank = %d", got)
	}
}

// TestRapidPublicOriginRejectsNumericIPLiterals generates bounded dotted
// numeric hosts in decimal, octal and hexadecimal notation. URL parsers treat
// them as private IPv4 addresses, so the public-origin policy must fail closed
// for every form while ordinary alphabetic domains stay accepted. The checked
// counter is an anti-idle assertion proving the generator exercised the rule.
func TestRapidPublicOriginRejectsNumericIPLiterals(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		checked := 0
		for _, kind := range []string{"decimal", "octal", "hex"} {
			// Decimal shorthand uses 2-3 labels; 4 all-decimal labels are
			// canonical and take the netip path instead.
			maxLabels := 4
			if kind == "decimal" {
				maxLabels = 3
			}
			labels := rapid.IntRange(2, maxLabels).Draw(t, "labels")
			parts := make([]string, labels)
			for i := range parts {
				switch kind {
				case "hex":
					parts[i] = "0x" + rapid.StringMatching(`[0-9a-f]{1,2}`).Draw(t, "hex")
				case "octal":
					parts[i] = "0" + rapid.StringMatching(`[0-7]{1,2}`).Draw(t, "octal")
				default:
					parts[i] = rapid.StringMatching(`[0-9]{1,3}`).Draw(t, "decimal")
				}
			}
			// Sample ASCII and UTS #46 compatibility separators plus an optional
			// trailing compatibility dot so the generator exercises folding and
			// root-dot trimming rather than only the canonical ASCII form.
			sep := rapid.SampledFrom([]string{".", "。", "．", "｡"}).Draw(t, "separator")
			host := strings.Join(parts, sep)
			if rapid.Bool().Draw(t, "trailing-dot") {
				host += rapid.SampledFrom([]string{".", "。", "．", "｡"}).Draw(t, "trailing-separator")
			}
			checked++
			if IsPublicOrigin("http://" + host + ":18660") {
				t.Fatalf("numeric IPv4 literal accepted as public origin: %q", host)
			}
		}
		domain := rapid.StringMatching(`[a-z]{3,10}\.[a-z]{2,5}`).Draw(t, "domain")
		if !IsPublicOrigin("https://" + domain) {
			t.Fatalf("ordinary alphabetic domain rejected: %q", domain)
		}
		if checked != 3 {
			t.Fatalf("only checked %d numeric-literal classes, want 3", checked)
		}

		// Fixed UTS #46 compatibility cases run on every iteration (also under
		// -short) so the Unicode dot/fullwidth fold is never skipped.
		unicodeCases := []string{
			"http://127。0.0.1:18660",
			"http://127．1:18660",
			"http://127｡0｡0｡1:18660",
			"http://１２７.０.０.１:18660",
			"http://０ｘ７ｆ．０．０．１:18660",
			"http://0X7f。0.0.1:18660",
			"http://localhost。local",
			"http://foo。local",
			"http://localhost。",
			"http://127.0.0.1。:18660",
			"http://foo.local。",
			"http://１２７．０．０．１．:18660",
			"http://１²７．０．０．１:18660",
			"http://1²7。0。0。1:18660",
			"http://127。0。0。₁:18660",
			"http://1²7。1:18660",
			"http://０Ｘ７Ｆ．０．０．１:18660",
			"http://localhost。。",
			"http://xn--127-.xn--0-.xn--0-.xn--1:18660",
		}
		unicodeChecked := 0
		for _, raw := range unicodeCases {
			unicodeChecked++
			if IsPublicOrigin(raw) {
				t.Fatalf("unicode/compatibility private origin accepted: %q", raw)
			}
		}
		// Legal Punycode/IDN public domains must survive normalization.
		for _, raw := range []string{
			"https://xn--bcher-kva.example",
			"https://bücher.example",
		} {
			if !IsPublicOrigin(raw) {
				t.Fatalf("legal IDN public origin rejected: %q", raw)
			}
		}
		if unicodeChecked != len(unicodeCases) {
			t.Fatalf("unicode cases checked %d of %d", unicodeChecked, len(unicodeCases))
		}
	})
}
