// Reserved card classification shared by approval admission and mirror identity (#34788, Stage 2 APPR-1).
// These are pure rules over a value interaction; host-specific settings-card prefixes live here as the owner-card
// namespace shared by settings, tone proposals and appointments.
//
//persona:layer application
package approvaldurable

import (
	"bytes"
	"context"
	cryptorand "crypto/rand"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/appointments"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/assistant/tonecards"
	"github.com/nwverse/persona/server/internal/proto"
)

const OutboundSettingsCardPrefix = "ix_outbound_settings_"

// OutboundSettingsCardTTL keeps an owner settings card available across restarts.
const OutboundSettingsCardTTL = 24 * time.Hour

// ErrOwnerCardsBusy reports that too many pending owner cards already occupy a prefix.
var ErrOwnerCardsBusy = errors.New("too many pending outward-message approvals")

// OwnerInserter inserts the owner card interaction.
type OwnerInserter interface {
	InsertInteraction(ctx context.Context, ix proto.Interaction) error
}

// Ownership creates the owner-owned card value.
type Ownership interface {
	OwnCard(ctx context.Context, ix proto.Interaction) proto.Interaction
}

// ReservedCard reports whether ix calls itself one of the hub's own privileged cards: the password card,
// the hand-off card, a command-input card, an authoritative operation inside the display-copy ID namespace,
// or an owner settings/tone/appointment card. It refuses a node-supplied card that tries to occupy one of those identities.
func ReservedCard(ix proto.Interaction) bool {
	return ix.ToolName == proto.SecretRunTool || ix.ToolName == proto.SecretHandoffTool || ix.ToolName == proto.CommandInputTool ||
		strings.HasPrefix(ix.ID, proto.ApprovalMirrorIDPrefix) || OwnerCardID(ix.ID)
}

// OwnerCard reports whether ix is a resumable owner settings card in one of the managed prefixes.
func OwnerCard(ix proto.Interaction) bool {
	return ix.Kind == proto.IxPermission && ix.ToolName == "persona_settings" && ix.Resumable &&
		ix.MachineID == "" && ix.SessionID == "" && OwnerCardID(ix.ID)
}

// OwnerCardID reports whether id belongs to an owner settings, tone proposal or appointment prefix.
func OwnerCardID(id string) bool {
	return strings.HasPrefix(id, OutboundSettingsCardPrefix) ||
		strings.HasPrefix(id, tonecards.ProposalCardPrefix) ||
		strings.HasPrefix(id, appointments.CardPrefix)
}

// RegisterOwnerCard deduplicates, limits, inserts and registers an owner card.
func RegisterOwnerCard(ctx context.Context, cards *cardbook.Book, store OwnerInserter, owner Ownership, grace cardbook.Grace, now time.Time, prefix, summary string, raw json.RawMessage, decisionClass proto.DecisionClass) (proto.Interaction, error) {
	active := 0
	for _, v := range cards.Views() {
		open := v.Ix()
		if OwnerCard(open) && strings.HasPrefix(open.ID, prefix) && now.Before(open.ExpiresAt) {
			active++
			if !v.Claimed() && bytes.Equal(open.ToolInput, raw) {
				return open, nil
			}
		}
	}
	if active >= 64 || (prefix != OutboundSettingsCardPrefix && active >= 8) {
		return proto.Interaction{}, ErrOwnerCardsBusy
	}
	ix := owner.OwnCard(ctx, proto.Interaction{
		ID:            prefix + cryptorand.Text(),
		Kind:          proto.IxPermission,
		ToolName:      "persona_settings",
		SessionTitle:  "Persona",
		Summary:       summary,
		ToolInput:     raw,
		DecisionClass: decisionClass,
		CreatedAt:     now,
		ExpiresAt:     now.Add(OutboundSettingsCardTTL),
		Resumable:     true,
	})
	if prefix == tonecards.ProposalCardPrefix {
		ix.RequiresReview = true
	}
	if err := store.InsertInteraction(ctx, ix); err != nil {
		return proto.Interaction{}, err
	}
	cards.RegisterOutlasting(cardbook.NewDraft(ix, time.Time{}), grace)
	return ix, nil
}
