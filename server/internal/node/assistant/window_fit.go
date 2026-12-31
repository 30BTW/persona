package assistant

import "github.com/nwverse/persona/server/internal/node/assistantrecovery"

// W122WindowFitValues computes the fit need (tokens the last request needs
// room to answer) and prefer (the asked model's window) from the conversation
// token count, the transcript-recorded window and the launcher catalog.
func W122WindowFitValues(windows map[string]int, tokens, recorded int, configured, resolved, current string) (need, prefer int) {
	need = assistantrecovery.WindowNeed(tokens)
	prefer = assistantrecovery.PreferWindow(windows, recorded, configured, resolved, current)
	return need, prefer
}
