import Foundation
import Observation
import Testing
import PersonaWire
import PersonaExtensionWire
@testable import Persona

private nonisolated final class RecordedRequests: @unchecked Sendable {
    private let lock = NSLock()
    private var list: [(path: String, query: [String: String])] = []

    func record(_ path: String, _ query: [String: String]) {
        lock.lock(); defer { lock.unlock() }
        list.append((path, query))
    }

    func reset() {
        lock.lock(); defer { lock.unlock() }
        list.removeAll()
    }

    var items: [(path: String, query: [String: String])] {
        lock.lock(); defer { lock.unlock() }
        return list
    }
}

private nonisolated final class LockedValue<Value: Sendable>: @unchecked Sendable {
    private let lock = NSLock()
    private var storage: Value

    init(_ initial: Value) {
        storage = initial
    }

    var value: Value {
        get { lock.lock(); defer { lock.unlock() }; return storage }
        set { lock.lock(); defer { lock.unlock() }; storage = newValue }
    }
}

private nonisolated enum PinnedReplyMode: Sendable {
    case populated
    case failTransient
    case empty
}

/// Unit tests for vendor-neutral Messages settings, legacy preference migration, capability resolution,
/// and multi-source conversation merging/filtering.
@Suite("Messages decoupling and multi-source provider")
struct MessagesDecoupleTests {
    private func freshDefaults() -> (UserDefaults, String) {
        let name = "messages-decouple-test-\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: name)!
        defaults.removePersistentDomain(forName: name)
        return (defaults, name)
    }

    @Test("MessagesPreference migrates legacy lark keys and shows without any connector")
    @MainActor func preferenceMigratesLegacyKeysAndDecouplesShows() {
        let (defaults, suite) = freshDefaults()
        defer { defaults.removePersistentDomain(forName: suite) }

        defaults.set(true, forKey: MessagesPreference.legacyEnabledKey)
        defaults.set(true, forKey: MessagesPreference.legacyAgentsOffKey)
        defaults.set(true, forKey: MessagesPreference.legacyCodingAgentsKey)

        let pref = MessagesPreference(defaults: defaults)
        #expect(pref.enabled == true)
        #expect(pref.shows == true)
        #expect(pref.agentsInMessages == false)
        #expect(pref.codingAgentsInMessages == true)

        // Legacy keys are migrated to neutral keys on read.
        #expect(defaults.bool(forKey: MessagesPreference.enabledKey) == true)
        #expect(defaults.object(forKey: MessagesPreference.legacyEnabledKey) == nil)
        #expect(defaults.bool(forKey: MessagesPreference.agentsOffKey) == true)
        #expect(defaults.object(forKey: MessagesPreference.legacyAgentsOffKey) == nil)
        #expect(defaults.bool(forKey: MessagesPreference.codingAgentsKey) == true)
        #expect(defaults.object(forKey: MessagesPreference.legacyCodingAgentsKey) == nil)
    }

    @Test("MessagesPreference toggles individual messaging sources")
    @MainActor func preferenceTracksDisabledSources() {
        let (defaults, suite) = freshDefaults()
        defer { defaults.removePersistentDomain(forName: suite) }

        let pref = MessagesPreference(defaults: defaults)
        #expect(pref.enabled == false)
        #expect(pref.shows == false)
        #expect(pref.isSourceEnabled("work_chat") == true)
        #expect(pref.isSourceEnabled("community_dm") == true)

        pref.setSource("community_dm", enabled: false)
        #expect(pref.isSourceEnabled("community_dm") == false)
        #expect(pref.isSourceEnabled("work_chat") == true)

        let reloaded = MessagesPreference(defaults: defaults)
        #expect(reloaded.isSourceEnabled("community_dm") == false)
        #expect(reloaded.isSourceEnabled("work_chat") == true)

        reloaded.setSource("community_dm", enabled: true)
        #expect(reloaded.isSourceEnabled("community_dm") == true)
    }

    @Test("MessagesPreference.showsNow mirrors shows without registering observation")
    @MainActor func showsNowReadsWithoutObservationTracking() {
        let (defaults, suite) = freshDefaults()
        defer { defaults.removePersistentDomain(forName: suite) }

        let pref = MessagesPreference(defaults: defaults)
        #expect(pref.shows == false)
        #expect(pref.showsNow == false)

        let observedChange = LockedValue(false)
        let initial = withObservationTracking {
            pref.showsNow
        } onChange: {
            observedChange.value = true
        }
        #expect(initial == false)

        pref.enabled = true
        #expect(!observedChange.value, "reading showsNow must not subscribe the caller to MessagesPreference")
        #expect(pref.shows == true)
        #expect(pref.showsNow == true)
    }

    @Test("MessagingCapabilities handles minimal read-only, explicit send, and v1 compatibility")
    func capabilitiesResolution() {
        let minimal = MessagingCapabilities(capabilities: [])
        #expect(minimal.canSend == false)
        #expect(minimal.canRead == false)
        #expect(minimal.isReadOnly == true)
        #expect(minimal.hasAccounts == false)
        #expect(minimal.hasPinned == false)

        let explicitReadOnly = MessagingCapabilities(capabilities: ["send", "read_only", "read"])
        #expect(explicitReadOnly.canSend == false)
        #expect(explicitReadOnly.isReadOnly == true)
        #expect(explicitReadOnly.canRead == true)

        let interactive = MessagingCapabilities(capabilities: ["send", "read", "pinned", "accounts"])
        #expect(interactive.canSend == true)
        #expect(interactive.canRead == true)
        #expect(interactive.isReadOnly == false)
        #expect(interactive.hasPinned == true)
        #expect(interactive.hasAccounts == true)
        #expect(interactive.hasReactions == false)

        // Existing v1 interactive sources without explicit "send"/"read" keep write/read support.
        let legacyInteractive = MessagingCapabilities(capabilities: ["mentions", "attachments", "reactions"])
        #expect(legacyInteractive.canSend == true)
        #expect(legacyInteractive.canRead == true)
        #expect(legacyInteractive.isReadOnly == false)
    }

    @Test("Multi-source merge isolates identical conversation IDs and supports source filtering")
    func multiSourceMergeAndFilter() {
        var work = LarkConversation(id: "conv-1", name: "Engineering", isGroup: true, unread: 2,
                                    preview: "Deploy ready", sourceID: "work_chat", sourceName: "Work Chat")
        work.updatedAt = Date(timeIntervalSince1970: 200)

        var dm = LarkConversation(id: "conv-1", name: "Alex", isGroup: false, unread: 1,
                                  preview: "Hey there", sourceID: "community_dm", sourceName: "Community DM")
        dm.updatedAt = Date(timeIntervalSince1970: 300)

        #expect(work.key != dm.key)

        let merged = LarkAgentFeed.mergeSources([[work], [dm]])
        #expect(merged.map(\.key) == [dm.key, work.key])

        let allRows = LarkAgentFeed.rows(chats: merged, loaded: merged, more: false,
                                         agents: [], coding: [], query: "", scope: .all, unreadOnly: false)
        #expect(allRows.map(\.id) == [dm.key, work.key])

        let dmOnly = LarkAgentFeed.rows(chats: merged, loaded: merged, more: false,
                                        agents: [], coding: [], query: "", scope: .source("community_dm"), unreadOnly: false)
        #expect(dmOnly.map(\.id) == [dm.key])

        let workOnly = LarkAgentFeed.rows(chats: merged, loaded: merged, more: false,
                                          agents: [], coding: [], query: "", scope: .source("work_chat"), unreadOnly: false)
        #expect(workOnly.map(\.id) == [work.key])
    }

    @Test("Read-only messaging source loads older history without GET /me or passing source ID as account")
    func readOnlySourceOlderHistoryPagingSkipsMeAndAccountParam() async throws {
        let hubURL = URL(string: "https://readonly-history-\(UUID().uuidString.lowercased()).example.test")!
        let config = ServerConfig(url: hubURL, token: "test-token")
        let readOnlySource = try JSON.decoder.decode(
            ExtensionMessagingSource.self,
            from: Data("""
            {"extension":"dm-ext","id":"community_dm","name":"Community DM","capabilities":["read_only"]}
            """.utf8)
        )
        MessagingSources.setSources([readOnlySource], for: hubURL)
        defer { MessagingSources.setSources([], for: hubURL) }

        let recorder = RecordedRequests()

        let api = APIClient(config: config, transport: { request in
            recorder.record(request.path, request.query)
            if request.path.hasSuffix("/me") {
                throw APIError(status: 501, message: "unsupported", fields: ["code": "unsupported"])
            }
            return Data("""
            {
              "messages": [
                {"id":"dm-old","position":"4","sender":{"name":"Alex"},"mine":false,"text":"Earlier update","parts":[{"kind":"text","text":"Earlier update"}]}
              ],
              "has_older": false
            }
            """.utf8)
        }).messaging("community_dm")

        let page = try await api.larkOlderMessages("d8", before: "5", account: nil, topic: false)
        #expect(page.messages.map(\.id) == ["dm-old"])
        #expect(page.hasOlder == false)

        let requests = recorder.items
        #expect(requests.count == 1)
        #expect(requests[0].path == "/api/v1/messaging/community_dm/conversations/d8/messages")
        #expect(requests[0].query["before"] == "5")
        #expect(requests[0].query["account"] == nil)
        #expect(requests[0].query["account_id"] == nil)
        #expect(!requests.contains(where: { $0.path.hasSuffix("/me") }))
    }

    @Test("Interactive messaging source still verifies GET /me ownership during older history paging")
    func interactiveSourceOlderHistoryVerifiesAccountAndIsolatesUserCacheBySource() async throws {
        let hubURL = URL(string: "https://interactive-history-\(UUID().uuidString.lowercased()).example.test")!
        let config = ServerConfig(url: hubURL, token: "test-token")
        let workSource = try JSON.decoder.decode(
            ExtensionMessagingSource.self,
            from: Data("""
            {"extension":"work-ext","id":"work_chat","name":"Work Chat","capabilities":["send","read"]}
            """.utf8)
        )
        let teamSource = try JSON.decoder.decode(
            ExtensionMessagingSource.self,
            from: Data("""
            {"extension":"team-ext","id":"team_chat","name":"Team Chat","capabilities":["send","read"]}
            """.utf8)
        )
        MessagingSources.setSources([workSource, teamSource], for: hubURL)
        defer { MessagingSources.setSources([], for: hubURL) }

        let apiWork = APIClient(config: config, transport: { request in
            if request.path == "/api/v1/messaging/work_chat/me" {
                return Data("{\"user_id\":\"user-work\"}".utf8)
            }
            if request.path == "/api/v1/messaging/team_chat/me" {
                return Data("{\"user_id\":\"user-team\"}".utf8)
            }
            #expect(request.query["before"] == "40")
            #expect(request.query["account"] == nil)
            return Data("""
            {
              "messages": [
                {"id":"w-old","position":"39","sender":{"name":"Taylor"},"mine":false,"text":"Older note","parts":[{"kind":"text","text":"Older note"}]}
              ],
              "has_older": false
            }
            """.utf8)
        }).messaging("work_chat")

        let okPage = try await apiWork.larkOlderMessages("w10", before: "40", account: "user-work", topic: false)
        #expect(okPage.messages.map(\.id) == ["w-old"])

        // Mismatched account (e.g., source id passed by mistake or switched account) must still fail with lark_account_changed.
        do {
            _ = try await apiWork.larkOlderMessages("w10", before: "40", account: "work_chat", topic: false)
            Issue.record("Expected lark_account_changed when account does not match GET /me user_id")
        } catch let error as APIError {
            #expect(error.code == "lark_account_changed")
        }

        // Cached user_id for work_chat must not leak into team_chat on the same hub.
        let apiTeam = apiWork.messaging("team_chat")
        let teamUser = try await apiTeam.messagingUser("team_chat")
        #expect(teamUser == "user-team")
    }

    @Test("AppTab.messages acts as first-class tab while preserving legacy .feishu alias and persisted rawValue")
    @MainActor func firstClassMessagesTabAndShellRouting() {
        #expect(AppTab.messages == .feishu)
        #expect(AppTab(rawValue: "feishu") == .messages)

        let model = AppModel()
        model.selectedTab = .messages
        let shell = ShellState(page: ShellState.index(for: .messages), pageCount: 3)
        shell.attach(to: model)
        defer { shell.detach(from: model) }
        #expect(shell.page == 2)
        #expect(shell.messagesBuilt)
        shell.messagesAtRoot = false
        #expect(!shell.atRoot)
        #expect(ShellState.tab(for: 2) == .messages)

        let pad = PadRouter(unified: true)
        pad.attach(to: model)
        defer { pad.detach(from: model) }
        model.selectedTab = .messages
        #expect(pad.request?.page == .messages)
    }

    @Test("LarkChatView.client preserves non-primary messaging source for outbox sends and chat-scoped actions")
    @MainActor func chatClientPreservesExplicitNonPrimarySource() throws {
        let hubURL = URL(string: "https://multisource-send-\(UUID().uuidString.lowercased()).example.test")!
        let base = APIClient(config: ServerConfig(url: hubURL, token: "test-token"))
        let primary = try JSON.decoder.decode(
            ExtensionMessagingSource.self,
            from: Data("""
            {"extension":"ext-primary","id":"primary_chat","name":"Primary Chat","capabilities":["send","read"]}
            """.utf8)
        )
        let secondary = try JSON.decoder.decode(
            ExtensionMessagingSource.self,
            from: Data("""
            {"extension":"ext-work","id":"work_chat","name":"Work Chat","capabilities":["send","read"]}
            """.utf8)
        )
        MessagingSources.setSources([primary, secondary], for: hubURL)
        defer { MessagingSources.setSources([], for: hubURL) }

        let client = LarkChatView.client(base, manager: nil, account: nil, source: "work_chat")
        #expect(client?.messagingSource == "work_chat")
    }

    @Test("MessagingMultiSourceModel.refresh preserves loaded pages across sync refreshes")
    @MainActor func multiSourceRefreshPreservesLoadedPages() async throws {
        let hubURL = URL(string: "https://multisource-pages-\(UUID().uuidString.lowercased()).example.test")!
        let config = ServerConfig(url: hubURL, token: "test-token")
        let workSource = try JSON.decoder.decode(
            ExtensionMessagingSource.self,
            from: Data("""
            {"extension":"ext-work","id":"work_chat","name":"Work Chat","capabilities":["send","read"]}
            """.utf8)
        )
        MessagingSources.setSources([workSource], for: hubURL)
        defer { MessagingSources.setSources([], for: hubURL) }

        let recorder = RecordedRequests()
        let revision = LockedValue(1)

        let model = MessagingMultiSourceModel(config: config) { cfg, account, sourceID in
            APIClient(config: cfg, transport: { request in
                recorder.record(request.path, request.query)
                if request.path == "/api/v1/messaging/work_chat/me" {
                    return Data("{\"user_id\":\"user-work\"}".utf8)
                }
                let rev = revision.value
                let cursor = request.query["cursor"] ?? ""
                if cursor.isEmpty {
                    return Data("""
                    {
                      "conversations": [
                        {"id":"c1","kind":"direct","name":"Alpha","unread":1,"preview":"Alpha v\(rev)","updated_at":"2026-11-28T10:00:00Z"}
                      ],
                      "next_cursor": "p2"
                    }
                    """.utf8)
                }
                if cursor == "p2" {
                    return Data("""
                    {
                      "conversations": [
                        {"id":"c2","kind":"direct","name":"Beta","unread":0,"preview":"Beta v\(rev)","updated_at":"2026-11-28T09:00:00Z"}
                      ],
                      "next_cursor": "p3"
                    }
                    """.utf8)
                }
                throw APIError(status: 400, message: "unexpected cursor \(cursor)")
            }).lark(account).messaging(sourceID)
        }

        await model.configure(config: config, sources: [workSource])
        #expect(model.conversations.map(\.id) == ["c1"])
        #expect(model.hasMore)

        await model.more()
        #expect(model.conversations.map(\.id) == ["c1", "c2"])
        #expect(model.hasMore)

        revision.value = 2
        recorder.reset()
        await model.refresh()

        #expect(model.conversations.map(\.id) == ["c1", "c2"])
        #expect(model.conversations.first(where: { $0.id == "c1" })?.preview == "Alpha v2")
        #expect(model.conversations.first(where: { $0.id == "c2" })?.preview == "Beta v2")
        #expect(model.hasMore)
        #expect(model.hasMore(for: "work_chat"))
        let conversationCursors = recorder.items
            .filter { $0.path == "/api/v1/messaging/work_chat/conversations" }
            .map { $0.query["cursor"] ?? "" }
        #expect(conversationCursors == ["", "p2"])
    }

    @Test("MessagingMultiSourceModel.refresh preserves pinned snapshot on transient error and clears on empty success")
    @MainActor func multiSourceRefreshPreservesPinnedOnTransientFailure() async throws {
        let hubURL = URL(string: "https://multisource-pinned-\(UUID().uuidString.lowercased()).example.test")!
        let config = ServerConfig(url: hubURL, token: "test-token")
        let workSource = try JSON.decoder.decode(
            ExtensionMessagingSource.self,
            from: Data("""
            {"extension":"ext-work","id":"work_chat","name":"Work Chat","capabilities":["send","read","pinned"]}
            """.utf8)
        )
        MessagingSources.setSources([workSource], for: hubURL)
        defer { MessagingSources.setSources([], for: hubURL) }

        let pinnedMode = LockedValue(PinnedReplyMode.populated)

        let model = MessagingMultiSourceModel(config: config) { cfg, account, sourceID in
            APIClient(config: cfg, transport: { request in
                if request.path == "/api/v1/messaging/work_chat/me" {
                    return Data("{\"user_id\":\"user-work\"}".utf8)
                }
                if request.path == "/api/v1/messaging/work_chat/pinned" {
                    switch pinnedMode.value {
                    case .populated:
                        return Data("""
                        {
                          "conversations": [
                            {"id":"p1","kind":"group","name":"Pinned Team","pinned":true,"unread":0,"preview":"Pinned note","updated_at":"2026-11-28T11:00:00Z"}
                          ]
                        }
                        """.utf8)
                    case .failTransient:
                        throw APIError(status: 503, message: "temporarily unavailable")
                    case .empty:
                        return Data("{\"conversations\":[]}".utf8)
                    }
                }
                return Data("""
                {
                  "conversations": [
                    {"id":"c1","kind":"direct","name":"Regular","unread":0,"preview":"Latest","updated_at":"2026-11-28T10:00:00Z"}
                  ],
                  "next_cursor": ""
                }
                """.utf8)
            }).lark(account).messaging(sourceID)
        }

        await model.configure(config: config, sources: [workSource])
        #expect(model.pinned.map(\.id) == ["p1"])
        #expect(model.conversations.map(\.id) == ["c1"])
        #expect(!model.failed)
        #expect(!model.hasMore)

        pinnedMode.value = .failTransient
        await model.refresh()
        #expect(model.pinned.map(\.id) == ["p1"])
        #expect(model.conversations.map(\.id) == ["c1"])
        #expect(!model.failed)

        pinnedMode.value = .empty
        await model.refresh()
        #expect(model.pinned.isEmpty)
        #expect(model.conversations.map(\.id) == ["c1"])
        #expect(!model.failed)
    }

    @Test("LarkSync.received routes source-scoped pushes to matching open chats while isolating sources and keeping legacy compatibility")
    @MainActor func larkSyncRoutesSourceScopedRealtimePushes() async {
        let sync = LarkSync(persisted: false)
        let workConv = LarkConversation(id: "conv-1", name: "Work", isGroup: false, sourceID: "work_chat", sourceName: "Work Chat")
        let dmConv = LarkConversation(id: "conv-1", name: "DM", isGroup: false, sourceID: "community_dm", sourceName: "Community DM")
        let legacyConv = LarkConversation(id: "conv-1", name: "Legacy", isGroup: false)

        let workStream = sync.changes(of: workConv.key)
        let dmStream = sync.changes(of: dmConv.key)
        let legacyStream = sync.changes(of: legacyConv.key)
        let listStream = sync.listChanges()

        let dmCount = LockedValue(0)
        let dmWatcher = Task { @MainActor in
            for await _ in dmStream {
                dmCount.value += 1
            }
        }
        defer { dmWatcher.cancel() }
        await Task.yield()

        // Source-scoped push wakes the matching work_chat listener and preserves source in list change without waking community_dm.
        sync.received(["conv-1"], source: "work_chat")
        var workIter = workStream.makeAsyncIterator()
        #expect(await workIter.next() != nil)
        var listIter = listStream.makeAsyncIterator()
        #expect(await listIter.next() == LarkListChange(feeds: [.init(id: "conv-1", account: nil, source: "work_chat")]))
        await Task.yield()
        #expect(dmCount.value == 0)

        // Push for community_dm wakes community_dm's listener cleanly.
        let dmDirectStream = sync.changes(of: dmConv.key)
        sync.received(["conv-1"], source: "community_dm")
        var dmIter = dmDirectStream.makeAsyncIterator()
        #expect(await dmIter.next() != nil)
        #expect(await listIter.next() == LarkListChange(feeds: [.init(id: "conv-1", account: nil, source: "community_dm")]))

        // Primary messaging source with includeUnscoped wakes both source-scoped and unscoped listeners for the same account.
        let scopedPrimary = sync.changes(of: LarkConversation.key("conv-2", account: 2, sourceID: "lark"))
        let unscopedPrimary = sync.changes(of: LarkConversation.key("conv-2", account: 2))
        sync.received(["conv-2"], account: 2, source: "lark", includeUnscoped: true)
        var scopedIter = scopedPrimary.makeAsyncIterator()
        var unscopedIter = unscopedPrimary.makeAsyncIterator()
        #expect(await scopedIter.next() != nil)
        #expect(await unscopedIter.next() != nil)

        // Legacy `/api/v1/lark` push without source still wakes unscoped legacy listeners.
        sync.received(["conv-1"])
        var legacyIter = legacyStream.makeAsyncIterator()
        #expect(await legacyIter.next() != nil)
    }
}
