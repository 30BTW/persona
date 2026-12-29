package permconfirm_test

// Property tests for advertised permission-mode runtimes (kiro and pi) across
// SupportsConfirmedMode, ValidateTaskPermissionStart, and plan readonly rules.
// Pure and deterministic: no clock, database, network or goroutines. Oracles
// are stated independently from the invariants rather than calling the
// implementation under test.

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

var (
	rapidAdvertisedAgents = []string{"kiro", "pi"}
	rapidAllKnownModes    = []string{proto.ModeDefault, "acceptEdits", proto.ModePlan, "auto", proto.ModeBypass}
	rapidModeDraws        = []string{"", proto.ModeDefault, "acceptEdits", proto.ModePlan, "auto", proto.ModeBypass, "bogus", "allowAll", "DEFAULT"}
	rapidUnknownModes     = []string{"bogus", "allowAll", "yolo", "DEFAULT", ""}
	rapidRuntimeSources   = []string{"kiro", "pi-companion", "pi-files", proto.EnginePaseo, proto.EngineCindy, proto.EngineT3Code, "runtime", "custom-runtime"}
	rapidNonRuntimeSrcs   = []string{"", "zshrc", "path", "persona", "builtin", proto.LegacyLauncherSource("persona"), proto.ExternalLauncherSource}
	rapidHostDraws        = []string{
		"",
		proto.EngineHerdr, proto.EngineHerdrCore, proto.EngineHerdrBoth,
		proto.EngineOrca, proto.EngineTern, proto.EngineRex,
		proto.EnginePaseo, proto.EngineCindy, proto.EngineT3Code,
		proto.HostAgy, "companion", "unknown-host",
	}
	rapidCapDraws = []string{"", "readonly", "workspace", "full", "plan"}
)

func rapidCanonicalSource(raw string) string {
	return proto.CanonicalLauncherSource(raw)
}

func rapidIsGenuineRuntimeSource(raw string) bool {
	s := rapidCanonicalSource(raw)
	return s != "" && s != "persona" && s != "builtin" && s != "zshrc" && s != "path"
}

func rapidIsExternal(launcher, source string) bool {
	return proto.IsExternalLauncher(launcher) || source == proto.ExternalLauncherSource
}

func rapidExpectedSupportsConfirmedMode(agent, snapshot, source, launcher string, advertised []string, autoAccept bool, mode string) bool {
	if mode == "" || snapshot == "" || snapshot != agent {
		return false
	}
	if !slices.Contains(rapidAllKnownModes, mode) || !slices.Contains(advertised, mode) {
		return false
	}
	if rapidIsExternal(launcher, source) || !rapidIsGenuineRuntimeSource(source) {
		return false
	}
	if mode == "auto" {
		return false
	}
	if agent == "kiro" && mode == "acceptEdits" {
		return false
	}
	if autoAccept && mode != proto.ModeBypass {
		return false
	}
	return true
}

func rapidExpectedPlanLaunchCap(readonly bool, taskCap string) string {
	trimmed := strings.ToLower(strings.TrimSpace(taskCap))
	if readonly || trimmed == "readonly" {
		return "readonly"
	}
	switch trimmed {
	case "plan":
		return "workspace"
	case "workspace", "full":
		return trimmed
	default:
		return "readonly"
	}
}

func rapidDrawAdvertisedSlice(rt *rapid.T, label string) []string {
	pool := slices.Concat(rapidAllKnownModes, rapidAllKnownModes, rapidUnknownModes)
	return rapid.SliceOfN(rapid.SampledFrom(pool), 0, 12).Draw(rt, label)
}

func rapidDrawSource(rt *rapid.T, label string) string {
	if rapid.Bool().Draw(rt, label+"_is_runtime") {
		return rapid.SampledFrom(rapidRuntimeSources).Draw(rt, label+"_runtime")
	}
	return rapid.SampledFrom(rapidNonRuntimeSrcs).Draw(rt, label+"_non_runtime")
}

func rapidDrawLauncher(rt *rapid.T, agent, label string) string {
	normal := []string{"", agent, "kiro", "pi", "pi-companion", "pi-files", proto.EnginePaseo, "custom-wrap"}
	ext := []string{proto.ExternalLauncherName("shell", agent), proto.ExternalLauncherName("ext", "runtime")}
	if rapid.IntRange(0, 4).Draw(rt, label+"_ext_roll") == 0 {
		return rapid.SampledFrom(ext).Draw(rt, label+"_ext")
	}
	return rapid.SampledFrom(normal).Draw(rt, label+"_normal")
}

func rapidDrawSnapshot(rt *rapid.T, agent, label string) string {
	// Bias toward matching snapshot so deep mode/provenance/ceiling checks run often.
	switch rapid.IntRange(0, 3).Draw(rt, label+"_kind") {
	case 0, 1:
		return agent
	case 2:
		return ""
	default:
		return rapid.SampledFrom([]string{"claude", "codex", "other", "kiro", "pi"}).Draw(rt, label+"_other")
	}
}

func TestRapidAdvertisedRuntimeSupportsConfirmedMode(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		agent := rapid.SampledFrom(rapidAdvertisedAgents).Draw(rt, "agent")
		snapshot := rapidDrawSnapshot(rt, agent, "snapshot")
		source := rapidDrawSource(rt, "source")
		launcher := rapidDrawLauncher(rt, agent, "launcher")
		host := rapid.SampledFrom(rapidHostDraws).Draw(rt, "host")
		machineEngine := rapid.SampledFrom(rapidHostDraws).Draw(rt, "machine_engine")
		autoAccept := rapid.Bool().Draw(rt, "auto_accept")
		rawModes := rapidDrawAdvertisedSlice(rt, "raw_modes")
		mode := rapid.SampledFrom(rapidModeDraws).Draw(rt, "mode")
		launchCap := rapid.SampledFrom(rapidCapDraws).Draw(rt, "launch_cap")

		modeSet := proto.PermissionModeSetOf(rawModes...)
		// Unknown and duplicate IDs must not affect membership or grant confirmation.
		noisySet := proto.PermissionModeSetOf(slices.Concat(rawModes, rawModes, rapidUnknownModes)...)
		if noisySet != modeSet {
			rt.Fatalf("PermissionModeSetOf not invariant under duplicates/unknowns: %v vs %v (raw=%v)", noisySet, modeSet, rawModes)
		}

		fit := models.StartAgent{
			Agent:           agent,
			Snapshot:        snapshot,
			Source:          source,
			AutoAccept:      autoAccept,
			PermissionModes: modeSet,
		}
		launch := assistantwire.ResolvedLaunchWire{
			LegacyLauncher: launcher,
			Runtime:        agent,
			Host:           host,
			Capability:     launchCap,
			LegacyMode:     mode,
		}

		got := permconfirm.SupportsConfirmedMode(machineEngine, launch, fit, mode)
		want := rapidExpectedSupportsConfirmedMode(agent, snapshot, source, launcher, rawModes, autoAccept, mode)
		if got != want {
			rt.Fatalf("SupportsConfirmedMode=%v, want %v (agent=%q snapshot=%q source=%q launcher=%q host=%q engine=%q autoAccept=%v rawModes=%v mode=%q)",
				got, want, agent, snapshot, source, launcher, host, machineEngine, autoAccept, rawModes, mode)
		}

		// Adding duplicates or unknown mode tokens must never change the decision.
		noisyFit := fit
		noisyFit.PermissionModes = noisySet
		if permconfirm.SupportsConfirmedMode(machineEngine, launch, noisyFit, mode) != got {
			rt.Fatalf("duplicates/unknowns altered SupportsConfirmedMode for mode=%q rawModes=%v", mode, rawModes)
		}

		// Empty mode list and empty snapshot must always refuse.
		emptyList := fit
		emptyList.PermissionModes = 0
		if permconfirm.SupportsConfirmedMode(machineEngine, launch, emptyList, mode) {
			rt.Fatalf("empty permission_modes confirmed %q for %s", mode, agent)
		}
		emptySnap := fit
		emptySnap.Snapshot = ""
		if permconfirm.SupportsConfirmedMode(machineEngine, launch, emptySnap, mode) {
			rt.Fatalf("empty snapshot confirmed %q for %s", mode, agent)
		}

		// Non-runtime provenance and external wrappers must always refuse.
		for _, badSrc := range rapidNonRuntimeSrcs {
			bad := fit
			bad.Source = badSrc
			if permconfirm.SupportsConfirmedMode(machineEngine, launch, bad, mode) {
				rt.Fatalf("non-runtime source %q confirmed %q for %s", badSrc, mode, agent)
			}
		}
		extLaunch := launch
		extLaunch.LegacyLauncher = proto.ExternalLauncherName("shell", agent)
		if permconfirm.SupportsConfirmedMode(machineEngine, extLaunch, fit, mode) {
			rt.Fatalf("external launcher wrapper confirmed %q for %s", mode, agent)
		}

		// auto is always refused for both pi and kiro; acceptEdits is always refused for kiro.
		if mode == "auto" && got {
			rt.Fatalf("auto mode confirmed for %s", agent)
		}
		if agent == "kiro" && mode == "acceptEdits" && got {
			rt.Fatalf("acceptEdits confirmed for kiro")
		}

		// AutoAccept never confirms any mode other than bypassPermissions.
		if autoAccept && mode != proto.ModeBypass && got {
			rt.Fatalf("AutoAccept confirmed non-bypass mode %q for %s", mode, agent)
		}

		// Withdrawing an accepted mode must immediately revoke confirmation.
		if got {
			withdrawn := fit
			withdrawn.PermissionModes &^= proto.PermissionModeSetOf(mode)
			if permconfirm.SupportsConfirmedMode(machineEngine, launch, withdrawn, mode) {
				rt.Fatalf("withdrawn mode %q still confirmed for %s", mode, agent)
			}
		}
	})
}

func TestRapidAdvertisedRuntimeValidateTaskPermissionStart(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		agent := rapid.SampledFrom(rapidAdvertisedAgents).Draw(rt, "agent")
		snapshot := rapidDrawSnapshot(rt, agent, "snapshot")
		source := rapidDrawSource(rt, "source")
		launcher := rapidDrawLauncher(rt, agent, "launcher")
		host := rapid.SampledFrom(rapidHostDraws).Draw(rt, "host")
		machineEngine := rapid.SampledFrom(rapidHostDraws).Draw(rt, "machine_engine")
		autoAccept := rapid.Bool().Draw(rt, "auto_accept")
		rawModes := rapidDrawAdvertisedSlice(rt, "raw_modes")
		mode := rapid.SampledFrom(rapidModeDraws).Draw(rt, "mode")
		readonly := rapid.Bool().Draw(rt, "readonly")
		taskCap := rapid.SampledFrom(rapidCapDraws).Draw(rt, "task_cap")
		launchCap := rapid.SampledFrom(rapidCapDraws).Draw(rt, "launch_cap")
		// Keep legacy mode equal half the time so deeper checks trigger frequently.
		launchLegacyMode := mode
		if rapid.Bool().Draw(rt, "drift_legacy_mode") {
			launchLegacyMode = rapid.SampledFrom(rapidModeDraws).Draw(rt, "drifted_legacy_mode")
		}
		ownerConfirm := rapid.Bool().Draw(rt, "owner_confirm")

		// Guarantee a non-empty mode when testing confirmed starts unless mode itself is empty.
		fit := models.StartAgent{
			Agent:           agent,
			Snapshot:        snapshot,
			Source:          source,
			AutoAccept:      autoAccept,
			PermissionModes: proto.PermissionModeSetOf(rawModes...),
		}
		launch := assistantwire.ResolvedLaunchWire{
			LegacyLauncher: launcher,
			Runtime:        agent,
			Host:           host,
			Capability:     launchCap,
			LegacyMode:     launchLegacyMode,
		}
		p := assistantwire.TaskPermissionPreview{
			Revision:     "rev-1",
			Workspace:    "/work",
			Requested:    mode,
			Effective:    mode,
			AllowedModes: []string{mode},
			Source:       "explicit",
		}
		if ownerConfirm {
			p.Reason = "unverified"
			p.Source = permconfirm.OwnerConfirmedSource
		}
		permconfirm.FillTarget(&p, "box", machineEngine, launch, fit)

		err := permconfirm.ValidateTaskPermissionStart(&p, readonly, mode, taskCap, "box", machineEngine, "/work", "", launch, fit)

		supported := rapidExpectedSupportsConfirmedMode(agent, snapshot, source, launcher, rawModes, autoAccept, mode)
		var wantAllowed bool
		if mode == proto.ModePlan {
			wantPlanCap := rapidExpectedPlanLaunchCap(readonly, taskCap)
			wantAllowed = mode != "" &&
				launchCap == wantPlanCap &&
				launchCap == "readonly" &&
				supported &&
				snapshot != ""
		} else {
			wantAllowed = mode != "" &&
				!readonly &&
				launchCap != "readonly" &&
				launchLegacyMode == mode &&
				supported &&
				!((taskCap == "workspace" || launchCap == "workspace") && mode == proto.ModeBypass)
		}

		if (err == nil) != wantAllowed {
			rt.Fatalf("ValidateTaskPermissionStart err=%v, wantAllowed=%v (agent=%q snapshot=%q source=%q launcher=%q host=%q engine=%q autoAccept=%v rawModes=%v mode=%q readonly=%v taskCap=%q launchCap=%q launchLegacyMode=%q ownerConfirm=%v)",
				err, wantAllowed, agent, snapshot, source, launcher, host, machineEngine, autoAccept, rawModes, mode, readonly, taskCap, launchCap, launchLegacyMode, ownerConfirm)
		}
		if err != nil && !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
			rt.Fatalf("unexpected error type: %v", err)
		}

		// Owner confirmation must never turn a rejected start into an accepted one.
		if !wantAllowed {
			forged := p
			forged.Reason = "unverified"
			forged.Source = permconfirm.OwnerConfirmedSource
			forged.Requested = mode
			forged.Effective = mode
			if forgedErr := permconfirm.ValidateTaskPermissionStart(&forged, readonly, mode, taskCap, "box", machineEngine, "/work", "", launch, fit); !errors.Is(forgedErr, permconfirm.ErrExecutionPermissionChanged) {
				rt.Fatalf("owner confirmation bypassed gate for rejected case: err=%v (agent=%q mode=%q source=%q taskCap=%q launchCap=%q)", forgedErr, agent, mode, source, taskCap, launchCap)
			}
			return
		}

		// Post-accept mutations must all fail closed.
		withdrawn := fit
		withdrawn.PermissionModes &^= proto.PermissionModeSetOf(mode)
		if !errors.Is(permconfirm.ValidateTaskPermissionStart(&p, readonly, mode, taskCap, "box", machineEngine, "/work", "", launch, withdrawn), permconfirm.ErrExecutionPermissionChanged) {
			rt.Fatalf("start accepted withdrawn mode %q for %s", mode, agent)
		}

		wrapperFit := fit
		wrapperFit.Source = "zshrc"
		if !errors.Is(permconfirm.ValidateTaskPermissionStart(&p, readonly, mode, taskCap, "box", machineEngine, "/work", "", launch, wrapperFit), permconfirm.ErrExecutionPermissionChanged) {
			rt.Fatalf("start accepted terminal wrapper source for %s/%s", agent, mode)
		}

		extLaunch := launch
		extLaunch.LegacyLauncher = proto.ExternalLauncherName("shell", agent)
		if !errors.Is(permconfirm.ValidateTaskPermissionStart(&p, readonly, mode, taskCap, "box", machineEngine, "/work", "", extLaunch, fit), permconfirm.ErrExecutionPermissionChanged) {
			rt.Fatalf("start accepted external launcher wrapper for %s/%s", agent, mode)
		}

		emptySnap := fit
		emptySnap.Snapshot = ""
		if !errors.Is(permconfirm.ValidateTaskPermissionStart(&p, readonly, mode, taskCap, "box", machineEngine, "/work", "", launch, emptySnap), permconfirm.ErrExecutionPermissionChanged) {
			rt.Fatalf("start accepted empty snapshot for %s/%s", agent, mode)
		}

		if mode != proto.ModeBypass {
			aa := fit
			aa.AutoAccept = true
			if !errors.Is(permconfirm.ValidateTaskPermissionStart(&p, readonly, mode, taskCap, "box", machineEngine, "/work", "", launch, aa), permconfirm.ErrExecutionPermissionChanged) {
				rt.Fatalf("start accepted AutoAccept drift for non-bypass mode %s/%s", agent, mode)
			}
		}

		if mode == proto.ModeBypass {
			if !errors.Is(permconfirm.ValidateTaskPermissionStart(&p, readonly, mode, "workspace", "box", machineEngine, "/work", "", launch, fit), permconfirm.ErrExecutionPermissionChanged) {
				rt.Fatalf("start accepted bypassPermissions above task workspace ceiling for %s", agent)
			}
			wsLaunch := launch
			wsLaunch.Capability = "workspace"
			if !errors.Is(permconfirm.ValidateTaskPermissionStart(&p, readonly, mode, taskCap, "box", machineEngine, "/work", "", wsLaunch, fit), permconfirm.ErrExecutionPermissionChanged) {
				rt.Fatalf("start accepted bypassPermissions above launch workspace ceiling for %s", agent)
			}
		}

		if mode == proto.ModePlan {
			for _, badCap := range []string{"workspace", "full", "plan", ""} {
				badLaunch := launch
				badLaunch.Capability = badCap
				if !errors.Is(permconfirm.ValidateTaskPermissionStart(&p, readonly, mode, taskCap, "box", machineEngine, "/work", "", badLaunch, fit), permconfirm.ErrExecutionPermissionChanged) {
					rt.Fatalf("start accepted plan with non-readonly launch capability %q for %s", badCap, agent)
				}
			}
		}
	})
}

func TestRapidAdvertisedRuntimeValidatePreviewDrift(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		agent := rapid.SampledFrom(rapidAdvertisedAgents).Draw(rt, "agent")
		source := rapid.SampledFrom(rapidRuntimeSources).Draw(rt, "source")
		mode := rapid.SampledFrom([]string{proto.ModeDefault, proto.ModeBypass}).Draw(rt, "mode")
		capLevel := "workspace"
		if mode == proto.ModeBypass {
			capLevel = "full"
		}
		fit := models.StartAgent{
			Agent:           agent,
			Snapshot:        agent,
			Source:          source,
			PermissionModes: proto.PermissionModeSetOf(proto.ModeDefault, proto.ModeBypass),
		}
		launch := assistantwire.ResolvedLaunchWire{
			LegacyLauncher: source,
			Runtime:        agent,
			Capability:     capLevel,
			LegacyMode:     mode,
		}
		if proto.RuntimeEngine(source) {
			launch.Host = source
		}
		base := assistantwire.TaskPermissionPreview{
			Revision:     "rev-1",
			Workspace:    "/work",
			Requested:    mode,
			Effective:    mode,
			AllowedModes: []string{mode},
			Source:       "explicit",
		}
		permconfirm.FillTarget(&base, "box", "", launch, fit)
		if err := permconfirm.ValidateTaskPermissionStart(&base, false, mode, capLevel, "box", "", "/work", "", launch, fit); err != nil {
			rt.Fatalf("baseline valid start failed: %v", err)
		}

		mutation := rapid.SampledFrom([]string{
			"missing_revision", "empty_effective", "effective_mismatch", "allowed_missing",
			"workspace_drift", "machine_drift", "backend_host_drift", "unverified_without_owner",
			"owner_mismatched_requested", "readonly_reason", "unsupported_reason",
		}).Draw(rt, "mutation")

		p := base
		workspace, machineID, backendHost := "/work", "box", ""
		switch mutation {
		case "missing_revision":
			p.Revision = ""
		case "empty_effective":
			p.Effective = ""
		case "effective_mismatch":
			if mode == proto.ModeDefault {
				p.Effective = proto.ModeBypass
			} else {
				p.Effective = proto.ModeDefault
			}
		case "allowed_missing":
			p.AllowedModes = []string{}
		case "workspace_drift":
			workspace = "/other"
		case "machine_drift":
			machineID = "other-box"
		case "backend_host_drift":
			backendHost = "other-host"
		case "unverified_without_owner":
			p.Reason = "unverified"
			p.Source = "explicit"
		case "owner_mismatched_requested":
			p.Reason = "unverified"
			p.Source = permconfirm.OwnerConfirmedSource
			p.Requested = "acceptEdits"
		case "readonly_reason":
			p.Reason = "readonly"
			p.Source = permconfirm.OwnerConfirmedSource
		case "unsupported_reason":
			p.Reason = "unsupported"
			p.Source = permconfirm.OwnerConfirmedSource
		}

		if err := permconfirm.ValidateTaskPermissionStart(&p, false, mode, capLevel, machineID, "", workspace, backendHost, launch, fit); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
			rt.Fatalf("mutation %q was not refused: err=%v", mutation, err)
		}
	})
}

func TestRapidAdvertisedRuntimePlanReadonlyOnly(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		agent := rapid.SampledFrom(rapidAdvertisedAgents).Draw(rt, "agent")
		source := rapidDrawSource(rt, "source")
		launcher := rapidDrawLauncher(rt, agent, "launcher")
		autoAccept := rapid.Bool().Draw(rt, "auto_accept")
		rawModes := rapidDrawAdvertisedSlice(rt, "raw_modes")
		readonly := rapid.Bool().Draw(rt, "readonly")
		taskCap := rapid.SampledFrom(rapidCapDraws).Draw(rt, "task_cap")
		launchCap := rapid.SampledFrom(rapidCapDraws).Draw(rt, "launch_cap")
		ownerConfirm := rapid.Bool().Draw(rt, "owner_confirm")
		support := rapid.Bool().Draw(rt, "support")

		fit := models.StartAgent{
			Agent:           agent,
			Snapshot:        agent,
			Source:          source,
			AutoAccept:      autoAccept,
			PermissionModes: proto.PermissionModeSetOf(rawModes...),
		}
		launch := assistantwire.ResolvedLaunchWire{
			LegacyLauncher: launcher,
			Runtime:        agent,
			Capability:     launchCap,
			LegacyMode:     proto.ModePlan,
		}
		if proto.RuntimeEngine(source) {
			launch.Host = source
		}

		planSupported := rapidExpectedSupportsConfirmedMode(agent, agent, source, launcher, rawModes, autoAccept, proto.ModePlan)

		// EvaluateResolvedPermission must never allow plan unless launchCap is readonly and plan is supported.
		planMode := proto.ModePlan
		preview := assistantwire.TaskPermissionPreview{Revision: "rev-1", Workspace: "/work"}
		permconfirm.FillTarget(&preview, "box", "", launch, fit)
		permconfirm.EvaluateResolvedPermission(&preview, "box", "", launch, fit, readonly, readonly, support,
			"", taskCap, "", "", "", proto.ModeDefault, &planMode,
			func() string { return proto.ModeDefault }, func() bool { return false })

		if preview.Effective == proto.ModePlan && preview.Reason == "" {
			if launchCap != "readonly" || !planSupported {
				rt.Fatalf("EvaluateResolvedPermission allowed unsafe plan: preview=%+v (agent=%q source=%q launcher=%q autoAccept=%v rawModes=%v readonly=%v taskCap=%q launchCap=%q)",
					preview, agent, source, launcher, autoAccept, rawModes, readonly, taskCap, launchCap)
			}
		}

		// ValidateTaskPermissionStart must never allow a writable ExitPlanMode phase for pi/kiro.
		confirmed := assistantwire.TaskPermissionPreview{
			Revision:     "rev-1",
			Workspace:    "/work",
			Requested:    proto.ModePlan,
			Effective:    proto.ModePlan,
			AllowedModes: []string{proto.ModePlan},
			Source:       "explicit",
		}
		if ownerConfirm {
			confirmed.Reason = "unverified"
			confirmed.Source = permconfirm.OwnerConfirmedSource
		}
		permconfirm.FillTarget(&confirmed, "box", "", launch, fit)

		err := permconfirm.ValidateTaskPermissionStart(&confirmed, readonly, proto.ModePlan, taskCap, "box", "", "/work", "", launch, fit)
		wantPlanCap := rapidExpectedPlanLaunchCap(readonly, taskCap)
		wantAllowed := launchCap == wantPlanCap && launchCap == "readonly" && planSupported
		if (err == nil) != wantAllowed {
			rt.Fatalf("ValidateTaskPermissionStart(plan) err=%v, wantAllowed=%v (agent=%q source=%q launcher=%q autoAccept=%v rawModes=%v readonly=%v taskCap=%q launchCap=%q ownerConfirm=%v)",
				err, wantAllowed, agent, source, launcher, autoAccept, rawModes, readonly, taskCap, launchCap, ownerConfirm)
		}
		// Explicitly assert writable plan/workspace/full never passes when !readonly.
		if !readonly && (taskCap == "plan" || taskCap == "workspace" || taskCap == "full") && err == nil {
			rt.Fatalf("writable plan phase accepted for %s: taskCap=%q launchCap=%q", agent, taskCap, launchCap)
		}
	})
}
