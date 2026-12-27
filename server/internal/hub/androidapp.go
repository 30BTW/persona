package hub

import (
	"net/http"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/hub/updateprogram"
)

// The stable directory keeps its existing on-disk layout. Beta has its own
// signed-APK cache so version codes never keep a phone on the other channel.
func (h *Hub) androidUpdateDir() string {
	dir := filepath.Join(h.cfg.dir, "apps", "android")
	if h.upd != nil && h.upd.SelectedBeta() {
		return filepath.Join(dir, "beta")
	}
	return dir
}

// androidAppRoutes is the white-box registration seam; the APK metadata, download and gzip mechanics live in
// hub/updateprogram behind AndroidAppDeps.
func (h *Hub) androidAppRoutes(api *http.ServeMux) {
	updateprogram.RegisterAndroidAppRoutes(api, h.androidAppDeps())
}

func (h *Hub) androidAppDeps() updateprogram.AndroidAppDeps {
	return updateprogram.AndroidAppDeps{
		Dir:        h.androidUpdateDir,
		GzipWanted: gzipWanted,
		Logf:       h.logf,
	}
}
