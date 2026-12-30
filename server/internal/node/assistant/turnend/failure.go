// Package turnend reads how a turn of Claude Code ended off what it prints (its stream-json output): as a failure, or
// after work with no reply.
//
//persona:layer library
package turnend

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/steerrest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Failure is how a Claude assistant turn failed, read off its stream-json result (#4669): its text (redact takes
// secrets, URLs and addresses out) and kind, "" when it did not fail. It failed when the result is flagged is_error with
// words in it, or when its whole answer is a model-service error line (assistantwire.ErrorOnlyText: "Invalid API key ·
// Fix external API key" can come as an ordinary result). An interrupt the user asked for is no failure, nor is an
// is_error result with no words (nothing to say what went wrong). kinds is what the transcript said of the turn
// (claudeResultKinds); its kind wins, else an auth, image-limit or context-overflow error is the user's to fix
// (TurnErrorUser, no automatic Continue or retry; #13045, #24951).
func Failure(isError bool, result string, kinds []string, redact func(string) string) (text, kind string) {
	r := strings.TrimSpace(result)
	if r == "" || steerrest.InterruptedResult(r) {
		return "", ""
	}
	if !isError && !assistantwire.ErrorOnlyText(r) {
		return "", ""
	}
	text = textfmt.ClipText(redact(r), 400)
	if len(kinds) > 0 && kinds[0] != "" {
		return text, kinds[0]
	}
	if assistantwire.UserTurnErrorText(r) {
		return text, proto.TurnErrorUser
	}
	return text, ""
}
