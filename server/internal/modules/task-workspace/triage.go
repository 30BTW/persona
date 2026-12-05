package taskworkspace

import (
	"bytes"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/modapi"
)

// The triage setting's words are English, as the module's other setting's (progress.go): the model reads the Check
// error, and the approval card shows Describe's line. The module reaches Persona only through modapi, which has no
// catalog (TestModulesUseOnlyTheSPI).
var errOwnerWordsTriageValue = errors.New("Use true or false, or null to restore the default (off).")

func ownerWordsTriageSetting() modapi.Setting {
	check := func(proposed json.RawMessage) (json.RawMessage, error) {
		value := bytes.Trim(proposed, " \t\r\n")
		switch string(value) {
		case "true", "false":
			return value, nil
		case "null":
			return nil, nil
		default:
			return nil, errOwnerWordsTriageValue
		}
	}
	return modapi.Setting{
		Key: modapi.OwnerWordsTriageEnabledKey,
		Value: func(stored json.RawMessage) json.RawMessage {
			value, _ := check(stored)
			if value == nil {
				return json.RawMessage("false")
			}
			return value
		},
		Check: check,
		Describe: func(value json.RawMessage) string {
			if string(value) == "true" {
				return "on (create tasks from recent messages)"
			}
			return "off (default, skip automatic task creation)"
		},
	}
}
