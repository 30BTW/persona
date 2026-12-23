package prompts

import (
	"cmp"
	"maps"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// SnapshotRole is the concise description of an enabled collaboration role in an assistant snapshot.
type SnapshotRole struct {
	Handle, Name, Description      string
	Launcher, Model, Effort, Speed string
	FallbackModels                 []string
	// Readonly is the role's hard read-only contract; DelegationMode is "always" when its work should be handed to
	// an Agent on it rather than done in the conversation ("prefer", the default, is left out of the snapshot).
	PipelineKind   string
	Readonly       bool
	DelegationMode string
	// BriefingStyle is the role's non-default briefing granularity ("outcome" or "guided"); "" leaves the global
	// policy and the model's judgment in charge and adds no marker.
	BriefingStyle string
}

// snapshotRoleKind derives the role's default pipeline stage kind without altering the stored direct-dispatch
// read-only contract (tier.Readonly).
func snapshotRoleKind(handle string, tier assistantwire.ModelTier) assistantwire.RolePipelineStageKind {
	if tier.PipelineKind.Valid() {
		return tier.PipelineKind
	}
	switch handle {
	case "codeinsight":
		return assistantwire.RolePipelineStageKindInvestigate
	case "review":
		return assistantwire.RolePipelineStageKindReview
	case "qa", "verify":
		return assistantwire.RolePipelineStageKindVerify
	case "architect", "design":
		return assistantwire.RolePipelineStageKindDesign
	default:
		if tier.Readonly {
			return assistantwire.RolePipelineStageKindInvestigate
		}
		return assistantwire.RolePipelineStageKindImplement
	}
}

func snapshotFallbackModels(cands []assistantwire.TierCandidate, includeExecution bool) []string {
	if len(cands) <= 1 {
		return nil
	}
	out := make([]string, 0, len(cands)-1)
	for _, c := range cands[1:] {
		label := textfmt.Clip(textfmt.OneLine(c.Model), 44)
		if includeExecution {
			launcher := textfmt.Clip(textfmt.OneLine(cmp.Or(c.Launcher, c.Runtime)), 32)
			if c.Runtime != "" && !strings.EqualFold(c.Runtime, launcher) {
				launcher += " · " + c.Runtime
			}
			fields := []string{launcher, label, c.Effort}
			label = strings.Join(slices.DeleteFunc(fields, func(s string) bool { return s == "" }), " · ")
		} else if c.Runtime != "" {
			fields := []string{textfmt.Clip(textfmt.OneLine(c.Runtime), 32), label, c.Effort}
			label = strings.Join(slices.DeleteFunc(fields, func(s string) bool { return s == "" }), " · ")
		} else if label != "" {
			if c.Effort != "" {
				label += " · " + c.Effort
			}
		} else {
			label = textfmt.Clip(textfmt.OneLine(c.Launcher), 32)
		}
		if label != "" {
			out = append(out, label)
		}
	}
	return out
}

// BriefingHint is one role's non-default briefing granularity for the direct prompt profile's compact line.
type BriefingHint struct {
	Handle string
	Style  string // canonical "outcome" or "guided"
}

// SetBriefingHints projects only roles with an explicit, canonical briefing style, in handle order, for the direct
// snapshot's one-line hint. It never emits empty/default styles so a profile with no explicit granularity adds nothing.
func (out *Snapshot) SetBriefingHints(profile assistantwire.ModelProfile) {
	out.BriefingHints = nil
	for _, handle := range slices.Sorted(maps.Keys(profile.Tiers)) {
		if handle == assistantwire.SuperviseRole {
			continue
		}
		style, ok := assistantwire.CanonicalBriefingStyle(profile.Tiers[handle].BriefingStyle)
		if !ok || style == "" {
			continue
		}
		out.BriefingHints = append(out.BriefingHints, BriefingHint{Handle: handle, Style: style})
	}
}

// SetRoleCatalog projects the role catalog onto compact, single-line snapshot fields.
func (out *Snapshot) SetRoleCatalog(profile assistantwire.ModelProfile, defaultRole string) {
	out.CollaborationRoles = true
	out.ModelProfile = nil
	out.DefaultRole = defaultRole
	if profile.ID != "" {
		out.ModelProfile = &SnapshotProfile{ID: profile.ID, Name: profile.Name, Gone: profile.Name == ""}
	}
	out.Roles = make([]SnapshotRole, 0, len(profile.Tiers))
	for _, handle := range slices.Sorted(maps.Keys(profile.Tiers)) {
		if handle == assistantwire.SuperviseRole {
			continue
		}
		tier := profile.Tiers[handle]
		briefingStyle, _ := assistantwire.CanonicalBriefingStyle(tier.BriefingStyle)
		binding := tier.First()
		display := textfmt.Clip(textfmt.OneLine(tier.DisplayName), 36)
		if strings.EqualFold(display, handle) {
			display = ""
		}
		kind := snapshotRoleKind(handle, tier)
		out.Roles = append(out.Roles, SnapshotRole{
			Handle: handle, Name: display, Description: textfmt.Clip(textfmt.OneLine(tier.Description), 100),
			Launcher: textfmt.Clip(textfmt.OneLine(binding.Launcher), 32), Model: textfmt.Clip(textfmt.OneLine(binding.Model), 44),
			Effort: binding.Effort, Speed: binding.Speed, FallbackModels: snapshotFallbackModels(tier.List(), true),
			PipelineKind: string(kind), Readonly: tier.Readonly, DelegationMode: textfmt.OneLine(tier.Delegation()),
			BriefingStyle: textfmt.OneLine(briefingStyle),
		})
	}
}

// ModelProfileSnapshot projects the active profile's compact configuration for the original snapshot.
func ModelProfileSnapshot(p *assistantwire.ModelProfile, active string, err error) *SnapshotProfile {
	switch {
	case err != nil:
		return &SnapshotProfile{Unreadable: true}
	case p == nil && active != "":
		return &SnapshotProfile{ID: active, Gone: true}
	case p == nil:
		return nil
	}
	out := &SnapshotProfile{ID: p.ID, Name: p.Name}
	for _, name := range slices.Sorted(maps.Keys(p.Tiers)) {
		t := p.Tiers[name]
		list := t.List()
		first := t.First()
		out.Tiers = append(out.Tiers, SnapshotTier{Name: name, Launcher: first.Launcher, Runtime: first.Runtime, Model: first.Model, Effort: first.Effort, Speed: first.Speed,
			PermissionMode: first.PermissionMode, Description: t.Description, More: len(list) - 1, FallbackModels: snapshotFallbackModels(list, false), Aliases: t.Aliases})
	}
	return out
}
