package outboundhooks

import (
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/outboundhookwire"
)

// Contributors lists every enabled, healthy installation whose effective
// manifest declares an outbound contribution. It needs no live process, so
// model-route discovery works in trimmed/core-only builds.
//
// Snapshots arrive id-sorted; the stable trusted-builtin grouping keeps the
// verified original built-in and its same-id takeover ahead of other installs,
// preserving the full-build owner choice without any self-reported priority.
func Contributors(snapshots []*extension.Extension) []outboundhookwire.Contributor {
	exts := slices.Clone(snapshots)
	sort.SliceStable(exts, func(i, j int) bool {
		return exts[i].Record.TrustedBuiltin() && !exts[j].Record.TrustedBuiltin()
	})
	out := make([]outboundhookwire.Contributor, 0, len(exts))
	for _, ext := range exts {
		if ext == nil || ext.Manifest == nil || !ext.Record.Enabled || ext.Problem != "" {
			continue
		}
		items := ext.OutboundItems()
		if len(items) == 0 {
			continue
		}
		surfaces := make([]outboundhookwire.Surface, 0, len(items))
		for _, item := range items {
			for _, surface := range item.Surfaces {
				surfaces = append(surfaces, outboundhookwire.Surface(surface))
			}
		}
		storageKey := ext.Record.StorageKey()
		if strings.TrimSpace(storageKey) == "" {
			storageKey = ext.Record.ID
		}
		// Same grant predicate as extension model calls: the models scope must
		// be held by this current installation. Deterministic hooks are
		// unaffected; only model-slot discovery uses this flag.
		modelsGranted := slices.Contains(ext.Record.Granted.Hub, extension.ScopeModels)
		out = append(out, outboundhookwire.Contributor{
			ID:            outboundhookwire.ContributorID(ext.Record.ID),
			StorageKey:    outboundhookwire.ContributorID(storageKey),
			Surfaces:      surfaces,
			ModelsGranted: modelsGranted,
		})
	}
	return out
}
