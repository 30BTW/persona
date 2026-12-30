package placement

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/admissionline"
	"github.com/nwverse/persona/server/internal/assistant/loadadmit"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// DispatchCwdProbeTimeout bounds every cwd check made by one recommendation request.
	DispatchCwdProbeTimeout = 2 * time.Second
	dispatchMaxCapabilities = 16
	dispatchMaxCandidates   = 32
	dispatchMaxTagRunes     = 64
)

// NormalizePlacementRecommendRequest validates and normalizes the same platform constraints accepted by task_plan.
func NormalizePlacementRecommendRequest(req assistantwire.PlacementRecommendRequest) (assistantwire.PlacementRecommendRequest, error) {
	if req.TaskIndex < 0 {
		return req, fmt.Errorf("task_index must not be negative")
	}
	osName, workload, capabilities, err := admissionline.NormalizePlatformConstraints(req.OS, req.Workload, req.Capabilities, dispatchMaxCapabilities, dispatchMaxTagRunes)
	if err != nil {
		return req, err
	}
	req.OS, req.Workload, req.Capabilities = osName, workload, capabilities
	req.PlanID = assistantwire.PlanID(strings.TrimSpace(string(req.PlanID)))
	req.Launcher = strings.TrimSpace(req.Launcher)
	req.Tier = strings.TrimSpace(req.Tier)
	req.Host = strings.TrimSpace(req.Host)
	req.Pool = strings.TrimSpace(req.Pool)
	req.Cwd = strings.TrimSpace(req.Cwd)
	req.WorkspaceMode = strings.TrimSpace(req.WorkspaceMode)
	switch req.WorkspaceMode {
	case "", assistantwire.WorkspaceModeBackend, assistantwire.WorkspaceModeContainer, assistantwire.WorkspaceModeNew,
		assistantwire.WorkspaceModeExisting, assistantwire.WorkspaceModeNone, assistantwire.WorkspaceModeScratch, assistantwire.WorkspaceModeSpace:
	default:
		return req, fmt.Errorf("unknown workspace_mode %q", req.WorkspaceMode)
	}
	if len(req.CandidateMachines) > dispatchMaxCandidates {
		return req, fmt.Errorf("candidate_machines accepts at most %d items", dispatchMaxCandidates)
	}
	candidates := make([]string, 0, len(req.CandidateMachines))
	seen := make(map[string]bool, len(req.CandidateMachines))
	for _, raw := range req.CandidateMachines {
		candidate := strings.TrimSpace(raw)
		if candidate != "" && !seen[candidate] {
			seen[candidate] = true
			candidates = append(candidates, candidate)
		}
	}
	req.CandidateMachines = candidates
	reqCLIs, reqRepo, reqEgress, reqSkill, err := admissionline.NormalizeManifestConstraints(
		req.RequiredCLIs, req.RequiredRepoOrigin, req.RequiredEgressClass, req.RequiredSkillFingerprint,
		admissionline.MaxManifestRequiredCLIs, dispatchMaxTagRunes,
	)
	if err != nil {
		return req, err
	}
	req.RequiredCLIs, req.RequiredRepoOrigin, req.RequiredEgressClass, req.RequiredSkillFingerprint = reqCLIs, reqRepo, reqEgress, reqSkill
	return req, nil
}

// DispatchHooks are the read-only assistant operations needed to judge a task on one computer. Fields stay private so
// callers cannot replace one check while reusing another.
type DispatchHooks struct {
	canonical          func(string) string
	resolveLauncher    func(context.Context, string) (string, error)
	launcherOn         func(context.Context, string, string) bool
	launcherUnusable   func(context.Context, string, string) (string, bool)
	assistantWorkspace func(assistantwire.Device, string) bool
	directoryStatus    func(context.Context, string, string) string
	manifestMode       assistantwire.ManifestPlacementMode
	onManifestObserve  func(machineID string, hits []Hit)
	adaptivePlacement  assistantwire.AdaptivePlacementConfig
	dynamicSlotsMode   string
}

// NewDispatchHooks constructs the operations shared with automatic dispatch. directoryStatus must use the assistant's
// existing dirStatus cache; BuildDispatchRecommendations calls it only when check_cwd is true.
func NewDispatchHooks(
	canonical func(string) string,
	resolveLauncher func(context.Context, string) (string, error),
	launcherOn func(context.Context, string, string) bool,
	launcherUnusable func(context.Context, string, string) (string, bool),
	assistantWorkspace func(assistantwire.Device, string) bool,
	directoryStatus func(context.Context, string, string) string,
) DispatchHooks {
	return DispatchHooks{canonical: canonical, resolveLauncher: resolveLauncher, launcherOn: launcherOn,
		launcherUnusable: launcherUnusable, assistantWorkspace: assistantWorkspace, directoryStatus: directoryStatus}
}

// WithManifestMode overrides the manifest placement mode for this recommendation call (tests and explicit callers).
func (h DispatchHooks) WithManifestMode(mode assistantwire.ManifestPlacementMode) DispatchHooks {
	h.manifestMode = mode
	return h
}

// WithManifestObserve registers a callback invoked when observe mode detects a manifest mismatch (manifest_would_exclude).
func (h DispatchHooks) WithManifestObserve(fn func(machineID string, hits []Hit)) DispatchHooks {
	h.onManifestObserve = fn
	return h
}

// WithAdaptivePlacement configures optional cluster-relative adaptive workload matching and optional
// heavy total-memory gating for dispatch recommendations.
func (h DispatchHooks) WithAdaptivePlacement(cfg assistantwire.AdaptivePlacementConfig) DispatchHooks {
	h.adaptivePlacement = cfg
	return h
}

// WithDynamicSlotsMode aligns BuildDispatchRecommendations ranking with the live dynamic_slots setting.
func (h DispatchHooks) WithDynamicSlotsMode(mode string) DispatchHooks {
	h.dynamicSlotsMode = mode
	return h
}

func candidateTotalMemory(in RecommendationInput, snap ResourceSnapshot) (int64, bool) {
	if in.headroom != nil && in.headroom.MemoryTotalBytes != nil && *in.headroom.MemoryTotalBytes > 0 {
		return *in.headroom.MemoryTotalBytes, true
	}
	if snap.summary.MemoryTotalBytes != nil && *snap.summary.MemoryTotalBytes > 0 {
		return *snap.summary.MemoryTotalBytes, true
	}
	return 0, false
}

func manifestConstraintsFromRecommend(req assistantwire.PlacementRecommendRequest) *assistantwire.PlacementConstraints {
	c := &assistantwire.PlacementConstraints{
		RequiredCLIs:             req.RequiredCLIs,
		RequiredRepoOrigin:       req.RequiredRepoOrigin,
		RequiredEgressClass:      req.RequiredEgressClass,
		RequiredSkillFingerprint: req.RequiredSkillFingerprint,
	}
	if !HasManifestConstraints(c) {
		return nil
	}
	return c
}

func dispatchMachineLabel(d assistantwire.Device) string {
	if strings.TrimSpace(d.Name) != "" {
		return d.Name
	}
	return d.ID
}

func dispatchCandidateMatch(req assistantwire.PlacementRecommendRequest, d assistantwire.Device, canonical func(string) string) bool {
	if len(req.CandidateMachines) == 0 {
		return true
	}
	if canonical == nil {
		canonical = func(id string) string { return id }
	}
	canonicalID := canonical(d.ID)
	for _, candidate := range req.CandidateMachines {
		if candidate == d.ID || candidate == d.Name || candidate == canonicalID || canonical(candidate) == canonicalID {
			return true
		}
	}
	return false
}

func dispatchBackendWorkspace(mode string) bool {
	return mode == assistantwire.WorkspaceModeBackend || mode == assistantwire.WorkspaceModeContainer
}

// filterDispatchCandidate mirrors devicePassesPlacementHardConstraints.
func filterDispatchCandidate(ctx context.Context, req assistantwire.PlacementRecommendRequest, snap ResourceSnapshot, in RecommendationInput, checkPresence bool, hooks DispatchHooks) ([]Hit, bool) {
	d, m := snap.device, snap.machine
	if req.WorkspaceMode == assistantwire.WorkspaceModeSpace {
		return []Hit{NewHit("space_host_fixed", nil)}, false
	}
	if req.RequireHub && !in.isHub {
		return []Hit{NewHit("hub_required", nil)}, false
	}
	if !dispatchCandidateMatch(req, d, hooks.canonical) {
		return []Hit{NewHit("not_candidate", nil)}, false
	}
	if len(req.CandidateMachines) == 0 {
		if key, args, err := admissionline.CheckDedicatedMachine(dispatchMachineLabel(d), snap.dedicatedCapabilities, req.Capabilities); err != nil {
			return []Hit{NewHit(key, args)}, false
		}
	}
	if key, args, err := admissionline.CheckPlatformConstraints(dispatchMachineLabel(d), PlatformOS(m), PlatformArch(m), in.isHub, req.OS, req.Capabilities); err != nil {
		return []Hit{NewHit(key, args)}, false
	}
	if mc := manifestConstraintsFromRecommend(req); mc != nil {
		mode := hooks.manifestMode
		if !mode.Valid() {
			mode = ManifestPlacementModeFromEnv()
		}
		eval := EvaluateManifestConstraints(snap.manifest, mc, mode)
		if eval.Exclude() {
			return eval.Hits(), false
		}
		if eval.WouldExclude() && hooks.onManifestObserve != nil {
			hooks.onManifestObserve(d.ID, eval.Hits())
		}
	}
	dir := ""
	if req.WorkspaceMode == assistantwire.WorkspaceModeScratch {
		if !d.ScratchWorkspace && !d.SpaceWorkspace {
			return []Hit{NewHit("scratch_unsupported", nil)}, false
		}
	} else {
		if strings.HasPrefix(req.Cwd, "~") && d.Home == "" {
			return []Hit{NewHit("directory_unknown", nil)}, false
		}
		dir = proto.ExpandHome(req.Cwd, d.Home)
		if hooks.assistantWorkspace != nil && hooks.assistantWorkspace(d, dir) {
			return []Hit{NewHit("assistant_workspace", nil)}, false
		}
	}
	resolved, err := hooks.resolveLauncher(ctx, d.ID)
	if err != nil {
		var line *i18n.Message
		if errors.As(err, &line) {
			return []Hit{NewHit(line.Key, line.Args)}, false
		}
		return []Hit{NewHit("tier_unavailable", i18n.Args{"tier": req.Tier})}, false
	}
	if checkPresence && hooks.launcherOn != nil && !hooks.launcherOn(ctx, d.ID, resolved) {
		return []Hit{NewHit("launcher_missing", i18n.Args{"launcher": resolved})}, false
	}
	if req.CheckCwd && dir != "" && !dispatchBackendWorkspace(req.WorkspaceMode) && req.WorkspaceMode != assistantwire.WorkspaceModeScratch {
		if status := hooks.directoryStatus(ctx, d.ID, dir); status != "" {
			return []Hit{NewHit(status, nil)}, false
		}
	}
	if hooks.launcherUnusable != nil {
		if kind, bad := hooks.launcherUnusable(ctx, d.ID, resolved); bad {
			return []Hit{NewHit("launcher_unhealthy", i18n.Args{"launcher": resolved, "kind": cmp.Or(kind, "unhealthy")})}, false
		}
	}
	return nil, true
}

func recommendationOnline(in RecommendationInput) bool {
	for _, hit := range in.exclusions {
		switch hit.key {
		case "offline", "pending", "unresponsive":
			return false
		}
	}
	return true
}

func dispatchEligible(inputs []RecommendationInput) int {
	count := 0
	for _, in := range inputs {
		if len(in.exclusions) == 0 && in.score != nil {
			count++
		}
	}
	return count
}

func mergePass2Recommendations(inputs, pass2 []RecommendationInput, retryPass2 map[string]bool) {
	for i, in := range pass2 {
		if retryPass2[in.machineID] {
			inputs[i] = in
		}
	}
}

// BuildDispatchRecommendations applies task constraints to the common resource review across all online computers
// (including the hub computer), then delegates ranking and scoped-count redaction to BuildScopedRecommendations.
func BuildDispatchRecommendations(ctx context.Context, snaps []ResourceSnapshot, req assistantwire.PlacementRecommendRequest, lang i18n.Lang, excludeSpaces bool, review ResourceReviewFunc, hooks DispatchHooks) assistantwire.PlacementRecommendResponse {
	if hooks.onManifestObserve != nil {
		orig := hooks.onManifestObserve
		observed := map[string]bool{}
		hooks.onManifestObserve = func(machineID string, hits []Hit) {
			if observed[machineID] {
				return
			}
			observed[machineID] = true
			orig(machineID, hits)
		}
	}
	base := BuildRecommendationInputs(snaps, excludeSpaces, review)
	heavyAdaptive := hooks.adaptivePlacement.Enabled && ResolveWorkload(req.Workload) == loadadmit.WorkloadHeavy
	apply := func(checkPresence bool, onlyMachines map[string]bool) ([]RecommendationInput, int, map[string]bool) {
		next := make([]RecommendationInput, len(base))
		missingLaunchers := make(map[string]bool)
		for i, in := range base {
			next[i] = in
			next[i].exclusions = slices.Clone(in.exclusions)
			if !recommendationOnline(in) {
				continue
			}
			if onlyMachines != nil && !onlyMachines[in.machineID] {
				next[i].score = nil
				continue
			}
			hits, eligible := filterDispatchCandidate(ctx, req, snaps[i], in, checkPresence, hooks)
			next[i].exclusions = append(next[i].exclusions, hits...)
			if !eligible && len(hits) == 0 {
				next[i].exclusions = append(next[i].exclusions, NewHit("directory_unknown", nil))
			}
			if checkPresence && !eligible && len(hits) == 1 && hits[0].key == "launcher_missing" {
				missingLaunchers[in.machineID] = true
			}
			if heavyAdaptive {
				memTotal, hasTotal := candidateTotalMemory(in, snaps[i])
				if hasTotal {
					if v := loadadmit.HeavyTotalMemoryViolation(memTotal, req.Workload, hooks.adaptivePlacement); v != nil {
						next[i].exclusions = append(next[i].exclusions, NewHit(v.Key(), v.Args()))
						next[i].score = nil
						eligible = false
					}
				} else if hooks.adaptivePlacement.HeavyMinTotalBytes > 0 && len(next[i].exclusions) == 0 {
					next[i].exclusions = append(next[i].exclusions, NewHit("assistant-tasks.admission_memory_ambiguous", nil))
					next[i].score = nil
					eligible = false
				}
			}
			if eligible && len(next[i].exclusions) == 0 && next[i].score != nil {
				if mc := manifestConstraintsFromRecommend(req); mc != nil {
					mode := hooks.manifestMode
					if !mode.Valid() {
						mode = ManifestPlacementModeFromEnv()
					}
					if eval := EvaluateManifestConstraints(snaps[i].manifest, mc, mode); eval.Matched() {
						updated := next[i].score.WithManifestMatch(true)
						next[i].score = &updated
					}
				}
			}
		}
		return next, dispatchEligible(next), missingLaunchers
	}

	inputs, eligible, retryPass2 := apply(true, nil)
	allowLauncherSwap := req.Launcher == "" && req.Tier == ""
	if eligible == 0 && allowLauncherSwap && len(retryPass2) > 0 {
		pass2, pass2Eligible, _ := apply(false, retryPass2)
		if pass2Eligible > 0 {
			mergePass2Recommendations(inputs, pass2, retryPass2)
		}
	}
	ApplyAdaptiveRecommendationInputs(inputs, req.Workload, hooks.adaptivePlacement)
	response := assistantwire.PlacementRecommendResponse{
		PinnedLocal:     req.RequireHub,
		Recommendations: BuildScopedRecommendationsWithMode(inputs, lang, excludeSpaces, hooks.dynamicSlotsMode),
	}
	if req.RequireHub {
		response.PinnedReason = "require_hub"
	}
	for _, rec := range response.Recommendations {
		if !rec.Eligible {
			continue
		}
		response.AutoMachineID, response.AutoMachineName = rec.MachineID, rec.Name
		response.AutoReason = FormatAutoSelectionReason(lang, rec.Headroom)
		break
	}
	return response
}
