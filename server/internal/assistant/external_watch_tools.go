package assistant

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/externalbinding/externalbindingadapt"
	"github.com/nwverse/persona/server/internal/assistant/externalsourcestore"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const watchSourceTool = "watch_source"

var (
	// ownerWatchCreateRe matches explicit watch/alert creation phrasing in Chinese,
	// English, and Japanese. Matched only against hub-vouched text from the owner's
	// current turn via schedule_consent.go's verifiedOwnerTurnTexts.
	ownerWatchCreateRe = lazyre.New(`(?i)` + strings.Join([]string{
		// Chinese watch / alert / tell-me phrasing
		`盯(?:一下|下|着|住|事|紧)?`, // i18n-ignore: matches owner's Chinese watch request
		`关注(?:一下|下|着)?`,      // i18n-ignore: matches owner's Chinese watch request
		`(?:建|加|设|开)(?:一个|个|条)?(?:盯事|监控|监听|订阅提醒|提醒规则)`, // i18n-ignore: matches owner's Chinese watch request
		`(?:有|收到|来了|发来|发了|提到|提及|出现|更新|发布|@我|艾特我).{0,24}(?:告诉我|通知我|提醒我|叫我|推给我|发给我|发我|私我|说一声|喊我|报一声|汇报|汇总|总结|帮我看|帮我读|帮我处理)`, // i18n-ignore: matches owner's Chinese watch request
		`(?:告诉我|通知我|提醒我|推给我|发给我|叫我).{0,16}(?:有|收到|来了|提到|更新|发布|新邮件|新消息|新动态|邮件|消息|群|仓库|订阅)`,                                 // i18n-ignore: matches owner's Chinese watch request
		// English watch / alert / notify-on-event phrasing
		`\b(?:watch|watching|monitor|monitoring|keep\s+an?\s+eye\s+on|alert\s+me|notify\s+me|ping\s+me|tell\s+me|let\s+me\s+know|message\s+me)\b`,
		`\b(?:whenever|when|if|next\s+time)\b.{0,40}\b(?:email|emails|mail|mails|message|messages|mentions?|says?|posts?|publishes?|updates?|opens?|merges?|comments?|replies?|arrives?|comes?\s+in)\b`,
		// Japanese watch / alert phrasing
		`監視|見張|ウォッチ|通知して|教えて|知らせて|連絡して|リマインドして`,                                    // i18n-ignore: matches owner's Japanese watch request
		`(?:メール|メッセージ|投稿|更新|メンション|届いたら|来たら|出たら).{0,20}(?:教えて|通知|知らせ|連絡|まとめ|要約|確認)`, // i18n-ignore: matches owner's Japanese watch request
	}, `|`))

	ownerWatchTargetRe = lazyre.New(`(?i)盯事|盯|监控|监听|提醒规则|watch|alert|ウォッチ|監視`) // i18n-ignore: matches owner's watch target phrasing
)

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
	apply := func(ctx context.Context) (string, error) {
		id := w.ExternalWatchID("watch_" + randomHex(8))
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
	shown, err := json.Marshal(map[string]any{"action": "create", "watch": normalized})
	if err != nil {
		return "", err
	}
	now := time.Now().UTC()
	summary := externalWatchApprovalSummary(l, false, normalized)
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
	shown, err := json.Marshal(map[string]any{"action": "resume", "watch": existing})
	if err != nil {
		return "", err
	}
	now := time.Now().UTC()
	summary := externalWatchApprovalSummary(l, true, existing.ExternalWatchInput)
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
		return ownerTextRequestsWatchResume(combined, watchID, watchTitle)
	}
	return ownerTextRequestsWatchCreate(combined)
}

func ownerTextRequestsWatchCreate(text string) bool {
	return ownerWatchCreateRe.MatchString(text)
}

func ownerTextRequestsWatchResume(text, watchID, watchTitle string) bool {
	if !schedule.OwnerRecurringEditActionRe.MatchString(text) {
		return false
	}
	if ownerWatchTargetRe.MatchString(text) || ownerWatchCreateRe.MatchString(text) {
		return true
	}
	lowerText := strings.ToLower(text)
	if id := strings.TrimSpace(watchID); id != "" && strings.Contains(lowerText, strings.ToLower(id)) {
		return true
	}
	if title := strings.TrimSpace(watchTitle); title != "" {
		minRunes := 3
		if len(title) > utf8.RuneCountInString(title) {
			minRunes = 2
		}
		if utf8.RuneCountInString(title) >= minRunes && strings.Contains(lowerText, strings.ToLower(title)) {
			return true
		}
	}
	return false
}

func externalWatchApprovalSummary(l i18n.Lang, resume bool, spec w.ExternalWatchInput) string {
	const prefix = "assistant-external_watches."
	source := externalWatchSourceLabel(l, spec.ExternalRef)
	key := prefix + "create_watch"
	if resume {
		key = prefix + "resume_watch"
	}
	parts := []string{i18n.T(l, key, i18n.Args{"title": spec.Title, "source": source})}
	if len(spec.PreFilter.Senders) > 0 {
		parts = append(parts, i18n.T(l, prefix+"filter_senders", i18n.Args{"value": strings.Join(spec.PreFilter.Senders, ", ")}))
	}
	if len(spec.PreFilter.Keywords) > 0 {
		parts = append(parts, i18n.T(l, prefix+"filter_keywords", i18n.Args{"value": strings.Join(spec.PreFilter.Keywords, ", ")}))
	}
	if len(spec.PreFilter.Mentions) > 0 {
		parts = append(parts, i18n.T(l, prefix+"filter_mentions", i18n.Args{"value": strings.Join(spec.PreFilter.Mentions, ", ")}))
	}
	if spec.OnMatch == w.ExternalWatchActionWake {
		parts = append(parts, i18n.T(l, prefix+"on_match_wake"))
	} else {
		parts = append(parts, i18n.T(l, prefix+"on_match_notify"))
	}
	if spec.OneShot {
		parts = append(parts, i18n.T(l, prefix+"one_shot"))
	} else {
		parts = append(parts, i18n.T(l, prefix+"standing"))
	}
	return strings.Join(parts, "\n")
}

func watchToolJSONResult(v any) proto.ToolResult {
	raw, err := json.Marshal(v)
	if err != nil {
		return proto.TextResult(fmt.Sprintf("encode watch result: %v", err), true)
	}
	return proto.TextResult(string(raw), false)
}
