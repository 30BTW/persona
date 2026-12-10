package apierr

import "github.com/nwverse/persona/server/internal/i18n"

func dialogOpenWords(body map[string]any) (string, i18n.Args) {
	agent, _ := body["session_id"].(string)
	dialog, _ := body["dialog"].(string)
	if agent != "" && dialog != "" && body["delivered"] == "none" {
		return "rpc-errors.dialog_open_agent", i18n.Args{"agent": agent, "dialog": dialog}
	}
	return "rpc-errors.dialog_open", nil
}
