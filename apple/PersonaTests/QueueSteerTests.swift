import Foundation
import Testing
import UIKit
@testable import Persona
import PersonaWire

/// Steering a queue (#6088, #27885): which sessions get Send Now and Move Up / Down, and the order a move asks for.
@MainActor
struct QueueSteerTests {
    private func session(_ extra: String) throws -> Session {
        let json = #"{"machine_id":"m","session_id":"s","title":"t","cwd":"/tmp/p","status":"working","state":"working""# + extra + "}"
        return try JSON.decoder.decode(Session.self, from: Data(json.utf8))
    }

    private func photoPayload() throws -> ImagePayload {
        let image = UIGraphicsImageRenderer(size: CGSize(width: 2, height: 2)).image { _ in }
        return ImagePayload(mime: "image/png", data: try #require(image.pngData()).base64EncodedString())
    }

    /// A folder of its own for each model: these tests share the session key m/s, and the composer's saved state would
    /// otherwise carry one test's draft into the next one's starting composer (#24231 saw "photo" from a sibling test).
    private static func scratch() -> URL {
        let url = URL.temporaryDirectory.appending(path: "queue-steer-\(UUID().uuidString)")
        try? FileManager.default.createDirectory(at: url, withIntermediateDirectories: true)
        return url
    }

    private func personaModel(_ raw: String, payload: ImagePayload) throws -> (model: AppModel, key: SessionKey) {
        let response: [String: Any] = ["queue": [raw], "images": [[["mime": payload.mime, "data": payload.data]]]]
        let hub = FakeHub()
        hub.on("POST", "/api/v1/sessions/m/s/queue", json: String(decoding: try JSONSerialization.data(withJSONObject: response), as: UTF8.self))
        let model = AppModel(stateFolder: Self.scratch())
        model.apiForTests = hub.client
        let queued = String(decoding: try JSONSerialization.data(withJSONObject: [raw]), as: UTF8.self)
        model.applySessions([MachineRef(group: "", id: "m"): [try session(",\"assistant\":true,\"queued\":" + queued)]])
        return (model, SessionKey(machineID: "m", sessionID: "s"))
    }

    @Test func aMoveIsTheQueueInItsNewOrder() {
        #expect(QueueOrder.moved(count: 3, index: 1, by: -1) == [1, 0, 2])
        #expect(QueueOrder.moved(count: 3, index: 1, by: 1) == [0, 2, 1])
        #expect(QueueOrder.moved(count: 3, index: 0, by: -1) == nil, "the first one goes no higher")
        #expect(QueueOrder.moved(count: 3, index: 2, by: 1) == nil, "the last one goes no lower")
        #expect(QueueOrder.moved(count: 3, index: 5, by: -1) == nil, "an index the queue no longer has")
    }

    @Test func ownQueueCountLeavesRelayedMessagesOutAndClampsTheirCount() throws {
        let queue = #","queued":["one","two","relay"]"#
        #expect(try session(queue).ownQueuedCount == 3, "an older hub has only the user's own messages")
        #expect(try session(queue + #","queued_relayed":1"#).ownQueuedCount == 2)
        #expect(try session(queue + #","queued_relayed":99"#).ownQueuedCount == 0, "a stale count cannot make the own count negative")
        #expect(try session(queue + #","queued_relayed":-2"#).ownQueuedCount == 3, "a malformed negative count is none")
    }

    /// A capabilities object that sends, with `queue_send_now` as given (nil: the key left out, as an older node does).
    private static func caps(sendNow: Bool?, send: Bool = true) -> String {
        let said = sendNow.map { #","queue_send_now":\#($0)"# } ?? ""
        return #","capabilities":{"read":true,"send":\#(send),"interrupt":true,"terminal":true\#(said)}"#
    }

    @Test func queueSendNowDecodes() throws {
        let decode = { (raw: String) throws -> Bool? in
            try JSON.decoder.decode(SessionCapabilities.self, from: Data(raw.utf8)).queueSendNow
        }
        #expect(try decode(#"{"send":true,"queue_send_now":true}"#) == true)
        #expect(try decode(#"{"send":true,"queue_send_now":false}"#) == false)
        #expect(try decode(#"{"send":true}"#) == nil, "an older node leaves it out")
        #expect(try decode(#"{"send":true,"queue_send_now":"yes"}"#) == nil, "a value this app cannot read is no answer")
        let agy = try session(#","agent":"agy","pane_id":"w1:p1""# + Self.caps(sendNow: true))
        #expect(agy.capabilities?.queueSendNow == true)
        let again = try JSON.decoder.decode(Session.self, from: JSON.encoder.encode(agy))
        #expect(again.capabilities?.queueSendNow == true, "kept when the session is saved and read back")
    }

    /// The node's `queue_send_now` decides Send Now for every Agent that is not the main chat, as on the web (#27885):
    /// true and false win over the agent, and an omitted one falls back to Claude Code, Antigravity CLI and Codex.
    @Test func queueSendNowDecidesSendNowForEveryAgent() throws {
        for agent in ["agy", "codex", "claude"] {
            let pane = #","agent":"\#(agent)","pane_id":"w1:p1""#
            #expect(try session(pane + Self.caps(sendNow: true)).steersQueue, "\(agent): the node says it can")
            #expect(try !session(pane + Self.caps(sendNow: false)).steersQueue, "\(agent): the node says it cannot")
            #expect(try session(pane + Self.caps(sendNow: nil)).steersQueue, "\(agent): an older node, the web's fallback")
            #expect(try session(pane).steersQueue, "\(agent): an older node with no capabilities at all")
            #expect(try !session(pane + Self.caps(sendNow: true, send: false)).steersQueue,
                    "\(agent): never where nothing can be sent")
            #expect(try !session(pane + #","archived":true"#).steersQueue, "\(agent): a stopped Agent takes no messages")
        }
        #expect(try session(#","pane_id":"w1:p1""#).steersQueue, "an older hub that does not name the agent: Claude")
        #expect(try !session(#","agent":"opencode","pane_id":"w1:p1""# + Self.caps(sendNow: nil)).steersQueue,
                "an agent the fallback does not know waits for its node to say")
        #expect(try session(#","agent":"opencode","pane_id":"w1:p1""# + Self.caps(sendNow: true)).steersQueue)
    }

    /// A runtime's session (Orca, Paseo, agy's own runtime) takes Send Now only where its runtime says so (#27885).
    @Test func aRuntimeSessionSendsNowOnlyWhereItsRuntimeSays() throws {
        let runtime = #","agent":"agy","source_kind":"runtime""#
        #expect(try session(runtime + Self.caps(sendNow: true)).steersQueue)
        #expect(try !session(runtime + Self.caps(sendNow: false)).steersQueue)
        #expect(try !session(runtime + Self.caps(sendNow: nil)).steersQueue, "the web's fallback leaves runtimes out")
        let desktop = #","agent":"codex","source_kind":"codex_app_server""#
        #expect(try !session(desktop + Self.caps(sendNow: false)).steersQueue, "an external Codex owner says no")
    }

    /// Persona conversations other than the main one (another chat, a direction's or a space's) keep Send Now; the node's
    /// word wins there too, as on the web.
    @Test func everyPersonaConversationSendsNow() throws {
        #expect(try session(#","assistant":true"#).steersQueue, "a Persona conversation")
        #expect(try session(#","assistant":true,"space":"health""#).steersQueue, "a space's conversation")
        #expect(try session(#","assistant":true,"agent":"agy""#).steersQueue, "a Persona conversation running on agy")
        #expect(try session(#","assistant":true,"agent":"codex","pane_id":"w1:p1""#).steersQueue)
        #expect(try !session(#","assistant":true"# + Self.caps(sendNow: false)).steersQueue)
        #expect(try !session(#","assistant":true"# + Self.caps(sendNow: nil, send: false)).steersQueue)
    }

    /// Move Up / Down is not Send Now (#27885): an Antigravity CLI's node takes Send Now but no new order
    /// (`queue_edit: false`), so only a Claude Code in a terminal and a Persona conversation reorder, as before.
    @Test func onlyAClaudeInATerminalOrAPersonaChatReordersItsQueue() throws {
        #expect(try session(#","agent":"claude","pane_id":"w1:p1""#).reordersQueue)
        #expect(try session(#","pane_id":"w1:p1""#).reordersQueue, "an older hub that does not name the agent: Claude")
        #expect(try session(#","assistant":true"#).reordersQueue)
        #expect(try !session(#","agent":"agy","pane_id":"w1:p1""# + Self.caps(sendNow: true)).reordersQueue)
        #expect(try !session(#","agent":"codex","pane_id":"w1:p1""# + Self.caps(sendNow: true)).reordersQueue)
        #expect(try !session(#","agent":"claude""#).reordersQueue, "not in a terminal pane")
        #expect(try !session(#","agent":"claude","pane_id":"w1:p1""# + Self.caps(sendNow: true, send: false)).reordersQueue)
    }

    /// Send Now from an Agent that is not Claude Code reaches the hub (#27885): the app adds no Claude-only gate.
    @Test func sendNowFromAnAntigravityAgentReachesTheHub() async throws {
        let hub = FakeHub()
        hub.on("POST", "/api/v1/sessions/m/s/queue/send-now", json: #"{"sent":true}"#)
        let model = AppModel(stateFolder: Self.scratch())
        model.apiForTests = hub.client
        let agy = try session(#","agent":"agy","pane_id":"w1:p1","queued":["one"]"# + Self.caps(sendNow: true))
        #expect(agy.steersQueue)
        model.applySessions([MachineRef(group: "", id: "m"): [agy]])
        await model.sendQueuedNow(SessionKey(machineID: "m", sessionID: "s"))
        #expect(hub.sent("POST", "/api/v1/sessions/m/s/queue/send-now").count == 1)
        #expect(model.toast?.style == .success, "\(String(describing: model.toast?.message))")
    }

    @Test func relayedMessagesCannotBeEditedMovedOrSentNow() async throws {
        let hub = FakeHub()
        hub.on("POST", "/api/v1/sessions/m/s/queue", json: #"{"queue":["one","two","relay"]}"#)
        hub.on("POST", "/api/v1/sessions/m/s/queue/send-now", json: #"{"sent":true}"#)
        let model = AppModel(stateFolder: Self.scratch())
        model.apiForTests = hub.client
        let ref = MachineRef(group: "", id: "m")
        model.applySessions([ref: [try session(#","assistant":true,"queued":["one","two","relay"],"queued_relayed":1"#)]])
        let key = SessionKey(machineID: "m", sessionID: "s")
        await model.editQueued(key, index: 2, delete: true)
        await model.moveQueued(key, index: 2, by: -1)

        model.applySessions([ref: [try session(#","assistant":true,"queued":["relay"],"queued_relayed":1"#)]])
        await model.sendQueuedNow(key)
        #expect(hub.sent("POST", "/api/v1/sessions/m/s/queue").isEmpty, "relayed messages are not queue-edit indexes")
        #expect(hub.sent("POST", "/api/v1/sessions/m/s/queue/send-now").isEmpty, "nothing of the user's own waits to send")
    }

    /// The shared wire samples of a Persona chat's take-back (spec/fixtures/wire/queue.json): a message without photos
    /// is `null` among the others' photos, and no `images` at all when none has any (#5858).
    private static func wireSample(_ name: String) throws -> Data {
        let repo = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        let all = try JSONSerialization.jsonObject(with: Data(contentsOf: repo.appending(path: "spec/fixtures/wire/queue.json"))) as? [[String: Any]]
        let sample = try #require(all?.first { $0["name"] as? String == name }?["input"])
        return try JSONSerialization.data(withJSONObject: sample)
    }

    @Test func theWireSamplesDecode() throws {
        let mixed = try JSON.decoder.decode(APIClient.QueueResponse.self, from: Self.wireSample("queue_edit_images"))
        #expect(mixed.queue == ["请看这张图。", "再检查一遍。"])
        #expect(mixed.images?.map(\.count) == [1, 0])
        #expect(mixed.images?.first?.first?.mime == "image/png")
        let words = try JSON.decoder.decode(APIClient.QueueResponse.self, from: Self.wireSample("queue_edit_words"))
        #expect(words.queue.count == 2 && words.images == nil)
    }

    /// Taking either message back from a queue where only one has photos works, and each comes back with its own
    /// photos (#5858: the null element failed the whole take-back).
    @Test func takeBackFromAQueueWhereOnlySomeHavePhotos() async throws {
        let answer = try Self.wireSample("queue_edit_images")
        for (index, text, photos) in [(1, "再检查一遍。", 0), (0, "请看这张图。", 1)] {
            let hub = FakeHub()
            hub.on("POST", "/api/v1/sessions/m/s/queue", json: String(decoding: answer, as: UTF8.self))
            let model = AppModel(stateFolder: Self.scratch())
            model.apiForTests = hub.client
            model.applySessions([MachineRef(group: "", id: "m"): [try session(#","assistant":true,"queued":["请看这张图。","再检查一遍。"]"#)]])
            let key = SessionKey(machineID: "m", sessionID: "s")
            await model.editQueued(key, index: index, delete: false)
            #expect(model.toast?.style != .error, "message \(index): \(String(describing: model.toast?.message))")
            #expect(model.drafts[key] == text)
            #expect(model.composerAttachments(key).images.count == photos)
        }
    }

    @Test func personaPhotoOnlyTakeBackOmitsStandInWords() async throws {
        let standIn = String(localized: "Please look at the image [Assistant View 5ad878]")
        let (model, key) = try personaModel(standIn, payload: photoPayload())
        await model.editQueued(key, index: 0, delete: false)
        #expect((model.drafts[key] ?? "").isEmpty, "the composer wrote these words, not the person taking the photo back")
        #expect(model.composerAttachments(key).images.count == 1)
    }

    @Test func personaTakeBackKeepsOverflowPhotosButCannotSendThemAll() async throws {
        let restored = try photoPayload()
        let (model, key) = try personaModel("photo", payload: restored)
        let held = model.composerAttachments(key)
        let existing = ImagePayload(mime: "image/jpeg", data: "eA==")
        let limit = model.imageLimits(key).perMessage // the hub's (#12973): the standard 20 with no hello
        held.images = (0..<limit).map { _ in (UIImage(), existing) }

        await model.editQueued(key, index: 0, delete: false)
        #expect(held.images.count == limit + 1, "a pathless hub photo must not disappear when the composer is full")
        #expect(held.images.last?.1.data == restored.data)

        let accepted = model.sendNow(key, text: "next", images: held.images.map(\.1))
        #expect(!accepted)
        #expect(model.chat(key).pending.isEmpty, "restoring may exceed the hub's pictures, but sending more stays blocked")
        #expect(model.toast?.style == .error)
    }

    @Test func personaTakeBackKeepsAPhotoThatCannotBePreviewed() async throws {
        let invalid = ImagePayload(mime: "image/png", data: "AA==")
        let (model, key) = try personaModel("photo", payload: invalid)
        await model.editQueued(key, index: 0, delete: false)
        let held = model.composerAttachments(key)
        #expect(held.images.count == 1, "an undecodable thumbnail must not drop the original payload")
        #expect(held.images.first?.1.data == invalid.data)
        #expect(model.toast?.style == .info)
        #expect(model.toast?.message == String(localized: "Moved back to the input box. \(1) photos could not be previewed; their original data is kept."),
                "the person is told that the original could not be previewed")
    }

    @Test func queuePhotoMarksFollowTheOwnQueueAndOutbox() {
        let store = ChatStore(key: SessionKey(machineID: "m", sessionID: "s"))
        store.updateQueuePhotoMarks(queued: ["one", "relay"], own: 1)
        #expect(store.queuePhotoMarks == [0])

        store.pending = [PendingMessage(text: "one", images: [ImagePayload(mime: "image/png", data: "AA==")])]
        #expect(store.queuePhotoMarks == [1], "the outbox change derives the mark once for the view")

        store.updateQueuePhotoMarks(queued: ["relay"], own: 0)
        #expect(store.queuePhotoMarks.isEmpty, "relayed rows never borrow a local pending message's photos")
    }
}
