package taskworkspace

import (
	"bytes"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

func ownerWordsTriageSetting() modapi.Setting {
	check := func(proposed json.RawMessage) (json.RawMessage, error) {
		value := bytes.Trim(proposed, " \t\r\n")
		switch string(value) {
		case "true", "false":
			return value, nil
		case "null":
			return nil, nil
		default:
			return nil, i18n.ErrEnglish("assistant-settings_tool.owner_words_triage_invalid")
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
				return i18n.T(i18n.En, "assistant-settings_tool.owner_words_triage_on")
			}
			return i18n.T(i18n.En, "assistant-settings_tool.owner_words_triage_off")
		},
	}
}
