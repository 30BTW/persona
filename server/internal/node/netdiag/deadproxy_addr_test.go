package netdiag_test

import (
	"net"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/netdiag"
	"pgregory.net/rapid"
)

func TestProxyAddr(t *testing.T) {
	for raw, want := range map[string]string{
		"http://127.0.0.1:7890":     "127.0.0.1:7890",
		"127.0.0.1:7890":            "127.0.0.1:7890",
		"user:pw@proxy.example:808": "proxy.example:808",
		"http://[::1]:7890":         "[::1]:7890",
		"https://proxy.example":     "proxy.example:443",
		"http://proxy.example":      "proxy.example:80",
		"socks5h://proxy.example":   "proxy.example:1080",
		"ftp://proxy.example":       "",
		"http://:8080":              "",
		":8080":                     "",
		"http://[]:8080":            "",
		"http://":                   "",
		"http://proxy.example:bad":  "",
		"":                          "",
	} {
		if got := netdiag.ProxyAddr(raw); got != want {
			t.Errorf("%q: %q, want %q", raw, got, want)
		}
	}
}

func TestProxyShownEdgeCases(t *testing.T) {
	for raw, want := range map[string]string{
		"http://user:pass@127.0.0.1:7890": "http://127.0.0.1:7890",
		"//user:pass@127.0.0.1:8080":      "127.0.0.1:8080",
		"//user:pass@proxy.example":       "",
		"http://:8080":                    "",
		"127.0.0.1:7890":                  "127.0.0.1:7890",
		"user:pw@proxy.example:808":       "proxy.example:808",
	} {
		if got := netdiag.ProxyShown(raw); got != want {
			t.Errorf("ProxyShown(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestDialAnswersClampsNonPositiveTries(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()

	for _, tries := range []int{0, -3} {
		netdiag.ResetProxyChecks()
		if !netdiag.DialAnswers(ln.Addr().String(), tries) {
			t.Fatalf("DialAnswers(%q, %d) = false, want true", ln.Addr().String(), tries)
		}
	}
	netdiag.ResetProxyChecks()
}

func TestProxyAddrAndShownInvariants_Rapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		scheme := rapid.SampledFrom([]string{"", "http://", "https://", "socks5://", "//", "ftp://"}).Draw(t, "scheme")
		auth := rapid.SampledFrom([]string{"", "secretuser:secretpass@", "tok@"}).Draw(t, "auth")
		host := rapid.SampledFrom([]string{"", "127.0.0.1", "proxy.example", "[::1]", "[]"}).Draw(t, "host")
		port := rapid.SampledFrom([]string{"", ":8080", ":7890"}).Draw(t, "port")
		raw := scheme + auth + host + port

		addr := netdiag.ProxyAddr(raw)
		if addr != "" {
			h, p, err := net.SplitHostPort(addr)
			if err != nil || h == "" || p == "" {
				t.Fatalf("ProxyAddr(%q) = %q is not a valid host:port (err=%v)", raw, addr, err)
			}
		}

		shown := netdiag.ProxyShown(raw)
		if strings.Contains(shown, "secretuser") || strings.Contains(shown, "secretpass") || strings.Contains(shown, "@") {
			t.Fatalf("ProxyShown(%q) = %q leaked credentials", raw, shown)
		}
		if strings.HasPrefix(shown, "://") {
			t.Fatalf("ProxyShown(%q) = %q has empty scheme prefix", raw, shown)
		}
		if strings.HasPrefix(shown, ":") {
			t.Fatalf("ProxyShown(%q) = %q has empty host", raw, shown)
		}
	})
}
