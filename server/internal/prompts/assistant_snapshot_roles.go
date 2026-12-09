package prompts

import (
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
}

// SetRoleCatalog projects the role catalog onto compact, single-line snapshot fields.
func (out *Snapshot) SetRoleCatalog(profile assistantwire.ModelProfile, defaultRole string) {
	out.ModelProfile = nil
	out.DefaultRole = defaultRole
	if profile.ID != "" {
		out.ModelProfile = &SnapshotProfile{ID: profile.ID, Name: profile.Name, Gone: profile.Name == ""}
	}
	out.Roles = make([]SnapshotRole, 0, len(profile.Tiers))
	for _, handle := range slices.Sorted(maps.Keys(profile.Tiers)) {
		tier := profile.Tiers[handle]
		binding := tier.First()
		display := textfmt.Clip(textfmt.OneLine(tier.DisplayName), 36)
		if strings.EqualFold(display, handle) {
			display = ""
		}
		out.Roles = append(out.Roles, SnapshotRole{
			Handle: handle, Name: display, Description: textfmt.Clip(textfmt.OneLine(tier.Description), 100),
			Launcher: textfmt.Clip(textfmt.OneLine(binding.Launcher), 32), Model: textfmt.Clip(textfmt.OneLine(binding.Model), 44),
			Effort: binding.Effort, Speed: binding.Speed,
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
		// The first candidate, with how many others follow it: the whole list would grow every turn's snapshot.
		out.Tiers = append(out.Tiers, SnapshotTier{Name: name, Launcher: t.Launcher, Model: t.Model, Effort: t.Effort, Speed: t.Speed,
			PermissionMode: t.PermissionMode, Description: t.Description, More: len(t.List()) - 1, Aliases: t.Aliases})
	}
	return out
}
