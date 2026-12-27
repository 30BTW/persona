package extmgr

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/autohandoff"
	"github.com/nwverse/persona/server/internal/i18n"
)

// retainedSlotStore is a store where an uninstalled installation of the fixture left its settings.
type retainedSlotStore struct{ *standardStore }

func (retainedSlotStore) RetainedSlotExists(_ context.Context, key string) (bool, error) {
	return key == standardID, nil
}

// unsavedBuiltinHub is autoHandoffHub with the fixture never saved, on or off by default. With retained an uninstalled
// installation left its settings, so only the owner moves it.
func unsavedBuiltinHub(t *testing.T, on bool, retained ...bool) (*Manager, string, *extensionStore) {
	t.Helper()
	h, phone, _, store := autoHandoffHub(t, true, false)
	if len(retained) > 0 && retained[0] {
		h.store = retainedSlotStore{h.store.(*standardStore)}
	}
	desc := standardFixture()
	desc.AutoHandoff, desc.EnabledByDefault = true, on
	restartWithBuiltin(t, h, standardID, desc)
	return h, phone, store
}

// restartWithBuiltin starts the extensions again with built-in id (desc) over the saved rows, as another build of
// Persona does, and forgets what the upgrades held in memory. Without a manifest the build has no such built-in.
func restartWithBuiltin(t *testing.T, h *Manager, id string, desc builtinext.StandardExtension) *extension.Registry {
	t.Helper()
	if hp := h.extensions.get(id); hp != nil && hp.proc != nil {
		hp.proc.Stop()
	}
	reg := extension.NewRegistry(h.extensions.root, h.store.(extension.Store), nil, h.build.Number)
	reg.PlanGuard, reg.OnChange = h.guardExtensionPlan, h.extensions.changed
	if desc.Manifest != nil {
		if err := h.addStandardBuiltin(reg, desc); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	h.extensions.mu.Lock()
	h.extensions.reg = reg
	h.extensions.mu.Unlock()
	h.extensions.upgrades = extensionUpgrades{}
	return reg
}

// reviewShown is the upgrades list as an app reads it in Chinese, with query.
func reviewShown(t *testing.T, h *Manager, phone, query string) upgradesView {
	t.Helper()
	req := httptest.NewRequest("GET", "/api/v1/extensions/-/upgrades"+query, nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("Authorization", "Bearer "+phone)
	req.Header.Set("Accept-Language", "zh-Hans")
	w := httptest.NewRecorder()
	h.routes().ServeHTTP(w, req)
	var v upgradesView
	if err := json.Unmarshal(w.Body.Bytes(), &v); w.Code != 200 || err != nil {
		t.Fatalf("upgrades: %d %v %s", w.Code, err, w.Body)
	}
	return v
}

func requireNoRow(t *testing.T, store *extensionStore) {
	t.Helper()
	store.mu.Lock()
	defer store.mu.Unlock()
	if row, saved := store.rows[standardID]; saved {
		t.Fatalf("reading the list saved a row: %+v", row)
	}
}

// moreNetworkDir is a marketplace package of the fixture that also asks for a host.
func moreNetworkDir(t *testing.T) string {
	t.Helper()
	dir := fixtureMarketDir(t, "9.9.9")
	editManifest(t, dir, func(m map[string]any) {
		m["permissions"].(map[string]any)["network"] = []string{"more.example.com"}
	})
	return dir
}

// confirmReview does what the owner's confirmation does: the marketplace's preview, then its upgrade with digest.
func confirmReview(t *testing.T, h *Manager, phone string, line handoffReviewLine, digest string) (int, map[string]any) {
	t.Helper()
	mux := h.routes()
	code, preview := call(t, mux, "POST", "/api/v1/extensions/-/catalog/preview", phone, fmt.Sprintf(`{"market":%q,"extension":%q}`, line.Market, line.ID))
	if code != 200 || preview["upgrade"] != true || preview["permissions_digest"] != line.Digest {
		t.Fatalf("the preview is not what the list showed: %d %v, want digest %s", code, preview, line.Digest)
	}
	code, out := call(t, mux, "POST", "/api/v1/extensions/"+line.ID+"/-/upgrade", phone,
		fmt.Sprintf(`{"preview_id":%q,"permissions_digest":%q}`, preview["preview_id"], digest))
	if op, _ := out["operation_id"].(string); code == 200 && op != "" {
		waitOp(t, h, op, opSucceeded, opFailed)
	}
	return code, out
}

// A feature that is on, has no row and left settings when it was uninstalled waits in the list with what its package
// may do. Reading the list, and the hub's own look for upgrades, install and save nothing; the owner's confirmation does.
func TestHandoffReviewNotSaved(t *testing.T) {
	h, phone, store := unsavedBuiltinHub(t, true, true)
	publishFixtureMarket(t, h, phone, fixtureMarketDir(t, "9.9.9"))
	h.extensionUpgrades().upgrade(t.Context())
	v := reviewShown(t, h, phone, "")
	if len(v.HandoffReview) != 1 || v.Pauses != nil {
		t.Fatalf("review = %+v, pauses = %+v", v.HandoffReview, v.Pauses)
	}
	line, before := v.HandoffReview[0], h.extensions.reg.SnapshotExact(standardID).Record
	if line.ID != standardID || line.Reason != autohandoff.NotSaved || !line.Ready || line.Detail != "" || line.Version != "9.9.9" ||
		line.Market == "" || line.Digest == "" || len(line.Permissions) == 0 || len(line.AddedPermissions) != 0 {
		t.Fatalf("line = %+v", line)
	}
	requireNoRow(t, store)

	if code, out := confirmReview(t, h, phone, line, "another-digest"); code == 200 {
		t.Fatalf("installed what the owner did not see: %v", out)
	}
	requireNoRow(t, store)
	if code, out := confirmReview(t, h, phone, line, line.Digest); code != 200 {
		t.Fatalf("confirm: %d %v", code, out)
	}
	got := h.extensions.reg.SnapshotExact(standardID).Record
	if got.Source != extension.SourceInstalled {
		t.Fatalf("source = %q, want the market package", got.Source)
	}
	// The package continues the installation that was running: what the built-in owned stays with it.
	if !got.VerifiedLegacyDataOwner() || !got.InstalledAt.Equal(before.InstalledAt) {
		t.Fatalf("it started as a new installation: %+v", got)
	}
	if v := reviewShown(t, h, phone, ""); len(v.HandoffReview) != 0 {
		t.Fatalf("still in the list once confirmed: %+v", v.HandoffReview)
	}
}

// A package that asks for more is in the same list, with what is new, and waits for the owner.
func TestHandoffReviewNeedsPermission(t *testing.T) {
	h, phone, reg, _ := autoHandoffHub(t, true)
	publishFixtureMarket(t, h, phone, moreNetworkDir(t))
	h.extensionUpgrades().upgrade(t.Context())
	v := reviewShown(t, h, phone, "")
	if len(v.HandoffReview) != 1 {
		t.Fatalf("review = %+v", v.HandoffReview)
	}
	line := v.HandoffReview[0]
	if line.Reason != upgradeNeedsConsent || !line.Ready || !slices.ContainsFunc(line.AddedPermissions, func(p extension.PermissionLine) bool {
		return strings.Contains(p.Detail, "more.example.com")
	}) {
		t.Fatalf("line = %+v", line)
	}
	if p := reg.SnapshotExact(standardID); p.Record.Source != extension.SourceBuiltin || p.Record.Granted.Covers(extension.Permissions{Network: []string{"more.example.com"}}) {
		t.Fatalf("granted unasked: %+v", p.Record)
	}
	if code, out := confirmReview(t, h, phone, line, line.Digest); code != 200 {
		t.Fatalf("confirm: %d %v", code, out)
	}
	if got := reg.SnapshotExact(standardID).Record; got.Source != extension.SourceInstalled || got.GrantedDigest != line.Digest {
		t.Fatalf("record = %+v", got)
	}
}

// A built-in whose own newer build asks for more waits for the owner, whatever its package asks for: the owner is told
// once per version, across restarts and never while it is off, and the push names the page that confirms it. Nothing is
// granted or installed before that, and the approval, given either way, lets it move.
func TestPendingBuiltinTellsTheOwnerOnce(t *testing.T) {
	for _, offer := range []string{"asks for as much", "asks for less", "is refused until the approval"} {
		t.Run("the package "+offer, func(t *testing.T) {
			ready, named := offer != "is refused until the approval", offer != "asks for less"
			ctx := t.Context()
			h, phone, reg, _ := autoHandoffHub(t, true)
			granted := reg.SnapshotExact(standardID).Record.GrantedDigest
			desc := standardFixture()
			desc.AutoHandoff = true
			desc.Manifest = bytes.Replace(desc.Manifest, []byte(`"permissions": {`), []byte(`"permissions": {"network": ["more.example.com"], `), 1)
			reg = restartWithBuiltin(t, h, standardID, desc)
			dir := fixtureMarketDir(t, "9.9.9")
			if offer == "asks for as much" {
				dir = moreNetworkDir(t)
			} else if !ready {
				editManifest(t, dir, func(m map[string]any) { // a package without the built-in's second page
					ui := m["contributes"].(map[string]any)
					ui["ui"] = ui["ui"].([]any)[:1]
					delete(m, "off_by_default")
				})
			}
			publishFixtureMarket(t, h, phone, dir)
			told := func() (n int) {
				t.Helper()
				th := hubOf(h)
				th.mu.Lock()
				defer th.mu.Unlock()
				for _, p := range th.pushes {
					payload, _ := p["payloads"].(map[string]any)["zh-Hans"].(map[string]any)
					up, _ := payload["extension_upgrade"].(map[string]any)
					if up["extension"] != standardID || up["kind"] != upgradeNeedsConsent {
						continue
					}
					n++
					if up["version"] != "9.9.9" || payload["link"] != "/settings/integrations" || strings.Contains(fmt.Sprint(payload["aps"]), "more.example.com") != named {
						t.Errorf("push = %v", payload)
					}
				}
				return n
			}
			look := func(want int) {
				t.Helper()
				h.extensionUpgrades().check(ctx)
				h.extensionUpgrades().check(ctx)
				p := reg.SnapshotExact(standardID)
				if p.PendingBuiltin == nil || p.Record.Source != extension.SourceBuiltin || p.Record.GrantedDigest != granted {
					t.Fatalf("changed unasked: %+v", p.Record)
				}
				if n := told(); n != want {
					t.Fatalf("told %d times, want %d", n, want)
				}
			}
			for want, on := range []bool{false, true} { // never while it is off
				if err := reg.SetEnabled(ctx, standardID, on, "test"); err != nil {
					t.Fatal(err)
				}
				look(want)
			}
			reg = restartWithBuiltin(t, h, standardID, desc)
			look(1)

			v := reviewShown(t, h, phone, "")
			if len(v.HandoffReview) != 1 || v.HandoffReview[0].Ready != ready || v.HandoffReview[0].Reason != upgradeNeedsConsent ||
				v.MarketHandoffs[standardID] != upgradeNeedsConsent || strings.Contains(v.HandoffReview[0].Detail, "--approve-builtin") == ready || (len(v.Upgrades) == 1) != ready {
				t.Fatalf("nowhere to confirm: %+v", v)
			}
			if offer == "asks for as much" {
				if code, out := confirmReview(t, h, phone, v.HandoffReview[0], v.HandoffReview[0].Digest); code != 200 {
					t.Fatalf("confirm: %d %v", code, out)
				}
			} else if err := reg.ApproveBuiltinUpgrade(ctx, standardID, extension.Digest(reg.SnapshotExact(standardID).PendingBuiltin), "test"); err != nil {
				t.Fatal(err)
			}
			h.extensionUpgrades().check(ctx)
			if got := reg.SnapshotExact(standardID).Record; offer == "asks for as much" && got.Source != extension.SourceInstalled || told() != 1 {
				t.Fatalf("after the approval: told %d times, %+v", told(), got)
			}
		})
	}
}

// A package that brings other extensions, or needs one no marketplace has, cannot be confirmed in the list, which
// installs one package at a time: the line is ready exactly when the preview the owner would confirm brings nothing else.
func TestHandoffReviewBringsOthers(t *testing.T) {
	const dependency = "review-dependency"
	needing := func(t *testing.T) string {
		dir := fixtureMarketDir(t, "9.9.9")
		editManifest(t, dir, func(m map[string]any) {
			m["depends"] = []any{map[string]any{"id": dependency, "version": ">=1.0.0"}}
		})
		return dir
	}
	// check compares the line with the preview of the same package, as the confirmation reads it.
	check := func(t *testing.T, h *Manager, phone, mid string, ready bool) {
		t.Helper()
		review := reviewShown(t, h, phone, "").HandoffReview
		if len(review) != 1 {
			t.Fatalf("review = %+v", review)
		}
		code, preview := call(t, h.routes(), "POST", "/api/v1/extensions/-/catalog/preview", phone, fmt.Sprintf(`{"market":%q,"extension":%q}`, mid, standardID))
		bundle, _ := preview["bundle"].([]any)
		unresolved, _ := preview["unresolved"].([]any)
		if code != 200 || (len(bundle)+len(unresolved) == 0) != ready {
			t.Fatalf("preview %d: bundle %v, unresolved %v", code, bundle, unresolved)
		}
		want := i18n.T(i18n.ZhHans, "hub-extension_autoupgrade.review_brings_others")
		if ready {
			want = ""
		}
		if line := review[0]; line.Ready != ready || line.Detail != want || (line.Digest != "") != ready {
			t.Fatalf("line = %+v, want ready %t", line, ready)
		}
	}
	t.Run("no marketplace has it", func(t *testing.T) {
		h, phone, store := unsavedBuiltinHub(t, true)
		check(t, h, phone, stageOfficialVoice(t, h, phone, needing(t)), false)
		requireNoRow(t, store)
	})
	t.Run("it would be installed too, then is there", func(t *testing.T) {
		h, phone, store := unsavedBuiltinHub(t, true)
		mid := stageOfficialVoice(t, h, phone, needing(t), declarativePackage(t, fmt.Sprintf(`{"manifest_version":1,"id":%q,"name":"Dependency","version":"1.0.0",
			"contributes":{"providers":[{"id":"review-provider","name":"Example","base_url":"https://provider.example.com"}]}}`, dependency)))
		check(t, h, phone, mid, false)
		requireNoRow(t, store)
		mux := h.routes()
		code, preview := call(t, mux, "POST", "/api/v1/extensions/-/catalog/preview", phone, fmt.Sprintf(`{"market":%q,"extension":%q}`, mid, dependency))
		if code != 200 {
			t.Fatalf("dependency preview: %d %v", code, preview)
		}
		code, out := call(t, mux, "POST", "/api/v1/extensions/-/install", phone, fmt.Sprintf(`{"preview_id":%q,"permissions_digest":%q}`, preview["preview_id"], preview["permissions_digest"]))
		if code != 200 {
			t.Fatalf("dependency install: %d %v", code, out)
		}
		if op, _ := out["operation_id"].(string); op != "" {
			waitOp(t, h, op, opSucceeded, opFailed)
		}
		// Nothing else comes with it now, so it needs no confirmation.
		if page, list := handoffShown(t, h, phone, standardID); page != upgradeAvailable || list != upgradeAvailable {
			t.Fatalf("handoff = %q, %q", page, list)
		}
	})
}

// Without a marketplace the list says to try again later; the feature is left as it is.
func TestHandoffReviewMarketUnavailable(t *testing.T) {
	h, phone, store := unsavedBuiltinHub(t, true, true)
	v := reviewShown(t, h, phone, "")
	if len(v.HandoffReview) != 1 || v.HandoffReview[0].Ready ||
		v.HandoffReview[0].Detail != i18n.T(i18n.ZhHans, "hub-extension_autoupgrade.review_market_unavailable") {
		t.Fatalf("review = %+v", v.HandoffReview)
	}
	if p := h.extensions.reg.SnapshotExact(standardID); !p.Record.Enabled || p.Record.Source != extension.SourceBuiltin {
		t.Fatalf("the running feature changed: %+v", p.Record)
	}
	requireNoRow(t, store)
}

// The built-ins in use that a newer Persona leaves out are named; one it carries, or one switched off, is not. An
// app that does not say what the newer one carries gets no such list.
func TestPausedBuiltins(t *testing.T) {
	h, phone, reg, _ := autoHandoffHub(t, true)
	if p := reg.SnapshotExact(standardID); p == nil || !p.Record.Enabled || p.Record.Source != extension.SourceBuiltin || !reg.AutoBuiltinHandoffOptedIn(standardID) {
		t.Fatalf("not a built-in in use that moves to the marketplace: %+v", p)
	}
	paused := func(query string) []pausedBuiltin {
		t.Helper()
		return reviewShown(t, h, phone, query).Pauses
	}
	for _, query := range []string{"?carried=", "?carried=briefing,github"} {
		if got := paused(query); len(got) != 1 || got[0].ID != standardID || got[0].Name == "" {
			t.Fatalf("%s: pauses = %+v, want the feature the newer Persona drops", query, got)
		}
	}
	if got := paused("?carried=briefing," + standardID); len(got) != 0 {
		t.Fatalf("a feature the newer Persona carries is named: %+v", got)
	}
	if got := paused(""); got != nil {
		t.Fatalf("named without knowing what the newer Persona carries: %+v", got)
	}
	if err := reg.SetEnabled(t.Context(), standardID, false, "test"); err != nil {
		t.Fatal(err)
	}
	if got := paused("?carried="); len(got) != 0 {
		t.Fatalf("a switched-off feature is named: %+v", got)
	}
}
