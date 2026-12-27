package assistant

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// consumeModelProfileApproval is the owner's one-time approval of tool with exactly these arguments, as the models'
// tools take it (models/profile_tools.go).
func (s *Service) consumeModelProfileApproval(ctx context.Context, machine, self, tool string, args json.RawMessage) (*models.ToolApproval, error) {
	execution, err := s.consumeOwnerBuiltin(ctx, machine, self, tool, args)
	if err != nil || execution == nil {
		return nil, err
	}
	return &models.ToolApproval{Revision: execution.Item.Revision, Display: execution.Item.Display, Digest: execution.Item.DisplayDigest,
		Finish: func(ctx context.Context, text string, written bool, err error) (string, error) {
			if written && err != nil {
				err = ownerActionCompletedError{err: err}
			}
			return s.finishOwnerBuiltin(ctx, *execution, text, err)
		}}, nil
}

// An exact batch grant and a standalone phone card both approve the same proposal.
func (s *Service) toolModelProfileRemoval(ctx context.Context, machine, self, tool string, args json.RawMessage) (string, error) {
	if err := models.DecodeManagedProfileJSON(args, &struct{}{}); err != nil {
		return "", err
	}
	execution, err := s.consumeOwnerBuiltin(ctx, machine, self, tool, args)
	if err != nil {
		return "", err
	}
	title := "assistant-model_profiles.title_deactivate"
	if tool == "model_profile_clear" {
		title = "assistant-model_profiles.title_clear"
	}
	setting := ownSetting{
		Setting:   Setting{Key: tool},
		toolName:  tool,
		cardTitle: func(l i18n.Lang) string { return i18n.T(l, title) },
		set: func(ctx context.Context, _ json.RawMessage) (*ownChange, error) {
			proposal, err := s.models().PrepareModelProfileRemoval(ctx, tool)
			if err != nil {
				return nil, err
			}
			applyFn := func(ctx context.Context) (string, error) {
				return s.applyApprovedModelProfileRemoval(ctx, tool, proposal)
			}
			ch := &ownChange{
				applyChecksProposal: true,
				revision:            &proposal.Revision,
				proposalDigest:      proposal.Digest(),
				decisionClass:       proto.DecisionDirection,
				cardText:            func(i18n.Lang) string { return proposal.Display },
				apply:               applyFn,
			}
			if tool == "model_profile_clear" {
				ch.decisionClass = proto.DecisionIrreversible
			} else {
				active := proposal.Active()
				restoreTool, restoreArgs := "model_profile_deactivate", json.RawMessage(`{}`)
				if active != "" {
					restoreTool = "model_profile_switch"
					restoreArgs = reversibleSettingJSON(map[string]string{"id": active})
				}
				ch.reversible = &reversibleSetting{
					before:      reversibleSettingJSON(map[string]any{"revision": proposal.Revision, "active": active}),
					after:       reversibleSettingJSON(map[string]any{"revision": proposal.Revision, "active": ""}),
					customSave:  applyFn,
					toolName:    tool,
					operation:   tool,
					restoreTool: restoreTool,
					restoreArgs: restoreArgs,
				}
			}
			return ch, nil
		},
	}
	return s.ownSettingActionExact(ctx, ToolCall{MachineID: machine, SessionID: self}, setting, "set", args, execution)
}

func (s *Service) applyApprovedModelProfileRemoval(ctx context.Context, tool string, approved models.ModelProfileApproval) (string, error) {
	if err := s.models().ApplyApprovedModelProfileRemoval(ctx, tool, approved); err != nil {
		return "", err
	}
	v, err := s.models().ModelProfilesView(ctx)
	if err != nil {
		return "", ownerActionCompletedError{err: err}
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return "", ownerActionCompletedError{err: err}
	}
	return string(raw), nil
}

// modelProfileContext is the snapshot's model profile line: read outside the ordinary source cache so every turn
// observes a switch, including a rollback to no profile, and a tier edited in the profile in use.
func (s *Service) modelProfileContext(ctx context.Context) *prompts.SnapshotProfile {
	p, active, err := s.models().ActiveModelProfileResolved(ctx)
	return prompts.ModelProfileSnapshot(p, active, err)
}
