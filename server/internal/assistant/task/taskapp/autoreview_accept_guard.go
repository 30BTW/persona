package taskapp

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// AutoReviewRefCurrent reports whether a persisted ledger's auto-review run and rounds still
// match the pre-check target the acceptance disposition was verified against.
func AutoReviewRefCurrent(autoReview json.RawMessage, ledgerRound, taskRound int, reviewID string, reviewRound int) bool {
	var cur struct {
		ID    string `json:"id"`
		Round int    `json:"round"`
	}
	if len(autoReview) > 0 {
		if err := json.Unmarshal(autoReview, &cur); err != nil {
			return false
		}
	}
	return cur.ID == reviewID && cur.Round == reviewRound && ledgerRound == taskRound
}

// AutoReviewAcceptTxCheck re-validates inside the close transaction that the persisted ledger
// still carries the same auto-review run and rounds and that a named owner decision is still in
// effect for this review. Any failure rolls the close back for a retryable result.
func AutoReviewAcceptTxCheck(ownerDecisionID, todoID string, taskCreatedAt time.Time, reopenedAt *time.Time, reviewStartedAt time.Time, reviewID string, reviewRound, taskRound int) func(context.Context, db.TodoReviewReads) error {
	return func(ctx context.Context, reads db.TodoReviewReads) error {
		if ownerDecisionID != "" {
			rows, err := reads.TodoDecisionsForReview(ctx, todoID)
			if err != nil {
				return err
			}
			if !OwnerAutoReviewOverrideDecision(rows, ownerDecisionID, taskCreatedAt, reopenedAt, reviewStartedAt) {
				return fmt.Errorf("the owner decision %s is not in effect for accepting task %s; nothing was written, retry task_review", ownerDecisionID, todoID)
			}
		}
		row, ok, err := reads.TodoSupervisionForReview(ctx, todoID)
		if err != nil {
			return err
		}
		if !ok || !AutoReviewRefCurrent(row.AutoReview, row.Round, taskRound, reviewID, reviewRound) {
			return fmt.Errorf("the independent auto-review changed while accepting task %s; nothing was written, retry task_review", todoID)
		}
		return nil
	}
}
