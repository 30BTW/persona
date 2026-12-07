package assistant

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/fleetview"
)

var (
	interactionText = fleetview.InteractionText
	endedText       = fleetview.EndedText
	resolutionText  = fleetview.ResolutionText
	answerText      = fleetview.AnswerText
)

// cmpOr is s, or fallback when s is blank. The models component keeps its own (#23574).
func cmpOr(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}
