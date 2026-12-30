// Package standing owns long-lived authorization records and serialized operations.
//
//persona:layer application
package standing

import (
	"context"
	"encoding/json"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Answerer is the root-owned task and interaction commit capability.
type Answerer interface {
	TaskAllows(ctx context.Context, action string) bool
	CommitStanding(id string, r proto.Resolution, grantID, question, answer, reason string) (time.Time, error)
}

// AllowsAssessment reports whether a grant covers the assessed actions.
func AllowsAssessment(grant StandingAuthorization, within, complete, proceed bool, actions []string, ix proto.Interaction) bool {
	return within && complete && proceed && cardpolicy.StandingActionsAllowed(grant.Actions, grant.Reversible, actions, ix)
}

// Approve validates candidate grants and commits the first still-active one under the lock.
func (b *Book) Approve(ctx context.Context, p platform.Base, a Answerer, ix proto.Interaction, cwd, taskCwd string, grants []StandingAuthorization, withinTask, complete, proceed bool, actions []string, answers map[string]string) (string, time.Time, error) {
	target, targetOK := cardpolicy.StandingCardTarget(ix)
	if !targetOK || !withinTask || !complete || !proceed {
		return "", time.Time{}, nil
	}
	for _, action := range actions {
		if !a.TaskAllows(ctx, action) {
			return "", time.Time{}, nil
		}
	}
	for _, grant := range grants {
		matches, err := scopeMatches(ctx, p, ix.MachineID, grant.Directory, taskCwd)
		if err != nil || !matches || !AllowsAssessment(grant, withinTask, complete, proceed, actions, ix) {
			continue
		}
		if !cardDirectoriesMatch(ctx, p, ix.MachineID, grant.Directory, cwd, ix) {
			continue
		}
		if !conditions(ctx, p, ix.MachineID, cwd, strings.Join(actions, ","), target, grant.Conditions) {
			continue
		}

		b.mu.Lock()
		// A phone revocation while the condition read was in flight must win. The DB transaction checks again under a row lock.
		current, readErr := ForDirectory(ctx, p, ix.MachineID, cwd)
		active := readErr == nil && slices.ContainsFunc(current, func(g StandingAuthorization) bool { return g.ID == grant.ID })
		if !active {
			b.mu.Unlock()
			continue
		}
		lang := p.Lang(ctx)
		reason := i18n.T(lang, "assistant-standing_authorizations.basis", i18n.Args{"id": grant.ID, "quote": grant.Quote, "source": grant.Source})
		answer := i18n.T(lang, "assistant-standing_authorizations.continue")
		r := cardpolicy.StandingCardResolution(ix, answers, answer, reason)
		question := cardpolicy.StandingCardQuestionText(ix)
		at, commitErr := a.CommitStanding(ix.ID, r, grant.ID, question, answer, reason)
		b.mu.Unlock()
		if commitErr != nil {
			return grant.ID, at, commitErr
		}
		return grant.ID, at, nil
	}
	return "", time.Time{}, nil
}

func cardDirectoriesMatch(ctx context.Context, p Source, machine, directory, cwd string, ix proto.Interaction) bool {
	paths, ok := cardpolicy.StandingCardPaths(ix)
	if !ok || !path.IsAbs(cwd) {
		return false
	}
	for _, token := range paths {
		norm, ok := cardpolicy.StandingNormalizePathToken(token, cwd)
		if !ok {
			return false
		}
		var identity proto.RepositoryIdentity
		if p.Call(ctx, machine, "git.status", map[string]any{"cwd": norm, "identity_only": true}, &identity) != nil ||
			identity.Version != 1 || !identity.PathResolved || !path.IsAbs(identity.Cwd) {
			return false
		}
		if matches, err := scopeMatches(ctx, p, machine, directory, identity.Cwd); err != nil || !matches {
			return false
		}
	}
	return true
}

// conditions checks the current branch's complete PR snapshot, never statements in the asking card.
func conditions(ctx context.Context, p Source, machine, cwd, action, target string, conditions []string) bool {
	if !cardpolicy.StandingKnownConditions(conditions) {
		return false
	}
	if len(conditions) == 0 && target == "" {
		return true
	}
	var raw json.RawMessage
	if p.Call(ctx, machine, "git.pr", map[string]any{"cwd": cwd}, &raw) != nil {
		return false
	}
	headOID, ok := cardpolicy.StandingPRConditionsValid(raw, target, conditions)
	if !ok {
		return false
	}
	if len(conditions) > 0 && cardpolicy.StandingActionRequiresHeadMatch(action) {
		var identity proto.RepositoryIdentity
		if p.Call(ctx, machine, "git.status", map[string]any{"cwd": cwd, "identity_only": true}, &identity) != nil ||
			identity.Version != 1 || identity.HeadOID == "" || identity.HeadOID != headOID {
			return false
		}
	}
	return true
}
