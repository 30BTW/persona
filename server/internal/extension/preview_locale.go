package extension

import (
	"slices"

	"github.com/nwverse/persona/server/internal/i18n"
)

// In returns a presentation copy of a staged preview. Consent digests, manifests, staging data and
// the captured old manifest stay unchanged, so switching languages never changes what gets installed.
func (pv *Preview) In(l i18n.Lang) *Preview {
	return pv.ForViewer(l, false)
}

// ForViewer never puts retained metadata on a shared preview or an operation event.
func (pv *Preview) ForViewer(l i18n.Lang, owner bool) *Preview {
	if pv == nil || l == "" && !owner {
		return pv
	}
	out := *pv
	if owner {
		out.Reconnect = pv.offer
	}
	if pv.Manifest != nil && pv.l10n != nil {
		// a copy of the manifest with the name and description in l (#897); the one approved is pv.Manifest's
		m := *pv.Manifest
		m.Name, m.Description = pv.l10n.Name(l, m.Name), pv.l10n.Description(l, m.Description)
		out.Manifest = &m
	}
	if pv.Manifest != nil {
		// Regenerate the consent lines in l with the package's l10n so extension-authored titles (the schedules
		// job titles) translate too. This is a presentation copy only: pv.Manifest, pv.previous and pv.Digest are
		// shared and never rewritten, so switching languages cannot change what gets installed.
		out.Permissions = ExplainWithTranslations(l, pv.Manifest, pv.config, pv.l10n)
		if pv.previous != nil {
			out.AddedPermissions = AddedWithTranslations(l, pv.previous, pv.Manifest, pv.config, pv.l10n)
		}
	}
	if pv.RenameFrom != "" && pv.Manifest != nil {
		out.Warnings = slices.Clone(pv.Warnings)
		for i, warning := range out.Warnings {
			out.Warnings[i] = i18n.ExtensionStatusText(l, warning)
		}
		notice := i18n.T(l, "extension-identity.confirmation", i18n.Args{"from": pv.RenameFrom, "to": pv.Manifest.ID})
		if !slices.Contains(out.Warnings, notice) {
			out.Warnings = append([]string{notice}, out.Warnings...)
		}
	}
	if pv.Bundle != nil {
		out.Bundle = make([]*Preview, len(pv.Bundle))
		for i, child := range pv.Bundle {
			out.Bundle[i] = child.ForViewer(l, owner)
		}
	}
	return &out
}
