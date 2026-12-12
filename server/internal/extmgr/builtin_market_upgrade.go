package extmgr

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/imessagewire"
)

// builtinMarketUpgrade is the owner-visible choice to move a registered built-in
// to its package. A catalog cannot opt a built-in in, or switch the stable
// references (speech, transcription, voice) existing recordings and client
// settings use.
func (h *Manager) builtinMarketUpgrade(rec extension.MarketRecord, entry *extension.MarketEntry) bool {
	if !extension.IsOfficialMarket(rec.Spec) || !marketVerified(rec) || entry.Parsed == nil || entry.Replaces != "" {
		return false
	}
	m := entry.Parsed
	old := h.extensions.reg.SnapshotExact(m.ID)
	if old == nil || old.Full == nil ||
		!(h.extensions.reg.CanHandoffBuiltin(m.ID) || old.Record.VerifiedBuiltinPredecessor()) {
		return false
	}
	if m.ID != imessagewire.ID && old.Full.Runtime.SpeaksRPC() && !old.Full.Runtime.HTTP {
		if !m.Runtime.SpeaksRPC() {
			return false
		}
	} else if !builtinHandoffShape(old.Record.ID, m) {
		return false
	}
	// Resolve from the installed manifest so a verified successor can still be
	// upgraded on a later build that no longer compiles in the module. Every point
	// the built-in serves must be served by the package under the same ids; one
	// the package adds (voice's events subscription) is its own and agreed to in
	// the preview like any added permission.
	needed := old.Full.Contributions()
	if len(needed) == 0 {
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

// builtinHandoffShape is the host-owned per-id shape a catalog package must have to take a registered built-in's
// hand-off (the shape gate of builtinMarketUpgrade, #16271 T16271-8). For every id but imessage the rule is today's:
// a hub runtime that serves HTTP, so the volc and voice upgrades are unchanged. The official imessage package has the
// cutover shape: a non-deno runtime that speaks the extension protocol (its hub connector program), and a darwin-only
// node reader without node HTTP whose node.machines field names the configuration property machines and whose
// configuration declares no property beyond machines. The node-side start applies the same id table and scope.
func builtinHandoffShape(id string, m *extension.Manifest) bool {
	if id != imessagewire.ID {
		return m.Runtime != nil && m.Runtime.HTTP
	}
	if m.Runtime == nil || !m.Runtime.SpeaksRPC() || m.Runtime.IsDeno() {
		return false
	}
	node := m.NodeProgram()
	if node == nil || node.Machines != "machines" || node.HTTP || !slices.Equal(node.Systems(), []string{"darwin"}) {
		return false
	}
	schema, err := extension.ParseSchema(m.Configuration)
	if err != nil || schema == nil {
		return false
	}
	for _, field := range schema.Fields {
		if field.Name != "machines" {
			return false
		}
	}
	return true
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
	var cfg struct {
		Machines []string `json:"machines"`
	}
	_ = json.Unmarshal(old.Record.Config, &cfg)
	// Mirror imessageMachine's resolution: the row's own Mac is the effective reader Mac only when the row is
	// enabled and has a picked Mac. Otherwise the built-in reader falls back to manager.json and the package could
	// not carry that Mac over, so the hand-off must not be offered.
	rowMacOwnsReader := old.Record.Enabled && len(cfg.Machines) > 0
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
