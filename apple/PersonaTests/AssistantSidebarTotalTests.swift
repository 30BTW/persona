import Foundation
import SwiftUI
import Testing
@testable import Persona
import PersonaWire

@MainActor
struct AssistantSidebarTotalTests {
    private let path = "/api/v1/assistant"

    private func snapshot(_ sidebar: String, manager: String = "assistant") -> String {
        let field = sidebar.isEmpty ? "" : #","sidebar":\#(sidebar)"#
        return #"{"machine_id":"box","launcher":"codex","cwd":"/","manager":"\#(manager)","conversations":[]\#(field)}"#
    }

    private func event(_ total: Int, manager: String? = "assistant") throws -> ServerEvent {
        let stamp = manager.map { #","manager":"\#($0)""# } ?? ""
        let frame = #"{"type":"assistant_settings"\#(stamp),"sidebar":{"unarchived_chat_count":\#(total)}}"#
        return try #require(ServerEvent.decode(Data(frame.utf8)))
    }

    private func app(_ hub: FakeHub, socket: SyncSocket = SyncSocket()) throws -> AppModel {
        let folder = FileManager.default.temporaryDirectory.appending(path: "sidebar-total-" + UUID().uuidString)
        let model = AppModel(stateFolder: folder)
        model.linkHooksForTests = (transport: try #require(hub.client.transport), socket: { socket })
        model.connectOnly(.demo)
        return model
    }

    @Test func snapshotsPreserveZeroAndNeverInventATotal() throws {
        for (field, expected) in [
            (#"{"unarchived_chat_count":37}"#, 37), (#"{"unarchived_chat_count":0}"#, 0),
            ("", nil), ("null", nil), ("{}", nil), ("false", nil),
            (#"{"unarchived_chat_count":-1}"#, nil), (#"{"unarchived_chat_count":true}"#, nil),
            (#"{"unarchived_chat_count":2.5}"#, nil), (#"{"unarchived_chat_count":"5"}"#, nil)
        ] as [(String, Int?)] {
            let state = try JSON.decoder.decode(APIClient.AssistantState.self, from: Data(snapshot(field).utf8))
            #expect(state.sidebar?.unarchivedChatCount == expected)
            #expect(state.strippingLiveFields().sidebar == nil)
        }
    }

    @Test func lifecyclePushesChangeOnlyTheNumberWithoutReloading() async throws {
        let hub = FakeHub()
        let model = try app(hub)
        hub.on("GET", path, json: snapshot(#"{"unarchived_chat_count":41}"#))
        await model.refreshAssistant()
        #expect(model.sidebarUnarchivedChatCount == 41)
        let reads = hub.sent("GET", path).count
        let revision = model.assistantSettingsRevision
        for (change, value) in [("create", 42), ("archive", 41), ("unarchive", 42), ("delete", 41)] {
            model.handle(try event(value).stamped(""), group: "")
            #expect(model.sidebarUnarchivedChatCount == value, "\(change)")
        }
        model.handle(try event(0, manager: nil), group: "")
        #expect(model.sidebarUnarchivedChatCount == 0)
        #expect(model.assistantSettingsRevision == revision)
        #expect(hub.sent("GET", path).count == reads)
        // An ordinary settings write can omit the sidebar. A fresh main-space GET from an older hub clears it.
        model.assistantSettingsSaved(try JSON.decoder.decode(APIClient.AssistantState.self, from: Data(snapshot("").utf8)))
        #expect(model.sidebarUnarchivedChatCount == 0)
        hub.on("GET", path, json: snapshot(""))
        await model.refreshAssistant()
        #expect(model.sidebarUnarchivedChatCount == nil)
    }

    @Test func pushesAndNewerReadsWinAgainstLateSnapshots() async throws {
        let hub = FakeHub()
        let model = try app(hub)
        let started = AsyncStream<Void>.makeStream()
        let release = AsyncStream<Void>.makeStream()
        defer {
            started.continuation.finish()
            release.continuation.finish()
        }
        var first = true
        hub.onAsync("GET", path) { _ in
            if first {
                first = false
                started.continuation.yield(())
                for await _ in release.stream { break }
                return Data(snapshot(#"{"unarchived_chat_count":10}"#).utf8)
            }
            return Data(snapshot(#"{"unarchived_chat_count":11}"#).utf8)
        }
        let slow = Task { await model.refreshAssistant() }
        for await _ in started.stream { break }
        // No roster yet. The first GET identifies which of the early pushes belongs to the default.
        model.handle(try event(0), group: "")
        model.handle(try event(73, manager: "work"), group: "")
        #expect(model.sidebarUnarchivedChatCount == nil)
        release.continuation.yield(())
        await slow.value
        #expect(model.sidebarUnarchivedChatCount == 0)

        first = true
        let older = Task { await model.refreshAssistant() }
        for await _ in started.stream { break }
        await model.refreshAssistant()
        release.continuation.yield(())
        await older.value
        #expect(model.sidebarUnarchivedChatCount == 11)
    }

    @Test func managersAndAccountsCannotBorrowEachOthersTotals() throws {
        let model = try app(FakeHub())
        let roster = #"{"default":"assistant","managers":[{"id":"assistant","name":"Home","online":true,"default":true},{"id":"work","name":"Work","online":true}]}"#
        model.managerRosters[""] = ManagerRoster(try JSON.decoder.decode(APIClient.ManagerList.self, from: Data(roster.utf8)))
        model.handle(try event(7), group: "")
        model.handle(try event(99), group: "other")
        #expect(model.sidebarUnarchivedChatCount == 7)
        model.selectAssistantManager("work")
        #expect(model.sidebarUnarchivedChatCount == nil)
        model.handle(try event(4, manager: "work"), group: "")
        model.handle(try event(0, manager: nil), group: "")
        #expect(model.sidebarUnarchivedChatCount == 4)
        model.selectAssistantManager(nil)
        #expect(model.sidebarUnarchivedChatCount == 0)
        model.connectOnly(.demo)
        #expect(model.sidebarUnarchivedChatCount == nil)
    }

    @Test func defaultAliasesAndManagerChangesKeepTheirOwnOrder() throws {
        let model = try app(FakeHub())
        model.handle(try event(5, manager: nil), group: "")
        model.managerRosters[""] = ManagerRoster(managers: [], defaultID: "assistant")
        #expect(model.sidebarUnarchivedChatCount == 5)
        let totals = try #require(model.hub).sidebarTotals
        let snapshot = try JSON.decoder.decode(APIClient.AssistantState.self,
                                               from: Data(snapshot(#"{"unarchived_chat_count":17}"#).utf8))
        let stale = model.beginAssistantSettingsRead()
        model.handle(try event(5), group: "") // Even a repeated value makes a pending GET stale.
        totals.snapshot(snapshot.sidebar, from: "assistant", requested: nil, defaultID: "assistant", sequence: stale)
        #expect(model.sidebarUnarchivedChatCount == 5)
        model.managerRosters[""] = ManagerRoster(managers: [], defaultID: "work")
        #expect(model.sidebarUnarchivedChatCount == nil)
        totals.snapshot(snapshot.sidebar, from: "assistant", requested: nil, defaultID: "work",
                        sequence: model.beginAssistantSettingsRead())
        #expect(model.sidebarUnarchivedChatCount == nil)
        model.handle(try event(3, manager: "work"), group: "")
        #expect(model.sidebarUnarchivedChatCount == 3)
    }

    @Test func replacingTheAccountInTheSameGroupRetiresInflightReads() async throws {
        let hub = FakeHub()
        let model = try app(hub)
        func pair(_ id: String) {
            let config = ServerConfig(url: hub.url, token: id)
            model.registry = HubRegistry(hubs: [PairedHub(id: id, config: config, group: "", hubID: "home")])
            model.buildLinks()
        }
        pair("one")
        let first = try #require(model.hub)
        model.handle(try event(7, manager: nil), group: "")
        #expect(model.sidebarUnarchivedChatCount == 7)
        hub.on("GET", path) { _ in
            pair("two")
            return Data(snapshot(#"{"unarchived_chat_count":8}"#).utf8)
        }
        await model.refreshAssistant()
        #expect(model.hub === first)
        #expect(hub.sent("GET", path).count == 1)
        #expect(model.sidebarUnarchivedChatCount == nil)
    }

    @Test func reconnectDropsUnconfirmedTotalsAndReadsTheCurrentManagerAgain() async throws {
        let hub = FakeHub()
        let socket = SyncSocket()
        let model = try app(hub, socket: socket)
        let link = try #require(model.hub)
        defer { link.live.disconnect() }
        let hello = Data(#"{"type":"hello","features":[]}"#.utf8)
        socket.deliver?(hello)
        hub.on("GET", path, json: snapshot(#"{"unarchived_chat_count":8}"#))
        await model.refreshAssistant()
        #expect(model.sidebarUnarchivedChatCount == 8)
        let old = try #require(socket.deliver)
        link.live.disconnect()
        #expect(model.sidebarUnarchivedChatCount == nil)
        let reads = hub.sent("GET", path).count
        hub.on("GET", path) { _ in throw URLError(.notConnectedToInternet) }
        link.live.connect(.demo)
        socket.deliver?(hello)
        let retryDeadline = ContinuousClock.now + .seconds(5)
        while hub.sent("GET", path).count == reads, ContinuousClock.now < retryDeadline { await Task.yield() }
        #expect(hub.sent("GET", path).count > reads)
        #expect(model.sidebarUnarchivedChatCount == nil, "a failed reconnect read must not restore the old total")
        link.live.disconnect()
        // The reconnect read does not require the full conversation list.
        hub.on("GET", path, json: #"{"manager":"assistant","sidebar":{"unarchived_chat_count":0}}"#)
        link.live.connect(.demo)
        socket.deliver?(hello)
        let deadline = ContinuousClock.now + .seconds(5)
        while model.sidebarUnarchivedChatCount == nil, ContinuousClock.now < deadline { await Task.yield() }
        old(Data(#"{"type":"assistant_settings","sidebar":{"unarchived_chat_count":99}}"#.utf8))
        #expect(model.sidebarUnarchivedChatCount == 0)
    }

    @Test func lightAndDarkUseTheRowsSecondaryInkAndOmitUnknownTotals() throws {
        let model = try app(FakeHub())
        for scheme in [ColorScheme.light, .dark] {
            let label = AssistantSidebar.SidebarChatTotal().environment(model).environment(\.colorScheme, scheme)
            #expect(ImageRenderer(content: label).uiImage == nil)
            for value in [37, 0] {
                model.handle(try event(value, manager: nil), group: "")
                let actual = try #require(ImageRenderer(content: label).uiImage)
                let reference = Text(value, format: .number).font(Theme.Font.caption).monospacedDigit()
                    .foregroundStyle(Color.secondary).environment(\.colorScheme, scheme)
                let expected = try #require(ImageRenderer(content: reference).uiImage)
                #expect(actual.pngData() == expected.pngData())
            }
            model.connectOnly(.demo)
        }
    }
}
