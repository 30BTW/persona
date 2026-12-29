import Foundation

// MARK: - Centralized PrefKey Registry
//
// Strongly typed `UserDefaults` preference keys shared across Apple targets (`Persona`, `PersonaWatch`,
// `PersonaVision`, `PersonaShare`, and tests). Registering keys here removes duplicate raw string literals,
// centralizes defaults, and enables change-guarded writes via `UserDefaults.setPref(_:for:)` and `@StoredValue(.key)`
// (#48987).

nonisolated extension PrefKey where Value == String {
    // MARK: Inbox
    static let inboxSource = PrefKey("inbox.source", default: "")
    static let inboxKind = PrefKey("inbox.kind", default: "")
    static let inboxFolder = PrefKey("inbox.folder", default: "")
    static let inboxGrouping = PrefKey("inbox.grouping", default: "")
    static let inboxFolds = PrefKey("inbox.folds", default: "")

    // MARK: New Chat
    static let newChatMachine = PrefKey("newChat.machine", default: "")
    static func newChatCwd(machine: String) -> PrefKey<String> { PrefKey("cwd.\(machine)", default: "") }
    static func newChatLauncher(machine: String) -> PrefKey<String> { PrefKey("launcher.\(machine)", default: "") }
    static func newChatMode(machine: String) -> PrefKey<String> { PrefKey("mode.\(machine)", default: "") }
    static func newChatEffort(machine: String) -> PrefKey<String> { PrefKey("effort.\(machine)", default: "") }

    // MARK: Translation
    static let translationTarget = PrefKey("translate.target", default: "zh-Hans")
    static let translationChats = PrefKey("translate.larkChats", default: "")

    // MARK: Terminal
    static let terminalFont = PrefKey("terminalFont", default: "jetbrains")
    static let terminalTheme = PrefKey("terminalTheme.v2", default: "ink")
    static let terminalShortcuts = PrefKey("terminalShortcuts", default: "")
    static let terminalKeys = PrefKey("terminalKeys", default: "esc,tab,ctrlc,shortcuts,paste,pad")
    static let terminalInputMode = PrefKey("terminalInputMode", default: "direct")
    static let terminalSize = PrefKey("terminalSize", default: "phone")

    // MARK: Watch
    static let watchSelectedPersona = PrefKey("persona", default: "")
}

nonisolated extension PrefKey where Value == String? {
    // MARK: New Chat (optional lookup)
    static func newChatCwdOptional(machine: String) -> PrefKey<String?> { PrefKey("cwd.\(machine)") }
    static func newChatLauncherOptional(machine: String) -> PrefKey<String?> { PrefKey("launcher.\(machine)") }

    // MARK: Meeting Attendance
    static let meetingAttendee = PrefKey("recording.meeting.attendee")
    static let meetingAttendeeTitle = PrefKey("recording.meeting.attendeeTitle")

    // MARK: App & Device
    static let legacyAgentSyncRevs = PrefKey("agentSync.revs")
    static let deviceID = PrefKey("deviceID")
    static let legacyDeviceID = PrefKey("auth.deviceID")

    // MARK: Machines, Settings & Messaging
    static func messagingSource(hubKey: String) -> PrefKey<String?> { PrefKey("messagingSource.\(hubKey)") }
    static let clipboardLastMachine = PrefKey("clipboard.lastMachine")
    static let iphoneControlDevice = PrefKey("iphoneControl.device")
    static let iphoneSetupComputer = PrefKey("iphoneSetup.computer")
    static let dictationLanguageChoice = PrefKey("dictation.language")
    static func voiceTimbre(key: String) -> PrefKey<String?> { PrefKey(key) }

    #if DEBUG
    // MARK: Inbox DEBUG launch arguments
    static let debugInboxHistoryFocus = PrefKey("inboxHistoryFocus")
    static let debugOpenInboxRule = PrefKey("openInboxRule")
    static let debugOpenInboxItem = PrefKey("openInboxItem")
    static let debugShowInboxSection = PrefKey("showInboxSection")
    static let debugShowInboxJump = PrefKey("showInboxJump")
    static let debugOpenInboxAsk = PrefKey("openInboxAsk")
    static let debugShowInboxAction = PrefKey("showInboxAction")

    // MARK: New Chat DEBUG launch arguments
    static let debugOpenNewAgentAttachments = PrefKey("openNewAgentAttachments")
    static let debugShowLauncherHelp = PrefKey("showLauncherHelp")
    #endif
}

nonisolated extension PrefKey where Value == Bool {
    // MARK: Translation
    static let translationEnabled = PrefKey("translate.enabled", default: false)
    static let translationMail = PrefKey("translate.mail", default: true)

    // MARK: Split Navigation
    static func splitListClosed(listKey: String) -> PrefKey<Bool> { PrefKey("\(listKey).closed", default: false) }

    // MARK: Recording All-Day Audio Sync
    static let recordingDayAudioUpload = PrefKey("recording.day.audioUpload", default: false)
    static let recordingDayAudioWiFiOnly = PrefKey("recording.day.audioWiFiOnly", default: true)
    static let recordingDayAudioStagingSupported = PrefKey("recording.day.audioStagingSupported", default: false)

    // MARK: Phone Access
    static let phoneAuthHealthAsked = PrefKey("phoneAuth.health.asked", default: false)

    // MARK: Meeting Attendance
    static let meetingOffered = PrefKey("recording.meeting.offered", default: false)
    static let meetingEcho = PrefKey("recording.meeting.echo", default: false)
    static let meetingConversation = PrefKey("recording.meeting.conversation", default: false)
    static let meetingPhotos = PrefKey("recording.meeting.photos", default: false)
    static let meetingLiveView = PrefKey("recording.meeting.liveView", default: false)
    static let meetingHighlights = PrefKey("recording.meeting.highlights", default: false)
    static let meetingNotes = PrefKey("recording.meeting.notes", default: false)
    static let meetingTranscription = PrefKey("recording.meeting.transcription", default: false)
    static let meetingTranscriptionReady = PrefKey("recording.meeting.transcriptionReady", default: false)
    static let meetingTranscriptionWiFiOnly = PrefKey("recording.meeting.transcriptionWiFiOnly", default: false)
    static let meetingTalkPrivacySeen = PrefKey("recording.meeting.talkPrivacySeen", default: false)

    // MARK: Files & Terminal
    static let filesShowHidden = PrefKey("files.showHidden", default: false)
    static let terminalWrap = PrefKey("terminalWrap", default: true)
    static let terminalAutoHideKeys = PrefKey("terminalAutoHideKeys", default: false)
    static let terminalTipsSeen = PrefKey("terminalTipsSeen", default: false)
    static let terminalNativeVT = PrefKey("terminalNativeVT", default: false)

    // MARK: App, Hub & Phone Tools
    static let demoMode = PrefKey("demo.on", default: false)
    static func hubExtensionsAPI(group: String) -> PrefKey<Bool> { PrefKey("hubExtensionsAPI.\(group)", default: false) }
    static let sdkTelemetryEnabled = PrefKey("telemetry.sdk.on", default: false)
    static let phoneHomeAsked = PrefKey("phoneHome.asked", default: false)
    static let pushPermissionAskDismissed = PrefKey("pushAsk.dismissed", default: false)
    static let messagePickIncludeQuestions = PrefKey("pickIncludeQuestions", default: true)

    #if DEBUG
    // MARK: Inbox DEBUG launch arguments
    static let debugShowInboxHistory = PrefKey("showInboxHistory", default: false)
    static let debugShowInboxMutes = PrefKey("showInboxMutes", default: false)
    static let debugShowInboxRules = PrefKey("showInboxRules", default: false)
    static let debugOpenInboxFirst = PrefKey("openInboxFirst", default: false)
    static let debugShowInboxPickedDone = PrefKey("showInboxPickedDone", default: false)
    static let debugShowInboxDue = PrefKey("showInboxDue", default: false)
    static let debugShowInboxMerge = PrefKey("showInboxMerge", default: false)
    static let debugShowInboxTodo = PrefKey("showInboxTodo", default: false)
    static let debugShowInboxDone = PrefKey("showInboxDone", default: false)
    static let debugShowInboxDoneFolded = PrefKey("showInboxDoneFolded", default: false)
    static let debugShowInboxPickGroups = PrefKey("showInboxPickGroups", default: false)

    // MARK: New Chat DEBUG launch arguments
    static let debugOpenLauncherPicker = PrefKey("openLauncherPicker", default: false)
    static let debugShowNewAgentPrompt = PrefKey("showNewAgentPrompt", default: false)

    // MARK: Split Navigation DEBUG launch arguments
    static let debugShowSidebarCollapseOverlay = PrefKey("showSidebarCollapseOverlay", default: false)
    static let debugOpenSidebar = PrefKey("openSidebar", default: false)
    #endif
}

nonisolated extension PrefKey where Value == Double {
    // MARK: Split Navigation
    static func splitListWidth(listKey: String) -> PrefKey<Double> { PrefKey("\(listKey).width", default: 0) }

    // MARK: Watch Sync
    static let watchDayCommandAt = PrefKey("recording.dayCommandAt", default: 0)

    // MARK: Terminal
    static let terminalFontSize = PrefKey("terminalFontSize", default: 15.0)
}

nonisolated extension PrefKey where Value == Bool? {
    // MARK: Voice
    static func voiceSpeaker(key: String) -> PrefKey<Bool?> { PrefKey(key) }
}

nonisolated extension PrefKey where Value == [String] {
    // MARK: Navigation & Watch
    static let shellTabsPins = PrefKey("shell.tabs.pins", default: [])
    static let watchSeenInteractionUIDs = PrefKey("seenInteractionUids", default: [])
}

nonisolated extension PrefKey where Value == [String]? {
    // MARK: Reminders Import
    static let remindersImportLists = PrefKey("reminders.importLists")
}

nonisolated extension PrefKey where Value == [String: String] {
    // MARK: Assistant, Alarms & Model Fallback
    static let assistantManagerPicks = PrefKey("assistant.manager", default: [:])
    static let phoneAlarmsLabels = PrefKey("phoneAlarms.labels", default: [:])
    static let modelFallbackDismissed = PrefKey("modelFallback.dismissed", default: [:])
}

nonisolated extension PrefKey where Value == Int? {
    #if DEBUG
    static let debugShowInboxPicked = PrefKey("showInboxPicked")
    #endif
}

nonisolated extension PrefKey where Value == Double? {
    /// Reads only an actual `Double` stored under `ui.questionCardHeight` so `-ui.questionCardHeight ""` in UI tests
    /// resolves to `nil` rather than `0.0`.
    static let interactionCardHeightShare = PrefKey<Double?>(
        "ui.questionCardHeight",
        default: nil,
        read: { $0.object(forKey: "ui.questionCardHeight") as? Double },
        write: { store, value in
            if let value { store.set(value, forKey: "ui.questionCardHeight") }
            else { store.removeObject(forKey: "ui.questionCardHeight") }
        }
    )

    #if DEBUG
    static let debugInboxJumpWait = PrefKey("inboxJumpWait")
    #endif
}

nonisolated extension PrefKey where Value == MeetingAttendance {
    static let meetingDefaultRole = PrefKey("recording.meeting.defaultRole", default: .off)
}

nonisolated extension PrefKey where Value == MeetingTranscriptionMode {
    static let meetingTranscriptionDefault = PrefKey("recording.meeting.transcriptionDefault", default: .device)
}
