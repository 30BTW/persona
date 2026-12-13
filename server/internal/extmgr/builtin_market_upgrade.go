package extmgr

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/imessagewire"
)

// builtinMarketUpgrade checks the catalog offer and the final plan against the
// full installation, including contributions the owner has switched off.
func (h *Manager) builtinMarketUpgrade(rec extension.MarketRecord, entry *extension.MarketEntry) bool {
	if rec.ID == "" || !extension.IsOfficialMarket(rec.Spec) || !marketVerified(rec) || entry == nil || entry.Parsed == nil || entry.Replaces != "" {
		return false
	}
	m := entry.Parsed
	old := h.extensions.reg.SnapshotExact(m.ID)
	if old == nil || old.Full == nil || old.Full.ID != m.ID || old.Record.ID != m.ID || old.ReadOnly() {
		return false
	}
	// Built-ins may carry the host's version. Only after the first handoff do
	// both sides have a market data provider and comparable package versions.
	if old.Record.Source == extension.SourceBuiltin {
		if !h.extensions.reg.CanHandoffBuiltin(m.ID) {
			return false
		}
	} else {
		next := extension.Record{Origin: extension.MarketOrigin(rec.ID, m.ID), MarketKey: extension.Official.SigningKey, Version: m.Version}
		if !old.Record.VerifiedBuiltinPredecessor() || old.Record.Remote != nil || old.Full.Version != old.Record.Version ||
			!extension.NewerVersion(m.Version, old.Record.Version) || !next.AcceptsData(old.Record.DataProvider(), old.Record.Version) {
			return false
		}
	}
	if m.ID == imessagewire.ID && !archivedReaderHandoff(m, old.Record.Config) {
		return false
	}
	if old.Full.Runtime != nil && old.Full.Runtime.HTTP && (m.Runtime == nil || !m.Runtime.HTTP) {
		return false
	}
	if old.Full.Runtime.SpeaksRPC() && !m.Runtime.SpeaksRPC() {
		return false
	}
	if !coversNodeProgram(old.Full, m) {
		return false
	}
	needed := old.Full.Contributions()
	if len(needed) == 0 && old.Full.Runtime == nil && old.Full.NodeProgram() == nil {
		return false
	}
	for point, required := range needed {
		offered := m.Items(point)
		for _, id := range required {
			if !slices.Contains(offered, id) {
				return false
			}
		}
	}
	return !h.extensions.voiceStaysBuiltin(context.Background(), old) && !h.imessageStaysBuiltin(old)
}

func coversNodeProgram(old, next *extension.Manifest) bool {
	required := old.NodeProgram()
	if required == nil {
		return true
	}
	offered := next.NodeProgram()
	if offered == nil || required.Machines != offered.Machines || !slices.Equal(required.Systems(), offered.Systems()) ||
		required.HTTP && !offered.HTTP || required.SpeaksRPC() && !offered.SpeaksRPC() {
		return false
	}
	for platform := range required.Command.ByPlatform {
		if offered.Command.ByPlatform[platform] == "" {
			return false
		}
	}
	before, after := old.NodeMachines(), next.NodeMachines()
	return before != nil && after != nil && before.Items != nil && after.Items != nil &&
		reflect.DeepEqual(before.MinItems, after.MinItems) && reflect.DeepEqual(before.MaxItems, after.MaxItems) &&
		slices.Equal(slices.Sorted(slices.Values(before.Items.OS)), slices.Sorted(slices.Values(after.Items.OS)))
}

// builtinHandoffShape checks the host-owned shape without an installed manifest.
// Messages also uses it for inbox admission, independently of the upgrade path.
func builtinHandoffShape(id string, m *extension.Manifest) bool {
	if id != imessagewire.ID {
		return m.Runtime != nil && m.Runtime.HTTP
	}
	return m.ID == id && archivedReaderHandoff(m, nil)
}

func archivedReaderHandoff(manifest *extension.Manifest, saved json.RawMessage) bool {
	if !manifest.Runtime.SpeaksRPC() || manifest.Runtime.IsDeno() || manifest.Runtime.HTTP {
		return false
	}
	node := manifest.NodeProgram()
	if !node.SpeaksRPC() || node.HTTP || node.Machines != "machines" || !singleMachinePicker(manifest, "darwin", saved) {
		return false
	}
	if !localReaderPermissions(manifest) {
		return false
	}
	items := manifest.Connectors()
	if len(manifest.Contributes) != 1 || len(items) != 1 || items[0].ID != manifest.ID || items[0].SendsAsUser || len(items[0].ArchiveSources) != 0 {
		return false
	}
	return slices.Equal(slices.Sorted(slices.Values(items[0].Capabilities)), []string{"archive", "catalog", "events", "inbox", "machines", "status", "tools"}) &&
		slices.Equal(slices.Sorted(slices.Values(items[0].Kinds)), []string{"dm", "group"})
}

func localReaderPermissions(manifest *extension.Manifest) bool {
	allowed := extension.Permissions{Hub: []string{extension.ScopeMachinesRead}}
	node := manifest.Node
	return allowed.Covers(manifest.Permissions) && !manifest.Permissions.HubAPI && slices.Equal(manifest.Permissions.Hub, allowed.Hub) &&
		node.Permissions.Files && node.Permissions.MacOSPrivacy && len(node.Permissions.Network) == 0 && len(node.Secrets) == 0 &&
		len(manifest.Secrets) == 0 && len(manifest.Tools) == 0 && len(manifest.HostIntegrations) == 0 && manifest.Auth == nil
}

func singleMachinePicker(manifest *extension.Manifest, system string, saved json.RawMessage) bool {
	if !slices.Equal(manifest.Node.Systems(), []string{system}) {
		return false
	}
	schema, err := extension.ParseSchema(manifest.Configuration)
	if err != nil || schema == nil || len(schema.Fields) != 1 || schema.CheckSaved(saved) != nil {
		return false
	}
	field := schema.Fields[0]
	var defaults []string
	if len(field.Default) != 0 && (json.Unmarshal(field.Default, &defaults) != nil || len(defaults) != 0) {
		return false
	}
	return field.Name == manifest.Node.Machines && field.Type == "array" && field.Items != nil && field.Items.Format == "machine" &&
		slices.Equal(field.Items.OS, []string{system}) && field.MaxItems != nil && *field.MaxItems == 1 &&
		(field.MinItems == nil || *field.MinItems == 0) && !field.Required
}

// imessageTriageRulesExempt is the Registry.TriageRulesExempt policy for the Messages hand-off (#16271): only the
// imessage-shaped package that arrived from the market verified against the pinned official signing key may skip
// the generic triage_rules gate, because its inbox is admitted through the compiled-in Messages connector's own
// path. The manifest id and hand-off shape identify the slot but never prove the source: a dev directory, a browser
// upload, a remote plugin or a private-market package carrying the same id and shape is an ordinary inbox extension
// and must declare triage_rules like every other. Occupied/dormant slot identity is enforced separately by the
// hand-off and dormant-adoption checks (ErrIdentity), which this gate does not bypass.
func imessageTriageRulesExempt(m *extension.Manifest, source extension.Source, verifiedOfficial bool) bool {
	if m == nil || m.ID != imessagewire.ID || !builtinHandoffShape(imessagewire.ID, m) {
		return false
	}
	return source.Kind == "market" && verifiedOfficial
}

// imessageStaysBuiltin says whether the built-in Messages extension's effective reader Mac still comes from
// manager.json's imessage.machine, which the official package has no fallback for (#16271, T16271-8; Round-2
// data-safety finding). imessageMachine uses the row's picked Mac only while the row is enabled and has one; in
// every other built-in state (the row has no picked Mac, or the owner switched the row off even though a Mac is
// saved) it resolves manager.json's machine. The hand-off carries the row's config and its enabled switch into the
// successor, so offering the package when the effective reader depends on manager.json would drop that reader (the
// successor inherits the disabled switch and cannot read manager.json). The upgrade is withheld and the built-in
// keeps serving. Once the row is enabled with a picked Mac (the normal migrated state) the package's machines field
// carries it. A verified successor is past this choice; builtinMarketUpgrade only reaches this gate for the current
// built-in row.
func (h *Manager) imessageStaysBuiltin(old *extension.Extension) bool {
	if old == nil || old.Record.ID != imessagewire.ID || old.Record.Source != extension.SourceBuiltin {
		return false
	}
	im := h.cfg.IMessage
	if im == nil || !im.Configured() {
		return false
	}
	// Mirror imessageMachine's resolution: the row's own Mac is the effective reader Mac only when the row is
	// enabled and has a picked Mac. Otherwise the built-in reader falls back to manager.json and the package could
	// not carry that Mac over, so the hand-off must not be offered.
	rowMacOwnsReader := old.Record.Enabled && h.imessageRowPickedMac(old) != ""
	return !rowMacOwnsReader
}

// voiceStaysBuiltin says whether the built-in voice extension has something its official package cannot take over,
// so no upgrade is offered and the hub keeps the built-in (#16264): a quota gateway's or Volcengine Speech's upstream
// (#1229), which only the built-in is given (voiceSpec), or a computer to archive calls on, which the package's first
// version does not write. A
// verified successor is past that choice: upgrading it again is the package's own update.
func (ps *extensions) voiceStaysBuiltin(ctx context.Context, old *extension.Extension) bool {
	if !ps.isVoice(old) {
		return false
	}
	return ps.voiceGatewayState(ctx) != nil || ps.voiceVolcSpec(ctx, false) != nil || voiceArchiveSet(ps.reg.SavedConfig(old))
}
