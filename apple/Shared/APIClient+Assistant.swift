import Foundation
import PersonaWire

// MARK: Assistant conversations, directions, pins & settings

nonisolated extension APIClient {
    /// The body of PUT /api/v1/assistant/conversations/{id}/model (#5033): the pick kept for one conversation.
    struct ConversationModelBody: Encodable, Sendable {
        var launcher: String
        var model: String?
        var effort: String?
        var runtime: String? = nil
        var channel: String? = nil
        var machineID: String
        init(launcher: String, model: String?, effort: String?, machineID: String,
             runtime: String? = nil, channel: String? = nil) {
            self.launcher = launcher
            self.model = model
            self.effort = effort
            self.runtime = runtime
            self.channel = channel
            self.machineID = machineID
        }
        enum CodingKeys: String, CodingKey {
            case launcher, model, effort, runtime, channel, machineID = "machine_id"
        }
    }

    /// Pin-only write for PUT /api/v1/assistant/conversations/{id}/model (`assistant_model_pick_pin`):
    /// sends `{"pinned": Bool}` (plus `machine_id` when known) without re-sending launcher/model fields.
    struct ConversationModelPinBody: Encodable, Sendable {
        var pinned: Bool
        var machineID: String?
        init(pinned: Bool, machineID: String? = nil) {
            self.pinned = pinned
            self.machineID = machineID.flatMap { $0.isEmpty ? nil : $0 }
        }
        enum CodingKeys: String, CodingKey {
            case pinned
            case machineID = "machine_id"
        }
    }

    /// The optimistic-concurrency token for an explicit logical-conversation switch.
    struct ConversationSwitchState: Decodable, Sendable {
        var enabled: Bool
        var epoch: Int
        var supervisionRequired: Bool?
        var directionClear: Bool?
        var activeSwitch: ConversationSwitchReceipt?
        enum CodingKeys: String, CodingKey {
            case enabled, epoch
            case activeSwitch = "switch"
            case supervisionRequired = "supervision_required", directionClear = "direction_clear"
        }
    }

    /// One idempotent switch operation. Retrying after an uncertain answer keeps this exact body.
    struct ConversationSwitchRequest: Encodable, Sendable, Equatable {
        var operationID: String
        var expectedEpoch: Int
        var sourceMachineID: String
        var machineID: String
        var runtime: String? = nil
        var channel: String? = nil
        var launcher: String
        var model: String?
        var effort: String?
        var permissionMode: String?
        init(operationID: String, expectedEpoch: Int, sourceMachineID: String, machineID: String,
             launcher: String, model: String?, effort: String?, permissionMode: String?,
             runtime: String? = nil, channel: String? = nil) {
            self.operationID = operationID
            self.expectedEpoch = expectedEpoch
            self.sourceMachineID = sourceMachineID
            self.machineID = machineID
            self.runtime = runtime
            self.channel = channel
            self.launcher = launcher
            self.model = model
            self.effort = effort
            self.permissionMode = permissionMode
        }
        enum CodingKeys: String, CodingKey {
            case runtime, channel, launcher, model, effort
            case operationID = "operation_id"
            case expectedEpoch = "expected_epoch"
            case sourceMachineID = "source_machine_id"
            case machineID = "machine_id"
            case permissionMode = "permission_mode"
        }
    }

    struct ConversationSwitchReceipt: Decodable, Sendable {
        var operationID: String
        var phase: String
        var expectedEpoch: Int?

        enum CodingKeys: String, CodingKey {
            case operationID = "operation_id"
            case phase
            case expectedEpoch = "expected_epoch"
        }
    }
    /// Keeps a pick (launcher, optional model and effort) for one of the assistant's conversations (#5033): its next
    /// messages run on it, on every device, until it is changed or follows the default again (`deleteConversationModel`).
    func putConversationModel(machine: String, conversation: String, body: ConversationModelBody) async throws {
        _ = try await request("PUT",
                              "/api/v1/assistant/conversations/\(HubPath.segment(conversation))/model",
                              body: body)
    }
    /// Pins or unpins a conversation's own model pick (`assistant_model_pick_pin`) without re-sending the model.
    func putConversationModelPin(machine: String, conversation: String, pinned: Bool) async throws {
        _ = try await request("PUT",
                              "/api/v1/assistant/conversations/\(HubPath.segment(conversation))/model",
                              body: ConversationModelPinBody(pinned: pinned, machineID: machine))
    }
    /// The conversation follows Model configuration › Main chat again (DELETE …/conversations/{id}/model, #5033).
    func deleteConversationModel(machine: String, conversation: String) async throws {
        _ = try await request("DELETE", conversationSwitchPath(conversation, suffix: "model"),
                              query: ["machine_id": machine])
    }
    private func conversationSwitchPath(_ conversation: String, suffix: String) -> String {
        "/api/v1/assistant/conversations/\(HubPath.segment(conversation))/\(suffix)"
    }
    /// Reads the current epoch without writing or sending a message to either engine.
    func conversationSwitchState(machine: String, conversation: String) async throws -> ConversationSwitchState {
        try await get(conversationSwitchPath(conversation, suffix: "segments"), query: ["machine_id": machine],
                      as: ConversationSwitchState.self)
    }
    nonisolated enum DirectionClearAnswer: Sendable {
        case receipt(DirectionClearReceipt)
        case refused(DirectionClearRefusal)
    }

    func clearDirection(_ k: SessionKey, request body: DirectionClearRequest) async throws -> DirectionClearAnswer {
        do {
            return .receipt(try await post(conversationSwitchPath(k.sessionID, suffix: "clear"), body: body, timeout: 60))
        } catch let error as APIError where error.status == 409 {
            guard let details = error.details else { throw error }
            return .refused(try JSON.decoder.decode(DirectionClearRefusal.self, from: JSON.encoder.encode(details)))
        }
    }

    /// Reads one operation from the logical conversation's switch ledger.
    func conversationSwitchStatus(machine: String, conversation: String, operationID: String) async throws -> ConversationSwitchReceipt {
        try await get(conversationSwitchPath(conversation, suffix: "switch/\(operationID)"),
                      query: ["machine_id": machine], as: ConversationSwitchReceipt.self)
    }

    /// Submits the explicit operation prepared from `conversationSwitchState`; the response may only acknowledge staging.
    func switchConversation(machine: String, conversation: String, request body: ConversationSwitchRequest) async throws -> ConversationSwitchReceipt {
        try await post(conversationSwitchPath(conversation, suffix: "switch"), body: body, timeout: 60,
                       as: ConversationSwitchReceipt.self)
    }
    /// Response from `POST /api/v1/assistant/conversations/{id}/relays/deliver` (`assistantwire.RelaysDeliverReply`).
    /// `queuedCount` counts kept relays admitted for delivery, not completed turns.
    nonisolated struct RelaysDeliverReply: Decodable, Equatable, Sendable {
        var queuedCount: Int

        enum CodingKeys: String, CodingKey {
            case queuedCount = "queued_count"
        }
    }

    /// Promotes kept quiet or deferred relays in an assistant conversation to delivery (`POST …/relays/deliver`).
    func deliverQueuedRelays(_ conversationID: String) async throws -> RelaysDeliverReply {
        let reply: RelaysDeliverReply = try await post(
            "/api/v1/assistant/conversations/\(Self.enc(conversationID))/relays/deliver",
            timeout: 30,
            as: RelaysDeliverReply.self
        )
        guard reply.queuedCount >= 0 else {
            throw APIError(status: 500, message: String(localized: "Couldn't queue messages for delivery. Try again. [Queue Strip]"))
        }
        return reply
    }

    struct AssistantState: Codable, Equatable, Sendable {
        /// The same optional payload on the main-space snapshot and sidebar-only settings pushes (#26180).
        /// A malformed total must not drop the rest of the snapshot or an unrelated event with a sidebar key.
        struct Sidebar: Codable, Equatable, Sendable {
            let unarchivedChatCount: Int?

            enum CodingKeys: String, CodingKey {
                case unarchivedChatCount = "unarchived_chat_count"
            }

            init(from decoder: Decoder) throws {
                let fields = try? decoder.container(keyedBy: CodingKeys.self)
                let count = try? fields?.decode(Int.self, forKey: .unarchivedChatCount)
                unarchivedChatCount = count.flatMap { $0 >= 0 ? $0 : nil }
            }
        }

        var sidebar: Sidebar?

        /// One ordinary pinned conversation entry from `GET /api/v1/assistant` (#31269).
        struct ConversationPin: Codable, Hashable, Equatable, Sendable {
            var conversationId: String
            var machineId: String

            init(conversationId: String, machineId: String = "") {
                self.conversationId = conversationId
                self.machineId = machineId
            }

            enum CodingKeys: String, CodingKey {
                case conversationId = "conversation_id"
                case machineId = "machine_id"
            }

            init(from decoder: Decoder) throws {
                let c = try decoder.container(keyedBy: CodingKeys.self)
                conversationId = try c.decode(String.self, forKey: .conversationId)
                machineId = (try c.decodeIfPresent(String.self, forKey: .machineId)) ?? ""
            }
        }

        var machineID: String
        var launcher: String
        var cwd: String
        var conversations: [Session]
        /// What the assistant is told about the user (Settings › Assistant › About Me).
        var notes: String?
        var timezone: String?
        /// The user picked `timezone` by hand (#1855, Android's Time zone without Match phone): devices then leave it. nil
        /// from a hub that was never told, or one without picking.
        var timezonePicked: Bool?
        /// The main conversation's session id (the Persona tab opens it); nil until there is one.
        var main: String?
        /// The computer the hub actually routes the main conversation to. It can differ from `machine_id`, which is
        /// only the default for new work; older hubs omit it and use `machine_id`.
        var mainMachineID: String?
        /// Notify Main-Chat Tasks Only in the Main Chat (#1731): tasks the main conversation starts are quiet (`TodoItem.quiet`). The
        /// value in effect (on by default); nil from a hub without the setting, which hides the switch.
        var mainTasksQuiet: Bool?
        /// Fold Background Rounds (docs/apple/ios.md "Background rounds"): the main conversation folds rounds another
        /// conversation, a scheduled task or a follow-up started into one line. The value in effect; nil from a hub
        /// without the setting, which hides the switch and folds as if on (`backgroundFolded`).
        var mainBackgroundFolded: Bool?
        var foldRoutineRelayReplies: Bool?
        /// Background activity moved to Notifications; nil (off) from older hubs.
        var mainBackgroundToNotifications: Bool?
        /// Show Scheduled Task Chats in the sidebar's Recent (#8324): the chats a scheduled task or the background
        /// supervisor started are listed there too. The value in effect, one for all of the user's devices; nil from a
        /// hub without the setting, which hides the switch and keeps them out of Recent, as before.
        var recentTaskChats: Bool?
        /// The user's own order of the Assistant's conversations (#12017, #23285; `ConversationOrder`): ids, the named ones
        /// first in this order. nil (empty: the hub leaves it out) is activity time, as from a hub without it.
        var conversationOrder: [String]?
        /// The role a meeting recording starts with (#2981, docs/assistant/meeting-minutes.md「Attendance fields」): `off`,
        /// `listener` or `participant`; nil from a hub without attending.
        var meetingAttendanceDefault: String?
        /// The side conversations that lead a direction of the owner's work (docs/assistant/unified-entry.md "Leader
        /// conversations"), in the hub's order; nil when there are none or from an older hub. The sidebar shows them as
        /// the Directions group, under the names `assistantLeaders()` gives.
        var leaders: [String]?
        /// The Main Chat Supervises Its Own Tasks (#4927, docs/assistant/unified-entry.md "Background supervisor"): the
        /// value in effect. Off (the default) means the built-in background supervisor follows up the tasks no leader
        /// supervises; nil from a hub without the background supervisor, which hides the switch.
        var mainSupervisesOwnTasks: Bool?
        /// Opt-in routine supervision digest and its minute windows (#24025); nil from an older hub.
        var supervisionDigestEnabled: Bool?
        var supervisionBatchMinutes: Int?
        var supervisionTodoIntervalMinutes: Int?
        var supervisionDedupWindowMinutes: Int?
        /// Opt-in: non-forbidden command watches need no reviewer/owner card; nil from an older hub.
        var parkWatchAutoApprove: Bool?
        /// Suggest the next message after replies in open chats (#4696). Off by default; nil from a hub without the
        /// setting, which hides the switch.
        var nextSuggestions: Bool?
        /// Organize knowledge points by topic (#3783, docs/assistant/knowledge.md "Topics"): on by default, so nil reads as on.
        var kbTopics: Bool?
        /// The background supervisor's session id once the hub has made it (read-only); nil until then and from an
        /// older hub.
        var backgroundSupervisor: String?
        /// Hub transcription (#3862 phase 5, docs/assistant/meeting-minutes.md「Choosing the mode」), all nil from a hub
        /// without `meeting_transcription`: the mode a meeting starts with (`device` until changed, or `hub`), the names
        /// and words the transcription should spell right (at most 200 of at most 40 characters), which contribution
        /// transcribes (`""` the built-in voice extension's, else `<extension id>/<contribution id>`), and whether it
        /// can now (read-only).
        var meetingTranscriptionDefault: String?
        var meetingGlossary: [String]?
        var meetingTranscriptionExtension: String?
        var meetingTranscriptionReady: Bool?
        /// Hub dictation (#18439, docs/protocol/protocol.md "Dictation"), all nil from a hub without it: where the
        /// composer's mic transcribes (`auto`, `hub` or `device`), which contribution (`""` follows the meetings'), and
        /// whether it can now (read-only). The mic streams to `GET /api/v1/assistant/dictation` only while not `device`
        /// and ready (`HubDictationWire.available`), else it stays on the device.
        var dictationTranscriptionMode: String?
        var dictationTranscriptionExtension: String?
        var dictationTranscriptionReady: Bool?
        /// The manager that answered (its identity, the default's included): what a write that must name its manager
        /// names (the session-name settings, #7005). nil from an older hub.
        var manager: String?
        /// The permission for new non-guest conversations without an explicit mode; existing conversations keep theirs.
        var defaultPermissionMode: String?
        /// Unified global permission tier (`"default"`, `"acceptEdits"`, `"auto"`, `"bypassPermissions"`); nil from an older manager.
        var permissionTier: String?
        /// Whether the manager has an explicitly persisted unified permission tier; nil from older 3-tier or legacy managers.
        var permissionTierExplicit: Bool?
        /// Canonical global permission tiers advertised by the manager; nil from older 3-tier or intermediate 4-tier managers.
        var permissionTiers: [String]?
        /// Opt-in plain-language AI explanations for hard-to-summarize approval requests; nil from an older manager.
        var approvalPlainExplain: Bool?
        /// Whether Tier 1 internal reversible settings auto-approve; nil from an older manager.
        var autoApproveReversibleSettings: Bool?
        // Settings › Assistant Profile › Agent Follow-Up (#7005; the web's Settings › Assistant, "Starting tasks" and
        // "Agent follow-up"): each the value in effect, nil from a hub without it, which hides its row.
        /// Start what the owner asked for in a chat right away (#2559). On by default.
        var startRequestedTasks: Bool?
        /// `prefer-existing` (the default) or `prefer-new`: the workspace a dispatched task prefers.
        var taskWorkspacePreference: String?
        /// `immediate` (the default), `deferred` or `none`: when an Agent reply to a supervised task wakes the owner.
        var agentReplyWakeDefault: String?
        /// Every Agent Persona starts gets a quiet, supervised task (#3617). Off by default.
        var agentTasks: Bool?
        /// Opt-in durable wait_until tool for supervised execution Agents. nil from an older hub hides the switch.
        var waitUntil: Bool?
        /// Close an Agent's terminal tab when its session ends (#10355). Off by default.
        var closeEndedTerminals: Bool?
        var herdrTerminalReclaim: Bool?
        var herdrTerminalGraceMinutes: Int?
        /// Hours an idle Agent Persona started runs before it is stopped, its terminal kept (#4754): 0 is never, at
        /// most 8760; 12 by default.
        var idleCloseHours: Int?
        /// Days a closed session with no open task stays listed before it archives itself (#3618): 0 is never, at most
        /// 3650; 3 by default.
        var archiveClosedDays: Int?
        /// Fix unhelpful session names (#4965). On by default; with the two below.
        var agentAutoNaming: Bool?
        /// Successful automatic renames per session, 1–1000; 1 by default.
        var agentAutoNamingMax: Int?
        /// Hours between regular name updates after new output, 1–8760; 0 (the default) is off.
        var agentAutoNamingIntervalHours: Int?
        var ownerReplyApproval: Bool?
        var persistentOwnerActionCards: Bool?
        var ownerReplyApprovalPhrases: [String]?
        /// Let Persona make dashboards (#15017): the conversations may draft pages the owner keeps. Off by default; an
        /// absent field (a hub without Dashboards, or one that never had it on) is off. The switch is shown by the hub's
        /// `assistant_pages` feature, not by this field.
        var dashboards: Bool?
        /// Consolidate durable preferences and explicit corrections from the idle main chat into dreaming.md (#18472).
        /// Off by default; nil from a hub without the setting, which hides the switch.
        var memoryDreaming: Bool?
        /// Task orchestration policy (#18766): `"guided"` (the default) or `"autonomous"` (#29028). An older hub may still
        /// report the retired `"model_led"`, shown as Guided. nil from a hub without the setting.
        var orchestrationPolicy: String?
        /// `"model_led_retired"` when the hub moved a stored or written `model_led` to `guided` (#29028): the page tells
        /// the owner once. Read-only; nil from an older hub or once the hub restarts.
        var orchestrationPolicyNotice: String?
        /// The three prompt-slimming switches (#29028), each the value in effect: on under Autonomous, otherwise what is
        /// saved. nil from an older hub, which hides the row.
        var promptRuntimeSlim: Bool?
        var promptContextDedup: Bool?
        var promptWorkerSlim: Bool?
        /// Experimental Agents Highlights tab switch (#18803, #18885); off by default, nil from an older hub.
        var agentsHighlights: Bool?
        /// The manager's feature channel and per-feature decisions (`feature_channels` projection, docs/architecture/feature-channels.md);
        /// all nil from an older hub that omits them.
        var featureChannel: String?
        var featureDecisions: [FeatureDecision]?
        var featureChannelChanges: [String: FeatureChannelChange]?
        /// Experimental worktree build cache switch (#26264, #26378); off by default, nil from an older hub.
        var worktreeBuildCache: Bool?
        /// Collaboration roles are off by default. An older hub omits the field.
        var collaborationRoles: Bool?
        /// Follow-ups in Assistant and Agents. An older hub omits this setting and receives no steer field.
        var interjectBackground: Bool?
        /// Visual card presentation density (`"auto"`, `"compact"`, or `"text_only"`).
        var visualAnswersDensity: String?
        /// Phase 1 borderless HTML container + semantic theme token injection Lab switch.
        var intelligentUIV1: Bool?
        /// Hand off conversations following the defaults when defaults move to another kind of agent (`model-switch-all`).
        /// nil from an older hub that does not expose the setting.
        var followDefaultsAcrossAgents: Bool?
        /// Ordinary pinned conversations for this manager (#31269), newest-pinned-first.
        /// Read-only projection; missing or null decodes as `[]` for older hubs and cached snapshots.
        @DefaultEmptyPins var pinnedConversations: [ConversationPin] = []
        /// Whether this hub and manager support ordinary conversation pins (#31269).
        /// Missing or null decodes as `false`; clients gate pin UI and writes strictly on `true`.
        @DefaultFalse var conversationPinsSupported: Bool = false
        /// Whether ordinary conversation pins and direction supervision are orthogonal (#32533):
        /// conversation-backed direction leads can be pinned/unpinned independently without ending supervision.
        /// Missing or null decodes as `false`; clients gate the 2-section orthogonal UI strictly on `true`.
        @DefaultFalse var conversationPinsOrthogonal: Bool = false
        /// The sidebar's groups of chats in the owner's order (#25940), each a tag and its color; `[]` is a saved choice of
        /// none. Nil while none was ever saved and from an older hub: All chats' filter entries stand in
        /// (`ConversationGroups.groups`).
        @OddIsNil var conversationGroups: [ConversationGroup]?
        /// Whether this hub and manager take group edits checked against the list acted on. Missing or null decodes as
        /// `false`: the groups are drawn and not edited.
        @DefaultFalse var conversationGroupsConditional: Bool = false
        /// All chats' tag filter entries the owner chose, in order (#12018). Nil while they are automatic (every tag in
        /// use) and from an older hub.
        @OddIsNil var conversationTagFilters: [String]?
        var agentCardSupervision: String?
        var agentCardsToOwner: Bool?
        enum CodingKeys: String, CodingKey {
            case launcher, cwd, conversations, timezone, main, leaders, manager, dashboards, sidebar
            case defaultPermissionMode = "default_permission_mode"
            case permissionTier = "permission_tier"
            case permissionTierExplicit = "permission_tier_explicit"
            case permissionTiers = "permission_tiers"
            case approvalPlainExplain = "approval_plain_explain"
            case autoApproveReversibleSettings = "auto_approve_reversible_settings"
            case agentCardSupervision = "agent_card_supervision"
            case agentCardsToOwner = "agent_cards_to_owner"
            case machineID = "machine_id", mainMachineID = "main_machine_id", notes = "notes_effective", mainTasksQuiet = "main_tasks_quiet"
            case foldRoutineRelayReplies = "fold_routine_relay_replies"
            case mainBackgroundFolded = "main_background_folded", recentTaskChats = "recent_task_chats"
            case mainBackgroundToNotifications = "main_background_to_notifications"
            case conversationOrder = "conversation_order"
            case meetingAttendanceDefault = "meeting_attendance_default", timezonePicked = "timezone_picked"
            case mainSupervisesOwnTasks = "main_supervises_own_tasks", backgroundSupervisor = "background_supervisor"
            case supervisionDigestEnabled = "supervision_digest_enabled", supervisionBatchMinutes = "supervision_batch_minutes"
            case supervisionTodoIntervalMinutes = "supervision_todo_interval_minutes", supervisionDedupWindowMinutes = "supervision_dedup_window_minutes"
            case parkWatchAutoApprove = "park_watch_auto_approve"
            case meetingTranscriptionDefault = "meeting_transcription_default", meetingGlossary = "meeting_glossary"
            case meetingTranscriptionExtension = "meeting_transcription_extension"
            case meetingTranscriptionReady = "meeting_transcription_ready"
            case dictationTranscriptionMode = "dictation_transcription_mode"
            case dictationTranscriptionExtension = "dictation_transcription_extension"
            case dictationTranscriptionReady = "dictation_transcription_ready"
            case nextSuggestions = "next_suggestions", kbTopics = "kb_topics"
            case startRequestedTasks = "start_requested_tasks", taskWorkspacePreference = "task_workspace_preference", agentReplyWakeDefault = "agent_reply_wake_default"
            case agentTasks = "agent_tasks", idleCloseHours = "idle_close_hours", archiveClosedDays = "archive_closed_days"
            case waitUntil = "wait_until"
            case closeEndedTerminals = "close_ended_terminals"
            case herdrTerminalReclaim = "herdr_terminal_reclaim"
            case herdrTerminalGraceMinutes = "herdr_terminal_grace_minutes"
            case agentAutoNaming = "agent_auto_naming", agentAutoNamingMax = "agent_auto_naming_max"
            case agentAutoNamingIntervalHours = "agent_auto_naming_interval_hours"
            case ownerReplyApproval = "owner_reply_approval", persistentOwnerActionCards = "persistent_owner_action_cards"
            case ownerReplyApprovalPhrases = "owner_reply_approval_phrases"
            case memoryDreaming = "memory_dreaming"
            case orchestrationPolicy = "orchestration_policy"
            case orchestrationPolicyNotice = "orchestration_policy_notice"
            case promptRuntimeSlim = "prompt_runtime_slim", promptContextDedup = "prompt_context_dedup"
            case promptWorkerSlim = "prompt_worker_slim"
            case agentsHighlights = "agents_highlights"
            case featureChannel = "feature_channel"
            case featureDecisions = "features"
            case featureChannelChanges = "feature_channel_changes"
            case worktreeBuildCache = "worktree_build_cache"
            case collaborationRoles = "collaboration_roles"
            case interjectBackground = "interject_background"
            case visualAnswersDensity = "visual_answers_density"
            case intelligentUIV1 = "intelligent_ui_v1"
            case followDefaultsAcrossAgents = "follow_defaults_across_agents"
            case pinnedConversations = "pinned_conversations"
            case conversationPinsSupported = "conversation_pins_supported"
            case conversationPinsOrthogonal = "conversation_pins_orthogonal"
            case conversationGroups = "conversation_groups"
            case conversationGroupsConditional = "conversation_groups_conditional"
            case conversationTagFilters = "conversation_tag_filters"
        }

        /// Neither the live total nor the pin and group capabilities are confirmed by a disk snapshot after a restart or
        /// downgrade.
        func strippingLiveFields() -> AssistantState {
            var copy = self
            copy.sidebar = nil
            copy.conversationPinsSupported = false
            copy.conversationPinsOrthogonal = false
            copy.conversationGroupsConditional = false
            return copy
        }

        /// Whether conversation `id` is the built-in background supervisor (#5083): listed with the scheduled tasks'
        /// conversations, never archived, ended or made a direction. Never the main conversation, as on the hub.
        func isBackgroundSupervisor(_ id: String) -> Bool {
            !id.isEmpty && id == backgroundSupervisor && id != main
        }

        /// Whether the main conversation folds its background rounds: on unless the hub says off (an older hub omits it).
        var backgroundFolded: Bool { mainBackgroundFolded ?? true }

        /// The manager's decision for feature `id`; nil from an older hub or a feature it does not list.
        func featureDecision(_ id: String) -> FeatureDecision? {
            featureDecisions?.first { $0.id == id }
        }

        /// The confirmed main conversation on its actual computer, not merely the default computer for new work.
        func mainKey(group: String = "") -> SessionKey? {
            guard let main, !main.isEmpty else { return nil }
            let route = mainMachineID?.isEmpty == false ? mainMachineID : nil
            return SessionKey(group: group, machineID: route ?? machineID, sessionID: main)
        }
    }
    /// Decoded off the main actor: it holds every conversation, and the app reads it again each time it comes back to
    /// the front (#8324).
    func assistant(includingDeleted: Bool = false) async throws -> AssistantState {
        var state = owned(try await getDecodedOffMain("/api/v1/assistant", as: AssistantState.self))
        if !includingDeleted { state.conversations.removeAll { $0.deleted == true } }
        return state
    }
    /// A reconnect only needs the total. Skip decoding and stamping every conversation again.
    struct AssistantSidebarSnapshot: Decodable, Sendable {
        var manager: String?
        var sidebar: AssistantState.Sidebar?
    }

    func assistantSidebar() async throws -> AssistantSidebarSnapshot {
        try await getDecodedOffMain("/api/v1/assistant")
    }

    /// A direction as `GET /api/v1/assistant/leaders` lists it (#3519, #3695, #8236): its opaque direction id and
    /// display name. Conversation-backed directions use their leader conversation's id; outside ones have no Persona
    /// conversation and may carry a complete coding-Agent target used only for navigation.
    struct LeaderInfo: Codable, Sendable, Equatable {
        var id: String
        var name: String?
        var ended: Bool?
        var external: Bool?
        var machineID: String?
        var sessionID: String?
        var notes: String?
        var notesAt: String?

        init(id: String, name: String? = nil, ended: Bool? = nil, external: Bool? = nil,
             machineID: String? = nil, sessionID: String? = nil, notes: String? = nil, notesAt: String? = nil) {
            self.id = id
            self.name = name
            self.ended = ended
            self.external = external
            self.machineID = machineID
            self.sessionID = sessionID
            self.notes = notes
            self.notesAt = notesAt
        }

        init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            id = try c.decode(String.self, forKey: .id)
            name = try c.decodeIfPresent(String.self, forKey: .name)
            ended = try c.decodeIfPresent(Bool.self, forKey: .ended)
            external = (try? c.decodeIfPresent(Bool.self, forKey: .external)) ?? nil
            machineID = (try? c.decodeIfPresent(String.self, forKey: .machineID)) ?? nil
            sessionID = (try? c.decodeIfPresent(String.self, forKey: .sessionID)) ?? nil
            notes = (try? c.decodeIfPresent(String.self, forKey: .notes)) ?? nil
            let rawNotesAt: String? = (try? c.decodeIfPresent(String.self, forKey: .notesAt)) ?? nil
            notesAt = rawNotesAt?.isEmpty == false ? rawNotesAt : nil
        }

        private enum CodingKeys: String, CodingKey {
            case id, name, ended, external, notes
            case machineID = "machine_id", sessionID = "session_id", notesAt = "notes_at"
        }
    }
    /// Receipt returned by `POST` and `DELETE /api/v1/assistant/conversations/{id}/pin` (#31269).
    struct ConversationPinReceipt: Decodable, Equatable, Sendable {
        var conversationId: String
        var pinned: Bool
        var changed: Bool

        enum CodingKeys: String, CodingKey {
            case conversationId = "conversation_id"
            case pinned, changed
        }
    }

    /// Receipt returned by `POST /api/v1/assistant/directions/{id}/end-and-pin` (#31269).
    struct EndAndPinReceipt: Decodable, Equatable, Sendable {
        var conversationId: String
        var ended: Bool
        var pinned: Bool
        var changed: Bool

        enum CodingKeys: String, CodingKey {
            case conversationId = "conversation_id"
            case ended, pinned, changed
        }
    }

    /// Receipt returned by `PUT /api/v1/assistant/conversations/{id}/group` and `PUT /api/v1/assistant/conversation-groups` (#25940, #45539).
    struct ConversationGroupAnswer: Decodable, Equatable, Sendable {
        var ok: Bool
        var changed: Bool
    }

    private struct ConversationGroupMoveBody: Encodable {
        var group: String
        var color: String?
        var expectedConversationGroups: [ConversationGroup]

        enum CodingKeys: String, CodingKey {
            case group, color
            case expectedConversationGroups = "expected_conversation_groups"
        }
    }

    /// Moves a conversation into `group` (empty string removes it from its current sidebar group) with CAS
    /// `expected_conversation_groups` (`PUT /api/v1/assistant/conversations/{id}/group`, #25940, #45539).
    /// Moving a pinned chat atomically unpins and groups it on the hub while preserving resident leader status.
    @discardableResult
    func moveConversationToGroup(
        _ id: String,
        group: String,
        color: String? = nil,
        expected: [ConversationGroup],
        opID: UUID? = nil
    ) async throws -> ConversationGroupAnswer {
        let body = ConversationGroupMoveBody(group: group, color: color, expectedConversationGroups: expected)
        return try await put("/api/v1/assistant/conversations/\(TodosLogic.pathComponent(id))/group", body: body, opID: opID)
    }

    /// Pins an ordinary conversation for navigation (`POST /api/v1/assistant/conversations/{id}/pin`, #31269).
    @discardableResult
    func pinConversation(_ id: String) async throws -> ConversationPinReceipt {
        try await post("/api/v1/assistant/conversations/\(TodosLogic.pathComponent(id))/pin", omitEmptyBody: true)
    }

    /// Removes an ordinary conversation pin (`DELETE /api/v1/assistant/conversations/{id}/pin`, #31269).
    @discardableResult
    func unpinConversation(_ id: String) async throws -> ConversationPinReceipt {
        try await delete("/api/v1/assistant/conversations/\(TodosLogic.pathComponent(id))/pin")
    }

    /// Ends a conversation-backed direction and keeps it as an ordinary pin atomically
    /// (`POST /api/v1/assistant/directions/{id}/end-and-pin`, #31269). Never falls back to legacy `/end`.
    @discardableResult
    func endDirectionAndPin(_ id: String) async throws -> EndAndPinReceipt {
        try await post("/api/v1/assistant/directions/\(TodosLogic.pathComponent(id))/end-and-pin", omitEmptyBody: true)
    }

    /// Makes a conversation a direction (#4331, `POST /api/v1/assistant/directions/{id}/make`): its work is led from
    /// there from now on.
    func makeDirection(_ id: String) async throws {
        _ = try await request("POST", "/api/v1/assistant/directions/\(id)/make", body: [String: String]())
    }
    /// Ends a direction (#4331, `POST /api/v1/assistant/directions/{id}/end`): its open tasks go to the main chat's supervision.
    func endDirection(_ id: String) async throws {
        _ = try await request("POST", "/api/v1/assistant/directions/\(id)/end")
    }
    /// The directions as `GET /api/v1/assistant/leaders` lists them: current ones only (#4331).
    func leaders() async throws -> [LeaderInfo] {
        struct Body: Decodable { var leaders: [LeaderInfo]? }
        let body = try await get("/api/v1/assistant/leaders", as: Body.self)
        return body.leaders ?? []
    }
    static func directionNames(_ list: [LeaderInfo]) -> [String: String] {
        var out: [String: String] = [:]
        for l in list where !(l.ended ?? false) && !l.id.isEmpty {
            if let name = l.name?.trimmingCharacters(in: .whitespacesAndNewlines), !name.isEmpty { out[l.id] = name }
        }
        return out
    }

    /// The flat endpoint's outside-direction fallback, keyed by direction id and current rows only. Tree counts and
    /// running state deliberately do not exist here; the row gets those only from the direction tree.
    static func outsideDirections(_ list: [LeaderInfo]) -> [String: DirectionTree.Direction] {
        var out: [String: DirectionTree.Direction] = [:]
        for l in list where !(l.ended ?? false) && l.external == true && !l.id.isEmpty {
            out[l.id] = DirectionTree.Direction(
                id: l.id, name: l.name ?? "", external: true, machineID: l.machineID, sessionID: l.sessionID)
        }
        return out
    }
    /// Nil from a hub before the direction tree (404). Opt-in clients can display work under ordinary conversations.
    func directionsTree(conversationHomes: Bool = false) async throws -> DirectionTree? {
        let query = conversationHomes ? ["conversation_homes": "1"] : [:]
        do {
            return try await getDecodedOffMain("/api/v1/assistant/directions/tree", query: query, as: DirectionTree.self)
        } catch let e as APIError where e.status == 404 {
            return nil
        }
    }
    /// `st` with its conversations stamped with the manager this client named: the hub relays another manager's answer as
    /// it came, without the `manager` its own lists put on each session. Nothing named: the default's, left as they came.
    private func owned(_ st: AssistantState) -> AssistantState {
        var st = st
        st.conversations = st.conversations.map { owned($0) }
        return st
    }
    private func owned(_ s: Session) -> Session {
        guard s.manager == nil, let m = managerID ?? shownManager else { return s }
        var s = s
        s.manager = m
        return s
    }
    /// The health space's conversations (docs/assistant/health.md): `GET /api/v1/assistant?space=health`, the same body with the
    /// health directory as `cwd`. The plain list never holds them.
    func healthConversations() async throws -> [Session] {
        let st = try await get("/api/v1/assistant", query: ["space": Session.healthSpace], as: AssistantState.self)
        return st.conversations.filter { $0.deleted != true }.map { s in
            var s = s
            if s.machineID.isEmpty { s.machineID = st.machineID }
            if s.assistantSpace == nil { s.assistantSpace = Session.healthSpace }
            return stamp(s)
        }
    }
    struct AssistantConfigBody: Encodable {
        var machineID: String?
        var launcher: String?
        var timezone: String?
        var notes: String?
        var mainTasksQuiet: Bool?
        var mainBackgroundFolded: Bool?
        var foldRoutineRelayReplies: Bool?
        var recentTaskChats: Bool?
        /// The whole conversation order (#23285): `[]` goes back to activity time; nil leaves it as it is.
        var conversationOrder: [String]?
        /// The whole pinned-direction order (#26887): nil leaves it as it is.
        var leaderOrder: [String]?
        var meetingAttendanceDefault: String?
        var mainSupervisesOwnTasks: Bool?
        /// Routine supervision digest switch and minute windows (#24025); nil leaves each unchanged.
        var supervisionDigestEnabled: Bool?
        var supervisionBatchMinutes: Int?
        var supervisionTodoIntervalMinutes: Int?
        var supervisionDedupWindowMinutes: Int?
        var parkWatchAutoApprove: Bool?
        /// Hub transcription's settings (phase 5); `[]` clears the glossary. `meeting_transcription_ready` is read-only.
        var meetingTranscriptionDefault: String?
        var meetingGlossary: [String]?
        var meetingTranscriptionExtension: String?
        var defaultPermissionMode: String?
        /// Unified global permission tier (`"default"`, `"acceptEdits"`, `"auto"`, `"bypassPermissions"`).
        /// Escalating to `"bypassPermissions"` requires `confirmAutonomous = true`.
        var permissionTier: String?
        /// Opt-in plain-language AI explanations for approval cards.
        var approvalPlainExplain: Bool?
        var nextSuggestions: Bool?
        var startRequestedTasks: Bool?
        var taskWorkspacePreference: String?
        var agentReplyWakeDefault: String?
        var agentTasks: Bool?
        /// Opt-in durable wait_until tool for supervised execution Agents. nil from an older hub hides the switch.
        var waitUntil: Bool?
        var closeEndedTerminals: Bool?
        var herdrTerminalReclaim: Bool?
        var herdrTerminalGraceMinutes: Int?
        var idleCloseHours: Int?
        var archiveClosedDays: Int?
        var agentAutoNaming: Bool?
        var agentAutoNamingMax: Int?
        var agentAutoNamingIntervalHours: Int?
        var kbTopics: Bool?
        var ownerReplyApproval: Bool?
        var persistentOwnerActionCards: Bool?
        var ownerReplyApprovalPhrases: [String]?
        /// Dashboards (#15017): `{"dashboards": true}` turns them on.
        var dashboards: Bool?
        /// Consolidate durable preferences into memory (#18472).
        var memoryDreaming: Bool?
        /// Task orchestration policy (`"guided"` / `"autonomous"`, #18766, #29028).
        var orchestrationPolicy: String?
        /// The owner's confirmation for `"autonomous"`: the hub refuses that tier without `true`; nil is never sent.
        var confirmAutonomous: Bool?
        /// The prompt-slimming switches (#29028); each saves only its own value.
        var promptRuntimeSlim: Bool?
        var promptContextDedup: Bool?
        var promptWorkerSlim: Bool?
        /// Experimental Agents Highlights Labs switch with optimistic lock (#18803, #18885).
        var agentsHighlights: Bool?
        var expectedAgentsHighlights: Bool?
        /// Experimental worktree build cache Labs switch with optimistic lock (#26264, #26378).
        var worktreeBuildCache: Bool?
        var expectedWorktreeBuildCache: Bool?
        var collaborationRoles: Bool?
        var expectedCollaborationRoles: Bool?
        /// Follow-ups in Assistant and Agents. False queues by default, true requests immediate delivery.
        var interjectBackground: Bool?
        /// Visual card presentation density (`"auto"`, `"compact"`, or `"text_only"`).
        var visualAnswersDensity: String?
        /// Phase 1 borderless HTML container + semantic theme token injection Lab switch.
        var intelligentUIV1: Bool?
        var expectedIntelligentUIV1: Bool?
        /// The channel to move to, against the one last read; a choice per feature (nil returns it to its default),
        /// against the stored choice (nil being none). Sent only to a hub that names `feature_channels`.
        var featureChannel: String?
        var expectedFeatureChannel: String?
        var featureOverrides: [String: Bool?]?
        var expectedFeatureOverrides: [String: Bool?]?
        /// Hand off conversations following the defaults when defaults move to another kind of agent (`model-switch-all`).
        var followDefaultsAcrossAgents: Bool?
        var agentCardSupervision: String?
        var agentCardsToOwner: Bool?
        enum CodingKeys: String, CodingKey {
            case launcher, timezone, notes, dashboards
            case machineID = "machine_id", mainTasksQuiet = "main_tasks_quiet", meetingAttendanceDefault = "meeting_attendance_default"
            case foldRoutineRelayReplies = "fold_routine_relay_replies"
            case mainBackgroundFolded = "main_background_folded", mainSupervisesOwnTasks = "main_supervises_own_tasks"
            case supervisionDigestEnabled = "supervision_digest_enabled", supervisionBatchMinutes = "supervision_batch_minutes"
            case supervisionTodoIntervalMinutes = "supervision_todo_interval_minutes", supervisionDedupWindowMinutes = "supervision_dedup_window_minutes"
            case parkWatchAutoApprove = "park_watch_auto_approve"
            case recentTaskChats = "recent_task_chats", conversationOrder = "conversation_order", leaderOrder = "leader_order"
            case meetingTranscriptionDefault = "meeting_transcription_default", meetingGlossary = "meeting_glossary"
            case meetingTranscriptionExtension = "meeting_transcription_extension"
            case defaultPermissionMode = "default_permission_mode"
            case permissionTier = "permission_tier"
            case approvalPlainExplain = "approval_plain_explain"
            case agentCardSupervision = "agent_card_supervision"
            case agentCardsToOwner = "agent_cards_to_owner"
            case nextSuggestions = "next_suggestions", kbTopics = "kb_topics"
            case startRequestedTasks = "start_requested_tasks", taskWorkspacePreference = "task_workspace_preference", agentReplyWakeDefault = "agent_reply_wake_default"
            case agentTasks = "agent_tasks", idleCloseHours = "idle_close_hours", archiveClosedDays = "archive_closed_days"
            case waitUntil = "wait_until"
            case closeEndedTerminals = "close_ended_terminals"
            case herdrTerminalReclaim = "herdr_terminal_reclaim"
            case herdrTerminalGraceMinutes = "herdr_terminal_grace_minutes"
            case agentAutoNaming = "agent_auto_naming", agentAutoNamingMax = "agent_auto_naming_max"
            case agentAutoNamingIntervalHours = "agent_auto_naming_interval_hours"
            case ownerReplyApproval = "owner_reply_approval", persistentOwnerActionCards = "persistent_owner_action_cards"
            case ownerReplyApprovalPhrases = "owner_reply_approval_phrases"
            case memoryDreaming = "memory_dreaming"
            case orchestrationPolicy = "orchestration_policy", confirmAutonomous = "confirm_autonomous"
            case promptRuntimeSlim = "prompt_runtime_slim", promptContextDedup = "prompt_context_dedup"
            case promptWorkerSlim = "prompt_worker_slim"
            case agentsHighlights = "agents_highlights"
            case expectedAgentsHighlights = "expected_agents_highlights"
            case worktreeBuildCache = "worktree_build_cache"
            case expectedWorktreeBuildCache = "expected_worktree_build_cache"
            case collaborationRoles = "collaboration_roles"
            case expectedCollaborationRoles = "expected_collaboration_roles"
            case interjectBackground = "interject_background"
            case visualAnswersDensity = "visual_answers_density"
            case intelligentUIV1 = "intelligent_ui_v1"
            case expectedIntelligentUIV1 = "expected_intelligent_ui_v1"
            case featureChannel = "feature_channel", expectedFeatureChannel = "expected_feature_channel"
            case featureOverrides = "feature_overrides", expectedFeatureOverrides = "expected_feature_overrides"
            case followDefaultsAcrossAgents = "follow_defaults_across_agents"
        }
    }
    /// Server-ranked Agents Highlights projection (`GET /api/v1/agents/highlights`, #18803, #18885).
    /// Decoded off the main actor; older hubs return 404.
    func agentsHighlights() async throws -> AgentsHighlights {
        try await getDecodedOffMain("/api/v1/agents/highlights", as: AgentsHighlights.self)
    }
    /// A sparse write of the assistant's settings: only the fields set are sent (Agent Follow-Up, #7005).
    func setAssistant(_ body: AssistantConfigBody) async throws -> AssistantState {
        owned(try await put("/api/v1/assistant", body: body))
    }
    func setAssistant(machine: String? = nil, launcher: String? = nil, timezone: String? = nil, notes: String? = nil,
                      mainTasksQuiet: Bool? = nil, mainBackgroundFolded: Bool? = nil,
                      meetingAttendanceDefault: String? = nil, mainSupervisesOwnTasks: Bool? = nil,
                      meetingTranscriptionDefault: String? = nil, meetingGlossary: [String]? = nil,
                      meetingTranscriptionExtension: String? = nil, nextSuggestions: Bool? = nil) async throws -> AssistantState {
        try await setAssistant(
            AssistantConfigBody(machineID: machine, launcher: launcher, timezone: timezone, notes: notes, mainTasksQuiet: mainTasksQuiet,
                                mainBackgroundFolded: mainBackgroundFolded, meetingAttendanceDefault: meetingAttendanceDefault,
                                mainSupervisesOwnTasks: mainSupervisesOwnTasks,
                                meetingTranscriptionDefault: meetingTranscriptionDefault, meetingGlossary: meetingGlossary,
                                meetingTranscriptionExtension: meetingTranscriptionExtension, nextSuggestions: nextSuggestions)
        )
    }
    /// The Chat tab is open: the hub gets a claude process ready so the first message starts at once. With no launcher
    /// chosen the field is omitted and the hub warms its own default (#4200: the client never sends a made-up name).
    /// A hub with `assistant_readiness` answers with the readiness it has (not probed), or none while it works it out.
    @discardableResult
    func warmAssistant(launcher: String?) async throws -> AssistantReadiness? {
        struct Warm: Decodable { var readiness: AssistantReadiness? }
        var body: [String: String] = [:]
        if let launcher, !launcher.isEmpty { body["launcher"] = launcher }
        let data = try await request("POST", "/api/v1/assistant/warm", body: body)
        return (try? JSON.decoder.decode(Warm.self, from: data))?.readiness
    }

    /// What the main conversation still needs (docs/protocol/protocol.md「Main chat readiness」). `probe`: also try one word on it
    /// (costs a little; only for Try a Message and 「我已经在用 Claude Code」). The hub may spend 20 s resolving the turn,
    /// 170 s on the check and another 12 s on the node's self-check, so a probe waits 202 s rather than the ordinary 30 s read budget.
    func assistantReadiness(probe: Bool = false) async throws -> AssistantReadiness {
        try await get("/api/v1/assistant/readiness", query: probe ? ["probe": "1"] : [:], timeout: probe ? 202 : 30)
    }

    /// Later: the checklist stops coming up by itself (the card still shows when the readiness gets worse).
    func dismissAssistantReadiness(_ dismissed: Bool = true) async throws {
        _ = try await request("POST", "/api/v1/assistant/readiness/dismiss", body: ["dismissed": dismissed])
    }
    struct NewConversation: Encodable {
        var prompt: String
        var images: [ImagePayload]?
        var launcher: String?
        /// The model picked under `launcher` (#11472); nil: the launcher's own default. Never sent without a launcher.
        var model: String?
        var permissionMode: String?
        var effort: String?
        var main: Bool?
        /// "health": the conversation opens in the health space (docs/assistant/health.md); never with `main`.
        var space: String?
        var via: MessageVia?
        enum CodingKeys: String, CodingKey { case prompt, images, launcher, model, effort, main, space, via; case permissionMode = "permission_mode" }
    }
    /// `main`: the new conversation becomes the main one. `space`: the space it opens in (nil: the assistant's own).
    /// `launcher` / `model`: the new conversation's pick (`AssistantStarterChoice.request`); a model goes only with its launcher.
    /// `via`: how the app sent the prompt when not typed in the app itself (Siri, the share sheet).
    /// `opID`: the first message's op id (`AssistantStart`, hub feature `assistant_start_ops`): the hub starts it once.
    func startConversation(prompt: String, images: [ImagePayload] = [], launcher: String? = nil, model: String? = nil, permissionMode: String? = nil,
                           effort: String? = nil, main: Bool = false, space: String? = nil, via: MessageVia? = nil, opID: UUID? = nil) async throws -> Session {
        let body = NewConversation(prompt: prompt, images: images.isEmpty ? nil : images,
                                   launcher: launcher, model: launcher == nil ? nil : model, permissionMode: permissionMode, effort: effort,
                                   main: main ? true : nil, space: space, via: via)
        // The health space is the default manager's (docs/assistant/health.md), whichever the Persona page shows.
        let api = space == nil ? self : showing(nil)
        var s = try await api.post("/api/v1/assistant/conversations", body: body, timeout: 110, opID: opID, as: SessionResponse.self).session
        if s.assistantSpace == nil { s.assistantSpace = space }
        return stamp(api.owned(s))
    }
    /// Archives an assistant conversation (out of the sidebar, under Archived) or brings it back.
    func archiveConversation(_ id: String, archived: Bool) async throws {
        try await post("/api/v1/assistant/conversations/\(id)/" + (archived ? "archive" : "unarchive"), body: [String: String]())
    }

    func deleteAssistantConversation(_ key: SessionKey) async throws {
        let path = "/api/v1/assistant/conversations/\(TodosLogic.pathComponent(key.sessionID))"
        let target = ["machine_id": key.machineID]
        let data: Data
        do {
            // The shipped hub reads the JSON body, including when mirroring the manager's acknowledgement.
            data = try await request("DELETE", path, query: target, body: target)
        } catch let error as APIError where error.sessionFailure(for: key) == .deleted {
            return
        }
        struct Response: Decodable { let ok: Bool; let deleted: Bool }
        guard let reply = try? JSON.decoder.decode(Response.self, from: data), reply.ok, reply.deleted else {
            throw RemovalError.unconfirmed
        }
    }
}

/// Decodes an optional/omitted/null `[APIClient.AssistantState.ConversationPin]` as `[]` so legacy hubs and cached
/// Codable snapshots decode without migration (#31269).
@propertyWrapper
nonisolated struct DefaultEmptyPins: Codable, Equatable, Sendable {
    var wrappedValue: [APIClient.AssistantState.ConversationPin]

    init(wrappedValue: [APIClient.AssistantState.ConversationPin] = []) {
        self.wrappedValue = wrappedValue
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.singleValueContainer()
        if c.decodeNil() {
            wrappedValue = []
        } else {
            wrappedValue = try c.decode([APIClient.AssistantState.ConversationPin].self)
        }
    }

    func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()
        try c.encode(wrappedValue)
    }
}

/// One of the sidebar's groups of Persona chats (`conversation_groups`, #25940): the tag its chats carry, and the hub's
/// word for its color, kept as sent. An edit names the exact list it was made on, so a color this app does not know is
/// not changed on the way. An entry without one of the two reads as empty there, and never drops the settings.
nonisolated struct ConversationGroup: Codable, Hashable, Sendable {
    var tag: String
    var color: String

    init(tag: String, color: String) {
        self.tag = tag
        self.color = color
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        tag = (try? c.decode(String.self, forKey: .tag)) ?? ""
        color = (try? c.decode(String.self, forKey: .color)) ?? ""
    }

    static func == (a: Self, b: Self) -> Bool { ExactText(a.tag) == ExactText(b.tag) && a.color == b.color }
    func hash(into hasher: inout Hasher) {
        hasher.combine(ExactText(tag))
        hasher.combine(color)
    }
}

/// A name as the hub and the web compare it, byte by byte. Swift's own `==` takes "é" for "e" and an accent after it, so
/// two tags the hub keeps apart would be one.
nonisolated struct ExactText: Hashable, Sendable {
    private let bytes: [UInt8]
    init(_ text: String) { bytes = Array(text.utf8) }
}

/// A setting that reads as nil when it is missing, null or not what this app expects, so one odd value never drops every
/// other setting with it. Nil is left out when written, so a snapshot tells a saved empty list from none.
@propertyWrapper
nonisolated struct OddIsNil<Value: Codable & Equatable & Sendable>: Codable, Equatable, Sendable {
    var wrappedValue: Value?

    init(wrappedValue: Value? = nil) { self.wrappedValue = wrappedValue }
    init(from decoder: Decoder) throws { wrappedValue = try? decoder.singleValueContainer().decode(Value.self) }
    func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()
        try c.encode(wrappedValue)
    }
}

nonisolated extension KeyedDecodingContainer {
    func decode(_ type: DefaultEmptyPins.Type, forKey key: Key) throws -> DefaultEmptyPins {
        try decodeIfPresent(type, forKey: key) ?? DefaultEmptyPins()
    }

    func decode<Value>(_ type: OddIsNil<Value>.Type, forKey key: Key) throws -> OddIsNil<Value> {
        try decodeIfPresent(type, forKey: key) ?? OddIsNil()
    }
}

nonisolated extension KeyedEncodingContainer {
    mutating func encode<Value>(_ value: OddIsNil<Value>, forKey key: Key) throws {
        try encodeIfPresent(value.wrappedValue, forKey: key)
    }
}
