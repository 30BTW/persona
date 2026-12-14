package assistantwire

import "github.com/nwverse/persona/server/internal/proto"

type LabChoice = proto.OptionalBool

const (
	LabUnset = proto.BoolUnset
	LabOff   = proto.BoolFalse
	LabOn    = proto.BoolTrue
)

// LabChoiceOf converts a nullable expected_ui_labs entry to its stored value.
func LabChoiceOf(v *bool) LabChoice {
	if v == nil {
		return LabUnset
	}
	return proto.BoolOf(*v)
}

// UILabs advertises support with null until a device saves an explicit choice.
// Older managers omit the field, so clients can keep using browser preferences.
type UILabs struct {
	FocusedDirections LabChoice `json:"focused_directions"`
	TaskDetailTabs    LabChoice `json:"task_detail_tabs"`
	RPGRoleIcons      LabChoice `json:"rpg_role_icons"`
}
