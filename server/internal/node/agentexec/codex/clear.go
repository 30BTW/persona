package codex

import (
	"cmp"
	"slices"
)

// ClearModelEffort resolves the model and reasoning effort a Codex clear
// restart starts with, carrying forward the next turn's pending settings over
// the live thread and the startup values. haveLevels says whether a catalog or
// running process lists the model's accepted levels; an empty list or an
// unknown effort drops the effort. resetFingerprint reports a model change.
func ClearModelEffort(model, effort, pendingModel, pendingEffort, threadModel, threadEffort, prevModel string,
	levels []string, haveLevels bool) (newModel, newEffort string, resetFingerprint bool) {
	newModel = cmp.Or(pendingModel, threadModel, model)
	newEffort = cmp.Or(pendingEffort, threadEffort, effort)
	if haveLevels && (len(levels) == 0 || (newEffort != "" && !slices.Contains(levels, newEffort))) {
		newEffort = ""
	}
	return newModel, newEffort, newModel != prevModel
}
