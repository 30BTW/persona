package syncsucc

import (
	"context"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connector/proc"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Rule is the generic declaration and owner rule for one successor connector. The composition root supplies the
// extension and connector ids from its module declaration; this package never names a Lark id.
type Rule struct {
	extID       string
	connectorID string
}

// NewRule builds the rule for the declared successor extension and hub connector.
func NewRule(extID, connectorID string) Rule {
	return Rule{extID: extID, connectorID: connectorID}
}

// Matches reports whether id is the declared successor connector.
func (r Rule) Matches(id string) bool { return r.connectorID != "" && id == r.connectorID }

// Claim reports whether package m, from source with the market's verifiedOfficial signature, may declare connectorID
// as a reserved hub connector. Only the declared successor extension may claim it, and only a package compiled into
// Persona or signed by the official market is verified. A same-id package from a local directory, upload, remote
// socket, HTTPS download or private market stays refused.
func (r Rule) Claim(m *extension.Manifest, source extension.Source, official bool, connectorID string) bool {
	if !r.Matches(connectorID) || m == nil || !VerifiedSource(source, official) {
		return false
	}
	return m.ID == r.extID
}

// VerifiedSource is the provenance rule for a successor package. The manifest id and the connector id alone never
// prove the source.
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

// MayRegister decides whether the extension connector may be added right now: non-successor ids follow the ordinary
// rules; the successor connector is added only when the saved owner is the extension and its package is verified.
// owner is the saved capability owner ("builtin" or "extension").
func (r Rule) MayRegister(connectorID, extID, owner string, reg *extension.Registry) bool {
	if !r.Matches(connectorID) {
		return true
	}
	if extID != r.extID || reg == nil {
		return false
	}
	p := reg.SnapshotExact(extID)
	if p == nil {
		return false
	}
	source, official := extension.ProvenanceOf(p)
	return ExtensionProvidesConnector(owner, true, VerifiedSource(source, official))
}

// ExtensionProvidesConnector is the one owner rule for a successor connector: the extension side provides it only
// while the saved owner is the extension and its package is verified. In every other state the hub side provides it,
// so the two never provide at once.
func ExtensionProvidesConnector(owner string, extMatch, verified bool) bool {
	return extMatch && verified && owner == "extension"
}

// MayRemove is the registry's removal callback: the declared successor stays while it has the capability, because only
// its storage holds what the way back copies. An owner that cannot be read keeps it too. Any other extension may go.
func (r Rule) MayRemove(savedOwner func(context.Context) (string, error)) func(ctx context.Context, id string) error {
	return func(ctx context.Context, id string) error {
		if r.extID == "" || id != r.extID {
			return nil
		}
		owner, err := savedOwner(ctx)
		if err != nil {
			return i18n.Err("hub-extension_uninstall.owner_unknown", i18n.Args{"id": id})
		}
		if owner != "builtin" {
			return i18n.Err("hub-extension_uninstall.hand_back_first", i18n.Args{"id": id})
		}
		return nil
	}
}

// KeepHubConnector reports that teardown must not remove the hub's own connector because the extension never took
// it: the current connector is not a process connector.
func (r Rule) KeepHubConnector(connectorID string, current connector.Connector) bool {
	if !r.Matches(connectorID) || current == nil {
		return false
	}
	_, isProcess := current.(*proc.Conn)
	return !isProcess
}

// HostClaim is the registry's reserved-contribution callback: host-managed tool names keep the composition's offer
// seam, and the declared connector goes through the verified-successor rule.
func (r Rule) HostClaim(toolOwner func(extensionID, toolID string) bool) func(m *extension.Manifest, source extension.Source, official bool, point, id string) bool {
	return func(m *extension.Manifest, source extension.Source, official bool, point, id string) bool {
		switch point {
		case "mcp_tools":
			return toolOwner != nil && toolOwner(m.ID, id)
		case "connectors":
			return r.Claim(m, source, official, id)
		default:
			return false
		}
	}
}
