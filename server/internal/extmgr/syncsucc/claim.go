package syncsucc

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connector/proc"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Rule is the generic declaration and owner rule for the one verified extension that may take
// over a capability and the reserved hub contributions that come with it. The composition root
// supplies the extension id and the reserved contribution ids; this package never names a
// platform id. The same rule serves the user sync connector and the bot channel.
type Rule struct {
	extID string
	// contribution maps an extension point ("connectors", "channel") to the reserved hub id.
	contribution map[string]string
	// capability maps an extension point to the capability whose saved owner governs it.
	capability map[string]string
}

// NewRule builds the rule for extID and the reserved ids its capabilities may claim.
func NewRule(extID string, contributions map[string]string, capabilities map[string]string) Rule {
	ids := make(map[string]string, len(contributions))
	for point, id := range contributions {
		ids[point] = id
	}
	caps := make(map[string]string, len(capabilities))
	for point, capability := range capabilities {
		caps[point] = capability
	}
	return Rule{extID: extID, contribution: ids, capability: caps}
}

// NewRuleFromDeclarations builds the rule from the composition root's declarations. It reads no
// platform ids itself.
func NewRuleFromDeclarations(decls []capabilitywire.SuccessorDecl) Rule {
	ids := make(map[string]string, len(decls))
	caps := make(map[string]string, len(decls))
	extID := ""
	for _, decl := range decls {
		if extID == "" {
			extID = string(decl.ExtensionID)
		}
		ids[decl.Point] = string(decl.ContributionID)
		caps[decl.Point] = decl.Capability
	}
	return NewRule(extID, ids, caps)
}

// CapabilityFor reports the capability whose owner governs a reserved contribution at point.
func (r Rule) CapabilityFor(point string) (string, bool) {
	c, ok := r.capability[point]
	return c, ok && c != ""
}

// IDFor reports the reserved contribution id the rule owns at point, if any.
func (r Rule) IDFor(point string) (string, bool) {
	id, ok := r.contribution[point]
	return id, ok && id != ""
}

// Matches reports whether id is the reserved contribution of point.
func (r Rule) Matches(point, id string) bool {
	reserved, ok := r.IDFor(point)
	return ok && id == reserved
}

// Claim reports whether package m, from source with the market's verifiedOfficial signature, may
// declare the reserved contribution id at point. Only the declared successor extension may claim
// it, and only a package compiled into Persona or signed by the official market is verified. A
// same-id package from a local directory, upload, remote socket, HTTPS download or a private
// market stays refused.
func (r Rule) Claim(point, id string, m *extension.Manifest, source extension.Source, official bool) bool {
	if !r.Matches(point, id) || m == nil || !VerifiedSource(source, official) {
		return false
	}
	return m.ID == r.extID
}

// VerifiedSource is the provenance rule for a successor package. The manifest id and the
// contribution id alone never prove the source.
func VerifiedSource(source extension.Source, official bool) bool {
	switch source.Kind {
	case extension.SourceBuiltin:
		return true
	case "market":
		return official
	default:
		return false
	}
}

// Holder reads the saved tenure of the capability that governs point. A build that declares no successor there has only
// the built-in provider.
func (r Rule) Holder(ctx context.Context, store any, point string) (capabilitywire.Tenure, error) {
	capability, ok := r.CapabilityFor(point)
	if !ok {
		return capabilitywire.FirstTenure(), nil
	}
	return SavedOwner(ctx, store, capability)
}

// SettingReader reads one setting. *db.DB implements it.
type SettingReader interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
}

// SettingWithHolder decodes the setting key into out and reads the saved tenure of the capability that governs point, in
// one statement: a slow or failed read is the setting's own, never a second thing that can fail after it. A store without
// owners, or a build without a successor there, has only the setting and the built-in.
func (r Rule) SettingWithHolder(ctx context.Context, store SettingReader, point, key string, out any) (capabilitywire.Tenure, error) {
	st, ok := store.(interface {
		SettingWithTenure(ctx context.Context, key, capability string, out any) (capabilitywire.Tenure, error)
	})
	if capability, declared := r.CapabilityFor(point); ok && declared {
		return st.SettingWithTenure(ctx, key, capability, out)
	}
	_, err := store.Setting(ctx, key, out)
	return capabilitywire.FirstTenure(), err
}

// Switch makes to the owner of the capability that governs point after held, and answers the new tenure.
func (r Rule) Switch(ctx context.Context, store any, point string, held capabilitywire.Tenure, to capabilitywire.Owner) (capabilitywire.Tenure, error) {
	st, ok := store.(interface {
		ChangeCapabilityOwner(context.Context, string, capabilitywire.Tenure, capabilitywire.Owner, capabilitywire.SuccessorID, func(pgx.Tx) error) (capabilitywire.Tenure, error)
	})
	capability, declared := r.CapabilityFor(point)
	if !ok || !declared {
		return held, capabilitywire.ErrNotOwner
	}
	var extension capabilitywire.SuccessorID
	if to == capabilitywire.OwnerExtension {
		extension = capabilitywire.SuccessorID(r.extID)
	}
	return st.ChangeCapabilityOwner(ctx, capability, held, to, extension, func(pgx.Tx) error { return nil })
}

// Owns reports whether extID may currently serve the reserved contribution id at point under the
// saved owner and the verified registry package. Ordinary (non-reserved) ids always pass. An owner
// that cannot be read is an error, not a no: the caller decides whether to ask again or do without.
func Owns(ctx context.Context, store any, rule Rule, point, id, extID string, reg *extension.Registry) (bool, error) {
	if !rule.Matches(point, id) {
		return true, nil
	}
	tenure, err := rule.Holder(ctx, store, point)
	if err != nil {
		return false, err
	}
	return rule.MayRegister(point, id, extID, tenure, reg), nil
}

// MayRegister decides whether the contribution may be added right now: ordinary ids follow the
// ordinary rules; the reserved successor contribution is added only when the saved tenure names
// this exact extension as its owner and its local, verified package is installed. A record that
// only attaches an external program (Record.Remote set) is never the host-managed successor.
func (r Rule) MayRegister(point, id, extID string, held capabilitywire.Tenure, reg *extension.Registry) bool {
	if !r.Matches(point, id) {
		return true
	}
	if extID != r.extID || held.Owner != capabilitywire.OwnerExtension ||
		held.Extension != capabilitywire.SuccessorID(extID) || reg == nil {
		return false
	}
	p := reg.SnapshotExact(extID)
	if p == nil || p.Record.Remote != nil {
		return false
	}
	source, official := extension.ProvenanceOf(p)
	return ExtensionProvides(string(held.Owner), true, VerifiedSource(source, official))
}

// ExtensionProvides is the one owner rule for a successor contribution: the extension side
// provides it only while the saved owner is the extension and its package is verified. In every
// other state the hub side provides it, so the two never provide at once.
func ExtensionProvides(owner string, extMatch, verified bool) bool {
	return extMatch && verified && owner == "extension"
}

// MayRemove is the registry's removal callback. The extension that has any capability stays,
// because only its storage or running process may hold what the way back copies. saved reads every
// declared capability's tenure; when it cannot, no extension may go: what an extension may do now is
// no evidence, because an upgrade or a rollback can take the grant away and leave the records.
func MayRemove(saved func(context.Context) ([]capabilitywire.Tenure, error)) func(ctx context.Context, rec extension.Record) error {
	return func(ctx context.Context, rec extension.Record) error {
		states, err := saved(ctx)
		switch {
		case err != nil:
			return i18n.Err("hub-extension_uninstall.owner_unknown", i18n.Args{"id": rec.ID})
		}
		for _, state := range states {
			switch {
			case state.Owner == capabilitywire.OwnerExtension && state.Extension == "":
				return i18n.Err("hub-extension_uninstall.owner_unknown", i18n.Args{"id": rec.ID})
			case state.Owner == capabilitywire.OwnerExtension && state.Extension == capabilitywire.SuccessorID(rec.ID):
				return i18n.Err("hub-extension_uninstall.hand_back_first", i18n.Args{"id": rec.ID})
			}
		}
		return nil
	}
}

// KeepHubConnector reports that teardown must not remove the hub's own connector because the
// extension never took it: the current connector is not a process connector.
func (r Rule) KeepHubConnector(point, id string, current connector.Connector) bool {
	if !r.Matches(point, id) || current == nil {
		return false
	}
	_, isProcess := current.(*proc.Conn)
	return !isProcess
}

// HostClaim is the registry's reserved-contribution callback: host-managed tool names keep the
// composition's offer seam, and each declared successor contribution goes through its verified
// rule.
func (r Rule) HostClaim(toolOwner func(extensionID, toolID string) bool) func(m *extension.Manifest, source extension.Source, official bool, point, id string) bool {
	return func(m *extension.Manifest, source extension.Source, official bool, point, id string) bool {
		switch point {
		case "mcp_tools":
			return toolOwner != nil && toolOwner(m.ID, id)
		case "connectors", "channel":
			return r.Claim(point, id, m, source, official)
		default:
			return false
		}
	}
}
