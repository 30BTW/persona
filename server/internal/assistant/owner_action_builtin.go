package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/exttools"
	"github.com/nwverse/persona/server/internal/assistant/mcpdedup"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/ownercard"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

type ownerBuiltinPreparation struct {
	display           string
	digest            string
	revision          *int64
	modelProfileWrite bool
	profileAfter      map[string]models.ModelProfile
	clearsProfiles    bool
}

func advanceOwnerProfilePlan(ctx context.Context, prepared ownerBuiltinPreparation) error {
	if !prepared.modelProfileWrite && !prepared.clearsProfiles {
		return nil
	}
	return models.AdvanceOwnerProfilePlan(ctx, prepared.revision, prepared.profileAfter, prepared.clearsProfiles)
}

// prepareOwnerBuiltin reuses the managed setter or profile dry-run. It performs
// no write and publishes no ordinary card of its own.
func (s *Service) prepareOwnerBuiltin(ctx context.Context, machine, session, tool string, input json.RawMessage) (ownerBuiltinPreparation, error) {
	if tool == "persona_settings" {
		var a personaSettingsInput
		dec := json.NewDecoder(bytes.NewReader(input))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&a); err != nil {
			return ownerBuiltinPreparation{}, err
		}
		if a.Action == "remove" && len(a.Value) == 0 && a.ID != "" {
			a.Value, _ = json.Marshal(a.ID)
		}
		if a.Action != "set" && a.Action != "add" && a.Action != "remove" {
			return ownerBuiltinPreparation{}, fmt.Errorf("persona_settings %q is read-only or not a batchable write", a.Action)
		}
		call := ToolCall{MachineID: machine, SessionID: session}
		if err := s.checkPersonaSettingLocation(ctx, call, a); err != nil {
			return ownerBuiltinPreparation{}, err
		}
		setting, found, err := s.lookupManagedOwnSetting(ctx, a.Key)
		if err != nil {
			return ownerBuiltinPreparation{}, err
		}
		if !found {
			return ownerBuiltinPreparation{}, fmt.Errorf("%s is not a managed built-in setting; use its ordinary approval path", a.Key)
		}
		change, err := s.prepareOwnSettingAction(ctx, setting, a.Action, a.Value)
		if err != nil {
			return ownerBuiltinPreparation{}, err
		}
		if change == nil || change.apply == nil {
			return ownerBuiltinPreparation{}, errors.New("the built-in setting has nothing to change; no batch item was created")
		}
		proposal := change.card(s.lang(ctx))
		digest := change.effectiveDigest(a.Key, a.Action, proposal)
		display := proposal
		if settings.SensitiveKey(a.Key) || (change.preview != nil && change.preview.redacted) {
			display = settings.RedactSensitiveSummary(settingCardTitle(setting, s.lang(ctx)), a.Action)
		}
		return ownerBuiltinPreparation{display: display, digest: digest, revision: change.revision,
			modelProfileWrite: change.modelProfileWrite, profileAfter: change.profileAfter}, nil
	}

	var approval models.ModelProfileApproval
	var err error
	switch tool {
	case "model_profile_switch":
		var in struct {
			ID string `json:"id"`
		}
		dec := json.NewDecoder(bytes.NewReader(input))
		dec.DisallowUnknownFields()
		if err = dec.Decode(&in); err == nil {
			approval, err = s.models().PrepareModelProfileSwitch(ctx, in.ID)
		}
	case "model_profile_rollback":
		var in struct{}
		dec := json.NewDecoder(bytes.NewReader(input))
		dec.DisallowUnknownFields()
		if err = dec.Decode(&in); err == nil {
			approval, err = s.models().PrepareModelProfileRollback(ctx)
		}
	case "model_profile_deactivate", "model_profile_clear":
		if err = models.DecodeManagedProfileJSON(input, &struct{}{}); err == nil {
			approval, err = s.models().PrepareModelProfileRemoval(ctx, tool)
		}
	default:
		return ownerBuiltinPreparation{}, fmt.Errorf("%s is not a supported built-in write", tool)
	}
	if err != nil {
		return ownerBuiltinPreparation{}, err
	}
	return ownerBuiltinPreparation{display: approval.Display, digest: approval.Digest(), revision: &approval.Revision, clearsProfiles: tool == "model_profile_clear"}, nil
}

func ownerChangeMatches(change *ownChange, display, digest string, item ownerActionItem) bool {
	return ownercard.DisplayMatches(item, display, digest, change.revision)
}

func (s *Service) consumeOwnerBuiltin(ctx context.Context, machine, session, tool string, input json.RawMessage) (*ownerActionExecution, error) {
	if !ownerBuiltinWrite(tool) {
		return nil, nil
	}
	book, err := s.ownerActions()
	if err != nil {
		// A store without the exact-approval CAS capability cannot contain a
		// built-in grant. Keep the ordinary direct-call path available.
		return nil, nil
	}
	return book.ConsumeBuiltin(ctx, machine, session, tool, input)
}

type ownerActionCompletedError struct{ err error }

func (e ownerActionCompletedError) Error() string { return e.err.Error() }
func (e ownerActionCompletedError) Unwrap() error { return e.err }

// finishOwnerBuiltin turns a failed built-in call into an explicit partial
// result and makes later approved items unusable. Success is item-scoped; it
// never claims that a whole batch completed.
func (s *Service) finishOwnerBuiltin(ctx context.Context, execution ownerActionExecution, text string, runErr error) (string, error) {
	if ownercard.IsPlanItem(ctx, execution) {
		return text, runErr
	}
	book, err := s.ownerActions()
	if err != nil {
		return "", err
	}
	completed := false
	var afterWrite ownerActionCompletedError
	if errors.As(runErr, &afterWrite) {
		completed = true
		runErr = afterWrite.err
	}
	report, recordErr := book.FinishBuiltin(ctx, execution, runErr, completed)
	if runErr != nil {
		if recordErr != nil {
			return "", fmt.Errorf("built-in batch item %d/%d failed: %v; recording the stopping point also failed: %v. Do not retry or execute later items", execution.Position, execution.Total, runErr, recordErr)
		}
		return "", errors.New(report)
	}
	if recordErr != nil {
		return "", fmt.Errorf("built-in batch item %d/%d completed, but recording its outcome failed: %v. Do not retry it or execute later items", execution.Position, execution.Total, recordErr)
	}
	suffix := fmt.Sprintf("Owner-action batch item %d/%d completed (%s).", execution.Position, execution.Total, execution.Item.ID)
	if strings.TrimSpace(text) == "" {
		return suffix, nil
	}
	return text + "\n" + suffix, nil
}

func (s *Service) codeWriteAllowed(ctx context.Context, machine string, p mcpdedup.Request) bool {
	session := p.SessionID()
	return p.ValidCodeWrite() && s.CodeModeLevel(ctx).AllowsWrite() && toolSetOf(ctx) == "" &&
		(p.Origin() == "" || p.Origin() == OriginUser) && !s.isBackgroundSession(ctx, session) &&
		!s.isRoom(session) && !s.isGuest(ctx, machine, session) && s.visitor(ctx, machine, session) == "" &&
		s.assistantCaller(ctx, machine, session) && (p.Name() == ownerActionPrepareTool || s.codeWriteTarget(ctx, machine, session, p.Name()))
}

func (s *Service) codeWriteTarget(ctx context.Context, machine, session, name string) bool {
	_, err := s.codeWriteOffer(ctx, machine, session, name)
	return err == nil
}

func (s *Service) codeWriteOffer(ctx context.Context, machine, session, name string) (string, error) {
	return exttools.CodeWriteOffer(ctx, machine, session, name, s.ext, s.sessionMCPToolsChecked)
}

func (s *Service) ownerActionDrafts(ctx context.Context, machine, session string, plan bool) func(string, json.RawMessage) (ownerActionDraft, error) {
	ctx = models.WithOwnerProfilePlan(ctx)
	return func(tool string, input json.RawMessage) (ownerActionDraft, error) {
		var draft ownerActionDraft
		var err error
		if plan {
			draft.OfferDigest, err = s.codeWriteOffer(ctx, machine, session, tool)
			if err != nil {
				return draft, err
			}
			if ownercard.IsTodoUpdateTool(tool) {
				return s.prepareCodeTodo(ctx, machine, tool, input, draft)
			}
		}
		if ownerBuiltinWrite(tool) {
			prepared, err := s.prepareOwnerBuiltin(ctx, machine, session, tool, input)
			if err != nil {
				return draft, err
			}
			draft.Display, draft.DisplayDigest, draft.Revision = prepared.display, prepared.digest, prepared.revision
			return draft, advanceOwnerProfilePlan(ctx, prepared)
		}
		if !exttools.ConnectorWrite(s.ext, tool) {
			return draft, fmt.Errorf("%s is not a known side-effecting connector or supported built-in write", tool)
		}
		return draft, nil
	}
}

func (s *Service) prepareCodeTodo(ctx context.Context, machine, tool string, input json.RawMessage, draft ownerActionDraft) (ownerActionDraft, error) {
	id, err := ownercard.ValidateTaskEditPlan(tool, input)
	if err != nil {
		return draft, err
	}
	todo, found, err := s.todo(ctx, id)
	if err != nil {
		return draft, err
	}
	if !found || s.todoPolicyBlocked(ctx, machine, todo, true) {
		return draft, errors.New("the to-do is unavailable for a planned edit")
	}
	revision := todo.UpdatedAt.UnixNano()
	draft.Revision = &revision
	return draft, nil
}

func (s *Service) runCodePlan(ctx context.Context, book *ownerActionBook, batch ownerActionBatch, allow bool) (string, error) {
	if allow {
		err := book.RunPlan(ctx, batch, func(ctx context.Context, item ownerActionItem) (proto.ToolResult, error) {
			machine, session := batch.MachineID, batch.SessionID
			if !s.CodeModeLevel(ctx).AllowsWrite() || !s.assistantCaller(ctx, machine, session) || s.isGuest(ctx, machine, session) {
				return proto.ToolResult{}, errors.New("Code Mode writes are no longer available in this conversation")
			}
			if _, err := s.toolVisibilityRefusal(ctx, machine, session, item.Tool, true); err != nil {
				return proto.ToolResult{}, err
			}
			if digest, err := s.codeWriteOffer(ctx, machine, session, item.Tool); err != nil || digest != item.OfferDigest {
				return proto.ToolResult{}, errors.New("the approved tool offer changed before execution")
			}
			// A fresh exact grant has already been spent in Postgres. The item's ID
			// names the child receipt independently of the parent MCP call.
			args := json.RawMessage(item.Canonical)
			p := mcpdedup.NewRequest(session, item.ID, item.Tool, args).WithAssistant(true)
			return s.fleet.mcpOps.Do(ctx, mcpdedup.StoreOf(s.store()), machine, p, func(ctx context.Context) mcpdedup.Outcome {
				return mcpdedup.Done(s.mcpCall(ctx, machine, session, item.Tool, args, true))
			})
		})
		if err != nil {
			s.logf("code mode plan %s stopped: %v", batch.ID, i18n.Localize(err, s.lang(ctx)))
		}
	}
	return book.PlanStatus(context.WithoutCancel(ctx), batch.MachineID, batch.SessionID, batch.ID)
}
