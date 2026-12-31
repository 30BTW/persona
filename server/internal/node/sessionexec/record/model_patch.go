package record

import (
	"cmp"
	"strings"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// RuntimeModelPatch computes the updated persisted (model, effort, fingerprint) after a runtime session.modes call
// succeeds. change holds what the user asked the runtime to switch to and what the runtime confirmed in its response
// (which may be empty if the runtime only replied {"ok":true}); a default alias in either is already "".
//
//   - For canonical-readback runtimes (change.Readback; Cursor ACP), the bridge's confirmed pair reflects the
//     actual session state (including ignoring an unapplied model="default" alias, where Cursor keeps its current model
//     and may still apply a requested effort). Only when both reported fields are empty do we fall back to a non-default
//     requested pair.
//   - For all other runtimes, a requested model takes precedence over a gateway-echoed one so #10125 is
//     preserved, and an explicit default alias (change.Asked with no model) clears the model and its stale effort.
//   - Any model change clears a stale fingerprint.
func RuntimeModelPatch(currentModel, currentEffort, currentFingerprint string, change recordwire.RuntimeModel) (model, effort, fingerprint string, changed bool) {
	model, effort = currentModel, currentEffort
	asked, askedEffort := change.RequestedModel, strings.TrimSpace(change.RequestedEffort)
	reported, reportedEffort := change.Model, strings.TrimSpace(change.Effort)
	switch {
	case change.Readback && (reported != "" || reportedEffort != ""):
		model, effort = cmp.Or(reported, model), reportedEffort
	case change.Readback:
		model, effort = cmp.Or(asked, model), cmp.Or(askedEffort, effort)
		if asked != "" && !SameLaunchModel(model, currentModel) {
			effort = askedEffort
		}
	default:
		if change.Asked || reported != "" {
			if model = reported; change.Asked {
				model = asked
			}
			if !SameLaunchModel(model, currentModel) {
				effort = ""
			}
		}
		effort = cmp.Or(reportedEffort, askedEffort, effort)
	}
	fingerprint = currentFingerprint
	if model != currentModel && !SameLaunchModel(model, currentModel) {
		fingerprint = ""
	}
	return model, effort, fingerprint, model != currentModel || effort != currentEffort || fingerprint != currentFingerprint
}

// SameLaunchModel says two model names start the same model: the window suffix does not count, and no name is no model's.
func SameLaunchModel(a, b string) bool {
	a = strings.TrimSpace(proto.TrimModelWindow(a))
	b = strings.TrimSpace(proto.TrimModelWindow(b))
	return a != "" && b != "" && strings.EqualFold(a, b)
}

// DesktopPlanTransition is the pure resume plan-state transition of a Claude Desktop import. askedThen is
// already resolved through the node's permission table. It returns the new
// plan flag, the mode the plan goes on in and whether the persisted row changed.
func DesktopPlanTransition(currentPlan bool, currentThen, askedThen string) (plan bool, then string, changed bool) {
	then = cmp.Or(askedThen, currentThen)
	return true, then, !currentPlan || currentThen != then
}
