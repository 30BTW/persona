package publicshare

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/nwverse/persona/server/internal/i18n"
)

// originTestConfig mirrors the hub config fields the origin/dispatcher rules
// read. Config() snapshots them on every call, as the root adapter does.
type originTestConfig struct {
	PublicURL string
	Sharing   *originTestSharing
	Security  originTestSecurity
	dir       string
}

type originTestSharing struct{ PublicOrigin string }
type originTestSecurity struct{ PrivateNetworkOnly bool }

type originTestHost struct {
	Host
	cfg *originTestConfig
}

func (h *originTestHost) Config() *ConfigView {
	if h.cfg == nil {
		return nil
	}
	v := &ConfigView{
		PublicURL:          h.cfg.PublicURL,
		PrivateNetworkOnly: h.cfg.Security.PrivateNetworkOnly,
		Dir:                h.cfg.dir,
	}
	if h.cfg.Sharing != nil {
		v.HasSharing = true
		v.SharingPublicOrigin = h.cfg.Sharing.PublicOrigin
	}
	return v
}
func (h *originTestHost) OtherOriginChecksValid() bool                 { return true }
func (h *originTestHost) IsMember() bool                               { return false }
func (h *originTestHost) MemberRefuses(http.ResponseWriter) bool       { return false }
func (h *originTestHost) MemberForward(next http.Handler) http.Handler { return next }
func (h *originTestHost) TLSPin() (int, string)                        { return 0, "" }
func (h *originTestHost) MeshCenterHubs() []HubRecordView              { return nil }
func (h *originTestHost) WebDist() fs.FS                               { return fstest.MapFS{} }
func (h *originTestHost) RequestLang(r *http.Request) i18n.Lang {
	return i18n.FromRequest(r).Or(i18n.En)
}

func newOriginTestSharing(cfg *originTestConfig) *Sharing {
	return NewSharing(&originTestHost{cfg: cfg})
}

func TestShareOriginAndIndependentDispatcher(t *testing.T) {
	for _, origin := range []string{"http://share.example.test:18661", "https://share.example.test"} {
		if CanonicalOrigin(origin) != origin {
			t.Fatal("configured HTTP/HTTPS rejected")
		}
	}
	for _, origin := range []string{"ftp://share.example.test", "http://user:password@share.example.test", "http://share.example.test/path", "http://share.example.test?token=x", "http://share.example.test#fragment", "http://share.example.test:", "http://share.example.test:70000"} {
		if CanonicalOrigin(origin) != "" {
			t.Fatal("invalid sharing origin accepted")
		}
	}
	cfg := &originTestConfig{PublicURL: "http://share.example.test:18660"}
	cfg.dir = t.TempDir()
	cfg.Sharing = &originTestSharing{PublicOrigin: "http://share.example.test:18661"}
	h := newOriginTestSharing(cfg)
	if got, src, dedicated := h.sharingOriginTarget(); got != cfg.Sharing.PublicOrigin || src != "config" || !dedicated {
		t.Fatalf("same host different port = (%q, %q, %v), want (%q, config, true)", got, src, dedicated, cfg.Sharing.PublicOrigin)
	}
	// Explicit same-origin is allowed and runs in same-origin mode (non-share routes stay on the app).
	cfg.PublicURL = cfg.Sharing.PublicOrigin
	if got, src, dedicated := h.sharingOriginTarget(); got != cfg.Sharing.PublicOrigin || src != "config" || dedicated {
		t.Fatalf("same origin config = (%q, %q, %v), want (%q, config, false)", got, src, dedicated, cfg.Sharing.PublicOrigin)
	}
	cfg.PublicURL = "http://share.example.test:18660"
	called := 0
	handler := h.SharingDispatcher(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called++; w.WriteHeader(204) }))
	for _, p := range []string{"/", "/admin", "/api/v1/health", "/api/v1/auth/tokens", "/api/v1/ws", "/sw.js", "/manifest.webmanifest", "/share/invalid", "/share-assets/missing.js", "/public-share/index.html"} {
		r := httptest.NewRequest("GET", "http://share.example.test:18661"+p, nil)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != 404 || called != 0 {
			t.Fatalf("public dispatcher fell through: %s %d", p, w.Code)
		}
		for _, key := range []string{"Cache-Control", "Content-Security-Policy", "Referrer-Policy", "X-Content-Type-Options", "X-Robots-Tag", "X-Frame-Options"} {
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

func TestShareDefaultSameOriginAndZeroCostProtections(t *testing.T) {
	dir := t.TempDir()
	assetsDir := filepath.Join(dir, "web", "public-share", "share-assets")
	if err := os.MkdirAll(assetsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "web", "public-share", "index.html"), []byte("<!doctype html><title>Persona</title>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(assetsDir, "viewer.js"), []byte("console.log('isolated');"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := &originTestConfig{PublicURL: "https://app.example.test", dir: dir}
	h := newOriginTestSharing(cfg)
	if got, src, dedicated := h.sharingOriginTarget(); got != "https://app.example.test" || src != "default" || dedicated {
		t.Fatalf("default sharing target = (%q, %q, %v), want (https://app.example.test, default, false)", got, src, dedicated)
	}

	called := 0
	handler := h.SharingDispatcher(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called++; w.WriteHeader(http.StatusNoContent) }))

	// Non-share app paths keep serving the authenticated app on the hub's own origin.
	for _, p := range []string{"/", "/admin", "/api/v1/health", "/sw.js", "/manifest.webmanifest"} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://app.example.test"+p, nil))
		if w.Code != http.StatusNoContent {
			t.Fatalf("same-origin app path %s = %d, want 204 pass-through", p, w.Code)
		}
	}
	if called != 5 {
		t.Fatalf("app handler called %d times, want 5", called)
	}

	// Share assets and favicons are served on the hub's own origin with strict CSP, noindex, no-store, and no cookies.
	for _, tc := range []struct {
		path string
		ct   string
	}{
		{"/share-assets/viewer.js", "text/javascript"},
		{"/favicon.ico", "image/x-icon"},
		{"/favicon-light.png", "image/png"},
		{"/favicon-dark.png", "image/png"},
	} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://app.example.test"+tc.path, nil))
		if w.Code != http.StatusOK || !strings.Contains(w.Header().Get("Content-Type"), tc.ct) {
			t.Fatalf("same-origin %s = %d %q", tc.path, w.Code, w.Header().Get("Content-Type"))
		}
		if !strings.Contains(w.Header().Get("Content-Security-Policy"), "script-src 'self'") ||
			!strings.Contains(w.Header().Get("X-Robots-Tag"), "noindex") ||
			w.Header().Get("Referrer-Policy") != "no-referrer" ||
			w.Header().Get("Cache-Control") != "no-store" ||
			w.Header().Get("X-Frame-Options") != "DENY" ||
			w.Header().Get("Set-Cookie") != "" {
			t.Fatalf("missing zero-cost protections on %s: %v", tc.path, w.Header())
		}
	}

	// Invalid share paths never fall through to the app shell.
	for _, p := range []string{"/share", "/share/invalid", "/share-assets/missing.js", "/public-share/index.html", "/api/public/agent-shares/invalid"} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://app.example.test"+p, nil))
		if w.Code != http.StatusNotFound || called != 5 {
			t.Fatalf("invalid share path %s = %d (app called=%d), want 404 without fall-through", p, w.Code, called)
		}
		if !strings.Contains(w.Header().Get("Content-Security-Policy"), "default-src 'none'") ||
			!strings.Contains(w.Header().Get("X-Robots-Tag"), "noindex") {
			t.Fatalf("missing security headers on 404 %s: %v", p, w.Header())
		}
	}

	// Private-only addresses and private_network_only mode never produce a default sharing origin.
	for _, raw := range []string{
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
	} {
		ph := newOriginTestSharing(&originTestConfig{PublicURL: raw, dir: dir})
		if got := ph.defaultSharingOrigin(); got != "" {
			t.Fatalf("defaultSharingOrigin(%q) = %q, want empty", raw, got)
		}
		if got := ph.sharingOrigin(); got != "" {
			t.Fatalf("sharingOrigin(%q) = %q, want empty", raw, got)
		}
	}
	privateMode := newOriginTestSharing(&originTestConfig{PublicURL: "https://app.example.test", dir: dir, Security: originTestSecurity{PrivateNetworkOnly: true}})
	if got := privateMode.defaultSharingOrigin(); got != "" {
		t.Fatalf("PrivateNetworkOnly defaultSharingOrigin = %q, want empty", got)
	}
	if got := privateMode.sharingOrigin(); got != "" {
		t.Fatalf("PrivateNetworkOnly sharingOrigin = %q, want empty", got)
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
		if got := CanonicalOrigin(tc.raw); got != tc.want {
			t.Fatalf("CanonicalOrigin(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}

	// Same-origin PublicURL and PublicOrigin differing only by host casing and default port canonicalize together
	// and run in same-origin mode (dedicated=false) so non-share routes stay on the app instead of returning 404.
	for _, pair := range [][2]string{
		{"https://Hub.Example.Test:443", "https://hub.example.test"},
		{"https://hub.example.test", "https://Hub.Example.Test:443"},
		{"http://Hub.Example.Test:80", "http://hub.example.test"},
	} {
		cfg := &originTestConfig{
			PublicURL: pair[0],
			Sharing:   &originTestSharing{PublicOrigin: pair[1]},
		}
		h := newOriginTestSharing(cfg)
		want := CanonicalOrigin(pair[1])
		if got, src, dedicated := h.sharingOriginTarget(); got != want || src != "config" || dedicated {
			t.Fatalf("sharingOriginTarget() for PublicURL=%q PublicOrigin=%q = (%q, %q, %v), want (%q, config, false)", pair[0], pair[1], got, src, dedicated, want)
		}
	}

	// A lowercase Host header sent by browsers must match a configured mixed-case default-port PublicOrigin
	// instead of falling through to the authenticated app handler.
	cfg := &originTestConfig{
		PublicURL: "https://app.example.test",
		Sharing:   &originTestSharing{PublicOrigin: "https://Share.Example.Test:443"},
	}
	cfg.dir = t.TempDir()
	h := newOriginTestSharing(cfg)
	called := 0
	handler := h.SharingDispatcher(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called++
		w.WriteHeader(http.StatusNoContent)
	}))
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://share.example.test/admin", nil))
	if w.Code != http.StatusNotFound || called != 0 {
		t.Fatalf("share origin request fell through to app handler: status=%d called=%d, want 404/0", w.Code, called)
	}
}

func TestShareUnavailablePagesAndFavicons(t *testing.T) {
	cfg := &originTestConfig{
		PublicURL: "https://app.example.com",
		dir:       t.TempDir(),
		Sharing:   &originTestSharing{PublicOrigin: "https://share.example.com"},
	}
	h := newOriginTestSharing(cfg)
	handler := h.SharingDispatcher(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
		{"https://share.example.com/share/truncated", "zh-CN,zh;q=0.9", "链接不存在或已失效", `href="/favicon.ico"`}, // i18n-ignore: exact localized viewer copy asserted by the HTTP response test
		{"https://share.example.com/share/", "ja-JP,ja;q=0.9", "リンクは無効です — Persona", `href="/favicon-dark.png"`},
		{"https://app.example.com/share", "en-US", "Link unavailable — Persona", `href="/app-icon-64.png"`},
		{"https://app.example.com/share/truncated", "zh-CN", "链接已失效 — Persona", `href="/app-icon-dark-64.png"`}, // i18n-ignore: exact localized viewer copy asserted by the HTTP response test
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
