package strength

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

// CardProjector updates an already existing assistant card after a draft
// changes or settles. Implementations must use CardID and Version for an
// optimistic in-place update. They must never create a conversation, create a
// replacement card in another conversation or start a new agent turn. An error
// is advisory: the settlement transaction has already committed.
type CardProjector interface {
	ProjectCard(context.Context, CardProjection) error
}

// CardProjectorFunc adapts a host projection function to CardProjector.
type CardProjectorFunc func(context.Context, CardProjection) error

// ProjectCard calls f.
func (f CardProjectorFunc) ProjectCard(ctx context.Context, projection CardProjection) error {
	return f(ctx, projection)
}

// CardProjection is the safe data given to the host card adapter.
type CardProjection struct {
	DraftID        DraftID
	CardID         CardID
	ConversationID string
	MachineID      string
	// Version is the card version checked by the settlement transaction.
	Version int64
	// Revision is the draft's new revision after settlement.
	Revision int64
	Status   DraftStatus
	Receipt  *Receipt
	View     *wire.View
}

// CardAction is a legacy button press on an existing card. CommandID is the
// old ClientMsgID: repeated clicks reuse it for idempotent settlement.
type CardAction struct {
	CardID         CardID
	ConversationID string
	CommandID      CommandID
	Action         SettlementAction
	Version        int64
	Declared       bool
	Lang           string
}

// Card action outcomes match the legacy contract: done, answered (already
// settled by another command), changed (stale card version), not_found and
// invalid. They are values, not transport errors.
const (
	CardOutcomeDone         = "done"
	CardOutcomeAnswered     = "answered"
	CardOutcomeChanged      = "changed"
	CardOutcomeNotFound     = "not_found"
	CardOutcomeInvalid      = "invalid"
	CardOutcomeInvalidDraft = "invalid_draft"
)

// CardActionResult is the re-read authoritative result returned to the card
// host. At and Version come from the receipt whenever one exists. Applied
// reports whether this call committed the settlement.
type CardActionResult struct {
	Outcome   string
	Action    SettlementAction
	CommandID CommandID
	At        time.Time
	Version   int64
	Receipt   *Receipt
	Applied   bool
}

// HandleCardAction accepts old card buttons. Settled drafts are answered from
// their receipt before any version check, so a repeated click after a lost
// response still returns the original result. Open drafts require both the
// card version and the projected draft revision to match.
func (s *Strength) HandleCardAction(ctx context.Context, action CardAction) (CardActionResult, error) {
	if s.store == nil {
		return CardActionResult{}, ErrUnavailable
	}
	if !action.Action.Valid() || action.CommandID == "" || len(action.CommandID) > 256 ||
		!validRecordID(string(action.CardID), 128) || action.ConversationID == "" || action.Version <= 0 {
		return CardActionResult{Outcome: CardOutcomeInvalid}, nil
	}
	draft, err := s.store.DraftByCard(ctx, action.CardID)
	if err != nil {
		return CardActionResult{}, err
	}
	if draft == nil || draft.Card.ConversationID != action.ConversationID {
		return CardActionResult{Outcome: CardOutcomeNotFound}, nil
	}
	// Legacy client message identifiers are opaque and may predate the stricter
	// canonical command-key alphabet. New card actions keep the strict form.
	if draft.Legacy == nil && !validCommandID(action.CommandID) {
		return CardActionResult{Outcome: CardOutcomeInvalid}, nil
	}
	if draft.Status.Settled() {
		// The host derives Declared from its current card, which no longer
		// has buttons after projection. An authorized retry still gets its receipt.
		return s.settledCardResult(ctx, *draft, action)
	}
	if !action.Declared {
		return CardActionResult{Outcome: CardOutcomeInvalid}, nil
	}
	if action.Version != draft.Card.Version || draft.Card.Revision != draft.Revision {
		return CardActionResult{Outcome: CardOutcomeChanged}, nil
	}
	command := SettlementCommand{
		DraftID: draft.ID, CardID: draft.Card.ID, ConversationID: action.ConversationID,
		CommandID: action.CommandID, Action: action.Action,
		ExpectedRevision: draft.Revision, ExpectedCardVersion: draft.Card.Version, Lang: action.Lang,
	}
	if draft.IsLegacyOpenDraft() {
		command.LegacyClientMsgID = string(action.CommandID)
	}
	result, err := s.Settle(ctx, command)
	if err != nil {
		switch {
		case errors.Is(err, ErrInvalidSet), errors.Is(err, ErrInvalidPlan), errors.Is(err, ErrInvalidDraft):
			return CardActionResult{Outcome: CardOutcomeInvalidDraft}, nil
		default:
			return CardActionResult{}, err
		}
	}
	switch result.Outcome {
	case SettlementApplied, SettlementReplayed:
		card := doneCardResult(result.Receipt)
		card.Applied = result.Outcome == SettlementApplied
		return card, nil
	case SettlementCommandConflict, SettlementAlreadySettled:
		if result.Receipt == nil {
			return CardActionResult{Outcome: CardOutcomeAnswered}, nil
		}
		if result.Receipt.CardID != action.CardID {
			return CardActionResult{Outcome: CardOutcomeInvalid}, nil
		}
		return cardReceiptOutcome(*result.Receipt, action), nil
	case SettlementVersionMismatch:
		return CardActionResult{Outcome: CardOutcomeChanged}, nil
	case SettlementNotFound:
		return CardActionResult{Outcome: CardOutcomeNotFound}, nil
	default:
		return CardActionResult{Outcome: CardOutcomeChanged}, nil
	}
}

func (s *Strength) settledCardResult(ctx context.Context, draft Draft, action CardAction) (CardActionResult, error) {
	receipt, err := s.store.Receipt(ctx, draft.SettlementCommand)
	if err != nil {
		return CardActionResult{}, err
	}
	if receipt == nil {
		// A terminal draft without a receipt violates the atomic store contract.
		return CardActionResult{}, ErrUnavailable
	}
	return cardReceiptOutcome(*receipt, action), nil
}

func cardReceiptOutcome(receipt Receipt, action CardAction) CardActionResult {
	outcome := CardOutcomeAnswered
	commandID, cardVersion := receipt.CommandID, receipt.CardVersion
	if receipt.LegacyClientMsgID != "" {
		// Migrated and old-card receipts retain the facts the original click
		// carried; the canonical command key and the draft's current card
		// version are different after settlement.
		commandID = CommandID(receipt.LegacyClientMsgID)
		cardVersion = receipt.LegacyCardVersion
	}
	if receipt.Action == action.Action && commandID == action.CommandID && cardVersion == action.Version {
		outcome = CardOutcomeDone
	}
	return cardReceiptResult(outcome, receipt)
}

func cardReceiptResult(outcome string, receipt Receipt) CardActionResult {
	commandID, cardVersion := receipt.CommandID, receipt.CardVersion
	if receipt.LegacyClientMsgID != "" {
		// The top-level result answers the original click with its old message
		// id and card version; Receipt itself keeps canonical durable facts.
		commandID = CommandID(receipt.LegacyClientMsgID)
		cardVersion = receipt.LegacyCardVersion
	}
	return CardActionResult{
		Outcome: outcome, Action: receipt.Action, CommandID: commandID,
		At: receipt.At, Version: cardVersion, Receipt: cloneReceipt(&receipt),
	}
}

func doneCardResult(receipt *Receipt) CardActionResult {
	if receipt == nil {
		return CardActionResult{Outcome: CardOutcomeDone}
	}
	return cardReceiptResult(CardOutcomeDone, *receipt)
}

// CardView renders the assistant confirmation card for a stored draft.
func (s *Strength) CardView(ctx context.Context, draftID DraftID, lang string) (*wire.View, error) {
	if s.store == nil {
		return nil, ErrUnavailable
	}
	draft, err := s.store.Draft(ctx, draftID)
	if err != nil {
		return nil, err
	}
	if draft == nil {
		return nil, ErrDraftNotFound
	}
	return s.loadCardView(ctx, *draft, lang)
}

func (s *Strength) loadCardView(ctx context.Context, draft Draft, lang string) (*wire.View, error) {
	if draft.Status != DraftOpen {
		return s.cardView(draft, nil, lang)
	}
	exercises, err := s.exerciseMap(ctx)
	if err != nil {
		return nil, err
	}
	return s.cardView(draft, exercises, lang)
}

func (s *Strength) cardView(draft Draft, exercises map[ExerciseID]Exercise, lang string) (*wire.View, error) {
	lang = s.language(lang)
	title := tr(lang, "draft.title")
	if draft.Kind == DraftPlan {
		title = tr(lang, "card.plan_title")
	}
	var status string
	var items []wire.Component
	switch draft.Status {
	case DraftOpen:
		items = s.openCardItems(draft, exercises, lang)
	case DraftSaved:
		status = tr(lang, "draft.status_saved")
	case DraftDiscarded:
		status = tr(lang, "draft.status_discarded")
	default:
		return nil, ErrInvalidDraft
	}
	if draft.Status.Settled() {
		at := draft.UpdatedAt
		if draft.SettledAt != nil {
			at = *draft.SettledAt
		}
		items = []wire.Component{
			{Type: "text", Key: "card-status", Text: status},
			{Type: "text", Key: "card-time", Style: wire.TextStyleCaption, Text: formatTime(at, s.location)},
		}
	}
	fallback := []string{title}
	for _, item := range items {
		switch item.Type {
		case "text":
			fallback = append(fallback, item.Text)
		case "row":
			line := item.Title + " · " + item.Value
			if item.Subtitle != "" {
				line += " · " + item.Subtitle
			}
			fallback = append(fallback, line)
		}
	}
	view := &wire.View{
		Title: title, NoCache: true, Fallback: strings.Join(fallback, "\n"),
		Sections: []wire.Section{{Key: "card", Items: items}},
	}
	if err := wire.CheckAssistantView(view); err != nil {
		return nil, err
	}
	return view, nil
}

const cardPreviewLimit = 6

func (s *Strength) openCardItems(draft Draft, exercises map[ExerciseID]Exercise, lang string) []wire.Component {
	rows, sets, total := cardPreviewRows(draft, exercises, lang)
	summary := countText(lang, "status.set_one", "status.set_many", sets)
	if day := s.cardDraftDay(draft); day != "" {
		summary = day + " · " + summary
	}
	items := []wire.Component{{Type: "text", Key: "card-summary", Style: wire.TextStyleCaption, Text: summary}}
	items = append(items, rows...)
	if total > len(rows) {
		items = append(items, wire.Component{
			Type: "text", Key: "card-more", Style: wire.TextStyleCaption,
			Text: tr(lang, "card.preview_more", "shown", len(rows), "total", total),
		})
	}
	// Assistant cards can push local detail pages. The full editor is reached
	// through the Health page's Open drafts list.
	items = append(items, wire.Component{
		Type: "text", Key: "card-editor", Style: wire.TextStyleCaption, Text: tr(lang, "card.edit_hint"),
	})
	if draft.Card.ID == "" {
		return items
	}
	if draft.Card.Revision != draft.Revision {
		return append(items, wire.Component{Type: "text", Key: "card-changed", Text: tr(lang, "toast.changed")})
	}
	if sets > 0 {
		save := tr(lang, "action.settle")
		items = append(items, wire.Component{
			Type: "button", Title: save, Action: &wire.Action{ID: string(SettleSave), Reply: save},
		})
	}
	discard := tr(lang, "action.discard")
	return append(items, wire.Component{
		Type: "button", Title: discard, Role: wire.ButtonRoleDestructive,
		Action: &wire.Action{ID: string(SettleDiscard), Reply: discard, Confirm: tr(lang, "confirm.discard")},
	})
}

func cardPreviewRows(draft Draft, exercises map[ExerciseID]Exercise, lang string) (rows []wire.Component, sets, total int) {
	if draft.Kind == DraftPlan && !draft.IsLegacyOpenPlan() {
		for i, entry := range draft.Body.PlanEntries {
			sets += entry.Sets
			if i < cardPreviewLimit {
				value := tr(lang, "plan.entry_value", "sets", entry.Sets, "reps", entry.Reps)
				rows = append(rows, cardPreviewRow(i, exercises[entry.ExerciseID].Name, value, lang))
			}
		}
		return rows, sets, len(draft.Body.PlanEntries)
	}

	sets = len(draft.Body.Sets)
	for i, set := range draft.Body.Sets[:min(sets, cardPreviewLimit)] {
		weight := strconv.FormatFloat(set.WeightKg, 'f', -1, 64)
		value := tr(lang, "card.set_value", "weight", weight, "reps", set.Reps)
		row := cardPreviewRow(i, exercises[set.ExerciseID].Name, value, lang)
		if set.Warmup {
			row.Subtitle = tr(lang, "set.warmup")
		}
		rows = append(rows, row)
	}
	return rows, sets, sets
}

func cardPreviewRow(index int, name, value, lang string) wire.Component {
	if name == "" {
		name = tr(lang, "report.unknown_exercise")
	}
	return wire.Component{Type: "row", Key: "card-preview-" + strconv.Itoa(index), Title: name, Value: value}
}

func (s *Strength) cardDraftDay(draft Draft) string {
	if draft.PlanDay != nil {
		return draft.PlanDay.In(s.location).Format("2006-01-02")
	}
	if year, month, day, ok := draft.LegacyPlanDay(); ok {
		return time.Date(year, month, day, 0, 0, 0, 0, s.location).Format("2006-01-02")
	}
	at := draft.CreatedAt
	for _, set := range draft.Body.Sets {
		if set.At != nil && (at.IsZero() || set.At.Before(at)) {
			at = *set.At
		}
	}
	if at.IsZero() {
		return ""
	}
	return at.In(s.location).Format("2006-01-02")
}

func (s *Strength) projectSettled(ctx context.Context, result SettlementResult, lang string) error {
	if s.cards == nil || result.Draft == nil || result.Draft.Card.ID == "" {
		return nil
	}
	draft := *result.Draft
	view, err := s.cardView(draft, nil, lang)
	if err != nil {
		return err
	}
	return s.cards.ProjectCard(ctx, CardProjection{
		DraftID: draft.ID, CardID: draft.Card.ID,
		ConversationID: draft.Card.ConversationID, MachineID: draft.Card.MachineID,
		Version: draft.Card.Version, Revision: draft.Revision,
		Status: draft.Status, Receipt: cloneReceipt(result.Receipt), View: view,
	})
}
