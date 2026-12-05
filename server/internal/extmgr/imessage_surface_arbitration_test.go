package extmgr

// Round-1 GPT-verifier fixes for slice T16271-6 (PR #23026):
//
//   - Surface ownership arbitration: imessageSurfaceLocked must select moduleIMessageSurface only for the built-in
//     row and providerReader only when an enabled, approved row owns the connector actively registered under id
//     imessage. The three fail-closed states are covered here: a rejected package registration leaves the stale
//     module Remote as the live connector (module build); a missing package connector leaves no live connector with
//     the bridge pointer set (every build tag); a disabled/absent connector contribution registers no package
//     connector while the approved row still fills the bridge (every build tag). In every state the routes answer
//     404 not_configured instead of serving direct provider reads or a stale built-in Remote.
//   - Provider lifecycle: the providerReader status loop is parented to the Manager.Run context and Run's shutdown
//     cancels and clears h.imessageProvider, so the loop does not outlive the manager and keep polling the Mac.

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/imessagewire"
)

// stopIMessageProviderOnCleanup stops a bridge a test filled through applyIMessage so its status loop does not leak
// past the test (the production Run shutdown is covered separately by TestIMessageProviderStopsOnManagerShutdown).
func stopIMessageProviderOnCleanup(t *testing.T, h *Manager) {
	t.Helper()
	t.Cleanup(func() {
		if err := h.imessageSettingsMu.lock(context.Background()); err == nil {
			h.replaceIMessageProviderLocked(nil)
			h.imessageSettingsMu.unlock()
		}
	})
}

// imessageRoutesWantNotConfigured drives the status and chats routes and asserts the 404 not_configured answer every
// no-surface state must produce.
func imessageRoutesWantNotConfigured(t *testing.T, h *Manager) {
	t.Helper()
	mux := h.routes()
	for _, path := range []string{
		"/api/v1/imessage",
		"/api/v1/imessage/chats",
		"/api/v1/imessage/chats/imessage-0123456789ab/messages",
	} {
		code, out := call(t, mux, http.MethodGet, path, h.cfg.Token, "")
		if code != http.StatusNotFound || out["code"] != "not_configured" {
			t.Errorf("%s: code=%d out=%v, want 404 not_configured", path, code, out)
		}
	}
}

// TestIMessageSurfaceArbitrationRejectedRegistration is the rejected-registration half of the ownership finding, on
// a build that includes the iMessage module: the built-in hub has the module Remote serving "mac"; the approved
// official row is then staged over the built-in slot and applyIMessage's installed branch fills the provider bridge,
// but the package connector never replaces the Remote (the same state a failed addExtensionConnector swap leaves,
// covered by TestIMessageProviderConnectorSwapFailurePreservesRemote). The live connector is the module Remote, which
// no extension row owns, so the arbitration must return no surface: the stale built-in must not serve under the
// installed package row and the bridge must not serve without its live package connector.
func TestIMessageSurfaceArbitrationRejectedRegistration(t *testing.T) {
	needsIMessageModule(t)
	h := builtinIMessageConnectorHub(t, "")
	before := requireOneIMessage(t, h)
	if _, ok := before.(imessagewire.Remote); !ok {
		t.Fatalf("precondition: the built-in connector is %T, want imessagewire.Remote", before)
	}

	stageOfficialIMessageRow(t, h, `{"machines":["mac"]}`)
	stopIMessageProviderOnCleanup(t, h)
	h.applyIMessage() // the row-change tail: installed row -> applyIMessageProvider fills the bridge

	if p := h.imessageProvider.Load(); p == nil {
		t.Fatal("precondition: the approved row filled the provider bridge")
	}
	live := requireOneIMessage(t, h)
	if _, ok := live.(imessagewire.Remote); !ok {
		t.Fatalf("precondition: the retained incumbent is %T, want the module Remote", live)
	}
	if owner := h.extensions.ownerOf(live); owner != nil {
		t.Fatalf("the retained module Remote must have no extension owner, got %+v", owner)
	}

	if s := h.imessageSurface(); s != nil {
		t.Fatalf("surface after a rejected package registration = %T, want nil", s)
	}
	imessageRoutesWantNotConfigured(t, h)
}

// TestIMessageSurfaceArbitrationMissingConnector is the missing-connector half, run on every build tag (including
// persona_core_only where no module Remote exists): the approved row and its picked Mac fill h.imessageProvider, but
// no imessage connector is registered at all (the package program/connector never came up). The bridge pointer alone
// must not expose direct provider reads.
func TestIMessageSurfaceArbitrationMissingConnector(t *testing.T) {
	h, _ := imessageMarketHub(t)
	imessageNode(t, h, imessageStatusAnswer("ok"))
	stageOfficialIMessageRow(t, h, `{"machines":["mac"]}`)
	stopIMessageProviderOnCleanup(t, h)

	if c := h.connectors.Get(imessagewire.ID); c != nil {
		t.Fatalf("precondition: no imessage connector before reconciliation, got %T", c)
	}
	h.applyIMessage() // fills the bridge for the approved row; the installed branch never registers a connector itself

	if p := h.imessageProvider.Load(); p == nil {
		t.Fatal("precondition: applyIMessage filled the provider bridge")
	}
	if c := h.connectors.Get(imessagewire.ID); c != nil {
		t.Fatalf("applyIMessage must not register the package connector itself, got %T", c)
	}
	if s := h.imessageSurface(); s != nil {
		t.Fatalf("surface with a missing package connector = %T, want nil", s)
	}
	imessageRoutesWantNotConfigured(t, h)
}

// stageOfficialIMessageRowWithoutConnector stages the approved official imessage row with its connector
// contribution absent from the effective manifest (a disabled/removed connector contribution): the registry loads
// the approved row and seeds the official market spec, but the package has no imessage connector to register. It
// does not fire ps.changed; the caller drives the reconciliation.
func stageOfficialIMessageRowWithoutConnector(t *testing.T, h *Manager, config string) *extension.Registry {
	t.Helper()
	ctx := context.Background()
	key := newMarketKey(t)
	useOfficialMarket(t, "github:example/plugins", key.text)
	dir := imessagePackageDir(t, imessageTestVersion)
	placeIMessagePackage(t, h, dir, imessageTestVersion)
	// predecessor=true matches stageOfficialIMessageRow: the row takes the built-in imessage slot through the
	// verified hand-off, so Load keeps it enabled instead of marking an identity change invalid.
	row := officialIMessageRow(imessageTestMarket, true, config)

	var manifest extension.Manifest
	if err := json.Unmarshal(row.Manifest, &manifest); err != nil {
		t.Fatalf("parse fixture manifest: %v", err)
	}
	delete(manifest.Contributes, "connectors")
	raw, err := json.Marshal(&manifest)
	if err != nil {
		t.Fatal(err)
	}
	row.Manifest = raw
	if err := h.store.(extension.Store).PutExtension(ctx, row); err != nil {
		t.Fatalf("put approved row without the connector contribution: %v", err)
	}
	reg := h.extensions.reg
	reg.AllowBuiltinHandoff(imessagewire.ID)
	if err := reg.Load(ctx); err != nil {
		t.Fatalf("reload registry with the contribution-disabled row: %v", err)
	}
	seedIMessageOfficialMarket(h)
	return reg
}

// TestIMessageSurfaceArbitrationDisabledContribution is the disabled-contribution half, on every build tag: the
// approved enabled row stays approved with a picked Mac and applyIMessage fills the bridge, but its connector
// contribution is disabled/absent so the generic extension path registers no imessage connector. The row therefore
// owns no live imessage connector and the surface must be nil.
func TestIMessageSurfaceArbitrationDisabledContribution(t *testing.T) {
	h, _ := imessageMarketHub(t)
	imessageNode(t, h, imessageStatusAnswer("ok"))
	stageOfficialIMessageRowWithoutConnector(t, h, `{"machines":["mac"]}`)
	stopIMessageProviderOnCleanup(t, h)

	h.extensions.changed(extension.Change{ID: imessageExtensionID, Kind: "installed"})

	if c := h.connectors.Get(imessagewire.ID); c != nil {
		t.Fatalf("a disabled connector contribution must register no imessage connector, got %T", c)
	}
	h.imessageSettingsMu.lock(context.Background())
	p := h.imessageProvider.Load()
	h.imessageSettingsMu.unlock()
	if p == nil {
		t.Fatal("precondition: the enabled approved row still fills the provider bridge")
	}
	if s := h.imessageSurface(); s != nil {
		t.Fatalf("surface with a disabled connector contribution = %T, want nil", s)
	}
	imessageRoutesWantNotConfigured(t, h)
}

// TestIMessageProviderStopsOnManagerShutdown is the lifecycle regression for the second Round-1 finding: a
// providerReader bridge live when Manager.Run's context ends must be canceled and cleared by the Run shutdown path
// (stopIMessageProviderForShutdown), and its status loop goroutine must exit. Before the fix the loop was built from
// context.Background and Run never touched h.imessageProvider, so the loop outlived Run and kept the manager (and
// its Mac call path) alive.
func TestIMessageProviderStopsOnManagerShutdown(t *testing.T) {
	h := newRunOrderTestManager(t)
	// A fake Mac makes the bridge's initial Check exercise the real imessageCall path.
	imessageNode(t, h, imessageStatusAnswer("ok"))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runErr := make(chan error, 1)
	go func() { runErr <- h.Run(ctx) }()
	select {
	case <-h.Started():
	case <-time.After(30 * time.Second):
		t.Fatal("Manager.Run did not reach Started within 30s")
	}

	reader := newProviderReader(h, "mac", "示例 Mac")
	t.Cleanup(reader.stop) // safety net if the assertion fails before Run's cleanup runs
	if err := h.imessageSettingsMu.lock(context.Background()); err != nil {
		t.Fatalf("lock imessage settings: %v", err)
	}
	h.replaceIMessageProviderLocked(reader)
	h.imessageSettingsMu.unlock()

	cancel()
	select {
	case err := <-runErr:
		if err != nil {
			t.Fatalf("Manager.Run returned error after cancel: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("Manager.Run did not return within 30s after cancel")
	}

	h.imessageSettingsMu.lock(context.Background())
	remaining := h.imessageProvider.Load()
	h.imessageSettingsMu.unlock()
	if remaining != nil {
		t.Fatal("Manager.Run shutdown left h.imessageProvider set; the bridge was not canceled and cleared")
	}
	select {
	case <-reader.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the providerReader status loop outlived Manager.Run shutdown")
	}
}
