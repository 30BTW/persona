package assistant

import (
	"github.com/nwverse/persona/server/internal/assistant/turnrecovery"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// A runtime step desync (proto.TurnErrorRuntimeStepDesync, #18239): the agent runtime cancelled the turn's own queued
// tool steps and then failed on them (agy 1.5.19 when another agy process revives the running conversation). The
// runtime sets the code only when it did not cancel the turn itself and the error follows the turn's last input, so
// the word CANCELED in the text is not a cancel by anyone: the structured code goes ahead of modelretry.Permanent.
// The manager continues it once per input (docs/assistant/agent-work.md "Runtime step desync"). turnrecovery reads
// the words, as it does those of the service's bare 400 (upstreamInvalidArgument).

// runtimeStepDesync: c's turn ended in a runtime step desync its runtime vouches for.
func runtimeStepDesync(c proto.Session) bool {
	return c.TurnErrorCode == proto.TurnErrorRuntimeStepDesync && c.TurnErrorKind == proto.TurnErrorTransient &&
		turnrecovery.DesyncWords(c.TurnError)
}

// desyncRetryAllowed: a runtime step desync is continued once per input. retries counts the continues sent since
// (carryCounts carries it only from a desync turn, and a stop resets it: the next turn can only come from an input).
func desyncRetryAllowed(c proto.Session, retries int) bool {
	return !runtimeStepDesync(c) || retries < 1
}

// desyncCarries: a desync turn carries the continue count only from a desync turn before it, so earlier transient
// errors of another kind do not use up its one continue.
func desyncCarries(c proto.Session, lastWait string) bool {
	return !runtimeStepDesync(c) || turnrecovery.DesyncWords(lastWait)
}

// upstreamInvalidArgument: c's turn ended on the model service's bare generic 400 its runtime vouches for (the code,
// kind transient, words that name no cause). Ahead of modelretry.Permanent, as a desync is, but never continued by the
// manager: the turn stops on a card (docs/assistant/agent-work.md "Upstream invalid argument").
func upstreamInvalidArgument(c proto.Session) bool {
	return c.TurnErrorCode == proto.TurnErrorUpstreamInvalidArgument && c.TurnErrorKind == proto.TurnErrorTransient &&
		turnrecovery.InvalidArgumentWords(c.TurnError)
}

func desyncStoppedLine(l i18n.Lang, errText string) string {
	return clip(oneLine(workT(l, "runtime_step_desync_stopped", i18n.Args{"error": errText})), 120)
}
