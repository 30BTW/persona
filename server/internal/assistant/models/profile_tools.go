package models

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/devices"
)

// ToolPorts are what the model tools ask of the owner's approvals and of the assistant's own settings.
type ToolPorts = toolPorts

type toolPorts struct {
	// Approval takes the owner's one-time approval of exactly this change, nil when the owner gave none and the call
	// is an ordinary one.
	Approval func(ctx context.Context, machine, self, tool string, args json.RawMessage) (*ToolApproval, error)
	// Capture, Remove and ImportLauncher ask the owner on a settings card (persona_settings' own) before they write.
	Capture        func(ctx context.Context, machine, self string, args json.RawMessage) (string, error)
	Remove         func(ctx context.Context, machine, self, tool string, args json.RawMessage) (string, error)
	ImportLauncher func(ctx context.Context, machine, self string, args json.RawMessage) (string, error)
	// AssistantMachine is the computer the assistant runs on; WithDevices makes the reads under ctx share one list of
	// the computers.
	AssistantMachine func(ctx context.Context) string
	WithDevices      func(ctx context.Context) context.Context
}

// ToolApproval is an approval a tool call has taken: the change exactly as the owner saw it, and how the call says what
// came of it.
type ToolApproval = toolApproval

type toolApproval struct {
	Revision        *int64
	Display, Digest string
	// Finish records the outcome and is the call's answer. written says the change was saved even though err is set.
	Finish func(ctx context.Context, text string, written bool, err error) (string, error)
}

// modelTools are the model profiles', the probe's and the launcher import's tools in the order the assistant lists
// them. A tool's description and schema are in internal/prompts; the checks every call passes first are
// package assistant's.
var modelTools = []struct {
	name   string
	answer func(m toolModule, ctx context.Context, machine, self, name string, args json.RawMessage) (string, error)
}{
	{"model_profiles_list", toolModule.profiles},
	{"model_profile_get", toolModule.profiles},
	{"model_profile_switch", toolModule.changeProfile},
	{"model_profile_rollback", toolModule.changeProfile},
	{"model_profile_capture", toolModule.capture},
	{"model_profile_deactivate", toolModule.remove},
	{"model_profile_clear", toolModule.remove},
	{"model_probe", toolModule.probe},
	{"launcher_import", toolModule.importLauncher},
}

// ToolNames are the names of the model tools, in the order the assistant lists them.
func ToolNames() []string {
	names := make([]string, 0, len(modelTools))
	for _, t := range modelTools {
		names = append(names, t.name)
	}
	return names
}

type toolModule struct {
	c     *Component
	ports toolPorts
}

// NewToolModule is the kernel module that answers c's tools.
func NewToolModule(c *Component, ports ToolPorts) seam.Module { return toolModule{c: c, ports: ports} }

func (toolModule) Name() seam.ModuleName { return seam.NewModuleName("model-tools") }

func (m toolModule) Register(k seam.Kernel) {
	for _, t := range modelTools {
		k.Tool(seam.NewTool(t.name, func(ctx context.Context, args json.RawMessage) (string, error) {
			machine, self := platform.ToolCallerFromContext(ctx)
			return t.answer(m, ctx, machine, self, t.name, args)
		}))
	}
}

func (m toolModule) capture(ctx context.Context, machine, self, _ string, args json.RawMessage) (string, error) {
	return m.ports.Capture(ctx, machine, self, args)
}

func (m toolModule) remove(ctx context.Context, machine, self, name string, args json.RawMessage) (string, error) {
	return m.ports.Remove(ctx, machine, self, name, args)
}

func (m toolModule) probe(ctx context.Context, _, _, _ string, args json.RawMessage) (string, error) {
	return m.c.ToolModelProbe(ctx, args)
}

func (m toolModule) importLauncher(ctx context.Context, machine, self, _ string, args json.RawMessage) (string, error) {
	return m.ports.ImportLauncher(ctx, machine, self, args)
}

type profileToolInput struct {
	ID string `json:"id"`
}

// The profile tools expose the same operations as settings, without copying credentials into model context.

// profiles answers model_profiles_list and model_profile_get.
func (m toolModule) profiles(ctx context.Context, machine, _, name string, args json.RawMessage) (string, error) {
	var in profileToolInput
	if err := json.Unmarshal(args, &in); err != nil {
		return "", err
	}
	v, err := m.c.ModelProfilesView(ctx)
	if err != nil {
		return "", err
	}
	var result any = v
	if name == "model_profiles_list" {
		if profiles := m.withQuotaWarnings(ctx, machine, v.Profiles); profiles != nil {
			result = struct {
				ModelProfilesView
				Profiles []profileToolView `json:"profiles"`
			}{v, profiles}
		}
	} else {
		i := slices.IndexFunc(v.Profiles, func(p ModelProfileView) bool { return p.ID == in.ID })
		if i < 0 {
			return "", ErrModelProfileNotFound
		}
		result = v.Profiles[i]
		if profiles := m.withQuotaWarnings(ctx, machine, v.Profiles[i:i+1]); profiles != nil {
			result = profiles[0]
		}
	}
	raw, err := json.Marshal(result)
	return string(raw), err
}

// changeProfile answers model_profile_switch and model_profile_rollback: with the owner's approval exactly the change
// they saw, and an outcome recorded whatever happens; without one the ordinary change.
func (m toolModule) changeProfile(ctx context.Context, machine, self, name string, args json.RawMessage) (string, error) {
	var in profileToolInput
	if err := json.Unmarshal(args, &in); err != nil {
		return "", err
	}
	approval, err := m.ports.Approval(ctx, machine, self, name, args)
	if err != nil {
		return "", err
	}
	finish := func(text string, written bool, err error) (string, error) {
		if approval == nil {
			return text, err
		}
		return approval.Finish(ctx, text, written, err)
	}
	by := ProfileActor{Kind: "assistant"}
	switch {
	case name == "model_profile_switch" && in.ID == "":
		err = errors.New("id is required; use model_profiles_list")
	case name == "model_profile_switch" && approval != nil:
		_, err = m.c.ApplyApprovedModelProfileSwitch(ctx, in.ID, by, approval.Revision, approval.Display, approval.Digest)
	case name == "model_profile_switch":
		_, err = m.c.ApplyModelProfile(ctx, in.ID, by)
	case approval != nil:
		_, err = m.c.ApplyApprovedModelProfileRollback(ctx, by, approval.Revision, approval.Display, approval.Digest)
	default:
		_, err = m.c.RollbackModelProfile(ctx, by)
	}
	if err != nil {
		return finish("", false, err)
	}
	v, err := m.c.ModelProfilesView(ctx)
	if err != nil {
		return finish("", true, err)
	}
	raw, err := json.Marshal(v)
	return finish(string(raw), true, err)
}

// Only the planning tools add warnings to the shared profile view.
type profileToolView struct {
	ModelProfileView
	QuotaWarnings ProfileQuotaWarnings `json:"quota_warnings,omitempty"`
}

func (m toolModule) withQuotaWarnings(ctx context.Context, machine string, profiles []ModelProfileView) []profileToolView {
	if !slices.ContainsFunc(profiles, func(p ModelProfileView) bool { return len(p.Tiers) > 0 }) {
		return nil
	}
	ctx = devices.WithCachedUsage(ctx)
	// An empty usage snapshot still leaves the in-memory gateway inventory and capacity available.
	accounts := m.c.UsageAccounts(ctx)
	ctx = m.ports.WithDevices(ctx)
	if machine == "" {
		machine = m.ports.AssistantMachine(ctx) // also used by ModelProfileCandidates
	}
	now := time.Now().UTC()
	// Keep the original JSON field order when there are no warnings.
	warnings := m.c.ProfileWarnings(ctx, machine, accounts, now, profiles)
	if warnings == nil {
		return nil
	}
	views := make([]profileToolView, len(profiles))
	for i, p := range profiles {
		views[i] = profileToolView{ModelProfileView: p, QuotaWarnings: warnings[i]}
	}
	return views
}
