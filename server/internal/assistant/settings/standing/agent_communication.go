// Package standing owns long-lived authorization records and serialized operations.
//
//persona:layer application
package standing

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
)

// agentCommunicationLegacyTarget is deliberately not a valid oc_ chat id. Builds that predate delegation reject it
// instead of reading the otherwise empty legacy target as permission for every chat in the channel. Recipients live
// only in Delegation; this value is never used as a destination.
const agentCommunicationLegacyTarget = "agent_communication"

// agentCommunicationScope is immutable once the owner confirms its standing grant.
// An optional task narrows the exact session binding; it never authorizes another session.
type agentCommunicationScope struct {
	MachineID     string    `json:"machine_id"`
	SessionID     string    `json:"session_id"`
	TodoID        string    `json:"todo_id,omitempty"`
	Recipients    []string  `json:"recipients"`
	Topic         string    `json:"topic"`
	ExpiresAt     time.Time `json:"expires_at"`
	AllowGroups   bool      `json:"allow_groups"`
	AllowEveryone bool      `json:"allow_everyone"`
}

func checkAgentCommunicationAuthorization(g StandingAuthorization) error {
	m := g.Messages
	d := m.Delegation
	if !outboundvoice.ValidOutboundChannel(m.Channel) || !ValidIdentity(m.Identity) || m.Scenario != "assistant_message" ||
		(m.Target != "" && m.Target != agentCommunicationLegacyTarget) ||
		g.MachineID != "" || g.Directory != "" || len(g.Actions) != 1 || g.Actions[0] != "send" || len(g.Conditions) != 0 || !g.Reversible {
		return errors.New("communication grants allow only reversible messaging with an explicit channel and identity")
	}
	if !outboundvoice.ValidOutboundToken(d.MachineID, 200) || !outboundvoice.ValidOutboundToken(d.SessionID, 200) ||
		strings.TrimSpace(d.Topic) == "" || len(d.Topic) > 1000 || d.ExpiresAt.IsZero() || len(d.Recipients) == 0 || len(d.Recipients) > 32 {
		return errors.New("communication grants need an exact machine/session, topic, deadline and 1–32 recipients")
	}
	seen := map[string]bool{}
	for _, recipient := range d.Recipients {
		if !outboundvoice.ValidOutboundTarget(recipient) || seen[recipient] {
			return errors.New("communication recipients must be unique exact identifiers")
		}
		seen[recipient] = true
	}
	return nil
}

// Enabled reports whether Agent communication is enabled.
func Enabled(ctx context.Context, p Source) (bool, error) {
	var enabled bool
	if p.Store() == nil {
		return false, nil
	}
	_, err := p.Store().Setting(ctx, CommunicationKey, &enabled)
	return enabled, err
}

// SetCommunication writes the Agent communication toggle under the standing lock.
func (b *Book) SetCommunication(ctx context.Context, p Source, enabled bool) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if p.Store() == nil {
		return "", errors.New("communication grants need persistent settings")
	}
	return fmt.Sprint(enabled), p.Store().PutSetting(ctx, CommunicationKey, enabled)
}

// CommunicationFacts supplies the task facts that narrow a delegated grant.
type CommunicationFacts interface {
	CommunicationTask(ctx context.Context, id string) (found, done, cancelled bool, err error)
	AttachedTask(machine, session string) (string, bool)
}

// communicationGrant is read-only and must be called while the caller holds the book lock or from a locked operation.
func communicationGrant(ctx context.Context, p Source, facts CommunicationFacts, machine, session, id, target string, now time.Time) (*StandingAuthorization, error) {
	enabled, err := Enabled(ctx, p)
	if err != nil {
		return nil, err
	}
	if !enabled {
		return nil, errors.New("agent communication is disabled")
	}
	list, err := Read(ctx, p)
	if err != nil {
		return nil, err
	}
	for _, g := range list.Authorizations {
		if g.ID != id {
			continue
		}
		if g.Messages == nil || g.Messages.Delegation == nil || checkStandingGrant(g) != nil || g.GrantedAt.IsZero() {
			break
		}
		d := g.Messages.Delegation
		if d.MachineID != machine || d.SessionID != session {
			return nil, errors.New("communication grant belongs to another Agent")
		}
		if now.Before(g.GrantedAt) || !now.Before(d.ExpiresAt) {
			return nil, errors.New("communication grant expired")
		}
		if target != "" && !slices.Contains(d.Recipients, target) {
			return nil, errors.New("recipient is outside the communication grant")
		}
		if d.TodoID != "" {
			found, done, cancelled, err := facts.CommunicationTask(ctx, d.TodoID)
			if err != nil {
				return nil, err
			}
			if !found || done || cancelled {
				return nil, errors.New("communication grant task has ended")
			}
			// The task is an additional fence, not a replacement for the exact session: once this Agent is
			// detached or reassigned, an old, still-open task must not keep the grant usable.
			active, ok := facts.AttachedTask(d.MachineID, d.SessionID)
			if !ok || active != d.TodoID {
				return nil, errors.New("communication grant task is no longer attached to this Agent")
			}
		}
		return &g, nil
	}
	return nil, errors.New("communication grant was revoked or does not exist")
}
