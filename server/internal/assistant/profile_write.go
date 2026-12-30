package assistant

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistant/convtags"
	"github.com/nwverse/persona/server/internal/assistant/devicelist"
	"github.com/nwverse/persona/server/internal/assistant/directionwake/daemonalert"
	dc "github.com/nwverse/persona/server/internal/assistant/dispatch/dispatchcontrol"
	"github.com/nwverse/persona/server/internal/assistant/featurechannel"
	"github.com/nwverse/persona/server/internal/assistant/instprep"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/launcherlist"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/settings/cachekeepalive"
	"github.com/nwverse/persona/server/internal/assistant/settings/featurechoice"
	"github.com/nwverse/persona/server/internal/assistant/settings/idlecompact"
	"github.com/nwverse/persona/server/internal/assistant/settings/modulevalues"
	"github.com/nwverse/persona/server/internal/assistant/settings/permissions"
	"github.com/nwverse/persona/server/internal/assistant/settings/promptprofile"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/topics"
	"github.com/nwverse/persona/server/internal/assistant/visualanswers"
	"github.com/nwverse/persona/server/internal/assistant/watchstall"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/settingshape"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/workspacenaming"
)

// putSettings applies the partial profile update for PUT and PATCH /api/v1/assistant.
func (s *Service) putSettings(w http.ResponseWriter, r *http.Request) {
	if !fullRole(r) {
		apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot change settings"))
		return
	}
	ctx := r.Context()
	response := func() assistantView {
		out := s.view(ctx, false)
		out.ConversationPinCapabilities = convpins.Capabilities(r, settings.Conditional(s.store()))
		return out
	}
	var in struct {
		settingsFields
		assistantwire.FeatureEdit
		assistantwire.LabExpectations
		AutoFreshSegmentPatch      json.RawMessage         `json:"auto_fresh_segment"`
		ConversationTagFilters     json.RawMessage         `json:"conversation_tag_filters"`
		LeaderOrder                *[]string               `json:"leader_order"`
		TasksKernel                *bool                   `json:"tasks_kernel"`          // Deprecated: Legacy write input (assistant.tasks-kernel).
		ExpectedTasksKernel        *bool                   `json:"expected_tasks_kernel"` // Deprecated: Legacy write check (assistant.tasks-kernel).
		VisualAnswersDensityRaw    json.RawMessage         `json:"visual_answers_density"`
		WorkspaceRulesPatch        json.RawMessage         `json:"workspace_rules"`
		WorkspaceCleanupRetention  taskworkspace.Retention `json:"workspace_cleanup_retention"`
		WorkspaceReclaimOnPRMerged *bool                   `json:"workspace_reclaim_on_pr_merged"`
		WorkspaceReclaimOnArchive  *bool                   `json:"workspace_reclaim_on_archive"`
		Permission                 json.RawMessage         `json:"default_permission_mode"`
		PermissionTierRaw          json.RawMessage         `json:"permission_tier"`
		Readonly                   json.RawMessage         `json:"readonly_mode"`
		ExtensionInstructionsMode  *string                 `json:"extension_instructions_mode"`
		OrchestrationPolicyRaw     json.RawMessage         `json:"orchestration_policy"`
		AutoApproveReversible      *bool                   `json:"auto_approve_reversible_settings"`
		ConfirmAutonomous          *bool                   `json:"confirm_autonomous"`
		OwnerWordsTriagePatch      json.RawMessage         `json:"owner_words_triage_enabled"`
		// Supervision prompts are saved only after the persona_settings approval. Keep ignoring these keys here.
		LeaderAcceptancePromptIgnored json.RawMessage `json:"leader_acceptance_prompt"`
		AutoReviewFocusPromptIgnored  json.RawMessage `json:"auto_review_focus_prompt"`
		MinutesRetention              json.RawMessage `json:"minutes_days"`
		TranscriptionMode             json.RawMessage `json:"meeting_transcription_default"`
		Glossary                      json.RawMessage `json:"meeting_glossary"`
		TranscriptionExtension        json.RawMessage `json:"meeting_transcription_extension"`
		MeetingLiveExplainerRaw       json.RawMessage `json:"meeting_live_explainer"`
		MeetingLiveExplainerCtxRaw    json.RawMessage `json:"meeting_live_explainer_context"`
		MeetingPrivateAskEnabledRaw   json.RawMessage `json:"meeting_private_ask_enabled"`
		MeetingPrivateAskModeRaw      json.RawMessage `json:"meeting_private_ask_mode"`
		DictationMode                 json.RawMessage `json:"dictation_transcription_mode"`
		DictationExtension            json.RawMessage `json:"dictation_transcription_extension"`
		TodosV2QuietHoursPatch        json.RawMessage `json:"todos_v2_quiet_hours"`
	}
	patch := (*Settings)(&in.settingsFields)
	raw, fields, err := settings.DecodeProfilePatch(r, &in)
	if err == nil {
		err = settingshape.UnmarshalSegments(raw, &in, patch.SettingSegments())
	}
	var keepalive cachekeepalive.Patch
	if err == nil {
		err = json.Unmarshal(raw, &keepalive)
	}
	if err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	in.Lists.ReadOnly()
	in.RoutineRelayPushQuiet = nil
	if fields.Has("conversation_groups") && settings.Conditional(s.store()) {
		if s.tagEditor().PutLegacyGroupList(w, r, raw, s.prefs.profile.Expire) {
			apierr.WriteJSON(w, response())
		}
		return
	}
	var triage json.RawMessage
	if in.OwnerWordsTriagePatch != nil {
		setting, ok := s.moduleKernel(r.Context()).Setting(modapi.OwnerWordsTriageEnabledKey)
		if !ok {
			apierr.Write(w, http.StatusBadRequest, modulevalues.Unavailable(modapi.OwnerWordsTriageEnabledKey))
			return
		}
		value, err := setting.Check(in.OwnerWordsTriagePatch)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		triage = value
	}
	if fields.Has(daemonalert.ProfileField) {
		targets, targetErr := daemonalert.CheckTargets(in.DaemonAlert.Targets())
		if targetErr != nil {
			apierr.Write(w, http.StatusBadRequest, targetErr)
			return
		}
		in.DaemonAlert.SetTargets(targets)
	}
	labsSeen, err := in.Features.Receipts()
	if err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	var mode, readonly, tier, policy string
	if in.Permission != nil {
		if err := json.Unmarshal(in.Permission, &mode); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
	}
	if in.Permission != nil && !slices.Contains(proto.PermissionModes, mode) {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-schedule.bad_permission_mode", i18n.Args{"mode": strconv.Quote(mode)}))
		return
	}
	uiLabs := in.Features.Labs()
	resets := settings.UILabResets(raw, uiLabs, in.ExpectedUILabs)
	if (in.Permission != nil || in.Prompt.Saved(promptprofile.WorkGuideKey) || in.Prompt.Saved(promptprofile.RuntimeSlimKey) || in.Topics.Saved(topics.ContextKey) || in.Topics.Saved(topics.AutoKey) ||
		in.AutoApproveReversible != nil || fields.Has(daemonalert.ProfileField) ||
		in.UsageOutcomes.Saved() || in.AgentNotesDispatch != nil || in.AgentNotesDispatchBytes != nil || in.Knowledge.Saved() || in.AgentMemorySearch != nil || in.AgentMemoryCrossProject != nil || in.ToolBudgets.Sent() ||
		in.RestartAutoResume != nil || in.TasksKernel != nil || jsonHasKey(raw, "tasks_kernel") ||
		in.TodosV2AutoSeen != "" || in.TodosV2PendingReviewSLAHours != nil ||
		in.TodosV2CanWaitSLAHours != nil || in.TodosV2FoldChildren != nil ||
		in.TodosV2QuietHoursPatch != nil || in.TodosV2DigestWindowMinutes != nil ||
		uiLabs != (assistantwire.UILabs{}) || len(resets) != 0 || in.Features.Tries() || in.MemoryExtensionStandingBytes != nil ||
		in.VisualAnswersDensityRaw != nil || in.MemoryDreaming != nil || in.MemoryTurnDisplay != nil || in.OutboundVoice.Sent() || in.OutboundCompose.Sent() || in.MemoryEntityNonMain != nil || in.MemoryApplicability != nil || in.MemoryHandoffStanding != nil || in.ApprovalPlainExplain != nil || in.Prompt.Saved(promptprofile.WorkerSlimKey) || in.WaitUntil != nil || in.FeatureChannel != nil || in.FeatureOverrides != nil) && !s.explicitSettingsTarget(w, r) {
		return
	}
	if in.Features.Trial("health_strength_atlas") != nil && !s.healthOn() {
		apierr.Write(w, http.StatusBadRequest, modulevalues.Unavailable("health_strength_atlas"))
		return
	}
	if !settings.AcceptGraduatedLabs(w, in.TasksKernel, in.ExpectedTasksKernel) || !featurechoice.AcceptEdit(w, fields.Has, in.FeatureEdit, s.healthOn()) {
		return
	}
	if menu := fields.OnlyMenu(uiLabs, in.ExpectedUILabs, resets); menu != nil {
		saved, err := s.updateProfile(ctx, nil, profileEditOptions{menu: menu})
		if err != nil {
			writeSettingsSaveError(w, err)
		} else {
			apierr.WriteJSON(w, map[string]any{"manager": s.managerIdentity(), "main_context_menu": saved.Features.Labs().MainContextMenu})
		}
		return
	}
	if fields.OnlyLabsSeen(labsSeen != nil) {
		if err := settings.PutLabsSeen(ctx, settingsHost{s, s}, labsSeen); err != nil {
			writeSettingsSaveError(w, err)
		} else {
			apierr.WriteJSON(w, response())
		}
		return
	}
	density, err := visualanswers.RequestDensity(in.VisualAnswersDensityRaw, in.ExpectedVisualAnswersDensity)
	if err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	if in.Readonly != nil {
		if err := permissions.ReadReadonly(in.Readonly, &readonly); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if !s.explicitSettingsTarget(w, r) {
			return
		}
	}
	var extInstrMode string
	if in.ExtensionInstructionsMode != nil {
		if err := instprep.ValidateExtensionInstructionsModeHTTP(in.ExtensionInstructionsMode, &extInstrMode); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if !s.explicitSettingsTarget(w, r) {
			return
		}
	}
	if in.PermissionTierRaw != nil {
		if !s.explicitSettingsTarget(w, r) {
			return
		}
		if code, err := permissions.ValidatePermissionTierHTTP(in.PermissionTierRaw, in.ConfirmAutonomous, &tier); err != nil {
			apierr.WriteCode(w, http.StatusBadRequest, code, err)
			return
		}
	}
	if in.OrchestrationPolicyRaw != nil {
		if !s.explicitSettingsTarget(w, r) {
			return
		}
		if code, err := permissions.ValidateOrchestrationPolicyHTTP(in.OrchestrationPolicyRaw, in.ConfirmAutonomous, &policy); err != nil {
			apierr.WriteCode(w, http.StatusBadRequest, code, err)
			return
		}
	}
	if in.MaxReworkRounds != nil || fields.Has("max_rework_rounds") {
		if in.MaxReworkRounds == nil || !validMaxReworkRounds(*in.MaxReworkRounds) {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_max_rework_rounds", i18n.Args{"max": todobook.MaxTotalReworkRounds}))
			return
		}
		if !s.explicitSettingsTarget(w, r) {
			return
		}
	}
	for _, b := range []struct {
		val        *bool
		field, err string
	}{
		{in.AutopullIdleDirections, "autopull_idle_directions", "assistant-profile.bad_autopull_idle_directions"},
		{in.AutopullReplenishIdleDirections, "autopull_replenish_idle_directions", "assistant-profile.bad_autopull_replenish_idle_directions"},
		{in.PrioritizeOwnerRequests, "prioritize_owner_requests", "assistant-profile.bad_prioritize_owner_requests"},
		{in.Carry.Sent(), "switch_reference_handoff", "assistant-profile.bad_switch_reference_handoff"},
		{in.Features.Trial("covered_by_task"), "covered_by_task", "assistant-profile.bad_covered_by_task"},
	} {
		if b.val == nil && !fields.Has(b.field) {
			continue
		}
		if b.val == nil {
			apierr.Write(w, http.StatusBadRequest, i18n.Err(b.err))
			return
		}
		if !s.explicitSettingsTarget(w, r) {
			return
		}
	}
	if in.TaskWorkspacePreference != "" && !validWorkspacePreference(in.TaskWorkspacePreference) {
		apierr.Write(w, http.StatusBadRequest, errors.New("task_workspace_preference must be prefer-existing or prefer-new"))
		return
	}
	retentionTouched := fields.Has("workspace_cleanup_retention")
	prMergedTouched := fields.Has("workspace_reclaim_on_pr_merged")
	archiveReclaimTouched := fields.Has("workspace_reclaim_on_archive")
	workspacePolicyTouched := retentionTouched || prMergedTouched || archiveReclaimTouched
	if workspacePolicyTouched {
		if !s.explicitSettingsTarget(w, r) {
			return
		}
		if retentionTouched {
			if _, valid := in.WorkspaceCleanupRetention.Grace(); !valid && in.WorkspaceCleanupRetention != taskworkspace.RetentionOff {
				apierr.WriteCode(w, http.StatusBadRequest, "invalid_workspace_cleanup_retention", i18n.Err("http-status.bad_request"))
				return
			}
		}
		if (prMergedTouched && in.WorkspaceReclaimOnPRMerged == nil) || (archiveReclaimTouched && in.WorkspaceReclaimOnArchive == nil) {
			apierr.WriteCode(w, http.StatusBadRequest, "invalid_workspace_cleanup_retention", i18n.Err("http-status.bad_request"))
			return
		}
	}
	if len(in.WorkspaceRulesPatch) > 0 {
		if !s.explicitSettingsTarget(w, r) {
			return
		}
		if _, err := workspacenaming.Patch(workspacenaming.Rules{}, in.WorkspaceRulesPatch); err != nil {
			namingError(w, err)
			return
		}
	}
	now := time.Now().UTC()
	if err := cmp.Or(in.DispatchPolicy.Check(now), in.StartDefaults.Check(dc.Classes(), now)); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	before, readable := s.settingsLastGood(ctx)
	before = s.effective(ctx, before)
	_, err = before.Features.Acknowledge(labsSeen)
	if err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	machine := before.MachineID
	if in.MachineID != "" {
		if _, ok := s.device(devicelist.Live(ctx), in.MachineID); !ok {
			apierr.Write(w, http.StatusBadRequest, errors.New("unknown machine"))
			return
		}
		machine = in.MachineID
	}
	var launcherEdit models.DefaultLauncherEdit
	if in.Launcher != "" {
		launcherEdit, err = s.models().PrepareDefaultLauncher(ctx, machine, in.Launcher)
		if err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
		if err := s.checkLauncher(ctx, machine, in.Launcher); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
	}
	if d := in.RecordingDays; d != nil && !recordingDaysValid(d, true) {
		apierr.Write(w, http.StatusBadRequest, errors.New("recording_days must be 1–3650"))
		return
	}
	for _, d := range []*int{in.RecordingAudioDays, in.RecordingTextDays} {
		if d != nil && !recordingDaysValid(d, false) {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_recording_days"))
			return
		}
	}
	var conversationTagFilters []string
	tagFiltersWritten := len(in.ConversationTagFilters) > 0
	if tagFiltersWritten && !bytes.Equal(bytes.TrimSpace(in.ConversationTagFilters), []byte("null")) {
		if err := json.Unmarshal(in.ConversationTagFilters, &conversationTagFilters); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		var err error
		conversationTagFilters, err = convtags.NormalizeFilters(conversationTagFilters)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
	}
	conversationGroups, groupsErr := convtags.NormalizeGroups(in.Groups.SavedGroups())
	conversationOrder, orderErr := convpins.NormalizeConversationOrder(in.Lists.Order(), validSessionID)
	if orderErr = cmp.Or(groupsErr, orderErr); orderErr != nil {
		apierr.Write(w, http.StatusBadRequest, orderErr)
		return
	}
	var leaderOrder []string
	if in.LeaderOrder != nil {
		var leaderOrderErr error
		leaderOrder, leaderOrderErr = convpins.NormalizeLeaderOrder(*in.LeaderOrder, validSessionID)
		if leaderOrderErr != nil {
			apierr.Write(w, http.StatusBadRequest, leaderOrderErr)
			return
		}
	}
	if !keepalive.Valid() {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_cache_keepalive"))
		return
	}
	if key := in.IdleCompact.Invalid(idlecompact.MinutesKey); key != "" {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_"+key))
		return
	}

	if err := cmp.Or(settings.ValidateAgentNotesDispatchBytes(in.AgentNotesDispatchBytes), in.ToolBudgets.Check()); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	if err := in.Rotation.Check(); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	var autoFreshPatch assistantwire.AutoFreshSegmentPatch
	if in.AutoFreshSegmentPatch != nil {
		if !s.explicitSettingsTarget(w, r) {
			return
		}
		if s.store() == nil {
			apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
			return
		}
		autoFreshPatch, err = segmentrotate.DecodeAutoFreshSegmentPatch(in.AutoFreshSegmentPatch)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
	}
	if m := in.SupervisionBatchMinutes; m != nil && (*m < 0 || *m > maxSupervisionBatchMinutes) {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_supervision_batch_minutes"))
		return
	}
	if in.StaleTodoAfterMinutes != nil && !validStaleTodoAfterMinutes(*in.StaleTodoAfterMinutes) || in.StaleTodoUnstartedAfterMinutes != nil && !validStaleTodoAfterMinutes(*in.StaleTodoUnstartedAfterMinutes) ||
		in.StaleTodoBriefAfterMinutes != nil && !validStaleTodoAfterMinutes(*in.StaleTodoBriefAfterMinutes) ||
		in.StaleTodoOwnerAfterMinutes != nil && !validStaleTodoAfterMinutes(*in.StaleTodoOwnerAfterMinutes) {
		apierr.Write(w, http.StatusBadRequest, errors.New("stale todo thresholds must be integers from 1 to 10080 minutes"))
		return
	}
	if in.StaleTodoAfterMinutes != nil || in.StaleTodoBriefAfterMinutes != nil || in.StaleTodoOwnerAfterMinutes != nil {
		merged := s.settings(ctx)
		if in.StaleTodoAfterMinutes != nil {
			merged.StaleTodoAfterMinutes = in.StaleTodoAfterMinutes
		}
		if in.StaleTodoBriefAfterMinutes != nil {
			merged.StaleTodoBriefAfterMinutes = in.StaleTodoBriefAfterMinutes
		}
		if in.StaleTodoOwnerAfterMinutes != nil {
			merged.StaleTodoOwnerAfterMinutes = in.StaleTodoOwnerAfterMinutes
		}
		if !validStaleTodoLadder(rawStaleTodoThresholds(merged)) {
			apierr.Write(w, http.StatusBadRequest, errors.New("stale todo thresholds must be ordered: supervisor <= briefing <= owner escalation"))
			return
		}
	}
	if !validSupervisionDigestMinutes(in.SupervisionTodoIntervalMinutes) || !validSupervisionDigestMinutes(in.SupervisionDedupWindowMinutes) {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_supervision_digest_minutes"))
		return
	}
	if m := in.QuestionTimeoutMinutes; m != nil && (*m < 0 || *m > maxQuestionTimeoutMinutes) {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_question_timeout_minutes"))
		return
	}
	if msg := in.WatchStall.Invalid(); msg != "" {
		apierr.Write(w, http.StatusBadRequest, errors.New(msg))
		return
	}
	if m := in.RelayQueueAlertMinutes; m != nil && (*m < 0 || *m > relaypriority.MaxQueueAlertMinutes) {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_relay_queue_alert_minutes"))
		return
	}
	if key := in.IdleCompact.Invalid(idlecompact.TokensKey); key != "" {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_"+key))
		return
	}

	if in.MainCompact.TokensInvalid() {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_main_auto_compact_tokens"))
		return
	}
	if key := in.IdleCompact.Invalid(idlecompact.AgyMinutesKey, idlecompact.AgyTokensKey, idlecompact.ReleaseKey); key != "" {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_"+key))
		return
	}

	if in.MinutesRetention != nil {
		if err := json.Unmarshal(in.MinutesRetention, &in.MinutesDays); err != nil || in.MinutesDays == nil ||
			*in.MinutesDays < minMinutesDays || *in.MinutesDays > maxMinutesDays {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.bad_minutes_days"))
			return
		}
	}
	if m := in.MeetingAttendanceDefault; m != nil && !slices.Contains(meetingRoles, *m) {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-meeting.bad_default_role"))
		return
	}
	if err := checkMeetingGuard(*patch); err != nil {
		apierr.WriteCode(w, http.StatusBadRequest, codeBadMeetingGuard, err)
		return
	}
	if err := in.OutboundVoice.Check(); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	if !proto.ValidApprovalInlinePreviewMaxChars(in.ApprovalInlinePreviewMaxChars) {
		apierr.Write(w, http.StatusBadRequest, errors.New("approval_inline_preview_max_chars must be 0 or 200-16000"))
		return
	}
	if err := cmp.Or(in.OutboundCompose.Check(),
		in.ReplyWake.Check(),
		in.Delivery.Check(), settings.ValidateOptions(
			settings.StringOption(in.AutoSupervisionMode, settings.SupervisionModes, "auto_supervision_mode must be all, outcomes or off"),
			settings.StringOption(in.AgentCardSupervision, cardpolicy.SupervisionScopes(), "agent_card_supervision must be off, main_only, supervised or all"),
			settings.StringOption(in.TodosV2AutoSeen, todosV2AutoSeenModes, "todos_v2_auto_seen must be off, subtasks or all_autonomous"),
			settings.IntOption(in.TodosV2PendingReviewSLAHours, todosV2PendingReviewSLAOptions, "todos_v2_pending_review_sla_hours must be 0, 12, 24 or 48"),
			settings.IntOption(in.TodosV2CanWaitSLAHours, todosV2CanWaitSLAOptions, "todos_v2_can_wait_sla_hours must be 0, 24, 48 or 72"),
			settings.IntOption(in.TodosV2DigestWindowMinutes, todosV2DigestWindowOptions, "todos_v2_digest_window_minutes must be 0, 30, 60 or 120"),
			settings.IntOption(in.MemoryExtensionStandingBytes, memoryExtensionStandingOptions, memoryExtensionStandingBytesInvalid))); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	var todosV2QuietHours string
	if in.TodosV2QuietHoursPatch != nil {
		var qh *string
		if err := json.Unmarshal(in.TodosV2QuietHoursPatch, &qh); err != nil || qh == nil {
			apierr.Write(w, http.StatusBadRequest, errors.New("todos_v2_quiet_hours must be empty or HH:MM-HH:MM (24-hour range with distinct start and end)"))
			return
		}
		todosV2QuietHours = strings.TrimSpace(*qh)
		if todosV2QuietHours != "" {
			if _, ok := settings.ParseQuietHours(todosV2QuietHours); !ok {
				apierr.Write(w, http.StatusBadRequest, errors.New("todos_v2_quiet_hours must be empty or HH:MM-HH:MM (24-hour range with distinct start and end)"))
				return
			}
		}
	}
	if code := s.readMeetingTranscriptionSettings(patch, in.TranscriptionMode, in.Glossary, in.TranscriptionExtension); code != "" {
		apierr.WriteCode(w, http.StatusBadRequest, code, i18n.Err("assistant-meeting."+code))
		return
	}
	if code, err := settings.DecodeMeetingCompanionPatch(&in.MeetingCompanionSettings, in.MeetingLiveExplainerRaw, in.MeetingLiveExplainerCtxRaw, in.MeetingPrivateAskEnabledRaw, in.MeetingPrivateAskModeRaw); code != "" {
		apierr.WriteCode(w, http.StatusBadRequest, code, err)
		return
	}
	if code := s.readDictationSettings(patch, in.DictationMode, in.DictationExtension); code != "" {
		apierr.WriteCode(w, http.StatusBadRequest, code, errors.New(code))
		return
	}
	if p := in.ReviewSamplePercent; p != nil && (*p < 0 || *p > 100) {
		apierr.Write(w, http.StatusBadRequest, errors.New("review_sample_percent must be 0–100"))
		return
	}
	if in.MainCompact.WindowInvalid() {
		apierr.Write(w, http.StatusBadRequest, errors.New("main_compact_window must be 0 or 100000–10000000"))
		return
	}
	if err := cmp.Or(in.Closing.CheckClose(), in.DirectionIdle.Check(), in.Archiving.Check(), in.PRValidation.Check()); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	if err := in.Naming.Check(); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	if in.OwnerApprovalPhrases != nil {
		if _, err := ownerApprovalPhrases(Settings{OwnerApprovalPhrases: in.OwnerApprovalPhrases}); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
	}
	if in.Naming.Sent() && !s.explicitSettingsTarget(w, r) {
		return
	}
	if err := in.Zone.Check(); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	if !readable {
		apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
		return
	}
	if in.Launcher != "" {
		if err := s.models().ChangeDefaultLauncher(ctx, launcherEdit); err != nil {
			if errors.Is(err, models.ErrModelConflict) {
				apierr.Write(w, http.StatusConflict, err)
				return
			}
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
	}
	if in.Main != "" && in.Main != "-" {
		if err := checkNotRouterRole(ctx, s, in.Main, "the main conversation"); err != nil {
			apierr.Write(w, http.StatusConflict, err)
			return
		}
		// The user's from now on, as a main conversation started as one (startMain): no extension keeps its mode.
		if changed, err := s.origins().BecameMain(ctx, in.Main); err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		} else if changed {
			s.publish(ctx)
		}
	}
	launcher := s.launcherNow(ctx)
	var mainMachine string
	if in.Main != "" && in.Main != "-" && in.Main != before.Main {
		mainMachine = s.confirmedMainMachine(ctx, Settings{Main: in.Main, MachineID: machine})
	} else if (in.MachineID != "" || in.Main != "") && in.Main != "-" {
		mainMachine = s.confirmedMainMachine(ctx, before)
		if mainMachine == "" && before.Main != "" && in.MachineID != "" {
			// Keep the legacy route while its inventory is missing. This is a
			// routing hint only; the node must still attest actual execution.
			mainMachine = before.MachineID
		}
	}
	var labsSeenChanged, leadersReordered, notify bool
	var beforeTodoSettings Settings
	var residentTransition convtags.ResidentTransition
	var publishFold func(context.Context)
	var save profileSave
	if in.TodosV2DigestWindowMinutes != nil && s.store() != nil {
		save = saveSettingsWithAttentionDigest
	}
	if err := in.Closing.CheckGrace(); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}

	if workspacePolicyTouched {
		var patch taskworkspace.PolicyPatch
		if retentionTouched {
			v := in.WorkspaceCleanupRetention
			patch.Retention = &v
		}
		patch.ReclaimOnPRMerged = in.WorkspaceReclaimOnPRMerged
		patch.ReclaimOnArchive = in.WorkspaceReclaimOnArchive
		save = s.workspacePolicyWriter(patch, in.TodosV2DigestWindowMinutes != nil)
	}
	saved, err := s.updateProfile(ctx, func(v *Settings, write settings.ProfileEdit) error {
		beforeTodoSettings = *v
		if err := settings.PatchLabs(&v.Features, uiLabs, in.ExpectedUILabs, resets, in.FeatureEdit); err != nil {
			return err
		}
		if in.OwnerWordsTriagePatch != nil {
			v.Modules.Save(modapi.OwnerWordsTriageEnabledKey, triage)
		}
		if labsSeenChanged, err = v.Features.Acknowledge(labsSeen); err != nil {
			return err
		}
		if err := settings.CheckLabsConflicts(in.VisualAnswersDensityRaw, in.ExpectedVisualAnswersDensity, v.Visual.Density(),
			settings.BoolLock("work guide", in.Prompt.Sent(promptprofile.WorkGuideKey), in.ExpectedWorkGuide, v.Prompt.WorkGuide()),
			settings.BoolLock("agents_highlights", in.Features.Trial("agents_highlights"), in.ExpectedAgentsHighlights, v.Features.On(featurechannel.FeatureAgentsHighlights())),
			settings.BoolLock("timeline_highlights", in.Features.Trial("timeline_highlights"), in.ExpectedTimelineHighlights, v.Features.On(featurechannel.FeatureTimelineHighlights())),
			settings.BoolLock("workspace_checkpoint_rewind", in.Features.Trial("workspace_checkpoint_rewind"), in.ExpectedCheckpointRewind, v.Features.On(featurechannel.FeatureWorkspaceCheckpointRewind())),
			settings.BoolLock("readable_work_rows", in.Features.Trial("readable_work_rows"), in.ExpectedReadableWorkRows, v.Features.On(featurechannel.FeatureReadableWorkRows())),
			settings.BoolLock("collaboration_roles", in.Features.Trial("collaboration_roles"), in.ExpectedCollaborationRoles, v.Features.On(featurechannel.FeatureCollaborationRoles())),
			settings.BoolLock("switch_reference_handoff", in.Carry.Sent(), in.ExpectedSwitchReferenceHandoff, v.Carry.ByReference()),
			settings.BoolLock("covered_by_task", in.Features.Trial("covered_by_task"), in.ExpectedCoveredByTask, v.Features.On(featurechannel.FeatureCoveredByTask())),
			settings.BoolLock("intelligent_ui_v1", in.Features.Trial("intelligent_ui_v1"), in.ExpectedIntelligentUIV1, v.Features.On(featurechannel.FeatureIntelligentUIV1())),
			settings.BoolLock("visual_answers_lane2b", in.Features.Trial("visual_answers_lane2b"), in.ExpectedVisualAnswersLane2B, v.Features.On(featurechannel.FeatureVisualAnswersLane2B())),
			settings.BoolLock("health_strength_atlas", in.Features.Trial("health_strength_atlas"), in.ExpectedHealthStrengthAtlas, v.Features.On(featurechannel.FeatureHealthStrengthAtlas())),
			settings.BoolLock("worktree_build_cache", in.Features.Trial("worktree_build_cache"), in.ExpectedWorktreeBuildCache, v.Features.On(featurechannel.FeatureWorktreeBuildCache())),
			settings.BoolLock("sidebar_derived_nav", in.Features.Trial("sidebar_derived_nav"), in.ExpectedSidebarDerivedNav, settings.BoolOn(v.Features.Trial("sidebar_derived_nav")))); err != nil {
			return err
		}
		if len(in.WorkspaceRulesPatch) > 0 {
			if err := v.Workspaces.Patch(in.WorkspaceRulesPatch); err != nil {
				return err
			}
		}
		*v = s.profileDefaults(ctx, *v)
		v.MachineID, v.Launcher = machine, cmp.Or(in.Launcher, launcher)
		if in.Main == "-" {
			v.setMain(v.mainSelection().Cleared())
		} else if in.Main != "" && in.Main != before.Main {
			if err := checkNotRouterRole(ctx, s, in.Main, "the main conversation"); err != nil {
				return err
			}
			v.setMain(v.mainSelection().Chosen(in.Main, mainMachine))
		} else {
			v.setMain(v.mainSelection().Bound(before.Main, mainMachine))
		}
		v.Zone.Apply(in.Zone)
		v.Notes = cmp.Or(in.Notes, v.Notes)
		if in.OwnerAliases != nil {
			v.OwnerAliases = knowledge.OwnerAliases(in.OwnerAliases)
		}
		if fields.Has(daemonalert.ProfileField) {
			v.DaemonAlert = in.DaemonAlert
		}
		settings.ApplyOptionalBools(
			settings.CopyBool(&v.SupervisedTasksQuietUnread, in.SupervisedTasksQuietUnread),
			settings.CopyBool(&v.ApprovalPlainExplain, in.ApprovalPlainExplain),
			settings.CopyBool(&v.ApprovalMirrorMain, in.ApprovalMirrorMain),
			settings.CopyBool(&v.ApprovalInlinePreview, in.ApprovalInlinePreview),
		)
		if in.ApprovalInlinePreviewMaxChars != nil {
			v.ApprovalInlinePreviewMaxChars = proto.NormalizeApprovalInlinePreviewMaxChars(in.ApprovalInlinePreviewMaxChars)
		}
		if in.ApprovalMirrorTools != nil {
			tools := cleanApprovalMirrorTools(*in.ApprovalMirrorTools)
			v.ApprovalMirrorTools = &tools
		}
		v.Keepalive.Apply(keepalive)
		v.IdleCompact.Apply(in.IdleCompact)
		v.MainCompact.Apply(in.MainCompact)
		v.Rotation.Apply(in.Rotation)
		if in.AutoFreshSegmentPatch != nil {
			if _, err := s.applyAutoFreshSegment(v, autoFreshPatch); err != nil {
				return err
			}
		}
		if in.StartRequestedTasks != nil {
			v.StartRequestedTasks = in.StartRequestedTasks
		}
		v.Closing.Apply(in.Closing)
		v.Archiving.Apply(in.Archiving)
		v.DirectionIdle.Apply(in.DirectionIdle)
		if in.TaskWorkspacePreference != "" {
			v.TaskWorkspacePreference = in.TaskWorkspacePreference
		}
		v.ReplyWake.Apply(in.ReplyWake)
		if in.Readonly != nil {
			v.Permissions.SetReadonly(readonly)
		}
		if in.ExtensionInstructionsMode != nil {
			v.Instructions.SetMode(extInstrMode)
		}
		if err := v.Permissions.Patch(sentMember(in.PermissionTierRaw, tier), sentMember(in.OrchestrationPolicyRaw, policy), &mode, settings.BoolOn(in.ConfirmAutonomous), &v.ParkWatchAutoApprove); err != nil {
			return err
		}
		if in.MaxReworkRounds != nil {
			n := *in.MaxReworkRounds
			v.MaxReworkRounds = &n
		}
		settings.ApplyOptionalBools(
			settings.CopyBool(&v.SentinelRecovery, in.SentinelRecovery),
			settings.CopyBool(&v.AutopullIdleDirections, in.AutopullIdleDirections),
			settings.CopyBool(&v.AutopullReplenishIdleDirections, in.AutopullReplenishIdleDirections),
			settings.CopyBool(&v.PrioritizeOwnerRequests, in.PrioritizeOwnerRequests),
		)
		if in.SentinelRecoveryMaxNudges != nil {
			n := *in.SentinelRecoveryMaxNudges
			if n < 1 {
				n = 1
			}
			if n > 3 {
				n = 3
			}
			v.SentinelRecoveryMaxNudges = &n
		}
		if in.RecordingDays != nil { // the old name: a client from before #16412 sets the audio's days
			v.RecordingAudioDays = in.RecordingDays
		}
		if in.RecordingAudioDays != nil {
			v.RecordingAudioDays = in.RecordingAudioDays
		}
		if in.RecordingTextDays != nil {
			v.RecordingTextDays = in.RecordingTextDays
		}
		if in.MinutesDays != nil {
			v.MinutesDays = in.MinutesDays
		}
		// kb_topics is accepted on PUT for rolling-upgrade compatibility with older clients, but topic curation stays always on.
		settings.ApplyOptionalBools(
			settings.CopyBool(&v.RestartAutoResume, in.RestartAutoResume),
		)
		if fold := in.MainBackground.SavedFold(); fold != nil {
			var foldErr error
			if publishFold, foldErr = s.applyLegacyBackgroundFold(ctx, v, write, fold); foldErr != nil {
				return foldErr
			}
		}
		if in.FoldRoutineRelayReplies != nil {
			settings.SetFoldRoutineRelayReplies(&v.FoldRoutineRelayReplies, &v.RoutineRelayPushQuiet, *in.FoldRoutineRelayReplies)
		}
		settings.ApplyOptionalBools(
			settings.CopyBool(&v.AgentNotesDispatch, in.AgentNotesDispatch),
			settings.CopyBool(&v.AgentMemoryCrossProject, in.AgentMemoryCrossProject),
			settings.CopyBool(&v.AgentMemorySearch, in.AgentMemorySearch),
		)
		if in.AgentNotesDispatchBytes != nil {
			v.AgentNotesDispatchBytes = in.AgentNotesDispatchBytes
		}
		if in.TodosV2AutoSeen != "" {
			v.TodosV2AutoSeen = in.TodosV2AutoSeen
		}
		if in.TodosV2PendingReviewSLAHours != nil {
			v.TodosV2PendingReviewSLAHours = in.TodosV2PendingReviewSLAHours
		}
		if in.TodosV2CanWaitSLAHours != nil {
			v.TodosV2CanWaitSLAHours = in.TodosV2CanWaitSLAHours
		}
		if in.TodosV2QuietHoursPatch != nil {
			v.TodosV2QuietHours = todosV2QuietHours
		}
		if in.TodosV2DigestWindowMinutes != nil {
			v.setAttentionDigest(*in.TodosV2DigestWindowMinutes, false)
		}
		settings.ApplyOptionalBools(
			settings.CopyBool(&v.TodosV2FoldChildren, in.TodosV2FoldChildren),
		)
		if in.AutoApproveReversible != nil {
			v.Permissions.SaveReversible(new(*in.AutoApproveReversible))
		}
		if in.VisualAnswersDensityRaw != nil {
			v.Visual.SetDensity(density)
		}
		v.Features.Apply(in.Features)
		if in.MemoryExtensionStandingBytes != nil {
			v.MemoryExtensionStandingBytes = in.MemoryExtensionStandingBytes
		}
		if in.Lists.Order() != nil {
			v.Lists.SetOrder(conversationOrder)
		}
		if tr, err := v.Groups.Edit(ctx, write, in.Groups.SavedGroups() != nil, conversationGroups, tagFiltersWritten, conversationTagFilters, func(prev, next []assistantwire.ConversationGroup, records convtags.Records) (convtags.ResidentTransition, error) {
			return s.syncResidentsInMemory(ctx, v, prev, next, records, records, nil, settings.GuardedReader(write))
		}); err != nil {
			return err
		} else {
			residentTransition = tr
		}
		if in.LeaderOrder != nil {
			reordered := convpins.ReorderLeaders(v.Leaders, leaderOrder)
			if !slices.Equal(v.Leaders, reordered) {
				v.Leaders = reordered
				leadersReordered = true
			}
		}
		if in.MeetingAttendanceDefault != nil {
			v.MeetingAttendanceDefault = in.MeetingAttendanceDefault
		}
		if in.MeetingTranscriptionDefault != nil {
			v.MeetingTranscriptionDefault = in.MeetingTranscriptionDefault
		}
		if in.MeetingGlossary != nil {
			v.MeetingGlossary = in.MeetingGlossary
		}
		putMeetingGuard(v, *patch)
		settings.ApplyMeetingCompanionPatch(&v.MeetingCompanionSettings, in.MeetingCompanionSettings)
		if in.MeetingTranscriptionExtension != nil {
			v.MeetingTranscriptionExtension = in.MeetingTranscriptionExtension
			v.MeetingTranscriptionInstall = in.MeetingTranscriptionInstall // readMeetingTranscriptionSettings's, never the body's
		}
		if in.DictationTranscriptionMode != nil {
			v.DictationTranscriptionMode = in.DictationTranscriptionMode
		}
		if in.DictationTranscriptionExtension != nil {
			v.DictationTranscriptionExtension = in.DictationTranscriptionExtension
			v.DictationTranscriptionInstall = in.DictationTranscriptionInstall
		}
		v.Delivery.Apply(in.Delivery)
		if in.ReviewSamplePercent != nil {
			v.ReviewSamplePercent = in.ReviewSamplePercent
		}
		v.Process.Apply(in.Process)
		v.PRValidation.Apply(in.PRValidation)
		v.Following.Apply(in.Following)
		v.Carry.Apply(in.Carry)
		v.OwnerReplyApproval = cmp.Or(in.OwnerReplyApproval, v.OwnerReplyApproval)
		v.PersistentOwnerActionCards = cmp.Or(in.PersistentOwnerActionCards, v.PersistentOwnerActionCards)
		if in.OwnerApprovalPhrases != nil {
			v.OwnerApprovalPhrases = in.OwnerApprovalPhrases
		}
		v.AgentTasks = cmp.Or(in.AgentTasks, v.AgentTasks)
		v.TaskLessons = cmp.Or(in.TaskLessons, v.TaskLessons)
		v.WaitUntil = cmp.Or(in.WaitUntil, v.WaitUntil)
		v.AcceptGoalLandingCheck = cmp.Or(in.AcceptGoalLandingCheck, v.AcceptGoalLandingCheck)
		v.AcceptUnlandedFollowupRequired = cmp.Or(in.AcceptUnlandedFollowupRequired, v.AcceptUnlandedFollowupRequired)
		v.HandoffRequiresStructure = cmp.Or(in.HandoffRequiresStructure, v.HandoffRequiresStructure)
		v.MemoryDreaming = cmp.Or(in.MemoryDreaming, v.MemoryDreaming)
		v.MemoryTurnDisplay = cmp.Or(in.MemoryTurnDisplay, v.MemoryTurnDisplay)
		v.OutboundVoice.Apply(in.OutboundVoice)
		v.OutboundCompose.Apply(in.OutboundCompose)
		v.MemoryEntityNonMain = cmp.Or(in.MemoryEntityNonMain, v.MemoryEntityNonMain)
		v.MemoryApplicability = cmp.Or(in.MemoryApplicability, v.MemoryApplicability)
		v.MemoryHandoffStanding = cmp.Or(in.MemoryHandoffStanding, v.MemoryHandoffStanding)
		if in.AgentCardSupervision != "" {
			// The scope wins over the older switch in the same body, and keeps it in step for older readers.
			toOwner := in.AgentCardSupervision == agentCardSupervisionOff
			v.AgentCardSupervision, v.AgentCardsToOwner = in.AgentCardSupervision, &toOwner
		} else if in.AgentCardsToOwner != nil {
			v.AgentCardsToOwner = in.AgentCardsToOwner
			v.AgentCardSupervision = agentCardSupervisionMainOnly
			if *in.AgentCardsToOwner {
				v.AgentCardSupervision = agentCardSupervisionOff
			}
		}
		v.Naming.Apply(in.Naming)
		v.MainBackground.Apply(in.MainBackground)
		v.TaskQuiet.Apply(in.TaskQuiet)
		if on := in.Lists.SavedRecentTasks(); on != nil {
			v.Lists.ListRecentTasks(on)
		}
		v.Pages.Apply(in.Pages)
		v.Schedules.Apply(in.Schedules)
		settings.ApplyOptionalBools(
			settings.CopyBool(&v.InboxTriageEnabled, in.InboxTriageEnabled),
			settings.CopyBool(&v.InboxTranslateEnabled, in.InboxTranslateEnabled),
			settings.CopyBool(&v.RuleSuggestionsEnabled, in.RuleSuggestionsEnabled),
			settings.CopyBool(&v.SupervisionDirectionDenoise, in.SupervisionDirectionDenoise),
			settings.CopyBool(&v.DirectionDecisionsWait, in.DirectionDecisionsWait),
		)
		v.InboxSignals = cmp.Or(in.InboxSignals, v.InboxSignals)
		v.InboxTodoForward = cmp.Or(in.InboxTodoForward, v.InboxTodoForward)
		v.PREventsRouteToAgent = cmp.Or(in.PREventsRouteToAgent, v.PREventsRouteToAgent)
		v.InboxPost = cmp.Or(in.InboxPost, v.InboxPost)
		v.NextStep.Apply(in.NextStep)
		if in.MainSupervisesOwnTasks != nil {
			v.selectMainSupervision(*in.MainSupervisesOwnTasks, time.Now().UTC())
		}
		if in.SupervisionBatchMinutes != nil {
			v.SupervisionBatchMinutes = in.SupervisionBatchMinutes
		}
		if in.SupervisionDigestEnabled != nil {
			v.SupervisionDigestEnabled = in.SupervisionDigestEnabled
		}
		if in.SupervisionTodoIntervalMinutes != nil {
			v.SupervisionTodoIntervalMinutes = in.SupervisionTodoIntervalMinutes
		}
		if in.SupervisionDedupWindowMinutes != nil {
			v.SupervisionDedupWindowMinutes = in.SupervisionDedupWindowMinutes
		}
		if in.StaleTodoEnabled != nil {
			v.StaleTodoEnabled = in.StaleTodoEnabled
		}
		if in.StaleTodoAfterMinutes != nil {
			v.StaleTodoAfterMinutes = in.StaleTodoAfterMinutes
		}
		if in.StaleTodoUnstartedAfterMinutes != nil {
			v.StaleTodoUnstartedAfterMinutes = in.StaleTodoUnstartedAfterMinutes
		}
		if in.StaleTodoBriefAfterMinutes != nil {
			v.StaleTodoBriefAfterMinutes = in.StaleTodoBriefAfterMinutes
		}
		if in.StaleTodoOwnerAfterMinutes != nil {
			v.StaleTodoOwnerAfterMinutes = in.StaleTodoOwnerAfterMinutes
		}
		if in.QuestionTimeoutMinutes != nil {
			v.QuestionTimeoutMinutes = in.QuestionTimeoutMinutes
		}
		if in.ParkWatchAutoApprove != nil {
			v.ParkWatchAutoApprove = in.ParkWatchAutoApprove
		}
		watchstall.ApplyPatch(&v.WatchStall, &in.WatchStall)
		v.ToolBudgets.Apply(in.ToolBudgets)
		v.Topics.Apply(in.Topics)
		v.UsageOutcomes.Apply(in.UsageOutcomes)
		v.Knowledge.Apply(in.Knowledge)
		if in.RelayQueueAlertMinutes != nil {
			v.RelayQueueAlertMinutes = in.RelayQueueAlertMinutes
		}
		relaypriority.ApplyBoolPtr(&v.RelayNoInterruptOwnerTurn, in.RelayNoInterruptOwnerTurn)
		if in.SupervisionTriage != nil {
			v.SupervisionTriage = in.SupervisionTriage
		}
		v.Prompt.Apply(in.Prompt)
		if in.AutoSupervisionMode != "" {
			// The mode wins over the older switch in the same body, and keeps it in step for older readers.
			on := in.AutoSupervisionMode != settings.SupervisionModeOff
			v.AutoSupervisionMode, v.AutoSupervisionMessages = in.AutoSupervisionMode, &on
		} else if in.AutoSupervisionMessages != nil {
			v.AutoSupervisionMessages = in.AutoSupervisionMessages
			v.AutoSupervisionMode = settings.SupervisionModeOff
			if *in.AutoSupervisionMessages {
				v.AutoSupervisionMode = settings.SupervisionModeAll
			}
		}
		v.DispatchPolicy.Apply(in.DispatchPolicy)
		v.StartDefaults.Apply(in.StartDefaults) // this route is full credentials only
		return settings.ApplyEmptyTurnNudge(&v.EmptyTurnNudge, &v.EmptyTurnNudgeMaxAttempts, in.EmptyTurnNudge, in.EmptyTurnNudgeMaxAttempts)
	}, profileEditOptions{save: save, notify: &notify, selectMain: in.Main != ""})
	if err != nil {
		writeSettingsSaveError(w, err)
		return
	}
	s.finishProfileResidents(ctx, residentTransition)
	if publishFold != nil {
		publishFold(ctx)
	}
	if labsSeenChanged {
		settings.PublishLabsSeen(ctx, settingsHost{s, s}, saved.Features.LabsSeen())
	}
	if workspacePolicyTouched {
		s.todos.reclaimWake.Notify()
	}
	todoProjectionChanged := todoRevisionPrefsOf(saved) != todoRevisionPrefsOf(beforeTodoSettings)
	if todoProjectionChanged {
		s.todoRevisionChanged()
	}
	strengthAtlasChanged := settings.BoolOn(beforeTodoSettings.Features.Trial("health_strength_atlas")) != settings.BoolOn(saved.Features.Trial("health_strength_atlas"))
	sidebarDerivedNavChanged := settings.BoolOn(saved.Features.Trial("sidebar_derived_nav")) != settings.BoolOn(beforeTodoSettings.Features.Trial("sidebar_derived_nav"))
	if notify || strengthAtlasChanged || workspacePolicyTouched || todoProjectionChanged || leadersReordered || saved.todosV2AutoSeenMode() != beforeTodoSettings.todosV2AutoSeenMode() ||
		saved.todosV2QuietHours() != beforeTodoSettings.todosV2QuietHours() ||
		saved.todosV2DigestWindowMinutes() != beforeTodoSettings.todosV2DigestWindowMinutes() ||
		beforeTodoSettings.Features.Labs() != saved.Features.Labs() ||
		assistantwire.LabChoiceOf(beforeTodoSettings.Permissions.SavedReversible()) != assistantwire.LabChoiceOf(saved.Permissions.SavedReversible()) ||
		saved.Features.On(featurechannel.FeatureAgentsHighlights()) != beforeTodoSettings.Features.On(featurechannel.FeatureAgentsHighlights()) ||
		saved.Features.On(featurechannel.FeatureTimelineHighlights()) != beforeTodoSettings.Features.On(featurechannel.FeatureTimelineHighlights()) ||
		saved.Features.On(featurechannel.FeatureWorkspaceCheckpointRewind()) != beforeTodoSettings.Features.On(featurechannel.FeatureWorkspaceCheckpointRewind()) ||
		saved.Carry.ByReference() != beforeTodoSettings.Carry.ByReference() ||
		saved.Features.On(featurechannel.FeatureCollaborationRoles()) != beforeTodoSettings.Features.On(featurechannel.FeatureCollaborationRoles()) ||
		beforeTodoSettings.Visual.Density() != saved.Visual.Density() || settings.BoolOn(beforeTodoSettings.Features.Trial("intelligent_ui_v1")) != settings.BoolOn(saved.Features.Trial("intelligent_ui_v1")) || settings.BoolOn(beforeTodoSettings.Features.Trial("visual_answers_lane2b")) != settings.BoolOn(saved.Features.Trial("visual_answers_lane2b")) ||
		settings.BoolOn(saved.Features.Trial("worktree_build_cache")) != settings.BoolOn(beforeTodoSettings.Features.Trial("worktree_build_cache")) ||
		sidebarDerivedNavChanged || (beforeTodoSettings.Features.Trial("sidebar_derived_nav") == nil) != (saved.Features.Trial("sidebar_derived_nav") == nil) || saved.supervisedTasksQuietUnreadOn() != beforeTodoSettings.supervisedTasksQuietUnreadOn() || saved.Features.Channel() != beforeTodoSettings.Features.Channel() || saved.Permissions.SavedTier() != beforeTodoSettings.Permissions.SavedTier() {
		broadcastSettingsChanged(ctx, s)
	}
	if saved.Permissions.SavedTier() != beforeTodoSettings.Permissions.SavedTier() {
		s.models().SyncCursorPermissionMode(ctx)
	}
	if beforeTodoSettings.IdleCompact.On(idlecompact.AgyOnKey) != saved.IdleCompact.On(idlecompact.AgyOnKey) {
		s.logf("assistant: agy_idle_auto_compact changed: %v -> %v (route=PUT /api/v1/assistant client=%q)", beforeTodoSettings.IdleCompact.On(idlecompact.AgyOnKey), saved.IdleCompact.On(idlecompact.AgyOnKey), r.Header.Get("X-Persona-Client"))
	}
	if settings.BoolOn(beforeTodoSettings.Features.Trial("worktree_build_cache")) != settings.BoolOn(saved.Features.Trial("worktree_build_cache")) {
		s.logf("assistant: worktree_build_cache changed: %t -> %t (route=PUT /api/v1/assistant client=%q)", settings.BoolOn(beforeTodoSettings.Features.Trial("worktree_build_cache")), settings.BoolOn(saved.Features.Trial("worktree_build_cache")), r.Header.Get("X-Persona-Client"))
	}
	if sidebarDerivedNavChanged {
		s.logf("assistant: sidebar_derived_nav changed: %t -> %t (route=PUT /api/v1/assistant client=%q)", settings.BoolOn(beforeTodoSettings.Features.Trial("sidebar_derived_nav")), settings.BoolOn(saved.Features.Trial("sidebar_derived_nav")), r.Header.Get("X-Persona-Client"))
	}
	s.settingsChanged(ctx)
	if beforeTodoSettings.Schedules.Paused() != saved.Schedules.Paused() {
		s.schedule().WakeSchedule() // re-check the due list immediately on pause and resume
	}
	if in.OutboundVoice.Sent() || in.OutboundCompose.SentDocBrief() || in.ApprovalInlinePreview != nil || in.ApprovalInlinePreviewMaxChars != nil {
		s.mcpChanges.Notify()
		_, _ = s.invalidateAssistantLark(ctx)
	}
	if leadersReordered {
		s.directionTreeSoon()
	}
	// Revoke already captured requests as part of a policy edit. Forwarding stays
	// available; only a subsequent genuine request can rearm the snapshot.
	cacheBefore, cacheAfter := before.Keepalive.Policy(), saved.Keepalive.Policy()
	if !keepalive.Empty() && cacheBefore != cacheAfter {
		clearCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		for _, ref := range s.cacheKeepaliveRefs(ctx, before) {
			_ = s.call(clearCtx, ref.MachineID, "assistant.cache_clear", map[string]any{"session_id": ref.SessionID, "cache_keepalive_enabled": cacheAfter.Enabled}, nil)
		}
	}
	if in.SupervisionBatchMinutes != nil && supervisionBatchMinutesOf(s.settings(ctx)) != supervisionBatchMinutesOf(before) ||
		in.SupervisionDigestEnabled != nil || in.SupervisionTodoIntervalMinutes != nil || in.SupervisionDedupWindowMinutes != nil {
		s.rescheduleSupervision()
	}
	if in.MeetingTranscriptionExtension != nil || in.DictationTranscriptionExtension != nil {
		s.transcriptionReadinessChanged() // named again: probed again (the answer stands meanwhile)
	}
	if in.Pages.Saved() && before.Pages.Dashboards() != s.settings(ctx).Pages.Dashboards() {
		s.viewsComp().PagesListChanged(ctx) // the sidebar's Dashboards come or go (views/pages_events.go)
	}
	if in.Main != "" && in.Main != "-" && in.Main != before.Main {
		if before.Main != "" {
			s.handOverMainTasks(context.WithoutCancel(ctx), before.Main, in.Main)  // its open tasks follow the main conversation (main_handover.go)
			s.handOverMainAlways(context.WithoutCancel(ctx), before.Main, in.Main) // its Always-allow grants follow once (#16158)
		} else {
			s.handOverFormerMainTasks(context.WithoutCancel(ctx)) // after newMain / clearMain, old main sits in Former
			if len(before.Former) > 0 && before.Former[0].SessionID != "" && before.Former[0].SessionID != in.Main {
				s.handOverMainAlways(context.WithoutCancel(ctx), before.Former[0].SessionID, in.Main)
			}
		}
	}
	out := response()
	if notice := permissions.OrchestrationPolicyNotice(in.OrchestrationPolicyRaw); notice != "" {
		out.OrchestrationPolicyNotice = notice // model_led was written and saved as guided: the client tells the owner once
	}
	apierr.WriteJSON(w, out)
}

// checkLauncher: the assistant runs Claude Code (claude -p), Codex (codex app-server) or an agent runtime that says it
// can (its launcher has assistant: docs/integrations/runtimes.md "Assistant"); anything else would fail every message. One that can't
// be probed now goes.
func (s *Service) checkLauncher(ctx context.Context, machine, launcher string) error {
	if proto.IsExternalLauncher(launcher) {
		return i18n.Err("external-adapter.purpose_unsupported")
	}
	if launcher == "claude" {
		return nil
	}
	if _, ok := s.device(ctx, machine); !ok || s.runtimeAssistantLauncher(ctx, machine, launcher) {
		return nil
	}
	var res struct {
		Detail proto.LauncherDetail `json:"detail"`
	}
	pctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	err := s.call(pctx, machine, DeviceLaunchersProbe, map[string]any{"name": launcher}, &res)
	cancel()
	if err == nil && res.Detail.Agent != "" && res.Detail.Agent != "claude" && res.Detail.Agent != "codex" {
		return i18n.Err("assistant-profile.launcher_agent", i18n.Args{"launcher": launcher, "agent": res.Detail.Agent})
	}
	return nil
}

// runtimeAssistantLauncher: launcher is one an agent runtime on machine offers to run the assistant (the node's
// launchers.list says assistant), not a login-shell launcher to probe.
func (s *Service) runtimeAssistantLauncher(ctx context.Context, machine, launcher string) bool {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var res struct {
		Launchers []proto.Launcher `json:"launchers"`
	}
	if err := s.models().CachedLauncherList(ctx, machine, launcherlist.ReadIn(""), &res); err != nil {
		return false
	}
	return slices.ContainsFunc(res.Launchers, func(l proto.Launcher) bool { return l.Name == launcher && l.Assistant })
}

func writeSettingsSaveError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, settings.ErrLabsConflict):
		apierr.WriteCode(w, http.StatusConflict, "configuration_conflict", err)
	case errors.Is(err, settings.ErrProfileConflict), errors.Is(err, convtags.ErrResidentLimit):
		apierr.Write(w, http.StatusConflict, err)
	case errors.Is(err, permissions.ErrConfirmRequired):
		apierr.WriteCode(w, http.StatusBadRequest, permissions.CodeFullAccessConfirmRequired, err)
	case errors.Is(err, featurechoice.ErrLabsSeenLimit), errors.Is(err, segmentrotate.ErrAutoFreshSegmentPatch), errors.Is(err, settings.ErrInvalidEmptyTurnNudgeMax):
		apierr.Write(w, http.StatusBadRequest, err)
	case errors.Is(err, errAssistantSettingsUnread), errors.Is(err, convtags.ErrResidentUnavailable):
		apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
	default:
		apierr.Write(w, http.StatusInternalServerError, err)
	}
}

// sentMember is text as an optional member of a request: nil when raw says it was not sent.
func sentMember(raw json.RawMessage, text string) *string {
	if raw == nil {
		return nil
	}
	return &text
}
