package hub

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestShareOriginAndIndependentDispatcher(t *testing.T) {
	for _, origin := range []string{"http://share.example.test:18661", "https://share.example.test"} {
		if canonicalShareOrigin(origin) != origin {
			t.Fatal("configured HTTP/HTTPS rejected")
		}
	}
	for _, origin := range []string{"ftp://share.example.test", "http://user:password@share.example.test", "http://share.example.test/path", "http://share.example.test?token=x", "http://share.example.test#fragment", "http://share.example.test:", "http://share.example.test:70000"} {
		if canonicalShareOrigin(origin) != "" {
			t.Fatal("invalid sharing origin accepted")
		}
	}
	cfg := &Config{PublicURL: "http://share.example.test:18660"}
	cfg.dir = t.TempDir()
	cfg.Sharing = &SharingConfig{PublicOrigin: "http://share.example.test:18661"}
	h := &Hub{cfg: cfg}
	if h.sharingOrigin() != cfg.Sharing.PublicOrigin {
		t.Fatal("same host different port rejected")
	}
	cfg.PublicURL = cfg.Sharing.PublicOrigin
	if h.sharingOrigin() != "" {
		t.Fatal("same origin allowed")
	}
	cfg.PublicURL = "http://share.example.test:18660"
	called := 0
	handler := h.sharingDispatcher(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called++; w.WriteHeader(204) }))
	for _, p := range []string{"/", "/admin", "/api/v1/health", "/api/v1/auth/tokens", "/api/v1/ws", "/sw.js", "/manifest.webmanifest", "/share/invalid", "/share-assets/missing.js", "/public-share/index.html"} {
		r := httptest.NewRequest("GET", "http://share.example.test:18661"+p, nil)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != 404 || called != 0 {
			t.Fatalf("public dispatcher fell through: %s %d", p, w.Code)
		}
		for _, key := range []string{"Cache-Control", "Content-Security-Policy", "Referrer-Policy", "X-Content-Type-Options", "X-Robots-Tag"} {
			if w.Header().Get(key) == "" {
				t.Fatalf("missing %s on error", key)
			}
		}
		if w.Header().Get("Set-Cookie") != "" {
			t.Fatal("public cookies")
		}
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest("GET", "http://share.example.test:18660/", nil))
	if w.Code != 204 || called != 1 {
		t.Fatal("authenticated app dispatcher changed")
	}
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest("GET", "http://share.example.test:18660/share/invalid", nil))
	if w.Code != 404 || called != 1 {
		t.Fatal("app-origin share used authenticated shell")
	}
}
func TestShareLogMasksCapabilityShapes(t *testing.T) {
	for _, p := range []string{"/share/synthetic-secret", "/api/public/agent-shares/synthetic-secret", "/share/synthetic-secret/extra"} {
		if strings.Contains(loggedPath(p), "synthetic-secret") || strings.Contains(routeOf(httptest.NewRequest("GET", p, nil)), "synthetic-secret") {
			t.Fatal("capability in logs")
		}
	}
}
func TestShareIngressBoundedAdmission(t *testing.T) {
	var s shareIngress
	now := time.Now()
	for i := 0; i < 20; i++ {
		done, ok := s.enter("synthetic-source", "synthetic-hash", now)
		if !ok {
			t.Fatal("premature IP limit")
		}
		done()
	}
	if _, ok := s.enter("synthetic-source", "synthetic-hash", now); ok {
		t.Fatal("IP burst not enforced")
	}
	done, ok := s.enter("synthetic-source", "synthetic-hash", now.Add(time.Minute))
	if !ok {
		t.Fatal("rate did not replenish")
	}
	done()
}

func TestShareIngressCannotBeFloodedShut(t *testing.T) {
	var s shareIngress
	now := time.Now()
	// Thousands of fresh sources fill the table; a new reader still gets in.
	for i := 0; i < 5000; i++ {
		if done, ok := s.enter(fmt.Sprintf("192.0.2.%d-%d", i%250, i), "", now); ok {
			done()
		}
	}
	if len(s.buckets) > 4096 {
		t.Fatalf("bucket table grew to %d", len(s.buckets))
	}
	done, ok := s.enter("198.51.100.7", "synthetic-hash", now)
	if !ok {
		t.Fatal("a full table refused an unrelated reader")
	}
	done()
	// Malformed capabilities never create token buckets.
	var fresh shareIngress
	if done, ok := fresh.enter("198.51.100.8", "", now); ok {
		done()
	}
	for k := range fresh.buckets {
		if strings.HasPrefix(k, "token:") {
			t.Fatal("malformed request created a token bucket")
		}
	}
	if len(fresh.buckets) != 1 {
		t.Fatal("malformed request did not spend its source budget")
	}
}

func TestShareSourceKeyGroupsIPv6Prefix(t *testing.T) {
	a := shareSourceKey("[2001:db8:1:2:aaaa::1]:443")
	b := shareSourceKey("[2001:db8:1:2:bbbb::9]:443")
	c := shareSourceKey("[2001:db8:1:3::1]:443")
	if a != b || a == c {
		t.Fatalf("IPv6 /64 grouping wrong: %q %q %q", a, b, c)
	}
	if shareSourceKey("192.0.2.4:1234") != "192.0.2.4" || shareSourceKey("[::ffff:192.0.2.4]:1") != "192.0.2.4" {
		t.Fatal("IPv4 source key changed")
	}
}

func TestShareOriginNormalizesUppercaseDefaultPort(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{raw: "https://Share.Example.Test:443", want: "https://share.example.test"},
		{raw: "http://Share.Example.Test:80", want: "http://share.example.test"},
		{raw: "https://[2001:DB8::1]:443", want: "https://[2001:db8::1]"},
	}
	for _, tc := range cases {
		if got := canonicalShareOrigin(tc.raw); got != tc.want {
			t.Fatalf("canonicalShareOrigin(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}

	// Same-origin isolation must still reject PublicURL and PublicOrigin that differ only by host casing and default port.
	for _, pair := range [][2]string{
		{"https://Hub.Example.Test:443", "https://hub.example.test"},
		{"https://hub.example.test", "https://Hub.Example.Test:443"},
		{"http://Hub.Example.Test:80", "http://hub.example.test"},
	} {
		cfg := &Config{
			PublicURL: pair[0],
			Sharing:   &SharingConfig{PublicOrigin: pair[1]},
		}
		h := &Hub{cfg: cfg}
		if got := h.sharingOrigin(); got != "" {
			t.Fatalf("sharingOrigin() for PublicURL=%q PublicOrigin=%q = %q, want empty (same origin)", pair[0], pair[1], got)
		}
	}

	// A lowercase Host header sent by browsers must match a configured mixed-case default-port PublicOrigin
	// instead of falling through to the authenticated app handler.
	cfg := &Config{
		PublicURL: "https://app.example.test",
		Sharing:   &SharingConfig{PublicOrigin: "https://Share.Example.Test:443"},
	}
	cfg.dir = t.TempDir()
	h := &Hub{cfg: cfg}
	called := 0
	handler := h.sharingDispatcher(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called++
		w.WriteHeader(http.StatusNoContent)
	}))
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://share.example.test/admin", nil))
	if w.Code != http.StatusNotFound || called != 0 {
		t.Fatalf("share origin request fell through to app handler: status=%d called=%d, want 404/0", w.Code, called)
	}
}

func TestInjectSharePageMeta(t *testing.T) {
	baseHTML := []byte(`<!doctype html>
<html lang="en">
  <head>
    <meta charset="UTF-8" />
    <meta name="referrer" content="no-referrer" />
    <meta name="robots" content="noindex, noarchive" />
    <title>Persona</title>
    <meta property="og:title" content="Old default" />
    <meta name="twitter:title" content="Old default" />
  </head>
  <body><main id="viewer"></main></body>
</html>`)

	// Hostile characters and regex $1 sequences must be safely HTML-escaped and kept literal.
	got := string(injectSharePageMeta(baseHTML, "  Fix $1 & <script>\"alert\"</script>\n\tnow  "))
	if !strings.Contains(got, `<title>Fix $1 &amp; &lt;script&gt;&#34;alert&#34;&lt;/script&gt; now — Persona</title>`) {
		t.Fatalf("unexpected document title: %s", got)
	}
	if !strings.Contains(got, `<meta property="og:title" content="Fix $1 &amp; &lt;script&gt;&#34;alert&#34;&lt;/script&gt; now" />`) {
		t.Fatalf("missing escaped og:title: %s", got)
	}
	if !strings.Contains(got, `<meta name="twitter:title" content="Fix $1 &amp; &lt;script&gt;&#34;alert&#34;&lt;/script&gt; now" />`) {
		t.Fatalf("missing escaped twitter:title: %s", got)
	}
	if !strings.Contains(got, `<meta property="og:description" content="A shared read-only conversation on Persona." />`) ||
		!strings.Contains(got, `<meta name="twitter:card" content="summary" />`) ||
		!strings.Contains(got, `<meta name="robots" content="noindex, noarchive" />`) ||
		!strings.Contains(got, `<meta name="referrer" content="no-referrer" />`) {
		t.Fatalf("missing required social/security meta tags: %s", got)
	}
	if strings.Contains(got, "<script>") || strings.Contains(got, "Old default") {
		t.Fatalf("unescaped or duplicate meta remained: %s", got)
	}

	// Empty title falls back cleanly to generic preview metadata.
	fallback := string(injectSharePageMeta(baseHTML, "   \n\t "))
	if !strings.Contains(fallback, `<title>Persona</title>`) ||
		!strings.Contains(fallback, `<meta property="og:title" content="Shared conversation" />`) ||
		!strings.Contains(fallback, `<meta name="twitter:title" content="Shared conversation" />`) {
		t.Fatalf("unexpected fallback metadata: %s", fallback)
	}
}

func TestShareUnavailablePagesAndFavicons(t *testing.T) {
	cfg := &Config{
		PublicURL: "https://app.example.com",
		dir:       t.TempDir(),
		Sharing:   &SharingConfig{PublicOrigin: "https://share.example.com"},
	}
	h := &Hub{cfg: cfg}
	handler := h.sharingDispatcher(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	// Browser requests on invalid share-origin paths and app-origin /share paths return branded localized 404 HTML.
	for _, tc := range []struct {
		url      string
		lang     string
		wantText string
		wantIcon string
	}{
		{"https://share.example.com/", "en-US,en;q=0.9", "Link unavailable — Persona", `href="/favicon-light.png"`},
		{"https://share.example.com/share/truncated", "zh-CN,zh;q=0.9", "链接不存在或已失效", `href="/favicon.ico"`},
		{"https://share.example.com/share/", "ja-JP,ja;q=0.9", "リンクは無効です — Persona", `href="/favicon-dark.png"`},
		{"https://app.example.com/share", "en-US", "Link unavailable — Persona", `href="/app-icon-64.png"`},
		{"https://app.example.com/share/truncated", "zh-CN", "链接已失效 — Persona", `href="/app-icon-dark-64.png"`},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.url, nil)
		req.Header.Set("Accept", "text/html,application/xhtml+xml,*/*;q=0.8")
		req.Header.Set("Accept-Language", tc.lang)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusNotFound {
			t.Fatalf("%s status = %d, want 404", tc.url, w.Code)
		}
		if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
			t.Fatalf("%s Content-Type = %q, want text/html", tc.url, ct)
		}
		body := w.Body.String()
		if !strings.Contains(body, tc.wantText) || !strings.Contains(body, tc.wantIcon) {
			t.Fatalf("%s body missing %q or %q: %s", tc.url, tc.wantText, tc.wantIcon, body)
		}
		if strings.Contains(body, "Read-only snapshot") || strings.Contains(body, "只读快照") {
			t.Fatalf("%s unavailable footer must not mention Read-only snapshot", tc.url)
		}
	}

	// JSON requests and API paths keep returning JSON 404.
	for _, tc := range []struct {
		method string
		url    string
		accept string
	}{
		{http.MethodGet, "https://share.example.com/", "application/json"},
		{http.MethodGet, "https://share.example.com/share/truncated", "application/json, */*;q=0.8"},
		{http.MethodGet, "https://share.example.com/api/v1/health", "text/html"},
		{http.MethodGet, "https://app.example.com/api/public/agent-shares/invalid", "text/html"},
		{http.MethodPost, "https://share.example.com/share/truncated", "text/html"},
	} {
		req := httptest.NewRequest(tc.method, tc.url, nil)
		req.Header.Set("Accept", tc.accept)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusNotFound || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
			t.Fatalf("%s %s (Accept: %s) = %d %q, want 404 JSON", tc.method, tc.url, tc.accept, w.Code, w.Header().Get("Content-Type"))
		}
	}

	// Share origin serves light, dark, and ICO Persona favicons with HTTP 200 and same-origin CSP.
	for _, tc := range []struct {
		path string
		ct   string
	}{
		{"/favicon.ico", "image/x-icon"},
		{"/favicon-light.png", "image/png"},
		{"/favicon-dark.png", "image/png"},
	} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://share.example.com"+tc.path, nil))
		if w.Code != http.StatusOK || w.Header().Get("Content-Type") != tc.ct || w.Body.Len() == 0 {
			t.Fatalf("favicon %s: status=%d ct=%q len=%d", tc.path, w.Code, w.Header().Get("Content-Type"), w.Body.Len())
		}
		if !strings.Contains(w.Header().Get("Content-Security-Policy"), "img-src 'self'") {
			t.Fatalf("share CSP must allow same-origin favicons: %s", w.Header().Get("Content-Security-Policy"))
		}
	}
}
