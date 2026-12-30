package publicshare

import (
	"net/netip"
	"slices"
	"strconv"
	"testing"

	"pgregory.net/rapid"
)

type sharingSiteTestHost struct {
	Host
	cfg          *ConfigView
	otherInvalid bool
}

func (h *sharingSiteTestHost) Config() *ConfigView             { return h.cfg }
func (h *sharingSiteTestHost) OtherOriginChecksValid() bool    { return !h.otherInvalid }
func (h *sharingSiteTestHost) TLSPin() (int, string)           { return 0, "" }
func (h *sharingSiteTestHost) MeshCenterHubs() []HubRecordView { return nil }
func (h *sharingSiteTestHost) IsMember() bool                  { return false }

func TestAppOriginsTLSListenParsing(t *testing.T) {
	cases := []struct {
		name      string
		tlsListen string
		want      []string
	}{
		{
			name:      "wildcard_ipv6_excluded",
			tlsListen: "[::]:443",
			want:      nil,
		},
		{
			name:      "wildcard_ipv4_excluded",
			tlsListen: "0.0.0.0:443",
			want:      nil,
		},
		{
			name:      "wildcard_mapped_ipv4_excluded",
			tlsListen: "[::ffff:0.0.0.0]:8443",
			want:      nil,
		},
		{
			name:      "empty_host_port_only_excluded",
			tlsListen: ":443",
			want:      nil,
		},
		{
			name:      "concrete_ipv6_default_port",
			tlsListen: "[2001:db8::1]:443",
			want:      []string{"https://[2001:db8::1]"},
		},
		{
			name:      "concrete_ipv6_custom_port_with_whitespace",
			tlsListen: "  [2001:db8::1]:8443  ",
			want:      []string{"https://[2001:db8::1]:8443"},
		},
		{
			name:      "concrete_ipv4_with_whitespace",
			tlsListen: "  203.0.113.5:8443 ",
			want:      []string{"https://203.0.113.5:8443"},
		},
		{
			name:      "concrete_hostname_with_whitespace",
			tlsListen: " hub.example.test:443 ",
			want:      []string{"https://hub.example.test"},
		},
		{
			name:      "invalid_port_excluded",
			tlsListen: "[2001:db8::1]:99999",
			want:      nil,
		},
		{
			name:      "signed_port_excluded",
			tlsListen: "203.0.113.5:+8443",
			want:      nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := NewSharing(&sharingSiteTestHost{
				cfg: &ConfigView{TLSListen: tc.tlsListen},
			})
			got := s.appOrigins(nil)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("appOrigins(TLSListen=%q) = %v, want %v", tc.tlsListen, got, tc.want)
			}
		})
	}
}

func TestRapidAppOriginsTLSListenInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		port := rapid.IntRange(1, 65535).Draw(rt, "port")
		portStr := strconv.Itoa(port)
		padL := rapid.SampledFrom([]string{"", " ", "\t"}).Draw(rt, "padL")
		padR := rapid.SampledFrom([]string{"", " ", "\t"}).Draw(rt, "padR")

		// Wildcard listeners must never appear in appOrigins.
		wild := rapid.SampledFrom([]string{
			":" + portStr,
			"0.0.0.0:" + portStr,
			"[::]:" + portStr,
			"[::ffff:0.0.0.0]:" + portStr,
		}).Draw(rt, "wildcard")
		sWild := NewSharing(&sharingSiteTestHost{
			cfg: &ConfigView{TLSListen: padL + wild + padR},
		})
		if got := sWild.appOrigins(nil); len(got) != 0 {
			rt.Fatalf("wildcard TLSListen %q produced appOrigins %v", padL+wild+padR, got)
		}

		// Concrete IPv6 and public IPv4 listeners (even padded) must always resolve to canonical https origin.
		v6Host := "[2001:db8::" + strconv.FormatInt(int64(rapid.IntRange(1, 254).Draw(rt, "v6Tail")), 16) + "]"
		sV6 := NewSharing(&sharingSiteTestHost{
			cfg: &ConfigView{TLSListen: padL + v6Host + ":" + portStr + padR},
		})
		wantV6 := "https://" + v6Host
		if port != 443 {
			wantV6 += ":" + portStr
		}
		if got := sV6.appOrigins(nil); !slices.Equal(got, []string{wantV6}) {
			rt.Fatalf("IPv6 TLSListen %q produced %v, want [%s]", padL+v6Host+":"+portStr+padR, got, wantV6)
		}

		v4 := netip.AddrFrom4([4]byte{203, 0, 113, byte(rapid.IntRange(1, 254).Draw(rt, "v4Tail"))}).String()
		sV4 := NewSharing(&sharingSiteTestHost{
			cfg: &ConfigView{TLSListen: padL + v4 + ":" + portStr + padR},
		})
		wantV4 := "https://" + v4
		if port != 443 {
			wantV4 += ":" + portStr
		}
		if got := sV4.appOrigins(nil); !slices.Equal(got, []string{wantV4}) {
			rt.Fatalf("IPv4 TLSListen %q produced %v, want [%s]", padL+v4+":"+portStr+padR, got, wantV4)
		}
	})
}

func TestSharingOriginConflictRules(t *testing.T) {
	cases := []struct {
		name    string
		cfg     *ConfigView
		origin  string
		invalid bool
		want    bool
	}{
		{
			name:   "published page same host other port",
			cfg:    &ConfigView{ArtifactsPublicOrigin: "https://pages.example.test"},
			origin: "https://pages.example.test:8443",
			want:   true,
		},
		{
			name:   "sharing child of published parent",
			cfg:    &ConfigView{ArtifactsPublicOrigin: "https://example.test"},
			origin: "https://share.example.test",
			want:   true,
		},
		{
			name:   "published alias conflicts",
			cfg:    &ConfigView{ArtifactsAliases: []string{"https://pages.example.test"}},
			origin: "https://pages.example.test",
			want:   true,
		},
		{
			name:   "sibling subdomains allowed",
			cfg:    &ConfigView{ArtifactsPublicOrigin: "https://pages.example.test"},
			origin: "https://share.example.test",
			want:   false,
		},
		{
			name:   "preview subdomain conflicts",
			cfg:    &ConfigView{PreviewDomain: "preview.example.test"},
			origin: "https://share.preview.example.test",
			want:   true,
		},
		{
			name:   "outside preview domain allowed",
			cfg:    &ConfigView{PreviewDomain: "preview.example.test"},
			origin: "https://share.example.test",
			want:   false,
		},
		{
			name:   "sandbox same host other port conflicts",
			cfg:    &ConfigView{SandboxOrigin: "https://sandbox.example.test"},
			origin: "https://sandbox.example.test:8443",
			want:   true,
		},
		{
			name:   "sandbox inside preview domain rejects any candidate",
			cfg:    &ConfigView{PreviewDomain: "preview.example.test", SandboxOrigin: "https://x.preview.example.test"},
			origin: "https://share.example.test",
			want:   true,
		},
		{
			name:    "invalid other configuration fails closed",
			cfg:     &ConfigView{},
			origin:  "https://share.example.test",
			invalid: true,
			want:    true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := NewSharing(&sharingSiteTestHost{cfg: tc.cfg, otherInvalid: tc.invalid})
			if got := s.sharingOriginConflicts(tc.origin); got != tc.want {
				t.Fatalf("sharingOriginConflicts(%q) = %v, want %v", tc.origin, got, tc.want)
			}
		})
	}
}
