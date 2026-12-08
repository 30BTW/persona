// Package reviewgate holds the pure acceptance-gate rule that lets a space conversation which dispatched and
// consumed a read-only research task close it with a bare task_review accepted, without forcing an owner-only
// user_check card.
//
// The rule is deliberately narrow and is the space dispatcher-consumed path (the five space-retest gaps, X5/G9):
// the reviewing conversation must be the task's Origin (the party that dispatched it), it must be a space
// conversation (a delegated workbench whose cards settle on its custody chain and do not notify the owner by
// design), the task must be read-only/result-only, and the review must record the evidence it verified. The
// owner's main conversation and ordinary chats keep the visible-result delivery proof in
// supervise_owner_result.go (#15566/#17728); active owner decisions, personal-verification state, Inbox groups,
// owner-returned criteria and PR/deploy delivery gates are enforced by the surrounding review flow.
//
//persona:layer library
package reviewgate

import "strings"

// CanCloseSpaceConsumedReadonly reports whether a bare accepted may close the task through the space
// dispatcher-self-consumption path. The arguments are the trusted facts the root review flow gathered:
// reviewerIsOrigin says the calling conversation is the task's Origin; reviewerInSpace says that origin is a
// space track conversation; readonly says the started plan assignment is read-only; hasReviewEvidence says the
// accepted review records a non-empty reason or note. Work-settlement and owner-gate checks are enforced by the
// surrounding review flow.
func CanCloseSpaceConsumedReadonly(reviewerIsOrigin, reviewerInSpace, readonly, hasReviewEvidence bool) bool {
	return reviewerIsOrigin && reviewerInSpace && readonly && hasReviewEvidence
}

// CanCloseSpaceReadonlyResult is the full X5/G9 gate the root owner-result check evaluates from its gathered facts:
// the reviewing conversation is a non-empty space track, it is the task's Origin, the assignment is read-only, and
// the conclusion carries a non-empty reason or note as the verified evidence. Main and ordinary chats fail the space
// part and keep the visible-result delivery proof in the root flow (#15566/#17728).
func CanCloseSpaceReadonlyResult(space string, inSpace, reviewerIsOrigin, readonly bool, reason, note string) bool {
	if !inSpace || strings.TrimSpace(space) == "" {
		return false
	}
	hasEvidence := strings.TrimSpace(reason) != "" || strings.TrimSpace(note) != ""
	return CanCloseSpaceConsumedReadonly(reviewerIsOrigin, true, readonly, hasEvidence)
}
