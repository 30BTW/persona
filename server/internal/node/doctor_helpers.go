package node

import (
	"context"
	"io"

	"github.com/nwverse/persona/server/internal/claudeplugin"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/localext/program"
	"github.com/nwverse/persona/server/internal/node/machineops/doctor"
	"github.com/nwverse/persona/server/internal/proto"
)

// The node root keeps the unexported helpers still referenced by baseline-pinned
// or out-of-slice root tests and neighboring wiring. Implementations live in
// machineops/doctor.

func shorten(s string, n int) string { return doctor.Shorten(s, n) }

func checkGenerated(opts DoctorOptions) []DoctorCheck {
	ensureDoctorPorts(&opts)
	return doctor.CheckGenerated(opts)
}

func checkAgentSandbox(dir string) DoctorCheck {
	return doctor.CheckAgentSandbox(dir, i18n.Default, agentSandboxOn, agentSandboxProbe, sandboxStatusPort)
}

func extensionHookOwner(dataDir, programPath string) string {
	return doctor.ExtensionHookOwner(dataDir, programPath, program.Owns)
}

func checkGlobalPermissionHooksIn(configDir, dataDir string, lang i18n.Lang) DoctorCheck {
	return doctor.CheckGlobalPermissionHooksIn(configDir, dataDir, lang, extensionHookOwner)
}

// sandboxStatusPort adapts the root's richer persisted record to the doctor shape.
func sandboxStatusPort(dir string) map[string]doctor.SandboxStatus {
	root := readAgentSandboxStatus(dir)
	out := make(map[string]doctor.SandboxStatus, len(root))
	for k, v := range root {
		out[k] = doctor.SandboxStatus{At: v.At, AgentStatus: v.AgentStatus}
	}
	return out
}

// Node-owned Claude plugin status/fix wiring. The state classification and
// report projection live in machineops/doctor.

func doctorClaudePlugin(ctx context.Context, lang i18n.Lang, fix bool) (DoctorCheck, bool, bool) {
	if !fix {
		if st := cachedClaudePluginStatus(); st != nil {
			return doctor.FormatClaudePluginCheck(lang, *st, nil, false)
		}
	}
	return doctor.CheckClaudePlugin(ctx, lang, fix, ClaudePluginManager(nil).Do)
}

func doctorClaudePluginReadOnly(_ context.Context, lang i18n.Lang, _ bool) (DoctorCheck, bool, bool) {
	st := cachedClaudePluginStatus()
	if st == nil {
		return DoctorCheck{}, false, false
	}
	return doctor.FormatClaudePluginCheck(lang, *st, nil, false)
}

func cachedClaudePluginStatus() *proto.ClaudePlugin {
	if k := claudePluginKeeper.Load(); k != nil {
		if st := k.Status(); st != nil {
			return st
		}
	}
	if st, err := claudeplugin.ReadStatus(ClaudePluginManager(nil).DataDir); err == nil && st != nil {
		return st
	}
	return nil
}

// The diagnostic check orchestration, report aggregation, localization and the
// pure check rules live in machineops/doctor. The node root keeps the machine
// wiring: the local generator, the resident-node probes, LaunchAgent repair and
// the *Node state. These aliases keep every node-root caller and white-box test
// spelling (node.DoctorCheck, node.RunDoctor, ...) unchanged.

// DoctorCheck is one line of the report; the names are stable for scripts.
type DoctorCheck = doctor.Check

// DoctorOptions says where to look; DefaultDoctorOptions fills them in for this machine.
type DoctorOptions = doctor.Options

// Check statuses.
const (
	DoctorOK   = doctor.DoctorOK
	DoctorWarn = doctor.DoctorWarn
)

// RunDoctor runs the checks. With opts.Fix it repairs what it may and checks again.
func RunDoctor(ctx context.Context, opts DoctorOptions) doctor.Report {
	ensureDoctorPorts(&opts)
	return doctor.Run(ctx, opts)
}

// DoctorCommand is `personad node doctor [--json] [--fix]`.
func DoctorCommand(ctx context.Context, args []string, out io.Writer) (failed bool, err error) {
	return doctor.RunCommand(ctx, args, out, DefaultDoctorOptions, preflightChild)
}
