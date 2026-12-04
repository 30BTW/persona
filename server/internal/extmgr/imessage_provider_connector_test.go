package extmgr

// One Messages connector at a time (#16271, slice T16271-5): whichever side provides id imessage owns the single
// connector in the registry. While the imessage registry row is the compiled-in built-in (or absent on a build with
// the module), applyIMessage registers the module's imessagewire.Remote for the picked Mac (the manager.json
// imessage.machine fallback counts only for that row). An installed row — the approved official package, or any
// other row of the same id — makes the generic extension path register that row's *proc.Conn; the module Remote is
// removed first, the approved provider is admitted like the built-in (its Inbox items skip extension triage), and
// removing the package connector or rolling the row back to the built-in re-runs applyIMessage after the connector
// lock is released and brings the module Remote back.
//
// The tests reuse T16271-4's official-package fixture (imessage_provider_fixture_test.go) and imessage_test.go's
// imessageNode fake Mac. The registry hand-off flag that makes a same-id installed row replace the built-in at Load
// is wired in attachExtensions by T16271-8; until then the tests set it on the live registry and drive ps.changed, the
// OnChange callback the registry's install / rollback commits invoke. The module-Remote halves skip under
// persona_without_imessage / persona_core_only via needsIMessageModule; the package halves run on every build tag.

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connector/proc"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/imessagewire"
)

// imessageConnectorAnswer is the fake Mac's answer for the connector protocol: an ok status for connector.list and a
// synthetic error for every other method (these tests never read pages).
func imessageConnectorAnswer(method string, _ json.RawMessage) (any, error) {
	if method == "connector.list" {
		return json.RawMessage(`{"connectors":[{"id":"imessage","status":"ok","via":"ssh"}]}`), nil
	}
	return nil, fmt.Errorf("synthetic fake Mac: no answer for %s", method)
}

// imessageConnectors returns every registered connector with id imessage.
func imessageConnectors(h *Manager) []connector.Connector {
	var out []connector.Connector
	for _, c := range h.connectors.All() {
		if c.ID() == imessagewire.ID {
			out = append(out, c)
		}
	}
	return out
}

// requireOneIMessage asserts the registry holds exactly one connector of id imessage and returns it.
func requireOneIMessage(t *testing.T, h *Manager) connector.Connector {
	t.Helper()
	cs := imessageConnectors(h)
	if len(cs) != 1 {
		all := make([]string, 0, len(h.connectors.All()))
		for _, c := range h.connectors.All() {
			all = append(all, c.ID())
		}
		t.Fatalf("want exactly one connector of id %q, got %d (all registered: %v)", imessagewire.ID, len(cs), all)
	}
	return cs[0]
}

// builtinIMessageConnectorHub is an imessageMarketHub with the imessageNode fake Mac "mac" and the built-in imessage
// row configured with machines ["mac"] and enabled, so the row-change callback has registered the module Remote.
// hubJSON, when non-empty, sets manager.json's imessage.machine before the row is configured.
func builtinIMessageConnectorHub(t *testing.T, hubJSON string) *Manager {
	t.Helper()
	h, _ := imessageMarketHub(t)
	imessageNode(t, h, imessageConnectorAnswer)
	if hubJSON != "" {
		h.cfg.IMessage = &imessagewire.Config{Machine: hubJSON}
	}
	reg := h.extensions.reg
	p := reg.Snapshot(imessageExtensionID)
	if p == nil || p.Record.Source != extension.SourceBuiltin {
		t.Fatalf("the built-in imessage row is absent on this build: %+v", p)
	}
	ctx := context.Background()
	_, revision := reg.ConfigSnapshot(p)
	if _, err := reg.SaveConfig(ctx, imessageExtensionID, json.RawMessage(`{"machines":["mac"]}`), "test", false, revision); err != nil {
		t.Fatalf("save built-in imessage config: %v", err)
	}
	if err := reg.SetEnabled(ctx, imessageExtensionID, true, "test"); err != nil {
		t.Fatalf("enable built-in imessage row: %v", err)
	}
	return h
}

// stageOfficialIMessageRow writes the approved official imessage package row and package, lets the registry load it
// over the built-in slot (the T16271-8 hand-off allowance is set on the registry as production attachExtensions
// will), and seeds the official market spec the approval predicate reads. It does not fire ps.changed: the caller
// chooses the reconciliation order.
func stageOfficialIMessageRow(t *testing.T, h *Manager, config string) *extension.Registry {
	t.Helper()
	ctx := context.Background()
	key := newMarketKey(t)
	useOfficialMarket(t, "github:example/plugins", key.text)
	dir := imessagePackageDir(t, imessageTestVersion)
	placeIMessagePackage(t, h, dir, imessageTestVersion)
	row := officialIMessageRow(imessageTestMarket, true, config)
	if err := h.store.(extension.Store).PutExtension(ctx, row); err != nil {
		t.Fatalf("put official imessage row: %v", err)
	}
	reg := h.extensions.reg
	reg.AllowBuiltinHandoff(imessagewire.ID) // T16271-8 adds this in attachExtensions for the imessage id
	if err := reg.Load(ctx); err != nil {
		t.Fatalf("reload registry with the official row: %v", err)
	}
	seedIMessageOfficialMarket(h)
	return reg
}

// installOfficialIMessageRow stages the approved row and drives the row-change callback as the registry commit does.
func installOfficialIMessageRow(t *testing.T, h *Manager, config string) *extension.Registry {
	t.Helper()
	reg := stageOfficialIMessageRow(t, h, config)
	h.extensions.changed(extension.Change{ID: imessageExtensionID, Kind: "installed"})
	return reg
}

// TestIMessageProviderConnectorOneAtATime covers slice cases (a) and the rollback half of (b): with the built-in row
// and a Mac the module Remote is the one connector; the approved official package with the same Mac replaces it with
// a *proc.Conn and no module Remote; Registry.Rollback to the built-in (which removes the package connector through
// removeExtensionConnector and re-runs applyIMessage) restores exactly the module Remote.
func TestIMessageProviderConnectorOneAtATime(t *testing.T) {
	needsIMessageModule(t) // the module Remote does not exist in persona_without_imessage / persona_core_only
	ctx := context.Background()

	// (a) Built-in row with a Mac, module present: the single connector is the module Remote.
	h := builtinIMessageConnectorHub(t, "")
	c := requireOneIMessage(t, h)
	if _, ok := c.(imessagewire.Remote); !ok {
		t.Fatalf("built-in state connector is %T, want imessagewire.Remote", c)
	}
	if _, isProc := c.(*proc.Conn); isProc {
		t.Fatal("the built-in row must register the module Remote, not a package proc.Conn")
	}
	if r := h.imessage(); r == nil || r.Machine() != "mac" {
		t.Fatalf("module Remote machine = %v, want mac", r)
	}
	if fromExtension(imessagewire.ID) {
		t.Fatal("the built-in connector must not be marked as an extension-triage source")
	}

	// (a) The approved official package with the same Mac takes the id: exactly one connector, a *proc.Conn, and the
	// module Remote is gone.
	reg := installOfficialIMessageRow(t, h, `{"machines":["mac"]}`)
	c = requireOneIMessage(t, h)
	if _, isProc := c.(*proc.Conn); !isProc {
		t.Fatalf("package state connector is %T, want *proc.Conn", c)
	}
	if h.imessage() != nil {
		t.Fatal("the module Remote is still registered beside the package connector")
	}
	if fromExtension(imessagewire.ID) {
		t.Fatal("the approved provider's connector must be admitted like the built-in (fromExtension false)")
	}
	if owner := h.extensions.ownerOf(c); owner == nil || owner.id != imessageExtensionID {
		t.Fatalf("the package proc.Conn is not owned by the imessage extension: %+v", owner)
	}

	// (b) Roll the row back to the built-in via Registry.Rollback. The rolled_back change applies the built-in
	// runtime and removes the package conn through removeExtensionConnector; its post-lock applyIMessage brings the
	// module Remote back.
	back, err := reg.Rollback(ctx, imessageExtensionID, "test")
	if err != nil {
		t.Fatalf("rollback to the built-in: %v", err)
	}
	if back.Record.Source != extension.SourceBuiltin {
		t.Fatalf("rollback row source = %q, want builtin", back.Record.Source)
	}
	c = requireOneIMessage(t, h)
	if _, isProc := c.(*proc.Conn); isProc {
		t.Fatal("after rollback the package proc.Conn is still the registered imessage connector")
	}
	if r := h.imessage(); r == nil || r.Machine() != "mac" {
		t.Fatalf("after rollback module Remote = %v, want machine mac", r)
	}
	if fromExtension(imessagewire.ID) {
		t.Fatal("the restored built-in row must clear the extension-connector marker")
	}
}

// TestIMessageProviderConnectorBothOrders covers slice case (b)'s ordering requirement: the row-change
// reconciliation (whose tail runs applyIMessage's provider branch) and the generic addExtensionConnector registration
// can happen in either order and the registry still holds exactly one imessage connector.
func TestIMessageProviderConnectorBothOrders(t *testing.T) {
	needsIMessageModule(t)

	// Order 1: the registry row is already the installed package and applyIMessage's provider branch runs first
	// (removing the module Remote); the row-change callback then builds and registers the package proc.Conn.
	t.Run("applyIMessageBeforeChanged", func(t *testing.T) {
		h := builtinIMessageConnectorHub(t, "")
		stageOfficialIMessageRow(t, h, `{"machines":["mac"]}`)
		if h.imessage() == nil {
			t.Fatal("precondition: the module Remote is registered")
		}
		h.applyIMessage() // the changed callback's tail, invoked early
		if h.imessage() != nil {
			t.Fatal("applyIMessage provider branch did not remove the module Remote")
		}
		if cs := imessageConnectors(h); len(cs) != 0 {
			t.Fatalf("after the provider branch the id should be empty until the package conn registers: %d", len(cs))
		}
		h.extensions.changed(extension.Change{ID: imessageExtensionID, Kind: "installed"})
		c := requireOneIMessage(t, h)
		if _, ok := c.(*proc.Conn); !ok {
			t.Fatalf("after changed connector is %T, want *proc.Conn", c)
		}
		if h.imessage() != nil {
			t.Fatal("the module Remote came back after the package took the id")
		}
	})

	// Order 2: the row-change callback runs whole in production order: applyRuntime registers the package connector
	// through addExtensionConnector (whose pre-check removes the module Remote under the connector lock), and the
	// tail applyIMessage then stands down on the installed row.
	t.Run("changedAppliesConnectorFirst", func(t *testing.T) {
		h := builtinIMessageConnectorHub(t, "")
		installOfficialIMessageRow(t, h, `{"machines":["mac"]}`)
		c := requireOneIMessage(t, h)
		if _, ok := c.(*proc.Conn); !ok {
			t.Fatalf("connector is %T, want *proc.Conn", c)
		}
		if h.imessage() != nil {
			t.Fatal("the module Remote remains after the row-change reconciliation")
		}
	})
}

// TestIMessageProviderConnectorManagerJSONFallback is slice case (c): manager.json's imessage.machine builds the
// module Remote while the row is the built-in (the fallback is unchanged there), but with an approved row that has no
// Mac of its own the manager.json fallback never applies: no module Remote, and the package connector is the one.
func TestIMessageProviderConnectorManagerJSONFallback(t *testing.T) {
	needsIMessageModule(t)
	h, _ := imessageMarketHub(t)
	imessageNode(t, h, imessageConnectorAnswer)
	h.cfg.IMessage = &imessagewire.Config{Machine: "mac"}

	// The built-in row is still its disabled, unconfigured AddBuiltin default: the manager.json fallback alone
	// registers the module Remote on the fake Mac.
	h.applyIMessage()
	if r := h.imessage(); r == nil || r.Machine() != "mac" {
		t.Fatalf("manager.json fallback for the built-in row: Remote=%v", r)
	}

	// The approved row carries no machines configuration: it owns the id, so the fallback must not revive the Remote.
	installOfficialIMessageRow(t, h, `{}`)
	c := requireOneIMessage(t, h)
	if _, ok := c.(*proc.Conn); !ok {
		t.Fatalf("installed-row connector is %T, want *proc.Conn", c)
	}
	if h.imessage() != nil {
		t.Fatal("the manager.json imessage.machine fallback applied to an installed row")
	}
}

// TestIMessageProviderConnectorFromExtensionAdmission is slice case (d): fromExtension("imessage") is false for the
// approved official row (its Inbox items are admitted like the built-in's) and true for a local-origin row of the
// same id (it stays an ordinary extension connector and goes through extension triage).
func TestIMessageProviderConnectorFromExtensionAdmission(t *testing.T) {
	// Approved official row: the live slot swap works on every build tag (without the module the registry loads the
	// installed row as the only imessage row).
	h, _ := imessageMarketHub(t)
	installOfficialIMessageRow(t, h, `{"machines":["mac"]}`)
	if fromExtension(imessagewire.ID) {
		t.Error("the approved official imessage provider must have fromExtension false")
	}
	if c := requireOneIMessage(t, h); func() bool { _, ok := c.(*proc.Conn); return !ok }() {
		t.Fatalf("approved row connector is %T, want *proc.Conn", c)
	}

	// A local upload of id imessage (T16271-4's non-official fixture hub): the generic path marks it as an
	// extension-provided connector.
	h2, _, _ := imessageNodeScopeHub(t, false)
	if !fromExtension(imessagewire.ID) {
		t.Error("a local-origin imessage row must have fromExtension true (extension triage)")
	}
	c := h2.connectors.Get(imessagewire.ID)
	if c == nil {
		t.Fatal("the local imessage row registered no connector")
	}
	if _, ok := c.(*proc.Conn); !ok {
		t.Fatalf("local row connector is %T, want *proc.Conn", c)
	}
}

// TestIMessageProviderConnectorListBuiltin is the built-in half of slice case (e): GET /api/v1/connectors marks the
// module Remote row config_source=extension and auth_mode=none, and IntegrationConnectors attributes OwnerExtension
// to the imessage built-in.
func TestIMessageProviderConnectorListBuiltin(t *testing.T) {
	needsIMessageModule(t)
	ctx := context.Background()
	h := builtinIMessageConnectorHub(t, "")
	code, out := call(t, h.routes(), "GET", "/api/v1/connectors", h.cfg.Token, "")
	if code != 200 {
		t.Fatalf("GET /api/v1/connectors: %d %v", code, out)
	}
	row := connectorRowByID(t, out, imessagewire.ID)
	if got := row["config_source"]; got != string(connector.ConfigSourceExtension) {
		t.Errorf("built-in config_source = %v, want %q", got, connector.ConfigSourceExtension)
	}
	if got := row["auth_mode"]; got != string(connector.AuthModeNone) {
		t.Errorf("built-in auth_mode = %v, want %q", got, connector.AuthModeNone)
	}
	assertIntegrationOwner(t, ctx, h, imessageExtensionID)
}

// TestIMessageProviderConnectorListPackage is the package half of slice case (e), run on every build tag: the
// approved package's proc.Conn row reports the same config_source/auth_mode and IntegrationConnectors owns it by the
// imessage extension.
func TestIMessageProviderConnectorListPackage(t *testing.T) {
	ctx := context.Background()
	h, _ := imessageMarketHub(t)
	installOfficialIMessageRow(t, h, `{"machines":["mac"]}`)
	code, out := call(t, h.routes(), "GET", "/api/v1/connectors", h.cfg.Token, "")
	if code != 200 {
		t.Fatalf("GET /api/v1/connectors: %d %v", code, out)
	}
	row := connectorRowByID(t, out, imessagewire.ID)
	if got := row["config_source"]; got != string(connector.ConfigSourceExtension) {
		t.Errorf("package config_source = %v, want %q", got, connector.ConfigSourceExtension)
	}
	if got := row["auth_mode"]; got != string(connector.AuthModeNone) {
		t.Errorf("package auth_mode = %v, want %q", got, connector.AuthModeNone)
	}
	assertIntegrationOwner(t, ctx, h, imessageExtensionID)
}

// connectorRowByID finds a connector row in a GET /api/v1/connectors response.
func connectorRowByID(t *testing.T, out map[string]any, id string) map[string]any {
	t.Helper()
	raws, ok := out["connectors"].([]any)
	if !ok {
		t.Fatalf("connectors response has no list: %v", out)
	}
	for _, raw := range raws {
		m, ok := raw.(map[string]any)
		if ok && m["id"] == id {
			return m
		}
	}
	t.Fatalf("no connector row %q in %v", id, out)
	return nil
}

// assertIntegrationOwner checks IntegrationConnectors lists id imessage with OwnerExtension want.
func assertIntegrationOwner(t *testing.T, ctx context.Context, h *Manager, want string) {
	t.Helper()
	reads, err := h.IntegrationConnectors(ctx)
	if err != nil {
		t.Fatalf("IntegrationConnectors: %v", err)
	}
	for _, ic := range reads {
		if string(ic.ID) == imessagewire.ID {
			if string(ic.OwnerExtension) != want {
				t.Fatalf("IntegrationConnectors imessage OwnerExtension = %q, want %q", ic.OwnerExtension, want)
			}
			return
		}
	}
	t.Fatal("IntegrationConnectors has no imessage row")
}
