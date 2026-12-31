package assistant

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/proto"
)

const readonlyModeKey = "assistant.readonly_mode"

// ownerApproved reports whether the owner started t themselves or granted its launch, on a card that named its mode.
func (t *PlanTask) ownerApproved() bool {
	return t.OwnerStarted || t.PermissionConfirmation != nil || t.ExecutionDecisionID != ""
}

// startReadonlyMode is the readonly_mode t's own start follows.
func (t *PlanTask) startReadonlyMode(setting string) string {
	return permconfirm.StartReadonlyMode(setting, t.roleInitial, t.ownerApproved(), t.PermissionConfirmation)
}

// followupReadonlyMode is the readonly_mode for an Agent that goes on with t. A plan that cannot be read may have been approved.
func (s *Service) followupReadonlyMode(ctx context.Context, t Todo) string {
	return permconfirm.FollowupReadonlyMode(s.settings(ctx).Permissions.Readonly(), func() bool {
		p, i, err := s.findPlanAssignment(ctx, t, nil)
		return err != nil || p == nil && t.PlanID != "" || p != nil && p.Tasks[i].ownerApproved()
	})
}

func (s *Service) setReadonlyMode(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	change, assign, err := settings.PrepareReadonlyMode(raw, s.settings(ctx).Permissions.Readonly(), func() bool { return s.store() != nil },
		s.updatePreparedSetting, s.settingsChanged, func(v *Settings, mode string) { v.Permissions.SetReadonly(mode) })
	if err != nil {
		return nil, err
	}
	if assign == nil {
		return &ownChange{summary: change.Summary()}, nil
	}
	// Relaxing the enforced read-only ceiling to prompt-only is an owner-only boundary change: neither the
	// assistant in an autonomous turn nor an external-content turn may make it on the owner's behalf. The same
	// class travels through the single and batch cards, which take the highest class across items.
	return &ownChange{
		batchProfile:  &reversibleSetting{assign: assign},
		cardText:      change.CardText(),
		apply:         change.ApplyFunc(),
		decisionClass: proto.DecisionInPerson,
	}, nil
}
