import Foundation
import PersonaWire
import SwiftUI
import Testing
@testable import Persona

@MainActor @Suite(.serialized) struct PhoneChatsTests {
    private func session(
        _ id: String,
        manager: String = "assistant",
        archived: Bool = false,
        tags: [String]? = nil,
        state: String = "idle",
        listedInAgents: Bool = false
    ) throws -> Session {
        let tagsField: String
        if let tags {
            let encoded = try String(decoding: JSONSerialization.data(withJSONObject: tags), as: UTF8.self)
            tagsField = #","tags":\#(encoded)"#
        } else {
            tagsField = ""
        }
        let listedField = listedInAgents ? #","listed_in_agents":true"# : ""
        let source = #"{"machine_id":"box","session_id":"\#(id)","title":"\#(id)","manager":"\#(manager)","status":"\#(state)","state":"\#(state)","assistant":true,"archived":\#(archived)\#(tagsField)\#(listedField)}"#
        return try JSON.decoder.decode(Session.self, from: Data(source.utf8))
    }

    private func withPhone(_ body: (AppModel, UserDefaults) throws -> Void) throws {
        let name = "test-phone-" + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: name))
        defer { defaults.removePersistentDomain(forName: name) }
        let folder = FileManager.default.temporaryDirectory.appending(path: name)
        let registry = HubRegistry(hubs: [PairedHub(id: "first", config: ServerConfig(url: URL(string: "https://example.com")!, token: "sample"))])
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(registry) }, hubSelectionDefaults: defaults,
                             homeDefaults: defaults)
        var state = APIClient.AssistantState(machineID: "box", launcher: "sample", cwd: "/example", conversations: [])
        state.main = "main"
        let managerData = #"{"default":"assistant","managers":[{"id":"assistant","name":"One","online":true,"default":true},{"id":"second","name":"Two","online":true}]}"#
        model.managerRosters[""] = ManagerRoster(try JSON.decoder.decode(APIClient.ManagerList.self, from: Data(managerData.utf8)))
        model.assistantSettingsSaved(state)
        model.applySessions([MachineRef(group: "", id: "box"): [try session("main"), try session("ordinary"),
                                                                try session("another", manager: "second")]])
        let scope = try #require(model.phoneChatScope)
        model.phoneChats.setEnabled(true)
        model.phoneChats.resume(scope, in: model)
        try body(model, defaults)
    }

    @Test func inheritedOrderAllowsFourAndPreservesUnavailableSlots() {
        let original = ["inbox", "absent", "kb", "routines", "future"]
        var list = PhoneBarOrder(original, available: ["inbox", "kb", "agents", "routines", "home"], messages: false)
        #expect(list.visible == ["inbox", "kb", "routines"])
        #expect({ list.place("agents", at: 1) }())
        #expect(list.all == ["inbox", "absent", "agents", "kb", "future", "routines"])
        #expect(!{ list.place("home", at: 1) }())
        #expect(!{ list.place("absent", at: 1) }())
        #expect({ list.place("routines", at: 0) }())
        #expect(list.visible == ["routines", "inbox", "agents", "kb"])
        #expect({ list.place("agents", at: nil) }())
        #expect(list.visible == ["routines", "inbox", "kb"])
        #expect(list.all.filter { !list.available.contains($0) } == ["absent", "future"])
        #expect(PhoneBarOrder([], available: list.available, messages: false).visible.isEmpty)
    }

    @Test func fixedEndsAndMessagesRespectTheSeparatePlacement() {
        var bar = PhoneBarOrder(["assistant", "more", "inbox", "inbox", "kb", "routines", "home"],
                                available: ["messages", "inbox", "agents", "kb", "routines", "home"], messages: true)
        #expect(bar.visible == ["messages", "inbox", "kb", "routines"])
        #expect(!{ bar.place("messages", at: nil) }())
        #expect(!{ bar.place("more", at: 0) }())
        #expect(!{ bar.place("assistant", at: nil) }())
        #expect({ bar.place("kb", at: nil) }())
        #expect(bar.visible == ["messages", "inbox", "routines", "home"])
        let withoutMessages = PhoneBarOrder(bar.all, available: bar.available.subtracting(["messages"]), messages: false)
        #expect(withoutMessages.visible == ["inbox", "routines", "home"])
    }

    @Test func gridAndStripHaveDistinctDropRegions() {
        for width: CGFloat in [320, 375, 402, 440] {
            let strip = CGRect(x: 0, y: 580, width: width, height: 54)
            func slot(_ x: CGFloat, y: CGFloat = 600, rtl: Bool = false) -> Int? {
                PhoneBarOrder.slot(at: .init(x: x, y: y), strip: strip, others: 3, rtl: rtl)
            }
            #expect(slot(0) == 0 && slot(width) == 3)
            #expect(slot(width, rtl: true) == 0 && slot(0, rtl: true) == 3)
            #expect(slot(width / 2, y: 340) == nil)
            #expect(slot(width / 2, y: strip.minY - 8) != nil)
        }
    }

    @Test func historyDoesNotPromoteAPinToAnotherKindOfChat() throws {
        let rows = try [session("main"), session("b"), session("a"), session("c"), session("closed", archived: true), session("background")]
        let list = AssistantSidebarGroups.history(rows, main: rows[0].key, pins: ["main", "a", "a", "closed"],
                                                  background: "background", order: ["c", "a", "b"], tasks: .none, includeTasks: false)
        #expect(list.pinned.map(\.sessionID) == ["a"])
        #expect(list.recent.map(\.sessionID) == ["c", "b"])
        #expect(AssistantSidebarSearch.filter(list.pinned + list.recent, "B").map(\.sessionID) == ["b"])
    }

    @Test func mainFirstThenSelectionAndDraftSurviveReturnAndAnIncompleteList() throws {
        try withPhone { model, defaults in
            let scope = try #require(model.phoneChatScope)
            let other = try session("ordinary").key
            #expect(model.assistantCurrent == model.assistantMain)
            #expect(model.assistantMain?.sessionID == "main")
            model.openAssistantConversation(other)
            model.setDraft("Not sent", for: other)
            #expect(defaults.string(forKey: scope.choiceKey) == other.path)
            model.phoneChats.setEnabled(false)
            model.applySessions([other.machineRef: []], complete: false)
            model.phoneChats.setEnabled(true)
            model.phoneChats.resume(scope, in: model)
            #expect(model.assistantCurrent == other)
            #expect(model.drafts[other] == "Not sent")
            model.openAssistantConversation(try #require(model.assistantMain))
            model.phoneChats.fallBack(from: other, in: model)
            #expect(model.assistantCurrent == model.assistantMain)
            #expect(defaults.object(forKey: scope.choiceKey) == nil)
        }
    }

    @Test func newChatAndTargetedOpensBeatStaleRestoration() throws {
        try withPhone { model, defaults in
            let scope = try #require(model.phoneChatScope)
            let other = try session("ordinary").key
            model.openAssistantConversation(other)
            model.phoneChats.setEnabled(false)
            model.phoneChats.setEnabled(true)
            model.phoneChats.resume(scope, in: model)
            model.openAssistantConversation(other)
            model.phoneChats.fallBack(from: other, in: model)
            #expect(model.assistantCurrent == other, "even reopening the same row cancels the older lookup")
            model.openAssistantConversation(try session("another").key, manager: "second")
            #expect(model.assistantCurrent?.sessionID == "another")
            #expect(defaults.string(forKey: scope.choiceKey) == other.path)
            model.noteNewAssistantChat()
            model.assistantCurrent = nil
            model.selectAssistantMain(after: model.assistantNewChat)
            #expect(model.assistantCurrent == nil)
            #expect(defaults.string(forKey: scope.choiceKey) == "")
        }
    }

    @Test func archivedRestoreFallsBackAndOtherAccountsCannotReadTheChoice() throws {
        try withPhone { model, defaults in
            let scope = try #require(model.phoneChatScope)
            let chat = try session("ordinary")
            model.openAssistantConversation(chat.key)
            model.phoneChats.saveBar(["agents"], for: scope)
            let second = PhoneChatResume.Scope(group: "", account: scope.account, assistant: "second")
            let replaced = PhoneChatResume.Scope(group: "", account: "replacement", assistant: scope.assistant)
            for new in [second, replaced] {
                #expect(defaults.object(forKey: new.choiceKey) == nil)
                model.phoneChats.resume(new, in: model)
                #expect(model.assistantCurrent != chat.key)
                #expect(model.phoneChats.bar == nil)
                model.phoneChats.saveBar(["kb"], for: scope)
                #expect(model.phoneChats.bar == nil)
            }
            model.phoneChats.resume(scope, in: model)
            #expect(model.assistantCurrent == chat.key && model.phoneChats.bar == ["agents"])
            model.applySessions([chat.key.machineRef: [try session("ordinary", archived: true)]])
            #expect(model.assistantCurrent == model.assistantMain)
            #expect(defaults.object(forKey: scope.choiceKey) == nil)
        }
    }

    @Test func switchingOffRestoresTheSavedPlaceWithoutRewritingIt() throws {
        try withPhone { model, defaults in
            let scope = try #require(model.phoneChatScope)
            let original = try session("ordinary").key
            defaults.set("sidebar", forKey: "app.navigation")
            defaults.set(["kb", "other-device"], forKey: "shell.tabs.pins")
            defaults.set(AppTab.chats.rawValue, forKey: "app.tab")
            defaults.set(original.path, forKey: "assistant.current")
            model.phoneChats.saveBar(["agents"], for: scope)
            model.setPhoneChats(false)
            #expect(!model.usesPhoneChats)
            #expect(model.selectedTab == .chats)
            #expect(model.assistantCurrent == original)
            model.setPhoneChats(true)
            #expect(model.selectedTab == .assistant)
            #expect(model.assistantCurrent == model.assistantMain)
            #expect(model.phoneChats.bar == ["agents"])
            #expect(defaults.string(forKey: "app.navigation") == "sidebar")
            #expect(defaults.stringArray(forKey: "shell.tabs.pins") == ["kb", "other-device"])
            #expect(defaults.string(forKey: "app.tab") == AppTab.chats.rawValue)
            #expect(defaults.string(forKey: "assistant.current") == original.path)
        }
    }

    @Test func visitingAgentsInTheTrialDoesNotConsumeOrReplaceTheRegularRestoreMarker() throws {
        try withPhone { model, _ in
            let original = AppModel.rememberedChat
            defer { AppModel.rememberedChat = original }
            let prior = SessionKey(machineID: "box", sessionID: "prior")
            let other = SessionKey(machineID: "box", sessionID: "another-agent")
            AppModel.rememberedChat = prior.path
            model.selectHomeTab(.chats)
            #expect(model.agentVisit == nil && model.openChat == nil)
            #expect(AppModel.rememberedChat == prior.path)
            model.open(other)
            #expect(model.openChat == other)
            model.rememberAgentVisit(other)
            #expect(AppModel.rememberedChat == prior.path)
            model.setPhoneChats(false)
            #expect(model.agentVisit == prior.path)
        }
    }

    @Test func replacingAPairingInTheSameGroupCannotInheritDraftsOrOverrideADirectOpen() async throws {
        let suite = "test-chat-owner-" + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        let folder = FileManager.default.temporaryDirectory.appending(path: suite)
        let config = ServerConfig(url: URL(string: "https://example.com")!, token: "sample")
        let first = HubRegistry(hubs: [PairedHub(id: "first", config: config)])
        let second = HubRegistry(hubs: [PairedHub(id: "second", config: config)])
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(first) }, hubSelectionDefaults: defaults,
                             homeDefaults: defaults)
        let row = try session("ordinary")
        let main = try session("main")
        model.applySessions([main.machineRef: [main, row]])
        model.setPhoneChats(true)
        let original = try #require(model.phoneChatScope)
        model.setDraft("Original", for: main.key)
        model.setDraft("Keep", for: row.key)
        model.openAssistantConversation(row.key)
        model.registry = second
        model.buildLinks()
        let replacement = try #require(model.phoneChatScope)
        #expect(replacement != original)
        #expect(model.drafts[main.key] == nil && model.draftState(row.key).text.isEmpty)
        model.openAssistantConversation(row.key)
        model.phoneChats.resume(replacement, in: model)
        #expect(model.assistantCurrent == row.key && defaults.string(forKey: replacement.choiceKey) == row.key.path)
        model.setDraft("Second", for: main.key)
        await model.phoneChats.replacement?.value
        model.registry = first
        model.buildLinks()
        model.setDraft("New", for: row.key)
        model.setDraft("", for: row.key)
        await model.phoneChats.replacement?.value
        #expect(model.drafts[main.key] == "Original" && model.drafts[row.key] == nil)
        model.registry = second
        model.buildLinks()
        await model.phoneChats.replacement?.value
        #expect(model.drafts[main.key] == "Second")
    }

    @Test func anOpenBeforeTheFirstRefreshBindsTheNewOwner() throws {
        try withPhone { model, defaults in
            let prior = try #require(model.phoneChatScope)
            model.registry.hubs[0].id = "next"
            let next = try #require(model.phoneChatScope)
            let ordinary = try session("ordinary").key
            model.openAssistantConversation(ordinary)
            model.phoneChats.resume(next, in: model)
            #expect(model.assistantCurrent == ordinary)
            #expect(defaults.object(forKey: prior.choiceKey) == nil)
            #expect(defaults.string(forKey: next.choiceKey) == ordinary.path)
        }
    }

    @Test func anExplicitOpenWaitsForItsRowAndNeverStealsAnotherAssistantsPlace() throws {
        try withPhone { model, defaults in
            let scope = try #require(model.phoneChatScope)
            let late = try session("late")
            let other = try session("other", manager: "second")
            model.openAssistantConversation(late.key)
            #expect(defaults.object(forKey: scope.choiceKey) == nil)
            model.applySessions([late.machineRef: [late]], complete: false)
            #expect(defaults.string(forKey: scope.choiceKey) == late.key.path)
            model.openAssistantConversation(other.key, manager: "second")
            model.applySessions([other.machineRef: [other, late]], complete: false)
            #expect(model.assistantCurrent == other.key)
            #expect(defaults.string(forKey: scope.choiceKey) == late.key.path)
        }
    }

    @Test func aHistoryOnlyAnswerEndsRestorationButNotAnExplicitOpen() throws {
        try withPhone { model, defaults in
            let scope = try #require(model.phoneChatScope)
            var row = try session("history")
            row.unlisted = true
            defaults.set(row.key.path, forKey: scope.choiceKey)
            model.phoneChats.setEnabled(false)
            model.setPhoneChats(true)
            #expect(model.assistantCurrent == row.key)
            model.holdHistory(row)
            #expect(model.assistantCurrent == model.assistantMain)
            #expect(defaults.object(forKey: scope.choiceKey) == nil)
            model.openAssistantConversation(row.key)
            model.holdHistory(row)
            #expect(model.assistantCurrent == row.key)
        }
    }

    @Test func lateStarterReadCannotReplaceTypingErasureOrASentDraft() {
        let draft = StarterDraft()
        var edits: [String] = []
        draft.didEdit = { edits.append($0) }
        draft.restore("Saved", for: 0)
        #expect(draft.text == "Saved" && edits.isEmpty)
        draft.text = "Typing"
        draft.restore("Earlier", for: 0)
        #expect(draft.text == "Typing")
        draft.text = ""
        draft.restore("Earlier", for: 0)
        #expect(draft.text.isEmpty && edits == ["Typing", ""])
        let sent = StarterDraft()
        sent.sent()
        sent.restore("Earlier", for: 0)
        #expect(sent.text.isEmpty)
    }

    @Test func barEditsAreLocalAndTransactionalIncludingAnEmptySearch() throws {
        try withPhone { model, defaults in
            let bar = PhoneBarEditor()
            let scope = try #require(model.phoneChatScope)
            model.phoneChats.saveBar([], for: scope)
            bar.follow(model)
            defer { bar.stop() }
            let agent = try #require(bar.main.first { $0.id == "agents" })
            let legacy = defaults.stringArray(forKey: "shell.tabs.pins")
            bar.query = "no such destination"
            #expect(bar.main.isEmpty)
            bar.edit()
            #expect(bar.query.isEmpty && !bar.main.isEmpty)
            bar.choose(agent)
            #expect(bar.tabs.map(\.id) == ["assistant", "agents", "more"])
            bar.cancel()
            #expect(bar.tabs.map(\.id) == ["assistant", "more"])
            bar.edit()
            bar.choose(agent)
            bar.confirm(in: model)
            #expect(model.phoneChats.bar == ["agents"])
            #expect(defaults.stringArray(forKey: "shell.tabs.pins") == legacy)
            bar.edit()
            bar.place(agent, at: nil)
            bar.stop()
            #expect(!bar.editing && bar.tabs.map(\.id) == ["assistant", "agents", "more"])
        }
    }

    @Test func historySplitsPinnedCustomGroupsAndChatsWithSingleSlotUniqueness() throws {
        let main = try session("main")
        let bg = try session("background")
        let pinnedAndTagged = try session("p1", tags: ["travel"])
        let travelFirst = try session("t1", tags: ["travel", "work"])
        let travelWaiting = try session("t2", tags: ["travel"], state: "needs_you")
        let workChat = try session("w1", tags: ["work"])
        let looseTagChat = try session("r1", tags: ["loose"])
        let agentNeedsYou = try session("a1", tags: ["travel"], state: "needs_you", listedInAgents: true)
        let agentIdle = try session("a2", tags: ["travel"], listedInAgents: true)
        let archived = try session("closed", archived: true, tags: ["travel"])

        let groups = [
            ConversationGroup(tag: "travel", color: "blue"),
            ConversationGroup(tag: "work", color: "amber"),
            ConversationGroup(tag: "reading", color: "teal")
        ]
        let all = [main, bg, pinnedAndTagged, travelFirst, travelWaiting, workChat, looseTagChat, agentNeedsYou, agentIdle, archived]

        // Without groups: no group sections are produced.
        let flat = AssistantSidebarGroups.history(
            all, main: main.key, pins: ["p1"], background: "background",
            order: ["w1", "t1", "t2", "r1", "a1"], tasks: .none, includeTasks: false, groups: []
        )
        #expect(flat.pinned.map(\.sessionID) == ["p1"])
        #expect(flat.groups.isEmpty)
        #expect(flat.recent.map(\.sessionID) == ["w1", "t1", "t2", "r1", "a1"])

        // With groups: Pinned -> custom groups in server order & colors -> Chats, each chat shown once.
        let grouped = AssistantSidebarGroups.history(
            all, main: main.key, pins: ["main", "p1", "closed"], background: "background",
            order: ["w1", "t2", "t1", "r1", "a1"], tasks: .none, includeTasks: false, groups: groups
        )
        #expect(grouped.pinned.map(\.sessionID) == ["p1"])
        #expect(grouped.groups.map(\.group) == groups)
        let travelSection = try #require(grouped.groups.first(where: { $0.group.tag == "travel" }))
        let workSection = try #require(grouped.groups.first(where: { $0.group.tag == "work" }))
        let readingSection = try #require(grouped.groups.first(where: { $0.group.tag == "reading" }))
        #expect(travelSection.sessions.map(\.sessionID) == ["t2", "t1"])
        #expect(travelSection.waitingCount == 1)
        #expect(workSection.sessions.map(\.sessionID) == ["w1"])
        #expect(workSection.waitingCount == 0)
        #expect(readingSection.sessions.isEmpty)
        #expect(readingSection.waitingCount == 0)
        #expect(grouped.recent.map(\.sessionID) == ["r1", "a1"])

        let seen = [main.sessionID] + grouped.pinned.map(\.sessionID)
            + grouped.groups.flatMap { $0.sessions.map(\.sessionID) }
            + grouped.recent.map(\.sessionID)
        #expect(Set(seen).count == seen.count)
    }

    @Test func historyGroupRequestRejectsStaleGroupsMembershipPendingAndReadOnly() async throws {
        let hub = FakeHub()
        let folder = FileManager.default.temporaryDirectory.appending(path: "phone-group-req-" + UUID().uuidString)
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(HubRegistry()) })
        model.linkHooksForTests = (transport: try #require(hub.client.transport), socket: { SyncSocket() })
        model.connectOnly(.demo)
        model.countsHello(HubHello(), group: "")

        let initialJSON = """
        {"machine_id":"box","launcher":"claude","cwd":"/work","main":"main",
         "conversation_pins_supported":true,"conversation_pins_orthogonal":true,
         "pinned_conversations":[],
         "conversation_groups":[{"tag":"travel","color":"blue"},{"tag":"work","color":"amber"}],
         "conversation_groups_conditional":true,
         "conversations":[{"machine_id":"box","session_id":"c1","title":"c1","assistant":true,"tags":["travel"]}]}
        """
        let c1 = try session("c1", tags: ["travel"])
        model.assistantSettingsSaved(try JSON.decoder.decode(APIClient.AssistantState.self, from: Data(initialJSON.utf8)))
        model.applySessions([MachineRef(group: "", id: "box"): [try session("main"), c1]])

        let captured = ConversationGroupRequest.scoped(for: c1, in: model) { [weak model] in
            model?.latest(c1.key)
        }
        #expect(captured.current()?.sessionID == "c1")

        // Stale if group list changes before the menu/alert commits.
        let changedGroupsJSON = """
        {"machine_id":"box","launcher":"claude","cwd":"/work","main":"main",
         "conversation_pins_supported":true,"conversation_pins_orthogonal":true,
         "pinned_conversations":[],
         "conversation_groups":[{"tag":"travel","color":"blue"}],
         "conversation_groups_conditional":true,
         "conversations":[{"machine_id":"box","session_id":"c1","title":"c1","assistant":true,"tags":["travel"]}]}
        """
        model.assistantSettingsSaved(try JSON.decoder.decode(APIClient.AssistantState.self, from: Data(changedGroupsJSON.utf8)))
        #expect(captured.current() == nil)

        // Restore groups, then verify membership change invalidates the request.
        model.assistantSettingsSaved(try JSON.decoder.decode(APIClient.AssistantState.self, from: Data(initialJSON.utf8)))
        #expect(captured.current()?.sessionID == "c1")
        let movedC1 = try session("c1", tags: ["work"])
        model.applySessions([MachineRef(group: "", id: "box"): [try session("main"), movedC1]])
        #expect(captured.current() == nil)

        // Read-only / non-conditional hub rejects group edits.
        let readOnlyJSON = """
        {"machine_id":"box","launcher":"claude","cwd":"/work","main":"main",
         "conversation_pins_supported":true,"conversation_pins_orthogonal":true,
         "pinned_conversations":[],
         "conversation_groups":[{"tag":"travel","color":"blue"}],
         "conversation_groups_conditional":false,
         "conversations":[{"machine_id":"box","session_id":"c1","title":"c1","assistant":true,"tags":["travel"]}]}
        """
        model.assistantSettingsSaved(try JSON.decoder.decode(APIClient.AssistantState.self, from: Data(readOnlyJSON.utf8)))
        model.applySessions([MachineRef(group: "", id: "box"): [try session("main"), c1]])
        let readOnlyReq = ConversationGroupRequest.scoped(for: c1, in: model) { [weak model] in
            model?.latest(c1.key)
        }
        #expect(readOnlyReq.current() == nil)
    }

    @Test func historyReflectsOptimisticGroupMovePinSwitchAndFailureRollback() async throws {
        let hub = FakeHub()
        let folder = FileManager.default.temporaryDirectory.appending(path: "phone-group-opt-" + UUID().uuidString)
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(HubRegistry()) })
        model.linkHooksForTests = (transport: try #require(hub.client.transport), socket: { SyncSocket() })
        model.connectOnly(.demo)
        model.countsHello(HubHello(), group: "")

        let main = try session("main")
        let c1 = try session("c1", tags: ["loose"])
        let stateJSON = """
        {"machine_id":"box","launcher":"claude","cwd":"/work","main":"main",
         "conversation_pins_supported":true,"conversation_pins_orthogonal":true,
         "pinned_conversations":[{"conversation_id":"c1","machine_id":"box"}],
         "conversation_groups":[{"tag":"travel","color":"blue"}],
         "conversation_groups_conditional":true,
         "conversations":[{"machine_id":"box","session_id":"c1","title":"c1","assistant":true,"tags":["loose"]}]}
        """
        model.assistantSettingsSaved(try JSON.decoder.decode(APIClient.AssistantState.self, from: Data(stateJSON.utf8)))
        model.applySessions([MachineRef(group: "", id: "box"): [main, c1]])

        var moveContinuation: CheckedContinuation<Data, Error>?
        var requestAborted = false
        hub.onAsync("PUT", "/api/v1/assistant/conversations/c1/group") { _ in
            try await withCheckedThrowingContinuation { continuation in
                if requestAborted {
                    continuation.resume(throwing: APIError(status: 500, message: "test timed out before request arrived"))
                } else {
                    moveContinuation = continuation
                }
            }
        }

        let moveTask = Task { await model.moveConversationToGroup(c1, group: "reading") }
        let deadline = ContinuousClock.now + .seconds(2)
        while moveContinuation == nil && ContinuousClock.now < deadline {
            try await Task.sleep(for: .milliseconds(5))
        }
        guard let pendingMove = moveContinuation else {
            requestAborted = true
            moveTask.cancel()
            Issue.record("Timed out waiting for PUT /api/v1/assistant/conversations/c1/group")
            return
        }
        var resumedMove = false
        defer {
            if !resumedMove {
                pendingMove.resume(throwing: APIError(status: 500, message: "cleanup"))
            }
        }

        // While in-flight: cached feed history projection invalidates and shows c1 only in the new group.
        let feed = SidebarFeed()
        let beforeMove = feed.history(
            [main, c1], main: model.assistantMain, pins: ["c1"],
            background: model.assistantConfig?.backgroundSupervisor, order: model.conversationOrder,
            tasks: .none, includeTasks: false, groups: [ConversationGroup(tag: "travel", color: "blue")]
        )
        #expect(beforeMove.pinned.map(\.sessionID) == ["c1"])
        #expect(feed.historyComputeCount == 1)

        let inFlight = feed.history(
            model.assistantConversations, main: model.assistantMain, pins: model.pinnedConversationIDs,
            background: model.assistantConfig?.backgroundSupervisor, order: model.conversationOrder,
            tasks: .none, includeTasks: false, groups: model.sidebarConversationGroups
        )
        #expect(feed.historyComputeCount == 2)
        #expect(inFlight.pinned.isEmpty)
        #expect(inFlight.groups.map(\.group.tag) == ["travel", "reading"])
        let readingSection = try #require(inFlight.groups.first(where: { $0.group.tag == "reading" }))
        #expect(readingSection.sessions.map(\.sessionID) == ["c1"])
        #expect(inFlight.recent.isEmpty)

        // Repeated read with unchanged in-flight inputs hits cache.
        let inFlightRepeat = feed.history(
            model.assistantConversations, main: model.assistantMain, pins: model.pinnedConversationIDs,
            background: model.assistantConfig?.backgroundSupervisor, order: model.conversationOrder,
            tasks: .none, includeTasks: false, groups: model.sidebarConversationGroups
        )
        #expect(feed.historyComputeCount == 2)
        #expect(inFlightRepeat.groups == inFlight.groups)

        // Simulate hub failure -> rolls back cleanly to Pinned, drops optimistic group, and invalidates cache.
        resumedMove = true
        pendingMove.resume(throwing: APIError(status: 500, message: "failed"))
        let ok = await moveTask.value
        #expect(!ok)
        let rolledBack = feed.history(
            model.assistantConversations, main: model.assistantMain, pins: model.pinnedConversationIDs,
            background: model.assistantConfig?.backgroundSupervisor, order: model.conversationOrder,
            tasks: .none, includeTasks: false, groups: model.sidebarConversationGroups
        )
        #expect(feed.historyComputeCount == 3)
        #expect(rolledBack.pinned.map(\.sessionID) == ["c1"])
        #expect(rolledBack.groups.map(\.group.tag) == ["travel"])
        let travelSection = try #require(rolledBack.groups.first(where: { $0.group.tag == "travel" }))
        #expect(travelSection.sessions.isEmpty)
        #expect(rolledBack.recent.isEmpty)
    }

    @Test func sidebarFeedHistoryCachesGroupsAndInvalidatesOnByteTagOrderAndColorChanges() throws {
        let feed = SidebarFeed()
        let main = try session("main")
        let composed = "\u{00E9}"      // NFC "é"
        let decomposed = "e\u{0301}"   // NFD "e" + combining acute (Swift == true, ExactText !=)
        let cComposed = try session("c1", tags: [composed])
        let cDecomposed = try session("c1", tags: [decomposed])
        let cOther = try session("c2", tags: ["work"])

        let initialGroups = [
            ConversationGroup(tag: composed, color: "blue"),
            ConversationGroup(tag: "work", color: "amber"),
        ]

        // First call computes; identical redraw hits cache without recomputing.
        let first = feed.history(
            [main, cComposed, cOther], main: main.key, pins: [], background: nil,
            order: [], tasks: .none, includeTasks: false, groups: initialGroups
        )
        #expect(feed.historyComputeCount == 1)
        #expect(first.groups.map(\.group) == initialGroups)
        try #require(first.groups.count == 2)
        #expect(first.groups[0].sessions.map(\.sessionID) == ["c1"])
        #expect(first.groups[1].sessions.map(\.sessionID) == ["c2"])
        #expect(first.recent.isEmpty)

        let cached = feed.history(
            [main, cComposed, cOther], main: main.key, pins: [], background: nil,
            order: [], tasks: .none, includeTasks: false, groups: initialGroups
        )
        #expect(feed.historyComputeCount == 1)
        #expect(cached.groups == first.groups)
        #expect(cached.recent == first.recent)

        // Byte-level tag change on a session (NFC vs NFD) must invalidate cache because ConversationGroups uses ExactText.
        let sessionTagByteChanged = feed.history(
            [main, cDecomposed, cOther], main: main.key, pins: [], background: nil,
            order: [], tasks: .none, includeTasks: false, groups: initialGroups
        )
        #expect(feed.historyComputeCount == 2)
        try #require(sessionTagByteChanged.groups.count == 2)
        #expect(sessionTagByteChanged.groups[0].sessions.isEmpty)
        #expect(sessionTagByteChanged.groups[1].sessions.map(\.sessionID) == ["c2"])
        #expect(sessionTagByteChanged.recent.map(\.sessionID) == ["c1"])

        // Byte-level tag change on a group definition (NFC vs NFD) must also invalidate cache.
        let nfdGroups = [
            ConversationGroup(tag: decomposed, color: "blue"),
            ConversationGroup(tag: "work", color: "amber"),
        ]
        let groupTagByteChanged = feed.history(
            [main, cDecomposed, cOther], main: main.key, pins: [], background: nil,
            order: [], tasks: .none, includeTasks: false, groups: nfdGroups
        )
        #expect(feed.historyComputeCount == 3)
        try #require(groupTagByteChanged.groups.count == 2)
        #expect(groupTagByteChanged.groups[0].sessions.map(\.sessionID) == ["c1"])
        #expect(groupTagByteChanged.groups[1].sessions.map(\.sessionID) == ["c2"])
        #expect(groupTagByteChanged.recent.isEmpty)

        // Group order change must invalidate cache and reorder sections.
        let reorderedGroups = [
            ConversationGroup(tag: "work", color: "amber"),
            ConversationGroup(tag: decomposed, color: "blue"),
        ]
        let reordered = feed.history(
            [main, cDecomposed, cOther], main: main.key, pins: [], background: nil,
            order: [], tasks: .none, includeTasks: false, groups: reorderedGroups
        )
        #expect(feed.historyComputeCount == 4)
        #expect(reordered.groups.map(\.group.tag) == ["work", decomposed])
        try #require(reordered.groups.count == 2)
        #expect(reordered.groups[0].sessions.map(\.sessionID) == ["c2"])
        #expect(reordered.groups[1].sessions.map(\.sessionID) == ["c1"])

        // Group color change must invalidate cache and update section color.
        let recoloredGroups = [
            ConversationGroup(tag: "work", color: "green"),
            ConversationGroup(tag: decomposed, color: "blue"),
        ]
        let recolored = feed.history(
            [main, cDecomposed, cOther], main: main.key, pins: [], background: nil,
            order: [], tasks: .none, includeTasks: false, groups: recoloredGroups
        )
        #expect(feed.historyComputeCount == 5)
        try #require(recolored.groups.count == 2)
        #expect(recolored.groups[0].group.color == "green")
        #expect(recolored.groups.map(\.group) == recoloredGroups)

        // Identical recolored call hits cache again.
        let recoloredCached = feed.history(
            [main, cDecomposed, cOther], main: main.key, pins: [], background: nil,
            order: [], tasks: .none, includeTasks: false, groups: recoloredGroups
        )
        #expect(feed.historyComputeCount == 5)
        #expect(recoloredCached.groups == recolored.groups)
    }

    private func connectedPhoneHistory(
        pinnedIDs: [String] = ["p1"],
        readOnly: Bool = false
    ) async throws -> (model: AppModel, shell: ShellState, ui: AssistantSidebarUI, hub: FakeHub, socket: SyncSocket, cleanup: () -> Void) {
        let name = "test-phone-history-" + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: name))
        let folder = FileManager.default.temporaryDirectory.appending(path: name)
        let hub = FakeHub()
        let socket = SyncSocket()
        let managerData = #"{"default":"assistant","managers":[{"id":"assistant","name":"One","online":true,"default":true},{"id":"second","name":"Two","online":true}]}"#
        hub.on("GET", "/api/v1/managers", json: managerData)
        hub.on("GET", "/api/v1/interactions", json: #"{"interactions":[]}"#)

        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(HubRegistry()) },
                             hubSelectionDefaults: defaults, homeDefaults: defaults)
        model.linkHooksForTests = (transport: try #require(hub.client.transport), socket: { socket })
        LiveConnection.makeLocal = nil
        model.connectOnly(.demo)
        let deadline = ContinuousClock.now + .seconds(2)
        while socket.deliver == nil && ContinuousClock.now < deadline {
            await Task.yield()
        }
        try #require(socket.deliver != nil)
        let readOnlyField = readOnly ? #","read_only":true"# : ""
        socket.deliver?(Data(#"{"type":"hello","features":[]\#(readOnlyField)}"#.utf8))
        let link = try #require(model.hub)
        let catchUpDeadline = ContinuousClock.now + .seconds(2)
        while (link.live.state != .connected || link.isAwaitingHello || link.surfaceCapabilitiesConfig != link.config || model.connection.shown != .online)
            && ContinuousClock.now < catchUpDeadline {
            await Task.yield()
        }
        model.managerRosters[""] = ManagerRoster(try JSON.decoder.decode(APIClient.ManagerList.self, from: Data(managerData.utf8)))
        model.rostersKept.remove("")

        let pinnedJSON = pinnedIDs.map { #"{"conversation_id":"\#($0)","machine_id":"box"}"# }.joined(separator: ",")
        let stateJSON = """
        {"machine_id":"box","launcher":"claude","cwd":"/work","main":"main",
         "conversation_pins_supported":true,"conversation_pins_orthogonal":true,
         "pinned_conversations":[\(pinnedJSON)],
         "conversation_groups":[{"tag":"travel","color":"blue"},{"tag":"work","color":"amber"}],
         "conversation_groups_conditional":true,
         "conversations":[]}
        """
        model.assistantSettingsSaved(try JSON.decoder.decode(APIClient.AssistantState.self, from: Data(stateJSON.utf8)))

        let scope = try #require(model.phoneChatScope)
        model.phoneChats.setEnabled(true)
        model.phoneChats.resume(scope, in: model)
        let shell = ShellState()
        shell.phoneChats = true
        let ui = AssistantSidebarUI()
        let cleanup: () -> Void = {
            link.live.disconnect()
            defaults.removePersistentDomain(forName: name)
        }
        return (model, shell, ui, hub, socket, cleanup)
    }

    @Test func historySectionAndTargetsAlignForTaggedNeedsYouAgentRowsWithoutExpandingPermissions() async throws {
        let env = try await connectedPhoneHistory(pinnedIDs: ["p1"])
        defer { env.cleanup() }
        let model = env.model
        let shell = env.shell
        let ui = env.ui

        let main = try session("main")
        let pinnedTagged = try session("p1", tags: ["travel"])
        let ordinaryGrouped = try session("t1", tags: ["travel"])
        let ordinaryUngrouped = try session("r1", tags: ["loose"])
        let agentNeedsYou = try session("a1", tags: ["travel"], state: "needs_you", listedInAgents: true)
        let agentIdle = try session("a2", tags: ["travel"], state: "idle", listedInAgents: true)
        let otherManagerAgent = try session("a3", manager: "second", tags: ["travel"], state: "needs_you", listedInAgents: true)

        model.applySessions([MachineRef(group: "", id: "box"): [
            main, pinnedTagged, ordinaryGrouped, ordinaryUngrouped, agentNeedsYou, agentIdle, otherManagerAgent,
        ]])

        // 1. Pinned takes precedence over group tag; ordinary grouped stays .grouped; tagged needs-you Agent resolves to .chats.
        #expect(AssistantSidebar.historySection(for: pinnedTagged, in: model) == .pinned)
        #expect(!AssistantSidebar.isGroupedHistoryRow(AssistantSidebar.historySection(for: pinnedTagged, in: model)))

        let groupedSection = AssistantSidebar.historySection(for: ordinaryGrouped, in: model)
        #expect(groupedSection == .grouped(ExactText("travel")))
        #expect(AssistantSidebar.isGroupedHistoryRow(groupedSection))

        let ungroupedSection = AssistantSidebar.historySection(for: ordinaryUngrouped, in: model)
        #expect(ungroupedSection == .chats)
        #expect(!AssistantSidebar.isGroupedHistoryRow(ungroupedSection))

        let agentSection = AssistantSidebar.historySection(for: agentNeedsYou, in: model)
        #expect(agentSection == .chats)
        #expect(!AssistantSidebar.isGroupedHistoryRow(agentSection))

        // 2. Retained tagged needs-you Agent row is manageable in its actual .chats slot (both history and search),
        //    never as .grouped, while keeping group editing strictly forbidden for listedInAgents.
        let agentTarget = try #require(
            AssistantSidebar.historyTarget(agentNeedsYou, section: .chats, model: model, shell: shell, ui: ui)
        )
        #expect(agentTarget()?.sessionID == "a1")
        #expect(
            AssistantSidebar.historyTarget(agentNeedsYou, section: .grouped(ExactText("travel")), model: model, shell: shell, ui: ui) == nil
        )
        #expect(!model.canEditConversationGroup(agentNeedsYou))
        let agentGroupMenu = ConversationGroupMenuItems.menuState(
            canEdit: model.canEditConversationGroup(agentNeedsYou),
            groups: model.sidebarConversationGroups,
            currentGroup: model.sidebarGroupTag(for: agentNeedsYou)
        )
        #expect(agentGroupMenu.isEmpty)
        let agentGroupRequest = ConversationGroupRequest.scoped(for: agentNeedsYou, in: model, current: agentTarget)
        #expect(agentGroupRequest.current() == nil)

        // 3. Ordinary grouped row keeps its .grouped slot (protecting it from accidental Archive swipe) and rejects .chats.
        let groupedTarget = try #require(
            AssistantSidebar.historyTarget(ordinaryGrouped, section: .grouped(ExactText("travel")), model: model, shell: shell, ui: ui)
        )
        #expect(groupedTarget()?.sessionID == "t1")
        #expect(AssistantSidebar.historyTarget(ordinaryGrouped, section: .chats, model: model, shell: shell, ui: ui) == nil)
        #expect(model.canEditConversationGroup(ordinaryGrouped))

        // 4. Pinned row keeps .pinned priority even while carrying a group tag, and rejects .grouped / .chats.
        let pinnedTarget = try #require(
            AssistantSidebar.historyTarget(pinnedTagged, section: .pinned, model: model, shell: shell, ui: ui)
        )
        #expect(pinnedTarget()?.sessionID == "p1")
        #expect(AssistantSidebar.historyTarget(pinnedTagged, section: .grouped(ExactText("travel")), model: model, shell: shell, ui: ui) == nil)
        #expect(AssistantSidebar.historyTarget(pinnedTagged, section: .chats, model: model, shell: shell, ui: ui) == nil)

        // 5. Non-needs-you listedInAgents row and cross-assistant row stay unmanageable in history.
        #expect(AssistantSidebar.historyTarget(agentIdle, section: .chats, model: model, shell: shell, ui: ui) == nil)
        #expect(AssistantSidebar.historyTarget(agentIdle, section: .grouped(ExactText("travel")), model: model, shell: shell, ui: ui) == nil)
        #expect(AssistantSidebar.historyTarget(otherManagerAgent, section: .chats, model: model, shell: shell, ui: ui) == nil)

        // 6. Stale menu/target captured while a1 was needs_you invalidates as soon as a1 stops needing attention.
        let agentResolved = try session("a1", tags: ["travel"], state: "idle", listedInAgents: true)
        model.applySessions([MachineRef(group: "", id: "box"): [
            main, pinnedTagged, ordinaryGrouped, ordinaryUngrouped, agentResolved, agentIdle, otherManagerAgent,
        ]])
        #expect(agentTarget() == nil)
        #expect(AssistantSidebar.historyTarget(agentResolved, section: .chats, model: model, shell: shell, ui: ui) == nil)

        // 7. Stale grouped target invalidates when an ordinary grouped row is moved out of its group or pinned.
        let ordinaryMoved = try session("t1", tags: ["work"])
        model.applySessions([MachineRef(group: "", id: "box"): [
            main, pinnedTagged, ordinaryMoved, ordinaryUngrouped, agentResolved, agentIdle, otherManagerAgent,
        ]])
        #expect(groupedTarget() == nil)
    }

    @Test func historyTargetPreservesPinnedPriorityForListedInAgentsAndRespectsReadOnlyAndOffline() async throws {
        // Pinned listedInAgents needs_you row resolves to .pinned (not .chats or .grouped) and invalidates when state clears.
        let env = try await connectedPhoneHistory(pinnedIDs: ["a1"])
        defer { env.cleanup() }
        let model = env.model
        let shell = env.shell
        let ui = env.ui
        let main = try session("main")
        let pinnedAgentNeedsYou = try session("a1", tags: ["travel"], state: "needs_you", listedInAgents: true)
        model.applySessions([MachineRef(group: "", id: "box"): [main, pinnedAgentNeedsYou]])

        #expect(AssistantSidebar.historySection(for: pinnedAgentNeedsYou, in: model) == .pinned)
        let pinnedTarget = try #require(
            AssistantSidebar.historyTarget(pinnedAgentNeedsYou, section: .pinned, model: model, shell: shell, ui: ui)
        )
        #expect(pinnedTarget()?.sessionID == "a1")
        #expect(AssistantSidebar.historyTarget(pinnedAgentNeedsYou, section: .chats, model: model, shell: shell, ui: ui) == nil)
        #expect(!model.canEditConversationGroup(pinnedAgentNeedsYou))

        // Clearing needs_you invalidates the captured pinned Agent target too.
        let pinnedAgentIdle = try session("a1", tags: ["travel"], state: "idle", listedInAgents: true)
        model.applySessions([MachineRef(group: "", id: "box"): [main, pinnedAgentIdle]])
        #expect(pinnedTarget() == nil)

        // Disconnecting invalidates previously captured targets (offline guard preserved).
        model.applySessions([MachineRef(group: "", id: "box"): [main, pinnedAgentNeedsYou]])
        let liveTarget = try #require(
            AssistantSidebar.historyTarget(pinnedAgentNeedsYou, section: .pinned, model: model, shell: shell, ui: ui)
        )
        #expect(liveTarget()?.sessionID == "a1")
        model.hub?.live.disconnect()
        #expect(liveTarget() == nil)

        // Read-only hub keeps history management disabled even for retained needs-you Agent rows.
        let roEnv = try await connectedPhoneHistory(pinnedIDs: [], readOnly: true)
        defer { roEnv.cleanup() }
        roEnv.model.applySessions([MachineRef(group: "", id: "box"): [main, pinnedAgentNeedsYou]])
        #expect(AssistantSidebar.historyTarget(pinnedAgentNeedsYou, section: .chats, model: roEnv.model, shell: roEnv.shell, ui: roEnv.ui) == nil)
    }
}
