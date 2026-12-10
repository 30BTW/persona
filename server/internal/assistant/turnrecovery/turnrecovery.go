// Package turnrecovery reads the words of turn errors an agent runtime vouches for with a structured code: a runtime
// step desync (proto.TurnErrorRuntimeStepDesync, #18239), which the manager continues once per input, and the model
// service's bare generic HTTP 400 (proto.TurnErrorUpstreamInvalidArgument), which it never continues by itself
// (docs/assistant/agent-work.md "Runtime step desync" and "Upstream invalid argument"). It only reads the words; the
// assistant root package checks the code and kind, and decides what the turn's work does.
//
//persona:layer library
package turnrecovery

import (
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

var (
	// desyncError is the start of the runtime's own words for a desync (Work.Wait keeps them, clipped). Besides the
	// cancelled variant, two agy processes running one conversation end it with the expected step already run (got
	// status CORTEX_STEP_STATUS_DONE) or replaced (got CORTEX_STEP_TYPE_PLANNER_RESPONSE).
	desyncError = lazyre.New(`^agent executor error: expected (?:pending )?tool step at index \d+, got (?:status CORTEX_STEP_STATUS_[A-Z_]+|CORTEX_STEP_TYPE_[A-Z_]+)\b`)
	// desyncCancelled is the variant where the runtime cancelled the queued steps: only then are tools named as not run.
	desyncCancelled = lazyre.New(`^agent executor error: expected (?:pending )?tool step at index \d+, got status CORTEX_STEP_STATUS_CANCELL?ED\b`)
	// notRun is the names of the tool steps that did not run, as the runtime appends them to the error: names only.
	notRun = lazyre.New(`\(not run: ([\w.:-]{1,80}(?:, [\w.:-]{1,80}){0,7})\)$`)
	// bareInvalidArgument is the service's bare 400 as the Antigravity runtime words it (its whole generic message,
	// nothing naming a cause), with the planned tool steps it names as not run when it names them.
	bareInvalidArgument = lazyre.New(`^(?:INVALID_ARGUMENT \(code 400\): )?Request contains an invalid argument\.?(?: \(not run: [\w.:-]{1,80}(?:, [\w.:-]{1,80}){0,7}\))?$`)
)

// DesyncWords: text is the runtime's words for a runtime step desync.
func DesyncWords(text string) bool { return desyncError.MatchString(strings.TrimSpace(text)) }

// DesyncCollision: the desync is not the cancelled variant, so a step may have run twice or out of order and the
// continuation asks the model to check what already happened before it repeats anything.
func DesyncCollision(text string) bool {
	return DesyncWords(text) && !desyncCancelled.MatchString(strings.TrimSpace(text))
}

// DesyncTools: the tool names the runtime listed as not run, nil when it listed none or the desync is not the
// cancelled variant (a tool another executor ran must never be called not run).
func DesyncTools(text string) []string {
	text = strings.TrimSpace(text)
	if !desyncCancelled.MatchString(text) {
		return nil
	}
	if m := notRun.FindStringSubmatch(text); m != nil {
		return strings.Split(m[1], ", ")
	}
	return nil
}

// InvalidArgumentWords: text is the runtime's words for the service's bare generic 400 and nothing more. Any other
// words (a context or token limit, a picture, a sign-in, a cancel, another status) name a cause the user must see to.
func InvalidArgumentWords(text string) bool {
	return bareInvalidArgument.MatchString(strings.TrimSpace(text))
}
