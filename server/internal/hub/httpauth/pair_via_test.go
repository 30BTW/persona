package httpauth

import (
	"net/netip"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/linkwire"
)

func TestSelectPairViaAlignmentAndCaps(t *testing.T) {
	const (
		fpA = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
		fpB = "BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"
		fpC = "CCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCC"
	)

	t.Run("via_fp aligns 1:1 across direct TLS and reverse-proxied members", func(t *testing.T) {
		via, viaFP := SelectPairVia([]PairViaMember{
			NewPairViaMember([]string{
				"https://proxy-a.example.com:443", // domain off TLS port -> reverse proxy -> empty slot
				"https://[2001:db8::a1]:18662",    // direct TLS IPv6 -> fpA
				"https://203.0.113.10:18662",      // capped at 2 per member
			}, 18662, fpA),
			NewPairViaMember([]string{
				"https://direct-b.example.com:18662", // domain on TLS port -> direct TLS -> fpB
				"https://203.0.113.20:8443",          // IP literal on forwarded port -> direct TLS -> fpB
			}, 18662, fpB),
			NewPairViaMember([]string{"https://c.example.com:18662"}, 18662, fpC), // excluded by total cap 4
		}, 2, 4)

		wantVia := []string{
			"https://proxy-a.example.com:443",
			"https://[2001:db8::a1]:18662",
			"https://direct-b.example.com:18662",
			"https://203.0.113.20:8443",
		}
		wantViaFP := []string{"", fpA, fpB, fpB}
		if !slices.Equal(via, wantVia) {
			t.Fatalf("via = %v, want %v", via, wantVia)
		}
		if !slices.Equal(viaFP, wantViaFP) {
			t.Fatalf("via_fp = %v, want %v", viaFP, wantViaFP)
		}
	})

	t.Run("reverse-proxy-only and unpinned members omit via_fp", func(t *testing.T) {
		via, viaFP := SelectPairVia([]PairViaMember{
			NewPairViaMember([]string{"https://proxy.example.com:443"}, 18662, fpA),
			NewPairViaMember([]string{"https://proxy2.example.com"}, 0, ""),
		}, 2, 4)

		wantVia := []string{"https://proxy.example.com:443", "https://proxy2.example.com"}
		if !slices.Equal(via, wantVia) {
			t.Fatalf("via = %v, want %v", via, wantVia)
		}
		if viaFP != nil {
			t.Fatalf("via_fp = %v, want nil", viaFP)
		}
	})

	t.Run("duplicate URL across members does not consume cap or misalign pins", func(t *testing.T) {
		via, viaFP := SelectPairVia([]PairViaMember{
			NewPairViaMember([]string{"https://shared.example.com:18662"}, 18662, fpA),
			NewPairViaMember([]string{"https://shared.example.com:18662", "https://b.example.com:18662"}, 18662, fpB),
		}, 2, 4)

		wantVia := []string{"https://shared.example.com:18662", "https://b.example.com:18662"}
		wantViaFP := []string{fpA, fpB}
		if !slices.Equal(via, wantVia) || !slices.Equal(viaFP, wantViaFP) {
			t.Fatalf("via=%v via_fp=%v, want %v / %v", via, viaFP, wantVia, wantViaFP)
		}
	})

	t.Run("missing tlsPort never pins public hostnames but still pins IP literals", func(t *testing.T) {
		// Public hostname only with tlsPort <= 0 and stale fp -> via_fp omitted entirely.
		viaHost, viaFPHost := SelectPairVia([]PairViaMember{
			NewPairViaMember([]string{"https://proxy.example.com:443"}, 0, fpA),
		}, 2, 4)
		if !slices.Equal(viaHost, []string{"https://proxy.example.com:443"}) || viaFPHost != nil {
			t.Fatalf("hostname with tlsPort=0: via=%v via_fp=%v, want proxy URL / nil", viaHost, viaFPHost)
		}

		// Mixed public hostname + IP literal with tlsPort=0 and fpA -> empty slot for hostname, fpA for IP literal.
		viaMixed, viaFPMixed := SelectPairVia([]PairViaMember{
			NewPairViaMember([]string{"https://proxy.example.com:443", "https://[2001:db8::a1]:18662"}, 0, fpA),
		}, 2, 4)
		wantVia := []string{"https://proxy.example.com:443", "https://[2001:db8::a1]:18662"}
		wantViaFP := []string{"", fpA}
		if !slices.Equal(viaMixed, wantVia) || !slices.Equal(viaFPMixed, wantViaFP) {
			t.Fatalf("mixed with tlsPort=0: via=%v via_fp=%v, want %v / %v", viaMixed, viaFPMixed, wantVia, wantViaFP)
		}
	})

	t.Run("empty members omit both via and via_fp", func(t *testing.T) {
		via, viaFP := SelectPairVia(nil, 2, 4)
		if via != nil || viaFP != nil {
			t.Fatalf("expected nil/nil, got %v / %v", via, viaFP)
		}
	})
}

func TestLinkEntriesKeepTheOrderAndThePins(t *testing.T) {
	got := LinkEntries([]string{"https://a.example.com", "https://203.0.113.7:18662"}, []string{"", "pin"})
	if want := []linkwire.Entry{{URL: "https://a.example.com"}, {URL: "https://203.0.113.7:18662", FP: "pin"}}; !slices.Equal(got, want) {
		t.Fatalf("entries %+v, want %+v", got, want)
	}
	if got := LinkEntries([]string{"https://a.example.com"}, nil); len(got) != 1 || got[0].FP != "" {
		t.Fatalf("no pins: %+v", got)
	}
	if got := LinkEntries(nil, nil); got == nil || len(got) != 0 {
		t.Fatalf("none is an empty list: %#v", got)
	}
}

func TestPublicHTTPSViaRejectsDisguisedAndNonPublicIPLiterals(t *testing.T) {
	rfc1918A := netip.AddrFrom4([4]byte{10, 0, 0, 5}).String()
	rfc1918B := netip.AddrFrom4([4]byte{172, 16, 4, 2}).String()
	rfc1918C := netip.AddrFrom4([4]byte{192, 168, 1, 10}).String()
	cgnat := netip.AddrFrom4([4]byte{100, 64, 1, 2}).String()
	thisNet := netip.AddrFrom4([4]byte{0, 1, 2, 3}).String()

	rejected := []string{
		"https://127.0.0.1.",
		"https://127.0.0.1..",
		"https://" + rfc1918A + ".",
		"https://" + rfc1918B + ".",
		"https://" + rfc1918C + ".",
		"https://" + cgnat + ".",
		"https://" + thisNet,
		"https://" + thisNet + ".",
		"https://127.1",
		"https://127.0.1",
		"https://0177.0.0.1",
		"https://0x7f.0.0.1",
		"https://127。0.0.1",
		"https://１２７.０.０.１",
		"https://localhost。",
		"https://router.lan",
		"https://host.localdomain",
		"https://host.invalid",
		"https://example.com..",
		"https://xn--127-.xn--0-.xn--0-.xn--1",
	}
	for _, raw := range rejected {
		if u, rank, ok := PublicHTTPSVia(raw); ok {
			t.Errorf("PublicHTTPSVia(%q) = (%q, rank=%d, true), want false", raw, u, rank)
		}
	}

	// Trailing root dot on a public IPv4 must normalize as an IPv4 (rank 2), not a domain (rank 0).
	gotURL, gotRank, ok := PublicHTTPSVia("https://203.0.113.7.:18662")
	if !ok || gotURL != "https://203.0.113.7:18662" || gotRank != 2 {
		t.Fatalf("PublicHTTPSVia(public IPv4 with trailing dot) = (%q, %d, %t), want (https://203.0.113.7:18662, 2, true)", gotURL, gotRank, ok)
	}
}

func TestSelectPairViaRespectsNonPositiveCaps(t *testing.T) {
	members := []PairViaMember{
		NewPairViaMember([]string{"https://a.example.com:18662"}, 18662, "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"),
	}
	for _, tc := range []struct {
		name      string
		perMember int
		maxTotal  int
	}{
		{name: "zero_per_member", perMember: 0, maxTotal: 4},
		{name: "negative_per_member", perMember: -1, maxTotal: 4},
		{name: "zero_max_total", perMember: 2, maxTotal: 0},
		{name: "negative_max_total", perMember: 2, maxTotal: -3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			via, viaFP, viaFPNext := SelectPairViaWithNext(members, tc.perMember, tc.maxTotal)
			if len(via) != 0 || viaFP != nil || viaFPNext != nil {
				t.Fatalf("SelectPairViaWithNext(%d, %d) = (%v, %v, %v), want empty", tc.perMember, tc.maxTotal, via, viaFP, viaFPNext)
			}
		})
	}
}

func TestPublicHTTPSViaNumericLiteralAndCapProperties(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// Any 2-4 label shorthand/octal/hex numeric IPv4 literal (with or without trailing dot or
		// compatibility dot) must never be classified as a rank-0 domain.
		kind := rapid.SampledFrom([]string{"shorthand", "octal", "hex"}).Draw(rt, "kind")
		maxLabels := 4
		if kind == "shorthand" {
			maxLabels = 3
		}
		n := rapid.IntRange(2, maxLabels).Draw(rt, "labels")
		parts := make([]string, n)
		for i := range parts {
			switch kind {
			case "hex":
				parts[i] = "0x" + rapid.StringMatching(`[0-9a-f]{1,2}`).Draw(rt, "hex")
			case "octal":
				parts[i] = "0" + rapid.StringMatching(`[0-7]{1,2}`).Draw(rt, "oct")
			default:
				parts[i] = rapid.StringMatching(`[0-9]{1,3}`).Draw(rt, "dec")
			}
		}
		sep := rapid.SampledFrom([]string{".", "。", "．"}).Draw(rt, "sep")
		host := strings.Join(parts, sep)
		if rapid.Bool().Draw(rt, "trailing") {
			host += rapid.SampledFrom([]string{".", "。"}).Draw(rt, "trailSep")
		}
		if u, rank, ok := PublicHTTPSVia("https://" + host + ":18662"); ok {
			rt.Fatalf("ambiguous numeric IPv4 literal %q accepted as (%q, rank=%d)", host, u, rank)
		}

		// Any RFC1918/loopback/CGNAT/this-network IPv4 with optional trailing dot must be rejected.
		firstOctet := rapid.SampledFrom([]byte{0, 10, 127}).Draw(rt, "firstOctet")
		b1 := byte(rapid.IntRange(0, 255).Draw(rt, "b1"))
		b2 := byte(rapid.IntRange(0, 255).Draw(rt, "b2"))
		b3 := byte(rapid.IntRange(0, 255).Draw(rt, "b3"))
		priv := netip.AddrFrom4([4]byte{firstOctet, b1, b2, b3}).String()
		if rapid.Bool().Draw(rt, "privDot") {
			priv += "."
		}
		if u, rank, ok := PublicHTTPSVia("https://" + priv); ok {
			rt.Fatalf("non-public IPv4 %q accepted as (%q, rank=%d)", priv, u, rank)
		}

		// SelectPairViaWithNext must never exceed max(0, perMember) per member or max(0, maxTotal) overall.
		perMember := rapid.IntRange(-2, 3).Draw(rt, "perMember")
		maxTotal := rapid.IntRange(-2, 5).Draw(rt, "maxTotal")
		members := []PairViaMember{
			NewPairViaMember([]string{"https://a1.example.com:18662", "https://a2.example.com:18662", "https://a3.example.com:18662"}, 18662, "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"),
			NewPairViaMember([]string{"https://b1.example.com:18662", "https://b2.example.com:18662"}, 18662, "BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"),
		}
		via, viaFP, _ := SelectPairViaWithNext(members, perMember, maxTotal)
		wantMax := max(0, maxTotal)
		if perMember <= 0 {
			wantMax = 0
		}
		if len(via) > wantMax {
			rt.Fatalf("len(via)=%d exceeded cap %d (perMember=%d maxTotal=%d)", len(via), wantMax, perMember, maxTotal)
		}
		if viaFP != nil && len(viaFP) != len(via) {
			rt.Fatalf("len(viaFP)=%d != len(via)=%d", len(viaFP), len(via))
		}
	})
}
