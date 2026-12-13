package assistantwire

import (
	"bytes"
	"errors"
)

// LabChoice keeps an unset preference distinct from a saved opt-out.
// Existing clients read and write null, false and true.
type LabChoice uint8

const (
	LabUnset LabChoice = iota
	LabOff
	LabOn
)

func (c LabChoice) MarshalJSON() ([]byte, error) {
	switch c {
	case LabUnset:
		return []byte("null"), nil
	case LabOff:
		return []byte("false"), nil
	case LabOn:
		return []byte("true"), nil
	default:
		return nil, errors.New("invalid Lab choice")
	}
}

func (c *LabChoice) UnmarshalJSON(data []byte) error {
	switch string(bytes.TrimSpace(data)) {
	case "null":
		*c = LabUnset
	case "false":
		*c = LabOff
	case "true":
		*c = LabOn
	default:
		return errors.New("Lab choice must be a boolean or null")
	}
	return nil
}

// LabChoiceOf converts a nullable expected_ui_labs entry to its stored value.
func LabChoiceOf(v *bool) LabChoice {
	if v == nil {
		return LabUnset
	}
	if *v {
		return LabOn
	}
	return LabOff
}

// UILabs advertises support with null until a device saves an explicit choice.
// Older managers omit the field, so clients can keep using browser preferences.
type UILabs struct {
	FocusedDirections *bool     `json:"focused_directions"`
	TaskDetailTabs    LabChoice `json:"task_detail_tabs"`
	RPGRoleIcons      LabChoice `json:"rpg_role_icons"`
}
