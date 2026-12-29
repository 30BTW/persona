//go:build !persona_core_only

package all

import (
	_ "embed"

	"github.com/nwverse/persona/server/internal/extension"
)

//go:embed retired_manifests/cache-monitor.json
var retiredCacheMonitorManifest []byte

//go:embed retired_manifests/weekly-review.json
var retiredWeeklyReviewManifest []byte

// Core never shipped these programs. Full keeps their data migrations after removal.
func init() {
	entries := retiredBuiltins(extension.NewRetiredEvidence(extension.RetiredEvidencePriorManager, ""))
	entries["cache-monitor"] = extension.NewRetiredImport(retiredCacheMonitorManifest)
	entries["weekly-review"] = extension.NewRetiredImport(retiredWeeklyReviewManifest)
	extension.SetRetiredBuiltins(entries, programInBuild)
}
