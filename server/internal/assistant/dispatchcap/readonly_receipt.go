package dispatchcap

import (
	"cmp"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// ReadonlyStillApplies tells the caller of task_plan that a task naming full access beside readonly is read-only all the
// same: one note, or none when the task is writable or named no full access. It holds under both settings: on instructions
// alone a Claude Code task does run in the bypassPermissions it named, and is still told not to write.
func ReadonlyStillApplies(lang i18n.Lang, title string, readonly bool, capability, permission string) []string {
	var asked []string
	if strings.TrimSpace(capability) == "full" {
		asked = append(asked, "capability: full")
	}
	if strings.TrimSpace(permission) == proto.ModeBypass {
		asked = append(asked, "permission: "+proto.ModeBypass)
	}
	if !readonly || len(asked) == 0 {
		return nil
	}
	return []string{i18n.T(lang, "assistant-tasks.readonly_still_applies", i18n.Args{
		"task": strings.TrimSpace(title), "request": strings.Join(asked, ", "),
	})}
}

// EchoReadonly is EchoTask for a read-only launch. It names what holds the Agent back, sandbox blocks writes and prompt
// only asks, and the mode the Agent starts in. The stored mode is plan for every runtime, the value older nodes read
// (#34501), so it cannot be shown as is: guarded is the mode of an Agent that is kept from writing (GuardedMode). A
// receipt can be written before the start settles the mode for fit; kept says that the start keeps permission instead,
// as a task dispatched again with continues does.
func EchoReadonly(resolved assistantwire.ResolvedLaunchWire, fit TaskLauncher, permission string, kept bool, guarded string) string {
	protection, mode := "sandbox", guarded
	if resolved.PromptOnlyReadonly() {
		protection, mode = "prompt", permission
		if !kept {
			mode = TaskDefault(fit, true, permission, "", nil)
		}
	}
	return " [capability=readonly, readonly_mode=" + protection + ", permission_mode=" + cmp.Or(mode, proto.ModePlan) + "]"
}

// GuardedMode is the mode in which a node runs an Agent that it keeps from writing. An engine such as Paseo only plans,
// Codex plans in a sandbox of its own and Claude Code asks behind a hook. A runtime that guards itself plans when its
// launcher lists that mode, all but Antigravity, as the node decides it (secgate.EnforcedReadonlyMode).
func GuardedMode(runtime string, listed proto.PermissionModeSet, engine bool) string {
	ownGuard := runtime != "claude" && runtime != "agy"
	if engine || runtime == "codex" || ownGuard && listed.Has(proto.ModePlan) {
		return proto.ModePlan
	}
	return proto.ModeDefault
}
