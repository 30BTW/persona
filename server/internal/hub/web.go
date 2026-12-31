package hub

import (
	"embed"
	"io/fs"
	"net/http"

	"github.com/nwverse/persona/server/internal/hub/personas"
	"github.com/nwverse/persona/server/internal/webasset"
)

// webDist is the web client built into a published personad (scripts/release/publish.sh copies web/dist here before building);
// in other builds only the placeholder is there. Its hashed assets and its third-party-licenses.txt are kept gzipped
// (webasset.Precompress, run by the build after the copy): name.gz instead of name.
//
//go:embed all:webdist
var webDist embed.FS

// webApp serves the built-in web client from <data dir>/web and falls back to the embedded copy. All file selection,
// cache, compression and fallback policy is webasset's; the root only supplies the embedded FS, gzip negotiation and
// the already-resolved sign-in identity.
func webApp(dir string) http.Handler {
	return webAppWithIdentity(dir, nil)
}

func webAppWithIdentity(dir string, identity func(*http.Request) *indexSignInMeta) http.Handler {
	embedded, _ := fs.Sub(webDist, "webdist")
	return webFromWithIdentity(dir, embedded, identity)
}

func webFrom(dir string, embedded fs.FS) http.Handler {
	return webFromWithIdentity(dir, embedded, nil)
}

func webFromWithIdentity(dir string, embedded fs.FS, identity func(*http.Request) *indexSignInMeta) http.Handler {
	opt := webasset.Options{GzipWanted: gzipWanted, BrotliWanted: brotliWanted}
	if identity != nil {
		opt.Identity = func(r *http.Request, body []byte) []byte {
			return personas.InjectSignInIdentity(body, identity(r))
		}
	}
	return webasset.New(dir, embedded, opt)
}

// rootTags, serveIndex and setETag are the static-file helpers the Web Shell registry (web_shells.go, intentionally
// outside this move) still calls. The policy and content cache live in webasset; these names adapt the root's gzip
// negotiation and identity type for that caller.
type rootTags struct{ tags webasset.Tags }

func (t *rootTags) of(site fs.FS, name string) (string, bool) { return t.tags.Of(site, name) }

func setETag(w http.ResponseWriter, r *http.Request, tag string, size int64, name string) {
	webasset.SetETag(w, r, tag, size, name, gzipWanted)
}

func serveIndex(w http.ResponseWriter, r *http.Request, site fs.FS, builtIn bool, tags *rootTags, identity func(*http.Request) *indexSignInMeta) {
	opt := webasset.Options{GzipWanted: gzipWanted}
	if identity != nil {
		opt.Identity = func(r *http.Request, body []byte) []byte {
			return personas.InjectSignInIdentity(body, identity(r))
		}
	}
	webasset.ServeIndex(w, r, site, builtIn, &tags.tags, opt)
}
