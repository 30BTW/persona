package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"time"
)

const (
	deckPreviewLifetime = 15 * time.Minute
	deckPreviewLimit    = 8
)

// Hold only the reviewed query, revision and random ticket in memory.
// Card contents are re-read from Study, including at commit time.
type deckPreview struct {
	token   string
	query   deckQuery
	expires time.Time
}

func (a *app) pruneDeckPreviews(now time.Time) {
	a.deckPreviews = slices.DeleteFunc(a.deckPreviews, func(ticket deckPreview) bool {
		return !now.Before(ticket.expires) || now.Before(ticket.expires.Add(-deckPreviewLifetime))
	})
}

func (a *app) deckReview(ctx context.Context, raw json.RawMessage) (string, error) {
	q, err := readDeckQuery(raw)
	if err != nil {
		return "", err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	report, err := reviewDeck(ctx, a.st, q)
	if err != nil {
		return "", err
	}
	now := a.now().UTC()
	a.pruneDeckPreviews(now)
	if report.Operation != "" {
		var random [16]byte
		if _, err := rand.Read(random[:]); err != nil {
			return "", errDeckStale
		}
		q.revision = report.Revision
		ticket := deckPreview{token: hex.EncodeToString(random[:]), query: q, expires: now.Add(deckPreviewLifetime)}
		if len(a.deckPreviews) >= deckPreviewLimit {
			a.deckPreviews = slices.Delete(a.deckPreviews, 0, 1)
		}
		a.deckPreviews = append(a.deckPreviews, ticket)
		report.Preview, report.Expires = ticket.token, &ticket.expires
	}
	data, err := json.Marshal(report)
	if err != nil {
		return "", errDeckStale
	}
	return string(data), nil
}

type deckChange struct {
	operation, language string
	rows                []deckRow
}

// Callers hold the Study lock. An approval selects a subset of one page,
// never all cards matching a mutable search. Every keeper must still be
// active and have the same saved material as the copy being paused.
func (a *app) prepareDeckChange(ctx context.Context, sel deckSelection) (deckChange, error) {
	var none deckChange
	a.pruneDeckPreviews(a.now().UTC())
	i := slices.IndexFunc(a.deckPreviews, func(p deckPreview) bool { return p.token == sel.Preview })
	if i < 0 {
		return none, errDeckStale
	}
	q := a.deckPreviews[i].query
	report, err := reviewDeck(ctx, a.st, q)
	if err != nil {
		return none, err
	}
	if report.Operation != sel.Operation {
		return none, errDeckChoice
	}
	plan := deckChange{operation: sel.Operation, language: q.language}
	for _, row := range report.Rows {
		if !slices.Contains(sel.IDs, row.ID) {
			continue
		}
		card := a.st.Cards[row.ID]
		if card == nil || card.Suspended != (sel.Operation == "resume") {
			return none, errDeckStale
		}
		if sel.Operation == "pause" {
			keep := a.st.Cards[row.Keep]
			if keep == nil || keep.Suspended || keep.ID == card.ID || slices.Contains(sel.IDs, keep.ID) ||
				card.Front != keep.Front || card.Back != keep.Back || topicOf(card) != topicOf(keep) {
				return none, errDeckStale
			}
		}
		plan.rows = append(plan.rows, row)
	}
	if len(plan.rows) != len(sel.IDs) {
		return none, errDeckChoice
	}
	return plan, nil
}

func (a *app) describeDeckChange(raw json.RawMessage) (string, error) {
	sel, err := readDeckSelection(raw)
	if err != nil {
		return "", err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	change, err := a.prepareDeckChange(context.Background(), sel)
	if err != nil {
		return "", err
	}
	return change.approval(), nil
}

func (a *app) applyDeckChange(ctx context.Context, raw json.RawMessage) (string, error) {
	sel, err := readDeckSelection(raw)
	if err != nil {
		return "", err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	change, err := a.prepareDeckChange(ctx, sel)
	if err != nil {
		return "", err
	}
	if err := a.update(func(s *state) error {
		for _, row := range change.rows {
			s.Cards[row.ID].Suspended = change.operation == "pause"
		}
		return ctx.Err()
	}); err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return "", err
		}
		return "", errDeckSave
	}
	// An immediate pause followed by resume can restore the same deck
	// revision. Never revive a ticket issued before the first change.
	a.deckPreviews = nil
	return change.receipt(), nil
}
