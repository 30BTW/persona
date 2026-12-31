// Serving the web client's files: source selection between the data directory and the copy built into personad,
// hidden-path refusal, hashed-asset caching, SPA fallback, stored gzip/brotli copies, ETags and index.html's base and
// identity rendering. The hub root only supplies the embedded files and compression negotiation.

package webasset

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/telemetry"
)

// Options are the hub-owned pieces of request policy: compression negotiation and optional sign-in identity
// rendering. Identity receives the index bytes after the sub-path base is applied and returns the bytes to send.
type Options = options

type options struct {
	GzipWanted   func(*http.Request) bool
	BrotliWanted func(*http.Request) bool
	Identity     func(*http.Request, []byte) []byte
}

// New serves dir's web copy, falling back to embedded when the data directory has no index or is older than the
// built-in copy. A nil embedded FS means only dir can serve.
func New(dir string, embedded fs.FS, opt Options) http.Handler {
	tags := &Tags{}
	var hasEmbedded bool
	var embeddedAt time.Time
	if embedded != nil {
		if st, err := fs.Stat(embedded, "index.html"); err == nil && !st.IsDir() {
			hasEmbedded, embeddedAt = true, buildTime(embedded)
		}
	}
	disk := &diskStamp{}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var site fs.FS
		builtIn := false
		if st, err := os.Stat(filepath.Join(dir, "index.html")); err == nil && !st.IsDir() && !(hasEmbedded && embeddedAt.After(disk.at(dir, st))) {
			site = os.DirFS(dir)
		} else if hasEmbedded {
			site, builtIn = embedded, true
		}
		if site == nil {
			http.NotFound(w, r)
			return
		}
		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		file := name
		asset, hidden := strings.HasPrefix(name, "assets/"), HiddenPathSegment(name)
		extensionZip := name == "browser-extension.zip"
		kept := asset || name == Licenses
		storedForm := builtIn && (asset && strings.HasSuffix(name, Suffix) || name == Licenses+Suffix) ||
			asset && strings.HasSuffix(name, BrotliSuffix)
		stored := false
		if name == "" || hidden || storedForm || !IsStaticFile(site, name) {
			switch {
			case builtIn && kept && !hidden && !storedForm && IsStaticFile(site, name+Suffix):
				stored = true
			case asset || extensionZip:
				http.NotFound(w, r)
				return
			default:
				file = "index.html"
			}
		}
		root := rootFile(file)
		if w.Header().Get("Cache-Control") == "" {
			switch {
			case root:
				w.Header().Set("Cache-Control", "no-cache")
			case asset:
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			}
		}
		switch {
		case extensionZip:
			w.Header().Set("Content-Type", "application/zip")
		case path.Ext(file) == ".webmanifest":
			w.Header().Set("Content-Type", "application/manifest+json")
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if htmlRuntimeWorker(name) {
			w.Header().Set("Content-Security-Policy", htmlRuntimeWorkerCSP)
		}
		if file == "index.html" {
			ServeIndex(w, r, site, builtIn, tags, opt)
			return
		}
		if builtIn && asset && opt.BrotliWanted != nil && opt.BrotliWanted(r) && serveBrotli(w, r, site, name) {
			return
		}
		if stored {
			serveStored(w, r, site, file, opt.GzipWanted)
			return
		}
		f, err := site.Open(file)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		st, err := f.Stat()
		rs, ok := f.(io.ReadSeeker)
		if err != nil || !ok {
			http.NotFound(w, r)
			return
		}
		if builtIn && root {
			if tag, ok := tags.Of(site, file); ok {
				SetETag(w, r, tag, st.Size(), file, opt.GzipWanted)
			}
		}
		http.ServeContent(w, r, path.Base(file), st.ModTime(), rs)
	})
}

// HiddenPathSegment reports whether any slash-separated segment of a cleaned static path starts with a leading dot.
func HiddenPathSegment(name string) bool {
	for _, seg := range strings.Split(name, "/") {
		if strings.HasPrefix(seg, ".") {
			return true
		}
	}
	return false
}

// IsStaticFile reports whether name exists in site and is not a directory.
func IsStaticFile(site fs.FS, name string) bool {
	st, err := fs.Stat(site, name)
	return err == nil && !st.IsDir()
}

// buildStampFile is where the web build writes when it was made (web/vite.config.ts `buildStamp`): {"built_at": RFC 3339}.
// A dot file, so it is never served.
const buildStampFile = ".build.json"

// buildTime is when the copy in site was built, from its buildStampFile; zero when it has none (a build from before
// it) or it cannot be read.
func buildTime(site fs.FS) time.Time {
	b, err := fs.ReadFile(site, buildStampFile)
	if err != nil {
		return time.Time{}
	}
	var stamp struct {
		BuiltAt time.Time `json:"built_at"`
	}
	if json.Unmarshal(b, &stamp) != nil {
		return time.Time{}
	}
	return stamp.BuiltAt
}

// diskStamp keeps when the data dir's copy was built, read again only when its index.html changes (deploy.sh web swaps
// the whole directory in, so a new copy always brings a new index.html). A copy without a stamp, from a build before
// it, counts from its index.html's modification time: the build's, which tar keeps when deploy.sh web unpacks it.
type diskStamp struct {
	mu    sync.Mutex
	index time.Time
	size  int64
	built time.Time
}

func (d *diskStamp) at(dir string, index os.FileInfo) time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !index.ModTime().Equal(d.index) || index.Size() != d.size {
		d.index, d.size = index.ModTime(), index.Size()
		d.built = buildTime(os.DirFS(dir))
		if d.built.IsZero() {
			d.built = index.ModTime()
		}
	}
	return d.built
}

// rootFile: a file beside index.html that keeps its name across builds (the shell, sw.js, the manifest, the icons,
// compatibility-bootstrap.js). Not the licenses, which the build may keep gzipped (Precompressible) and which
// are served as before.
func rootFile(file string) bool {
	return !strings.Contains(file, "/") && file != Licenses
}

// rootTags is the ETag of each root file of the built-in copy, worked out on its first request and kept by name: the
// embedded files never change while the hub runs (webFrom keeps one per copy).
// Tags keeps the ETag of each root file of the built-in copy, worked out on its first request and kept by name.
type Tags struct{ m sync.Map }

func (t *Tags) Of(site fs.FS, name string) (string, bool) {
	if v, ok := t.m.Load(name); ok {
		return v.(string), true
	}
	b, err := fs.ReadFile(site, name)
	if err != nil {
		return "", false
	}
	tag := contentTag(b)
	t.m.Store(name, tag)
	return tag, true
}

// contentTag is a strong ETag of b: the first 128 bits of its SHA-256.
func contentTag(b []byte) string {
	sum := sha256.Sum256(b)
	return `"` + base64.RawURLEncoding.EncodeToString(sum[:16]) + `"`
}

// contentTag is a strong ETag of b: the first 128 bits of its SHA-256.

// SetETag sets the built-in copy's strong content tag, weak when gzip negotiation would compress the answer.
func SetETag(w http.ResponseWriter, r *http.Request, tag string, size int64, name string, gzipWanted func(*http.Request) bool) {
	ct := w.Header().Get("Content-Type")
	if ct == "" {
		ct = mime.TypeByExtension(path.Ext(name))
	}
	if ct == "" {
		return
	}
	if gzipWanted != nil && gzipWanted(r) && size >= MinSize && CompressibleType(ct) {
		tag = "W/" + tag
	}
	w.Header().Set("ETag", tag)
}

// serveStored serves the file name that site keeps as name + Suffix. A request gzipResponses would
// compress (gzipWanted) gets the stored bytes, marked as gzip, which gzipResponses then passes on as they are. Any
// other (no gzip, HEAD, a range) gets them decompressed as they are read (gunzipSeeker), the same answer as for the
// plain file.
func serveStored(w http.ResponseWriter, r *http.Request, site fs.FS, name string, wanted func(*http.Request) bool) {
	f, err := site.Open(name + Suffix)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	rs, ok := f.(io.ReadSeeker)
	if err != nil || !ok {
		http.NotFound(w, r)
		return
	}
	// The type goes by the plain name, as http.ServeContent would; one only sniffing could tell is sent decompressed.
	if ct := mime.TypeByExtension(path.Ext(name)); ct != "" && wanted != nil && wanted(r) {
		h := w.Header()
		h.Set("Content-Type", ct)
		h.Set("Content-Encoding", "gzip")
		h.Add("Vary", "Accept-Encoding")
		http.ServeContent(w, r, path.Base(name), st.ModTime(), rs)
		return
	}
	plain, err := newGunzipSeeker(rs)
	if err != nil { // a broken build; not to be kept for a year by a cache
		w.Header().Del("Cache-Control")
		http.Error(w, "broken asset", http.StatusInternalServerError)
		return
	}
	http.ServeContent(w, r, path.Base(name), st.ModTime(), plain)
}

// serveBrotli sends the brotli copy the web build wrote of the asset name (name + BrotliSuffix), as it is
// stored, to a request brotliWanted took; gzipResponses passes an answer that has its Content-Encoding on as it is.
// It reports false, having written nothing, when there is no copy or its type cannot be told by name: the request
// then gets the gzip or plain file, as before.
func serveBrotli(w http.ResponseWriter, r *http.Request, site fs.FS, name string) bool {
	ct := mime.TypeByExtension(path.Ext(name))
	if ct == "" {
		return false
	}
	f, err := site.Open(name + BrotliSuffix)
	if err != nil {
		return false
	}
	defer f.Close()
	st, err := f.Stat()
	rs, ok := f.(io.ReadSeeker)
	if err != nil || !ok || st.IsDir() {
		return false
	}
	h := w.Header()
	h.Set("Content-Type", ct)
	h.Set("Content-Encoding", "br")
	h.Add("Vary", "Accept-Encoding")
	http.ServeContent(w, r, path.Base(name), st.ModTime(), rs)
	return true
}

// gunzipSeeker reads a gzip file's content as http.ServeContent reads a file: its size comes from the gzip trailer
// (ISIZE, which gzip.Reader checks at the end), so a HEAD decompresses nothing, a GET as it is sent, and a range only
// up to its end. A seek back starts decompressing again from the top.
type gunzipSeeker struct {
	src       io.ReadSeeker // the gzip bytes
	zr        *gzip.Reader
	size      int64
	pos, want int64 // where zr is, where the next Read starts
}

func newGunzipSeeker(src io.ReadSeeker) (*gunzipSeeker, error) {
	var trailer [4]byte
	if _, err := src.Seek(-int64(len(trailer)), io.SeekEnd); err != nil {
		return nil, err
	}
	if _, err := io.ReadFull(src, trailer[:]); err != nil {
		return nil, err
	}
	if _, err := src.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	zr, err := gzip.NewReader(src) // reads and checks the header
	if err != nil {
		return nil, err
	}
	size := int64(trailer[0]) | int64(trailer[1])<<8 | int64(trailer[2])<<16 | int64(trailer[3])<<24
	return &gunzipSeeker{src: src, zr: zr, size: size}, nil
}

func (g *gunzipSeeker) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekCurrent:
		offset += g.want
	case io.SeekEnd:
		offset += g.size
	}
	if offset < 0 {
		return 0, errors.New("gunzipSeeker: negative position")
	}
	g.want = offset
	return offset, nil
}

func (g *gunzipSeeker) Read(p []byte) (int, error) {
	if g.want < g.pos { // back: from the top again
		if _, err := g.src.Seek(0, io.SeekStart); err != nil {
			return 0, err
		}
		if err := g.zr.Reset(g.src); err != nil {
			return 0, err
		}
		g.pos = 0
	}
	if g.want > g.pos {
		n, err := io.CopyN(io.Discard, g.zr, g.want-g.pos)
		g.pos += n
		if err != nil {
			return 0, err
		}
	}
	n, err := g.zr.Read(p)
	g.pos += int64(n)
	g.want = g.pos
	return n, err
}

// serveIndex serves index.html with its <base> at the sub-path a reverse proxy serves the hub under (docs/web/web.md "Subpaths"):
// the page's files are relative to it and lib/base.ts reads it for the API, the WebSocket and the page's routes. The
// same file answers differently per X-Forwarded-Prefix, so a cache must key on it (Vary). The built-in copy's ETag is
// that of the bytes sent: at the root the file's (kept in tags), under a sub-path worked out each time.
// htmlRuntimeWorkerCSP is the policy of the worker that runs an assistant html card's code on the web (#4215,
// web/src/lib/html-runtime/, docs/assistant/assistant-views.md "Free-form HTML rendering"): it may load and connect to
// nothing. The worker is one file with QuickJS built in and gets the WebAssembly compiled from the page, so it needs
// nothing but to instantiate it ('wasm-unsafe-eval'). One of the layers between a card and the network: the card's
// code has no network API in QuickJS, and the worker removes its own once QuickJS is up.
const htmlRuntimeWorkerCSP = "default-src 'none'; script-src 'wasm-unsafe-eval'"

// htmlRuntimeWorker: the web build's html card worker, assets/html-runtime.worker-<hash>.js (Vite names it so).
func htmlRuntimeWorker(name string) bool {
	return strings.HasPrefix(name, "assets/html-runtime.worker-") && strings.HasSuffix(name, ".js") && !strings.Contains(strings.TrimPrefix(name, "assets/"), "/")
}

// ServeIndex renders index.html with its sub-path base, optional identity and revalidation headers.
func ServeIndex(w http.ResponseWriter, r *http.Request, site fs.FS, builtIn bool, tags *Tags, opt Options) {
	b, err := fs.ReadFile(site, "index.html")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	var mod time.Time
	if st, err := fs.Stat(site, "index.html"); err == nil {
		mod = st.ModTime()
	}
	w.Header().Add("Vary", "X-Forwarded-Prefix")
	if telemetry.EnvelopesOn() { // the web app's Sentry SDK may profile its own page (docs/web/web.md "Sentry SDK")
		w.Header().Set("Document-Policy", "js-profiling")
	}
	prefix := ForwardedPrefix(r)
	body := withBase(b, prefix)
	if opt.Identity != nil {
		w.Header().Add("Vary", "Accept-Language")
		body = opt.Identity(r, body)
		// Dynamic sign-in identity can change without changing index.html's disk mtime: key revalidation
		// on the rendered content ETag so look/name updates never receive a stale 304.
		mod = time.Time{}
		SetETag(w, r, contentTag(body), int64(len(body)), "index.html", opt.GzipWanted)
	} else if builtIn {
		tag, ok := contentTag(body), true
		if prefix == "" {
			tag, ok = tags.Of(site, "index.html")
		}
		if ok {
			SetETag(w, r, tag, int64(len(body)), "index.html", opt.GzipWanted)
		}
	}
	http.ServeContent(w, r, "index.html", mod, bytes.NewReader(body))
}

// baseTag is index.html's <base> as web/index.html writes it (and Vite keeps it).
var baseTag = []byte(`<base href="/" />`)

// withBase points index.html's <base> at prefix + "/"; at the root (prefix "") the page is as it was built.
func withBase(index []byte, prefix string) []byte {
	if prefix == "" {
		return index
	}
	return bytes.Replace(index, baseTag, []byte(`<base href="`+prefix+`/" />`), 1)
}
