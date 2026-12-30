import Foundation
import Testing
@testable import Persona
import PersonaWire
import PersonaExtensionWire

@MainActor @Suite(.serialized)
struct ExtensionConversationPageTests {
    private static let streamFeatures = ["extension_ui_stream_v1", "extension_ui_conversation_v1"]
    private static let path = "/api/v1/extensions/example/-/ui/page"
    private static let intent = #"{"conversation":{"scope":"note","object_ref":"obj_abcd","prompt_id":"review","presentation":"panel"}}"#
    private static let row = #"{"sessions":[{"machine_id":"box","session_id":"thread","assistant":true,"manager":"owner"}]}"#

    private final class Host: ExtensionConversationHost {
        var mode: ExtensionConversationPresentation? = .sheet
        var manager = "owner"
        var account = 1
        var accept = true
        var opened: [ExtensionConversation] = []
        var closed: [ExtensionConversation] = []
        var destinations: [SessionKey] = []

        func presentation(for origin: ExtensionConversationOrigin) -> ExtensionConversationPresentation? { mode }
        func open(_ visit: ExtensionConversation) -> Bool {
            opened.append(visit)
            return accept
        }
        func close(_ visit: ExtensionConversation) { closed.append(visit) }

        func page(_ hub: FakeHub, manager: String = "owner", connection: LiveConnection? = nil,
                  context: ExtensionUIContext = .here().forPage(), mounted: Bool = true,
                  presenter: (any ExtensionConversationHost)? = nil) -> ExtensionViewModel {
            let connection = connection ?? ExtensionPageStreamTests.Socket(features: ["extension_ui_conversation_v1"]).connect()
            var client = hub.client
            client.group = "group"
            client.sessionLookup = true
            var input = context
            // Even a supplied context cannot opt in on a card, hidden page or missing presenter.
            input.conversationPresentations = ["adaptive"]
            let model = ExtensionViewModel(plugin: "example", ui: "page", context: input,
                deps: .init(api: { client }, connection: { connection }, conversationOwner: { [weak self] requested in
                    guard let self, requested == self.manager else { return nil }
                    return .init(group: "group", manager: self.manager, defaultManager: "default",
                                 connection: ObjectIdentifier(self), generation: self.account)
                }, openConversation: { [weak self] key, manager in
                    guard let self, manager == self.manager else { return false }
                    self.destinations.append(key)
                    return true
                }), manager: manager)
            if mounted { model.mountConversationHost(presenter ?? self) }
            model.setVisible(true)
            return model
        }
    }

    private static let resolve = path + "/conversation/resolve"
    private static let send = path + "/conversation/send"
    private static let replace = path + "/conversation/replace"
    private static let unbound = #"{"status":"unbound","revision":0,"start_available":true}"#
    private static let active = #"{"status":"active","revision":8,"conversation":{"mid":"box","sid":"thread"}}"#

    private func settle(_ presenter: ExtensionConversationHostController) async throws {
        let limit = ContinuousClock.now + .seconds(3)
        while presenter.verifyingSession && ContinuousClock.now < limit {
            try await Task.sleep(for: .milliseconds(5))
        }
        try #require(!presenter.verifyingSession)
    }

    private func open(_ hub: FakeHub, _ host: Host, _ presenter: ExtensionConversationHostController,
                      reply: String) async throws -> ExtensionViewModel {
        hub.on("POST", Self.path, json: Self.intent)
        hub.on("POST", Self.resolve, json: reply)
        let page = host.page(hub, presenter: presenter)
        _ = await page.perform(.init(id: "open"))
        try await settle(presenter)
        try #require(presenter.activeVisit?.isCurrent == true)
        return page
    }

    @Test func firstTurnChecksSpaceAndFreshBindingBeforeHandoff() async throws {
        let hub = FakeHub(), host = Host(), presenter = ExtensionConversationHostController(actions: .live)
        let page = try await open(hub, host, presenter, reply: Self.unbound)
        defer { page.setVisible(false) }
        presenter.setDraft(" Question ")
        let row = Self.row.replacingOccurrences(of: "true", with: #"true,"space":"notes""#)
        hub.on("GET", "/api/v1/sessions", json: row)
        hub.on("POST", Self.resolve, json: Self.active)
        hub.on("POST", Self.send) { request in
            let input = try #require(JSONSerialization.jsonObject(with: request.body ?? Data()) as? [String: Any])
            #expect(input["text"] as? String == "Question" && input["revision"] == nil)
            let id = try #require(input["operation_id"] as? String)
            let path = "/api/v1/assistant/turns/" + id
            hub.on("GET", path) { _ in
                #expect(presenter.activeVisit?.processing == true)
                #expect(presenter.activeVisit?.draft == " Question ")
                return Data(#"{"operation_id":"\#(id)","state":"done","session":{"machine_id":"box","session_id":"thread","space":"notes"}}"#.utf8)
            }
            return Data((String(Self.active.dropLast()) + #","turn_id":"\#(id)"}"#).utf8)
        }
        #expect(await presenter.sendDraft())
        try await settle(presenter)
        #expect(presenter.displayState.showsEmbeddedChat && presenter.displayState.draft.isEmpty)
        #expect(await presenter.openFullConversation())
        #expect(host.destinations == [SessionKey(group: "group", machineID: "box", sessionID: "thread")])
        #expect(hub.requests.filter { $0.path != Self.path }.allSatisfy { $0.headers[APIClient.managerHeader] == "owner" })
        #expect(hub.sent("POST", Self.resolve).count == 3)
    }

    @Test func samePageReopensOnlyWithMatchingProofAndClearsItOnExit() async throws {
        let hub = FakeHub(), host = Host(), presenter = ExtensionConversationHostController(actions: .live)
        let page = try await open(hub, host, presenter, reply: Self.unbound)
        let row = Self.row.replacingOccurrences(of: "true", with: #"true,"space":"notes""#)
        hub.on("GET", "/api/v1/sessions", json: row)
        hub.on("POST", Self.resolve, json: Self.active)
        hub.on("POST", Self.send) { request in
            let input = try #require(JSONSerialization.jsonObject(with: request.body ?? Data()) as? [String: Any])
            let id = try #require(input["operation_id"] as? String)
            hub.on("GET", "/api/v1/assistant/turns/" + id, json:
                #"{"operation_id":"\#(id)","state":"done","session":{"machine_id":"box","session_id":"thread","space":"notes"}}"#)
            return Data((String(Self.active.dropLast()) + #","turn_id":"\#(id)"}"#).utf8)
        }
        presenter.setDraft("Question")
        #expect(await presenter.sendDraft())
        try await settle(presenter)
        let completed = try #require(page.completedConversation)
        let path = "/api/v1/assistant/turns/" + completed.operation.uuidString.lowercased()
        presenter.dismiss()
        _ = await page.perform(.init(id: "open"))
        try await settle(presenter)
        #expect(presenter.displayState.showsEmbeddedChat)
        #expect(hub.sent("GET", path).count == 2 && hub.sent("POST", Self.send).count == 1)

        presenter.dismiss()
        hub.on("GET", path, json: #"{"operation_id":"other","state":"done","session":{"machine_id":"box","session_id":"thread","space":"notes"}}"#)
        _ = await page.perform(.init(id: "open"))
        try await settle(presenter)
        #expect(!presenter.displayState.showsEmbeddedChat && !presenter.displayState.canOpenFull)
        page.setVisible(false)
        #expect(page.completedConversation == nil && presenter.activeVisit == nil)
    }

    @Test func onlyHostSpaceCanAuthorizeTheExactRow() async throws {
        for (proof, space, allowed) in [(true, "notes", true), (true, "other", false),
                                        (false, "notes", false), (true, "", false), (false, "", true)] {
            let hub = FakeHub(), host = Host(), presenter = ExtensionConversationHostController(actions: .live)
            let reply = proof ? String(Self.active.dropLast()) + #","space_id":"notes"}"# : Self.active
            let extra = space.isEmpty ? "" : #","space":"\#(space)","space_id":"notes""#
            hub.on("GET", "/api/v1/sessions", json: Self.row.replacingOccurrences(of: "true", with: "true" + extra))
            let page = try await open(hub, host, presenter, reply: reply)
            #expect(presenter.displayState.showsEmbeddedChat == allowed)
            hub.on("GET", "/api/v1/sessions", json: Self.row.replacingOccurrences(of: "true", with: #"true,"space":"wrong""#))
            #expect(await presenter.openFullConversation() == false)
            #expect(host.destinations.isEmpty)
            page.setVisible(false)
        }
    }

    @Test func conflictResolvesAgainAndOnlyExplicitReplacementUsesNewRevision() async throws {
        let hub = FakeHub(), host = Host(), presenter = ExtensionConversationHostController(actions: .live)
        let page = try await open(hub, host, presenter, reply: Self.unbound)
        defer { page.setVisible(false) }
        presenter.setDraft("Keep this")
        hub.on("POST", Self.send) { _ in throw APIError(status: 409, message: "changed") }
        hub.on("POST", Self.resolve, json: #"{"status":"invalidated","revision":7,"start_available":true}"#)
        _ = await presenter.sendDraft()
        #expect(presenter.binding.statusKey == "invalidated" && presenter.displayState.draft == "Keep this")
        #expect(hub.sent("POST", Self.replace).isEmpty)
        #expect(await presenter.reconnect())
        hub.on("POST", Self.replace) { request in
            let input = try #require(JSONSerialization.jsonObject(with: request.body ?? Data()) as? [String: Any])
            #expect(input["revision"] as? Int == 7)
            let id = try #require(input["operation_id"] as? String)
            hub.on("GET", "/api/v1/assistant/turns/" + id, json: #"{"operation_id":"\#(id)","state":"done","session":{"machine_id":"box","session_id":"thread"}}"#)
            return Data((String(Self.active.dropLast()) + #","turn_id":"\#(id)"}"#).utf8)
        }
        hub.on("POST", Self.resolve, json: Self.active)
        hub.on("GET", "/api/v1/sessions", json: Self.row)
        #expect(await presenter.startNew())
        try await settle(presenter)
        #expect(presenter.displayState.showsEmbeddedChat && presenter.displayState.draft.isEmpty)
        #expect(hub.sent("POST", Self.replace).count == 1)
    }

    @Test func uncertainWriteOnlyPollsOriginalOperationAndRejectsAnotherSession() async throws {
        let hub = FakeHub(), host = Host(), presenter = ExtensionConversationHostController(actions: .live)
        let page = try await open(hub, host, presenter, reply: Self.unbound)
        defer { page.setVisible(false) }
        presenter.setDraft("Keep")
        hub.on("POST", Self.send) { request in
            let input = try #require(JSONSerialization.jsonObject(with: request.body ?? Data()) as? [String: Any])
            let id = try #require(input["operation_id"] as? String)
            hub.on("GET", "/api/v1/assistant/turns/" + id, json: #"{"operation_id":"\#(id)","state":"done","session":{"machine_id":"box","session_id":"other"}}"#)
            throw URLError(.timedOut)
        }
        hub.on("POST", Self.resolve, json: Self.active)
        #expect(await presenter.sendDraft() == false)
        #expect(await presenter.retry() == false)
        #expect(presenter.displayState.draft == "Keep" && !presenter.displayState.showsEmbeddedChat)
        #expect(hub.sent("POST", Self.send).count == 1 && hub.requests.filter { $0.method == "GET" }.count == 2)
    }

    @Test func refusalsAndRevocation() async throws {
        for (status, code) in [(403, "denied"), (404, "workspace_unavailable"), (409, "operation_reused"), (503, "start_unavailable"), (503, "")] {
            let hub = FakeHub(), host = Host(), presenter = ExtensionConversationHostController(actions: .live)
            let page = try await open(hub, host, presenter, reply: Self.unbound)
            let visit = try #require(presenter.activeVisit)
            presenter.setDraft("Private")
            hub.on("POST", Self.send) { _ in throw APIError(status: status, message: "", fields: code.isEmpty ? [:] : ["code": code]) }
            #expect(await presenter.sendDraft() == false)
            if status == 403 || status == 404 {
                #expect(!visit.isCurrent && visit.draft.isEmpty && page.conversationAccess == nil)
                #expect(presenter.activeVisit == nil)
            } else {
                #expect(visit.draft == "Private" && presenter.binding.statusKey == "unsupported")
            }
            #expect(page.pendingConversation == nil && hub.requests.count == 3)
        }
    }

    @Test func leavingOrChangingAccountCancelsAQueuedTurn() async throws {
        for accountChange in [true, false] {
            let hub = FakeHub(), host = Host(), presenter = ExtensionConversationHostController(actions: .live)
            let page = try await open(hub, host, presenter, reply: Self.unbound)
            let visit = try #require(presenter.activeVisit)
            presenter.setDraft("Private")
            var cancelled = false
            hub.onAsync("POST", Self.send) { _ in
                if accountChange {
                    host.account += 1
                    page.mountConversationHost(presenter)
                } else {
                    page.setVisible(false)
                }
                cancelled = Task.isCancelled
                throw CancellationError()
            }
            #expect(await presenter.sendDraft() == false)
            #expect(cancelled && !visit.isCurrent && visit.draft.isEmpty && presenter.activeVisit == nil)
            #expect(page.pendingConversation == nil)
        }
    }

    @Test func unavailableAndArchiveNeverAllowWrites() async throws {
        for archived in [true, false] {
            let hub = FakeHub(), host = Host(), presenter = ExtensionConversationHostController(actions: .live)
            hub.on("GET", "/api/v1/sessions", json: Self.row)
            let reply = archived ? Self.active.replacingOccurrences(of: "active", with: "archived")
                : #"{"status":"unbound","revision":0,"start_available":false}"#
            let page = try await open(hub, host, presenter, reply: reply)
            #expect(presenter.displayState.showsEmbeddedChat == archived)
            #expect(!presenter.displayState.canOpenFull && !presenter.displayState.canSendDraft)
            #expect(await presenter.sendDraft() == false)
            #expect(await presenter.startNew() == false)
            #expect(hub.sent("POST", Self.send).isEmpty && hub.sent("POST", Self.replace).isEmpty)
            page.setVisible(false)
        }
    }

    @Test func invalidNamedManagersNeverFallBackToDefault() {
        let roster = ManagerRoster(managers: [
            .init(id: "main", name: "Main", online: true, isDefault: true),
            .init(id: "other", name: "Other", online: true),
            .init(id: "offline", name: "Offline", online: false),
            .init(id: "hidden", name: "Hidden", online: true, hidden: true),
            .init(id: "pending", name: "Pending", online: true, installing: .now)
        ])
        #expect(roster.conversationManager(requested: nil, shown: nil) == "main")
        #expect(roster.conversationManager(requested: "other", shown: "other") == "other")
        #expect(roster.conversationManager(requested: nil, shown: "other") == nil)
        for id in ["", "offline", "hidden", "pending", "unknown"] {
            #expect(roster.conversationManager(requested: id, shown: id) == nil)
            #expect(roster.conversationManager(requested: id, shown: nil) == nil)
        }
    }

    @Test func staticOriginIdentifierValidationIsCachedAndEnforced() {
        let hub = FakeHub(), host = Host()
        let validModel = host.page(hub)
        #expect(validModel.hasValidConversationOriginIDs)
        #expect(validModel.access(for: host) != nil)

        let tooLong = String(repeating: "a", count: 33)
        for bad in ["", "Bad", "-lead", "_lead", "a.b", "a/b", "a\n", tooLong] {
            var client = hub.client
            client.group = "group"
            let deps = ExtensionViewModel.Deps(api: { client }, conversationOwner: { requested in
                guard requested == host.manager else { return nil }
                return .init(group: "group", manager: host.manager, defaultManager: "default",
                             connection: ObjectIdentifier(host), generation: host.account)
            })
            let badPlugin = ExtensionViewModel(plugin: bad, ui: "page", context: .here().forPage(), deps: deps, manager: host.manager)
            #expect(!badPlugin.hasValidConversationOriginIDs, "plugin=\(bad)")
            #expect(badPlugin.access(for: host) == nil, "plugin=\(bad)")

            let badUI = ExtensionViewModel(plugin: "example", ui: bad, context: .here().forPage(), deps: deps, manager: host.manager)
            #expect(!badUI.hasValidConversationOriginIDs, "ui=\(bad)")
            #expect(badUI.access(for: host) == nil, "ui=\(bad)")
        }
    }

    @Test func onlyAnAvailableFullPageNegotiatesHTTP() async throws {
        let hub = FakeHub(), host = Host()
        hub.on("POST", Self.path, json: #"{"view":{"sections":[]}}"#)
        let model = host.page(hub)
        await model.load()
        model.setVisible(false)
        await model.load()
        await host.page(hub, mounted: false).load()
        await host.page(hub, manager: "other").load()
        await host.page(hub, context: .here(size: "compact")).load()
        host.mode = nil
        await host.page(hub).load()
        host.mode = .page
        await host.page(hub).load()
        let modes = try hub.requests.map { try ExtensionStreamJSON.parse($0.body ?? Data())["context"]?["conversation_presentations"] }
        #expect(modes == [.array([.string("sheet")]), nil, nil, nil, nil, nil, .array([.string("page")])])
    }

    @Test func openingDoesNotSendOrReloadAndRefreshPreservesLocalEdits() async throws {
        let hub = FakeHub(), host = Host()
        let page = host.page(hub)
        let view = #"{"view":{"sections":[{"items":[{"type":"field","name":"title","title":"Name"}]}],"model":{"tab":"first","count":1}}}"#
        hub.on("POST", Self.path, json: view)
        await page.load()
        page.values["title"] = "typing"
        #expect(page.v14Runtime?.setValue(.string("local"), forKey: "tab") == true)
        hub.on("POST", Self.path, json: Self.intent)
        let outcome = await page.perform(.init(id: "open"))
        #expect(outcome == .init())
        let visit = try #require(host.opened.first)
        #expect(visit.isCurrent && visit.draft.isEmpty && visit.intent.promptId?.rawValue == "review")
        #expect(host.destinations.isEmpty && hub.requests.count == 2)
        visit.draft = "unfinished"
        hub.on("POST", Self.path, json: view.replacingOccurrences(of: "count\":1", with: "count\":2"))
        page.invalidate()
        await page.refresh()
        #expect(visit.isCurrent && visit.draft == "unfinished")
        #expect(page.values["title"] == "typing")
        #expect(page.v14Runtime?.model["tab"] == .string("local"))
        #expect(page.v14Runtime?.model["count"] == .number(2))
        #expect(host.opened.count == 1)
    }

    @Test func focusKeepsOnlyTheSameObjectsDraftAndRetiresOldHandles() async throws {
        let hub = FakeHub(), host = Host()
        let page = host.page(hub)
        hub.on("POST", Self.path, json: Self.intent)
        _ = await page.perform(.init(id: "open"))
        let first = try #require(host.opened.last)
        first.draft = "private"
        hub.on("POST", Self.path, json: #"{"conversation":{"scope":"note","object_ref":"obj_abcd","context_ref":"ctx_0000"}}"#)
        _ = await page.perform(.init(id: "focus"))
        let next = try #require(host.opened.last)
        #expect(!first.isCurrent && first.draft.isEmpty && next.draft == "private")
        #expect(await first.openBoundSession(machine: "box", session: "thread") == false)
        hub.on("POST", Self.path, json: Self.intent.replacingOccurrences(of: "obj_abcd", with: "obj_abce"))
        _ = await page.perform(.init(id: "other"))
        let other = try #require(host.opened.last)
        #expect(!next.isCurrent && other.isCurrent && other.draft.isEmpty)
        other.draft = "another"
        page.setVisible(false)
        page.setVisible(true)
        #expect(!other.isCurrent && other.draft.isEmpty && host.closed.count == 3)
    }

    @Test func ownerChangesAndWithdrawnAccessDiscardResponsesEvenAfterReturn() async {
        for change in ["account", "manager", "unmount", "hidden", "denied"] {
            let hub = FakeHub(), host = Host()
            let page = host.page(hub)
            hub.on("POST", Self.path) { [weak page] _ in
                switch change {
                case "account": host.account += 1
                case "manager": host.manager = "other"
                case "unmount": page?.mountConversationHost(nil); page?.mountConversationHost(host)
                case "hidden": page?.setVisible(false); page?.setVisible(true)
                default: host.mode = nil
                }
                return Data(Self.intent.utf8)
            }
            _ = await page.perform(.init(id: "open"))
            #expect(host.opened.isEmpty, "\(change)")
        }
    }

    @Test func refusedAndUnnegotiatedIntentsCannotNavigate() async {
        let hub = FakeHub(), host = Host()
        hub.on("POST", Self.path, json: Self.intent)
        let unmounted = host.page(hub, mounted: false)
        #expect(await unmounted.perform(.init(id: "open")).error != nil)
        #expect(host.opened.isEmpty)
        let page = host.page(hub)
        host.accept = false
        #expect(await page.perform(.init(id: "open")).error != nil)
        #expect(host.opened.first?.isCurrent == false)
        hub.on("POST", Self.path, json: #"{"conversation":{"scope":"note","object_ref":"obj_abcd"},"pop":true}"#)
        #expect(await page.perform(.init(id: "bad")).error != nil)
        #expect(!page.popped && host.opened.count == 1)
    }

    @Test func forbiddenRefreshClearsAccessAndDraft() async throws {
        let hub = FakeHub(), host = Host()
        let page = host.page(hub)
        hub.on("POST", Self.path, json: Self.intent)
        _ = await page.perform(.init(id: "open"))
        let visit = try #require(host.opened.last)
        visit.draft = "private"
        hub.on("POST", Self.path) { _ in throw APIError(status: 403, message: "denied") }
        await page.refresh()
        #expect(!visit.isCurrent && visit.draft.isEmpty)
        #expect(page.conversationAccess == nil && host.closed.count == 1)
        #expect(await visit.openBoundSession(machine: "box", session: "thread") == false)
    }

    @Test func fullPageHandoffRequiresAnExactAssistantRowAndRunsOnlyOnce() async throws {
        let hub = FakeHub(), host = Host()
        host.mode = .page
        let page = host.page(hub)
        hub.on("POST", Self.path, json: Self.intent)
        _ = await page.perform(.init(id: "open"))
        let visit = try #require(host.opened.first)
        #expect(await visit.openBoundSession(machine: "", session: "thread") == false)
        for wrong in [
            Self.row.replacingOccurrences(of: "box", with: "other"),
            Self.row.replacingOccurrences(of: "thread", with: "thread-longer"),
            Self.row.replacingOccurrences(of: "owner", with: "other"),
            Self.row.replacingOccurrences(of: "true", with: "false"),
            Self.row.replacingOccurrences(of: "true", with: #"true,"deleted":true"#),
            Self.row.replacingOccurrences(of: "true", with: #"true,"space":"health""#)
        ] {
            hub.on("GET", "/api/v1/sessions", json: wrong)
            #expect(await visit.openBoundSession(machine: "box", session: "thread") == false)
        }
        #expect(host.destinations.isEmpty)
        hub.onAsync("GET", "/api/v1/sessions") { request in
            #expect(request.query["machine_id"] == "box" && request.query["session_id"] == "thread")
            #expect(await visit.openBoundSession(machine: "box", session: "thread") == false)
            return Data(Self.row.utf8)
        }
        #expect(await visit.openBoundSession(machine: "box", session: "thread"))
        #expect(await visit.openBoundSession(machine: "box", session: "thread") == false)
        #expect(host.destinations == [SessionKey(group: "group", machineID: "box", sessionID: "thread")])
        #expect(host.closed.count == 1 && !visit.isCurrent)
        #expect(hub.requests.filter { $0.method == "POST" }.count == 1)
    }

    @Test func lookupCannotFinishForAnotherOwnerOrObject() async throws {
        for change in ["account", "manager", "object", "hide", "revoke"] {
            let hub = FakeHub(), host = Host()
            let page = host.page(hub)
            hub.on("POST", Self.path, json: Self.intent)
            _ = await page.perform(.init(id: "open"))
            let visit = try #require(host.opened.first)
            hub.onAsync("GET", "/api/v1/sessions") { [weak page] _ in
                switch change {
                case "account": host.account += 1
                case "manager": host.manager = "other"
                case "object":
                    hub.on("POST", Self.path, json: Self.intent.replacingOccurrences(of: "note", with: "book"))
                    _ = await page?.perform(.init(id: "different"))
                case "hide": page?.setVisible(false)
                default: host.mode = nil
                }
                return Data(Self.row.utf8)
            }
            #expect(await visit.openBoundSession(machine: "box", session: "thread") == false, "\(change)")
            #expect(!visit.isCurrent && host.destinations.isEmpty)
        }
    }

    @Test(arguments: [false, true], [false, true])
    func httpAndStreamRequireBothHelloAndBindingRPC(feature: Bool, connected: Bool) async throws {
        let hub = FakeHub(), host = Host(), presenter = ExtensionConversationHostController()
        if connected { presenter.bindingRPCConnected = true }
        hub.on("POST", Self.path, json: #"{"view":{"sections":[]}}"#)
        let features = feature ? ["extension_ui_conversation_v1"] : []
        let expected: ExtensionStreamJSON? = feature && connected ? .array([.string("sheet")]) : nil

        let http = ExtensionPageStreamTests.Socket(features: features).connect()
        defer { http.disconnect() }
        let page = host.page(hub, connection: http, presenter: presenter)
        await page.load()
        let body = try #require(hub.requests.first?.body)
        #expect(try ExtensionStreamJSON.parse(body)["context"]?["conversation_presentations"] == expected)

        let socket = ExtensionPageStreamTests.Socket(features: features + ["extension_ui_stream_v1"])
        let connection = socket.connect()
        let streamed = host.page(hub, connection: connection, presenter: presenter)
        defer { streamed.stream?.close(); connection.disconnect() }
        #expect(socket.request?["request"] == .string("open"))
        #expect(socket.request?["context"]?["conversation_presentations"] == expected)
    }

    @Test func invalidConversationOfferRetriesOnlyTheInitialStreamOpen() throws {
        let hub = FakeHub(), host = Host()
        let socket = ExtensionPageStreamTests.Socket(features: Self.streamFeatures)
        let connection = socket.connect()
        let page = host.page(hub, connection: connection)
        defer { page.stream?.close(); connection.disconnect() }
        let first = try #require(socket.request)
        #expect(first["context"]?["conversation_presentations"] == .array([.string("sheet")]))
        try socket.failRequest("invalid")

        let retry = try #require(socket.request)
        #expect(retry["request"] == .string("open"))
        #expect(retry["request_id"] != first["request_id"])
        #expect(retry["context"]?["conversation_presentations"] == nil)
        #expect(retry["context"]?["stream"] == first["context"]?["stream"])
        #expect(page.error == nil && page.stream?.negotiatedAccess == nil)
        socket.snapshot(title: "Recovered")
        page.stream?.updateConversationAccess()
        #expect(page.stream?.ready == true && page.view?.title == "Recovered")
        #expect(socket.sent.filter { $0["request"]?["request"] == .string("open") }.count == 2)
        #expect(page.error == nil && hub.requests.isEmpty)
    }

    @Test func invalidWithoutAnOfferOrAfterMountDoesNotRetry() throws {
        for mounted in [false, true] {
            let host = Host()
            let socket = ExtensionPageStreamTests.Socket(features: Self.streamFeatures)
            let connection = socket.connect()
            let page = host.page(FakeHub(), connection: connection)
            defer { page.stream?.close(); connection.disconnect() }
            if mounted {
                socket.snapshot()
                page.stream?.refresh()
            } else {
                try socket.failRequest("invalid")
            }
            let count = socket.sent.count
            try socket.failRequest("invalid")
            #expect(socket.sent.count == count && page.error != nil)
        }
    }

    @Test func streamOffersOnlyItsMountedModeAndOpensOnceAfterTheVersionFence() async throws {
        let socket = ExtensionPageStreamTests.Socket(features: Self.streamFeatures)
        let connection = socket.connect()
        let host = Host()
        let page = host.page(FakeHub(), connection: connection)
        defer { page.stream?.close(); connection.disconnect() }
        #expect(socket.request?["context"]?["conversation_presentations"] == .array([.string("sheet")]))
        socket.reviewSnapshot()
        let review = try #require(page.view?.review)
        let task = Task { await page.perform(review.buttons[0].action) }
        for _ in 0..<30 where socket.request?["request"]?.string != "event" { await Task.yield() }
        let event = try #require(socket.request?["interaction"]?["event_id"]?.string)
        socket.receipt(event, result: Self.intent)
        socket.receipt(event, result: Self.intent)
        await Task.yield()
        #expect(host.opened.isEmpty)
        socket.delta()
        #expect(await task.value == .init())
        socket.receipt(event, result: Self.intent)
        let visit = try #require(host.opened.first)
        #expect(host.opened.count == 1 && visit.isCurrent && host.destinations.isEmpty)
        visit.draft = "keep"
        page.stream?.refresh()
        socket.reviewSnapshot(version: 2)
        #expect(visit.isCurrent && visit.draft == "keep")
        host.mode = nil
        page.mountConversationHost(host)
        #expect(!visit.isCurrent && visit.draft.isEmpty)
        #expect(socket.request?["request"] == .string("open"))
        #expect(socket.request?["context"]?["conversation_presentations"] == nil)
    }

    @Test func forbiddenStreamAndSessionClosureRetireTheVisit() async throws {
        for forbidden in [false, true] {
            let socket = ExtensionPageStreamTests.Socket(features: Self.streamFeatures)
            let connection = socket.connect()
            let host = Host()
            let page = host.page(FakeHub(), connection: connection)
            defer { page.stream?.close(); connection.disconnect() }
            socket.reviewSnapshot()
            let review = try #require(page.view?.review)
            let task = Task { await page.perform(review.buttons[0].action) }
            for _ in 0..<30 where socket.request?["request"]?.string != "event" { await Task.yield() }
            let event = try #require(socket.request?["interaction"]?["event_id"]?.string)
            socket.delta()
            socket.receipt(event, result: Self.intent)
            _ = await task.value
            let visit = try #require(host.opened.first)
            visit.draft = "private"
            if forbidden {
                page.stream?.refresh()
                try socket.failRequest("forbidden")
                #expect(page.conversationAccess == nil)
            } else {
                socket.emit(#"{"type":"extension_ui_stream","kind":"closed","manager":"owner","session":"session"}"#)
            }
            socket.receipt(event, result: Self.intent)
            #expect(!visit.isCurrent && visit.draft.isEmpty && host.closed.count == 1 && host.opened.count == 1)
        }
    }

    @Test func noStreamOfferWithoutHostOrKnownManager() {
        for mounted in [true, false] {
            let socket = ExtensionPageStreamTests.Socket(features: Self.streamFeatures)
            let connection = socket.connect()
            let host = Host()
            let page = host.page(FakeHub(), manager: mounted ? "missing" : "owner", connection: connection, mounted: mounted)
            #expect(socket.request?["request"] == .string("open"))
            #expect(socket.request?["context"]?["conversation_presentations"] == nil)
            page.stream?.close()
            connection.disconnect()
        }
    }
}
