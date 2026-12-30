package assistant

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistant/agentnaming"
	"github.com/nwverse/persona/server/internal/assistant/agentwait"
	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/conversation/mainchat"
	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/convtags"
	"github.com/nwverse/persona/server/internal/assistant/deployverify"
	"github.com/nwverse/persona/server/internal/assistant/directionwake"
	"github.com/nwverse/persona/server/internal/assistant/directionwake/daemonalert"
	dc "github.com/nwverse/persona/server/internal/assistant/dispatch/dispatchcontrol"
	"github.com/nwverse/persona/server/internal/assistant/factbooks"
	"github.com/nwverse/persona/server/internal/assistant/idleclose"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/maincompact"
	"github.com/nwverse/persona/server/internal/assistant/managedworkspace"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/outboundcomposeadapt"
	"github.com/nwverse/persona/server/internal/assistant/promisecheck"
	"github.com/nwverse/persona/server/internal/assistant/rulebooks"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/assistant/settings/cachekeepalive"
	"github.com/nwverse/persona/server/internal/assistant/settings/dispatchcatalog"
	"github.com/nwverse/persona/server/internal/assistant/settings/featurechoice"
	"github.com/nwverse/persona/server/internal/assistant/settings/mainbackground"
	"github.com/nwverse/persona/server/internal/assistant/settings/modulevalues"
	"github.com/nwverse/persona/server/internal/assistant/settings/processpolicy"
	"github.com/nwverse/persona/server/internal/assistant/settings/promptprofile"
	"github.com/nwverse/persona/server/internal/assistant/settings/prvalidation"
	"github.com/nwverse/persona/server/internal/assistant/settings/retired"
	"github.com/nwverse/persona/server/internal/assistant/settings/supervisionprompt"
	"github.com/nwverse/persona/server/internal/assistant/settings/taskquiet"
	"github.com/nwverse/persona/server/internal/assistant/settings/timezone"
	"github.com/nwverse/persona/server/internal/assistant/settings/toolbudget"
	"github.com/nwverse/persona/server/internal/assistant/startdefaults"
	"github.com/nwverse/persona/server/internal/assistant/suggestnext"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/views"
	"github.com/nwverse/persona/server/internal/assistant/visualanswers"
	"github.com/nwverse/persona/server/internal/assistant/visualevidence"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"net/http"
	"path"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/admissionapi"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/featurechannel"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/instprep"
	"github.com/nwverse/persona/server/internal/assistant/logicalrow"
	"github.com/nwverse/persona/server/internal/assistant/memorycontrols/provenance"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/readiness"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/settings/idlecompact"
	"github.com/nwverse/persona/server/internal/assistant/sidebar"
	"github.com/nwverse/persona/server/internal/assistant/startops"
	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	"github.com/nwverse/persona/server/internal/assistant/todo/radar"
	"github.com/nwverse/persona/server/internal/assistant/toolscope"
	"github.com/nwverse/persona/server/internal/assistant/topics"
	"github.com/nwverse/persona/server/internal/assistant/watchstall"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/settingshape"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/workspacenaming"
)

// The assistant's own settings (settings `assistant`, docs/assistant/assistant.md "Boundary with hub"): the machine its
// conversations run on, its launcher, the user's time zone, "About me", the main conversation and the ones it replaced,
// and whether tasks from the main conversation are told only there. Only the assistant reads and writes them; hub.json's
// assistant section is their default (the hub's hello). It reports what the hub's own features need of them in every
// snapshot (Profile), and serves GET / PUT /api/v1/assistant, the warm-up and the memory routes.

// settingsKey is the setting the assistant keeps them in (the hub wrote the same JSON until 2026-11-04).
const settingsKey = settings.ProfileKey

type profileSave func(context.Context, settings.ProfileEdit, storedSettings) error

type profileEditOptions struct {
	selectMain   bool
	menu         *settings.MenuIntent // menu-only edit, in place of the general callback
	notify       *bool                // let the HTTP writer combine pin and settings notifications
	save         profileSave
	changed      *bool // conditional profile edit, including the first migration
	check        func(Settings) error
	sideRowOnly  func(Settings) bool // the JSON profile was checked but not written
	leaders      func(*[]string, settings.ProfileEdit) error
	inMemory     *Settings // mutate resident leaders on an already-locked CAS proposal without persisting here
	onCommitBook func()    // optional callback run under s.prefs.change after commit (e.g. update s.tags cache)
}

var errAssistantSettingsUnread = errors.New("the assistant's settings could not be read")

// assistantRel is this manager's assistant directory on a machine, relative to its home (node assistant.prepare):
// assistant for the built-in manager, assistant-<id> for another (identity.AssistantDirName), in the state directory. It
// is spelled with the former state directory's name (compat.StateDir), which older nodes join to HOME as it is; a
// current node resolves either spelling to the state directory it runs on (node/assistant_guest.go assistantDirOf,
// #1681), so the spelling never decides where the directory is.
func (s *Service) assistantRel() string {
	return path.Join(compat.StateDir, identity.AssistantDirName(s.id))
}

// modelSettings are the settings in effect as the models read them (settingsView).
func (s *Service) modelSettings(ctx context.Context) models.SettingsView {
	v := s.settings(ctx)
	return models.NewSettingsView(v.MachineID, v.Main, v.mainRouteMachine(), v.Launcher, v.DefaultPermissionMode, v.Fallbacks.SavedLaunchers(), v.Features.On(featurechannel.FeatureCollaborationRoles())).
		WithPermissionTier(v.PermissionTier, permissionTierOf(v)).
		WithMainCompactWindow(v.MainCompact.Window()).
		WithCompactTracked(func(machine, sid string) bool {
			return s.compactRole(ctx, v, machine, sid) != "" || s.supervisionRoleOf(ctx, sid).IsLeader()
		})
}

// savedLauncher is the main chat's launcher as saved ("": none); false while the settings cannot be read.
func (s *Service) savedLauncher(ctx context.Context) (string, bool) {
	v, ok := s.savedSettings(ctx)
	return v.Launcher, ok
}

// savedEffectiveLauncher is the main chat's launcher the saved settings put in effect; false while they cannot be
// read.
func (s *Service) savedEffectiveLauncher(ctx context.Context) (string, bool) {
	v, ok := s.savedSettings(ctx)
	if !ok {
		return "", false
	}
	return s.effective(ctx, v).Launcher, true
}

// Settings are the assistant's settings, as saved.
type Settings struct {
	// Features are the feature channel, the Labs choices and the experiments acknowledged. Modules is what the profile keeps
	// for its modules, and Retired what only an older build reads.
	Features featurechoice.Settings `json:"-"`
	Modules  modulevalues.Settings  `json:"-"`
	Retired  retired.Settings       `json:"-"`
	assistantwire.InboxPaceSettings
	MachineID string `json:"machine_id"`
	Launcher  string `json:"launcher"`
	// DefaultPermissionMode applies to new non-guest conversations and stopped Claude Code resumes without an explicit mode.
	DefaultPermissionMode string `json:"default_permission_mode,omitempty"`
	// PermissionTier is Persona's unified four-tier global permission setting: default, acceptEdits, auto, or bypassPermissions.
	PermissionTier string            `json:"permission_tier,omitempty"`
	Zone           timezone.Settings `json:"-"` // a segment, like Tools
	// Notes, once edited in the app, replace manager.json's assistant.notes.
	Notes *string `json:"notes,omitempty"`
	// OwnerAliases are the names the user adds for kb.owner and the Inbox's triage (settings.OwnerAliasesKey).
	OwnerAliases []string `json:"owner_aliases,omitempty"`
	// Main is the main conversation (the Persona tab opens it): one long-running conversation, the others are side ones.
	Main          string `json:"main,omitempty"`
	MainSelection string `json:"main_selection,omitempty"`  // private generation, including reselection and clear
	MainMachineID string `json:"main_machine_id,omitempty"` // confirmed routing device of Main
	// MainRotatedFrom links the automatically archived predecessor of the current (or next) main chat.
	MainRotatedFrom *SessionRef `json:"main_rotated_from,omitempty"`
	// Former are the main conversations replaced since (newest first, POST /api/v1/assistant/main/new): their machine
	// keeps listing them, archived, however long they are quiet.
	Former []FormerMain `json:"former_main,omitempty"`
	// SupervisedTasksQuietUnread is opt-in (nil is off, preserving upstream defaults): when true, assistant/leader
	// dispatched supervised task sessions (agent_start / task_plan) are treated as digested by their supervisor and
	// stay out of Unread and finished-turn pushes unless escalated (needs_you) or replied to directly by the owner.
	SupervisedTasksQuietUnread *bool                              `json:"supervised_tasks_quiet_unread,omitempty"`
	Prompt                     promptprofile.Settings             `json:"-"` // a segment, like Tools
	ToolBudgets                toolbudget.Settings                `json:"-"` // segments, like Tools
	Instructions               instprep.Settings                  `json:"-"`
	SupervisionPrompts         supervisionprompt.Settings         `json:"-"`
	UsageOutcomes              dispatchcatalog.Settings           `json:"-"`
	Knowledge                  knowledge.BackgroundSearchSettings `json:"-"`
	Topics                     topics.TopicSettings               `json:"-"`
	Visual                     visualanswers.Settings             `json:"-"`
	Evidence                   visualevidence.Settings            `json:"-"`
	NextStep                   suggestnext.SuggestionSettings     `json:"-"`
	Promises                   promisecheck.Settings              `json:"-"`
	Rulebooks                  rulebooks.RulebookSettings         `json:"-"`
	Factbooks                  factbooks.Settings                 `json:"-"`
	Lists                      convpins.Settings                  `json:"-"`
	Groups                     convtags.Settings                  `json:"-"`
	ReplyWake                  agentwait.Settings                 `json:"-"`
	DaemonAlert                daemonalert.Settings               `json:"-"`
	Workspaces                 managedworkspace.Settings          `json:"-"`
	Pages                      views.DashboardSettings            `json:"-"`
	TaskQuiet                  taskquiet.Settings                 `json:"-"`
	MainBackground             mainbackground.Settings            `json:"-"`
	Naming                     agentnaming.NamingSettings         `json:"-"`
	Schedules                  schedule.RunSettings               `json:"-"`
	Fallbacks                  models.FallbackSettings            `json:"-"`
	Delivery                   taskapp.DeliverySettings           `json:"-"`
	DeployVerify               deployverify.Settings              `json:"-"`
	OutboundVoice              outboundvoice.Settings             `json:"-"`
	OutboundCompose            outboundcomposeadapt.Settings      `json:"-"`
	// ApprovalMirrorMain shows eligible non-main assistant permission cards in Main too. Nil is on;
	// changing it applies to new cards, and every existing copy still resolves with its authoritative card.
	ApprovalMirrorMain            *bool `json:"approval_mirror_main,omitempty"`
	ApprovalPlainExplain          *bool `json:"approval_plain_explain,omitempty"`
	ApprovalInlinePreview         *bool `json:"approval_inline_preview,omitempty"`
	ApprovalInlinePreviewMaxChars *int  `json:"approval_inline_preview_max_chars,omitempty"`
	CrossSpaceBorrow              *bool `json:"cross_space_borrow_enabled,omitempty"` // spaceborrow (#29609); nil is off
	RequireOwnerAcceptance        *bool `json:"require_owner_acceptance,omitempty"`   // tasks.require_owner_acceptance (#38708); nil is off
	// ApprovalMirrorTools replaces the write-tool allowlist for new main-conversation and direct-bot
	// copies. Nil uses the default; an empty list disables both routes. Existing copies still finish.
	ApprovalMirrorTools *[]string                 `json:"approval_mirror_tools,omitempty"`
	IdleCompact         idlecompact.Settings      `json:"-"` // a segment, like Tools
	MainCompact         maincompact.Settings      `json:"-"`
	Rotation            mainchat.RotationSettings `json:"-"`
	Keepalive           cachekeepalive.Settings   `json:"-"`
	Closing             idleclose.Settings        `json:"-"`
	Archiving           archiveread.Settings      `json:"-"`
	DirectionIdle       directionwake.Settings    `json:"-"`
	FreshSegment        segmentrotate.Settings    `json:"-"`
	Process             processpolicy.Settings    `json:"-"`
	PRValidation        prvalidation.Settings     `json:"-"`
	Following           convswitch.FollowSettings `json:"-"`
	Carry               convswitch.CarrySettings  `json:"-"`
	// StartRequestedTasks: a task_plan task the user asked for in so many words starts without the card's "Start"
	// (#2559). nil is on (the default).
	StartRequestedTasks     *bool  `json:"start_requested_tasks,omitempty"`
	TaskWorkspacePreference string `json:"task_workspace_preference,omitempty"`
	// ReadonlyMode leaves runtime protection unchanged unless the owner opts into prompt-only task constraints.
	ReadonlyMode string `json:"readonly_mode,omitempty"`
	// OrchestrationPolicy selects the autonomy tier: "guided" (the default) or "autonomous" (opt-in full autonomy,
	// owner Settings REST only). The retired "model_led" reads as guided (retireModelLedPolicy rewrites it once).
	OrchestrationPolicy string `json:"orchestration_policy,omitempty"`

	// MaxReworkRounds configures the stalled/low-ROI rework cap per task before
	// escalating to needs_user (and the autonomous rework ROI reminder threshold).
	// Nil / <= 0 defaults to maxReworkRounds (2). Always bounded by [1, maxTotalReworkRounds].
	MaxReworkRounds *int `json:"max_rework_rounds,omitempty"`
	// SentinelRecovery enables bounded automatic resume nudges (default on) when a supervised task's turn ends on the
	// runtime "No response requested." sentinel (#18675). An explicit false restores the historical sigUnjudged stop.
	SentinelRecovery *bool `json:"sentinel_recovery,omitempty"`
	// SentinelRecoveryMaxNudges caps the automatic resume nudges per recovery episode (default 2, clamped to [1,3]).
	SentinelRecoveryMaxNudges *int  `json:"sentinel_recovery_max_nudges,omitempty"`
	EmptyTurnNudge            *bool `json:"empty_turn_nudge,omitempty"`
	EmptyTurnNudgeMaxAttempts *int  `json:"empty_turn_nudge_max_attempts,omitempty"`
	// AutopullIdleDirections is opt-in (nil/false by default): active when
	// orchestration_policy is "autonomous", auto_supervision_mode is
	// "all" or "outcomes", and this flag is true; periodically wakes idle direction
	// leaders with open capacity and unattended-eligible ready to-dos.
	AutopullIdleDirections *bool `json:"autopull_idle_directions,omitempty"`
	// AutopullReplenishIdleDirections is opt-in (nil/false by default): only when
	// orchestration_policy is "autonomous", auto_supervision_mode == "all",
	// autopull_idle_directions == true, and this flag is true, Persona quietly wakes
	// idle repo-bound directions with zero active agents and zero unattended-eligible
	// ready to-dos (at most once per 24h per direction, with quality backoff) to run
	// a read-only repo scan and replenish 2-3 strictly internal ready engineering to-dos.
	AutopullReplenishIdleDirections *bool `json:"autopull_replenish_idle_directions,omitempty"`
	// PrioritizeOwnerRequests is opt-in (nil/false by default): elevates hub-verified owner-requested to-dos without an explicit override (#26979).
	PrioritizeOwnerRequests *bool `json:"prioritize_owner_requests,omitempty"`
	// RecordingDays is the old single retention of recordings (#3235): read as RecordingAudioDays while that is unset,
	// and a write of it sets RecordingAudioDays (#16412).
	RecordingDays *int `json:"recording_days,omitempty"`
	// RecordingAudioDays: how many days a recording's audio is kept (the phone deletes its copies, audio and text, at
	// it); 0 means forever, nil is RecordingDays or 14 (#16412).
	RecordingAudioDays *int `json:"recording_audio_days,omitempty"`
	// RecordingTextDays: how many days a recording's text (transcript, summary, live log, whoever wrote it) stays in the
	// knowledge base; nil or 0 means forever (#16412).
	RecordingTextDays *int `json:"recording_text_days,omitempty"`
	// MinutesDays: how many days a meeting's minutes stay once its transcript went with RecordingTextDays (#3780,
	// kb/recording_trim.go); nil or 0 means forever. Finite windows are never fewer than the text's (kb.MinutesDaysFor).
	MinutesDays *int `json:"minutes_days,omitempty"`
	// KBTopics is retained on Settings for rolling-upgrade compatibility with older stored profiles and PUT payloads;
	// knowledge point organization by topic is always on.
	KBTopics                      *bool `json:"kb_topics,omitempty"`
	FoldRoutineRelayReplies       *bool `json:"fold_routine_relay_replies,omitempty"` // quiet routine relay reports in main chat
	RoutineRelayPushQuiet         *bool `json:"routine_relay_push_quiet,omitempty"`   // internal decoupled push flag (#37328); nil falls back to legacy coupled condition until migrated
	AgentNotesDispatch            *bool `json:"agent_notes_dispatch,omitempty"`
	AgentNotesDispatchBytes       *int  `json:"agent_notes_dispatch_bytes,omitempty"`
	AgentMemorySearch             *bool `json:"agent_memory_search,omitempty"`
	AutoApproveReversibleSettings *bool `json:"auto_approve_reversible_settings,omitempty"`
	// TodosV2 retains the old Labs preference for binary rollback.
	TodosV2 *bool `json:"todos_v2,omitempty"`
	// RestartAutoResume resumes only supervised sessions proven interrupted by a manager or node restart.
	// nil is off (the default). It is independent of todos_v2; when both are on this stricter path is used.
	RestartAutoResume *bool `json:"restart_auto_resume,omitempty"`
	// TodosV2AutoSeen controls whether autonomously completed to-dos auto-clear unseen badges under todos_v2=true (#16098):
	// "off", "subtasks" (part_of children only), or "all_autonomous" (default when empty).
	TodosV2AutoSeen string `json:"todos_v2_auto_seen,omitempty"`
	// TodosV2PendingReviewSLAHours controls how many hours pending_review stays quiet in working under todos_v2=true
	// before escalating to needs_you (#16098): 0 (off — immediate needs_you), 12, 24 (default when nil), or 48.
	TodosV2PendingReviewSLAHours *int `json:"todos_v2_pending_review_sla_hours,omitempty"`
	// TodosV2CanWaitSLAHours controls how many hours non-critical can_wait decisions wait under todos_v2=true
	// before aging into active needs_you (#16098): 0 (off — never auto-escalate), 24, 48 (default when nil), or 72.
	TodosV2CanWaitSLAHours *int `json:"todos_v2_can_wait_sla_hours,omitempty"`
	// TodosV2FoldChildren controls whether non-urgent child tasks fold under their top-level parent goal in board
	// projection under todos_v2=true (#16098). nil is true (the default).
	TodosV2FoldChildren *bool `json:"todos_v2_fold_children,omitempty"`
	// TodosV2QuietHours is an optional 24-hour local-time quiet window ("HH:MM-HH:MM") under todos_v2=true during
	// which routine non-card, non-P0, non-notify_user pushes downgrade to LevelP2 (#16433). Empty disables it.
	TodosV2QuietHours string `json:"todos_v2_quiet_hours,omitempty"`
	// TodosV2DigestWindowMinutes is an optional burst-coalescing window in minutes under todos_v2=true (#16433):
	// 0 (default, disabled), 30, 60, or 120.
	TodosV2DigestWindowMinutes *int `json:"todos_v2_digest_window_minutes,omitempty"`
	// attentionDigest is the effective digest override from the Manager database. Its legacy JSON field remains
	// readable until the owner saves a workspace digest.
	attentionDigest *int
	// Preserve all four historical choices for peers that read this setting.
	// The rendered section has an independent hard cap of 4096 bytes.
	MemoryExtensionStandingBytes *int `json:"memory_extension_standing_bytes,omitempty"`
	// MemoryEntityNonMain enables recall for ordinary side chats and direction leaders.
	// Named spaces already recall relevant entries within their own boundaries.
	MemoryEntityNonMain   *bool `json:"memory_entity_non_main,omitempty"`
	MemoryApplicability   *bool `json:"memory_applicability,omitempty"`
	MemoryHandoffStanding *bool `json:"memory_handoff_standing,omitempty"`
	// MeetingAttendanceDefault: the role a meeting recording pre-selects on the phone (off, listener, participant;
	// docs/assistant/meeting-minutes.md "Attending a meeting"); nil is off.
	MeetingAttendanceDefault *string `json:"meeting_attendance_default,omitempty"`
	// Meeting transcription stays on the device until the user chooses the hub. A nil glossary is empty;
	// a nil or empty extension reference selects the built-in transcription contribution.
	MeetingTranscriptionDefault *string   `json:"meeting_transcription_default,omitempty"`
	MeetingGlossary             *[]string `json:"meeting_glossary,omitempty"`
	// The reminders while a meeting records (#22603, meeting_guard_settings.go): after MeetingQuietMinutes with no speech
	// (nil: 20, 0: never), at MeetingLimitMinutes of recording (nil: 180, 0: never); MeetingQuietAutoEnd ends a quiet
	// meeting whose reminder nobody answered (nil: off, the owner's default).
	MeetingQuietMinutes *int  `json:"meeting_quiet_minutes,omitempty"`
	MeetingLimitMinutes *int  `json:"meeting_limit_minutes,omitempty"`
	MeetingQuietAutoEnd *bool `json:"meeting_quiet_auto_end,omitempty"`
	MeetingRoomWebRead  *bool `json:"meeting_room_web_read,omitempty"`
	assistantwire.MeetingCompanionSettings
	MeetingTranscriptionExtension *string `json:"meeting_transcription_extension,omitempty"`
	// MeetingTranscriptionInstall pins MeetingTranscriptionExtension to the installation the owner named
	// (transcribers.TranscriptionInstall): set with it on every PUT, never by the apps, never shown. Nil for the
	// built-in contribution (or a choice stored before pins were kept).
	MeetingTranscriptionInstall     *string `json:"meeting_transcription_install,omitempty"`
	DictationTranscriptionMode      *string `json:"dictation_transcription_mode,omitempty"`
	DictationTranscriptionExtension *string `json:"dictation_transcription_extension,omitempty"`
	DictationTranscriptionInstall   *string `json:"dictation_transcription_install,omitempty"`
	// AgentTasks: every agent Persona starts is on a quiet, supervised todo (#3617, agent_tasks.go). nil is off (the
	// default).
	AgentTasks *bool `json:"agent_tasks,omitempty"`
	// TaskLessons: a supervised task accepted after friction teaches its project's next Agents what it learned
	// (#12295, task_lessons.go). nil is on (the default); set false to disable.
	TaskLessons *bool `json:"task_lessons,omitempty"`
	// WaitUntil lets an execution Agent yield on a durable external condition instead of polling. nil is off.
	WaitUntil                         *bool `json:"wait_until,omitempty"`
	AcceptGoalLandingCheck            *bool `json:"accept_goal_landing_check,omitempty"`
	AcceptUnlandedFollowupRequired    *bool `json:"accept_unlanded_followup_required,omitempty"`
	HandoffRequiresStructure          *bool `json:"handoff_requires_structure,omitempty"`
	LarkxGuestFullSessionUnrestricted *bool `json:"larkx_guest_full_session_unrestricted,omitempty"`
	// SpaceLocalReview is spacereview.SettingKey: an isolated space's tool-free draft review. nil is off.
	SpaceLocalReview *bool `json:"space_local_review_enabled,omitempty"`
	// MemoryDreaming consolidates durable preferences and explicit corrections from the idle main chat into
	// dreaming.md (memory_dream.go). nil falls back to manager.json's assistant.memory_dreaming (default on).
	MemoryDreaming *bool `json:"memory_dreaming,omitempty"`
	// MemoryTurnDisplay shows per-turn automatically injected reference memories above assistant replies (default false).
	MemoryTurnDisplay *bool `json:"memory_turn_display,omitempty"`
	// AgentCardsToOwner is the older on/off form of AgentCardSupervision (#20354), read only while
	// AgentCardSupervision is unset: true resolves to "off", nil or false resolves to "main_only" (the default).
	AgentCardsToOwner *bool `json:"agent_cards_to_owner,omitempty"`
	// AgentCardSupervision controls which ordinary Agents' questions, permissions, plans and terminal dialogs go to a
	// supervising conversation first (ask_owner.go, #22285): "main_only" (default — only Agents on an open supervised
	// to-do originated by Persona's main conversation), "supervised" (any open supervised to-do), "all" (every ordinary
	// Agent, including standalone Agents' ordinary permissions), or "off" (all straight to the owner).
	AgentCardSupervision string `json:"agent_card_supervision,omitempty"`

	// InboxTriageEnabled is the Inbox AI sorting, judging and recheck switch. nil is on.
	InboxTriageEnabled *bool `json:"inbox_triage_enabled,omitempty"`
	// InboxTranslateEnabled is the automatic Inbox translation pass. nil is on; manual translation is unaffected.
	InboxTranslateEnabled *bool `json:"inbox_translate_enabled,omitempty"`
	// RuleSuggestionsEnabled: cards may suggest a standing rule (rule_suggest.go). nil is on; rules already made hold either way.
	RuleSuggestionsEnabled *bool `json:"rule_suggestions_enabled,omitempty"`

	// InboxSignals: new Inbox messages the judge links to a supervised task reach its supervisor as the signal inbox
	// (#4293, supervise_inbox.go). nil is off (the default): each one is a supervisor turn.
	InboxSignals *bool `json:"inbox_signals,omitempty"`
	// InboxTodoForward: deterministically forward PR/Issue Inbox items to the bound open to-do's Agent without LLM
	// calls (#12492, inbox_forward.go). nil is off (the default): zero automatic forwards until opted in.
	InboxTodoForward *bool `json:"inbox_todo_forward,omitempty"`
	// PREventsRouteToAgent: when true, new actionable PR events observed by pr_status on an open to-do (merge conflict,
	// current-head CI failure, or current-head changes_requested / actionable review) route directly to the bound Agent
	// (send, queue, or non-user resume), falling back to supervisor wakes when unavailable (#12607, pr_status_route.go).
	// nil is off (the default), preserving existing pr_status supervision behavior.
	PREventsRouteToAgent *bool `json:"pr_events_route_to_agent,omitempty"`
	// InboxPost: the assistant may put a conversation into the Inbox (inbox_post, a task's "put it in the Inbox when
	// done", inbox_post.go). nil is on: a row only comes from the user's own request or a task they set. The Inbox
	// Sources page's switch for it.
	InboxPost *bool `json:"inbox_post,omitempty"`
	// ReviewSamplePercent: the share (0–100) of the finished supervised tasks that passed the judge's own check whose
	// review still goes to the main conversation (#3128, supervise_sample.go); the rest the judge closes. nil is 100:
	// every finished task waits for task_review, as before.
	ReviewSamplePercent *int `json:"review_sample_percent,omitempty"`
	// DispatchPolicy is the optional organization policy restricting which conversation classes may hand out work
	// (dispatch_policy.go), and StartDefaults the one of what task Agents start with (start_defaults.go).
	DispatchPolicy dc.PolicySettings      `json:"-"`
	StartDefaults  startdefaults.Settings `json:"-"`
	// Leaders are the side conversations the user made leaders (#3133, supervise_leader.go): a task one hands out with
	// task_plan is supervised by it instead of the main conversation. Empty (the default): only the main one supervises.
	Leaders []string `json:"leaders,omitempty"`
	// OwnerReplyApproval enables exact, one-shot approval of server-prepared connector batches. It never creates an
	// Always rule. PersistentOwnerActionCards independently keeps only reconstructable proposals pending indefinitely.
	OwnerReplyApproval         *bool `json:"owner_reply_approval,omitempty"`
	PersistentOwnerActionCards *bool `json:"persistent_owner_action_cards,omitempty"`
	// An explicitly empty phrase list disables reply approval. Do not omit it when encoding Settings: an omitted field
	// decodes as nil and would silently restore the default phrases after a write or restart.
	OwnerApprovalPhrases []string           `json:"owner_reply_approval_phrases"`
	Tools                toolscope.Settings `json:"-"` // a segment: its members stay flat in the profile JSON
	// IndependentSupervisionSince is set only by an explicit choice on a manager that can route new work.
	// Older profiles also stored false while Main handled every new task. Preserve that behavior on upgrade.
	MainSupervisesOwnTasks      *bool      `json:"main_supervises_own_tasks,omitempty"`
	IndependentSupervisionSince *time.Time `json:"independent_supervision_since,omitempty"`
	// AutoSupervisionMessages is the older on/off form of AutoSupervisionMode, read only while the mode is unset: nil
	// or true is all, false is off. A write of the mode keeps it in step (mode != off) for older readers and downgrades.
	AutoSupervisionMessages *bool `json:"auto_supervision_messages,omitempty"`
	// AutoSupervisionMode: which automatic supervision messages (the follow-up messages that wake the main, leader or
	// background supervisor conversation) the assistant sends (supervise_switch.go). all (the default) sends every one;
	// outcomes only a task's terminal handoff, stop, failure, explicit done/blocked/question report and decisions, not
	// the routine checks made while it runs; off none, and what still waits is withdrawn. "" falls back to
	// AutoSupervisionMessages. The task ledger, the owner's own questions and acceptance, permission cards and approval
	// answers do not depend on it.
	AutoSupervisionMode string `json:"auto_supervision_mode,omitempty"`
	// SupervisionTriage is opt-in: eligible routine signals use the Sorting model before waking a supervisor.
	SupervisionTriage *bool `json:"supervision_triage,omitempty"`
	// SupervisionBatchMinutes independently batches routine supervision per final recipient, anchored at its first
	// routine signal. Nil or 0 preserves the legacy shared gather and spacing. Immediate signals bypass the batch.
	SupervisionBatchMinutes *int `json:"supervision_batch_minutes,omitempty"`
	// SupervisionDigestEnabled opts into the unified routine digest: configurable per-to-do spacing and semantic
	// dedup, with fail-open model urgency screening. Nil preserves the older manager-configured batch behavior.
	SupervisionDigestEnabled *bool `json:"supervision_digest_enabled,omitempty"`
	// SupervisionTodoIntervalMinutes is the least time between routine wakes for one to-do while the digest is on.
	SupervisionTodoIntervalMinutes *int `json:"supervision_todo_interval_minutes,omitempty"`
	// SupervisionDedupWindowMinutes bounds elapsed-time semantic fingerprint suppression while the digest is on.
	SupervisionDedupWindowMinutes *int `json:"supervision_dedup_window_minutes,omitempty"`
	// SupervisionDirectionDenoise opts into folding identical routine notices across parallel tasks in one direction.
	SupervisionDirectionDenoise *bool `json:"supervision_direction_denoise,omitempty"`
	// StaleTodoEnabled defaults on. False suppresses supervisor, briefing and owner-escalation stale paths.
	StaleTodoEnabled *bool `json:"stale_todo_enabled,omitempty"`
	// StaleTodoAfterMinutes is the first no-next-step supervisor threshold (#25853). Nil uses 1440 minutes.
	StaleTodoAfterMinutes *int `json:"stale_todo_after_minutes,omitempty"`
	// StaleTodoUnstartedAfterMinutes is the earlier no-due-date threshold; nil uses 360 minutes.
	StaleTodoUnstartedAfterMinutes *int `json:"stale_todo_unstarted_after_minutes,omitempty"`
	// StaleTodoBriefAfterMinutes and StaleTodoOwnerAfterMinutes are the briefing and owner-escalation levels.
	// Defaults are 4320 (72h) and 10080 (7d); the complete ladder must be ordered and within 1–10080.
	StaleTodoBriefAfterMinutes *int `json:"stale_todo_brief_after_minutes,omitempty"`
	StaleTodoOwnerAfterMinutes *int `json:"stale_todo_owner_after_minutes,omitempty"`
	// QuestionTimeoutMinutes: an Agent's question that is none of the owner's six decisions and stays unanswered this
	// long is answered with "go on with your best judgment and state your assumption" (ask_timeout.go). Nil or 0 is
	// off (the default): such a question waits as before.
	QuestionTimeoutMinutes *int  `json:"question_timeout_minutes,omitempty"`
	DirectionDecisionsWait *bool `json:"direction_decisions_wait,omitempty"` // directionDecisionWaits; nil is off
	// ParkWatchAutoApprove admits every non-forbidden command watch without an approval card while true. Nil is off.
	// It never changes forbidden-command refusal and never writes the exact-command approval ledger.
	ParkWatchAutoApprove *bool               `json:"park_watch_auto_approve,omitempty"`
	WatchStall           watchstall.Settings `json:"-"` // a segment, like Tools
	// BackgroundSupervisorKeepsContext: the background supervisor is one long conversation again from its next round,
	// keeping each later round in context, as before #7315 (rounds already run from the first turn stay on their own
	// branches). nil is off (the default): each round starts from its first turn with only that round's facts and tools
	// (supervise_round.go).
	BackgroundSupervisorKeepsContext *bool `json:"background_supervisor_keeps_context,omitempty"`
	// MainHandoffSkipsBackground: a new main conversation (New main chat, the idle rotation) carries over only the
	// owner's own recent exchanges, not the background rounds (supervision, other conversations' messages, patrols,
	// follow-ups, task notices; prompts.BackgroundRounds). false is off (the default): the recent messages are every
	// round's, as before. The summary is carried over either way.
	MainHandoffSkipsBackground bool `json:"main_handoff_skips_background,omitempty"`
	// UrgentRelay enables opt-in queue and mid-turn priority for authorized conversation_send requests.
	// false keeps normal FIFO (the default). true lets main/owner urgent and p0 messages preempt routine work,
	// with aging to prevent starvation, and lets authorized interrupt: true sends use native mid-turn preemption.
	UrgentRelay               bool  `json:"urgent_relay,omitempty"`
	RelayNoInterruptOwnerTurn *bool `json:"relay_no_interrupt_owner_turn,omitempty"` // queue machine relays behind an active owner turn (#33479); nil/false off
	// RelayQueueAlertMinutes reminds a wake-intended conversation_send sender once after its queued message waits at
	// least this many minutes without delivery. nil or 0 is off (the default).
	RelayQueueAlertMinutes *int `json:"relay_queue_alert_minutes,omitempty"`
	RelayMaxHops           int  `json:"relay_max_hops,omitempty"`
	// ChatReplyRelay: after a conversation wrote into a Lark chat as the user, other people's new messages there are
	// told to it (chat_reply.go). nil is off (the default); on while true, and turning it off drops those still queued.
	ChatReplyRelay *bool `json:"chat_reply_relay,omitempty"`
	// ChatReplyHinted: the one-time hint that the feature exists was given to a conversation (chat_reply.go). The
	// assistant writes it itself; PUT /api/v1/assistant does not.
	ChatReplyHinted bool `json:"chat_reply_hinted,omitempty"`
	// ChatReplyMutedChats are Lark chats (by feed ID) where chat_reply relays are stopped even while
	// assistant.chat_reply_relay is on (chat_reply.go). Written through persona_settings; PUT /api/v1/assistant does not.
	ChatReplyMutedChats []chatReplyMutedChat `json:"chat_reply_muted_chats,omitempty"`
	// BackgroundSupervisor is the background supervisor's conversation, on BackgroundSupervisorMachineID, started at
	// BackgroundSupervisorAt: made on first use, "" until then. BackgroundSupervisorAnnounced: the main conversation
	// was told once that it follows up its tasks. The assistant writes these itself; PUT /api/v1/assistant does not.
	BackgroundSupervisor          string     `json:"background_supervisor,omitempty"`
	BackgroundSupervisorMachineID string     `json:"background_supervisor_machine_id,omitempty"`
	BackgroundSupervisorAt        *time.Time `json:"background_supervisor_at,omitempty"`
	BackgroundSupervisorAnnounced bool       `json:"background_supervisor_announced,omitempty"`
}

// chatReplyMutedChat is one Lark chat excluded from chat_reply relays (chat_reply.go,
// persona_settings assistant.chat_reply_relay_muted_chats).
type chatReplyMutedChat struct {
	Chat  string `json:"chat"`
	Title string `json:"title,omitempty"`
}

// FormerMain is a main conversation that was replaced, and until when it was the main one.
type FormerMain struct {
	MachineID string    `json:"machine_id"`
	SessionID string    `json:"session_id"`
	Until     time.Time `json:"until"`
}

// settingsFields is Settings without its codec, for that codec and for a type that embeds the profile.
type settingsFields Settings

// SettingSegments lists the parts of the profile their own packages keep (settingshape.Segment).
func (v *Settings) SettingSegments() []settingshape.Segment {
	return []settingshape.Segment{&v.Tools, &v.WatchStall, &v.IdleCompact, &v.MainCompact, &v.Rotation, &v.Keepalive, &v.Closing, &v.Archiving, &v.DirectionIdle, &v.FreshSegment, &v.Process, &v.PRValidation, &v.Following, &v.Carry, &v.Prompt, &v.ToolBudgets, &v.Instructions, &v.SupervisionPrompts, &v.UsageOutcomes, &v.Knowledge, &v.Topics, &v.Visual, &v.Evidence, &v.NextStep, &v.Promises, &v.Rulebooks, &v.Factbooks, &v.Naming, &v.Schedules, &v.Fallbacks, &v.Delivery, &v.DeployVerify, &v.OutboundVoice, &v.OutboundCompose, &v.MainBackground, &v.Zone, &v.ReplyWake, &v.DaemonAlert, &v.Workspaces, &v.Pages, &v.TaskQuiet, &v.Lists, &v.Groups, &v.DispatchPolicy, &v.StartDefaults, &v.Features, &v.Modules, &v.Retired}
}

func (v Settings) MarshalJSON() ([]byte, error) {
	return settingshape.MarshalFlat(settingsFields(v), v.SettingSegments())
}
func (v *Settings) UnmarshalJSON(data []byte) error {
	return settingshape.UnmarshalFlat(data, (*settingsFields)(v), v.SettingSegments())
}

type storedSettings = settingshape.Preserving[Settings]

func withProfileDigest(record storedSettings, digest *int) storedSettings {
	v := record.Value()
	v.attentionDigest = digest
	return record.With(v)
}

// settingsBook keeps the settings read last (with no database: the only copy).
type settingsBook struct {
	change        sync.Mutex // one change at a time
	mu            sync.Mutex
	profile       settings.ProfileCache[storedSettings]
	profileFlight settings.ProfileFlight
	mcpLanguage   string
	autonomy      *autonomy.Engine
	// modelLedRetired: this manager moved a stored model_led to guided (retireModelLedPolicy), so the settings view
	// carries orchestration_policy_notice for the clients to tell the owner once.
	modelLedRetired atomic.Bool
}

// savedSettings returns the last persisted profile and distinguishes an outage from an empty row.
func (s *Service) savedSettings(ctx context.Context) (Settings, bool) {
	p, _ := s.prefs.profile.Load(ctx, s.store, withProfileDigest, s.logf)
	return settings.ProfileValue(p)
}

// cachedSettingsRead returns the last in-memory Settings snapshot without DB or hub RPC.
func (s *Service) cachedSettingsRead() (Settings, bool) {
	p, _, _ := s.prefs.profile.Snapshot()
	return settings.ProfileValue(p)
}

func (s *Service) updateSettings(ctx context.Context, fn func(*Settings) error) (Settings, error) {
	return s.updateSettingsSaveChecked(ctx, fn, profileEditOptions{})
}

// Check the automatic edit's recorded before-image under the write lock.
func (s *Service) updateSettingsChecked(ctx context.Context, fn func(*Settings) error, check func(Settings) error) (Settings, error) {
	return s.updateSettingsSaveChecked(ctx, fn, profileEditOptions{check: check})
}

// A custom writer saves side rows atomically with the complete profile.
func (s *Service) updateSettingsSave(ctx context.Context, fn func(*Settings) error, save profileSave) (Settings, error) {
	return s.updateSettingsSaveChecked(ctx, fn, profileEditOptions{save: save})
}

func (s *Service) updateSettingsSaveChecked(ctx context.Context, fn func(*Settings) error, edit profileEditOptions) (Settings, error) {
	return s.updateProfile(ctx, func(value *Settings, _ settings.ProfileEdit) error { return fn(value) }, edit)
}

func (v Settings) normalizedPins() []assistantwire.ConversationPin {
	return v.Lists.ValidPins(v.Main, v.BackgroundSupervisor, validSessionID)
}

func (s *Service) updateProfile(ctx context.Context, fn func(*Settings, settings.ProfileEdit) error, edit profileEditOptions) (Settings, error) {
	b := &s.prefs
	var gateChanged, notify, migrated bool
	if edit.inMemory == nil {
		b.profileFlight.Invalidate()
		b.change.Lock()
		defer func() {
			b.profileFlight.Invalidate()
			b.change.Unlock()
			if edit.notify != nil {
				*edit.notify = notify
			} else if notify {
				broadcastSettingsChanged(ctx, s)
			}
			if gateChanged {
				s.reconcileDeploymentPolicy(ctx)
			}
		}()
	}
	mcpSettings := func(v Settings) settings.MCPToolSettings {
		v = s.effective(ctx, v)
		return settings.NewMCPToolSettings(v.Tools.Folds(), v.Tools.LoadsAll(), v.Prompt.WorkGuide(), v.Pages.Dashboards(), v.OwnerReplyApproval,
			v.WaitUntil != nil && *v.WaitUntil, v.DeployVerify.On(), v.MachineID, v.Main, v.mainRouteMachine(),
			v.BackgroundSupervisor, cmp.Or(v.BackgroundSupervisorMachineID, v.MachineID), v.Leaders).WithBudgets(v.ToolBudgets.View()).WithCodeModeLevel(v.Tools.CodeMode())
	}
	before, floor := settings.MCPToolSettings{}, ""
	var previous Settings
	if edit.changed != nil {
		edit.save = convpins.Save[storedSettings](edit.changed, &migrated)
	}
	change := func(v *Settings, write settings.ProfileEdit, changes *settings.ChangeSet) error {
		previous = *v
		if edit.inMemory == nil {
			// Seed leaders before the first unpin. Side-row writers defer migration.
			if !v.Lists.Migrated() && settings.Conditional(write.Store()) && edit.sideRowOnly == nil {
				if err := v.Lists.Migrate(ctx, write, v.Leaders, s.sameMachine, func(id string) string {
					return s.directionMachine(ctx, s.effective(ctx, *v), id)
				}, func() (func(string) bool, error) {
					return v.Groups.GroupedChecker(ctx, write)
				}); err != nil {
					return err
				}
				migrated = true
				changes.RequireMigration()
			}
			if edit.menu != nil {
				if migrated {
					v.Lists.SetPins(v.normalizedPins())
				}
				return v.Features.EditLabs(func(labs *assistantwire.UILabs) error { return changes.ApplyMenu(labs, *edit.menu) })
			}
			before, floor = mcpSettings(previous), previous.Delivery.Gate()
			if err := fn(v, write); err != nil {
				return err
			}
			v.setMain(v.mainSelection().Renewed(previous.mainSelection(), edit.selectMain, rand.Text()))
		}
		if edit.leaders != nil {
			if err := edit.leaders(&v.Leaders, write); err != nil {
				return err
			}
		}
		if edit.inMemory != nil {
			return nil
		}
		v.Lists.SetPins(v.normalizedPins())
		if proto.IsExternalLauncher(v.Launcher) {
			return i18n.Err("external-adapter.purpose_unsupported")
		}
		return nil
	}
	if edit.inMemory != nil {
		err := change(edit.inMemory, settings.ProfileEdit{}, nil)
		return *edit.inMemory, err
	}
	v, result, err := settings.Update(ctx, &b.profile, s.store(), withProfileDigest, change, edit.check, edit.sideRowOnly, edit.save, errAssistantSettingsUnread, s.logf)
	if err != nil || result.NoOp() {
		return v, err
	}
	if edit.menu != nil {
		notify = result.Menu().SavedChanged() || migrated && !slices.Equal(previous.normalizedPins(), v.Lists.Pins())
		return v, nil
	}
	if edit.onCommitBook != nil {
		edit.onCommitBook()
	} else if result.Unpair() {
		s.tags.Unpair() // still under change, never take the book lock while holding prefs.mu
	}
	priorLeads, currentLeads := previous.Leaders, v.Leaders
	if !slices.Equal(priorLeads, currentLeads) || previous.Main != v.Main || previous.BackgroundSupervisor != v.BackgroundSupervisor {
		s.directions().ProfileChanged(v.Main, v.BackgroundSupervisor, currentLeads)
	}
	gateChanged = floor != v.Delivery.Gate()
	notify = !slices.Equal(previous.normalizedPins(), v.Lists.Pins())
	if len(priorLeads) != len(currentLeads) || slices.ContainsFunc(priorLeads, func(id string) bool { return !slices.Contains(currentLeads, id) }) {
		s.directionRolesChanged(context.WithoutCancel(ctx), priorLeads, currentLeads)
		notify = true
	}
	if before.Changed(mcpSettings(v)) {
		s.mcpChanges.Notify()
	}
	return v, nil
}

const (
	todosV2AutoSeenOff           = "off"
	todosV2AutoSeenSubtasks      = "subtasks"
	todosV2AutoSeenAllAutonomous = "all_autonomous"

	todosV2DefaultPendingReviewSLAHours = 24
	todosV2DefaultCanWaitSLAHours       = 48
	todosV2DefaultDigestWindowMinutes   = 0
)

var (
	todosV2AutoSeenModes           = []string{todosV2AutoSeenOff, todosV2AutoSeenSubtasks, todosV2AutoSeenAllAutonomous}
	todosV2PendingReviewSLAOptions = []int{0, 12, 24, 48}
	todosV2CanWaitSLAOptions       = []int{0, 24, 48, 72}
	todosV2DigestWindowOptions     = []int{0, 30, 60, 120}
	// memoryExtensionStandingOptions are the standing budgets the owner may choose, in bytes: 4 KB (the default),
	// 8 KB, 16 KB and 32 KB remain valid settings for older hubs.
	memoryExtensionStandingOptions = []int{memoryapp.StandingDefault, 8192, 16384, 32768}
)

// memoryExtensionStandingBytes is the owner's choice of the memory extension's standing budget (Settings.
// MemoryExtensionStandingBytes); an unset or unknown value is memoryapp.StandingDefault.
func (v Settings) memoryExtensionStandingBytes() int {
	if v.MemoryExtensionStandingBytes != nil && slices.Contains(memoryExtensionStandingOptions, *v.MemoryExtensionStandingBytes) {
		return *v.MemoryExtensionStandingBytes
	}
	return memoryapp.StandingDefault
}

// memoryExtensionStandingBytes is the owner's choice as saved now (settingsLastGood: a failed read keeps the last one
// read), for each assembly of a standing channel.
func (s *Service) memoryExtensionStandingBytes(ctx context.Context) int {
	v, _ := s.settingsLastGood(ctx)
	return v.memoryExtensionStandingBytes()
}

// hasTaskWorkspaceSettings reports whether any task-workspace setting is on, and returns the saved leader ids that
// count. The external-source direction check reuses that same raw saved projection before the direction book has it.
func (v Settings) hasTaskWorkspaceSettings() (bool, []string) {
	leaders := v.Leaders
	on := len(leaders) > 0 || string(v.Modules.Of(modapi.OwnerWordsTriageEnabledKey)) == "true" ||
		v.todosV2PendingReviewSLAHours() != todosV2DefaultPendingReviewSLAHours ||
		v.todosV2CanWaitSLAHours() != todosV2DefaultCanWaitSLAHours ||
		v.todosV2DigestWindowMinutes() != todosV2DefaultDigestWindowMinutes || v.todosV2QuietHours() != ""
	return on, leaders
}

// directPromptOn is whether the main conversation has the direct prompt profile. It joins the tier, which the profile
// holds, and the switch, which promptprofile does.
func (v Settings) directPromptOn() bool { return v.Prompt.Direct(v.promptAutonomous()) }

func (v Settings) restartAutoResumeOn() bool { return settings.BoolOn(v.RestartAutoResume) }
func (s *Service) collaborationRolesEnabled(ctx context.Context) bool {
	v, _ := s.settingsLastGood(ctx)
	return v.Features.On(featurechannel.FeatureCollaborationRoles())
}

func (s *Service) reversibleSettingsEnabled(ctx context.Context) bool {
	v, ok := s.settingsLastGood(ctx)
	return ok && s.autoApproveReversibleSettings(ctx, v)
}

func (s *Service) autoApproveReversibleSettings(ctx context.Context, v Settings) bool {
	return dispatchcap.EffectiveReversibleSettings(v.PermissionTier, v.AutoApproveReversibleSettings, s.hello(ctx).Assistant.AutoApproveReversibleSettings)
}

func (v Settings) todosV2AutoSeenMode() string {
	if slices.Contains(todosV2AutoSeenModes, v.TodosV2AutoSeen) {
		return v.TodosV2AutoSeen
	}
	return todosV2AutoSeenAllAutonomous
}

func (v Settings) todosV2PendingReviewSLAHours() int {
	if v.TodosV2PendingReviewSLAHours != nil && slices.Contains(todosV2PendingReviewSLAOptions, *v.TodosV2PendingReviewSLAHours) {
		return *v.TodosV2PendingReviewSLAHours
	}
	return todosV2DefaultPendingReviewSLAHours
}

func (v Settings) todosV2CanWaitSLAHours() int {
	if v.TodosV2CanWaitSLAHours != nil && slices.Contains(todosV2CanWaitSLAOptions, *v.TodosV2CanWaitSLAHours) {
		return *v.TodosV2CanWaitSLAHours
	}
	return todosV2DefaultCanWaitSLAHours
}

func (v Settings) todosV2FoldChildrenOn() bool {
	return v.TodosV2FoldChildren == nil || *v.TodosV2FoldChildren
}

func (v Settings) todosV2QuietHours() string {
	raw := strings.TrimSpace(v.TodosV2QuietHours)
	if raw == "" {
		return ""
	}
	if _, ok := settings.ParseQuietHours(raw); !ok {
		return ""
	}
	return raw
}

func (v Settings) todosV2DigestWindowMinutes() int {
	if v.attentionDigest != nil {
		return *v.attentionDigest
	}
	if v.TodosV2DigestWindowMinutes != nil && slices.Contains(todosV2DigestWindowOptions, *v.TodosV2DigestWindowMinutes) {
		return *v.TodosV2DigestWindowMinutes
	}
	return todosV2DefaultDigestWindowMinutes
}

// prEventsRouteToAgentOn reports whether assistant.pr_events_route_to_agent is enabled (off by default; on under autonomous).
func (s *Service) prEventsRouteToAgentOn(ctx context.Context) bool {
	v := s.settings(ctx)
	return autonomy.BoolSetting(v.OrchestrationPolicy, "assistant.pr_events_route_to_agent", v.PREventsRouteToAgent)
}

// A snapshot pins one effective profile for this manager, including nested readers.
// Outside a build, keep Main on a transient read failure so it cannot be archived.
func (s *Service) settings(ctx context.Context) Settings {
	if cfg, ok := ctx.Value(&s.prefs.profile).(*Settings); ok {
		return *cfg
	}
	v, _ := s.settingsLastGood(ctx)
	return s.effective(ctx, v)
}

func (s *Service) effective(ctx context.Context, v Settings) Settings {
	v.Groups.ShowGroups()
	if v.PermissionTier != "" {
		v.DefaultPermissionMode = dispatchcap.EffectiveDefaultPermissionMode(v.PermissionTier, v.DefaultPermissionMode)
		v.OrchestrationPolicy = dispatchcap.EffectiveOrchestrationPolicy(v.PermissionTier, v.OrchestrationPolicy)
	}
	return s.profileDefaults(ctx, v)
}

// Profile writers apply manager defaults, not read projections. Saving groups derived from filters would freeze
// that list on an unrelated edit (including starting or rotating the main conversation).
func (s *Service) profileDefaults(ctx context.Context, v Settings) Settings {
	def := s.hello(ctx).Assistant
	v.MachineID, v.Launcher = settings.Placement(v.MachineID, v.Launcher, def)
	if def.SupervisionBatchMinutes != nil {
		v.SupervisionBatchMinutes = def.SupervisionBatchMinutes
	}
	return v
}

// notes is what the assistant knows about the user: edited in the app, else manager.json's assistant.notes.
func (s *Service) notes(ctx context.Context) string {
	if n := s.settings(ctx).Notes; n != nil {
		return strings.TrimSpace(*n)
	}
	return strings.TrimSpace(s.hello(ctx).OwnerNotes)
}

func quietOn(v *bool) bool { return v == nil || *v }

func inboxTriageEnabledOf(v Settings) bool    { return quietOn(v.InboxTriageEnabled) }
func inboxTranslateEnabledOf(v Settings) bool { return quietOn(v.InboxTranslateEnabled) }

// mainTasksQuiet: a task opened from the main conversation now is quiet (main_tasks_quiet, on by default).
func (s *Service) mainTasksQuiet(ctx context.Context) bool {
	return s.settings(ctx).TaskQuiet.Main()
}

func (v Settings) supervisedTasksQuietUnreadOn() bool {
	return v.SupervisedTasksQuietUnread != nil && *v.SupervisedTasksQuietUnread
}

func (s *Service) supervisedTasksQuietUnread(ctx context.Context) bool {
	return s.settings(ctx).supervisedTasksQuietUnreadOn()
}

var defaultOwnerApprovalPhrases = []string{"发", "同意"} // i18n-ignore: exact affirmative owner input, not displayed text

func ownerReplyApprovalOn(v Settings) bool {
	return v.OwnerReplyApproval != nil && *v.OwnerReplyApproval
}

func persistentOwnerActionCardsOn(v Settings) bool {
	return v.PersistentOwnerActionCards != nil && *v.PersistentOwnerActionCards
}

func ownerApprovalPhrases(v Settings) ([]string, error) {
	return settings.OwnerApprovalPhrasesWithDefaults(v.OwnerApprovalPhrases, defaultOwnerApprovalPhrases)
}

func ownerApprovalPhrase(v Settings, text string) bool {
	if !ownerReplyApprovalOn(v) {
		return false
	}
	phrases, err := ownerApprovalPhrases(v)
	return err == nil && settings.OwnerApprovalPhrase(phrases, text)
}

// startRequestedTasks: task_plan starts the tasks the user asked for without waiting for "Start" (start_requested_tasks,
// on by default).
func (s *Service) startRequestedTasks(ctx context.Context) bool {
	return quietOn(s.settings(ctx).StartRequestedTasks)
}

// Bounds of recording_audio_days and recording_text_days (0: forever) and of the old recording_days (no forever).
const (
	minRecordingDays = 0
	maxRecordingDays = 3650
)

// recordingDaysValid: d is a saved retention within bounds (the old recording_days had no forever).
func recordingDaysValid(d *int, legacy bool) bool {
	return d != nil && *d >= minRecordingDays && *d <= maxRecordingDays && (!legacy || *d > 0)
}

// recordingAudioDays is how many days a recording's audio is kept (recording_audio_days, else the old
// recording_days, else 14); 0 means forever.
func (s *Service) recordingAudioDays(ctx context.Context) int {
	return recordingAudioDaysOf(s.settings(ctx))
}

func recordingAudioDaysOf(v Settings) int {
	if recordingDaysValid(v.RecordingAudioDays, false) {
		return *v.RecordingAudioDays
	}
	if recordingDaysValid(v.RecordingDays, true) {
		return *v.RecordingDays
	}
	return kb.DefaultRecordingDays
}

// recordingTextDays is how many days a recording's text stays in the knowledge base (recording_text_days); 0, the
// default, means forever.
func (s *Service) recordingTextDays(ctx context.Context) int {
	return recordingTextDaysOf(s.settings(ctx))
}

func recordingTextDaysOf(v Settings) int {
	if recordingDaysValid(v.RecordingTextDays, false) {
		return *v.RecordingTextDays
	}
	return kb.DefaultRecordingTextDays
}

// Bounds of minutes_days.
const (
	minMinutesDays = 0
	maxMinutesDays = 3650
)

// minutesDaysSetting is minutes_days as saved, 0 when unset or out of bounds (kb.MinutesDaysFor: the default).
func minutesDaysSetting(v Settings) int {
	if d := v.MinutesDays; d != nil && *d >= minMinutesDays && *d <= maxMinutesDays {
		return *d
	}
	return 0
}

// minutesDays is the effective minutes_days: 0 means forever (the default, and always while the text is kept
// forever); otherwise never fewer than recording_text_days.
func (s *Service) minutesDays(ctx context.Context) int {
	v := s.settings(ctx)
	return kb.MinutesDaysFor(minutesDaysSetting(v), recordingTextDaysOf(v))
}

// meetingRoles are the values of meeting_attendance_default, off (the default) first.
var meetingRoles = []string{recordingwire.AttendanceOff, recordingwire.AttendanceListener, recordingwire.AttendanceParticipant}

// meetingAttendanceDefault is the role a meeting recording pre-selects (meeting_attendance_default, off by default).
func (s *Service) meetingAttendanceDefault(ctx context.Context) string {
	return meetingAttendanceOf(s.settings(ctx))
}

// meetingAttendanceOf is meetingAttendanceDefault of settings already read (the view reads them once).
func meetingAttendanceOf(v Settings) string {
	if r := v.MeetingAttendanceDefault; r != nil && slices.Contains(meetingRoles, *r) {
		return *r
	}
	return recordingwire.AttendanceOff
}

// settingsLastGood is savedSettings, except that a transient read failure serves the settings read last when there
// are any. A false result means neither a read nor a last good copy is available. Callers whose default would be
// destructive use it: the recording retention falling back to 14 days for one
// locked-database round would make the next KB prune delete recordings the user kept for longer (#4008). Callers for
// which a stale value is risky (kbZone: moving the archive into a possibly old time zone) keep using savedSettings.
func (s *Service) settingsLastGood(ctx context.Context) (Settings, bool) {
	if v, ok := s.savedSettings(ctx); ok {
		return v, true
	}
	rejectTodoListCache(ctx)
	return s.cachedSettingsRead()
}

// ensureSettingsReadable lets channel entry points retry a cold read failure. An empty store is a valid profile.
func (s *Service) ensureSettingsReadable(ctx context.Context) error {
	if _, ok := s.settingsLastGood(ctx); !ok {
		return errAssistantSettingsUnread
	}
	return nil
}

// recordingTextDaysNow is recordingTextDays for the knowledge base's engine, which has no context of its own. A
// transient settings read failure keeps the value read last (settingsLastGood); settings never successfully read keep
// the text forever, so one locked-database round can never shorten the retention and prune recordings early.
func (s *Service) recordingTextDaysNow() int {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	v, ok := s.settingsLastGood(ctx)
	if !ok {
		return 0
	}
	return recordingTextDaysOf(v)
}

// recordingAudioDaysNow is recordingAudioDays for the knowledge base's engine, read like recordingTextDaysNow; only
// settings never successfully read fall back to the default.
func (s *Service) recordingAudioDaysNow() int {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	v, ok := s.settingsLastGood(ctx)
	if !ok {
		return kb.DefaultRecordingDays
	}
	return recordingAudioDaysOf(v)
}

// minutesDaysNow is minutes_days as saved for the knowledge base's engine (0: forever by default), read like
// recordingTextDaysNow: a transient failure keeps the value read last, so it never deletes minutes the user kept for
// longer. The engine raises only positive values to recording_text_days (kb.Engine.MinutesDays).
func (s *Service) minutesDaysNow() int {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	v, ok := s.settingsLastGood(ctx)
	if !ok {
		return 0
	}
	return minutesDaysSetting(v)
}

// kbTopics: the knowledge base always organizes knowledge points by topic.
func (s *Service) kbTopics(context.Context) bool { return true }

func (s *Service) mainBackgroundFolded(ctx context.Context) bool {
	return s.resolvedMainBackgroundFolded(ctx, s.settings(ctx).MainBackground.Folded())
}
func (v Settings) foldRoutineRelayReplies() bool { return settings.BoolOn(v.FoldRoutineRelayReplies) }
func (s *Service) recentTaskChats(ctx context.Context) bool {
	return s.settings(ctx).Lists.RecentTasks()
}

// MigrateRoutineRelayPushQuiet snapshots legacy routine relay push eligibility once on startup (#37328).
func (s *Service) MigrateRoutineRelayPushQuiet(ctx context.Context) {
	s.prefs.profileFlight.Invalidate()
	s.prefs.change.Lock()
	defer func() { s.prefs.profileFlight.Invalidate(); s.prefs.change.Unlock() }()
	settings.MigrateRoutineRelayPushQuiet(ctx, &s.prefs.profile, s.store(), withProfileDigest,
		func(v Settings) (*bool, *bool, *bool) {
			return v.RoutineRelayPushQuiet, v.FoldRoutineRelayReplies, v.MainBackground.SavedFold()
		},
		func(v *Settings, quiet bool) { v.RoutineRelayPushQuiet = new(quiet) }, errAssistantSettingsUnread, s.logf)
}

// kbTopicsNow is kbTopics for the knowledge base loop: topic curation is always on.
func (s *Service) kbTopicsNow() bool { return true }

// launcherNow is the launcher new conversations start with: Model configuration › Main chat's, else the assistant's own.
func (s *Service) launcherNow(ctx context.Context) string {
	if rec, err := s.models().ModelRecord(ctx, "assistant"); err == nil && rec.Binding.Provider != "" {
		return strings.TrimPrefix(rec.Binding.Provider, "launcher.")
	}
	return s.settings(ctx).Launcher
}

// mainLauncherNow resolves the main-only binding without changing new-chat defaults.
// An unreadable main override must not become permission to probe another launcher.
func (s *Service) mainLauncherNow(ctx context.Context) string {
	binding, err := s.models().ResolveModel(ctx, models.PurposeMain)
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(binding.Provider, "launcher.")
}

func (s *Service) profile(ctx context.Context, tasks []TaskView, todos *TodoReport) *Profile {
	saved, ok := s.savedSettings(ctx)
	return s.profileWith(ctx, s.effective(ctx, saved), ok, tasks, todos)
}

// Omit an unreadable profile. Omit Keep when its inputs are missing so nodes retain their lists.
func (s *Service) profileWith(ctx context.Context, v Settings, ok bool, tasks []TaskView, todos *TodoReport) *Profile {
	if !ok {
		return nil
	}
	p := &Profile{MachineID: v.MachineID, Main: v.Main, MainMachineID: v.MainMachineID, Launcher: v.Launcher, Timezone: v.Zone.Name(),
		ExtensionOwners: s.infoAccess().ExtensionOwners(ctx), Attention: s.attentionProfile(ctx),
		SupervisedTasksQuietUnread: v.supervisedTasksQuietUnreadOn(), BackgroundSupervisor: &v.BackgroundSupervisor, PinnedConversations: assistantwire.ConversationPinIDs(v.Lists.Pins())}
	if tasks != nil && todos != nil {
		if placed, err := s.directionKeep(ctx, v); err != nil {
			s.logf("assistant: keep: %v", err)
		} else if convs, ok := s.spaceKeep(ctx, v); ok {
			rows, _, err := s.logicalHistory().LogicalIndex()
			if err != nil {
				return p
			}
			pins, err := convpins.Project(ctx, s.store(), v.normalizedPins(), s.sameMachine)
			if err != nil {
				return p
			}
			v.Lists.SetPins(pins)
			var canon func(string) string
			if d := s.logicalHistory().PhysicalDevices(); d != nil {
				canon = d.Canonical
			}
			p.Keep = logicalrow.ResolveKeep(keptSessions(v, tasks, todos.Links, s.leadSessions(ctx, v), convs, placed), rows, s.archive().Has, canon)
		}
	}
	return p
}

// keptSessions are the conversations their machines list however long they have been quiet: main, former mains,
// scheduled tasks, open todo agents, background supervisor, current leaders, spaceKeep, and directionKeep (#4510,
// #10941, #11392, #11515). logicalrow.ResolveKeep resolves logical entries to active physical segments.
func keptSessions(v Settings, tasks []TaskView, links []TodoLink, leads, convs, placed []SessionRef) []SessionRef {
	main := []SessionRef{{MachineID: v.mainRouteMachine(), SessionID: v.Main}}
	for _, f := range v.Former {
		main = append(main, SessionRef{MachineID: f.MachineID, SessionID: f.SessionID})
	}
	background := SessionRef{MachineID: v.BackgroundSupervisorMachineID, SessionID: v.BackgroundSupervisor}
	return logicalrow.ExplicitKeep(main, tasks, links, background, v.Lists.Pins(), leads, convs, placed)
}

// leadSessions are the sessions of the current leaders and the spaces' supervisors.
func (s *Service) leadSessions(ctx context.Context, v Settings) []SessionRef {
	spaces, _ := s.supervisors(ctx).Spaces(ctx)
	if len(v.Leaders)+len(spaces) == 0 {
		return nil
	}
	records, _ := s.directions().All(ctx) // unread: every leader is still kept, wherever it runs
	out := make([]SessionRef, 0, len(v.Leaders)+len(spaces))
	for _, id := range v.Leaders {
		if id == "" || id == v.Main {
			continue
		}
		d := records[id]
		if d.Outside != nil {
			if d.Outside.MachineID != "" && d.Outside.SessionID != "" {
				out = append(out, SessionRef{MachineID: d.Outside.MachineID, SessionID: d.Outside.SessionID})
			}
			continue // never keep a synthetic direction id as though it were a conversation
		}
		out = append(out, SessionRef{MachineID: d.MachineID, SessionID: id})
	}
	for _, seat := range spaces {
		out = append(out, SessionRef{SessionID: seat.ID})
	}
	for i, ref := range out {
		if ref.MachineID == "" {
			out[i].MachineID = cmp.Or(s.conversationMachineWithSettings(ctx, v, ref.SessionID), v.MachineID)
		}
	}
	return out
}

// settingsChanged: the hub learns them (the snapshot's profile) and the next message reads the time in the new zone.
func (s *Service) settingsChanged(ctx context.Context) {
	s.syncAutoSupervision(ctx)          // the automatic-supervision switch takes effect now (supervise_switch.go)
	s.releaseOwnerAgentCards(ctx)       // Agents' cards a supervisor holds go to the owner once that switch is on (ask_owner.go)
	s.transcriptionSettingsChanged(ctx) // only another contribution chosen drops the readiness answer
	s.memoryDreams().Background().Wake()
	s.ProfileChanged(ctx)
	s.syncAgyIdleCompactionToNodes(ctx)
	s.revalidateFailedStartDeferrals(ctx)
	s.todos.workCache.Invalidate() // the Can wait SLA may have changed how long held decisions stay held (#39237)
	s.syncInboxMainHandoff(ctx)
	s.ruleCardsChanged(ctx) // pending cards lose their suggested rule once the owner switches suggestions off
	s.fleetLive().LiveChanged(false)
	s.publish(ctx)
}

// assistantCwd is this manager's assistant directory on d, or "" while d has not reported its home.
func (s *Service) assistantCwd(d Device) string {
	return identity.StateDirOn(d.Home, d.DataDir, identity.AssistantDirName(s.id))
}

type assistantView struct {
	assistantwire.UILabs
	assistantwire.FeatureChannels
	Sidebar *assistantwire.Sidebar `json:"sidebar,omitempty"`
	assistantwire.TodoReadMetadata
	MachineHandoffs            bool                    `json:"machine_handoffs,omitempty"`
	WorkspaceNamingVersion     string                  `json:"workspace_naming_version"`
	EffectiveWorkspaceRules    workspacenaming.Rules   `json:"effective_workspace_rules"`
	WorkspaceCleanupRetention  taskworkspace.Retention `json:"workspace_cleanup_retention,omitempty"`
	WorkspaceReclaimOnPRMerged bool                    `json:"workspace_reclaim_on_pr_merged"`
	WorkspaceReclaimOnArchive  bool                    `json:"workspace_reclaim_on_archive"`
	SystemDefaults             *workspacenaming.Rules  `json:"system_defaults,omitempty"`
	settingsFields
	Manager                       string `json:"manager"`
	DirectionLimit                int    `json:"direction_limit,omitempty"`
	ConversationGroupsConditional bool   `json:"conversation_groups_conditional"`
	assistantwire.ConversationPinCapabilities
	PermissionDefaults         permissionDefaults `json:"permission_defaults"`
	Cwd                        string             `json:"cwd"`
	Conversations              []proto.Session    `json:"conversations"`
	MainSessionID              string             `json:"main_session_id,omitempty"`
	NotesEffective             string             `json:"notes_effective"`  // what the assistant is told about the user
	MainTasksQuiet             bool               `json:"main_tasks_quiet"` // in effect (the setting's own is left out while unset)
	SupervisedTasksQuietUnread bool               `json:"supervised_tasks_quiet_unread"`
	// InternalFleetAutonomy is manager.json's assistant.internal_fleet_autonomy in effect (read only: the settings
	// page shows the switch's state here, and only PUT /api/v1/settings/fleet-autonomy changes it).
	InternalFleetAutonomy         bool                             `json:"internal_fleet_autonomy"`
	ApprovalInlinePreview         bool                             `json:"approval_inline_preview"`
	ApprovalInlinePreviewMaxChars int                              `json:"approval_inline_preview_max_chars"`
	ApprovalPlainExplain          bool                             `json:"approval_plain_explain"`
	PromptWorkerSlim              bool                             `json:"prompt_worker_slim"`
	ApprovalMirrorMain            bool                             `json:"approval_mirror_main"`
	ApprovalMirrorTools           []string                         `json:"approval_mirror_tools"`
	IdleAutoCompact               bool                             `json:"idle_auto_compact"`
	IdleAutoCompactMinutes        int                              `json:"idle_auto_compact_minutes"`
	IdleAutoCompactTokens         int                              `json:"idle_auto_compact_tokens"`
	IdleAutoCompactMainLeadsOnly  bool                             `json:"idle_auto_compact_main_leads_only"`
	MainAutoCompactTokens         int                              `json:"main_auto_compact_tokens"`
	MainAutoCompactTurnEnd        bool                             `json:"main_auto_compact_turn_end"`
	IdleAutoRotate                bool                             `json:"idle_auto_rotate"`
	IdleAutoRotateMinutes         int                              `json:"idle_auto_rotate_minutes"`
	IdleAutoRotateTurns           int                              `json:"idle_auto_rotate_turns"`
	IdleAutoRotateDays            int                              `json:"idle_auto_rotate_days"`
	AgyIdleAutoCompact            bool                             `json:"agy_idle_auto_compact"`
	AgyIdleAutoCompactMinutes     int                              `json:"agy_idle_auto_compact_minutes"`
	AgyIdleAutoCompactTokens      int                              `json:"agy_idle_auto_compact_tokens"`
	CacheKeepalive                bool                             `json:"cache_keepalive"`
	CacheKeepaliveMinutes         int                              `json:"cache_keepalive_minutes"`
	CacheKeepaliveMax             int                              `json:"cache_keepalive_max"`
	CacheKeepaliveCloudCode       assistantwire.CloudCodeKeepalive `json:"cache_keepalive_cloud_code"`
	IdleReleaseMinutes            int                              `json:"idle_release_minutes"`

	AutoFreshSegment *assistantwire.AutoFreshSegmentSettings `json:"auto_fresh_segment,omitempty"`
	// StartRequestedTasks is in effect, like MainTasksQuiet.
	StartRequestedTasks             bool     `json:"start_requested_tasks"`
	HerdrTerminalReclaim            bool     `json:"herdr_terminal_reclaim"`
	HerdrTerminalGraceMinutes       int      `json:"herdr_terminal_grace_minutes"`
	TaskWorkspacePreference         string   `json:"task_workspace_preference"`
	AgentReplyWakeDefault           string   `json:"agent_reply_wake_default"`
	ReadonlyMode                    string   `json:"readonly_mode"`
	ExtensionInstructionsMode       string   `json:"extension_instructions_mode"`
	PermissionTier                  string   `json:"permission_tier"`
	PermissionTierExplicit          bool     `json:"permission_tier_explicit,omitempty"`
	PermissionTiers                 []string `json:"permission_tiers,omitempty"`
	OrchestrationPolicy             string   `json:"orchestration_policy"`
	OrchestrationPolicyNotice       string   `json:"orchestration_policy_notice,omitempty"` // model_led_retired: model_led was moved to guided
	MaxReworkRounds                 int      `json:"max_rework_rounds"`
	AutopullIdleDirections          bool     `json:"autopull_idle_directions"`
	AutopullReplenishIdleDirections bool     `json:"autopull_replenish_idle_directions"`
	PrioritizeOwnerRequests         bool     `json:"prioritize_owner_requests"`
	SwitchReferenceHandoff          bool     `json:"switch_reference_handoff"`
	CoveredByTask                   bool     `json:"covered_by_task"`
	// RecordingDays, DeliveryGate and DoneNeedsDelivery are in effect, like MainTasksQuiet. RecordingDays is the old
	// name of RecordingAudioDays, for clients from before #16412 (0: forever).
	RecordingDays      int                             `json:"recording_days"`
	RecordingAudioDays int                             `json:"recording_audio_days"`
	RecordingTextDays  int                             `json:"recording_text_days"`
	DeliveryGate       string                          `json:"delivery_gate"`
	DoneNeedsDelivery  bool                            `json:"done_needs_delivery"`
	RequireDeliveryPR  bool                            `json:"require_delivery_pr"`
	PRURLPrefixes      []string                        `json:"pr_url_prefixes"`
	GitHubAuthStatus   *assistantwire.GitHubAuthStatus `json:"github_auth_status,omitempty"`
	// MinutesDays is in effect: 0 means forever (the default); otherwise never fewer than RecordingTextDays.
	MinutesDays int `json:"minutes_days"`
	// KBTopics is always true: topic curation is always on; kept on the wire for older clients.
	KBTopics bool `json:"kb_topics"`
	// Dashboards is in effect (off until the owner turns it on).
	Dashboards                    bool                          `json:"dashboards"`
	MainBackgroundFolded          bool                          `json:"main_background_folded"`
	FoldRoutineRelayReplies       bool                          `json:"fold_routine_relay_replies"`
	MainBackgroundHoldsTurn       bool                          `json:"main_background_holds_turn"`
	MainBackgroundToNotifications bool                          `json:"main_background_to_notifications"`
	BackgroundSeen                *assistantwire.BackgroundSeen `json:"background_seen,omitempty"`
	// RecentTaskChats is in effect, like DoneNeedsDelivery.
	RecentTaskChats               bool     `json:"recent_task_chats"`
	WorkGuide                     bool     `json:"work_guide"`
	PromptRuntimeSlim             bool     `json:"prompt_runtime_slim"`
	UsageTaskOutcomes             bool     `json:"usage_task_outcomes"`
	AgentNotesDispatch            bool     `json:"agent_notes_dispatch"`
	AgentNotesDispatchBytes       int      `json:"agent_notes_dispatch_bytes"`
	assistantwire.ToolBudgetsView          // effective tool and pinned skill budgets
	AgentBackgroundSearch         bool     `json:"agent_background_search"`
	AgentMemorySearch             bool     `json:"agent_memory_search"`
	ConversationTopicsContext     bool     `json:"conversation_topics_context"`
	ConversationTopicsAuto        bool     `json:"conversation_topics_auto"`
	TasksKernel                   bool     `json:"tasks_kernel"`       // Deprecated: Keep for clients that still check assistant.tasks-kernel.
	TaskConversations             bool     `json:"task_conversations"` // explicit independent task starts are supported
	TodosV2AutoSeen               string   `json:"todos_v2_auto_seen"`
	TodosV2PendingReviewSLAHours  int      `json:"todos_v2_pending_review_sla_hours"`
	TodosV2CanWaitSLAHours        int      `json:"todos_v2_can_wait_sla_hours"`
	TodosV2FoldChildren           bool     `json:"todos_v2_fold_children"`
	TodosV2QuietHours             string   `json:"todos_v2_quiet_hours"`
	TodosV2DigestWindowMinutes    int      `json:"todos_v2_digest_window_minutes"`
	AgentsHighlights              bool     `json:"agents_highlights"`
	TimelineHighlights            bool     `json:"timeline_highlights"`
	ReadableWorkRows              bool     `json:"readable_work_rows"`
	CollaborationRoles            bool     `json:"collaboration_roles"`
	WorkspaceCheckpointRewind     bool     `json:"workspace_checkpoint_rewind"`
	VisualAnswersDensity          string   `json:"visual_answers_density"`
	IntelligentUIV1               bool     `json:"intelligent_ui_v1"`
	VisualAnswersLane2B           bool     `json:"visual_answers_lane2b"`
	WorktreeBuildCache            bool     `json:"worktree_build_cache"`
	HealthStrengthAtlas           *bool    `json:"health_strength_atlas,omitempty"`
	SidebarDerivedNav             bool     `json:"sidebar_derived_nav"`
	LabsSeen                      []string `json:"labs_seen"`
	AutoApproveReversibleSettings bool     `json:"auto_approve_reversible_settings"`
	// MemoryExtensionStandingBytes is the saved preference: 4096, 8192, 16384 or 32768.
	MemoryExtensionStandingBytes int `json:"memory_extension_standing_bytes"`
	// MemoryEntityNonMain is in effect (the saved switch; default false): entity-mentioned memory also reaches the
	// owner's direction leaders and ordinary non-main conversations.
	MemoryEntityNonMain bool `json:"memory_entity_non_main"`
	// MemoryApplicability is in effect; MemoryHandoffStanding is the saved standing-rules switch (active only with applicability).
	MemoryApplicability   bool `json:"memory_applicability"`
	MemoryHandoffStanding bool `json:"memory_handoff_standing"`
	// MeetingAttendanceDefault is in effect (off until changed).
	MeetingAttendanceDefault      string   `json:"meeting_attendance_default"`
	MeetingTranscriptionDefault   string   `json:"meeting_transcription_default"`
	MeetingGlossary               []string `json:"meeting_glossary"`
	MeetingTranscriptionExtension string   `json:"meeting_transcription_extension"`
	MeetingTranscriptionReady     bool     `json:"meeting_transcription_ready"`
	// The meeting reminders in effect (#22603): minutes (0: never) and the auto-end.
	MeetingQuietMinutes int  `json:"meeting_quiet_minutes"`
	MeetingLimitMinutes int  `json:"meeting_limit_minutes"`
	MeetingQuietAutoEnd bool `json:"meeting_quiet_auto_end"`
	MeetingRoomWebRead  bool `json:"meeting_room_web_read"`
	assistantwire.MeetingCompanionView
	DictationTranscriptionMode      string `json:"dictation_transcription_mode"`
	DictationTranscriptionExtension string `json:"dictation_transcription_extension"`
	DictationTranscriptionReady     bool   `json:"dictation_transcription_ready"`
	// IdleCloseHours is in effect (0: ordinary idle tier off).
	IdleCloseHours int `json:"idle_close_hours"`
	// DoneCloseMinutes is in effect (0: completed-session tier off).
	DoneCloseMinutes int `json:"done_close_minutes"`
	// ArchiveClosedDays is in effect (0: off).
	ArchiveClosedDays int `json:"archive_closed_days"`
	// KeepOpenPRSessions is in effect (true by default).
	KeepOpenPRSessions bool `json:"keep_open_pr_sessions"`
	// ArchiveMergedPRHours is in effect (0: off, default 2).
	ArchiveMergedPRHours int `json:"archive_merged_pr_hours"`
	// ReviewSamplePercent is in effect (100: every finished task waits for task_review).
	ReviewSamplePercent int `json:"review_sample_percent"`
	// InterjectBackground is in effect, like DoneNeedsDelivery.
	InterjectBackground bool `json:"interject_background"`
	// ClaudeInteractive is in effect, like DoneNeedsDelivery.
	ClaudeInteractive bool `json:"claude_interactive"`
	// FollowDefaultsAcrossAgents is in effect, like DoneNeedsDelivery.
	FollowDefaultsAcrossAgents bool `json:"follow_defaults_across_agents"`
	// Exact owner-action controls are always visible with their effective values on a hub that supports them.
	OwnerReplyApproval         bool     `json:"owner_reply_approval"`
	PersistentOwnerActionCards bool     `json:"persistent_owner_action_cards"`
	OwnerApprovalPhrases       []string `json:"owner_reply_approval_phrases"`
	// AgentTasks is in effect, like DoneNeedsDelivery.
	AgentTasks bool `json:"agent_tasks"`
	// TaskLessons is in effect (default true unless turned off).
	TaskLessons bool `json:"task_lessons"`
	// WaitUntil is in effect for execution-agent MCP discovery and calls.
	WaitUntil                      bool `json:"wait_until"`
	AcceptGoalLandingCheck         bool `json:"accept_goal_landing_check"`
	AcceptUnlandedFollowupRequired bool `json:"accept_unlanded_followup_required"`
	HandoffRequiresStructure       bool `json:"handoff_requires_structure"`
	// MemoryDreaming is in effect (saved setting, else manager.json's assistant.memory_dreaming; default true).
	MemoryDreaming bool `json:"memory_dreaming"`
	// MemoryTurnDisplay is in effect (false by default).
	MemoryTurnDisplay bool `json:"memory_turn_display"`
	// OutboundVoiceGate is in effect (saved setting, else manager.json's assistant.outbound_voice_gate; default off).
	OutboundVoiceGate    proto.OutboundVoiceGateMode `json:"outbound_voice_gate"`
	OutboundComposeMode  string                      `json:"outbound_compose_mode"`
	OutboundDocBriefMode string                      `json:"outbound_doc_brief_mode"`
	// CloseEndedTerminals is in effect, like DoneNeedsDelivery.
	CloseEndedTerminals bool `json:"close_ended_terminals"`
	// AgentCardsToOwner is in effect (true when AgentCardSupervision is "off"), for clients that know only the switch.
	AgentCardsToOwner bool `json:"agent_cards_to_owner"`
	// AgentCardSupervision is in effect: off, main_only, supervised or all.
	AgentCardSupervision         string `json:"agent_card_supervision"`
	AgentAutoNaming              bool   `json:"agent_auto_naming"`
	AgentAutoNamingMax           int    `json:"agent_auto_naming_max"`
	AgentAutoNamingIntervalHours int    `json:"agent_auto_naming_interval_hours"`

	InboxTriageEnabled     bool `json:"inbox_triage_enabled"`
	InboxTranslateEnabled  bool `json:"inbox_translate_enabled"`
	SchedulesPaused        bool `json:"schedules_paused"`
	RuleSuggestionsEnabled bool `json:"rule_suggestions_enabled"`

	// InboxSignals is in effect, like DoneNeedsDelivery.
	InboxSignals bool `json:"inbox_signals"`
	// InboxTodoForward is in effect, like InboxSignals (#12492).
	InboxTodoForward bool `json:"inbox_todo_forward"`
	// PREventsRouteToAgent is in effect, like InboxSignals (false by default).
	PREventsRouteToAgent bool `json:"pr_events_route_to_agent"`
	// NextSuggestions is in effect, like DoneNeedsDelivery.
	NextSuggestions bool `json:"next_suggestions"`
	// MainSupervisesOwnTasks is in effect, like DoneNeedsDelivery: false means the background supervisor follows up
	// the tasks no leader supervises.
	MainSupervisesOwnTasks  bool `json:"main_supervises_own_tasks"`
	SupervisionBatchMinutes int  `json:"supervision_batch_minutes"`
	// SupervisionDigestEnabled is the new routine-digest switch; false also covers a hub that has not opted in.
	SupervisionDigestEnabled       bool `json:"supervision_digest_enabled"`
	SupervisionTodoIntervalMinutes int  `json:"supervision_todo_interval_minutes"`
	SupervisionDedupWindowMinutes  int  `json:"supervision_dedup_window_minutes"`
	SupervisionDirectionDenoise    bool `json:"supervision_direction_denoise"`
	StaleTodoEnabled               bool `json:"stale_todo_enabled"`
	StaleTodoAfterMinutes          int  `json:"stale_todo_after_minutes"`
	StaleTodoUnstartedAfterMinutes int  `json:"stale_todo_unstarted_after_minutes"`
	StaleTodoBriefAfterMinutes     int  `json:"stale_todo_brief_after_minutes"`
	StaleTodoOwnerAfterMinutes     int  `json:"stale_todo_owner_after_minutes"`
	// QuestionTimeoutMinutes is in effect: 0 when off.
	QuestionTimeoutMinutes int  `json:"question_timeout_minutes"`
	DirectionDecisionsWait bool `json:"direction_decisions_wait"` // in effect: false when off
	// ParkWatchAutoApprove is in effect (false by default), so older clients can show the switch.
	ParkWatchAutoApprove bool `json:"park_watch_auto_approve"`
	watchstall.View           // effective values flattened into the view JSON
	// UrgentRelay and RelayQueueAlertMinutes are in effect (false / 0 when off).
	UrgentRelay               bool `json:"urgent_relay"`
	RelayMaxHops              int  `json:"relay_max_hops"`
	RelayQueueAlertMinutes    int  `json:"relay_queue_alert_minutes"`
	RelayNoInterruptOwnerTurn bool `json:"relay_no_interrupt_owner_turn"`
	// AutoSupervisionMessages is in effect (true unless the mode is off), for clients that know only the switch.
	AutoSupervisionMessages bool `json:"auto_supervision_messages"`
	// AutoSupervisionMode is in effect: all, outcomes or off.
	AutoSupervisionMode string `json:"auto_supervision_mode"`
	SupervisionTriage   bool   `json:"supervision_triage"`
	PromptContextDedup  bool   `json:"prompt_context_dedup"`
	// ScheduleConclusionRelay is in effect.
	ScheduleConclusionRelay bool `json:"schedule_conclusion_relay"`
	// ScheduleLauncherFallback is in effect.
	ScheduleLauncherFallback bool `json:"schedule_launcher_fallback"`
}

func (v assistantView) MarshalJSON() ([]byte, error) {
	type fields assistantView
	return settingshape.MarshalFlat(fields(v), (*Settings)(&v.settingsFields).SettingSegments())
}

// view is GET /api/v1/assistant; withArchived lists archived conversations too (flagged `archived`). It lists the
// assistant's own conversations; a space (space "health") lists that space's instead (docs/assistant/health.md), with
// that space's directory as Cwd.
func (s *Service) view(ctx context.Context, withArchived bool, space ...string) assistantView {
	return s.viewWithSettings(ctx, s.settings(ctx), withArchived, space...)
}

func (s *Service) viewWithSettings(ctx context.Context, v Settings, withArchived bool, space ...string) assistantView {
	pins, _ := convpins.Project(ctx, s.store(), v.normalizedPins(), s.sameMachine)
	v.Lists.SetPins(pins)
	out, _, _ := s.viewWithSettingsAndTopics(ctx, v, withArchived, true, true, space...)
	return out
}

func (s *Service) viewWithSettingsAndTopics(ctx context.Context, v Settings, withArchived, includeTopicSummaries, includeAuthStatus bool, space ...string) (assistantView, bool, error) {
	if setting, ok := s.moduleKernel(ctx).Setting(modapi.OwnerWordsTriageEnabledKey); ok {
		v.Modules.Save(modapi.OwnerWordsTriageEnabledKey, setting.Value(v.Modules.Of(modapi.OwnerWordsTriageEnabledKey)))
	}
	v.Leaders = s.listedDirectionLeaders(ctx, v.Leaders)
	v.Lists.SetMigrated(false)
	v.MainSelection, v.RoutineRelayPushQuiet = "", nil
	sp := ""
	if len(space) > 0 {
		sp = space[0]
	}
	meetingReady, dictationReady := s.readTranscriptionReady(v)
	v.MeetingTranscriptionInstall = nil // the hub's own, never shown
	v.DictationTranscriptionInstall = nil
	// Keep the retired Labs values in storage for binary rollback, but omit them from the protocol-2 wire copy.
	v.TodosV2 = nil
	v.Retired.Hide()
	if sp == "" {
		v.MainMachineID = s.confirmedMainMachine(ctx, v)
	} else {
		v.Lists.SetPins(nil)
	}
	if from := v.MainRotatedFrom; from != nil && (sp != "" || s.conversationAvailable(ctx, from.MachineID, from.SessionID) != nil) {
		v.MainRotatedFrom = nil
	}
	v.Launcher = s.launcherNow(ctx)
	effectiveRules, _ := workspacenaming.Effective(v.Workspaces.Rules(), workspacenaming.Rules{})
	_, machineHandoffs := s.store().(machineHandoffStore)
	keepalive := v.Keepalive.Policy()
	policy := supervisionDigestPolicyOf(v)
	retention, reclaimOnPRMerged, reclaimOnArchive := s.managedWorkspace().ReclaimPolicy(ctx)
	staleThresholds := staleTodoThresholdsOf(v)
	out := assistantView{MachineHandoffs: machineHandoffs && sp == "", WorkspaceNamingVersion: workspacenaming.Version, EffectiveWorkspaceRules: effectiveRules, SystemDefaults: new(workspacenaming.Defaults()), settingsFields: settingsFields(v), Manager: s.managerIdentity(), DirectionLimit: leadersMost, ConversationGroupsConditional: convtags.GroupWritesSupported(s.store()), PermissionDefaults: s.permissionDefaults(), Conversations: []proto.Session{}, NotesEffective: s.notes(ctx), MainTasksQuiet: v.TaskQuiet.Main(), SupervisedTasksQuietUnread: v.supervisedTasksQuietUnreadOn(), FeatureChannels: v.Features.Channels(s.healthOn()),
		InternalFleetAutonomy:         s.hello(ctx).Assistant.InternalFleetAutonomy,
		TodoReadMetadata:              todoReadMetadataOf(v),
		ApprovalPlainExplain:          v.ApprovalPlainExplain != nil && *v.ApprovalPlainExplain,
		PromptWorkerSlim:              v.Prompt.WorkerSlim(v.promptAutonomous()),
		ApprovalMirrorMain:            quietOn(v.ApprovalMirrorMain),
		ApprovalInlinePreview:         quietOn(v.ApprovalInlinePreview),
		ApprovalInlinePreviewMaxChars: proto.ApprovalInlinePreviewMaxChars(v.ApprovalInlinePreviewMaxChars),
		ApprovalMirrorTools:           approvalMirrorToolNames(v),
		StartRequestedTasks:           quietOn(v.StartRequestedTasks), RecordingDays: recordingAudioDaysOf(v), RecordingAudioDays: recordingAudioDaysOf(v),
		HerdrTerminalReclaim:      v.Closing.Reclaims(),
		HerdrTerminalGraceMinutes: v.Closing.GraceMinutes(),
		RecordingTextDays:         recordingTextDaysOf(v), MinutesDays: kb.MinutesDaysFor(minutesDaysSetting(v), recordingTextDaysOf(v)),
		IdleAutoCompact: v.IdleCompact.On(idlecompact.OnKey), IdleAutoCompactMinutes: v.IdleCompact.Int(idlecompact.MinutesKey), IdleAutoCompactTokens: v.IdleCompact.Int(idlecompact.TokensKey),
		IdleAutoCompactMainLeadsOnly: v.IdleCompact.On(idlecompact.MainLeadsOnlyKey),
		MainAutoCompactTokens:        v.MainCompact.Tokens(), MainAutoCompactTurnEnd: v.MainCompact.TurnEnd(),
		IdleAutoRotate: v.Rotation.On(), IdleAutoRotateMinutes: v.Rotation.Int(mainchat.RotateMinutesKey), IdleAutoRotateTurns: v.Rotation.Int(mainchat.RotateTurnsKey), IdleAutoRotateDays: v.Rotation.Int(mainchat.RotateDaysKey),
		AutoFreshSegment:   s.autoFreshSegmentView(v.FreshSegment),
		AgyIdleAutoCompact: v.IdleCompact.On(idlecompact.AgyOnKey), AgyIdleAutoCompactMinutes: v.IdleCompact.Int(idlecompact.AgyMinutesKey), AgyIdleAutoCompactTokens: v.IdleCompact.Int(idlecompact.AgyTokensKey),
		CacheKeepalive: keepalive.Enabled, CacheKeepaliveMinutes: keepalive.IntervalMinutes, CacheKeepaliveMax: keepalive.MaxRequests, CacheKeepaliveCloudCode: keepalive.CloudCode,
		IdleReleaseMinutes: v.IdleCompact.Int(idlecompact.ReleaseKey), MeetingAttendanceDefault: meetingAttendanceOf(v), KBTopics: true,
		Dashboards:                  v.Pages.Dashboards(),
		MeetingTranscriptionDefault: meetingTranscriptionDefaultOf(v), MeetingGlossary: meetingGlossaryOf(v),
		MeetingTranscriptionExtension: meetingTranscriptionExtensionOf(v), MeetingTranscriptionReady: meetingReady,
		MeetingQuietMinutes: meetingQuietMinutesOf(v), MeetingLimitMinutes: meetingLimitMinutesOf(v), MeetingQuietAutoEnd: meetingQuietAutoEndOf(v), MeetingRoomWebRead: meetingRoomWebReadOf(v),
		MeetingCompanionView:       settings.MeetingCompanionProjection(v.MeetingCompanionSettings),
		DictationTranscriptionMode: dictationModeOf(v), DictationTranscriptionExtension: dictationExtensionOf(v), DictationTranscriptionReady: dictationReady,
		TaskWorkspacePreference:         s.taskWorkspacePreference(ctx),
		AgentReplyWakeDefault:           v.ReplyWake.Mode(),
		WorkspaceCleanupRetention:       retention,
		WorkspaceReclaimOnPRMerged:      reclaimOnPRMerged,
		WorkspaceReclaimOnArchive:       reclaimOnArchive,
		ReadonlyMode:                    readonlyModeOf(v),
		ExtensionInstructionsMode:       v.Instructions.Mode(),
		PermissionTier:                  permissionTierOf(v),
		PermissionTierExplicit:          v.PermissionTier != "",
		PermissionTiers:                 dispatchcap.PermissionTierStrings(),
		OrchestrationPolicy:             orchestrationPolicyOf(v),
		OrchestrationPolicyNotice:       s.modelLedRetiredNotice(),
		MaxReworkRounds:                 maxReworkRoundsOf(v),
		AutopullIdleDirections:          autopullIdleDirectionsOf(v),
		AutopullReplenishIdleDirections: autopullReplenishIdleDirectionsOf(v),
		PrioritizeOwnerRequests:         prioritizeOwnerRequestsOf(v),
		SwitchReferenceHandoff:          v.Carry.ByReference(),
		CoveredByTask:                   v.Features.On(featurechannel.FeatureCoveredByTask()),
		MainBackgroundFolded:            s.resolvedMainBackgroundFolded(ctx, v.MainBackground.Folded()),
		FoldRoutineRelayReplies:         v.foldRoutineRelayReplies(),
		MainBackgroundHoldsTurn:         v.MainBackground.HoldsTurn(),
		MainBackgroundToNotifications:   v.MainBackground.ToNotifications(),
		WorkGuide:                       v.Prompt.WorkGuide(),
		PromptRuntimeSlim:               v.Prompt.RuntimeSlim(v.promptAutonomous()),
		UsageTaskOutcomes:               v.UsageOutcomes.On(),
		AgentNotesDispatch:              v.NotesEnabled(),
		AgentNotesDispatchBytes:         v.NotesBudget(),
		ToolBudgetsView:                 v.ToolBudgets.View(),
		AgentBackgroundSearch:           v.Knowledge.BackgroundSearch(),
		AgentMemorySearch:               settings.BoolOn(v.AgentMemorySearch),
		ConversationTopicsContext:       v.Topics.Context(),
		ConversationTopicsAuto:          v.Topics.Auto(),
		AutoApproveReversibleSettings:   s.autoApproveReversibleSettings(ctx, v),
		TasksKernel:                     true,
		TaskConversations:               true,
		TodosV2AutoSeen:                 v.todosV2AutoSeenMode(),
		TodosV2PendingReviewSLAHours:    v.todosV2PendingReviewSLAHours(),
		TodosV2CanWaitSLAHours:          v.todosV2CanWaitSLAHours(),
		TodosV2FoldChildren:             v.todosV2FoldChildrenOn(),
		TodosV2QuietHours:               v.todosV2QuietHours(),
		TodosV2DigestWindowMinutes:      v.todosV2DigestWindowMinutes(),
		AgentsHighlights:                v.Features.On(featurechannel.FeatureAgentsHighlights()),
		UILabs:                          v.Features.Labs(),
		TimelineHighlights:              v.Features.On(featurechannel.FeatureTimelineHighlights()),
		ReadableWorkRows:                v.Features.On(featurechannel.FeatureReadableWorkRows()),
		CollaborationRoles:              v.Features.On(featurechannel.FeatureCollaborationRoles()),
		WorkspaceCheckpointRewind:       v.Features.On(featurechannel.FeatureWorkspaceCheckpointRewind()),
		VisualAnswersDensity:            v.Visual.Density(),
		IntelligentUIV1:                 v.Features.On(featurechannel.FeatureIntelligentUIV1()),
		VisualAnswersLane2B:             v.Features.On(featurechannel.FeatureVisualAnswersLane2B()),
		WorktreeBuildCache:              v.Features.On(featurechannel.FeatureWorktreeBuildCache()),
		HealthStrengthAtlas:             s.healthStrengthAtlasView(v),
		SidebarDerivedNav:               settings.BoolOn(v.Features.Trial("sidebar_derived_nav")),
		MemoryExtensionStandingBytes:    v.memoryExtensionStandingBytes(),
		MemoryEntityNonMain:             s.memoryEntityNonMainOn(ctx),
		MemoryApplicability:             s.memoryApplicabilityOn(ctx),
		MemoryHandoffStanding:           s.memoryHandoffStandingOn(ctx),
		LabsSeen:                        append([]string{}, v.Features.LabsSeen()...),
		RecentTaskChats:                 v.Lists.RecentTasks(),
		DeliveryGate:                    v.Delivery.Gate(),
		DoneNeedsDelivery:               v.Delivery.Gate() == deliveryGateLive,
		RequireDeliveryPR:               v.PRValidation.RequireDeliveryPR(),
		PRURLPrefixes:                   v.PRValidation.Prefixes(),
		IdleCloseHours:                  int(v.Closing.IdleAfter() / time.Hour),
		DoneCloseMinutes:                int(v.Closing.DoneAfter() / time.Minute),
		ArchiveClosedDays:               int(v.Archiving.ClosedAfter() / (24 * time.Hour)),
		KeepOpenPRSessions:              v.Archiving.KeepsOpenPRs(),
		ArchiveMergedPRHours:            int(v.Archiving.MergedAfter() / time.Hour),
		ReviewSamplePercent:             s.reviewSamplePercent(ctx),
		InterjectBackground:             v.Process.On(processpolicy.InterjectKey),
		ClaudeInteractive:               v.Process.On(processpolicy.InteractiveKey),
		FollowDefaultsAcrossAgents:      v.Following.AcrossAgents(),
		OwnerReplyApproval:              ownerReplyApprovalOn(v),
		PersistentOwnerActionCards:      persistentOwnerActionCardsOn(v),
		OwnerApprovalPhrases:            settings.OwnerApprovalPhrasesForView(v.OwnerApprovalPhrases, defaultOwnerApprovalPhrases),
		AgentTasks:                      v.AgentTasks != nil && *v.AgentTasks,
		TaskLessons:                     quietOn(v.TaskLessons),
		WaitUntil:                       v.WaitUntil != nil && *v.WaitUntil,
		AcceptGoalLandingCheck:          v.AcceptGoalLandingCheck != nil && *v.AcceptGoalLandingCheck,
		AcceptUnlandedFollowupRequired:  v.AcceptUnlandedFollowupRequired != nil && *v.AcceptUnlandedFollowupRequired,
		HandoffRequiresStructure:        v.HandoffRequiresStructure != nil && *v.HandoffRequiresStructure,
		MemoryDreaming:                  s.memoryDreamingOn(ctx, v),
		MemoryTurnDisplay:               settings.BoolOn(v.MemoryTurnDisplay),
		OutboundVoiceGate:               v.OutboundVoice.Mode(s.hello(ctx).Assistant.OutboundVoiceGate),
		OutboundComposeMode:             v.OutboundCompose.Compose(s.hello(ctx).Assistant.OutboundComposeMode).String(),
		OutboundDocBriefMode:            v.OutboundCompose.DocBrief(s.hello(ctx).Assistant.OutboundDocBriefMode).String(),
		CloseEndedTerminals:             v.Closing.ClosesEnded(),
		AgentCardsToOwner:               agentCardsToOwnerOf(v),
		AgentCardSupervision:            agentCardSupervisionOf(v),
		AgentAutoNaming:                 v.Naming.On(),
		AgentAutoNamingMax:              v.Naming.Max(),
		AgentAutoNamingIntervalHours:    v.Naming.IntervalHours(),
		InboxTriageEnabled:              inboxTriageEnabledOf(v),
		InboxTranslateEnabled:           inboxTranslateEnabledOf(v),
		SchedulesPaused:                 v.Schedules.Paused(),
		RuleSuggestionsEnabled:          quietOn(v.RuleSuggestionsEnabled),
		InboxSignals:                    v.InboxSignals != nil && *v.InboxSignals,
		InboxTodoForward:                v.InboxTodoForward != nil && *v.InboxTodoForward,
		PREventsRouteToAgent:            autonomy.BoolSetting(v.OrchestrationPolicy, "assistant.pr_events_route_to_agent", v.PREventsRouteToAgent),
		MainSupervisesOwnTasks:          !s.independentSupervision(v),
		SupervisionBatchMinutes:         supervisionBatchViewMinutes(v, policy),
		SupervisionDigestEnabled:        supervisionDigestSwitchOn(v),
		SupervisionTodoIntervalMinutes:  supervisionTodoIntervalMinutesOf(v),
		SupervisionDedupWindowMinutes:   supervisionDedupWindowMinutesOf(v),
		SupervisionDirectionDenoise:     settings.BoolOn(v.SupervisionDirectionDenoise),
		StaleTodoEnabled:                staleTodoEnabled(v),
		StaleTodoAfterMinutes:           int(staleThresholds.Supervisor / time.Minute),
		StaleTodoUnstartedAfterMinutes:  int(radar.EarlyThreshold(v.StaleTodoUnstartedAfterMinutes) / time.Minute),
		StaleTodoBriefAfterMinutes:      int(staleThresholds.Brief / time.Minute),
		StaleTodoOwnerAfterMinutes:      int(staleThresholds.Owner / time.Minute),
		QuestionTimeoutMinutes:          questionTimeoutMinutesOf(v),
		DirectionDecisionsWait:          settings.BoolOn(v.DirectionDecisionsWait),
		ParkWatchAutoApprove:            parkWatchAutoApproveOn(v),
		View:                            watchstall.Projection(v.WatchStall),
		UrgentRelay:                     v.UrgentRelay,
		RelayMaxHops:                    v.relayHopLimit(),
		RelayQueueAlertMinutes:          relaypriority.AlertMinutesOf(v.RelayQueueAlertMinutes),
		RelayNoInterruptOwnerTurn:       relaypriority.BoolPtrOn(v.RelayNoInterruptOwnerTurn),
		AutoSupervisionMessages:         autoSupervisionOf(v),
		AutoSupervisionMode:             supervisionModeOf(v),
		SupervisionTriage:               v.supervisionTriageOn(),
		PromptContextDedup:              v.Prompt.ContextDedup(v.promptAutonomous()),
		ScheduleConclusionRelay:         v.Schedules.ConclusionRelay(v.promptAutonomous()),
		ScheduleLauncherFallback:        v.Schedules.LauncherFallback(v.promptAutonomous()),
		NextSuggestions:                 v.NextStep.On()}
	if out.ConversationGroupsConditional && out.Groups.SavedGroups() == nil {
		// An empty writable snapshot is [] on the wire. Leave the unset list in the stored profile alone.
		out.Groups.Set([]assistantwire.ConversationGroup{}, out.Groups.Filters())
	}
	if d, ok := s.device(ctx, v.MachineID); ok {
		out.Cwd = s.spaceCwd(ctx, d, sp)
	}
	// The inline chat preload only needs the main route and session list. A CLI status
	// probe can outlast the entire first paint. Ordinary reads still carry the diagnostic.
	if includeAuthStatus {
		status := s.githubAuthStatus(ctx)
		out.GitHubAuthStatus = &status
	}
	out.Conversations = s.viewConversations(ctx, v, withArchived, sp)
	if sp == "" {
		out.Sidebar = sidebar.CountPtr(out.Conversations, s.managerIdentity())
		if !s.fleetOn() {
			s.fleet.sidebar.Observe(*out.Sidebar)
		}
	}
	var (
		topicsAvailable bool
		topicsErr       error
	)
	if includeTopicSummaries {
		topicsAvailable, topicsErr = s.topics().AttachSummaries(ctx, v.MachineID, sp, out.Conversations)
		if topicsErr != nil {
			s.logf("conversation topics: list summary projection failed: %v", topicsErr)
		}
	}
	return out, topicsAvailable, topicsErr
}

func (s *Service) viewConversations(ctx context.Context, v Settings, withArchived bool, space string) []proto.Session {
	host := sidebar.NewConversationViewHost(
		s.device,
		func(ctx context.Context, machine string) ([]proto.Session, bool) {
			m, found := s.fleetMachine(machine)
			if !found {
				return nil, false
			}
			s.seedFleetSessionViews(ctx)
			return s.decorateInventory(m.ID, s.assistantSessions(ctx, m), false, resolvedAssistantSpaces), true
		},
		s.sessions,
		s.fleetOn,
		func(ctx context.Context, c proto.Session) (string, bool) {
			return s.logicalHistory().ConversationRowSpace(ctx, c)
		},
		s.sameMachine,
		s.canonical,
		s.session,
		func(ctx context.Context) []string { return s.assistantMachines(ctx, v) },
		func(rows []proto.Session) []proto.Session { return s.dedupeAssistantConversations(v, rows) },
		func(ctx context.Context, machine string, rows []proto.Session) []proto.Session {
			return s.preserveOfflineConversations(ctx, v, machine, rows)
		},
	)
	rows := sidebar.ViewConversations(ctx, host, v.MachineID, v.Main, v.MainMachineID, withArchived, space)
	s.projectSupervision(rows)
	return rows
}

func (s *Service) publishSidebar(ctx context.Context) {
	s.prefs.profileFlight.Invalidate()
	var devices []Device
	for _, m := range s.listFleetMachines(true) {
		devices = append(devices, Device{ID: m.ID, Home: m.Home, DataDir: m.DataDir})
	}
	ctx = withRequestDevices(ctx, devices...)
	s.fleet.sidebar.Publish(s.managerIdentity(), func() []proto.Session { return s.viewConversations(ctx, s.settings(ctx), false, "") }, func(event assistantwire.SidebarEvent) {
		s.broadcastEvent(ctx, assistantwire.SidebarEvent{Type: "assistant_settings", Manager: event.Manager, Sidebar: event.Sidebar})
	})
}

func (s *Service) preserveOfflineConversations(ctx context.Context, v Settings, machineFilter string, existing []proto.Session) []proto.Session {
	host := sidebar.NewOfflinePreserveHost(
		s.store(),
		s.supervisors,
		func(ctx context.Context, id string) (sidebar.PreservedDirectionSnapshot, bool, bool) {
			d, found, loaded := s.directions().Snapshot(ctx, id)
			fallback := ""
			if d.Told != nil {
				fallback = d.Told.Name
			}
			return sidebar.NewPreservedDirectionSnapshot(d.MachineID, d.Name, fallback, d.At, d.Outside != nil, d.EndedAt != nil), loaded, found
		},
		s.sameMachine,
		s.canonical,
	).WithOfflineLedgers(
		func(ctx context.Context, missing []string) ([]sidebar.PreservedDeletion, error) {
			rows, err := s.deletedConversationsSnapshot(ctx)
			var deleted []sidebar.PreservedDeletion
			for _, row := range rows {
				if slices.Contains(missing, row.ID) {
					deleted = append(deleted, sidebar.NewPreservedDeletion(row.Machine, row.ID))
				}
			}
			return deleted, err
		},
		func(ctx context.Context) (map[string]bool, error) {
			now, err := s.archive().Snapshot(ctx)
			archived := map[string]bool{}
			for id := range now.Machines() {
				archived[id] = true
			}
			return archived, err
		},
		s.readNotedSpaces,
		s.logicalHistory().ReadLogicalIndex,
		s.guestOf,
	).WithOfflineViews(
		func(ctx context.Context) map[string]*assistantwire.SessionView {
			views, _, _, _ := s.seedBookSessionViews(ctx, v)
			return views
		},
		func() map[string]assistantwire.SessionView {
			s.fleet.rep.mu.RLock()
			defer s.fleet.rep.mu.RUnlock()
			return s.fleet.rep.sessions
		},
		func(missing []string) map[[2]string]time.Time {
			return s.seenTimesFor(missing)
		},
		func(missing []string) map[string]time.Time {
			return s.tasks.memory.LastActivity(missing)
		},
		convtags.RowTags,
	).WithOfflineMetadata(
		s.titleOf, s.titleMachine, s.physicalAliases, models.FillRequestedModel, models.ReconcileFoldedEffort,
	).WithOfflineDedupe(func(rows []proto.Session) []proto.Session { return s.dedupeAssistantConversations(v, rows) })
	return sidebar.PreserveOffline(ctx, machineFilter, v.MachineID, v.Main, v.BackgroundSupervisor, v.normalizedPins(), existing, host)
}

func (s *Service) profileRoutes() {
	s.handle("GET /api/v1/assistant", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("view") == "main-runtime" {
			apierr.WriteJSON(w, s.mainConversation().Execution(r.Context()))
			return
		}
		archived, space := r.URL.Query().Get("archived"), r.URL.Query().Get("space")
		if !s.trackKnown(r.Context(), space) {
			apierr.Write(w, http.StatusBadRequest, fmt.Errorf("space %q: not a registered space", space))
			return
		}
		isExt := r.Header.Get(RoleHeader) == roleExtension
		topicsFilter := strings.TrimSpace(r.URL.Query().Get("topics"))
		if !topics.ValidProfileFilter(w, topicsFilter, isExt) {
			return
		}
		tag := strings.TrimSpace(r.URL.Query().Get("tag"))
		if settings.WantsMainRoute(r, fullRole(r)) {
			if v, ok := s.savedSettings(r.Context()); ok && v.Main != "" && v.MainMachineID != "" {
				settings.WriteMainRoute(w, s.managerIdentity(), v.Main, s.confirmedMainMachine(r.Context(), v), s.resolvedMainBackgroundFolded(r.Context(), v.MainBackground.Folded()), v.MainBackground.ToNotifications())
				return
			}
		}
		serve := func(w http.ResponseWriter, r *http.Request) {
			cfg, membership, ok := s.settingsAndMembership(r.Context())
			caps := convpins.Capabilities(r, space == "" && settings.Conditional(s.store()))
			if ok && caps.ConversationPinsSupported && !cfg.Lists.Migrated() {
				// Re-read the pair after the conditional edit. A concurrent writer may also have changed groups.
				_, err := s.updateSettingsSaveChecked(r.Context(), func(*Settings) error { return nil }, profileEditOptions{changed: new(bool)})
				if err != nil {
					apierr.Write(w, http.StatusServiceUnavailable, convpins.ErrUnavailable)
					return
				}
				cfg, membership, ok = s.settingsAndMembership(r.Context())
			}
			if !ok {
				apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
				return
			}
			ctx := withCachedDevices(r.Context())
			ctx = fleetinventory.ProfileSeedContext(ctx, fullRole(r), r.Header.Get(assistantwire.ExtensionHeader), space)
			if !fullRole(r) || r.Header.Get(assistantwire.ExtensionHeader) != "" || space != "" {
				cfg.Lists.SetPins(nil)
			} else {
				pins, err := convpins.Project(ctx, s.store(), cfg.normalizedPins(), s.sameMachine)
				if err != nil {
					apierr.Write(w, http.StatusServiceUnavailable, convpins.ErrUnavailable)
					return
				}
				cfg.Lists.SetPins(pins)
			}
			startup := fullRole(r) && r.Header.Get(assistantwire.ExtensionHeader) == "" && settings.StartupProfile(r)
			out, topicsAvailable, topicsErr := s.viewWithSettingsAndTopics(ctx, s.effective(ctx, cfg), archived == "1" || archived == "true", !isExt, !startup, space)
			if fullRole(r) && !isExt && r.Header.Get(assistantwire.ExtensionHeader) == "" && space == "" && out.MainBackgroundToNotifications {
				out.BackgroundSeen = s.notifyLog().BackgroundSeen(ctx)
			}
			out.ConversationPinCapabilities = caps
			if !isExt && fullRole(r) && space == SpaceHealth && s.healthOn() && out.settingsFields.Features.On(featurechannel.FeatureHealthMainChat()) {
				out.Conversations, out.MainSessionID = s.healthTell().ProjectMainChat(ctx, out.Conversations, s.Session)
			}
			membership.Apply(out.Conversations, out.Manager, s.sameMachine)
			if topicsFilter != "" {
				if !topicsAvailable || topicsErr != nil {
					topics.WriteError(w, topics.ErrUnavailable)
					return
				}
				out.Conversations = topics.FilterConversations(out.Conversations, topicsFilter)
			}
			if tag != "" {
				out.Conversations = slices.DeleteFunc(out.Conversations, func(c proto.Session) bool { return !convtags.HasTag(c, tag) })
			}
			if isExt {
				out.StartDefaults.Hide() // read with its own scope (GET /api/v1/assistant/start-defaults), not assistant.ask
				out.AutoFreshSegment = nil
				out.Conversations = s.extensionViewConversations(r.Context(), out.Conversations)
			}
			settings.WriteProfile(w, r, out, isExt)
		}
		if isExt || r.Header.Get(assistantwire.ExtensionHeader) != "" {
			serve(w, r)
			return
		}
		caps := convpins.Capabilities(r, space == "" && settings.Conditional(s.store()))
		s.prefs.profileFlight.Serve(w, r, space, archived == "1" || archived == "true", topicsFilter, tag, fullRole(r), caps.ConversationPinsSupported, string(i18n.From(r.Context())), serve)
	})
	s.handle("PUT /api/v1/assistant", s.putSettings)
	s.handle(assistantwire.RoutePatchAssistantSettings, s.putSettings)
	admissionapi.RegisterRoutes(s.handle, admissionAPIHost{s})
	settings.CopyRoutes(s.handle, settingsHost{s, s})
	settings.TemplateRoutes(s.handle, settingsHost{s, s})
	s.autonomyRoutes()
	s.approvalExplanationRoute()
	// warm: the app opened the chat tab; get a process ready so the first message skips claude's startup, and say what
	// the main conversation still needs.
	s.handle("POST /api/v1/assistant/warm", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Launcher string `json:"launcher"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		go s.warm(in.Launcher)
		// What the main conversation still needs, for the first screen's card (docs/assistant/onboarding.md 5.1); no probe, and
		// bounded so that opening the tab stays quick.
		out := map[string]any{"ok": true}
		if rd := s.readiness().Quick(r.Context(), readiness.WaitWarm); rd != nil {
			out["readiness"] = rd
		}
		apierr.WriteJSON(w, out)
	})
	s.handle("GET /api/v1/assistant/memory", func(w http.ResponseWriter, r *http.Request) {
		var res json.RawMessage
		op := map[string]any{"op": "list", "space": r.URL.Query().Get("space")}
		if r.URL.Query().Get("view") == "cards" {
			op["cards"] = true
		}
		if err := s.memory(r.Context(), op, &res); err != nil {
			apierr.Call(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(res)
	})
	s.backgroundComponents.memoryProvenance = provenance.Serve(provenance.NewHost(s, s, s.memory, func(ctx context.Context, machine, space string) (string, string, error) {
		return provenance.ResolveMemoryTarget(ctx, s, machine, s.settings(ctx).MachineID, space, s.trackKnown, s.spaceCwd, errNoAssistantMachine, errMemoryMachineOffline, badRequest)
	}, s.skillImport().RestoreArchive, s.rulebooks().RestoreSnapshot, func(ctx context.Context) {
		provenance.ResyncFleetSkills(ctx, s.ext, s.logicalHistory().PhysicalDevices(), s.DeviceList(ctx))
	}))
}

// warm gets a process ready (node assistant.warm) for the launcher on the assistant's machine; "" is what the main
// conversation's next message runs on: its pick (model_pick.go) on the main conversation's machine, else the one new
// conversations start with.
func (s *Service) warm(launcher string) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cfg := s.settings(ctx)
	machine := cfg.MachineID
	pick, picked := models.ModelPick{}, false
	switch {
	case launcher != "":
	case cfg.Main != "":
		// Kept under the main conversation's machine, where its next message runs: that one is warmed then.
		if pick, picked = s.models().ModelPickOf(ctx, cfg.mainRouteMachine(), cfg.Main); picked {
			machine = cfg.mainRouteMachine()
		}
	default: // after /clear: the next main conversation starts on the assistant's machine with the carried pick
		pick, picked = s.mainConversation().CarriedPick(ctx)
	}
	if proto.IsExternalLauncher(launcher) || picked && proto.IsExternalLauncher(pick.Launcher) {
		return // no real session exists for a prewarm's external scope
	}
	if launcher == "" && !picked {
		launcher = s.mainLauncherNow(ctx)
	}
	if _, ok := s.device(ctx, machine); !ok {
		return
	}
	cwd, err := s.prepare(ctx, machine)
	if err != nil {
		return
	}
	params := map[string]any{"cwd": cwd, "launcher": launcher, "is_main": true}
	if picked {
		err = s.models().ApplyPickFor(ctx, models.PurposeMain, params, pick)
	} else {
		err = s.models().ApplyModel(ctx, models.PurposeMain, params)
	}
	if err != nil {
		s.logf("warm model: %v", err)
		return
	}
	// The spare is adopted only by a new conversation in the same profile (node/assistant_spare.go), and a new one is
	// started in the main chat's, on a carried pick too (startMain, startOn).
	profiled := s.models().WithNewConversationProfile(ctx, machine, params)
	ctx = context.WithValue(ctx, supervisionStartup{}, supervisionrole.RoleMain())
	err = startops.Dispatch(ctx, params, profiled, func() error {
		return s.call(ctx, machine, DeviceAssistantWarm, params, nil)
	})
	if err != nil {
		s.logf("warm assistant: %v", err)
	}
}

// memory runs one memory operation (node/memory.go) on the assistant's machine (or an explicit machine_id).
func (s *Service) memory(ctx context.Context, op map[string]any, out any) error {
	return provenance.RunMemoryOp(ctx, s, op, out, s.settings(ctx).MachineID, s.trackKnown, s.spaceCwd, errNoAssistantMachine, errMemoryMachineOffline, badRequest)
}

// assistantDefaultLauncher returns the main chat's effective default launcher without mutating s.prefs' cache.
func (s *Service) assistantDefaultLauncher(ctx context.Context) string {
	var v Settings
	if cached := s.prefs.profile.Fresh(s.store() == nil); cached != nil {
		return s.effective(ctx, cached.Value()).Launcher
	}
	if st := s.store(); st != nil {
		_, _ = st.Setting(ctx, settingsKey, &v)
	}
	return s.effective(ctx, v).Launcher
}
