import Foundation
import Testing
@testable import Persona

@MainActor
struct KBProjectMemoryTests {
    private let projectID = "project-a"
    private var listPath: String { "/api/v1/kb/projects/\(projectID)/memory" }

    private func record(
        id: String = "record-1",
        type: String = "outcome",
        text: String = "A conclusion",
        recordedAt: String? = "2026-12-01T00:00:00Z"
    ) -> KBProjectMemoryRecord {
        KBProjectMemoryRecord(id: id, type: type, text: text, recordedAt: recordedAt)
    }

    @Test func decodesRecordsAndEmptyList() throws {
        let json = #"{"records":[{"id":"r1","type":"decision","text":"Keep it simple","recorded_at":"2026-12-01T00:00:00Z"}]}"#
        let list = try JSONDecoder().decode(KBProjectMemoryList.self, from: Data(json.utf8))

        #expect(list.records.count == 1)
        #expect(list.records[0].id == "r1")
        #expect(list.records[0].type == "decision")
        #expect(list.records[0].text == "Keep it simple")
        #expect(list.records[0].recordedAt == "2026-12-01T00:00:00Z")

        let empty = try JSONDecoder().decode(
            KBProjectMemoryList.self,
            from: Data(#"{"records":[]}"#.utf8)
        )
        #expect(empty.records.isEmpty)
    }

    @Test func emptyListIsReadyAndVisible() async throws {
        let hub = FakeHub()
        hub.on("GET", listPath, json: #"{"records":[]}"#)
        let model = KBProjectMemoryModel()

        await model.load(projectID: projectID, api: hub.client)

        #expect(model.phase == .ready)
        #expect(model.entries.isEmpty)
        #expect(model.isVisible)
    }

    @Test func encodesProjectAndRecordPathSegments() async throws {
        let encodedProject = "project%20a%2Fteam"
        let encodedRecord = "record%201%2Foutcome"
        let memoryPath = "/api/v1/kb/projects/\(encodedProject)/memory"
        let retirePath = "\(memoryPath)/\(encodedRecord)"

        let hub = FakeHub()
        hub.on("GET", memoryPath, json: #"{"records":[]}"#)
        hub.on("DELETE", retirePath, json: #"{"status":"created","records":[]}"#)
        let model = KBProjectMemoryModel()

        await model.load(projectID: "project a/team", api: hub.client)
        #expect(hub.sent("GET", memoryPath).count == 1)
        #expect(hub.sent("GET", "/api/v1/kb/projects/project a/team/memory").isEmpty)

        let entry = KBProjectMemoryEntry(record: record(id: "record 1/outcome"), dateText: "")
        model.confirm(entry)
        await model.confirm()

        #expect(hub.sent("DELETE", retirePath).count == 1)
    }

    @Test(arguments: [404, 405, 501])
    func oldHubStatusesHideSection(status: Int) async throws {
        let hub = FakeHub()
        hub.on("GET", listPath) { _ in
            throw APIError(status: status, message: "not found")
        }
        let model = KBProjectMemoryModel()

        await model.load(projectID: projectID, api: hub.client)

        #expect(model.phase == .unavailable)
        #expect(model.isVisible == false)
        #expect(model.loadError == nil)
    }

    @Test func forbiddenAndServerErrorsShowHumanRetry() async throws {
        let hub = FakeHub()
        var attempts = 0
        hub.on("GET", listPath) { _ in
            attempts += 1
            if attempts == 1 {
                throw APIError(status: 403, message: "Forbidden")
            }
            return Data(#"{"records":[]}"#.utf8)
        }
        let model = KBProjectMemoryModel()

        await model.load(projectID: projectID, api: hub.client)
        #expect(model.phase == .error)
        #expect(model.isVisible)
        #expect(model.loadError?.contains("HTTP") == false)
        #expect(model.loadError?.isEmpty == false)

        await model.retry()
        #expect(model.phase == .ready)
        #expect(hub.sent("GET", listPath).count == 2)

        let serverHub = FakeHub()
        serverHub.on("GET", listPath) { _ in
            throw APIError(status: 500, message: "internal")
        }
        let serverModel = KBProjectMemoryModel()
        await serverModel.load(projectID: projectID, api: serverHub.client)
        #expect(serverModel.phase == .error)
        #expect(serverModel.loadError?.contains("HTTP 500") == false)
        #expect(serverModel.loadError?.contains("500") == false)
    }

    @Test func networkErrorShowsRetryState() async throws {
        let hub = FakeHub()
        hub.on("GET", listPath) { _ in
            throw URLError(.notConnectedToInternet)
        }
        let model = KBProjectMemoryModel()

        await model.load(projectID: projectID, api: hub.client)

        #expect(model.phase == .error)
        #expect(model.loadError?.isEmpty == false)
    }

    @Test func retiresWithReasonAndOmitsEmptyReasonBody() async throws {
        let hub = FakeHub()
        hub.on("GET", listPath, json: #"{"records":[{"id":"record-1","type":"outcome","text":"Done"}]}"#)
        var reasonBody: Data?
        hub.on("DELETE", "/api/v1/kb/projects/\(projectID)/memory/record-1") { request in
            reasonBody = request.body
            return Data(#"{"status":"created","records":[]}"#.utf8)
        }
        let model = KBProjectMemoryModel()
        await model.load(projectID: projectID, api: hub.client)
        #expect(model.entries.count == 1)

        model.confirm(model.entries[0])
        model.reason = "no longer current"
        await model.confirm()

        #expect(model.retiring == nil)
        #expect(model.entries.isEmpty)
        #expect(model.retireBusy == false)
        let payload = try JSONDecoder().decode([String: String].self, from: reasonBody ?? Data())
        #expect(payload["reason"] == "no longer current")

        let emptyHub = FakeHub()
        emptyHub.on("GET", listPath, json: #"{"records":[{"id":"record-1","type":"outcome","text":"Done"}]}"#)
        var emptyBody: Data?
        emptyHub.on("DELETE", "/api/v1/kb/projects/\(projectID)/memory/record-1") { request in
            emptyBody = request.body
            return Data(#"{"status":"created","records":[]}"#.utf8)
        }
        let emptyModel = KBProjectMemoryModel()
        await emptyModel.load(projectID: projectID, api: emptyHub.client)
        emptyModel.confirm(emptyModel.entries[0])
        emptyModel.reason = "   "
        await emptyModel.confirm()

        #expect(emptyBody == nil)
        #expect(emptyModel.retiring == nil)
    }

    @Test func failedRetireKeepsDialogReasonAndRestoresRow() async throws {
        let hub = FakeHub()
        hub.on("GET", listPath, json: #"{"records":[{"id":"record-1","type":"pitfall","text":"Watch locks"}]}"#)
        hub.on("DELETE", "/api/v1/kb/projects/\(projectID)/memory/record-1") { _ in
            throw APIError(status: 500, message: "internal")
        }
        let model = KBProjectMemoryModel()
        await model.load(projectID: projectID, api: hub.client)
        model.confirm(model.entries[0])
        model.reason = "still relevant?"

        await model.confirm()

        #expect(model.retiring?.id == "record-1")
        #expect(model.reason == "still relevant?")
        #expect(model.retireBusy == false)
        #expect(model.retireError?.isEmpty == false)
        #expect(model.retireError?.contains("HTTP") == false)
        #expect(model.entries.map(\.id) == ["record-1"])

        hub.on("DELETE", "/api/v1/kb/projects/\(projectID)/memory/record-1") { _ in
            Data(#"{"status":"created","records":[]}"#.utf8)
        }
        await model.confirm()

        #expect(model.retiring == nil)
        #expect(model.entries.isEmpty)
        #expect(model.retireError == nil)
    }

    @Test func staleRefreshDoesNotOverwriteRetireFailure() async throws {
        let hub = FakeHub()
        hub.on("GET", listPath, json: #"{"records":[{"id":"record-1","type":"outcome","text":"current"}]}"#)
        hub.on("DELETE", "/api/v1/kb/projects/\(projectID)/memory/record-1") { _ in
            throw APIError(status: 500, message: "internal")
        }

        let model = KBProjectMemoryModel()
        await model.load(projectID: projectID, api: hub.client)
        #expect(model.entries.map(\.id) == ["record-1"])

        let (enteredStream, enteredContinuation) = AsyncStream.makeStream(of: Void.self)
        let (releaseStream, releaseContinuation) = AsyncStream.makeStream(of: Void.self)
        hub.onAsync("GET", listPath) { _ in
            enteredContinuation.yield(())
            for await _ in releaseStream { break }
            return Data(#"{"records":[{"id":"late","type":"outcome","text":"late list"}]}"#.utf8)
        }

        let refreshTask = Task { await model.load(projectID: projectID, api: hub.client) }
        for await _ in enteredStream { break }

        model.confirm(model.entries[0])
        model.reason = "why"
        await model.confirm()

        #expect(model.retiring?.id == "record-1")
        #expect(model.retireError != nil)
        #expect(model.entries.map(\.id) == ["record-1"])

        releaseContinuation.finish()
        await refreshTask.value

        #expect(model.retiring?.id == "record-1")
        #expect(model.retireError != nil)
        #expect(model.reason == "why")
        #expect(model.entries.map(\.id) == ["record-1"])
    }

    @Test(arguments: [
        "2026-12-27T18:10:50.123456789Z",
        "2026-12-27T18:10:50.123456+08:00",
        "2026-12-27T18:10:50.123Z",
        "2026-12-27T18:10:50Z",
    ])
    func dateTextFormatsRFC3339Timestamps(_ raw: String) {
        #expect(KBProjectMemoryModel.dateText(raw) != "")
    }

    @Test func dateTextKeepsNanosecondInstant() {
        // The hub writes Go RFC3339Nano (up to nine digits); it is the same instant once cut to milliseconds.
        let nanosecond = KBProjectMemoryModel.dateText("2026-12-27T18:10:50.123456789Z")
        #expect(nanosecond != "")
        #expect(nanosecond == KBProjectMemoryModel.dateText("2026-12-27T18:10:50.123Z"))
    }

    @Test func dateTextKeepsMicrosecondOffsetInstant() {
        // 18:10:50 +08:00 is 10:10:50 UTC.
        let offset = KBProjectMemoryModel.dateText("2026-12-27T18:10:50.123456+08:00")
        #expect(offset != "")
        #expect(offset == KBProjectMemoryModel.dateText("2026-12-27T10:10:50.123Z"))
    }

    @Test func dateTextSafelyReturnsEmptyForMissingOrInvalid() {
        #expect(KBProjectMemoryModel.dateText(nil) == "")
        #expect(KBProjectMemoryModel.dateText("") == "")
        #expect(KBProjectMemoryModel.dateText("not-a-date") == "")
        #expect(KBProjectMemoryModel.dateText("2026-13-40T99:99:99Z") == "")
    }
}
