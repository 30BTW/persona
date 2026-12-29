package publicshare

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"pgregory.net/rapid"
)

func TestServeSiteBlocksHiddenFilesAndAllowsDoubleDotInSegment(t *testing.T) {
	root := t.TempDir()
	siteDir := filepath.Join(root, "web", "public-review")
	mustWrite := func(rel, body string) {
		t.Helper()
		full := filepath.Join(siteDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", full, err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatalf("write %s: %v", full, err)
		}
	}
	mustWrite("index.html", "<!doctype html><title>review</title>")
	mustWrite("review-assets/app.js", "console.log('ok');")
	mustWrite("review-assets/app..v2.js", "console.log('v2');")
	mustWrite("review-assets/.env", "SECRET=do-not-expose")
	mustWrite("review-assets/.git/HEAD", "ref: refs/heads/main")
	mustWrite("review-assets/sub/.hidden/token.txt", "top-secret")
	mustWrite("review-assets/sub/.DS_Store", "finder-meta")

	dedicated := func() bool { return true }
	emptyEmbed := fstest.MapFS{}

	// Hidden dotfiles and dot-directories under /review-assets/ must never be served.
	for _, target := range []string{
		"/review-assets/.env",
		"/review-assets/.git/HEAD",
		"/review-assets/sub/.hidden/token.txt",
		"/review-assets/sub/.DS_Store",
	} {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		rec := httptest.NewRecorder()
		ServeSite(rec, req, root, emptyEmbed, dedicated)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("GET %s returned status %d (body=%q), want 404", target, rec.Code, rec.Body.String())
		}
	}

	// Regular assets and filenames containing ".." inside a segment must be served.
	for _, tc := range []struct {
		target string
		want   string
	}{
		{"/review-assets/app.js", "console.log('ok');"},
		{"/review-assets/app..v2.js", "console.log('v2');"},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.target, nil)
		rec := httptest.NewRecorder()
		ServeSite(rec, req, root, emptyEmbed, dedicated)
		if rec.Code != http.StatusOK || rec.Body.String() != tc.want {
			t.Fatalf("GET %s returned (%d, %q), want (200, %q)", tc.target, rec.Code, rec.Body.String(), tc.want)
		}
	}
}

func TestRapidServeSiteHiddenSegmentPolicy(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		root := t.TempDir()
		siteDir := filepath.Join(root, "web", "public-review")
		if err := os.MkdirAll(siteDir, 0o755); err != nil {
			rt.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(siteDir, "index.html"), []byte("ok"), 0o600); err != nil {
			rt.Fatal(err)
		}

		// Build a 1..3 segment path beneath review-assets where at least one segment is dot-prefixed.
		segCount := rapid.IntRange(1, 3).Draw(rt, "segCount")
		hiddenIdx := rapid.IntRange(0, segCount-1).Draw(rt, "hiddenIdx")
		segs := make([]string, segCount)
		for i := range segs {
			base := rapid.StringMatching(`[a-z0-9][a-z0-9_-]{0,8}`).Draw(rt, "seg")
			if i == hiddenIdx {
				segs[i] = "." + base
			} else {
				segs[i] = base
			}
		}
		rel := filepath.Join(append([]string{"review-assets"}, segs...)...)
		full := filepath.Join(siteDir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			rt.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("secret"), 0o600); err != nil {
			rt.Fatal(err)
		}

		urlPath := "/review-assets/" + strings.Join(segs, "/")
		req := httptest.NewRequest(http.MethodGet, urlPath, nil)
		rec := httptest.NewRecorder()
		ServeSite(rec, req, root, fstest.MapFS{}, func() bool { return true })
		if rec.Code != http.StatusNotFound {
			rt.Fatalf("hidden asset %q served with status %d", urlPath, rec.Code)
		}
		if strings.Contains(rec.Body.String(), "secret") {
			rt.Fatalf("hidden asset %q leaked body", urlPath)
		}

		// A visible filename containing internal ".." must still be allowed.
		prefix := rapid.StringMatching(`[a-z][a-z0-9]{1,5}`).Draw(rt, "prefix")
		suffix := rapid.StringMatching(`[a-z0-9]{1,5}`).Draw(rt, "suffix")
		visName := prefix + ".." + suffix + ".js"
		visFull := filepath.Join(siteDir, "review-assets", visName)
		if err := os.MkdirAll(filepath.Dir(visFull), 0o755); err != nil {
			rt.Fatal(err)
		}
		if err := os.WriteFile(visFull, []byte("visible-ok"), 0o600); err != nil {
			rt.Fatal(err)
		}
		req2 := httptest.NewRequest(http.MethodGet, "/review-assets/"+visName, nil)
		rec2 := httptest.NewRecorder()
		ServeSite(rec2, req2, root, fstest.MapFS{}, func() bool { return true })
		if rec2.Code != http.StatusOK || rec2.Body.String() != "visible-ok" {
			rt.Fatalf("visible asset %q returned (%d, %q), want 200 visible-ok", visName, rec2.Code, rec2.Body.String())
		}
	})
}
