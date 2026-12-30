// Package standing owns long-lived authorization records and serialized operations.
//
//persona:layer application
package standing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	approvaldurable "github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/tonecards"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// ErrSettingsChanged is returned when an approved setting changed before the transaction committed.
var ErrSettingsChanged = i18n.Err("assistant-outbound.settings_changed")

type proposal struct {
	AgentCommunication *bool                 `json:"agent_communication,omitempty"`
	Identity           string                `json:"identity,omitempty"`
	Privacy            string                `json:"privacy,omitempty"`
	Before             string                `json:"before,omitempty"`
	Revision           int64                 `json:"revision"`
	Scope              *MessageAuthorization `json:"scope,omitempty"`
}

// CardWriter owns the card insert and registration capability.
type CardWriter interface {
	SettingsCardsReady() bool
	OutboundPrivacyMode(ctx context.Context) (string, error)
	OwnerSettingsCard(ctx context.Context, prefix, summary string, raw json.RawMessage, decisionClass proto.DecisionClass) (proto.Interaction, error)
}

// CardAnswer finishes the card after its setting transaction succeeds.
type CardAnswer interface {
	FinishInteraction(id string)
}

// SettingStore commits the card answer and setting atomically.
type SettingStore interface {
	FinishSettingInteraction(context.Context, string, string, proto.Resolution, *db.ApprovedSetting) (string, error)
}

func (p proposal) standingChange(before StandingAuthorizations, now time.Time) (StandingAuthorizations, error) {
	scope, _ := json.Marshal(p.Scope)
	grant := StandingAuthorization{
		Actions:    []string{"send"},
		Conditions: []string{},
		Quote:      "Allow automatic messages within this exact scope: " + string(scope),
		Source:     "settings",
		Reversible: true,
		Messages:   p.Scope,
	}
	in := StandingAuthorizations{Revision: p.Revision, Authorizations: append(before.Authorizations, grant)}
	return prepareStandingChange(before, in, now)
}

// PrivacyChange renders the outbound privacy setting card text.
func PrivacyChange(l i18n.Lang, before, after string) string {
	return i18n.T(l, "assistant-outbound.privacy_change", i18n.Args{
		"before": i18n.T(l, "assistant-outbound."+before),
		"after":  i18n.T(l, "assistant-outbound."+after),
	})
}

// CreateCard creates the pending owner card for an outbound setting change.
func (b *Book) CreateCard(ctx context.Context, p platform.Base, w CardWriter, privacyKey string, enabled *bool, identity, privacy string, revision int64, scope *MessageAuthorization) (proto.Interaction, error) {
	var ix proto.Interaction
	if !w.SettingsCardsReady() {
		return ix, errors.New("outward-message approvals need persistent settings")
	}
	b.mu.Lock()
	defer b.mu.Unlock()

	now, lang := time.Now().UTC(), p.Lang(ctx)
	var beforeValue string
	var summary string
	var decisionClass proto.DecisionClass
	if enabled != nil {
		if privacy != "" || scope != nil || identity != "" {
			return ix, errors.New("only one setting may change")
		}
		before, err := Enabled(ctx, p)
		if err != nil || before == *enabled {
			return ix, err
		}
		beforeValue = fmt.Sprint(before)
		summary = i18n.T(lang, "assistant-agent_communication.setting_change", i18n.Args{"enabled": fmt.Sprint(*enabled)})
		decisionClass = proto.DecisionOutward
	} else if privacy != "" {
		if scope != nil || identity != "" || !validPrivacyMode(privacy) {
			return ix, errors.New("invalid outbound privacy setting proposal")
		}
		before, err := w.OutboundPrivacyMode(ctx)
		if err != nil || before == privacy {
			return ix, err
		}
		beforeValue = before
		summary = PrivacyChange(lang, before, privacy)
		decisionClass = proto.SettingDecisionClass(privacyKey, "set", false)
	} else if scope == nil {
		if !ValidIdentity(identity) {
			return ix, errors.New("identity must be bot or user")
		}
		before, err := Identity(ctx, p)
		if err != nil || before == identity {
			return ix, err
		}
		beforeValue = before
		summary = i18n.T(lang, "assistant-outbound.identity_change", i18n.Args{"identity": i18n.T(lang, "assistant-outbound."+identity)})
		decisionClass = proto.SettingDecisionClass(IdentityKey, "set", false)
	} else {
		before, err := Read(ctx, p)
		if err != nil {
			return ix, err
		}
		beforeValue = ""
		proposal := proposal{Revision: revision, Scope: scope}
		if _, err := proposal.standingChange(before, now); err != nil {
			return ix, err
		}
		summary = MessageScopeText(lang, *scope)
		decisionClass = proto.DecisionOutward
	}
	raw, err := json.Marshal(proposal{
		AgentCommunication: enabled,
		Identity:           identity,
		Privacy:            privacy,
		Before:             beforeValue,
		Revision:           revision,
		Scope:              scope,
	})
	if err != nil {
		return ix, err
	}
	return w.OwnerSettingsCard(ctx, approvaldurable.OutboundSettingsCardPrefix, summary, raw, decisionClass)
}

// ResolveCard commits an owner answer to an outbound settings card.
func (b *Book) ResolveCard(ctx context.Context, p platform.Base, a CardAnswer, cards *cardbook.Book, tones func() *tonecards.Component, privacyKey string, timeout time.Duration, id string, r proto.Resolution) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()

	b.mu.Lock()
	defer b.mu.Unlock()

	v, ok := cards.View(id)
	if !ok {
		return cardanswer.ErrNotPending
	}
	ix := v.Display()
	if !approvaldurable.OwnerCard(ix) || !time.Now().Before(ix.ExpiresAt) {
		return cardanswer.ErrNotPending
	}
	st, ok := p.Store().(SettingStore)
	if !ok {
		return errors.New("outward-message approvals need persistent settings")
	}
	answer := proto.Resolution{Allow: r.Allow, Dismiss: r.Dismiss}
	status, answer, err := commitCardAnswer(ctx, tones, ix, answer)
	if err != nil {
		return err
	}
	var change *db.ApprovedSetting
	if answer.UserAllowed() && strings.HasPrefix(id, approvaldurable.OutboundSettingsCardPrefix) {
		var proposal proposal
		if err := json.Unmarshal(ix.ToolInput, &proposal); err != nil {
			return err
		}
		if proposal.AgentCommunication != nil {
			before := proposal.Before == "true"
			change = &db.ApprovedSetting{Key: CommunicationKey, BeforeBoolean: &before, Value: *proposal.AgentCommunication}
		} else if proposal.Privacy != "" {
			if !validPrivacyMode(proposal.Privacy) || !validPrivacyMode(proposal.Before) {
				return cardbook.ErrOwnerOutbound
			}
			change = &db.ApprovedSetting{Key: privacyKey, Before: proposal.Before, Default: outboundtext.PrivacyModeCombined, Value: proposal.Privacy}
		} else if proposal.Scope == nil {
			if !ValidIdentity(proposal.Identity) || !ValidIdentity(proposal.Before) {
				return cardbook.ErrOwnerOutbound
			}
			change = &db.ApprovedSetting{Key: IdentityKey, Before: proposal.Before, Default: "bot", Value: proposal.Identity}
		} else {
			before, err := Read(ctx, p)
			if err != nil {
				return err
			}
			after, err := proposal.standingChange(before, time.Now())
			if errors.Is(err, ErrConflict) {
				status = "failed"
			} else if err != nil {
				return err
			} else {
				change = &db.ApprovedSetting{Key: Key, Revision: &proposal.Revision, Value: after}
			}
		}
	}
	outcome, err := st.FinishSettingInteraction(ctx, id, status, answer, change)
	if err != nil {
		return err
	}
	if outcome == "" {
		return cardanswer.ErrNotPending
	}
	a.FinishInteraction(id)
	if outcome == "failed" {
		return ErrSettingsChanged
	}
	return nil
}

func commitCardAnswer(ctx context.Context, tones func() *tonecards.Component, ix proto.Interaction, answer proto.Resolution) (string, proto.Resolution, error) {
	if strings.HasPrefix(ix.ID, tonecards.ProposalCardPrefix) {
		return tonecards.CommitApproval(ctx, tones(), ix, answer)
	}
	return cardanswer.EndStatus(answer), answer, nil
}

func validPrivacyMode(mode string) bool { return outboundtext.ValidOutboundPrivacyMode(mode) }
