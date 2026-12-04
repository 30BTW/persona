package extmgr

// One Messages connector at a time (#16271, slice T16271-5, follow-up to the Round-1 verifier finding):
// whichever side provides id imessage owns the single connector in the registry, and the count is exactly one
// after every transition step - never zero while a hand-off is in flight and never two. While the imessage
// registry row is the compiled-in built-in (or absent on a build with the module), applyIMessage registers the
// module's imessagewire.Remote for the picked Mac (the manager.json imessage.machine fallback counts only for that
// row). An installed row - the approved official package, or any other row of the same id - makes the generic
// extension path register that row's *proc.Conn; the module Remote is retained until the package connector is
// validated and then swapped atomically via connector.Registry.Replace inside addExtensionConnector, the approved
// provider is admitted like the built-in (its Inbox items skip extension triage); the reverse package -> built-in
// rollback is the same atomic swap in the other direction: removeExtensionConnector keeps the package proc.Conn for
// a restorable rollback and applyIMessage Replace's it with the module Remote, which the rollback sampler test checks
// under concurrent readers.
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
	"sync/atomic"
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
// a *proc.Conn and no module Remote; Registry.Rollback to the built-in drives removeExtensionConnector's atomic
// proc.Conn -> Remote Replace through applyIMessage and restores exactly the module Remote.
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
	// runtime; removeExtensionConnector keeps the package conn for the restorable rollback and its post-lock
	// applyIMessage atomically Replace's it with the module Remote.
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
// can happen in either order and the registry still holds exactly one imessage connector after every step. In the
// early-applyIMessage order the provider branch must retain the module Remote until the package connector is ready;
// the later addExtensionConnector swaps the two atomically.
func TestIMessageProviderConnectorBothOrders(t *testing.T) {
	needsIMessageModule(t)

	// Order 1: the registry row is already the installed package and applyIMessage's provider branch runs first
	// (the changed callback's tail, invoked early). The package proc.Conn does not exist yet, so the module Remote is
	// retained: exactly one imessage connector, still the Remote. The row-change callback then builds and registers
	// the package proc.Conn through the atomic swap.
	t.Run("applyIMessageBeforeChanged", func(t *testing.T) {
		h := builtinIMessageConnectorHub(t, "")
		stageOfficialIMessageRow(t, h, `{"machines":["mac"]}`)
		if h.imessage() == nil {
			t.Fatal("precondition: the module Remote is registered")
		}
		h.applyIMessage() // the changed callback's tail, invoked early
		// The invariant holds at this intermediate step too: one connector, and it is still the module Remote.
		c := requireOneIMessage(t, h)
		if _, ok := c.(imessagewire.Remote); !ok {
			t.Fatalf("after the early provider branch the retained connector is %T, want imessagewire.Remote", c)
		}
		if r := h.imessage(); r == nil || r.Machine() != "mac" {
			t.Fatalf("the module Remote must stay registered until the package swaps it: %v", r)
		}
		h.extensions.changed(extension.Change{ID: imessageExtensionID, Kind: "installed"})
		c = requireOneIMessage(t, h)
		if _, ok := c.(*proc.Conn); !ok {
			t.Fatalf("after changed connector is %T, want *proc.Conn", c)
		}
		if h.imessage() != nil {
			t.Fatal("the module Remote came back after the package took the id")
		}
	})

	// Order 2: the row-change callback runs whole in production order: applyRuntime registers the package connector
	// through addExtensionConnector (whose atomic Registry.Replace swaps the module Remote under the connector lock),
	// and the tail applyIMessage then stands down on the installed row.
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

// TestIMessageProviderConnectorHandoffNeverZeroOrTwo drives the production-order hand-off while concurrent readers
// sample the registry. The atomic Remote -> proc.Conn swap means every snapshot holds exactly one imessage connector:
// a reader must never observe the id missing (the Round-1 GPT verifier's blocking finding) or duplicated. Run under
// -race by the follow-up's verification.
func TestIMessageProviderConnectorHandoffNeverZeroOrTwo(t *testing.T) {
	needsIMessageModule(t)
	h := builtinIMessageConnectorHub(t, "")
	stageOfficialIMessageRow(t, h, `{"machines":["mac"]}`)

	stop := make(chan struct{})
	done := make(chan struct{})
	var violations atomic.Int32
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			n := 0
			for _, c := range h.connectors.All() {
				if c.ID() == imessagewire.ID {
					n++
				}
			}
			if n != 1 {
				violations.Add(1)
				t.Errorf("concurrent reader observed %d imessage connectors (want exactly 1)", n)
				return
			}
		}
	}()

	h.extensions.changed(extension.Change{ID: imessageExtensionID, Kind: "installed"})
	close(stop)
	<-done

	if v := violations.Load(); v != 0 {
		t.Fatalf("the hand-off produced %d reader snapshots without exactly one imessage connector", v)
	}
	c := requireOneIMessage(t, h)
	if _, ok := c.(*proc.Conn); !ok {
		t.Fatalf("after the hand-off connector is %T, want *proc.Conn", c)
	}
}

// TestIMessageProviderConnectorRollbackNeverZeroOrTwo is the reverse-direction counterpart of
// TestIMessageProviderConnectorHandoffNeverZeroOrTwo: it drives the production package -> built-in rollback
// (Registry.Rollback commits the built-in row and fires the changed callback, whose applyRuntime removes the
// package proc.Conn through removeExtensionConnector and whose tail re-runs applyIMessage to restore the module
// Remote) while concurrent readers sample All(). The reverse hand-off must be one atomic proc.Conn -> Remote
// Registry.Replace: every snapshot holds exactly one imessage connector. The old sequence removed the package
// connector first and only added the Remote after releasing the connector lock and re-running reconciliation, so a
// reader could observe zero in that gap (the Round-1 GPT verifier's blocking atomic-rollback finding). Run under
// -race by the follow-up's verification.
func TestIMessageProviderConnectorRollbackNeverZeroOrTwo(t *testing.T) {
	needsIMessageModule(t)
	ctx := context.Background()
	h := builtinIMessageConnectorHub(t, "")
	reg := installOfficialIMessageRow(t, h, `{"machines":["mac"]}`)

	// Precondition: the approved package's proc.Conn is the single imessage connector and the module Remote is out.
	c := requireOneIMessage(t, h)
	if _, ok := c.(*proc.Conn); !ok {
		t.Fatalf("precondition: package-state connector is %T, want *proc.Conn", c)
	}
	if h.imessage() != nil {
		t.Fatal("precondition: the module Remote must not be registered while the package owns the id")
	}

	stop := make(chan struct{})
	done := make(chan struct{})
	var violations atomic.Int32
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			n := 0
			for _, c := range h.connectors.All() {
				if c.ID() == imessagewire.ID {
					n++
				}
			}
			if n != 1 {
				violations.Add(1)
				t.Errorf("concurrent rollback reader observed %d imessage connectors (want exactly 1)", n)
				return
			}
		}
	}()

	back, err := reg.Rollback(ctx, imessageExtensionID, "test")
	if err != nil {
		close(stop)
		<-done
		t.Fatalf("rollback to the built-in: %v", err)
	}
	close(stop)
	<-done

	if back.Record.Source != extension.SourceBuiltin {
		t.Fatalf("rollback row source = %q, want builtin", back.Record.Source)
	}
	if v := violations.Load(); v != 0 {
		t.Fatalf("the rollback produced %d reader snapshots without exactly one imessage connector", v)
	}
	c = requireOneIMessage(t, h)
	if _, ok := c.(imessagewire.Remote); !ok {
		t.Fatalf("after rollback connector is %T, want imessagewire.Remote", c)
	}
	if r := h.imessage(); r == nil || r.Machine() != "mac" {
		t.Fatalf("after rollback module Remote = %v, want machine mac", r)
	}
}

// TestIMessageProviderConnectorSwapFailurePreservesRemote ensures a rejected replacement leaves the module Remote
// registered and serving: the hub-tool shadow check (and, below it, Registry.Replace's validation) runs before the
// incumbent is dropped. This is the failure half of the Round-1 finding ("a failed package registration can leave
// the id empty indefinitely").
func TestIMessageProviderConnectorSwapFailurePreservesRemote(t *testing.T) {
	needsIMessageModule(t)
	h := builtinIMessageConnectorHub(t, "")
	before := requireOneIMessage(t, h)
	if _, ok := before.(imessagewire.Remote); !ok {
		t.Fatalf("precondition: the registered connector is %T, want imessagewire.Remote", before)
	}

	// A replacement that offers a tool the hub owns (the phone prefix) is refused by the shadow check.
	bad := toolConnector{id: imessagewire.ID, tools: []string{"phone_contacts"}}
	if err := h.replaceConnector(bad); err == nil {
		t.Fatal("replaceConnector with a hub-shadowing tool must fail")
	}
	c := requireOneIMessage(t, h)
	if _, ok := c.(imessagewire.Remote); !ok {
		t.Fatalf("after a rejected shadow replacement the incumbent is %T, want the module Remote", c)
	}
	if r := h.imessage(); r == nil || r.Machine() != "mac" {
		t.Fatalf("the module Remote must remain serving after a failed swap: %v", r)
	}

	// A replacement that passes the shadow check but fails registry validation is rejected by Replace itself.
	invalid := &imessageBadReplaceConnector{toolConnector: toolConnector{id: imessagewire.ID, tools: nil}}
	if err := h.replaceConnector(invalid); err == nil {
		t.Fatal("replaceConnector with an invalid manifest must fail")
	}
	c = requireOneIMessage(t, h)
	if _, ok := c.(imessagewire.Remote); !ok {
		t.Fatalf("after a rejected validation replacement the incumbent is %T, want the module Remote", c)
	}
	if r := h.imessage(); r == nil || r.Machine() != "mac" {
		t.Fatalf("the module Remote must remain serving after a validation failure: %v", r)
	}
}

// imessageBadReplaceConnector is a toolConnector whose manifest declares an unknown capability, so
// connector.Check rejects it even though the hub-tool shadow check passes.
type imessageBadReplaceConnector struct {
	toolConnector
}

func (c *imessageBadReplaceConnector) Manifest() connector.Manifest {
	m := c.toolConnector.Manifest()
	m.Capabilities = append(append([]connector.Capability(nil), m.Capabilities...), connector.Capability("not_a_real_capability"))
	return m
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
