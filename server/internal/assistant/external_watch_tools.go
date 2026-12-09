package assistant

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/externalbinding/externalbindingadapt"
	"github.com/nwverse/persona/server/internal/assistant/externalsourcestore"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const watchSourceTool = "watch_source"

func isExternalWatchTool(name string) bool {
	return name == watchSourceTool
}

func (s *Service) externalWatchTools(ctx context.Context, machine, session string) []proto.Tool {
	if machine == "" || session == "" {
		return nil
	}
	if _, ok := s.store().(externalWatchStore); !ok {
		return nil
	}
	if s.isPageRoutineConversation(ctx, machine, session) || s.isGuest(ctx, machine, session) {
		return nil
	}
	return localizedMCPTools(toolsNamed([]string{watchSourceTool}), s.toolLanguage(ctx))
}

type watchSourceInput struct {
	Action          string                `json:"action"`
	WatchID         w.ExternalWatchID     `json:"watch_id,omitempty"`
	Title           string                `json:"title,omitempty"`
	Ref             *w.ExternalRef        `json:"external_ref,omitempty"`
	Senders         []string              `json:"senders,omitempty"`
	Keywords        []string              `json:"keywords,omitempty"`
	Mentions        []string              `json:"mentions,omitempty"`
	OnMatch         w.ExternalWatchAction `json:"on_match,omitempty"`
	OneShot         bool                  `json:"one_shot,omitempty"`
	Instruction     string                `json:"instruction,omitempty"`
	NewConversation bool                  `json:"new_conversation,omitempty"`
	Status          w.ExternalWatchStatus `json:"status,omitempty"`
	UserRequested   bool                  `json:"user_requested,omitempty"`
}

func (s *Service) toolWatchSource(ctx context.Context, call ToolCall, raw json.RawMessage) proto.ToolResult {
	if s.isPageRoutineConversation(ctx, call.MachineID, call.SessionID) || s.isGuest(ctx, call.MachineID, call.SessionID) {
		return proto.TextResult("watch_source is not available in this conversation.", true)
	}
	if err := s.dispatchScheduleGuard(ctx, call.MachineID, call.SessionID); err != nil {
		return proto.TextResult(err.Error(), true)
	}
	store, ok := s.store().(externalWatchStore)
	if !ok {
		return proto.TextResult("External watches are unavailable.", true)
	}
	var in *watchSourceInput
	if err := jsonv2.Unmarshal(raw, &in, jsonv2.RejectUnknownMembers(true)); err != nil || in == nil {
		return proto.TextResult("invalid watch_source arguments", true)
	}
	space, _ := s.knownSpace(ctx, call.SessionID)
	switch in.Action {
	case "list":
		if in.WatchID != "" || in.Ref != nil || len(in.Senders) != 0 || len(in.Keywords) != 0 || len(in.Mentions) != 0 || in.OnMatch != "" {
			return proto.TextResult("list accepts only an optional status filter", true)
		}
		var status w.ExternalWatchStatus
		if in.Status != "" {
			var err error
			status, err = externalbindingadapt.WatchStatus(in.Status)
			if err != nil {
				return proto.TextResult(err.Error(), true)
			}
		}
		list, err := store.ListExternalWatches(ctx, space, status)
		if err != nil {
			return proto.TextResult(err.Error(), true)
		}
		return watchToolJSONResult(map[string]any{"watches": list})
	case "create":
		text, err := s.createExternalWatchTool(ctx, call, store, space, in)
		if err != nil {
			return proto.TextResult(err.Error(), true)
		}
		return proto.TextResult(text, false)
	case "pause":
		if in.WatchID == "" {
			return proto.TextResult("pause requires watch_id", true)
		}
		existing, found, err := store.ExternalWatch(ctx, in.WatchID)
		if err != nil {
			return proto.TextResult(err.Error(), true)
		}
		if !found || existing.Space != space {
			return proto.TextResult(externalsourcestore.ErrWatchNotFound.Error(), true)
		}
		saved, err := store.SetExternalWatchStatus(ctx, in.WatchID, w.ExternalWatchPaused, time.Now().UTC())
		if err != nil {
			return proto.TextResult(err.Error(), true)
		}
		s.broadcastWatchesChanged(ctx)
		return watchToolJSONResult(map[string]any{"watch": saved})
	case "resume":
		text, err := s.resumeExternalWatchTool(ctx, call, store, space, in)
		if err != nil {
			return proto.TextResult(err.Error(), true)
		}
		return proto.TextResult(text, false)
	case "delete":
		if in.WatchID == "" {
			return proto.TextResult("delete requires watch_id", true)
		}
		existing, found, err := store.ExternalWatch(ctx, in.WatchID)
		if err != nil {
			return proto.TextResult(err.Error(), true)
		}
		if !found || existing.Space != space {
			return proto.TextResult(externalsourcestore.ErrWatchNotFound.Error(), true)
		}
		if err := store.DeleteExternalWatch(ctx, in.WatchID); err != nil {
			return proto.TextResult(err.Error(), true)
		}
		s.broadcastWatchesChanged(ctx)
		return watchToolJSONResult(map[string]any{"deleted": true, "watch_id": in.WatchID})
	default:
		return proto.TextResult("action must be create, list, pause, resume, or delete", true)
	}
}

func (s *Service) createExternalWatchTool(ctx context.Context, call ToolCall, store externalWatchStore, space string, in *watchSourceInput) (string, error) {
	if in.Ref == nil {
		return "", errors.New("create requires external_ref")
	}
	if strings.TrimSpace(string(in.OnMatch)) == "" {
		return "", errors.New("create requires explicit on_match: notify or wake")
	}
	spec := w.ExternalWatchInput{
		Title:       in.Title,
		ExternalRef: *in.Ref,
		PreFilter: w.ExternalPreFilter{
			Senders:  in.Senders,
			Keywords: in.Keywords,
			Mentions: in.Mentions,
		},
		OnMatch:         in.OnMatch,
		OneShot:         in.OneShot,
		Instruction:     in.Instruction,
		MachineID:       w.ExternalWatchMachineID(call.MachineID),
		SessionID:       w.ExternalWatchSessionID(call.SessionID),
		NewConversation: in.NewConversation,
		Space:           space,
	}
	normalized, err := externalbindingadapt.WatchInput(spec)
	if err != nil {
		return "", err
	}
	l := s.lang(ctx)
	if normalized.Title == "" {
		normalized.Title = externalWatchSourceLabel(l, normalized.ExternalRef)
	}
	id := w.ExternalWatchID("watch_" + randomHex(8))
	apply := func(ctx context.Context) (string, error) {
		saved, err := store.CreateExternalWatch(ctx, id, normalized, time.Now().UTC())
		if err != nil {
			return "", err
		}
		s.broadcastWatchesChanged(ctx)
		raw, err := json.Marshal(map[string]any{"watch": saved})
		return string(raw), err
	}
	if s.watchOwnerConsentVerified(ctx, call.MachineID, call.SessionID, in.UserRequested, false, "", normalized.Title) {
		return apply(ctx)
	}
	summary := schedule.ExternalWatchApprovalSummary(l, false, externalWatchSourceLabel(l, normalized.ExternalRef), normalized)
	if cardpolicy.InternalWatchEligible(s.internalFleetAutonomyCallerOK(ctx, call.MachineID, call.SessionID), space, normalized.Space, string(normalized.OnMatch)) {
		var out string
		err := s.auditFleetAutonomy(ctx, call.MachineID, call.SessionID, watchSourceTool, "watch_source.create", string(id), summary,
			json.RawMessage("null"), reversibleSettingJSON(normalized), watchSourceTool,
			reversibleSettingJSON(map[string]any{"action": "delete", "watch_id": id}),
			proto.DecisionDirection, func(saveCtx context.Context) error {
				var saveErr error
				out, saveErr = apply(saveCtx)
				return saveErr
			})
		return out, err
	}
	shown, err := json.Marshal(map[string]any{"action": "create", "watch": normalized})
	if err != nil {
		return "", err
	}
	now := time.Now().UTC()
	outcome, err := s.waitPreparedCard(ctx, proto.Interaction{
		ID:            "ix_" + randomHex(6),
		MachineID:     call.MachineID,
		SessionID:     call.SessionID,
		Kind:          proto.IxPermission,
		ToolName:      watchSourceTool,
		Summary:       summary,
		ToolInput:     shown,
		SessionTitle:  "Persona",
		DecisionClass: proto.DecisionDirection,
		CreatedAt:     now,
		ExpiresAt:     now.Add(settingCardWait),
	}, approvalops.Operation{
		Replacement: call.MachineID + "\x00" + call.SessionID + "\x00watch\x00new\x00" + normalized.Title,
		Denied:      i18n.T(l, "assistant-external_watches.declined"),
		Unanswered:  prompts.RenderSettingUnanswered(),
		Apply: func(ctx context.Context, _ proto.Resolution) (string, error) {
			return apply(ctx)
		},
	})
	return outcome.Text, err
}

func (s *Service) resumeExternalWatchTool(ctx context.Context, call ToolCall, store externalWatchStore, space string, in *watchSourceInput) (string, error) {
	if in.WatchID == "" {
		return "", errors.New("resume requires watch_id")
	}
	existing, found, err := store.ExternalWatch(ctx, in.WatchID)
	if err != nil {
		return "", err
	}
	if !found || existing.Space != space {
		return "", externalsourcestore.ErrWatchNotFound
	}
	apply := func(ctx context.Context) (string, error) {
		cur, ok, err := store.ExternalWatch(ctx, in.WatchID)
		if err != nil {
			return "", err
		}
		if !ok || cur.Space != space {
			return "", approvalops.ErrStale
		}
		saved, err := store.SetExternalWatchStatus(ctx, in.WatchID, w.ExternalWatchActive, time.Now().UTC())
		if err != nil {
			if errors.Is(err, externalsourcestore.ErrWatchNotFound) {
				return "", approvalops.ErrStale
			}
			return "", err
		}
		s.broadcastWatchesChanged(ctx)
		raw, err := json.Marshal(map[string]any{"watch": saved})
		return string(raw), err
	}
	if s.watchOwnerConsentVerified(ctx, call.MachineID, call.SessionID, in.UserRequested, true, string(existing.ID), existing.Title) {
		return apply(ctx)
	}
	l := s.lang(ctx)
	summary := schedule.ExternalWatchApprovalSummary(l, true, externalWatchSourceLabel(l, existing.ExternalRef), existing.ExternalWatchInput)
	if cardpolicy.InternalWatchEligible(s.internalFleetAutonomyCallerOK(ctx, call.MachineID, call.SessionID), space, existing.Space, string(existing.OnMatch)) {
		var out string
		err := s.auditFleetAutonomy(ctx, call.MachineID, call.SessionID, watchSourceTool, "watch_source.resume", string(existing.ID), summary,
			reversibleSettingJSON(existing.Status), reversibleSettingJSON(w.ExternalWatchActive), watchSourceTool,
			reversibleSettingJSON(map[string]any{"action": "pause", "watch_id": existing.ID}),
			proto.DecisionDirection, func(saveCtx context.Context) error {
				var saveErr error
				out, saveErr = apply(saveCtx)
				return saveErr
			})
		return out, err
	}
	shown, err := json.Marshal(map[string]any{"action": "resume", "watch": existing})
	if err != nil {
		return "", err
	}
	now := time.Now().UTC()
	outcome, err := s.waitPreparedCard(ctx, proto.Interaction{
		ID:            "ix_" + randomHex(6),
		MachineID:     call.MachineID,
		SessionID:     call.SessionID,
		Kind:          proto.IxPermission,
		ToolName:      watchSourceTool,
		Summary:       summary,
		ToolInput:     shown,
		SessionTitle:  "Persona",
		DecisionClass: proto.DecisionDirection,
		CreatedAt:     now,
		ExpiresAt:     now.Add(settingCardWait),
	}, approvalops.Operation{
		Replacement: call.MachineID + "\x00" + call.SessionID + "\x00watch\x00" + string(existing.ID),
		Denied:      i18n.T(l, "assistant-external_watches.declined"),
		Unanswered:  prompts.RenderSettingUnanswered(),
		Apply: func(ctx context.Context, _ proto.Resolution) (string, error) {
			return apply(ctx)
		},
	})
	return outcome.Text, err
}

// watchOwnerConsentVerified reuses #21455's shared server-side owner-turn verifier
// (verifiedOwnerTurnTexts in schedule_consent.go) so creating or resuming a watch rule
// bypasses confirmation only when explicitly requested by the owner in the current turn.
// The model's user_requested flag is necessary (to distinguish model-inferred proposals)
// but never sufficient on its own.
func (s *Service) watchOwnerConsentVerified(ctx context.Context, machine, session string, userRequested, resume bool, watchID, watchTitle string) bool {
	if !userRequested {
		return false
	}
	texts, ok := s.schedule().VerifiedOwnerTurnTexts(ctx, machine, session)
	if !ok {
		return false
	}
	combined := strings.TrimSpace(strings.Join(texts, "\n"))
	if combined == "" {
		return false
	}
	if resume {
		return schedule.OwnerTextRequestsWatchResume(combined, watchID, watchTitle)
	}
	return schedule.OwnerTextRequestsWatchCreate(combined)
}

func watchToolJSONResult(v any) proto.ToolResult {
	raw, err := json.Marshal(v)
	if err != nil {
		return proto.TextResult(fmt.Sprintf("encode watch result: %v", err), true)
	}
	return proto.TextResult(string(raw), false)
}
