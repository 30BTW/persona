package httpauth

import (
	"net"
	"testing"
	"time"
)

func TestConfiguredEndpoints(t *testing.T) {
	for _, tc := range []struct {
		raw, want, kind, scheme string
		port                    int
	}{
		{"example.com", "https://example.com:19443", "name", "https", 19443},
		{"example.com:19555", "https://example.com:19555", "name", "https", 19555},
		{"2001:db8::1", "https://[2001:db8::1]:19443", "ipv6", "https", 19443},
		{"https://[2001:db8::1]:19555", "https://[2001:db8::1]:19555", "ipv6", "https", 19555},
		{"https://EXAMPLE.com/", "https://example.com:443", "name", "https", 443},
		{"http://192.0.2.1", "http://192.0.2.1:80", "ipv4", "http", 80},
		{"https://example.com/hub/", "https://example.com:443/hub", "name", "https", 443},
	} {
		e, ok := ParseEndpoint(tc.raw, "https", 19443, time.Now())
		if !ok || e.URL != tc.want || e.Kind != tc.kind || e.Port != tc.port || e.Scheme != tc.scheme {
			t.Fatalf("configured %q: %+v, accepted=%v", tc.raw, e, ok)
		}
	}
	for _, raw := range []string{"", "https://", "ftp://example.com", "https://example.com:0", "https://example.com:65536", "https://example.com:bad", "https://example.com:", "https://me:secret@example.com", "https://example.com?token=test", "https://example.com#test", "https://[fe80::1%25eth0]", "https://[::]", "http://127.0.0.1", "example.com/path"} {
		if _, ok := ParseEndpoint(raw, "https", 19443, time.Now()); ok {
			t.Fatalf("invalid candidate accepted: %q", raw)
		}
	}
	for _, raw := range []string{"https://" + net.JoinHostPort("10.0.0.1", "19443"), "https://" + net.JoinHostPort("fd00::1", "19443")} {
		if e, ok := ParseEndpoint(raw, "https", 19443, time.Now()); !ok || e.Kind != "lan" {
			t.Fatal("configured LAN address was not classified as LAN")
		}
	}
}
