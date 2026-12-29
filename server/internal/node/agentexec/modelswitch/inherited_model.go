package modelswitch

import (
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// InheritedModel resolves the launch model ID inherited from a parent session by a side chat, assistant aside, or
// forked session, following the #10125 contract ("Gateway reply names are not launch selections"):
//
//   - When requestedModel is non-nil (the node published RequestedModel), that explicit selection is authoritative,
//     including "" for "follow launcher default", so a gateway-echoed reply model (reportedModel) can never override it
//     or re-inject a stale echo after switching back to the launcher default.
//   - Otherwise, when preferLiveReported is true (a live runtime/engine row whose reportedModel reflects a native live
//     switch without a published RequestedModel), reportedModel wins before stateModel, except when stateModel records
//     an Antigravity Orchestrator selection (an Orchestrator changes the answering executor per reply without changing
//     the selected Orchestrator model, docs/lessons/model-display.md #26534).
//   - Otherwise, when recorded is true (Persona owns the session's state record, including an explicitly empty
//     stateModel meaning launcher default), stateModel is authoritative and reportedModel is never treated as a launch
//     selection.
//   - Otherwise (an unrecorded/external session or older node without RequestedModel), stateModel falls back to
//     reportedModel.
func InheritedModel(requestedModel *string, stateModel, reportedModel string, recorded, preferLiveReported bool) string {
	if requestedModel != nil {
		return cleanInheritedModel(*requestedModel)
	}
	cleanedState := cleanInheritedModel(stateModel)
	if preferLiveReported {
		if proto.IsOrchestratorModelID(cleanedState) {
			return cleanedState
		}
		return firstNonEmpty(cleanInheritedModel(reportedModel), cleanedState)
	}
	if recorded {
		return cleanedState
	}
	return firstNonEmpty(cleanedState, cleanInheritedModel(reportedModel))
}

// InheritedModelForAgent resolves the inherited launch model for a parent session with the given agent and sourceKind.
// Keeping the per-agent live-reported policy here avoids adding CLI-name branches to the node root package.
//
// When requestedModel is non-nil, it is always authoritative regardless of agent. When requestedModel is nil:
//   - Antigravity rows (agent == "agy") prefer live reportedModel so live Antigravity model switches propagate,
//     while keeping an Orchestrator stateModel intact across executor replies (enforced in InheritedModel).
//   - Non-runtime Codex rows (agent == "codex", sourceKind != SourceRuntime) prefer reportedModel when RequestedModel
//     is absent (e.g. codex_app_server / desktop live switches where decorateState does not publish RequestedModel).
//   - Claude, runtime-hosted sessions with managed gateways (e.g. Paseo/custom runtimes), and all other engines keep
//     recorded stateModel authoritative over gateway-echoed reportedModel.
func InheritedModelForAgent(agent, sourceKind string, requestedModel *string, stateModel, reportedModel string, recorded bool) string {
	preferLive := PreferLiveReportedModel(agent, sourceKind)
	return InheritedModel(requestedModel, stateModel, reportedModel, recorded, preferLive)
}

// PreferLiveReportedModel reports whether a session row without a published RequestedModel should prefer its live
// reportedModel over the persisted stateModel when inheriting a launch model.
func PreferLiveReportedModel(agent, sourceKind string) bool {
	switch strings.ToLower(strings.TrimSpace(agent)) {
	case "agy", "antigravity":
		return true
	case "codex":
		return sourceKind != proto.SourceRuntime
	default:
		return false
	}
}

// KeepRuntimeDefaultModel reports whether a runtime start or fork with the given launch model should preserve ""
// ("follow launcher default") instead of adopting the runtime row's reportedModel echo. Empty strings and explicit
// default aliases ("default", "inherit", with or without "[1m]") are treated as launcher defaults.
func KeepRuntimeDefaultModel(agent string, owned bool, requestedModel string) bool {
	if !owned || cleanInheritedModel(requestedModel) != "" {
		return false
	}
	return !PreferLiveReportedModel(agent, proto.SourceRuntime) && !preferCanonicalRuntimeModel(agent)
}

// preferCanonicalRuntimeModel reports whether a runtime's own response model is a canonical config-option ID rather
// than a gateway transcript echo (currently Cursor ACP, which expands folded base models such as
// ("gemini-4-neon", "high") into concrete canonical IDs like "gemini-4-neon-high" on session.start and session.modes).
func preferCanonicalRuntimeModel(agent string) bool {
	return strings.EqualFold(strings.TrimSpace(agent), "cursor")
}

func cleanInheritedModel(model string) string {
	model = strings.TrimSpace(model)
	if isDefaultAlias(model) {
		return ""
	}
	return model
}

// InheritedModelEffort keeps stateEffort only while the inherited launch model still matches the model that
// stateEffort was recorded for (stateModel). A switch to another model or back to the launcher default ("") drops a
// model-scoped stateEffort so stale effort never leaks across a model change; conversation-level AppEffort is handled
// separately. When stateModel is empty (unrecorded or default-started), stateEffort is kept unchanged.
func InheritedModelEffort(inheritedModel, stateModel, stateEffort string, sameModel func(a, b string) bool) string {
	if stateEffort == "" || strings.TrimSpace(stateModel) == "" {
		return stateEffort
	}
	inheritedModel = strings.TrimSpace(inheritedModel)
	stateModel = strings.TrimSpace(stateModel)
	if inheritedModel == "" {
		return ""
	}
	if sameModel != nil {
		if !sameModel(inheritedModel, stateModel) {
			return ""
		}
		return stateEffort
	}
	if !sameLaunchModel(inheritedModel, stateModel) {
		return ""
	}
	return stateEffort
}

// InheritedModelFingerprint keeps stateFingerprint only while the inherited launch model still matches stateModel.
// Changing models or returning to the launcher default clears the old fingerprint so stale model-scoped metadata is
// never carried onto the branch.
func InheritedModelFingerprint(inheritedModel, stateModel, stateFingerprint string, sameModel func(a, b string) bool) string {
	if stateFingerprint == "" {
		return ""
	}
	inheritedModel = strings.TrimSpace(inheritedModel)
	stateModel = strings.TrimSpace(stateModel)
	if inheritedModel == "" && stateModel == "" {
		return stateFingerprint
	}
	if inheritedModel == "" || stateModel == "" {
		return ""
	}
	if sameModel != nil {
		if !sameModel(inheritedModel, stateModel) {
			return ""
		}
		return stateFingerprint
	}
	if !sameLaunchModel(inheritedModel, stateModel) {
		return ""
	}
	return stateFingerprint
}

// RuntimeStartModel picks the launch model persisted for a runtime start or fork:
//   - If insteadModel is non-empty (e.g. a same-kind engine runtime such as Paseo rejected the asked-for model and
//     ran its own provider default instead), the rejected requestedModel is NOT persisted; if keepDefault is true the
//     record stays "" (provider default), otherwise it falls back to reportedModel.
//   - Otherwise, for canonical-readback runtimes such as Cursor ACP (where the bridge resolves folded base+effort inputs
//     into a concrete ACP config-option ID), a non-empty reportedModel wins over requestedModel.
//   - Otherwise, a non-empty requestedModel wins over reportedModel so a gateway-echoed snapshot name never overwrites
//     the route ID Persona asked for.
//   - Otherwise, when keepDefault is true, "" is preserved (explicit launcher default) instead of adopting reportedModel.
//   - Otherwise, reportedModel is recorded.
func RuntimeStartModel(agent, requestedModel, reportedModel, insteadModel string, keepDefault bool) string {
	req := cleanInheritedModel(requestedModel)
	rep := cleanInheritedModel(reportedModel)
	if strings.TrimSpace(insteadModel) != "" {
		if keepDefault {
			return ""
		}
		return rep
	}
	if preferCanonicalRuntimeModel(agent) && rep != "" {
		return rep
	}
	if req != "" || keepDefault {
		return req
	}
	return rep
}

// RuntimeModeSwitchPatch computes the updated persisted (model, effort, fingerprint) after a runtime session.modes call
// succeeds. requestedModel/requestedEffort are what the user asked the runtime to switch to; reportedModel/reportedEffort
// are what the runtime confirmed in its response (which may be empty if the runtime only replied {"ok":true}).
//
//   - For canonical-readback runtimes (Cursor ACP), the bridge's confirmed (reportedModel, reportedEffort) reflects the
//     actual session state (including ignoring an unapplied model="default" alias, where Cursor keeps its current model
//     and may still apply a requested effort). Only when both reported fields are empty do we fall back to a non-default
//     requestedModel/requestedEffort.
//   - For all other runtimes, a requested model takes precedence over a gateway-echoed reportedModel so #10125 is
//     preserved, and an explicit default alias clears Model and stale ModelEffort.
//   - Any model change clears stale ModelFingerprint.
func RuntimeModeSwitchPatch(agent, currentModel, currentEffort, currentFingerprint, requestedModel, requestedEffort, reportedModel, reportedEffort string) (model, effort, fingerprint string, changed bool) {
	reqRaw := strings.TrimSpace(requestedModel)
	reqModel := cleanInheritedModel(reqRaw)
	reqEffort := strings.TrimSpace(requestedEffort)
	repModel := cleanInheritedModel(reportedModel)
	repEffort := strings.TrimSpace(reportedEffort)

	model, effort, fingerprint = currentModel, currentEffort, currentFingerprint
	if preferCanonicalRuntimeModel(agent) {
		switch {
		case repModel != "" || repEffort != "":
			if repModel != "" {
				model = repModel
			}
			effort = repEffort
		case reqModel != "":
			model = reqModel
			if !sameLaunchModel(model, currentModel) && reqEffort == "" {
				effort = ""
			}
			if reqEffort != "" {
				effort = reqEffort
			}
		case reqEffort != "":
			effort = reqEffort
		}
		if model != currentModel && !sameLaunchModel(model, currentModel) {
			fingerprint = ""
		}
		return model, effort, fingerprint, model != currentModel || effort != currentEffort || fingerprint != currentFingerprint
	}

	switch {
	case reqRaw != "":
		model = reqModel
		if !sameLaunchModel(model, currentModel) && reqEffort == "" && repEffort == "" {
			effort = ""
		}
	case repModel != "":
		model = repModel
		if !sameLaunchModel(model, currentModel) && reqEffort == "" && repEffort == "" {
			effort = ""
		}
	}
	if eff := firstNonEmpty(repEffort, reqEffort); eff != "" {
		effort = eff
	}
	if model != currentModel && !sameLaunchModel(model, currentModel) {
		fingerprint = ""
	}
	return model, effort, fingerprint, model != currentModel || effort != currentEffort || fingerprint != currentFingerprint
}

func sameLaunchModel(a, b string) bool {
	a = strings.TrimSpace(proto.TrimModelWindow(a))
	b = strings.TrimSpace(proto.TrimModelWindow(b))
	return a != "" && b != "" && strings.EqualFold(a, b)
}
