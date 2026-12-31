package modelpool

import "cmp"

// StoppedChoice is the mode, effort and model a stopped session would resume with. The zero value has none of them.
type StoppedChoice struct{ mode, effort, model string }

// NewStoppedChoice takes the model last picked in the app, else the one on record.
func NewStoppedChoice(mode, effort, pickedModel, recordedModel string) StoppedChoice {
	return StoppedChoice{mode: mode, effort: effort, model: cmp.Or(pickedModel, recordedModel)}
}

// ChangedBy says that a pick asks for something else. An empty mode, effort or model is not picked; stored is what the
// picked model resolved to, "" for the launcher's default.
func (c StoppedChoice) ChangedBy(mode, effort, model, stored string) bool {
	return mode != "" && mode != c.mode || effort != "" && effort != c.effort || model != "" && stored != c.model
}
