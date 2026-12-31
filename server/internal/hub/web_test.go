package hub

import (
	"bytes"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/nwverse/persona/server/internal/webasset"
)

// precompressedSite is site as a published personad embeds it: written out, run through webasset.Precompress (what
// the build does), read back with no modification times (like embed.FS).
func precompressedSite(t testing.TB, site fstest.MapFS) fstest.MapFS {
	t.Helper()
	dir := t.TempDir()
	for name, f := range site {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, f.Data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := webasset.Precompress(dir); err != nil {
		t.Fatal(err)
	}
	out := fstest.MapFS{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(p)
		rel, _ := filepath.Rel(dir, p)
		out[filepath.ToSlash(rel)] = &fstest.MapFile{Data: data}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// The built-in copy's precompressed assets answer every request as the plain files did: the oracle is the same site
// not precompressed, behind the same gzipResponses. Only a gzipped answer may differ, by having a Content-Length;
// it is then exactly the stored bytes, not compressed again.
func TestWebAppServesPrecompressedAssetsAsThePlainFiles(t *testing.T) {
	js := strings.Repeat("export const answer = 42; // a hashed chunk\n", 100)
	plain := fstest.MapFS{
		"index.html":               {Data: []byte("<html>" + strings.Repeat("<p>app</p>", 200) + "</html>")},
		"sw.js":                    {Data: []byte(js)},
		"assets/App-1.js":          {Data: []byte(strings.Repeat(js, 25))}, // past io.Copy's 32 KB buffer
		"assets/styles-2.css":      {Data: []byte(strings.Repeat("a{color:red}\n", 200))},
		"assets/icon-3.png":        {Data: append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{0, 1, 2, 3}, 600)...)},
		"assets/small-4.js":        {Data: []byte("export {};")},
		"admin/index.html":         {Data: []byte("<html>admin</html>")},
		"admin/assets/admin-5.js":  {Data: []byte(js)},
		"third-party-licenses.txt": {Data: []byte(strings.Repeat("MIT License, Copyright (c) the authors\n", 100))},
	}
	stored := precompressedSite(t, plain)
	if _, ok := stored["assets/App-1.js"]; ok || stored["assets/App-1.js.gz"] == nil || stored["sw.js"] == nil ||
		stored["third-party-licenses.txt.gz"] == nil {
		t.Fatalf("not precompressed as the build does: %v", slices.Sorted(maps.Keys(stored)))
	}
	oracle := gzipResponses(t.Logf, webFrom(t.TempDir(), plain))
	h := gzipResponses(t.Logf, webFrom(t.TempDir(), stored))
	browser := "gzip, deflate, br, zstd"
	requests := []struct {
		name, method string
		header       map[string]string
	}{
		{"gzip", "GET", map[string]string{"Accept-Encoding": browser}},
		{"identity", "GET", nil},
		{"gzip;q=0", "GET", map[string]string{"Accept-Encoding": "gzip;q=0, br"}},
		{"HEAD", "HEAD", map[string]string{"Accept-Encoding": browser}},
		{"Range", "GET", map[string]string{"Accept-Encoding": browser, "Range": "bytes=10-99"}},
		{"suffix Range", "GET", map[string]string{"Range": "bytes=-50"}},
		{"If-Modified-Since", "GET", map[string]string{"Accept-Encoding": browser, "If-Modified-Since": "Mon, 02 Jan 2006 15:04:05 GMT"}},
	}
	paths := []string{"/assets/App-1.js", "/assets/styles-2.css", "/assets/icon-3.png", "/assets/small-4.js", "/",
		"/s/laptop/abc", "/sw.js", "/admin/assets/admin-5.js", "/assets/gone-6.js", "/assets/App-1.js.gz",
		"/third-party-licenses.txt", "/third-party-licenses.txt.gz"}
	decoded := func(w *httptest.ResponseRecorder) string {
		if w.Header().Get("Content-Encoding") == "gzip" {
			return gunzip(t, w.Body.Bytes())
		}
		return w.Body.String()
	}
	for _, p := range paths {
		for _, rq := range requests {
			serve := func(h http.Handler) *httptest.ResponseRecorder {
				r := httptest.NewRequest(rq.method, p, nil)
				for k, v := range rq.header {
					r.Header.Set(k, v)
				}
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				return w
			}
			want, got := serve(oracle), serve(h)
			wantH, gotH := want.Header().Clone(), got.Header().Clone()
			if wantH.Get("Content-Encoding") == "gzip" { // compressed as it went: no length to compare
				gotH.Del("Content-Length")
			}
			if got.Code != want.Code || !reflect.DeepEqual(gotH, wantH) || decoded(got) != decoded(want) {
				t.Errorf("%s %s: got %d %v (%d body bytes), want %d %v (%d)", rq.name, p, got.Code, gotH, got.Body.Len(),
					want.Code, wantH, want.Body.Len())
			}
			if gz := stored[strings.TrimPrefix(p, "/")+webasset.Suffix]; gz != nil && got.Header().Get("Content-Encoding") == "gzip" &&
				!bytes.Equal(got.Body.Bytes(), gz.Data) {
				t.Errorf("%s %s: compressed again instead of sent as stored", rq.name, p)
			}
		}
	}
	// A stored copy that does not decompress is the build's fault: an error, not one a cache keeps for a year.
	stored["assets/broken-7.js.gz"] = &fstest.MapFile{Data: []byte("not gzip")}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/assets/broken-7.js", nil))
	if w.Code != http.StatusInternalServerError || w.Header().Get("Cache-Control") != "" {
		t.Fatalf("broken stored asset: %d, Cache-Control %q", w.Code, w.Header().Get("Cache-Control"))
	}
}

// A first-screen asset the web build also wrote as name.br goes out as that copy, as it is stored, only to a GET that
// takes br, for the built-in copy; every other request gets what it got before (the oracle: the same site without
// the .br copies). The copy itself is never a file of its own. Go has no brotli decoder, so the copy here is opaque
// bytes: what counts is that they are sent unchanged; a real build is checked end to end in the PR.
func TestWebAppServesStoredBrotliCopies(t *testing.T) {
	js := strings.Repeat("export const answer = 42; // a first-screen chunk\n", 100)
	plain := fstest.MapFS{
		"index.html":          {Data: []byte("<html>app</html>")},
		"assets/App-1.js":     {Data: []byte(js)},
		"assets/styles-2.css": {Data: []byte(strings.Repeat("a{color:red}\n", 200))}, // no .br copy
	}
	br := []byte("\x1b\x00brotli copy of App-1.js")
	withCopy := maps.Clone(plain)
	withCopy["assets/App-1.js.br"] = &fstest.MapFile{Data: br}
	stored := precompressedSite(t, withCopy)
	if stored["assets/App-1.js.br"] == nil || stored["assets/App-1.js.gz"] == nil {
		t.Fatalf("not as the build leaves it: %v", slices.Sorted(maps.Keys(stored)))
	}
	oracle := gzipResponses(t.Logf, webFrom(t.TempDir(), plain))
	h := gzipResponses(t.Logf, webFrom(t.TempDir(), stored))
	browser := "gzip, deflate, br, zstd"
	for _, c := range []struct {
		name, method, path, accept, rangeHeader string
		brotli                                  bool // the stored copy, else the oracle's answer
		status                                  int
	}{
		{"browser", "GET", "/assets/App-1.js", browser, "", true, 200},
		{"br only", "GET", "/assets/App-1.js", "br", "", true, 200},
		{"br;q=0", "GET", "/assets/App-1.js", "gzip, br;q=0", "", false, 200},
		{"gzip only", "GET", "/assets/App-1.js", "gzip", "", false, 200},
		{"star", "GET", "/assets/App-1.js", "*", "", false, 200},
		{"identity", "GET", "/assets/App-1.js", "", "", false, 200},
		{"HEAD", "HEAD", "/assets/App-1.js", browser, "", false, 200},
		{"Range", "GET", "/assets/App-1.js", browser, "bytes=10-99", false, 206},
		{"no copy", "GET", "/assets/styles-2.css", browser, "", false, 200},
		{"the copy itself", "GET", "/assets/App-1.js.br", browser, "", false, 404},
		{"the copy itself, identity", "GET", "/assets/App-1.js.br", "", "", false, 404},
	} {
		serve := func(h http.Handler) *httptest.ResponseRecorder {
			r := httptest.NewRequest(c.method, c.path, nil)
			if c.accept != "" {
				r.Header.Set("Accept-Encoding", c.accept)
			}
			if c.rangeHeader != "" {
				r.Header.Set("Range", c.rangeHeader)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			return w
		}
		got := serve(h)
		if got.Code != c.status {
			t.Errorf("%s: status %d, want %d", c.name, got.Code, c.status)
			continue
		}
		if c.brotli {
			hd := got.Header()
			if hd.Get("Content-Encoding") != "br" || !bytes.Equal(got.Body.Bytes(), br) ||
				!strings.HasPrefix(hd.Get("Content-Type"), "text/javascript") || !slices.Contains(hd.Values("Vary"), "Accept-Encoding") ||
				!strings.Contains(hd.Get("Cache-Control"), "immutable") || hd.Get("X-Content-Type-Options") != "nosniff" {
				t.Errorf("%s: got %v %q, want the stored brotli copy", c.name, hd, got.Body.Bytes())
			}
			continue
		}
		want := serve(oracle)
		wantH, gotH := want.Header().Clone(), got.Header().Clone()
		if wantH.Get("Content-Encoding") == "gzip" {
			gotH.Del("Content-Length")
		}
		decoded := func(w *httptest.ResponseRecorder) string {
			if w.Header().Get("Content-Encoding") == "gzip" {
				return gunzip(t, w.Body.Bytes())
			}
			return w.Body.String()
		}
		if got.Code != want.Code || !reflect.DeepEqual(gotH, wantH) || decoded(got) != decoded(want) {
			t.Errorf("%s: got %d %v, want %d %v", c.name, got.Code, gotH, want.Code, wantH)
		}
	}
	// The data dir (deploy.sh web) has the copies too, and sends none of them: plain files, compressed as they go.
	dir := t.TempDir()
	for name, f := range withCopy {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, f.Data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	disk := gzipResponses(t.Logf, webFrom(dir, nil))
	for _, c := range []struct {
		path   string
		status int
		body   string
	}{{"/assets/App-1.js", 200, js}, {"/assets/App-1.js.br", 404, ""}} {
		r := httptest.NewRequest("GET", c.path, nil)
		r.Header.Set("Accept-Encoding", browser)
		w := httptest.NewRecorder()
		disk.ServeHTTP(w, r)
		if w.Code != c.status || w.Header().Get("Content-Encoding") == "br" || c.status == 200 && gunzip(t, w.Body.Bytes()) != c.body {
			t.Errorf("data dir %s: %d %v", c.path, w.Code, w.Header())
		}
	}
}

// The built-in copy's root files keep their names across builds and have no modification time: no-cache with an ETag
// of their content, so a repeat load (the service worker's network-first icons, the shell) is a 304, not the file
// again. index.html's covers the sub-path's <base>, and is weak when it goes gzipped. Hashed assets stay a year; the
// data dir's root files revalidate by Last-Modified.
func TestWebAppRevalidatesRootFiles(t *testing.T) {
	icon := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{0, 1, 2, 3}, 600)...)
	site := fstest.MapFS{
		"index.html":      {Data: []byte(`<head><base href="/" /></head>` + strings.Repeat("<p>app</p>", 200))},
		"app-icon-64.png": {Data: icon},
		"sw.js":           {Data: []byte("self")},
		"assets/App-1.js": {Data: []byte("export {};")},
	}
	h := gzipResponses(t.Logf, webFrom(t.TempDir(), site))
	get := func(p string, header ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", p, nil)
		for i := 0; i+1 < len(header); i += 2 {
			r.Header.Set(header[i], header[i+1])
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	browser := "gzip, deflate, br, zstd"
	for _, c := range []struct {
		path, prefix, accept string
		weak                 bool
	}{
		{"/app-icon-64.png", "", browser, false}, // not compressed: strong
		{"/sw.js", "", browser, false},           // under gzipMinSize: sent as it is
		{"/", "", browser, true},
		{"/", "", "", false},
		{"/s/laptop/abc", "/persona", browser, true},
	} {
		w := get(c.path, "Accept-Encoding", c.accept, "X-Forwarded-Prefix", c.prefix)
		tag := w.Header().Get("ETag")
		if w.Code != 200 || w.Header().Get("Cache-Control") != "no-cache" || tag == "" || strings.HasPrefix(tag, "W/") != c.weak {
			t.Fatalf("%s %q %q: %d Cache-Control %q ETag %q", c.path, c.prefix, c.accept, w.Code, w.Header().Get("Cache-Control"), tag)
		}
		again := get(c.path, "Accept-Encoding", c.accept, "X-Forwarded-Prefix", c.prefix, "If-None-Match", tag)
		if again.Code != http.StatusNotModified || again.Body.Len() != 0 || again.Header().Get("ETag") != tag {
			t.Errorf("%s %q %q: revalidated %d, ETag %q, want 304 with %q", c.path, c.prefix, c.accept, again.Code, again.Header().Get("ETag"), tag)
		}
	}
	// the sub-path's page is other bytes, so another tag: the root's does not revalidate it
	root, sub := get("/").Header().Get("ETag"), get("/", "X-Forwarded-Prefix", "/persona").Header().Get("ETag")
	if root == sub || get("/", "X-Forwarded-Prefix", "/persona", "If-None-Match", root).Code != 200 {
		t.Errorf("sub-path index.html tag %q, root %q", sub, root)
	}
	if w := get("/assets/App-1.js"); !strings.Contains(w.Header().Get("Cache-Control"), "immutable") || w.Header().Get("ETag") != "" {
		t.Errorf("asset: %v", w.Header())
	}
	// The data dir: Last-Modified as before, and no-cache too.
	dir := t.TempDir()
	for name, f := range site {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, f.Data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	disk := webFrom(dir, nil)
	w := httptest.NewRecorder()
	disk.ServeHTTP(w, httptest.NewRequest("GET", "/app-icon-64.png", nil))
	lm := w.Header().Get("Last-Modified")
	if w.Header().Get("Cache-Control") != "no-cache" || lm == "" || w.Header().Get("ETag") != "" {
		t.Fatalf("data dir icon: %v", w.Header())
	}
	r := httptest.NewRequest("GET", "/app-icon-64.png", nil)
	r.Header.Set("If-Modified-Since", lm)
	w = httptest.NewRecorder()
	disk.ServeHTTP(w, r)
	if w.Code != http.StatusNotModified {
		t.Errorf("data dir icon revalidated: %d", w.Code)
	}
}
