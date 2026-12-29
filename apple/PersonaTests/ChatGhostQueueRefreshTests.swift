import Foundation
import PersonaWire
import Testing
@testable import Persona

@MainActor @Suite(.serialized)
struct ChatGhostQueueRefreshTests {
    private let key = SessionKey(machineID: "demo", sessionID: "chat")
    private let path = "/api/v1/sessions"
    private let empty = #"{"sessions":[{"machine_id":"demo","session_id":"chat","assistant":true,"title":"Fresh"}],"revision":"r2"}"#

    private func fixture(_ hub: FakeHub) throws -> AppModel {
        let model = AppModel(stateFolder: URL.temporaryDirectory.appending(path: UUID().uuidString))
        var client = hub.client
        client.sessionLookup = true
        model.apiForTests = client
        let json = #"{"machine_id":"demo","session_id":"chat","assistant":true,"title":"Old","state":"idle","status":"idle","queued":["来自「Source」（不唤醒）：note"],"queued_relayed":1}"#
        let row = try JSON.decoder.decode(Session.self, from: Data(json.utf8))
        model.applySessions([key.machineRef: [row]])
        hub.on("GET", path, json: empty)
        return model
    }

    private func expectCleared(_ model: AppModel, hub: FakeHub, reads: Int) async {
        for _ in 0..<200 where model.latest(key)?.title != "Fresh" || model.detailReads[key] != nil {
            try? await Task.sleep(for: .milliseconds(10))
        }
        #expect(model.latest(key)?.title == "Fresh")
        #expect(model.latest(key)?.queued == nil)
        #expect(model.latest(key)?.queuedRelayed == nil)
        let requests = hub.sent("GET", path).filter { $0.query["summary"] == "0" }
        #expect(requests.count == reads)
        #expect(requests.allSatisfy { $0.query["session_id"] == key.sessionID })
    }

    @Test func changedSummariesCoalesceOneRetryWhileDetailIsInFlight() async throws {
        let hub = FakeHub()
        let model = try fixture(hub)
        model.subscribers[key] = [UUID()]
        var reads = 0
        hub.on("GET", path) { [weak model] _ in
            reads += 1
            if reads == 1 {
                for title in ["First", "Second"] {
                    let json = #"{"machine_id":"demo","session_id":"chat","title":"\#(title)","waiting":false}"#
                    let summary = try JSON.decoder.decode(Session.self, from: Data(json.utf8))
                    model?.landSessionSummaries([summary], group: key.group)
                    #expect(model?.latest(key)?.queuedRelayed == 1)
                }
            }
            return Data(empty.utf8)
        }
        await model.refreshSessionDetail(key, force: true)
        await expectCleared(model, hub: hub, reads: 2)
    }

    private func link(_ hub: FakeHub, group: String = "") -> HubLink {
        let pins = PinsStore(deps: .init(api: { nil }, report: { _ in }, suffix: group))
        let link = HubLink(group: group, config: hub.client.config, pins: pins)
        link.transportForTests = hub.client.transport
        return link
    }

    @Test func firstPagedLandingRecoversAnEarlySubscriptionOnlyOnce() async throws {
        let hub = FakeHub()
        let model = try fixture(hub)
        model.subscribers[key] = [UUID()]
        let connection = link(hub)
        let list = model.sessionLists.list(connection, model: model)
        await model.refreshSessionDetail(key)
        #expect(hub.sent("GET", path).isEmpty)
        hub.on("GET", path) { request in
            if request.query["summary"] == "0" { return Data(empty.utf8) }
            if request.query["counts"] == "1" {
                return Data(#"{"total":1,"machine":{},"project":{},"group":{},"state":{},"revision":"r1"}"#.utf8)
            }
            return Data(#"{"sessions":[{"machine_id":"demo","session_id":"chat","waiting":false}],"has_more":false,"revision":"r1","total":1}"#.utf8)
        }
        await list.load()
        #expect(list.paged)
        await expectCleared(model, hub: hub, reads: 1)
        await list.reload()
        #expect(hub.sent("GET", path).filter { $0.query["summary"] == "0" }.count == 1)
    }

    @Test func reconnectRefreshesOnlyHeldChatsOnThatHub() async throws {
        let hub = FakeHub()
        let model = try fixture(hub)
        model.links = [link(hub, group: "other"), link(hub)]
        model.hubGroup = "other"
        model.subscribers[key] = [UUID()]
        model.subscribers[SessionKey(group: "other", machineID: "demo", sessionID: "elsewhere")] = [UUID()]
        model.visibleSession = key
        model.didConnect(key.group)
        await expectCleared(model, hub: hub, reads: 1)
    }

    @Test func emptyDeliveryForcesDetailEvenWithoutPaging() async throws {
        let hub = FakeHub()
        let model = try fixture(hub)
        model.linksUpForTests = true
        model.visibleSession = key
        hub.on("POST", "/api/v1/assistant/conversations/chat/relays/deliver", json: #"{"queued_count":0}"#)
        await model.deliverQueuedRelays(key)
        #expect(model.toast?.style == .info)
        await expectCleared(model, hub: hub, reads: 1)
    }
}
