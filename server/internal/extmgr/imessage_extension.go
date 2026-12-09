package extmgr

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extmgr/imessageport"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/imessagewire"
)

// The built-in extension Messages (#1830 step 6, docs/plans/plan-extensions.md "How iMessage uses it"): which Mac's Messages
// the connector imessage reads, picked in Settings › Extensions › Messages instead of manager.json's imessage.machine. The
// connector is the one it always was (its id, inbox, knowledge base, "Hand to Persona", "Delete data"); only where its
// Mac comes from changed:
//
//   - the extension on with a Mac picked: that Mac;
//   - else manager.json's imessage.machine, as before (kept one version, read-only, never written);
//   - else no connector.
//
// hub.json's value moves into the extension once (migrateIMessage), marked so a Mac the user turns off later is not
// put back. A move that cannot be made is logged and the connector goes on with hub.json's: iMessage is never cut off.
// The Mac's node answers over plugin.node.call {id: imessage} when it says it has the built-in program, by the old
// connector.* names when it does not (Machine.callBuiltinProgram).

const imessageExtensionID = "imessage"

// imessageMigratedKey marks manager.json's imessage.machine moved into the extension (or found nothing to move).
const imessageMigratedKey = "imessage.migrated_to_extension"

// imessageConfigSchema is the settings form's canonical (English) schema; imessageTranslations supplies the
// zh-Hans/ja field titles and descriptions through the extension L10n mechanism.
func imessageConfigSchema() json.RawMessage {
	ct := func(key string) string { return i18n.T(i18n.En, "hub-imessage_extension.cfg_"+key) }
	return json.RawMessage(`{"type":"object","properties":{"machines":{"type":"array","title":` + jsonString(ct("machines_title")) +
		`,"description":` + jsonString(ct("machines_description")) +
		`,"items":{"type":"string","format":"machine","x-os":["darwin"]},"uniqueItems":true,"maxItems":1}}}`)
}

// imessageManifest is the built-in Messages extension's manifest in English; imessageTranslations carries its name,
// description and settings-form text in the other languages. It is nil in a build without the iMessage module, which
// has no such extension.
func imessageManifest(h *Manager) *extension.Manifest {
	newRemote := imessageport.Factory(h.opts.Modules)
	if newRemote == nil {
		return nil
	}
	connector, _ := json.Marshal([]extension.ConnectorItem{{ID: imessagewire.ID, Name: newRemote(imessagewire.Config{}, "", nil).Name(),
		Capabilities: []string{"status", "tools", "events", "inbox", "archive", "machines"}}})
	return &extension.Manifest{ManifestVersion: extension.ManifestVersion, ID: imessageExtensionID,
		Name:        i18n.T(i18n.En, "hub-imessage_extension.manifest_name"),
		Version:     h.version,
		Description: i18n.T(i18n.En, "hub-imessage_extension.manifest_description"),
		Contributes: map[string]json.RawMessage{"connectors": connector}, Configuration: imessageConfigSchema(), Node: builtinNode("machines")}
}

// imessageTranslations are the manifest's name, description and settings-form text in every language but English.
func imessageTranslations() extension.Translations {
	out := extension.Translations{}
	for _, l := range []i18n.Lang{i18n.ZhHans, i18n.Ja} {
		t := func(key string) string { return i18n.T(l, "hub-imessage_extension."+key) }
		ct := func(key string) string { return i18n.T(l, "hub-imessage_extension.cfg_"+key) }
		out[l] = &extension.Translation{
			Name:        t("manifest_name"),
			Description: t("manifest_description"),
			Configuration: map[string]*extension.FieldText{
				"machines": {Title: ct("machines_title"), Description: ct("machines_description")},
			},
		}
	}
	return out
}

// imessageExtensionMachines is the Macs picked in the extension's settings, and whether it is on.
func (h *Manager) imessageExtensionMachines() ([]string, bool) {
	if h.extensions == nil || h.extensions.reg == nil {
		return nil, false
	}
	p := h.extensions.reg.Get(imessageExtensionID)
	if p == nil {
		return nil, false
	}
	var cfg struct {
		Machines []string `json:"machines"`
	}
	_ = json.Unmarshal(p.Record.Config, &cfg)
	return cfg.Machines, p.Record.Enabled
}

// imessageRow is the registry row that owns the id imessage now (the compiled-in built-in or an installed package),
// nil when the extensions or registry are not up yet.
func (h *Manager) imessageRow() *extension.Extension {
	if h.extensions == nil || h.extensions.reg == nil {
		return nil
	}
	return h.extensions.reg.Get(imessageExtensionID)
}

// imessageMachine is the Mac the built-in Messages connector should read now ("" none): the built-in extension's
// picked Mac, else manager.json's imessage.machine. The manager.json fallback applies only while the imessage row is
// the built-in or absent: an installed row (the approved official package) owns its Mac through its own configuration
// and its connector is registered by the generic extension path, so manager.json must never revive the module Remote
// beside it (#16271, T16271-5).
func (h *Manager) imessageMachine() string {
	if machines, on := h.imessageExtensionMachines(); on && len(machines) > 0 {
		return machines[0]
	}
	if row := h.imessageRow(); row == nil || row.Record.Source == extension.SourceBuiltin {
		if im := h.cfg.IMessage; im.Configured() {
			return im.Machine
		}
	}
	return ""
}

// migrateIMessage moves manager.json's imessage.machine into the extension, once: the Mac's id in its settings, the
// extension on. Nothing is moved when the extension already has a Mac. A name that matches no machine, or a write
// that fails, is logged and tried again at the next start; meanwhile the connector reads hub.json's.
func (h *Manager) migrateIMessage(ctx context.Context) {
	im := h.cfg.IMessage
	if !im.Configured() || h.store == nil || h.extensions == nil || h.extensions.reg == nil {
		return
	}
	var done bool
	if ok, err := h.store.Setting(ctx, imessageMigratedKey, &done); err == nil && ok && done {
		return
	}
	reg := h.extensions.reg
	p := reg.Snapshot(imessageExtensionID)
	if p == nil {
		return
	}
	_, revision := reg.ConfigSnapshot(p)
	if machines, _ := h.imessageExtensionMachines(); len(machines) > 0 {
		_ = h.store.PutSetting(ctx, imessageMigratedKey, true) // the user picked one already: theirs stands
		return
	}
	id := h.machineIDFor(im.Machine)
	if id == "" {
		h.logf("imessage: manager.json's imessage.machine names no machine of this hub; 信息 reads it from manager.json")
		return
	}
	raw, _ := json.Marshal(map[string]any{"machines": []string{id}})
	if _, err := reg.SaveConfig(ctx, imessageExtensionID, raw, "hub", false, revision); err != nil {
		h.logf("imessage: moving manager.json's machine into 设置 › 扩展 › 信息: %v; 信息 reads it from manager.json", err)
		return
	}
	if err := reg.SetEnabled(ctx, imessageExtensionID, true, "hub"); err != nil {
		h.logf("imessage: turning on 设置 › 扩展 › 信息: %v; 信息 reads it from manager.json", err)
		return
	}
	if err := h.store.PutSetting(ctx, imessageMigratedKey, true); err != nil {
		h.logf("imessage: marking the move done: %v", err)
	}
	h.logf("imessage: manager.json's imessage.machine moved to 设置 › 扩展 › 信息 (manager.json's is read-only now)")
}

// applyIMessage reconciles the one Messages connector of id imessage with the registry row that owns the id
// (#16271, T16271-5). The module's Remote is built only while the imessage row is the built-in (or the row is absent
// on a build that includes the module): when an installed row of the same id exists — the approved official package,
// or any other row of that id — the generic extension path registers that row's proc.Conn as the connector. The
// provider branch does not remove a module Remote itself: addExtensionConnector keeps the Remote until the package
// connector is validated and then swaps the two atomically in the registry (Registry.Replace), so exactly one
// imessage connector is observable at every step and a failed package registration leaves the Remote serving.
//
// The reverse hand-off (the package proc.Conn -> the built-in module Remote, on package removal or Registry.Rollback
// to the built-in) is atomic in the same primitive: removeExtensionConnector keeps the package connector registered
// for the restorable rollback and calls applyIMessage after releasing the per-id connector lock; the built-in path
// below builds the Remote and replaces the incumbent through replaceConnector -> Registry.Replace under one registry
// lock, so concurrent All/Get readers never observe zero or two. When no Mac is wanted the incumbent is removed
// outright (the steady state is then no Messages connector).
func (h *Manager) applyIMessage() {
	_ = h.imessageSettingsMu.lock(context.Background())
	defer h.imessageSettingsMu.unlock()
	if row := h.imessageRow(); row != nil && row.Record.Source != extension.SourceBuiltin {
		// The installed row owns the id; its *proc.Conn is registered by the generic extension path and atomically
		// replaces any module Remote there. Retaining the Remote here is what keeps the exactly-one invariant while
		// the package connector is not registered yet (the both-orders test drives this ordering explicitly).
		h.applyIMessageProvider(row) // builds/refreshes the providerReader route surface for the approved row
		return
	}
	// The row is the compiled-in built-in (or absent on a build with the module): any providerReader bridge from a
	// previous installed package (rollback, removal or a non-approved row) is stopped; the module Remote serves.
	h.replaceIMessageProviderLocked(nil)
	// Reconcile the id switch on EVERY exit of the built-in branch (no-Mac removal, the same-Mac fast path, a
	// Remote build error, a Replace error or success). After a package -> built-in rollback the record carries
	// hostOff from the package derivation and Registry.off may be inherited off; the reconciler then restores the
	// stored generic switch G exactly as the base path would. In a pure built-in flow hostOff is false and the
	// reconciler is a no-op (no store read), so the built-in path stays unchanged. This defer runs while
	// imessageSettingsMu is still held (its unlock defer was registered first), preserving the lock order
	// imessageSettingsMu -> connectorChange(imessage).mu.
	defer h.applyIMessageHold(context.Background())
	want := h.imessageMachine()
	if want == "" {
		// No Mac to read (the built-in row is off or has no picked Mac and manager.json has no fallback): the
		// built-in must not hold a Messages connector. Remove any incumbent (for example a Remote for a Mac that was
		// just cleared); the id's steady state is empty.
		if h.connectors.Get(imessagewire.ID) != nil {
			h.connectors.Remove(imessagewire.ID)
		}
		return
	}
	if cur := h.imessage(); cur != nil && cur.Machine() == want {
		return // the module Remote already serves the wanted Mac (the deferred hold restores G after a rollback)
	}
	remote, err := h.newIMessageRemote(imessagewire.Config{Machine: want})
	if err != nil {
		h.logf("imessage connector: %v", err)
		return
	}
	// Atomic proc.Conn -> Remote (or a stale Remote -> a fresh Remote for a changed Mac) hand-off. The hub-tool
	// shadow check and Registry.Replace's validation run before the incumbent is dropped; the swap itself is one
	// registry lock, so readers never see the id missing or duplicated, and a rejected replacement leaves the
	// incumbent serving. Registry.Replace inherits the id's persisted off state; the deferred hold re-applies the
	// stored generic switch (the built-in enforces Hand to Persona inside its own Remote with the stored AI flag).
	if err := h.replaceConnector(remote); err != nil {
		h.logf("imessage connector: %v", err)
		return
	}
}

// imessageRollbackRestoresBuiltin reports whether removing the current imessage package connector is the
// package -> built-in rollback whose replacement is the module Remote: this build includes the iMessage module, the
// registry's imessage row is the compiled-in built-in (or absent), and a Mac is configured for the built-in path.
// removeExtensionConnector uses it to skip the ordinary Registry.Remove for that one transition, leaving the package
// connector in place until applyIMessage atomically Replace's it with the Remote. Every other imessage removal (an
// installed row still owns the id during a package restart, a build without the module, or no Mac configured) takes
// the normal remove path.
func (h *Manager) imessageRollbackRestoresBuiltin() bool {
	if imessageport.Factory(h.modules()) == nil {
		return false
	}
	if row := h.imessageRow(); row != nil && row.Record.Source != extension.SourceBuiltin {
		return false
	}
	return h.imessageMachine() != ""
}

// An enabled extension without a Mac is not running yet: its form is the next step, and the connector appears once
// one is picked. Do not turn hub.json's configured fallback into a setup failure. For an installed provider row the
// manager.json fallback does not count (imessageMachine gates it on the built-in row): the package's own settings
// own its Mac.
func (ps *extensions) imessageView(ctx context.Context, p *extension.Extension, v *ExtensionView) {
	if p.Record.ID != imessageExtensionID || !p.Record.Enabled || v.Status == extensionIncompatible || v.Status == host.StateError {
		return
	}
	if machines, _ := ps.h.imessageExtensionMachines(); len(machines) > 0 {
		return
	}
	if p.Record.Source == extension.SourceBuiltin && ps.h.cfg.IMessage.Configured() {
		return
	}
	v.Status, v.NeedsSetup = extensionNeedsSetup, append(v.NeedsSetup, i18n.T(ps.h.contextLang(ctx), "hub-imessage_extension.no_mac"))
}

// imessageOneMac refuses a second Mac for Messages with the one already on named: one Mac only (the same Apple ID's Macs
// hold the same messages, read twice they would come twice).
func (h *Manager) imessageOneMac(raw json.RawMessage) *extension.FieldError {
	var next struct {
		Machines []string `json:"machines"`
	}
	if json.Unmarshal(raw, &next) != nil || len(next.Machines) <= 1 {
		return nil
	}
	cur, _ := h.imessageExtensionMachines()
	other := next.Machines[0]
	for _, m := range next.Machines {
		if slices.Contains(cur, m) {
			other = m
			break
		}
	}
	name := other
	if m := h.localMachine(other); m != nil {
		name = m.name()
	}
	return &extension.FieldError{Path: "machines", Message: i18n.T(h.userLang(), "hub-imessage_extension.one_mac", i18n.Args{"name": name})}
}

var errNoIMessageMac = i18n.Err("hub-imessage_extension.no_mac")
