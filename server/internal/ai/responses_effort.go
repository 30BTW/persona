package ai

import (
	"encoding/json"
	"net/url"
	"slices"
	"strings"
)

// KnownConnectionEfforts returns exact effort lists for models whose provider and API are known. A relay with
// the same model ID has its own capabilities. The settings page uses this same list as requests and probes.
func KnownConnectionEfforts(base, api string) map[string][]string {
	path := "responses"
	switch api {
	case "chat":
		path = "chat/completions"
	case "responses":
	default:
		return nil
	}
	u, err := url.Parse(apiEndpoint(base, path))
	if err != nil || !strings.EqualFold(u.Scheme, "https") || !strings.EqualFold(u.Hostname(), "api.openai.com") ||
		(u.Port() != "" && u.Port() != "443") || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		u.Path != "/v1/"+path {
		return nil
	}
	return map[string][]string{"chat-latest": {"medium"}}
}

// ConnectionReasoningEffort leaves an unsupported saved effort to the provider default. Unknown models keep the
// request as configured so a compatible provider can apply it.
func ConnectionReasoningEffort(base, api, model, effort string) string {
	if supported := KnownConnectionEfforts(base, api)[model]; len(supported) > 0 {
		effort = strings.ToLower(strings.TrimSpace(effort))
		if !slices.Contains(supported, effort) {
			return ""
		}
	}
	return effort
}

// ResponsesRejectsOff checks an explicit Responses parameter error. Omitting a rejected Off is safe before a
// stream begins. Other values, unrelated parameter errors and provider policy errors keep their original result.
func ResponsesRejectsOff(raw []byte, effort string) bool {
	if !ChatNoThinking(effort) || HasRecognizedErrorCode(raw) {
		return false
	}
	var envelope struct {
		Error struct {
			Code    string `json:"code"`
			Param   string `json:"param"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &envelope) != nil {
		return false
	}
	problem := envelope.Error
	message := strings.ToLower(problem.Message)
	return problem.Param == "reasoning.effort" && (problem.Code == "unsupported_value" || problem.Code == "invalid_value") &&
		strings.Contains(message, "none") && !strings.Contains(message, "ceiling")
}
