package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/decisionformat"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/db"
)

type chatTerminationRoundKey struct{}

func terminationRoundCurrent(t Todo, askedAt time.Time) bool {
	r := triageLatestReview(t.Supervision)
	return t.DoneAt == nil && t.Supervision.StateOf(t) == todobook.ReviewNeedsUser &&
		r != nil && r.Verdict == todobook.ReviewNeedsUser && !r.At.After(askedAt) &&
		(t.ReopenedAt == nil || !askedAt.Before(*t.ReopenedAt))
}

func (s *Service) cancelFromChatDecision(ctx context.Context, t Todo, a acceptance.Ask, machine, self, choice, said string) (string, error) {
	source := strings.TrimPrefix(ownerChatDecisionProof(ctx).SourceMessage, ownerChatDecisionPrefix)
	quote, err := s.resolveQuote(ctx, self, cmp.Or(source, said))
	if err != nil || quote == nil || quote.Part || quote.Truncated || !decisionformat.EndsTask(quote.Text) || quote.At.Before(a.AskedAt.Truncate(time.Microsecond)) {
		return "", errors.New("task cancellation requires verified words from the owner")
	}
	args, err := json.Marshal(taskReviewArgs{TodoID: t.ID, Verdict: todobook.ReviewCancelled, Note: said})
	if err != nil {
		return "", err
	}
	ctx = context.WithValue(ctx, chatTerminationRoundKey{}, a.AskedAt)
	result, err := s.toolTaskReview(ctx, self, args)
	if err != nil {
		return "", err
	}
	// The terminal review holds the owner's words even if the secondary timeline write fails.
	if err := s.recordToldDecision(ctx, t.ID, &a, choice, machine, self, said); err != nil {
		s.logf("task %s: record termination decision: %v", t.ID, err)
	}
	return result, nil
}

const ownerChatDecisionPrefix = "owner-chat:"

type ownerChatDecisionContextKey struct{}

func ownerChatDecisionProof(ctx context.Context) db.TodoDecisionRow {
	proof, _ := ctx.Value(ownerChatDecisionContextKey{}).(db.TodoDecisionRow)
	return proof
}

// verifiedChatCancellation never treats a relayed reason as owner input. New
// decisions name a hub-verified quote; old relays must reread the actual source.
func (s *Service) verifiedChatCancellation(ctx context.Context, t Todo, d db.TodoDecisionRow) bool {
	if d.Source != db.DecisionManual || d.SourceMachine == "" || d.SourceSession == "" || strings.TrimSpace(d.Reason) == "" {
		return false
	}
	supervisor := cmp.Or(supervisorOf(t), t.Origin)
	if d.SourceSession != supervisor && !s.isMain(ctx, d.SourceSession) {
		return false
	}
	var quote *relayRequest
	if strings.HasPrefix(d.SourceMessage, ownerChatDecisionPrefix) {
		quote = s.verifiedQuote(ctx, d.SourceSession, strings.TrimPrefix(d.SourceMessage, ownerChatDecisionPrefix))
	} else if d.SourceMessage == "" {
		var err error
		quote, err = s.resolveQuote(ctx, d.SourceSession, d.Reason)
		if err != nil {
			return false
		}
	} else {
		return false
	}
	if quote == nil || quote.Conversation == "" || quote.MessageID == "" || quote.At.IsZero() ||
		quote.At.Truncate(time.Microsecond).After(d.CreatedAt.Truncate(time.Microsecond)) ||
		quote.At.Before(t.CreatedAt.Truncate(time.Microsecond)) ||
		t.ReopenedAt != nil && quote.At.Before(t.ReopenedAt.Truncate(time.Microsecond)) ||
		quoteExcerpt(quote.Text, oneLine(d.Reason)) == "" {
		return false
	}
	for _, received := range s.investigationReceivedFindings(t.ID) {
		if quote.At.Before(received.Finding().ReportedAt.Truncate(time.Microsecond)) {
			return false
		}
	}
	s.logf("task %s: verified owner cancellation decision %s from conversation %s message %s", t.ID, d.ID, quote.Conversation, quote.MessageID)
	return true
}
