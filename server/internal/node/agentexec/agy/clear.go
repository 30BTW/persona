package agy

import (
	"slices"

	"github.com/nwverse/persona/server/internal/proto"
)

// ClearEffort resolves the effort an Antigravity same-id clear restart keeps.
// catalogFound says whether the launcher catalog lists model; catalogEfforts
// are its accepted levels. It is a pure rule over the evidence the root read.
func ClearEffort(model, prevEffort, modesEffort, modesEffortModel string, hasModesModel, catalogFound bool, catalogEfforts []string) string {
	if proto.IsOrchestratorModelID(model) {
		return ""
	}
	if e := ModelEffort(model); e != "" {
		return e
	}
	effort := prevEffort
	if modesEffort != "" && (modesEffortModel == "" || model == "" || SameModel(model, modesEffortModel)) {
		effort = modesEffort
	} else if hasModesModel {
		// setAgyPaneModes always reconciles effort on a model switch; an empty modes.Effort means none applies.
		effort = ""
	}
	if model != "" && effort != "" && catalogFound && (len(catalogEfforts) == 0 || !slices.Contains(catalogEfforts, effort)) {
		return ""
	}
	return effort
}
