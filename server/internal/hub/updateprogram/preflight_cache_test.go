package updateprogram

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
	"github.com/nwverse/persona/server/internal/updatelayers"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

type preflightTestInventory struct {
	mu      sync.Mutex
	apps    map[string]assistantwire.ClientApp
	names   map[string]string
	live    []LiveClient
	revoked map[string]bool
}

func (i *preflightTestInventory) Snapshot(_ context.Context, _ time.Time) (map[string]assistantwire.ClientApp, bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	out := make(map[string]assistantwire.ClientApp, len(i.apps))
	for k, v := range i.apps {
		out[k] = v
	}
	return out, true
}

func (i *preflightTestInventory) DeviceNames(_ context.Context, _ time.Time) (map[string]string, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	out := make(map[string]string, len(i.names))
	for k, v := range i.names {
		out[k] = v
	}
	return out, nil
}

func (i *preflightTestInventory) IsRevoked(id string) bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.revoked[id]
}

func (i *preflightTestInventory) LiveClients() []LiveClient {
	i.mu.Lock()
	defer i.mu.Unlock()
	return append([]LiveClient(nil), i.live...)
}

type preflightTestHub struct {
	Activity
	Notifier
	inventory *preflightTestInventory
	config    HubConfig
	build     update.Build
	source    Source
	lang      i18n.Lang
	mu        sync.Mutex
	logs      []string
	u         coordinator
}

func newPreflightTestHub(t *testing.T, sourceURL string) *preflightTestHub {
	t.Helper()
	root := t.TempDir()
	h := &preflightTestHub{
		inventory: &preflightTestInventory{
			apps:  map[string]assistantwire.ClientApp{},
			names: map[string]string{},
		},
		build:  update.Make("v1.0.0", update.Release, "202611021500", sourceURL),
		source: Source{URL: sourceURL, From: UpdateFromBuild},
		lang:   i18n.En,
	}
	h.config.Present = true
	h.config.Dir = root
	h.u.Connect(HubPorts{
		Activity: h,
		Notifier: h,
		Clients:  h.inventory,
		Store:    func() SettingsStore { return nil },
		Config:   func() HubConfig { return h.config },
		Version:  func() string { return h.build.Version },
		Build:    func() update.Build { return h.build },
		Logf: func(format string, args ...any) {
			h.mu.Lock()
			h.logs = append(h.logs, fmt.Sprintf(format, args...))
			h.mu.Unlock()
		},
		Lang: func() i18n.Lang {
			h.mu.Lock()
			defer h.mu.Unlock()
			return h.lang
		},
		Slot:        func() *hubedge.Slot { return nil },
		Source:      func() Source { return h.source },
		SelfUpdates: func() bool { return true },
		Layers:      func() ([]updatelayers.ManagerInput, []updatelayers.NodeInput) { return nil, nil },
		Process:     func(time.Time) ProcessView { return ProcessView{} },
		NodesDue:    func(bool) {},
		Admission:   func() installupgrade.HubPolicy { return installupgrade.RunningHubPolicy() },
		Requester:   func(context.Context) Requester { return Requester{} },
	})
	h.u.Dir = filepath.Join(root, "update")
	h.u.Notify = func(string, string) {}
	h.u.Services = Finder{}
	h.u.Target = func() (string, error) { return filepath.Join(root, "bin", "personad"), nil }
	h.u.Self = h.u.Target
	h.u.Settings.Auto = new(false)
	return h
}

func (h *preflightTestHub) Broadcast(StatusView) {}

type preflightFixtureServer struct {
	srv       *httptest.Server
	mu        sync.Mutex
	manifest  []byte
	file      update.File
	gz        []byte
	mode      string // "" (ok) | "503" | "404" | "corrupt" | "short"
	downloads atomic.Int32
	manifests atomic.Int32
}

func gzipBytes(t *testing.T, raw []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func newPreflightFixtureServer(t *testing.T, version string, build int64, script string, declaration string) *preflightFixtureServer {
	t.Helper()
	s := &preflightFixtureServer{}
	s.setRelease(t, version, build, script, declaration)
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		manifest := s.manifest
		file := s.file
		gz := s.gz
		mode := s.mode
		s.mu.Unlock()
		switch r.URL.Path {
		case "/dl/" + update.FeedName(update.ThisEdition):
			s.manifests.Add(1)
			_, _ = w.Write(manifest)
		case "/dl/" + file.Remote():
			s.downloads.Add(1)
			switch mode {
			case "503":
				w.WriteHeader(http.StatusServiceUnavailable)
			case "404":
				w.WriteHeader(http.StatusNotFound)
			case "corrupt":
				_, _ = w.Write(bytes.Repeat([]byte{0x42}, len(gz)))
			case "short":
				if len(gz) > 1 {
					_, _ = w.Write(gz[:len(gz)/2])
				}
			default:
				_, _ = w.Write(gz)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *preflightFixtureServer) setRelease(t *testing.T, version string, build int64, script, declaration string) {
	t.Helper()
	raw := []byte(script)
	gz := gzipBytes(t, raw)
	outer := sha256.Sum256(gz)
	inner := sha256.Sum256(raw)
	plat := runtime.GOOS + "-" + runtime.GOARCH
	name := "personad-" + plat + ".gz"
	file := update.File{
		Name:         name,
		Size:         int64(len(gz)),
		SHA256:       hex.EncodeToString(outer[:]),
		BinarySHA256: hex.EncodeToString(inner[:]),
	}
	if marker := update.ThisEdition.Marker(); marker != "" {
		file.Served = update.ThisEdition.Served(name)
	}
	m := update.Manifest{
		Version:      version,
		Build:        build,
		Protocol:     proto.Protocol,
		Edition:      update.ThisEdition.Marker(),
		Released:     time.Now().UTC().Truncate(time.Second),
		HubPreflight: json.RawMessage(declaration),
		Files:        map[string]update.File{plat: file},
	}
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.manifest = data
	s.file = file
	s.gz = gz
	s.mu.Unlock()
}

func (s *preflightFixtureServer) setMode(mode string) {
	s.mu.Lock()
	s.mode = mode
	s.mu.Unlock()
}

func candidateScript(version string, build int64, preflightBody string) string {
	return fmt.Sprintf(`#!/bin/sh
if [ "$1" = hub ] && [ "$2" = preflight ]; then
  read -r req || :
  %s
  exit 0
fi
printf '%%s\nchannel release, build %d\n' %q
`, preflightBody, build, version)
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func skipOnWindows(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell candidate fixture")
	}
}

func TestPreflightCacheReusesVerifiedCandidateAcrossLiveReevaluations(t *testing.T) {
	skipOnWindows(t)
	// Script inspects live client snapshot sent on stdin and emits client_incompatible when a client is present.
	script := candidateScript("v2.0.0", 202611021700, `
case "$req" in
  *'"clients":['*)
    printf '%s\n' '{"format":1,"checks":[{"category":"client","severity":"blocking","code":"client_incompatible","affected":["active_clients"],"next_step":"update_client"}]}'
    ;;
  *)
    printf '%s\n' '{"format":1,"checks":[]}'
    ;;
esac`)
	decl := fmt.Sprintf(`{"format":1,"client":{"min_client_protocol":%d}}`, proto.MinClientProtocol+1)
	srv := newPreflightFixtureServer(t, "v2.0.0", 202611021700, script, decl)
	h := newPreflightTestHub(t, srv.srv.URL+"/dl")

	// First check downloads, verifies, caches the binary, and passes with no incompatible clients.
	if _, err := h.u.Check(t.Context()); err != nil {
		t.Fatalf("first check failed: %v", err)
	}
	if got := srv.downloads.Load(); got != 1 {
		t.Fatalf("downloads after first check = %d, want 1", got)
	}
	if v := h.u.ViewIn(i18n.En); !v.CanUpdate || v.Upgrade != nil || v.State != "available" {
		t.Fatalf("first check view = %+v", v)
	}

	// Add a newly-incompatible live client and run a second check for the same immutable candidate:
	// it must NOT re-download the archive, yet must still re-run preflight against the live snapshot.
	h.inventory.mu.Lock()
	h.inventory.names["dev-1"] = "Phone"
	h.inventory.live = []LiveClient{{
		ID: "dev-1", Role: RoleFull,
		App: assistantwire.ClientApp{
			Platform: "ios", Version: "1.0", Build: "1",
			ClientProtocol: proto.MinClientProtocol, MinHubProtocol: proto.Protocol,
		},
	}}
	h.inventory.mu.Unlock()

	if _, err := h.u.Check(t.Context()); err != nil {
		t.Fatalf("second check failed: %v", err)
	}
	if got := srv.downloads.Load(); got != 1 {
		t.Fatalf("second check re-downloaded candidate: downloads = %d, want 1", got)
	}
	v := h.u.ViewIn(i18n.En)
	if !v.CanUpdate || v.Upgrade == nil || v.Upgrade.Risk != proto.HubUpgradeRiskClientCompatWarning ||
		len(v.Upgrade.AffectedClients) != 1 || v.Upgrade.NewlyIncompatibleCount != 1 {
		t.Fatalf("second check did not re-evaluate live clients from cached binary: %+v", v)
	}
	// Verify the .gz archive was not retained in the cache directory.
	cacheRoot := filepath.Join(h.u.Dir, preflightCacheSubdir)
	entries, err := os.ReadDir(cacheRoot)
	if err != nil || len(entries) != 1 {
		t.Fatalf("preflight cache entries = %v (err=%v), want 1", entries, err)
	}
	inner, err := os.ReadDir(filepath.Join(cacheRoot, entries[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range inner {
		if strings.HasSuffix(f.Name(), ".gz") {
			t.Fatalf("cache retained compressed archive %s", f.Name())
		}
	}
}

func TestPreflightCacheRecoversFromCorruptedEntryAndInvalidDownload(t *testing.T) {
	skipOnWindows(t)
	script := candidateScript("v2.0.0", 202611021700, `printf '%s\n' '{"format":1,"checks":[]}'`)
	srv := newPreflightFixtureServer(t, "v2.0.0", 202611021700, script, `{"format":1}`)
	h := newPreflightTestHub(t, srv.srv.URL+"/dl")

	if _, err := h.u.Check(t.Context()); err != nil {
		t.Fatalf("initial check failed: %v", err)
	}
	if srv.downloads.Load() != 1 {
		t.Fatalf("downloads = %d, want 1", srv.downloads.Load())
	}

	cacheRoot := filepath.Join(h.u.Dir, preflightCacheSubdir)
	entries, err := os.ReadDir(cacheRoot)
	if err != nil || len(entries) != 1 {
		t.Fatalf("cache entries = %v, %v", entries, err)
	}
	entryDir := filepath.Join(cacheRoot, entries[0].Name())
	binPath := filepath.Join(entryDir, strings.TrimSuffix(srv.file.Name, ".gz"))

	// Corrupt cached binary bytes -> must reject, delete dirty entry, and re-download cleanly.
	if err := os.WriteFile(binPath, []byte("corrupted"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := h.u.Check(t.Context()); err != nil {
		t.Fatalf("check after binary corruption failed: %v", err)
	}
	if srv.downloads.Load() != 2 {
		t.Fatalf("expected re-download after binary corruption: downloads = %d, want 2", srv.downloads.Load())
	}

	// Corrupt meta.json -> must reject and re-download.
	if err := os.WriteFile(filepath.Join(entryDir, preflightCacheMetaFile), []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := h.u.Check(t.Context()); err != nil {
		t.Fatalf("check after meta corruption failed: %v", err)
	}
	if srv.downloads.Load() != 3 {
		t.Fatalf("expected re-download after meta corruption: downloads = %d, want 3", srv.downloads.Load())
	}

	// Replace binary with symlink -> must reject and re-download.
	decoy := filepath.Join(t.TempDir(), "decoy")
	if err := os.WriteFile(decoy, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(binPath)
	if err := os.Symlink(decoy, binPath); err != nil {
		t.Fatal(err)
	}
	if _, err := h.u.Check(t.Context()); err != nil {
		t.Fatalf("check after symlink replacement failed: %v", err)
	}
	if srv.downloads.Load() != 4 {
		t.Fatalf("expected re-download after symlink replacement: downloads = %d, want 4", srv.downloads.Load())
	}

	// Corrupt cached binary AND make publisher serve corrupted bytes -> must fail deterministically (config/blocking)
	// and must leave NO dirty cache entry behind.
	if err := os.WriteFile(binPath, []byte("bad-local"), 0o755); err != nil {
		t.Fatal(err)
	}
	srv.setMode("corrupt")
	if _, err := h.u.Check(t.Context()); err != nil {
		t.Fatalf("deterministic checksum mismatch should record preflight finding, got check err: %v", err)
	}
	v := h.u.ViewIn(i18n.En)
	if v.CanUpdate || v.Upgrade == nil || v.Upgrade.Risk != proto.HubUpgradeRiskHardBlock ||
		len(v.Upgrade.Checks) != 1 || v.Upgrade.Checks[0].Code != proto.HubUpgradeCodeCheckRequired {
		t.Fatalf("checksum mismatch should remain blocking unavailable finding: %+v", v)
	}
	after, err := os.ReadDir(cacheRoot)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != 0 {
		t.Fatalf("failed download left dirty cache entries: %v", after)
	}
}

func TestPreflightCachePrunesPreviousCandidateAndRunningBuild(t *testing.T) {
	skipOnWindows(t)
	scriptV2 := candidateScript("v2.0.0", 202611021700, `printf '%s\n' '{"format":1,"checks":[]}'`)
	srv := newPreflightFixtureServer(t, "v2.0.0", 202611021700, scriptV2, `{"format":1}`)
	h := newPreflightTestHub(t, srv.srv.URL+"/dl")

	if _, err := h.u.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	cacheRoot := filepath.Join(h.u.Dir, preflightCacheSubdir)
	firstEntries, err := os.ReadDir(cacheRoot)
	if err != nil || len(firstEntries) != 1 {
		t.Fatalf("first entries = %v, %v", firstEntries, err)
	}
	firstID := firstEntries[0].Name()

	// Publish a newer candidate -> downloads new binary and prunes old cache entry.
	scriptV3 := candidateScript("v2.1.0", 202611021800, `printf '%s\n' '{"format":1,"checks":[]}'`)
	srv.setRelease(t, "v2.1.0", 202611021800, scriptV3, `{"format":1}`)
	if _, err := h.u.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	if srv.downloads.Load() != 2 {
		t.Fatalf("downloads = %d, want 2", srv.downloads.Load())
	}
	secondEntries, err := os.ReadDir(cacheRoot)
	if err != nil || len(secondEntries) != 1 || secondEntries[0].Name() == firstID {
		t.Fatalf("old candidate was not pruned: %v (prev=%s)", secondEntries, firstID)
	}

	// Add an orphaned tmp-* directory and verify PrunePreflightCache cleans tmp-* while keeping newer valid entry,
	// then cleans the entry once runningBuild reaches its build.
	orphan := filepath.Join(cacheRoot, "tmp-orphan")
	if err := os.MkdirAll(orphan, 0o755); err != nil {
		t.Fatal(err)
	}
	PrunePreflightCache(h.u.Dir, 202611021500, nil)
	kept, err := os.ReadDir(cacheRoot)
	if err != nil || len(kept) != 1 || kept[0].Name() != secondEntries[0].Name() {
		t.Fatalf("PrunePreflightCache with older running build kept %v, want [%s]", kept, secondEntries[0].Name())
	}
	PrunePreflightCache(h.u.Dir, 202611021800, nil)
	remaining, err := os.ReadDir(cacheRoot)
	if err != nil || len(remaining) != 0 {
		t.Fatalf("PrunePreflightCache at running build left %v, want empty", remaining)
	}
}

func TestPreflightCacheFallsBackWhenDirectoryUnwritable(t *testing.T) {
	skipOnWindows(t)
	script := candidateScript("v2.0.0", 202611021700, `printf '%s\n' '{"format":1,"checks":[]}'`)
	srv := newPreflightFixtureServer(t, "v2.0.0", 202611021700, script, `{"format":1}`)
	h := newPreflightTestHub(t, srv.srv.URL+"/dl")

	// Occupy the preflight-cache path with a regular file so MkdirAll fails cleanly even when running as root.
	if err := os.MkdirAll(h.u.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.u.Dir, preflightCacheSubdir), []byte("blocked"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := h.u.Check(t.Context()); err != nil {
		t.Fatalf("check failed when cache dir was blocked: %v", err)
	}
	if v := h.u.ViewIn(i18n.En); !v.CanUpdate || v.State != "available" || v.Upgrade != nil {
		t.Fatalf("fallback check view = %+v", v)
	}
}

func TestTransientDownloadFailurePreservesPassingAndWarningPreflight(t *testing.T) {
	skipOnWindows(t)
	t.Parallel()

	for _, withClientWarning := range []bool{false, true} {
		name := "passing"
		if withClientWarning {
			name = "client_warning"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			body := `printf '%s\n' '{"format":1,"checks":[]}'`
			decl := `{"format":1}`
			if withClientWarning {
				body = `printf '%s\n' '{"format":1,"checks":[{"category":"client","severity":"blocking","code":"client_incompatible","affected":["active_clients"],"next_step":"update_client"}]}'`
				decl = fmt.Sprintf(`{"format":1,"client":{"min_client_protocol":%d}}`, proto.MinClientProtocol+1)
			}
			script := candidateScript("v2.0.0", 202611021700, body)
			srv := newPreflightFixtureServer(t, "v2.0.0", 202611021700, script, decl)
			h := newPreflightTestHub(t, srv.srv.URL+"/dl")
			if withClientWarning {
				h.inventory.names["dev-1"] = "Phone"
				h.inventory.live = []LiveClient{{
					ID: "dev-1", Role: RoleFull,
					App: assistantwire.ClientApp{
						Platform: "ios", Version: "1.0", Build: "1",
						ClientProtocol: proto.MinClientProtocol, MinHubProtocol: proto.Protocol,
					},
				}}
			}

			// First check completes preflight.
			if _, err := h.u.Check(t.Context()); err != nil {
				t.Fatalf("initial check failed: %v", err)
			}
			before := h.u.ViewIn(i18n.En)

			// Wipe disk cache and inject a transient HTTP 503 failure on .gz download.
			if err := os.RemoveAll(filepath.Join(h.u.Dir, preflightCacheSubdir)); err != nil {
				t.Fatal(err)
			}
			srv.setMode("503")

			// Second periodic check for the same candidate suffers a transient download error:
			// it must preserve the already-verified preflight result instead of overwriting it with config/blocking.
			r, err := h.u.Check(t.Context())
			if err != nil {
				t.Fatalf("same-candidate check should preserve prior preflight on transient download failure, got err: %v", err)
			}
			after := h.u.ViewIn(i18n.En)
			if !after.CanUpdate || after.State != "available" || after.Error != "" {
				t.Fatalf("preserved view corrupted: %+v", after)
			}
			if withClientWarning {
				if after.Upgrade == nil || after.Upgrade.Risk != proto.HubUpgradeRiskClientCompatWarning ||
					len(after.Upgrade.AffectedClients) != 1 || after.ConfirmClientCompat == "" {
					t.Fatalf("client warning preflight was lost: %+v", after)
				}
				h.u.Mu.Lock()
				risk := h.u.candidateRiskLocked(r)
				h.u.Mu.Unlock()
				if risk != proto.HubUpgradeRiskClientCompatWarning {
					t.Fatalf("candidateRiskLocked(new r) = %q, want %q", risk, proto.HubUpgradeRiskClientCompatWarning)
				}
			} else if after.Upgrade != nil || before.Upgrade != nil {
				t.Fatalf("passing preflight unexpectedly acquired upgrade status: before=%+v after=%+v", before.Upgrade, after.Upgrade)
			}
		})
	}
}

func TestTransientDownloadFailureWithoutPriorPreflightIsNotConfigBlock(t *testing.T) {
	skipOnWindows(t)
	t.Parallel()
	script := candidateScript("v2.0.0", 202611021700, `printf '%s\n' '{"format":1,"checks":[]}'`)
	srv := newPreflightFixtureServer(t, "v2.0.0", 202611021700, script, `{"format":1}`)
	h := newPreflightTestHub(t, srv.srv.URL+"/dl")

	srv.setMode("short")
	_, err := h.u.Check(t.Context())
	if err == nil {
		t.Fatal("expected check error on first-time transient download failure")
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		localized := i18n.Localize(err, lang)
		if localized != updateText(lang, "upgrade_check_download_failed") {
			t.Fatalf("%s: localized check err = %q, want %q", lang, localized, updateText(lang, "upgrade_check_download_failed"))
		}
	}
	v := h.u.ViewIn(i18n.En)
	if !v.CanUpdate {
		t.Fatalf("transient download failure disabled CanUpdate: %+v", v)
	}
	if v.Upgrade != nil && (v.Upgrade.Risk == proto.HubUpgradeRiskHardBlock || len(v.Upgrade.Checks) != 0) {
		t.Fatalf("transient download failure emitted blocking upgrade finding: %+v", v.Upgrade)
	}
	if v.Error == "" || strings.Contains(v.Error, srv.srv.URL) ||
		!strings.Contains(v.Error, updateText(i18n.En, "upgrade_check_download_failed")) {
		t.Fatalf("unexpected check error text: %q", v.Error)
	}
	if h.u.WantsAuto() {
		t.Fatal("WantsAuto must stay false when preflight download failed")
	}

	// Recover network and re-check: candidate now downloads, caches, and passes cleanly.
	srv.setMode("")
	if _, err := h.u.Check(t.Context()); err != nil {
		t.Fatalf("recovery check failed: %v", err)
	}
	if v := h.u.ViewIn(i18n.En); !v.CanUpdate || v.State != "available" || v.Error != "" || v.Upgrade != nil {
		t.Fatalf("recovered check view = %+v", v)
	}
}

func TestStageCandidateErrorClassification(t *testing.T) {
	skipOnWindows(t)
	script := candidateScript("v2.0.0", 202611021700, `printf '%s\n' '{"format":1,"checks":[]}'`)
	srv := newPreflightFixtureServer(t, "v2.0.0", 202611021700, script, `{"format":1}`)

	published := func(t *testing.T) *update.Published {
		t.Helper()
		r, err := update.CheckFeed(t.Context(), srv.srv.Client(), srv.srv.URL+"/dl", update.ThisEdition)
		if err != nil {
			t.Fatal(err)
		}
		r.Source = srv.srv.URL + "/dl"
		return r
	}

	t.Run("http 404 is deterministic not transient", func(t *testing.T) {
		srv.setMode("404")
		r := published(t)
		_, err := StageCandidate(t.Context(), srv.srv.Client(), r, false, t.TempDir(), 5*time.Second, nil, nil, nil)
		if err == nil || IsTransientDownloadError(err) {
			t.Fatalf("404 error = %v (transient=%v), want non-transient", err, IsTransientDownloadError(err))
		}
	})

	t.Run("checksum mismatch is deterministic not transient", func(t *testing.T) {
		srv.setMode("corrupt")
		r := published(t)
		_, err := StageCandidate(t.Context(), srv.srv.Client(), r, false, t.TempDir(), 5*time.Second, nil, nil, nil)
		if err == nil || IsTransientDownloadError(err) {
			t.Fatalf("corrupt error = %v (transient=%v), want non-transient", err, IsTransientDownloadError(err))
		}
	})

	t.Run("network error is transient", func(t *testing.T) {
		srv.setMode("")
		r := published(t)
		client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, io.ErrUnexpectedEOF
		})}
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		_, err := StageCandidate(ctx, client, r, false, t.TempDir(), 50*time.Millisecond, nil, nil, nil)
		if err == nil || !IsTransientDownloadError(err) {
			t.Fatalf("network error = %v (transient=%v), want transient", err, IsTransientDownloadError(err))
		}
	})

	t.Run("install source config error is not transient", func(t *testing.T) {
		srv.setMode("")
		r := published(t)
		r.Source = ""
		_, err := StageCandidate(t.Context(), srv.srv.Client(), r, false, t.TempDir(), 5*time.Second,
			func() (string, error) { return "", errors.New("bad hub.json update.url") }, nil, nil)
		if err == nil || IsTransientDownloadError(err) {
			t.Fatalf("source config error = %v (transient=%v), want non-transient", err, IsTransientDownloadError(err))
		}
	})

	t.Run("http 503 with fast ctx cancellation is transient", func(t *testing.T) {
		srv.setMode("503")
		r := published(t)
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		_, err := StageCandidate(ctx, srv.srv.Client(), r, false, t.TempDir(), 100*time.Millisecond, nil, nil, nil)
		if err == nil || !IsTransientDownloadError(err) {
			t.Fatalf("503 error = %v (transient=%v), want transient", err, IsTransientDownloadError(err))
		}
	})
}

func TestPreflightCacheConcurrentAccess(t *testing.T) {
	skipOnWindows(t)
	scriptA := candidateScript("v2.0.0", 202611021700, `printf '%s\n' '{"format":1,"checks":[]}'`)
	srvA := newPreflightFixtureServer(t, "v2.0.0", 202611021700, scriptA, `{"format":1}`)
	scriptB := candidateScript("v2.1.0", 202611021800, `printf '%s\n' '{"format":1,"checks":[]}'`)
	srvB := newPreflightFixtureServer(t, "v2.1.0", 202611021800, scriptB, `{"format":1}`)

	rA, err := update.CheckFeed(t.Context(), srvA.srv.Client(), srvA.srv.URL+"/dl", update.ThisEdition)
	if err != nil {
		t.Fatal(err)
	}
	rA.Source = srvA.srv.URL + "/dl"

	rB, err := update.CheckFeed(t.Context(), srvB.srv.Client(), srvB.srv.URL+"/dl", update.ThisEdition)
	if err != nil {
		t.Fatal(err)
	}
	rB.Source = srvB.srv.URL + "/dl"

	cache := newPreflightCache(filepath.Join(t.TempDir(), preflightCacheSubdir))
	deps := PreflightDeps{
		Client: srvA.srv.Client(),
		Self:   func() (string, error) { return "/bin/personad", nil },
		cache:  cache,
	}

	// Phase 1: 8 concurrent callers for the same candidate must share a single download.
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res := CandidatePreflight(t.Context(), rA, "", deps)
			if !res.Complete() || res.TransientErr() != nil || len(res.Checks()) != 0 {
				errs <- fmt.Errorf("unexpected result for A: %+v", res)
			}
		}()
	}
	wg.Wait()
	if got := srvA.downloads.Load(); got != 1 {
		t.Fatalf("concurrent identical candidate downloads = %d, want 1", got)
	}

	// Phase 2: concurrent mixed A/B candidate evaluations must all succeed under -race without deleting in-use binaries.
	for i := range 8 {
		wg.Add(1)
		candidate := rA
		if i%2 == 1 {
			candidate = rB
		}
		go func(r *update.Published) {
			defer wg.Done()
			res := CandidatePreflight(t.Context(), r, "", deps)
			if !res.Complete() || res.TransientErr() != nil || len(res.Checks()) != 0 {
				errs <- fmt.Errorf("unexpected mixed result for %s: %+v", r.Manifest.Version, res)
			}
		}(candidate)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

func TestSetPreflightLockedTransientDownloadGuard(t *testing.T) {
	u := &updateState{}
	v2a := &update.Published{Manifest: &update.Manifest{Version: "v2.0.0", Build: 202611021700}}
	v2b := &update.Published{Manifest: &update.Manifest{Version: "v2.0.0", Build: 202611021700}}
	v3 := &update.Published{Manifest: &update.Manifest{Version: "v2.1.0", Build: 202611021800}}
	transient := PreflightResult{problem: "upgrade_check_download_failed", transientErr: io.ErrUnexpectedEOF}

	// Without prior completed preflight, a transient failure fails closed without writing a config/blocking finding.
	if risk := u.SetPreflightLocked(v2a, transient); risk != proto.HubUpgradeRiskHardBlock {
		t.Fatalf("risk without prior preflight = %q, want %q", risk, proto.HubUpgradeRiskHardBlock)
	}
	if u.UpgradeStatus != nil {
		t.Fatalf("transient failure wrote UpgradeStatus: %+v", u.UpgradeStatus)
	}

	// Record a completed 0-finding pass for v2a, then deliver a transient failure for equivalent v2b: keeps pass.
	if risk := u.SetPreflightLocked(v2a, PreflightResult{complete: true}); risk != "" {
		t.Fatalf("clean pass risk = %q", risk)
	}
	if risk := u.SetPreflightLocked(v2b, transient); risk != "" || u.preflightFor != v2b || u.UpgradeStatus != nil {
		t.Fatalf("same-candidate transient after pass: risk=%q preflightFor=%v status=%+v", risk, u.preflightFor == v2b, u.UpgradeStatus)
	}

	// A different candidate v3 must NOT inherit v2's passing preflight.
	if risk := u.SetPreflightLocked(v3, transient); risk != proto.HubUpgradeRiskHardBlock {
		t.Fatalf("different-candidate transient risk = %q, want %q", risk, proto.HubUpgradeRiskHardBlock)
	}
}

func TestPreflightCacheConcurrentFailureSingleFlightNoOverlap(t *testing.T) {
	platform := runtime.GOOS + "-" + runtime.GOARCH
	body := []byte("#!/bin/sh\nexit 0\n")
	binDigest := sha256.Sum256(body)
	manifest := &update.Manifest{
		Version: "v2.9.0",
		Build:   202611029900,
		Files: map[string]update.File{
			platform: {Name: "personad.gz", SHA256: hex.EncodeToString(binDigest[:]), BinarySHA256: hex.EncodeToString(binDigest[:])},
		},
	}
	r := &update.Published{Manifest: manifest}

	// Subtest 1: non-cancel failure shared across 3 concurrent callers runs stage exactly once (no overlap or stampede).
	cache := newPreflightCache(filepath.Join(t.TempDir(), preflightCacheSubdir))
	entered := make(chan struct{})
	releaseStage := make(chan struct{})
	var active, maxActive, calls atomic.Int32
	fatalErr := transientDownloadError{err: errors.New("upstream 503")}
	stageFail := func(string) (string, error) {
		cur := active.Add(1)
		for {
			prev := maxActive.Load()
			if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer active.Add(-1)
		if calls.Add(1) == 1 {
			close(entered)
		}
		<-releaseStage
		return "", fatalErr
	}
	var wg sync.WaitGroup
	errCh := make(chan error, 3)
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, rel, err := cache.acquire(t.Context(), r, false, stageFail, nil)
			rel()
			errCh <- err
		}()
	}
	<-entered
	// Wait until the other two callers are queued on inflight.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		runtime.Gosched()
		if calls.Load() == 1 {
			break
		}
	}
	close(releaseStage)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		if !errors.Is(err, fatalErr) {
			t.Fatalf("got err %v, want %v", err, fatalErr)
		}
	}
	if got := maxActive.Load(); got != 1 {
		t.Fatalf("max concurrent stage executions = %d, want 1", got)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("stage calls on shared failure = %d, want 1", got)
	}

	// Subtest 2: when leader cancels its own ctx, surviving waiters elect one new leader without overlapping.
	cache2 := newPreflightCache(filepath.Join(t.TempDir(), preflightCacheSubdir))
	leaderCtx, cancelLeader := context.WithCancel(t.Context())
	leaderEntered := make(chan struct{})
	var active2, maxActive2, calls2 atomic.Int32
	stageCancelThenOK := func(dir string) (string, error) {
		cur := active2.Add(1)
		for {
			prev := maxActive2.Load()
			if cur <= prev || maxActive2.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer active2.Add(-1)
		n := calls2.Add(1)
		if n == 1 {
			close(leaderEntered)
			<-leaderCtx.Done()
			return "", transientDownloadError{err: leaderCtx.Err()}
		}
		binPath := filepath.Join(dir, "personad")
		if err := os.WriteFile(binPath, body, 0o755); err != nil {
			return "", err
		}
		return binPath, nil
	}
	var wg2 sync.WaitGroup
	leaderErr := make(chan error, 1)
	wg2.Add(1)
	go func() {
		defer wg2.Done()
		_, rel, err := cache2.acquire(leaderCtx, r, false, stageCancelThenOK, nil)
		rel()
		leaderErr <- err
	}()
	<-leaderEntered
	waiterErr := make(chan error, 2)
	for range 2 {
		wg2.Add(1)
		go func() {
			defer wg2.Done()
			bin, rel, err := cache2.acquire(t.Context(), r, false, stageCancelThenOK, nil)
			if err == nil {
				if _, statErr := os.Stat(bin); statErr != nil {
					err = statErr
				}
				rel()
			}
			waiterErr <- err
		}()
	}
	for range 200 {
		runtime.Gosched()
	}
	cancelLeader()
	wg2.Wait()
	close(waiterErr)
	if err := <-leaderErr; !errors.Is(err, context.Canceled) {
		t.Fatalf("leader err = %v, want context.Canceled", err)
	}
	for err := range waiterErr {
		if err != nil {
			t.Fatalf("surviving waiter failed after leader cancel: %v", err)
		}
	}
	if got := maxActive2.Load(); got != 1 {
		t.Fatalf("max concurrent stage executions after leader cancel = %d, want 1", got)
	}
	if got := calls2.Load(); got != 2 {
		t.Fatalf("stage calls after leader cancel = %d, want 2", got)
	}
}

func TestPreflightCacheFallbackTempDirProtectedUntilRelease(t *testing.T) {
	platform := runtime.GOOS + "-" + runtime.GOARCH
	bodyA := []byte("#!/bin/sh\necho A\n")
	bodyB := []byte("#!/bin/sh\necho B\n")
	digestA := sha256.Sum256(bodyA)
	digestB := sha256.Sum256(bodyB)
	rA := &update.Published{Manifest: &update.Manifest{
		Version: "v2.9.1", Build: 202611029901,
		Files: map[string]update.File{platform: {Name: "personad.gz", SHA256: hex.EncodeToString(digestA[:]), BinarySHA256: hex.EncodeToString(digestA[:])}},
	}}
	rB := &update.Published{Manifest: &update.Manifest{
		Version: "v2.9.2", Build: 202611029902,
		Files: map[string]update.File{platform: {Name: "personad.gz", SHA256: hex.EncodeToString(digestB[:]), BinarySHA256: hex.EncodeToString(digestB[:])}},
	}}

	cache := newPreflightCache(filepath.Join(t.TempDir(), preflightCacheSubdir))
	keyA, _, ok := preflightKeyFor(rA, false)
	if !ok {
		t.Fatal("rA should be cacheable")
	}
	// Simulate an active reader holding keyA so stageAndCommit falls back to keeping its tmpDir until release.
	cache.mu.Lock()
	cache.inUse[keyA.id()] = 1
	cache.mu.Unlock()

	binA, relA, err := cache.acquire(t.Context(), rA, false, func(dir string) (string, error) {
		p := filepath.Join(dir, "personad")
		return p, os.WriteFile(p, bodyA, 0o755)
	}, nil)
	if err != nil {
		t.Fatalf("acquire A fallback: %v", err)
	}

	// Committing B triggers pruneOthersLocked; A's fallback tmpDir must survive until relA runs.
	binB, relB, err := cache.acquire(t.Context(), rB, false, func(dir string) (string, error) {
		p := filepath.Join(dir, "personad")
		return p, os.WriteFile(p, bodyB, 0o755)
	}, nil)
	if err != nil {
		t.Fatalf("acquire B: %v", err)
	}
	if _, err := os.Stat(binB); err != nil {
		t.Fatalf("binB missing: %v", err)
	}
	if _, err := os.Stat(binA); err != nil {
		t.Fatalf("fallback binA pruned while still unreleased: %v", err)
	}

	relB()
	relA()
	cache.release(keyA.id())
	if _, err := os.Stat(filepath.Dir(binA)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("fallback tmpDir still exists after release: %v", err)
	}
}
