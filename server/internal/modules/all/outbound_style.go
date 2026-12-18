//go:build !persona_without_outbound_style && !persona_core_only

package all

import (
	outboundstyle "github.com/nwverse/persona/server/extensions/outbound-style"
	"github.com/nwverse/persona/server/internal/assistant/outboundcomposeadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/builtinext"
)

// outbound-style is a transitional built-in standard extension for the
// domain-neutral outbound hook (Tracking #34534, PR-3). It ships in-tree so the
// message-surface shadow parity migration can run against a real provider
// before the same-ID hand-off to the official extension repository. It is off
// by default: it only answers outbound.prepare/outbound.observe, the host runs
// it in shadow mode, and it never changes the authoritative send path.
func init() {
	// Composition-root wiring: tell the Core mode bridge which extension model
	// purpose owns the message domain. Core stays module-name-free.
	outboundcomposeadapt.RegisterModeBridgeTarget(
		"outbound-style",
		outboundcomposeadapt.ModeBridgeDomainCompose,
		assistantwire.ExtensionPurposePrefix+"outbound-style",
	)
	builtinext.RegisterStandard(builtinext.StandardExtension{
		Module: "outbound-style", Subcommand: "outbound-style",
		Summary:  "Run the outbound style reference extension",
		Manifest: outboundstyle.Manifest,
		Run:      outboundstyle.Run,
	})
}
