package extwire

// The routes of a voice call going on now that an extension's token may call: reporting and ending its own call
// (assistant.live_calls.report, docs/assistant/voice.md "Calls going on now"). Listing the calls and ending one from
// another device stay with full credentials.
func init() {
	addRouteScopes(map[string]string{
		"PUT /api/v1/assistant/live-calls/{id}":    ScopeAssistantLiveCallsReport,
		"DELETE /api/v1/assistant/live-calls/{id}": ScopeAssistantLiveCallsReport,
	})
}
