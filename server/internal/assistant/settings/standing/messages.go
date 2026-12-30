// Package standing owns long-lived authorization records and serialized operations.
//
//persona:layer application
package standing

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	approvaldurable "github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/i18n"
)

const (
	// IdentityKey stores the default outbound message identity.
	IdentityKey = "assistant.outbound_identity"
	// CommunicationKey stores the Agent communication toggle.
	CommunicationKey = "assistant.agent_communication"
)

// MessageAuthorization is deliberately separate from a computer/directory grant:
// a repository's "send" permission must never authorize an unrelated chat message.
type MessageAuthorization struct {
	Channel    string                   `json:"channel"`
	Target     string                   `json:"target"` // empty explicitly means every chat in this channel
	Scenario   string                   `json:"scenario"`
	Identity   string                   `json:"identity"`
	Delegation *agentCommunicationScope `json:"delegation,omitempty"`
}

// ValidIdentity reports the two supported message identities.
func ValidIdentity(identity string) bool { return identity == "bot" || identity == "user" }

// MessageScopeText renders a message scope for cards and prompts.
func MessageScopeText(l i18n.Lang, scope MessageAuthorization) string {
	if d := scope.Delegation; d != nil {
		return i18n.T(l, "assistant-agent_communication.scope", i18n.Args{
			"agent":      d.MachineID + "/" + d.SessionID,
			"task":       d.TodoID,
			"recipients": strings.Join(d.Recipients, ", "),
			"topic":      d.Topic,
			"deadline":   d.ExpiresAt.UTC().Format(time.RFC3339),
			"identity":   scope.Identity,
			"groups":     fmt.Sprint(d.AllowGroups),
			"everyone":   fmt.Sprint(d.AllowEveryone),
		})
	}
	return outboundvoice.FormatMessageScopeText(l, scope.Channel, scope.Target, scope.Scenario, scope.Identity)
}

func checkMessageAuthorization(g StandingAuthorization) error {
	m := g.Messages
	if m.Delegation != nil {
		return checkAgentCommunicationAuthorization(g)
	}
	return outboundvoice.CheckBasicMessageAuthorization(m.Channel, m.Target, m.Scenario, m.Identity, g.MachineID, g.Directory, g.Actions, g.Conditions, g.Reversible)
}

// Identity reads the configured outbound identity, defaulting to bot.
func Identity(ctx context.Context, p Source) (string, error) {
	identity := "bot" // the existing lark-cli sender; other connectors keep their own defaults
	if st := p.Store(); st != nil {
		if _, err := st.Setting(ctx, IdentityKey, &identity); err != nil {
			return "", err
		}
	}
	if !ValidIdentity(identity) {
		return "", errors.New("invalid stored outward-message identity")
	}
	return identity, nil
}

// SetIdentity writes the outbound identity under the standing lock.
func (b *Book) SetIdentity(ctx context.Context, p Source, identity string) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if p.Store() == nil {
		return "", errors.New("outward messages need persistent settings")
	}
	if err := p.Store().PutSetting(ctx, IdentityKey, identity); err != nil {
		return "", err
	}
	return identity, nil
}

// MatchMessage finds the precise non-delegated message grant, preferring an exact target over a wildcard.
func MatchMessage(ctx context.Context, p Source, channel, target, scenario, identity string) (*StandingAuthorization, error) {
	if !outboundvoice.AuthorizedBotGroup(channel, target, identity) {
		return nil, nil
	}
	list, err := Read(ctx, p)
	if err != nil {
		return nil, err
	}
	var all *StandingAuthorization
	for _, g := range list.Authorizations {
		m := g.Messages
		if m != nil && m.Delegation == nil && g.ID != "" && !g.GrantedAt.IsZero() && checkStandingGrant(g) == nil &&
			m.Channel == channel && m.Scenario == scenario && m.Identity == identity {
			if m.Target == target {
				return &g, nil
			}
			if m.Target == "" && all == nil {
				all = &g
			}
		}
	}
	return all, nil
}

// InspectMessage reads identity and the bot-group grant in one locked window.
func (b *Book) InspectMessage(ctx context.Context, p Source, channel, target string, group bool) (string, *StandingAuthorization, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	identity, err := Identity(ctx, p)
	if err != nil {
		return "", nil, err
	}
	if !group || identity != "bot" {
		return identity, nil, nil
	}
	grant, err := MatchMessage(ctx, p, channel, target, "assistant_message", identity)
	if err != nil {
		return identity, nil, err
	}
	return identity, grant, nil
}

// CheckReply revalidates an approved old-channel reply at the transport boundary.
// The identity argument preserves whether the connector supplied sender_identity.
func CheckReply(ctx context.Context, p Source, source, thread string, identity any, a approvaldurable.OutboundApproval) error {
	if identity != a.Identity {
		return i18n.Err("assistant-outbound.scope_changed")
	}
	if a.Kind == "standing_authorization" {
		target := outboundvoice.MessageTarget(thread)
		grant, err := MatchMessage(ctx, p, source, target, a.Scenario, a.Identity)
		if err != nil {
			return err
		}
		if grant == nil || grant.ID != a.ID {
			return i18n.Err("assistant-outbound.scope_changed")
		}
	}
	if a.Kind == outboundvoice.KindCompositeOneShot {
		return i18n.Err("assistant-outbound.scope_changed")
	}
	return nil
}
