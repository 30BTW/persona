//go:build !persona_without_proposal_brief && !persona_core_only

package all

import (
	proposalbrief "github.com/nwverse/persona/server/extensions/proposal-brief"
	"github.com/nwverse/persona/server/internal/builtinext"
)

// proposal-brief is a transitional built-in standard extension for the
// domain-neutral outbound hook (Tracking #34534, PR-3). It ships in-tree so the
// document-surface shadow parity migration can run against a real provider
// before the same-ID hand-off to the official extension repository. It is off
// by default: it only answers outbound.prepare/outbound.observe, the host runs
// it in shadow mode, and it never changes the authoritative document path.
//
// Its annotation-code-to-card-hint binding and its model purpose are declared
// in the extension's own manifest (contributes.outbound[].annotation_hints and
// the models permission); Core discovers both from the effective manifest and
// never names the extension id here.
func init() {
	builtinext.RegisterStandard(builtinext.StandardExtension{
		Module: "proposal-brief", Subcommand: "proposal-brief",
		Summary:     "Run the proposal brief reference extension",
		Manifest:    proposalbrief.Manifest,
		Run:         proposalbrief.Run,
		AutoHandoff: true,
	})
}
