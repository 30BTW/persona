package node

import (
	"github.com/nwverse/persona/server/internal/proto"
	"strings"
)

// codexCapability is the closed capability level set mapped to Codex sandbox
// and approval settings, aligned with the unified capability table:
//   - readonly:  readOnly + networkAccess: true + approval never
//   - workspace: workspaceWrite + approval on-request
//   - full:      danger-full-access + approval never
//
// Keeping this table self-contained in one place avoids scattered mode branches
// and provides a clean boundary for the full runtime capability_map.
type codexCapability struct {
	name string
}

var (
	codexCapReadOnly  = codexCapability{name: "readonly"}
	codexCapWorkspace = codexCapability{name: "workspace"}
	codexCapFull      = codexCapability{name: "full"}
)

const (
	// Codex CLI `--sandbox read-only` forces networkAccess=false and overrides
	// `default_permissions`. Passing `-c sandbox_mode="read-only"` alongside a
	// `:read-only` permissions profile with `network.enabled=true` enables
	// loopback reporting and HTTPS reads from turn 1 while keeping disk writes
	// kernel-denied (and failing closed to read-only on older Codex builds).
	codexReadOnlyNetworkProfile = "persona_readonly_network"
	codexReadOnlySandboxConfig  = `sandbox_mode="read-only"`
	codexReadOnlyDefaultPermCfg = `default_permissions="` + codexReadOnlyNetworkProfile + `"`
	codexReadOnlyExtendsCfg     = `permissions.` + codexReadOnlyNetworkProfile + `.extends=":read-only"`
	codexReadOnlyNetworkCfg     = `permissions.` + codexReadOnlyNetworkProfile + `.network.enabled=true`
)

type codexCapabilitySpec struct {
	approval      string
	threadSandbox string
	turnType      string
	networkAccess bool
	writableRoots bool
}

var codexCapabilityTable = map[codexCapability]codexCapabilitySpec{
	codexCapReadOnly: {
		approval:      "never",
		threadSandbox: "read-only",
		turnType:      "readOnly",
		networkAccess: true,
	},
	codexCapWorkspace: {
		approval:      "on-request",
		threadSandbox: "workspace-write",
		turnType:      "workspaceWrite",
		networkAccess: false,
		writableRoots: true,
	},
	codexCapFull: {
		approval:      "never",
		threadSandbox: "danger-full-access",
		turnType:      "dangerFullAccess",
	},
}

// codexLegacyWorkspaceSpec preserves the existing untrusted/network-open
// workspace-write semantics for legacy "default" and "acceptEdits" modes while
// unified capability levels route through codexCapabilityTable.
var codexLegacyWorkspaceSpec = codexCapabilitySpec{
	approval:      "untrusted",
	threadSandbox: "workspace-write",
	turnType:      "workspaceWrite",
	networkAccess: true,
	writableRoots: true,
}

func codexCapabilitySpecFor(level codexCapability) codexCapabilitySpec {
	if spec, ok := codexCapabilityTable[level]; ok {
		return spec
	}
	return codexCapabilityTable[codexCapReadOnly]
}

// codexCapabilityOfMode classifies a unified capability level or legacy
// permission_mode string into its Codex capability level.
func codexCapabilityOfMode(mode string) (codexCapability, bool) {
	switch mode {
	case codexCapReadOnly.name, "read-only", proto.ModePlan:
		return codexCapReadOnly, true
	case codexCapWorkspace.name, "auto", proto.ModeDefault, "acceptEdits":
		return codexCapWorkspace, true
	case codexCapFull.name, proto.ModeBypass:
		return codexCapFull, true
	default:
		return codexCapability{}, false
	}
}

// codexModeIsReadOnly reports whether mode maps to the Codex readonly capability.
func codexModeIsReadOnly(mode string) bool {
	level, ok := codexCapabilityOfMode(mode)
	return ok && level == codexCapReadOnly
}

// codexPolicySpec resolves a unified capability level or legacy permission mode
// to its Codex thread/turn sandbox and approval specification.
func codexPolicySpec(mode string) codexCapabilitySpec {
	switch mode {
	case codexCapReadOnly.name, "read-only", proto.ModePlan:
		return codexCapabilitySpecFor(codexCapReadOnly)
	case codexCapWorkspace.name, "auto":
		return codexCapabilitySpecFor(codexCapWorkspace)
	case codexCapFull.name, proto.ModeBypass:
		return codexCapabilitySpecFor(codexCapFull)
	default:
		return codexLegacyWorkspaceSpec
	}
}

// sandboxPolicy builds the Codex app-server turn/start sandboxPolicy payload.
// Read-only turns never carry writableRoots, even if memDir is provided.
func (s codexCapabilitySpec) sandboxPolicy(memDir string) map[string]any {
	switch s.turnType {
	case "readOnly":
		return map[string]any{"type": "readOnly", "networkAccess": s.networkAccess}
	case "dangerFullAccess":
		return map[string]any{"type": "dangerFullAccess"}
	default:
		roots := []string{}
		if s.writableRoots && memDir != "" {
			roots = append(roots, memDir)
		}
		return map[string]any{
			"type":                "workspaceWrite",
			"writableRoots":       roots,
			"networkAccess":       s.networkAccess,
			"excludeTmpdirEnvVar": false,
			"excludeSlashTmp":     false,
		}
	}
}

// cliReadOnlyArgs returns the Codex CLI flags enforcing the mapped sandbox and
// approval policy on terminal launches. For networked read-only turns, passing
// `-c sandbox_mode="read-only"` with the `:read-only` permissions profile and
// `network.enabled=true` (instead of `--sandbox read-only`, which overrides
// `default_permissions` and disables network access) enforces kernel-denied
// disk writes with loopback reporting and HTTPS reads from turn 1.
func (s codexCapabilitySpec) cliReadOnlyArgs() []string {
	if s.turnType == "readOnly" && s.networkAccess {
		return []string{
			"-c", codexReadOnlySandboxConfig,
			"-c", codexReadOnlyDefaultPermCfg,
			"-c", codexReadOnlyExtendsCfg,
			"-c", codexReadOnlyNetworkCfg,
			"--ask-for-approval", s.approval,
		}
	}
	return []string{"--sandbox", s.threadSandbox, "--ask-for-approval", s.approval}
}

const codexReadOnlyNetworkConfigAllBits uint8 = 1<<0 | 1<<1 | 1<<2 | 1<<3

// codexReadOnlyNetworkConfigBit identifies one of the exact `-c` overrides
// emitted by cliReadOnlyArgs for networked read-only starts.
func codexReadOnlyNetworkConfigBit(raw string) uint8 {
	switch raw {
	case codexReadOnlySandboxConfig:
		return 1 << 0
	case codexReadOnlyDefaultPermCfg:
		return 1 << 1
	case codexReadOnlyExtendsCfg:
		return 1 << 2
	case codexReadOnlyNetworkCfg:
		return 1 << 3
	default:
		return 0
	}
}

// codexHasReadOnlyNetworkArgs recognizes the complete CLI profile while allowing
// independent model/effort overrides. Permission selectors or conflicting
// permission overrides cannot be mistaken for that profile.
func codexHasReadOnlyNetworkArgs(argv []string) bool {
	var profile uint8
	for i := 1; i < len(argv); i++ {
		arg := argv[i]
		if arg == "--" {
			break
		}
		if !strings.HasPrefix(arg, "-") {
			continue
		}
		flag, value, attached := strings.Cut(arg, "=")
		if !strings.HasPrefix(arg, "--") && len(arg) > 2 {
			flag, value, attached = arg[:2], arg[2:], true
			value = strings.TrimPrefix(value, "=")
		}
		if !attached && (codexValueFlags[flag] || flag == "-P" || flag == "--permissions" || flag == "--permissions-profile") {
			if i+1 >= len(argv) {
				return false
			}
			i++
			value = argv[i]
		}
		switch flag {
		case "-c", "--config":
			if bit := codexReadOnlyNetworkConfigBit(value); bit != 0 {
				profile |= bit
				continue
			}
			key, _, _ := strings.Cut(value, "=")
			key = strings.Trim(key, " \t\"'")
			key = strings.ReplaceAll(strings.ReplaceAll(key, " ", ""), "\t", "")
			if key == "sandbox_mode" || key == "default_permissions" || key == "permissions" || strings.HasPrefix(key, "permissions.") {
				return false
			}
		case "-s", "--sandbox", "--full-auto", "--yolo", "--dangerously-bypass-approvals-and-sandbox", "--add-dir", "--remote":
			return false
		case "-P", "--permissions", "--permissions-profile":
			if value != codexReadOnlyNetworkProfile {
				return false
			}
		}
	}
	return profile == codexReadOnlyNetworkConfigAllBits
}

// codexStartHasReadOnlyNetworkConfig reports whether thread/start params carry
// Persona's networked read-only permissions profile in params["config"].
func codexStartHasReadOnlyNetworkConfig(params map[string]any) bool {
	cfg, _ := params["config"].(map[string]any)
	if cfg == nil {
		return false
	}
	mode, _ := cfg["sandbox_mode"].(string)
	defPerm, _ := cfg["default_permissions"].(string)
	return mode == "read-only" && defPerm == codexReadOnlyNetworkProfile
}
