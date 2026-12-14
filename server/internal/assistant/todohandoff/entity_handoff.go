package todohandoff

import "github.com/nwverse/persona/server/internal/entityref"

// BuildStageHandoffPayload constructs a validated two-layer handoff payload from a stage or
// continuation summary and its structured dual-channel entity refs. It strips nested prior
// to-do handoff wrappers, internal reasoning tags (<think>/<thinking>/<reasoning>/<analysis>),
// system reminders, and inline base64 payloads from summary before validating the resulting
// human_summary and refs.
func BuildStageHandoffPayload(summary string, refs []entityref.Ref) (entityref.HandoffPayload, error) {
	cleaned := cleanEvidence(stripPriorTodoHandoff(summary))
	return entityref.NewHandoff(cleaned, refs)
}

// FormatTwoLayerHandoff projects a two-layer handoff payload for its consumer class:
//   - forHuman == true: renders human_summary plus display-first links for briefings, reports,
//     and outbound messages while omitting raw unnamed internal keys when displayable refs exist.
//   - forHuman == false: renders human_summary plus structured JSON refs so downstream worker
//     continuations and verification agents retain exact machine IDs and provenance.
func FormatTwoLayerHandoff(payload entityref.HandoffPayload, forHuman bool) string {
	if forHuman {
		return payload.FormatForHumanAggregator()
	}
	return payload.FormatForMachineConsumer()
}
