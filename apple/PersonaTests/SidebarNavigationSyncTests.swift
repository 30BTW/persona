#if os(iOS) && canImport(PersonaNavigationSchedules)
import Foundation
import PersonaNavigationSchedules
import PersonaWire
import Testing
@testable import Persona

@MainActor @Suite(.serialized) struct SidebarNavigationSyncTests {
    private static let path = "/api/v1/navigation"

    @Test func readReorderVisibilitySaveAndSyncHubVisibility() async throws {
        let hub = FakeHub()
        hub.on("GET", Self.path, json: #"""
            {"start":"home","pages":{"order":["home","routines","inbox","todos","p:demo/notes"],"shown":["routines"],"hidden":["todos"],"more":true,"groups":[{"id":"work","title":"Work"}],"assign":{"routines":"work"},"removed":["old"]}}
            """#)
        var savedBody: [String: Any]?
        hub.on("PUT", Self.path) { req in
            let body = try #require(req.body)
            savedBody = try #require(JSONSerialization.jsonObject(with: body) as? [String: Any])
            return body
        }

        let controller = SidebarNavigationController()
        var syncedHidden: Set<HubNavigationPage> = []
        controller.onConfirmedChange = { arrangement, _, _ in
            syncedHidden = SidebarNavigationCatalog.hiddenHubPages(in: arrangement)
        }
        let linkToken = NSObject()
        controller.bind(group: "", linkID: ObjectIdentifier(linkToken), api: hub.client, hasFullAccess: true)
        await controller.refresh()?.value

        #expect(controller.snapshot.access == .editable)
        #expect(controller.canEdit)
        #expect(syncedHidden == [.todos])

        let catalog = SidebarNavigationCatalog.availablePages(
            hasMessages: false,
            hasStarred: false,
            hasTodos: true,
            todosSplit: false,
            hasPersonalTodos: false,
            hasHealth: false,
            extensionPages: []
        )
        #expect(!catalog.contains { $0.id.rawValue == "settings" }, "Settings stays outside the editable catalog")
        let ordered = SidebarNavigationCatalog.orderedCatalog(catalog, using: controller.confirmedArrangement)
        #expect(ordered.map(\.id.rawValue).prefix(3).elementsEqual(["routines", "inbox", "todos"]))

        // Apply reorder + explicit visibility changes; local draft updates immediately.
        let newOrder = [
            SidebarNavigationCatalog.inbox,
            SidebarNavigationCatalog.routines,
            SidebarNavigationCatalog.todos,
            SidebarNavigationCatalog.knowledge,
            SidebarNavigationCatalog.machines,
        ]
        let reorderTask = controller.apply(.reorder(newOrder))
        let hideInboxTask = controller.apply(.setVisibility(SidebarNavigationCatalog.inbox, .hidden))
        let resetTodosTask = controller.apply(.setVisibility(SidebarNavigationCatalog.todos, .automatic))
        #expect(controller.snapshot.hasDraft)
        #expect(controller.snapshot.arrangement.visibility(of: SidebarNavigationCatalog.inbox) == .hidden)
        #expect(controller.snapshot.arrangement.visibility(of: SidebarNavigationCatalog.todos) == .automatic)
        await reorderTask?.value
        await hideInboxTask?.value
        await resetTodosTask?.value

        await controller.save()?.value
        #expect(!controller.snapshot.hasDraft)
        #expect(controller.snapshot.saveFailure == nil)
        #expect(syncedHidden == [.inbox])

        let sent = try #require(savedBody)
        #expect(Set(sent.keys) == ["pages"], "PUT carries only the pages field")
        let pages = try #require(sent["pages"] as? [String: Any])
        #expect((pages["order"] as? [String])?.first == "home", "Unavailable IDs retain their saved slots")
        #expect((pages["order"] as? [String])?.contains("p:demo/notes") == true)
        #expect(pages["hidden"] as? [String] == ["inbox"])
        #expect(pages["more"] as? Bool == true)
        #expect(pages["removed"] as? [String] == ["old"])
    }

    @Test func discardDraftRevertsUncommittedEdits() async {
        let hub = FakeHub()
        hub.on("GET", Self.path, json: #"{"pages":{"order":["inbox","todos"],"shown":[],"hidden":[]}}"#)

        let controller = SidebarNavigationController()
        controller.bind(group: "", linkID: nil, api: hub.client, hasFullAccess: true)
        await controller.refresh()?.value

        await controller.apply(.setVisibility(SidebarNavigationCatalog.inbox, .hidden))?.value
        #expect(controller.snapshot.hasDraft)
        #expect(controller.snapshot.arrangement.visibility(of: SidebarNavigationCatalog.inbox) == .hidden)

        await controller.discardDraft()?.value
        #expect(!controller.snapshot.hasDraft)
        #expect(controller.snapshot.arrangement == controller.snapshot.confirmedArrangement)
        #expect(controller.snapshot.arrangement.visibility(of: SidebarNavigationCatalog.inbox) == .automatic)
        #expect(hub.sent("PUT", Self.path).isEmpty)
    }

    @Test(arguments: [404, 405]) func oldHubFallbackOnReadAndWrite(status: Int) async {
        let readHub = FakeHub()
        readHub.on("GET", Self.path) { _ in throw APIError(status: status, message: "Not Found") }
        let readController = SidebarNavigationController()
        readController.bind(group: "", linkID: nil, api: readHub.client, hasFullAccess: true)
        await readController.refresh()?.value
        #expect(readController.snapshot.access == .unavailable)
        #expect(!readController.canEdit)
        #expect(readController.snapshot.refreshFailure == nil)

        // GET succeeds, PUT returns 404/405 -> readOnly, keeping readable choices and unsaved draft.
        let writeHub = FakeHub()
        writeHub.on("GET", Self.path, json: #"{"pages":{"order":["routines","inbox"],"shown":[],"hidden":[]}}"#)
        writeHub.on("PUT", Self.path) { _ in throw APIError(status: status, message: "Not Allowed") }
        let writeController = SidebarNavigationController()
        writeController.bind(group: "", linkID: nil, api: writeHub.client, hasFullAccess: true)
        await writeController.refresh()?.value
        await writeController.apply(.setVisibility(SidebarNavigationCatalog.inbox, .hidden))?.value
        await writeController.save()?.value
        #expect(writeController.snapshot.access == .readOnly)
        #expect(!writeController.canEdit)
        #expect(writeController.snapshot.hasDraft)
        #expect(writeController.snapshot.confirmedArrangement.order.map(\.rawValue) == ["routines", "inbox"])
    }

    @Test func restrictedAccessRoleBlocksEditingEvenWhenHubIsEditable() async {
        let hub = FakeHub()
        hub.on("GET", Self.path, json: #"{"pages":{"order":["inbox","todos"],"shown":[],"hidden":[]}}"#)

        let controller = SidebarNavigationController()
        controller.bind(group: "", linkID: nil, api: hub.client, hasFullAccess: false)
        await controller.refresh()?.value
        #expect(controller.snapshot.access == .editable)
        #expect(!controller.canEdit)
        #expect(controller.apply(.setVisibility(SidebarNavigationCatalog.inbox, .hidden)) == nil)
        #expect(!controller.snapshot.hasDraft)
    }

    @Test func webSocketNavigationEventsRefreshOnlyMatchingLinkAndPagesPayload() async throws {
        let hub = FakeHub()
        var version = 1
        hub.on("GET", Self.path) { _ in
            if version == 1 {
                return Data(#"{"pages":{"order":["inbox","todos"],"shown":[],"hidden":[]}}"#.utf8)
            }
            return Data(#"{"pages":{"order":["todos","inbox"],"shown":[],"hidden":["routines"]}}"#.utf8)
        }

        let controller = SidebarNavigationController()
        let activeLink = NSObject()
        let otherLink = NSObject()
        controller.bind(group: "primary", linkID: ObjectIdentifier(activeLink), api: hub.client, hasFullAccess: true)
        await controller.refresh()?.value
        #expect(hub.sent("GET", Self.path).count == 1)

        // Start/overview-only event leaves sidebar untouched.
        let startOnly = Data(#"{"type":"navigation","start":"inbox","overview":[]}"#.utf8)
        guard case .navigation(let decodedStart)? = ServerEvent.decode(startOnly) else {
            Issue.record("Expected ServerEvent.navigation")
            return
        }
        version = 2
        await controller.receiveWebSocketFrame(decodedStart, group: "primary", linkID: ObjectIdentifier(activeLink))?.value
        #expect(hub.sent("GET", Self.path).count == 1)

        // Pages event from a different link or group is ignored.
        let pagesFrame = Data(#"{"type":"navigation","pages":{"order":["todos","inbox"],"hidden":["routines"]}}"#.utf8)
        #expect(controller.receiveWebSocketFrame(pagesFrame, group: "secondary", linkID: ObjectIdentifier(activeLink)) == nil)
        #expect(controller.receiveWebSocketFrame(pagesFrame, group: "primary", linkID: ObjectIdentifier(otherLink)) == nil)
        #expect(hub.sent("GET", Self.path).count == 1)

        // Matching link + pages payload triggers fresh GET and updates confirmed arrangement.
        await controller.receiveWebSocketFrame(pagesFrame, group: "primary", linkID: ObjectIdentifier(activeLink))?.value
        #expect(hub.sent("GET", Self.path).count == 2)
        #expect(controller.confirmedArrangement.order.map(\.rawValue) == ["todos", "inbox"])
        #expect(controller.confirmedArrangement.visibility(of: SidebarNavigationCatalog.routines) == .hidden)
    }

    @Test func rebindingDropsStaleAsyncResponsesFromPreviousHub() async {
        let first = FakeHub(), second = FakeHub()
        let gate = AsyncGate()
        first.onAsync("GET", Self.path) { _ in await gate.wait() }
        second.on("GET", Self.path, json: #"{"pages":{"order":["kb","inbox"],"shown":[],"hidden":["inbox"]}}"#)

        let controller = SidebarNavigationController()
        let firstLink = NSObject(), secondLink = NSObject()
        controller.bind(group: "first", linkID: ObjectIdentifier(firstLink), api: first.client, hasFullAccess: true)
        let staleRefresh = controller.refresh()
        await gate.arrived()

        // Switch hub before first read completes.
        controller.bind(group: "second", linkID: ObjectIdentifier(secondLink), api: second.client, hasFullAccess: true)
        await controller.refresh()?.value
        #expect(controller.confirmedArrangement.visibility(of: SidebarNavigationCatalog.inbox) == .hidden)

        // Old hub responds late; it must not overwrite the new hub's snapshot.
        gate.resume(Data(#"{"pages":{"order":["todos"],"shown":["inbox"],"hidden":[]}}"#.utf8))
        await staleRefresh?.value
        #expect(controller.confirmedArrangement.order.map(\.rawValue) == ["kb", "inbox"])
        #expect(controller.confirmedArrangement.visibility(of: SidebarNavigationCatalog.inbox) == .hidden)
    }

    @Test func omissionsAndEnabledOptInControlSidebarAndMoreWithoutChangingAccess() async throws {
        let hub = FakeHub()
        let layout = #"""
            {"shown":["inbox"],"hidden":["routines","kb"],"groups":[{"id":"work"}],"assign":{"inbox":"work"}}
            """#
        hub.on("GET", Self.path, json: #"""
            {"pages":\#(layout),"sidebar_omitted":["settings","inbox","routines","machines","home","messages","published","persona"],"sidebar_enabled":["todos","kb","inbox","settings"]}
            """#)
        let controller = SidebarNavigationController()
        controller.bind(group: "", linkID: nil, api: hub.client)
        let event = Data(#"{"type":"navigation","sidebar_omitted":["inbox"]}"#.utf8)
        guard case .navigation(let frame)? = ServerEvent.decode(event) else {
            Issue.record("Expected a sidebar-only navigation event")
            return
        }
        await controller.receiveWebSocketFrame(frame, group: "", linkID: nil)?.value
        let omitted = controller.snapshot.sidebarOmitted
        let enabled = controller.snapshot.sidebarEnabled
        let arrangement = controller.confirmedArrangement
        // Settings is now an ordinary omittable/opt-in key under navigation_sidebar_visibility_v2.
        #expect(omitted.contains(NavigationPageID(rawValue: "settings")))
        #expect(enabled.contains(NavigationPageID(rawValue: "settings")))
        #expect(SidebarNavigationCatalog.hiddenHubPages(in: arrangement) == [.routines])
        #expect(arrangement.assign?["inbox"] == "work")
        #expect(arrangement.visibility(of: SidebarNavigationCatalog.inbox) == .shown)
        let pages = SidebarNavigationCatalog.availablePages(
            hasMessages: true, hasStarred: false, hasTodos: true, todosSplit: false,
            hasPersonalTodos: false, hasHealth: false, extensionPages: []
        )
        // Fresh/empty sidebar_enabled hides all built-in pages (never inferred from pages.shown).
        #expect(SidebarNavigationCatalog.visiblePages(pages, using: arrangement, sidebarOmitted: [], sidebarEnabled: []).isEmpty)
        let visible = SidebarNavigationCatalog.visiblePages(pages, using: arrangement, sidebarOmitted: omitted, sidebarEnabled: enabled)
        #expect(visible.map(\.id) == [SidebarNavigationCatalog.todos])
        #expect(SidebarNavigationCatalog.resolve(SidebarNavigationCatalog.inbox, in: pages) != nil)

        func card(_ id: String) -> MorePage.Card {
            .init(id: id, title: id, symbol: Theme.Icon.inbox, color: Theme.Hue.orange, target: .route(.inbox))
        }
        let main = ["home", "inbox", "messages", "published-pages", "todos", "p:notes/index"].map(card)
        #expect(!SidebarNavigationCatalog.showsEntry("assistant", omitting: omitted, enabling: enabled))
        // Settings is omitted here, so the sidebar Settings row is hidden (footer/top-bar recovery stays reachable).
        #expect(!SidebarNavigationCatalog.showsEntry("settings", omitting: omitted, enabling: enabled))
        #expect(!SidebarNavigationCatalog.showsEntry("settings", omitting: [], enabling: []))
        #expect(SidebarNavigationCatalog.showsEntry("settings", omitting: [], enabling: [SidebarNavigationCatalog.settings]))
        let more = MorePage.visibleCards(main: main, away: ["routines", "kb"].map(card), omitting: omitted, enabling: enabled)
        #expect(more.main.map(\.id) == ["todos", "p:notes/index"])
        #expect(more.away.map(\.id) == ["kb"])

        // Restoring a row alone must not publish a change to legacy page visibility.
        controller.onConfirmedChange = { _, _, _ in Issue.record("Unexpected change to page access") }
        hub.on("GET", Self.path, json: #"{"pages":\#(layout),"sidebar_omitted":[],"sidebar_enabled":["todos","kb","settings"]}"#)
        await controller.receiveWebSocketFrame(frame, group: "", linkID: nil)?.value
        #expect(controller.snapshot.sidebarOmitted.isEmpty)
        #expect(controller.snapshot.sidebarEnabled == [SidebarNavigationCatalog.todos, SidebarNavigationCatalog.knowledge, SidebarNavigationCatalog.settings])
        #expect(controller.confirmedArrangement == arrangement)
    }

    @Test func sidebarEntryWritesSupportV1AndV2IncludingSettingsAndReset() async throws {
        let hub = FakeHub()
        let v1: Set<String> = ["navigation_sidebar_visibility_v1"]
        let v2: Set<String> = ["navigation_sidebar_visibility_v1", "navigation_sidebar_visibility_v2"]
        hub.on("GET", Self.path, json: #"{"pages":{"hidden":["todos"]},"sidebar_omitted":["inbox"],"sidebar_enabled":[]}"#)
        hub.on("PATCH", Self.path) { req in
            let fields = try JSONDecoder().decode([String: String].self, from: try #require(req.body))
            switch fields["op"] {
            case "enable_page":
                return Data("{\"sidebar_enabled\":[\"\(fields["page"] ?? "")\"]}".utf8)
            case "disable_page":
                return Data(#"{"sidebar_enabled":[]}"#.utf8)
            case "restore_page":
                return Data(#"{"sidebar_omitted":[]}"#.utf8)
            default:
                return Data(#"{"sidebar_omitted":["settings"]}"#.utf8)
            }
        }
        hub.on("PUT", Self.path, json: #"{"sidebar_enabled":[],"sidebar_omitted":[]}"#)

        let controller = SidebarNavigationController()
        let inbox = SidebarNavigationCatalog.inbox
        controller.bind(group: "", linkID: nil, api: hub.client, hasFullAccess: false)
        await controller.refresh()?.value
        #expect(controller.updateSidebar(.restore, page: inbox, features: v1) == nil)
        #expect(controller.updateSidebar(.enable, page: inbox, features: v2) == nil)

        controller.bind(group: "", linkID: nil, api: hub.client)
        await controller.refresh()?.value
        #expect(controller.updateSidebar(.restore, page: inbox, features: []) == nil)
        #expect(controller.updateSidebar(.enable, page: inbox, features: v1) == nil)
        #expect(hub.sent("PATCH", Self.path).isEmpty)

        // Enabling an omitted built-in page sends enable_page + restore_page.
        let enableInbox = controller.setPageVisible(inbox, visible: true, features: v2)
        #expect(controller.updatingEntry == inbox)
        #expect(controller.updateSidebar(.restore, page: inbox, features: v2) == nil)
        await enableInbox?.value
        let patches = hub.sent("PATCH", Self.path)
        #expect(patches.count == 2)
        #expect(try JSONDecoder().decode([String: String].self, from: try #require(patches[0].body)) == ["op": "enable_page", "page": "inbox"])
        #expect(try JSONDecoder().decode([String: String].self, from: try #require(patches[1].body)) == ["op": "restore_page", "page": "inbox"])
        #expect(controller.snapshot.sidebarEnabled == [inbox])
        #expect(controller.snapshot.sidebarOmitted.isEmpty)
        #expect(controller.confirmedArrangement.hidden == [SidebarNavigationCatalog.todos])
        #expect(hub.sent("PUT", Self.path).isEmpty)

        // Settings can be enabled and disabled just like any other built-in page.
        await controller.setPageVisible(SidebarNavigationCatalog.settings, visible: true, features: v2)?.value
        #expect(controller.snapshot.sidebarEnabled == [SidebarNavigationCatalog.settings])

        // Reset to defaults PUTs {"sidebar_enabled": [], "sidebar_omitted": []} without touching pages.
        await controller.resetSidebarVisibility(features: v2)?.value
        let resetReq = try #require(hub.sent("PUT", Self.path).last)
        let resetBody = try #require(resetReq.body)
        let resetObj = try #require(JSONSerialization.jsonObject(with: resetBody) as? [String: Any])
        #expect(Set(resetObj.keys) == ["sidebar_enabled", "sidebar_omitted"])
        #expect(resetObj["sidebar_enabled"] as? [String] == [])
        #expect(resetObj["sidebar_omitted"] as? [String] == [])
        #expect(controller.snapshot.sidebarEnabled.isEmpty)
        #expect(controller.snapshot.sidebarOmitted.isEmpty)
        #expect(controller.confirmedArrangement.hidden == [SidebarNavigationCatalog.todos])
    }

    @Test func sidebarEntryFailureAndStaleRetryCannotChangeAnotherHub() async {
        let hub = FakeHub(), next = FakeHub()
        let features: Set<String> = ["navigation_sidebar_visibility_v1"]
        hub.on("GET", Self.path, json: #"{"sidebar_omitted":["inbox"]}"#)
        hub.on("PATCH", Self.path) { _ in throw APIError(status: 503, message: "Unavailable") }
        let controller = SidebarNavigationController()
        controller.bind(group: "first", linkID: nil, api: hub.client)
        await controller.refresh()?.value
        let inbox = SidebarNavigationCatalog.inbox
        await controller.updateSidebar(.restore, page: inbox, features: features)?.value
        #expect(controller.sidebarFailure == .httpStatus(503))
        #expect(controller.snapshot.sidebarOmitted == [inbox])
        let gate = AsyncGate()
        hub.onAsync("PATCH", Self.path) { _ in await gate.wait() }
        let retry = controller.updateSidebar(.restore, page: inbox, features: features)
        await gate.arrived()
        next.on("GET", Self.path, json: #"{"sidebar_omitted":["routines"]}"#)
        controller.bind(group: "second", linkID: nil, api: next.client)
        await controller.refresh()?.value
        gate.resume(Data(#"{"sidebar_omitted":[]}"#.utf8))
        await retry?.value
        #expect(controller.sidebarFailure == nil)
        #expect(controller.updatingEntry == nil)
        #expect(controller.snapshot.sidebarOmitted == [SidebarNavigationCatalog.routines])
    }

    @Test func sidebarEditorSeparatesHiddenShortcutsFromPageAccessAndOrder() {
        let pages = SidebarNavigationCatalog.availablePages(hasMessages: false, hasStarred: false, hasTodos: true,
                                                           todosSplit: false, hasPersonalTodos: false, hasHealth: false, extensionPages: [])
        let inbox = SidebarNavigationCatalog.inbox
        let todos = SidebarNavigationCatalog.todos
        let home = NavigationPageID(rawValue: "home")
        let settings = SidebarNavigationCatalog.settings
        let arrangement = NavigationArrangement(order: [inbox, todos], hidden: [todos])

        // Default (empty sidebar_enabled): all built-in pages (including settings) live in `hidden`.
        let freshEditor = SidebarNavigationCatalog.EditorPages(pages, arrangement: arrangement, omitted: [], enabled: [])
        #expect(freshEditor.pages.isEmpty)
        #expect(freshEditor.hidden.contains { $0.id == inbox })
        #expect(freshEditor.hidden.contains { $0.id == todos })
        #expect(freshEditor.hidden.contains { $0.id == home })
        #expect(freshEditor.hidden.contains { $0.id == settings })

        // Explicitly enabled pages move into `pages`, unless also listed in `omitted`.
        // Fixed destinations (e.g. settings, home) do not expose arrangement controls (`supportsArrangement == false`).
        let editor = SidebarNavigationCatalog.EditorPages(
            pages,
            arrangement: arrangement,
            omitted: [inbox, home],
            enabled: [inbox, todos, home, settings]
        )
        #expect(editor.pages.map(\.id) == [todos, settings])
        #expect(editor.pages.first(where: { $0.id == todos })?.supportsArrangement == true)
        #expect(editor.pages.first(where: { $0.id == settings })?.supportsArrangement == false)
        #expect(editor.hidden.first(where: { $0.id == home })?.supportsArrangement == false)
        #expect(editor.hidden.contains { $0.id == inbox })
        #expect(editor.hidden.contains { $0.id == home })
        #expect(!editor.pages.contains { $0.id == inbox })
    }

    @Test func demoModeAllowsLocalSidebarVisibilityTogglingAndReset() {
        let controller = SidebarNavigationController()
        let demoAPI = APIClient(config: .demo)
        controller.bind(group: "demo", linkID: nil, api: demoAPI, hasFullAccess: false)
        #expect(controller.isDemoMode)
        #expect(!controller.isBound)
        #expect(controller.canToggleLocalSidebarVisibility(features: []))
        #expect(controller.effectiveSidebarEnabled(features: []).isEmpty)

        _ = controller.setPageVisible(SidebarNavigationCatalog.inbox, visible: true, features: [])
        _ = controller.setPageVisible(SidebarNavigationCatalog.settings, visible: true, features: [])
        #expect(controller.effectiveSidebarEnabled(features: []) == [SidebarNavigationCatalog.inbox, SidebarNavigationCatalog.settings])

        _ = controller.setPageVisible(SidebarNavigationCatalog.inbox, visible: false, features: [])
        #expect(controller.effectiveSidebarEnabled(features: []) == [SidebarNavigationCatalog.settings])

        _ = controller.resetSidebarVisibility(features: [])
        #expect(controller.effectiveSidebarEnabled(features: []).isEmpty)
    }

    @Test func coldOfflineStartupRestoresCachedSyncedEnabledPagesBeforeHello() async throws {
        let group = "cached-v2-\(UUID().uuidString)"
        let syncedKey = SidebarNavigationController.syncedCacheKey(group: group)
        let localKey = SidebarNavigationController.localEnabledCacheKey(group: group)
        defer {
            StateCache.remove(syncedKey)
            StateCache.remove(localKey)
        }

        // 1. First session negotiates v2 and syncs sidebar_enabled = [inbox, kb].
        let hub = FakeHub()
        hub.on("GET", Self.path, json: #"{"pages":{"order":[],"shown":[],"hidden":[]},"sidebar_enabled":["inbox","kb"],"sidebar_omitted":[]}"#)
        let writer = SidebarNavigationController()
        writer.bind(group: group, linkID: nil, api: hub.client)
        writer.noteHubFeatures([NavigationSidebarVisibility.v2Feature], authoritative: true)
        await writer.refresh()?.value
        await CacheWrites.drain()
        #expect(writer.effectiveSidebarEnabled(features: [NavigationSidebarVisibility.v2Feature]) == [SidebarNavigationCatalog.inbox, SidebarNavigationCatalog.knowledge])

        // 2. Cold offline startup before hello arrives (features = []): cached synced enabled pages are preserved.
        let offline = SidebarNavigationController()
        offline.bind(group: group, linkID: nil, api: hub.client)
        for _ in 0..<40 where offline.effectiveSidebarEnabled(features: []).isEmpty {
            try await Task.sleep(for: .milliseconds(25))
        }
        #expect(offline.negotiatedV2)
        #expect(offline.effectiveSidebarEnabled(features: []) == [SidebarNavigationCatalog.inbox, SidebarNavigationCatalog.knowledge])

        // 3. If an authoritative live hello later proves the hub lacks v2, controller falls back to local opt-in set.
        offline.noteHubFeatures(["navigation_sidebar_visibility_v1"], authoritative: true)
        #expect(!offline.negotiatedV2)
        #expect(offline.effectiveSidebarEnabled(features: ["navigation_sidebar_visibility_v1"]).isEmpty)
    }

    /// Meetings is offered with its library (`RecordingModule.showsLibrary`: a current grant, or meetings to read) or
    /// while a recording runs (#15214, #28869). Starred and Terminal keep their own checks (`starred_messages`,
    /// `pane_home_space`), and the editable catalog's pages do not change.
    @Test func meetingsFollowsTheLibraryAndTheRecorderAndNothingElseChanges() {
        func places(showsLibrary: Bool, runs: Bool = false) -> SidebarPlaceAvailability {
            SidebarPlaceAvailability(showsLibrary: showsLibrary, recordingRuns: runs)
        }
        let off = places(showsLibrary: false)
        #expect(!off.offers("recordings"))
        #expect(places(showsLibrary: false, runs: true).offers("recordings"), "a running recording keeps its way back")
        #expect(places(showsLibrary: true).offers("recordings"), "a grant, or meetings to read")
        #expect(SidebarPlaceAvailability.allOffered == places(showsLibrary: true))
        for key in ["starred", "terminal", "published-pages", "inbox", "routines", "kb", "machines"] {
            #expect(off.offers(key), "\(key) keeps its own check")
        }

        // What the app reads: the library's own rule (a current grant, or meetings to read) and the recorder.
        #expect(SidebarPlaceAvailability.current
            == places(showsLibrary: RecordingModule.showsLibrary, runs: RecordingCapture.shared.state != .idle))

        // The editable catalog has no Meetings page: Starred still follows only its own flag there.
        func catalog(starred: Bool) -> [SidebarNavigationCatalog.PageItem] {
            SidebarNavigationCatalog.availablePages(hasMessages: false, hasStarred: starred, hasTodos: true, todosSplit: false,
                                                    hasPersonalTodos: false, hasHealth: false, extensionPages: [])
        }
        let pages = catalog(starred: true)
        #expect(pages.contains { $0.id == SidebarNavigationCatalog.starred })
        #expect(!catalog(starred: false).contains { $0.id == SidebarNavigationCatalog.starred })
        #expect(!pages.contains { $0.id.rawValue == "recordings" })

        // Edit Pages' hidden list: Meetings is listed only while the hub offers it; Terminal stays as it was.
        let inbox = SidebarNavigationCatalog.inbox
        let recordings = NavigationPageID(rawValue: "recordings")
        let terminal = NavigationPageID(rawValue: "terminal")
        let omitted: Set<NavigationPageID> = [inbox, recordings, terminal]
        let offered = SidebarNavigationCatalog.EditorPages(pages, arrangement: NavigationArrangement(), omitted: omitted)
        #expect(offered.hidden.contains { $0.id == inbox })
        #expect(offered.hidden.contains { $0.id == recordings })
        #expect(offered.hidden.contains { $0.id == terminal })
        let notOffered = SidebarNavigationCatalog.EditorPages(pages, arrangement: NavigationArrangement(), omitted: omitted,
                                                              places: off)
        #expect(notOffered.hidden.contains { $0.id == inbox })
        #expect(!notOffered.hidden.contains { $0.id == recordings })
        #expect(notOffered.hidden.contains { $0.id == terminal })
        #expect(notOffered.pages.map(\.id) == offered.pages.map(\.id))
    }

    @Test func explicitHiddenWinsOverShownAndRequiresOptInForBuiltIns() {
        let arrangement = NavigationArrangement(
            order: [SidebarNavigationCatalog.routines, SidebarNavigationCatalog.inbox, SidebarNavigationCatalog.todos],
            shown: [SidebarNavigationCatalog.inbox],
            hidden: [SidebarNavigationCatalog.inbox]
        )
        let catalog = SidebarNavigationCatalog.availablePages(
            hasMessages: false,
            hasStarred: false,
            hasTodos: true,
            todosSplit: false,
            hasPersonalTodos: false,
            hasHealth: false,
            extensionPages: []
        )
        // Without sidebar_enabled, all built-in pages remain hidden even with pages.shown set.
        #expect(SidebarNavigationCatalog.visiblePages(catalog, using: arrangement).isEmpty)

        let enabled: Set<NavigationPageID> = [
            SidebarNavigationCatalog.routines,
            SidebarNavigationCatalog.inbox,
            SidebarNavigationCatalog.todos,
        ]
        let visible = SidebarNavigationCatalog.visiblePages(catalog, using: arrangement, sidebarEnabled: enabled)
        #expect(!visible.contains { $0.id == SidebarNavigationCatalog.inbox })
        #expect(visible.first?.id == SidebarNavigationCatalog.routines)
        #expect(visible.map(\.id).prefix(2) == [SidebarNavigationCatalog.routines, SidebarNavigationCatalog.todos])
    }

    @Test func savedVisibilityCannotShowAnUnloadedPersonalToDosPage() {
        let personal = SidebarNavigationCatalog.personalTodos
        let arrangement = NavigationArrangement(order: [personal], shown: [personal])
        let catalog = SidebarNavigationCatalog.availablePages(
            hasMessages: false,
            hasStarred: false,
            hasTodos: true,
            todosSplit: true,
            hasPersonalTodos: false,
            hasHealth: false,
            extensionPages: []
        )
        let visible = SidebarNavigationCatalog.visiblePages(
            catalog,
            using: arrangement,
            sidebarEnabled: [SidebarNavigationCatalog.tasks, personal]
        ).map(\.id)
        #expect(visible.contains(SidebarNavigationCatalog.tasks))
        #expect(!visible.contains(personal))
    }

    @Test func replaysSharedSidebarDefaultHiddenFixtureThroughIOSCatalog() throws {
        struct Fixture: Decodable {
            struct CatalogEntry: Decodable { let k: String }
            struct Input: Decodable {
                let catalog: [CatalogEntry]
                let record: NavigationPreferences
            }
            struct Expected: Decodable {
                let shown: [String]
                let more: [String]
                let visible_keys: [String]
            }
            struct Case: Decodable {
                let name: String
                let input: Input
                let expected: Expected
            }
            let version: Int
            let capability: String
            let cases: [Case]
        }
        let repoRoot = URL(filePath: #filePath)
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .deletingLastPathComponent()
        let data = try Data(contentsOf: repoRoot.appending(path: "spec/fixtures/navigation/sidebar-default-hidden.json"))
        let fixture = try JSONDecoder().decode(Fixture.self, from: data)
        #expect(fixture.version == 1)
        #expect(fixture.capability == NavigationSidebarVisibility.v2Feature)
        for tc in fixture.cases {
            let omitted = Set(tc.input.record.sidebarOmitted ?? [])
            let enabled = Set(tc.input.record.sidebarEnabled ?? [])
            let items = tc.input.catalog.map { entry in
                SidebarNavigationCatalog.PageItem(
                    id: NavigationPageID(rawValue: entry.k),
                    title: entry.k,
                    subtitle: nil,
                    symbol: Theme.Icon.inbox,
                    defaultVisible: entry.k.hasPrefix("p:"),
                    isExtension: entry.k.hasPrefix("p:")
                )
            }
            let arrangement = tc.input.record.pages ?? NavigationArrangement()
            let visibleIDs = SidebarNavigationCatalog.orderedCatalog(items, using: arrangement)
                .filter { SidebarNavigationCatalog.showsEntry($0.id.rawValue, omitting: omitted, enabling: enabled) }
                .map(\.id.rawValue)
            #expect(Set(visibleIDs) == Set(tc.expected.visible_keys), "\(tc.name) visible_keys")
            let projected = NavigationSidebarVisibility.projectCatalog(items.map(\.id), record: tc.input.record)
            #expect(projected.shown.map(\.rawValue) == tc.expected.shown, "\(tc.name) shown")
            #expect(projected.more.map(\.rawValue) == tc.expected.more, "\(tc.name) more")
        }
    }

    private final class AsyncGate {
        private var continuation: CheckedContinuation<Data, Never>?
        private var arrival: CheckedContinuation<Void, Never>?

        func wait() async -> Data {
            await withCheckedContinuation { cont in
                continuation = cont
                arrival?.resume()
                arrival = nil
            }
        }

        func arrived() async {
            if continuation == nil {
                await withCheckedContinuation { arrival = $0 }
            }
        }

        func resume(_ data: Data) {
            continuation?.resume(returning: data)
            continuation = nil
        }
    }
}
#endif
