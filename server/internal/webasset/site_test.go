package webasset

import (
	"archive/zip"
	"bytes"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/nwverse/persona/server/internal/telemetry"
)

func testSite(dir string, embedded fs.FS) http.Handler { return New(dir, embedded, Options{}) }

func writeWebTestFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestWebAppServesFilesAndFallsBackToIndex(t *testing.T) {
	dir := t.TempDir()
	writeWebTestFiles(t, dir, map[string]string{
		"index.html": "<html>app</html>", "assets/a-1.js": "js", ".secret": "no",
		".git/HEAD": "ref: refs/heads/main\n", ".hidden/nested/token.txt": "secret-token", "assets/.hidden/secret.js": "secret-asset",
	})
	h := testSite(dir, nil)
	get := func(p string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", p, nil))
		return w
	}
	if w := get("/assets/a-1.js"); w.Code != 200 || w.Body.String() != "js" || !strings.Contains(w.Header().Get("Cache-Control"), "immutable") {
		t.Fatalf("asset: %d %q %q", w.Code, w.Body, w.Header().Get("Cache-Control"))
	}
	// The shell lets the web app's Sentry SDK profile the page only while the hub has a backend for it.
	t.Setenv("PERSONA_SENTRY_DSN", "")
	t.Setenv("OTEL_SDK_DISABLED", "true")
	t.Cleanup(func() { telemetry.Start("persona-hub", "v1", nil, nil, t.Logf) })
	for dsn, want := range map[string]string{"": "", "https://key@errors.example.com/2": "js-profiling"} {
		telemetry.Start("persona-hub", "v1", map[string]string{"PERSONA_SENTRY_DSN": dsn}, nil, t.Logf)
		if got := get("/").Header().Get("Document-Policy"); got != want {
			t.Errorf("a DSN %q: Document-Policy %q, want %q", dsn, got, want)
		}
	}
	for _, p := range []string{"/", "/s/laptop/abc", "/.secret", "/.git/HEAD", "/.hidden/nested/token.txt", "/../../etc/passwd"} {
		if w := get(p); w.Code != 200 || !strings.Contains(w.Body.String(), "app") || w.Header().Get("Cache-Control") != "no-cache" {
			t.Fatalf("%s: %d %q", p, w.Code, w.Body)
		}
	}
	// The installable app's files (docs/web/web.md "Install as an app"): typed, and never kept past a redeploy.
	writeWebTestFiles(t, dir, map[string]string{"manifest.webmanifest": `{"name":"Persona"}`, "sw.js": "self"})
	if w := get("/manifest.webmanifest"); w.Code != 200 || w.Header().Get("Content-Type") != "application/manifest+json" || w.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("manifest: %d %q %q", w.Code, w.Header().Get("Content-Type"), w.Header().Get("Cache-Control"))
	}
	if w := get("/sw.js"); w.Code != 200 || w.Body.String() != "self" || !strings.Contains(w.Header().Get("Content-Type"), "javascript") || w.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("sw.js: %d %q %q", w.Code, w.Header().Get("Content-Type"), w.Header().Get("Cache-Control"))
	}
	for _, p := range []string{"/assets/gone.js", "/assets/.hidden/secret.js"} {
		if w := get(p); w.Code != 404 {
			t.Fatalf("%s: %d", p, w.Code)
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/", nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("post: %d", w.Code)
	}
	if w := httptest.NewRecorder(); true {
		testSite(t.TempDir(), nil).ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
		if w.Code != 404 {
			t.Fatalf("no web dir: %d", w.Code)
		}
	}
}

func TestWebAppServesBrowserExtensionZipWithoutSPAFallback(t *testing.T) {
	const filename = "browser-extension.zip"
	index := []byte("<html>app</html>")
	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	member, err := writer.Create("manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := member.Write([]byte(`{"manifest_version":3}`)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{"disk", "embedded"} {
		t.Run(source, func(t *testing.T) {
			dir := t.TempDir()
			var site fs.FS
			if source == "disk" {
				if err := os.WriteFile(filepath.Join(dir, "index.html"), index, 0o644); err != nil {
					t.Fatal(err)
				}
			} else {
				site = fstest.MapFS{"index.html": {Data: index}}
			}
			get := func(p string) *httptest.ResponseRecorder {
				w := httptest.NewRecorder()
				testSite(dir, site).ServeHTTP(w, httptest.NewRequest(http.MethodGet, p, nil))
				return w
			}
			if w := get("/" + filename); w.Code != http.StatusNotFound {
				t.Fatalf("missing download: %d %q", w.Code, w.Body)
			}
			if w := get("/settings/devices"); w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), index) {
				t.Fatalf("SPA fallback: %d %q", w.Code, w.Body)
			}
			if source == "disk" {
				if err := os.WriteFile(filepath.Join(dir, filename), archive.Bytes(), 0o644); err != nil {
					t.Fatal(err)
				}
			} else {
				site.(fstest.MapFS)[filename] = &fstest.MapFile{Data: archive.Bytes()}
			}
			if w := get("/" + filename); w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/zip" ||
				w.Header().Get("Cache-Control") != "no-cache" || !bytes.Equal(w.Body.Bytes(), archive.Bytes()) {
				t.Fatalf("download: %d %v (%d bytes)", w.Code, w.Header(), w.Body.Len())
			}
		})
	}
}

// Without a data dir copy, the web client built into personad serves; the data dir wins when it has one.
func TestWebAppFallsBackToTheEmbeddedCopy(t *testing.T) {
	embedded := fstest.MapFS{"index.html": {Data: []byte("<html>embedded</html>")}, "assets/b-2.js": {Data: []byte("ejs")}}
	dir := t.TempDir()
	h := testSite(dir, embedded)
	get := func(p string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", p, nil))
		return w
	}
	if w := get("/machines"); w.Code != 200 || !strings.Contains(w.Body.String(), "embedded") {
		t.Fatalf("embedded index: %d %q", w.Code, w.Body)
	}
	if w := get("/assets/b-2.js"); w.Code != 200 || w.Body.String() != "ejs" {
		t.Fatalf("embedded asset: %d %q", w.Code, w.Body)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<html>disk</html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if w := get("/"); !strings.Contains(w.Body.String(), "disk") {
		t.Fatalf("data dir should win: %q", w.Body)
	}
	// A build without the web client (only the placeholder) is a 404, as before.
	if w := httptest.NewRecorder(); true {
		testSite(t.TempDir(), nil).ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
		if w.Code != 404 {
			t.Fatalf("no web client: %d", w.Code)
		}
	}
}

// An update brings a newer web client inside personad while the data dir still holds an older web-only deploy
// (#11794): the built-in copy serves until the data dir gets a newer build again. A data dir copy from before the
// stamp counts from its index.html's modification time.
func TestWebAppDoesNotLetAnOlderDataDirShadowTheBuiltInCopy(t *testing.T) {
	stamp := func(at string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(`{"built_at":"` + at + `"}`)} }
	embedded := fstest.MapFS{"index.html": {Data: []byte("<html>embedded</html>")}, ".build.json": stamp("2026-11-20T02:49:00Z")}
	dir := t.TempDir()
	h := testSite(dir, embedded)
	body := func() string {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
		return w.Body.String()
	}
	write := func(name, data string, mod time.Time) {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
	// the live case: a deploy.sh web copy from Nov 10 with no stamp, under a binary built on Nov 20
	write("index.html", "<html>old disk</html>", time.Date(2026, 11, 10, 16, 20, 12, 0, time.UTC))
	if b := body(); !strings.Contains(b, "embedded") {
		t.Fatalf("an older unstamped data dir should give way: %q", b)
	}
	// a later web-only deploy, stamped after the binary's build, wins again
	write(".build.json", `{"built_at":"2026-11-21T08:00:00Z"}`, time.Date(2026, 11, 21, 8, 0, 0, 0, time.UTC))
	write("index.html", "<html>new disk</html>", time.Date(2026, 11, 21, 8, 0, 0, 0, time.UTC))
	if b := body(); !strings.Contains(b, "new disk") {
		t.Fatalf("a newer data dir should win: %q", b)
	}
	// its stamp, not its file time, decides: a copy stamped before the binary gives way even with a fresh index.html
	write(".build.json", `{"built_at":"2026-11-19T00:00:00Z"}`, time.Now())
	write("index.html", "<html>older stamped disk</html>", time.Now())
	if b := body(); !strings.Contains(b, "embedded") {
		t.Fatalf("an older stamped data dir should give way: %q", b)
	}
	// a built-in copy without a stamp (a binary from before it) never takes over: the data dir wins, as before
	h = testSite(dir, fstest.MapFS{"index.html": {Data: []byte("<html>embedded</html>")}})
	if b := body(); !strings.Contains(b, "older stamped disk") {
		t.Fatalf("an unstamped built-in copy should leave the data dir in charge: %q", b)
	}
}

// Behind a reverse proxy that serves the hub under a sub-path (docs/web/web.md "Subpaths"), index.html's <base> says where.
func TestWebAppWritesTheProxyPrefixIntoBase(t *testing.T) {
	dir := t.TempDir()
	index := `<head><base href="/" /><script src="./assets/a-1.js"></script></head>app`
	writeWebTestFiles(t, dir, map[string]string{"index.html": index, "assets/a-1.js": `<base href="/" />`})
	h := testSite(dir, nil)
	get := func(p string, prefix ...string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", p, nil)
		for _, v := range prefix {
			r.Header.Add("X-Forwarded-Prefix", v)
		}
		h.ServeHTTP(w, r)
		return w
	}
	for _, c := range []struct {
		path, prefix, want string
	}{
		{"/", "", `<base href="/" />`},
		{"/s/laptop/abc", "/persona", `<base href="/persona/" />`},
		// not a plain path: ignored (every shape: webasset.TestForwardedPrefix)
		{"/", `/x" onload="alert(1)`, `<base href="/" />`},
	} {
		w := get(c.path, c.prefix)
		if w.Code != 200 || !strings.Contains(w.Body.String(), c.want) || strings.Count(w.Body.String(), "<base") != 1 {
			t.Errorf("%s with prefix %q: %d %q, want %s", c.path, c.prefix, w.Code, w.Body, c.want)
		}
		if w.Header().Get("Cache-Control") != "no-cache" || !strings.Contains(w.Header().Get("Vary"), "X-Forwarded-Prefix") {
			t.Errorf("%s with prefix %q: Cache-Control %q, Vary %q", c.path, c.prefix, w.Header().Get("Cache-Control"), w.Header().Get("Vary"))
		}
	}
	// only index.html is rewritten: a file is served as it is
	if w := get("/assets/a-1.js", "/persona"); w.Body.String() != `<base href="/" />` {
		t.Errorf("asset rewritten: %q", w.Body)
	}
	// the length matches what is sent, and a conditional request still gets its 304
	w := get("/", "/persona")
	if got, want := w.Header().Get("Content-Length"), len(strings.Replace(index, `href="/"`, `href="/persona/"`, 1)); got != strconv.Itoa(want) {
		t.Errorf("Content-Length %s, want %d", got, want)
	}
	if lm := w.Header().Get("Last-Modified"); lm != "" {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("X-Forwarded-Prefix", "/persona")
		r.Header.Set("If-Modified-Since", lm)
		w2 := httptest.NewRecorder()
		h.ServeHTTP(w2, r)
		if w2.Code != http.StatusNotModified {
			t.Errorf("conditional: %d", w2.Code)
		}
	} else {
		t.Error("no Last-Modified on index.html")
	}
}

// The assistant html card's worker (#4215) may load and connect to nothing; other assets carry no policy of their own.
func TestWebAppServesTheHTMLCardWorkerWithItsPolicy(t *testing.T) {
	dir := t.TempDir()
	writeWebTestFiles(t, dir, map[string]string{
		"index.html": "<html>app</html>", "assets/html-runtime.worker-Ab12.js": "worker", "assets/sheets.worker-Cd34.js": "sheets",
	})
	h := testSite(dir, nil)
	get := func(p string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", p, nil))
		return w
	}
	w := get("/assets/html-runtime.worker-Ab12.js")
	if w.Code != 200 || w.Body.String() != "worker" || w.Header().Get("Content-Security-Policy") != "default-src 'none'; script-src 'wasm-unsafe-eval'" {
		t.Fatalf("worker: %d %q %q", w.Code, w.Body, w.Header().Get("Content-Security-Policy"))
	}
	for _, p := range []string{"/assets/sheets.worker-Cd34.js", "/", "/assets/html-runtime.worker-Ab12.js.map"} {
		if csp := get(p).Header().Get("Content-Security-Policy"); csp != "" {
			t.Fatalf("%s: unexpected policy %q", p, csp)
		}
	}
}
