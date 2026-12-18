package featurechanneladapt

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistant/featurechannel"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
)

// managerField is one manager setting that stores the owner's choice for a feature.
type managerField struct {
	name    string
	feature featurechannel.Feature
}

// FromSettings is what every registered feature is for a manager on channel c, whose owner chose the Labs choices in
// labs and the settings in r. A field that stores no registered feature's choice, or a feature managerFields lists
// that neither holds, is a defect: the manager's settings and spec/features.yaml disagree.
func FromSettings(c featurechannel.Channel, labs assistantwire.UILabs, r Record) featurechannel.Features {
	raw, err := json.Marshal(labs)
	if err != nil {
		defect.Raise("featurechanneladapt.FromSettings", "the Labs choices do not encode: "+err.Error())
	}
	all := map[string]*bool{}
	if err := json.Unmarshal(raw, &all); err != nil {
		defect.Raise("featurechanneladapt.FromSettings", "the Labs choices do not decode: "+err.Error())
	}
	for name, choice := range r.fields() {
		if _, twice := all[name]; twice {
			defect.Raise("featurechanneladapt.FromSettings", "a setting given twice: "+name)
		}
		all[name] = choice
	}
	choices := featurechannel.NewChoices(c)
	for _, field := range managerFields() {
		choice, held := all[field.name]
		if !held {
			defect.Raise("featurechanneladapt.FromSettings", "no setting for the feature stored in "+field.name)
		}
		if choice != nil {
			choices = choices.WithOverride(field.feature, toggle(*choice))
		}
		delete(all, field.name)
	}
	for name := range all {
		defect.Raise("featurechanneladapt.FromSettings", "a setting that stores no registered feature's choice: "+name)
	}
	return featurechannel.Decide(featurechannel.RegistryAll(), choices)
}

// toggle is on for true and off for false.
func toggle(on bool) featurechannel.Toggle {
	if on {
		return featurechannel.ToggleOn()
	}
	return featurechannel.ToggleOff()
}
