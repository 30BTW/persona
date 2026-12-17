// Package builtin holds the read-only DriverDescriptor table for the four
// agent families Persona ships in core: Claude Code, Codex, Antigravity (agy)
// and TRAE CLI (traex). It is the first converged fact source for the
// presentation, vocabulary and affordance facts previously duplicated across
// proto, assistant/models and assistant/dispatchcap.
//
// The table is data only: it imports the agentexec contract and proto wire
// vocabulary, and never imports an assistant, node or nodecmd package. The
// control-plane consistency tests that compare this table with the legacy
// reference tables live under assistant/models (the control plane may compare
// against this contract; the contract never reaches back into it).
//
//persona:layer contract
package builtin

import (
	"fmt"
	"slices"

	"github.com/nwverse/persona/server/internal/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
)

// DescriptorVersion is the schema version every built-in descriptor carries.
const DescriptorVersion = agentexec.DescriptorVersion

// Canonical family ids.
const (
	FamilyClaude = agentexec.FamilyClaude
	FamilyCodex  = agentexec.FamilyCodex
	FamilyAGY    = agentexec.FamilyAgy
	FamilyTraex  = agentexec.FamilyTraex
)

// cloneModes returns a fresh copy so callers cannot mutate the shared table.
func cloneModes(in []string) []string { return slices.Clone(in) }

// Claude is the Claude Code descriptor. Facts: proto.PermissionModes and
// proto.EffortLevels, ValidModelRunEffort's default branch (auto accepted),
// BuiltinRuntimeCaps claude row and the dispatchcap "claude" profile.
var Claude = agentexec.DriverDescriptor{
	Version: DescriptorVersion,
	Identity: agentexec.Identity{
		Family:   FamilyClaude,
		Protocol: agentexec.ProtocolCLI,
	},
	Presentation: agentexec.Presentation{
		DisplayName: "Claude Code",
		Aliases:     []string{"claude-code", "claudecode"},
		Icon:        agentexec.IconRef{Kind: agentexec.IconKindBuiltin, Key: "claude"},
	},
	Vocabulary: agentexec.Vocabulary{
		PermissionModes: cloneModes(proto.PermissionModes),
		EffortLevels:    cloneModes(proto.EffortLevels),
		AllowAutoEffort: true,
	},
	Uses: agentexec.Uses{
		InteractiveSession: true,
		HostedAssistant:    true,
		ModelInvocation:    true,
		ModelDiscovery:     true,
		HealthProbe:        true,
		TerminalPane:       true,
		ResumeSession:      true,
	},
	Dispatch: agentexec.DispatchCapabilities{
		NativeInbox:  true,
		NativeReview: true,
		Headless:     true,
	},
	Runtime: agentexec.RuntimeProfile{
		WireProtocols:       []proto.WireProtocol{proto.ProtocolAnthropicMessages},
		EffortVia:           proto.EffortCLIFlag,
		LiveSwitch:          []string{"model", "effort"},
		ResumeAcrossChannel: true,
		ModelFamilies:       []string{"claude"},
		Managed:             true,
	},
	Behaviors: agentexec.SessionBehaviors{
		RunHere:         true,
		History:         true,
		Assistant:       true,
		ModelRun:        true,
		ModelCatalog:    true,
		TranscriptKinds: []agentexec.TranscriptKind{agentexec.TranscriptClaudeJSONL},
	},
	Takeover: agentexec.TakeoverCapability{Supported: true, Kind: agentexec.TakeoverClaude},
}

// Codex is the Codex descriptor. Facts: proto.PermissionModes,
// proto.CodexEffortLevels plus the accepted "auto", BuiltinRuntimeCaps codex
// row and the dispatchcap "codex" profile.
var Codex = agentexec.DriverDescriptor{
	Version: DescriptorVersion,
	Identity: agentexec.Identity{
		Family:   FamilyCodex,
		Protocol: agentexec.ProtocolAppServer,
	},
	Presentation: agentexec.Presentation{
		DisplayName: "Codex",
		Aliases:     []string{"codex-cli", "codexcli"},
		Icon:        agentexec.IconRef{Kind: agentexec.IconKindBuiltin, Key: "codex"},
	},
	Vocabulary: agentexec.Vocabulary{
		PermissionModes: cloneModes(proto.PermissionModes),
		EffortLevels:    cloneModes(proto.CodexEffortLevels),
		AllowAutoEffort: true,
	},
	Uses: agentexec.Uses{
		InteractiveSession: true,
		HostedAssistant:    true,
		ModelInvocation:    true,
		ModelDiscovery:     true,
		HealthProbe:        true,
		TerminalPane:       true,
		ResumeSession:      true,
	},
	Dispatch: agentexec.DispatchCapabilities{
		NativeInbox:  true,
		NativeReview: true,
		Headless:     true,
	},
	Runtime: agentexec.RuntimeProfile{
		WireProtocols:       []proto.WireProtocol{proto.ProtocolOpenAIResponses},
		EffortVia:           proto.EffortCLIFlag,
		LiveSwitch:          []string{"model", "effort"},
		ResumeAcrossChannel: true,
		ModelFamilies:       []string{"gpt"},
		Managed:             true,
	},
	Behaviors: agentexec.SessionBehaviors{
		FirstMessageDirectStart: true, // Launcher.PromptOptional for Codex
		RunHere:                 true,
		History:                 true,
		Assistant:               true,
		ModelRun:                true,
		ModelCatalog:            true,
		TranscriptKinds: []agentexec.TranscriptKind{
			agentexec.TranscriptCodexRollout,
			agentexec.TranscriptCodexSQLite,
		},
	},
	Takeover: agentexec.TakeoverCapability{Supported: true, Kind: agentexec.TakeoverCodex},
}

// AGY is the Antigravity descriptor. Facts: proto.PermissionModes and
// proto.EffortLevels (no "auto" in ValidModelRunEffort's agy branch), the
// BuiltinRuntimeCaps agy row, and the dispatchcap "agy" profile including the
// companion/needs-assistant bits and the narrower inbox mode set.
var AGY = agentexec.DriverDescriptor{
	Version: DescriptorVersion,
	Identity: agentexec.Identity{
		Family:   FamilyAGY,
		Protocol: agentexec.ProtocolACP,
	},
	Presentation: agentexec.Presentation{
		DisplayName: "Antigravity",
		Aliases:     []string{"antigravity"},
		Icon:        agentexec.IconRef{Kind: agentexec.IconKindBuiltin, Key: "agy"},
	},
	Vocabulary: agentexec.Vocabulary{
		PermissionModes: cloneModes(proto.PermissionModes),
		EffortLevels:    cloneModes(proto.EffortLevels),
		AllowAutoEffort: false,
		// dispatchcap agy inboxModes: default, acceptEdits, bypassPermissions.
		InboxPermissionModes: []string{proto.ModeDefault, "acceptEdits", proto.ModeBypass},
	},
	Uses: agentexec.Uses{
		InteractiveSession: true,
		HostedAssistant:    true,
		ModelInvocation:    true,
		ModelDiscovery:     true,
		HealthProbe:        true,
		TerminalPane:       true,
		ResumeSession:      true,
	},
	Dispatch: agentexec.DispatchCapabilities{
		Companion:             true,
		Headless:              true,
		NeedsAssistantBackend: true,
	},
	Runtime: agentexec.RuntimeProfile{
		WireProtocols:       []proto.WireProtocol{proto.ProtocolGeminiNative},
		EffortVia:           proto.EffortACPConfig,
		LiveSwitch:          []string{"model"},
		ResumeAcrossChannel: true,
		ModelFamilies:       []string{"gemini"},
		Managed:             true,
	},
	Behaviors: agentexec.SessionBehaviors{
		History:         true,
		Assistant:       true,
		ModelRun:        true,
		ModelCatalog:    true,
		TranscriptKinds: []agentexec.TranscriptKind{agentexec.TranscriptAgyJSON},
	},
}

// TraeX is the TRAE CLI descriptor. It is a Codex-compatible CLI with its own
// home and rollout store. Facts: ValidModelRunEffort's traex branch uses
// proto.CodexEffortLevels without "auto"; the dispatchcap "traex" profile
// refuses start permission modes but accepts the full Persona mode set on the
// chat/app-server surface, reports native inbox and chat modes. The hub and
// node already brand it "TRAE CLI"; AgentDisplayName gains the matching row in
// this slice so the golden table is value-equal.
var TraeX = agentexec.DriverDescriptor{
	Version: DescriptorVersion,
	Identity: agentexec.Identity{
		Family:   FamilyTraex,
		Protocol: agentexec.ProtocolCLI,
	},
	Presentation: agentexec.Presentation{
		DisplayName: "TRAE CLI",
		// Observed spellings in the node's program recognition and voice target.
		Aliases: []string{"traecli", "trae-cli", "trae_cli"},
		Icon:    agentexec.IconRef{Kind: agentexec.IconKindBuiltin, Key: "traex"},
	},
	Vocabulary: agentexec.Vocabulary{
		// The terminal start takes no permission mode (dispatchcap refuseMode).
		PermissionModes:             nil,
		RefusesStartPermissionModes: true,
		ChatPermissionModes:         cloneModes(proto.PermissionModes),
		EffortLevels:                cloneModes(proto.CodexEffortLevels),
		AllowAutoEffort:             false,
	},
	Uses: agentexec.Uses{
		InteractiveSession: true,
		HostedAssistant:    true,
		ModelInvocation:    true,
		ModelDiscovery:     true,
		HealthProbe:        true,
		TerminalPane:       true,
		ResumeSession:      true,
	},
	Dispatch: agentexec.DispatchCapabilities{
		NativeInbox: true,
		ChatModes:   true,
	},
	Behaviors: agentexec.SessionBehaviors{
		History:         true,
		Assistant:       true,
		ModelRun:        true,
		ModelCatalog:    true,
		TranscriptKinds: []agentexec.TranscriptKind{agentexec.TranscriptCodexRollout},
	},
}

// Descriptors returns the four built-in descriptors in canonical family
// order. The returned slice and its backing arrays are fresh per call; the
// package-level vars remain the read-only definitions.
func Descriptors() []agentexec.DriverDescriptor {
	return []agentexec.DriverDescriptor{
		Claude,
		Codex,
		AGY,
		TraeX,
	}
}

// Register adds every built-in descriptor to r's Descriptors table under its
// canonical family/preferred protocol key. Registration is assembly-time and
// fails on a duplicate key, matching the other registry tables.
func Register(r *agentexec.Registry) error {
	if r == nil {
		return fmt.Errorf("builtin: cannot register descriptors into a nil registry")
	}
	for _, d := range Descriptors() {
		key := agentexec.AdapterKey{Family: d.Identity.Family, Protocol: d.Identity.Protocol}
		if err := r.Descriptors.Register(key, d); err != nil {
			return err
		}
	}
	return nil
}
