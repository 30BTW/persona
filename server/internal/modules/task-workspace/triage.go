package taskworkspace

import (
	"bytes"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/modapi"
)

// errOwnerWordsTriageValue is the Check error, which the model reads: English. The approval card's line (Describe) is
// in the owner's language, through the host's catalog (Prompts().Translate; the module reaches Persona only through
// modapi, TestModulesUseOnlyTheSPI).
var errOwnerWordsTriageValue = errors.New("Use true or false, or null to restore the default (off).")

func ownerWordsTriageSetting(prompts modapi.PromptPort) modapi.Setting {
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
		Describe: func(value json.RawMessage, lang string) string {
			if string(value) == "true" {
				return prompts.Translate(lang, "assistant-settings_tool.owner_words_triage_on", nil)
			}
			return prompts.Translate(lang, "assistant-settings_tool.owner_words_triage_off", nil)
		},
	}
}
