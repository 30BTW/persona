import Foundation
import SwiftUI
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

    // MARK: - Phone and iPad mounting

    @Test func compactAndRegularSizesMountProjectMemory() {
        #expect(KBProjectSectionMount.shows(kind: KBKind.projects.rawValue, horizontalSizeClass: .compact))
        #expect(KBProjectSectionMount.shows(kind: KBKind.projects.rawValue, horizontalSizeClass: .regular))
        #expect(KBProjectSectionMount.shows(kind: KBKind.projects.rawValue, horizontalSizeClass: nil))
        #expect(!KBProjectSectionMount.shows(kind: KBKind.topics.rawValue, horizontalSizeClass: .compact))
        #expect(!KBProjectSectionMount.shows(kind: KBKind.topics.rawValue, horizontalSizeClass: .regular))
        #expect(!KBProjectSectionMount.shows(kind: KBKind.chats.rawValue, horizontalSizeClass: .compact))
    }

    // MARK: - Refresh and 404 retirement convergence

    @Test func refreshFailureKeepsSnapshotAndShowsRefreshError() async throws {
        let errors: [Error] = [
            APIError(status: 500, message: "internal"),
            APIError(status: 404, message: "gone"),
            APIError(status: 403, message: "forbidden"),
            URLError(.notConnectedToInternet),
        ]
        for error in errors {
            let hub = FakeHub()
            var reads = 0
            hub.on("GET", listPath) { _ in
                reads += 1
                if reads == 1 {
                    return Data(#"{"records":[{"id":"note-1","type":"outcome","text":"Keep me"}]}"#.utf8)
                }
                throw error
            }
            let model = KBProjectMemoryModel()
            await model.load(projectID: projectID, api: hub.client)
            #expect(model.entries.map(\.id) == ["note-1"])

            await model.load(projectID: projectID, api: hub.client)

            #expect(model.phase == .ready)
            #expect(model.entries.map(\.id) == ["note-1"])
            #expect(model.refreshError?.isEmpty == false)
            #expect(model.loadError == nil)
            #expect(model.isVisible)

            hub.on("GET", listPath, json: #"{"records":[{"id":"note-1","type":"outcome","text":"Keep me"},{"id":"note-2","type":"decision","text":"New"}]}"#)
            await model.retry()
            #expect(model.phase == .ready)
            #expect(model.refreshError == nil)
            #expect(model.entries.map(\.id) == ["note-1", "note-2"])
        }
    }

    @Test func notFoundRetireRemovesRowClosesDialogAndReadsFreshList() async throws {
        let hub = FakeHub()
        var reads = 0
        hub.on("GET", listPath) { _ in
            reads += 1
            if reads == 1 {
                return Data(#"{"records":[{"id":"note-1","type":"outcome","text":"First"},{"id":"note-2","type":"decision","text":"Second"}]}"#.utf8)
            }
            return Data(#"{"records":[{"id":"note-2","type":"decision","text":"Second"}]}"#.utf8)
        }
        let retirePath = "/api/v1/kb/projects/\(projectID)/memory/note-1"
        hub.on("DELETE", retirePath) { _ in
            throw APIError(status: 404, message: "already gone")
        }
        let model = KBProjectMemoryModel()
        await model.load(projectID: projectID, api: hub.client)
        model.confirm(model.entries[0])
        model.reason = "old"

        await model.confirm()

        #expect(model.entries.map(\.id) == ["note-2"])
        #expect(model.retiring == nil)
        #expect(model.reason == "")
        #expect(model.retireError == nil)
        #expect(model.refreshError == nil)
        #expect(model.loadError == nil)
        #expect(model.retireBusy == false)
        #expect(hub.sent("GET", listPath).count == 2)
        #expect(hub.sent("DELETE", retirePath).count == 1)
    }

    @Test func loadDuringRetireQueuesOneFreshReadAndClearsBusy() async throws {
        let hub = ManualHub()
        let model = KBProjectMemoryModel()
        let path = "/api/v1/kb/projects/project-alpha/memory"
        let deletePath = "\(path)/note-1"

        let initial = Task { await model.load(projectID: "project-alpha", api: hub.client) }
        let firstReady = await hub.waitForPending(atLeast: 1)
        #expect(firstReady)
        let firstGet = try #require(hub.pendingRequest(method: "GET", path: path))
        hub.complete(firstGet.id, json: #"{"records":[{"id":"note-1","type":"outcome","text":"First"}]}"#)
        await initial.value
        #expect(model.entries.map(\.id) == ["note-1"])

        model.confirm(model.entries[0])
        model.reason = "outdated"
        let retireFlag = CompletionFlag()
        let retireTask = Task {
            await model.confirm()
            retireFlag.isDone = true
        }
        let deleteReady = await pumpUntil { hub.pendingRequest(method: "DELETE", path: deletePath) != nil }
        #expect(deleteReady)
        let deleteReq = try #require(hub.pendingRequest(method: "DELETE", path: deletePath))
        #expect(model.retireBusy)

        await model.load(projectID: "project-alpha", api: hub.client)
        await model.load(projectID: "project-alpha", api: hub.client)
        #expect(hub.sent("GET", path).count == 1)
        #expect(model.retireBusy)

        hub.complete(deleteReq.id, json: #"{"status":"created","records":[{"id":"note-1","type":"outcome","text":"stale"}]}"#)
        let catchupReady = await pumpUntil { hub.pendingRequest(method: "GET", path: path) != nil }
        #expect(catchupReady)
        let catchup = try #require(hub.pendingRequest(method: "GET", path: path))
        #expect(hub.sent("GET", path).count == 2)
        #expect(model.retireBusy == false)
        hub.complete(catchup.id, json: #"{"records":[]}"#)
        await retireTask.value

        #expect(retireFlag.isDone)
        #expect(model.entries.isEmpty)
        #expect(model.retiring == nil)
        #expect(model.retireBusy == false)
    }

    @Test func scopeSwitchDuringRetireClearsBusyAndIgnoresOldResponse() async throws {
        let hub = ManualHub()
        let model = KBProjectMemoryModel()
        let pathA = "/api/v1/kb/projects/project-alpha/memory"
        let pathB = "/api/v1/kb/projects/project-beta/memory"
        let deleteA = "\(pathA)/note-1"

        let initial = Task { await model.load(projectID: "project-alpha", api: hub.client) }
        let firstReady = await hub.waitForPending(atLeast: 1)
        #expect(firstReady)
        let firstGet = try #require(hub.pendingRequest(method: "GET", path: pathA))
        hub.complete(firstGet.id, json: #"{"records":[{"id":"note-1","type":"outcome","text":"First"}]}"#)
        await initial.value

        model.confirm(model.entries[0])
        model.reason = "outdated"
        let retireFlag = CompletionFlag()
        let retireTask = Task {
            await model.confirm()
            retireFlag.isDone = true
        }
        let deleteReady = await pumpUntil { hub.pendingRequest(method: "DELETE", path: deleteA) != nil }
        #expect(deleteReady)
        let deleteReq = try #require(hub.pendingRequest(method: "DELETE", path: deleteA))
        #expect(model.retireBusy)

        let switchTask = Task { await model.load(projectID: "project-beta", api: hub.client) }
        let betaReady = await pumpUntil { hub.pendingRequest(method: "GET", path: pathB) != nil }
        #expect(betaReady)
        let betaGet = try #require(hub.pendingRequest(method: "GET", path: pathB))
        #expect(model.retireBusy == false)
        #expect(model.retiring == nil)
        hub.complete(betaGet.id, json: #"{"records":[{"id":"beta-1","type":"decision","text":"Beta"}]}"#)
        await switchTask.value
        #expect(model.entries.map(\.id) == ["beta-1"])

        hub.complete(deleteReq.id, json: #"{"status":"created","records":[]}"#)
        await retireTask.value

        #expect(retireFlag.isDone)
        #expect(model.entries.map(\.id) == ["beta-1"])
        #expect(model.retireBusy == false)
        #expect(model.retiring == nil)
        #expect(model.phase == .ready)
    }

    @Test func hubSwitchDuringRetireClearsBusyAndIgnoresOldResponse() async throws {
        let hubA = ManualHub(url: "https://fake-alpha.invalid")
        let hubB = ManualHub(url: "https://fake-beta.invalid", firstID: 5000)
        let model = KBProjectMemoryModel()
        let path = "/api/v1/kb/projects/project-alpha/memory"
        let deletePath = "\(path)/note-1"

        let initial = Task { await model.load(projectID: "project-alpha", api: hubA.client) }
        let firstReady = await hubA.waitForPending(atLeast: 1)
        #expect(firstReady)
        let firstGet = try #require(hubA.pendingRequest(method: "GET", path: path))
        hubA.complete(firstGet.id, json: #"{"records":[{"id":"note-1","type":"outcome","text":"First"}]}"#)
        await initial.value

        model.confirm(model.entries[0])
        model.reason = "outdated"
        let retireFlag = CompletionFlag()
        let retireTask = Task {
            await model.confirm()
            retireFlag.isDone = true
        }
        let deleteReady = await pumpUntil { hubA.pendingRequest(method: "DELETE", path: deletePath) != nil }
        #expect(deleteReady)
        let deleteReq = try #require(hubA.pendingRequest(method: "DELETE", path: deletePath))
        #expect(model.retireBusy)

        let switchTask = Task { await model.load(projectID: "project-alpha", api: hubB.client) }
        let betaReady = await hubB.waitForPending(atLeast: 1)
        #expect(betaReady)
        let betaGet = try #require(hubB.pendingRequest(method: "GET", path: path))
        #expect(model.retireBusy == false)
        #expect(model.retiring == nil)
        hubB.complete(betaGet.id, json: #"{"records":[{"id":"hub-b-1","type":"outcome","text":"Other hub"}]}"#)
        await switchTask.value
        #expect(model.entries.map(\.id) == ["hub-b-1"])

        hubA.complete(deleteReq.id, json: #"{"status":"created","records":[]}"#)
        await retireTask.value

        #expect(retireFlag.isDone)
        #expect(model.entries.map(\.id) == ["hub-b-1"])
        #expect(model.retireBusy == false)
        #expect(model.retiring == nil)
    }

    @Test func staleLoadDoesNotOverwriteNewerRead() async throws {
        let hub = ManualHub()
        let model = KBProjectMemoryModel()
        let path = "/api/v1/kb/projects/project-alpha/memory"

        let first = Task { await model.load(projectID: "project-alpha", api: hub.client) }
        let firstReady = await hub.waitForPending(atLeast: 1)
        #expect(firstReady)
        let firstGet = try #require(hub.pendingRequest(method: "GET", path: path))

        // A second load for the same scope coalesces behind the first: still one request in flight.
        let second = Task { await model.load(projectID: "project-alpha", api: hub.client) }
        await second.value
        #expect(hub.sent("GET", path).count == 1)
        #expect(hub.pendingRequests(method: "GET", path: path).count == 1)

        // Completing the first read runs exactly one trailing read, which becomes the newer list.
        hub.complete(firstGet.id, json: #"{"records":[{"id":"note-1","type":"outcome","text":"old"}]}"#)
        let trailingReady = await pumpUntil { hub.sent("GET", path).count == 2 }
        #expect(trailingReady)
        let trailing = try #require(hub.pendingRequest(method: "GET", path: path))
        hub.complete(trailing.id, json: #"{"records":[{"id":"note-2","type":"outcome","text":"new"}]}"#)
        await first.value

        #expect(hub.sent("GET", path).count == 2)
        #expect(model.phase == .ready)
        #expect(model.entries.map(\.id) == ["note-2"])
    }

    @Test func switchingProjectWhileRequestInFlightIgnoresOldResponse() async throws {
        let hub = ManualHub()
        let model = KBProjectMemoryModel()
        let pathA = "/api/v1/kb/projects/project-alpha/memory"
        let pathB = "/api/v1/kb/projects/project-beta/memory"

        let alpha = Task { await model.activate(projectID: "project-alpha", api: hub.client) }
        let alphaReady = await hub.waitForPending(atLeast: 1)
        #expect(alphaReady)
        let alphaGet = try #require(hub.pendingRequest(method: "GET", path: pathA))

        let beta = Task { await model.activate(projectID: "project-beta", api: hub.client) }
        let betaReady = await pumpUntil { hub.pendingRequest(method: "GET", path: pathB) != nil }
        #expect(betaReady)
        #expect(hub.sent("GET", pathB).count == 1)
        let betaGet = try #require(hub.pendingRequest(method: "GET", path: pathB))
        hub.complete(betaGet.id, json: #"{"records":[{"id":"beta-1","type":"decision","text":"Beta"}]}"#)
        await beta.value
        #expect(model.entries.map(\.id) == ["beta-1"])

        hub.complete(alphaGet.id, json: #"{"records":[{"id":"alpha-1","type":"outcome","text":"Alpha"}]}"#)
        await alpha.value
        #expect(model.entries.map(\.id) == ["beta-1"])
        #expect(hub.sent("GET", pathA).count == 1)
        #expect(hub.sent("GET", pathB).count == 1)
    }

    // MARK: - Visibility gating and single-flight refresh

    private var notesJSON: String {
        #"{"records":[{"id":"note-1","type":"outcome","text":"First"}]}"#
    }

    @Test func hiddenRefreshOnlyRecordsUntilVisibleAndCatchesUpOnce() async throws {
        let hub = FakeHub()
        var reads = 0
        hub.on("GET", listPath) { _ in
            reads += 1
            return Data(#"{"records":[{"id":"note-\#(reads)","type":"outcome","text":"Read \#(reads)"}]}"#.utf8)
        }
        let model = KBProjectMemoryModel()
        await model.updateVisibility(mounted: true, tabActive: true, sceneActive: true)
        #expect(hub.sent("GET", listPath).isEmpty)
        await model.activate(projectID: projectID, api: hub.client)
        #expect(hub.sent("GET", listPath).count == 1)
        #expect(model.entries.map(\.id) == ["note-1"])

        // Old navigation page: onDisappear hides the page; Hello only records.
        await model.updateVisibility(mounted: false)
        await model.requestRefresh(projectID: projectID, api: hub.client)
        await model.requestRefresh(projectID: projectID, api: hub.client)
        #expect(hub.sent("GET", listPath).count == 1)
        await model.updateVisibility(mounted: true)
        #expect(hub.sent("GET", listPath).count == 2)
        #expect(model.entries.map(\.id) == ["note-2"])

        // Another tab picked.
        await model.updateVisibility(tabActive: false)
        await model.requestRefresh(projectID: projectID, api: hub.client)
        #expect(hub.sent("GET", listPath).count == 2)
        await model.updateVisibility(tabActive: true)
        #expect(hub.sent("GET", listPath).count == 3)

        // Background scene: Hello while inactive sends nothing.
        await model.updateVisibility(sceneActive: false)
        for _ in 0..<3 {
            await model.requestRefresh(projectID: projectID, api: hub.client)
        }
        #expect(hub.sent("GET", listPath).count == 3)
        await model.updateVisibility(sceneActive: true)
        #expect(hub.sent("GET", listPath).count == 4)
        #expect(model.entries.map(\.id) == ["note-4"])
    }

    @Test func hiddenHelloBeforeFirstVisitSendsNoRequestAndReadsOnArrival() async throws {
        let hub = FakeHub()
        hub.on("GET", listPath, json: notesJSON)
        let model = KBProjectMemoryModel()

        await model.requestRefresh(projectID: projectID, api: hub.client)
        #expect(hub.sent("GET", listPath).isEmpty)
        #expect(model.phase == .loading)

        await model.updateVisibility(mounted: true, tabActive: true, sceneActive: true)
        #expect(hub.sent("GET", listPath).count == 1)
        #expect(model.entries.map(\.id) == ["note-1"])
    }

    @Test func threeRefreshSourcesCoalesceToOneInFlightAndOneTrailing() async throws {
        let hub = ManualHub()
        let model = KBProjectMemoryModel()
        let path = "/api/v1/kb/projects/project-alpha/memory"
        await model.updateVisibility(mounted: true, tabActive: true, sceneActive: true)

        let initial = Task { await model.activate(projectID: "project-alpha", api: hub.client) }
        let initialReady = await hub.waitForPending(atLeast: 1)
        #expect(initialReady)
        let initialGet = try #require(hub.pendingRequest(method: "GET", path: path))
        hub.complete(initialGet.id, json: #"{"records":[{"id":"note-1","type":"outcome","text":"First"}]}"#)
        await initial.value
        #expect(hub.sent("GET", path).count == 1)

        // Pull, Hello and foreground arrive together while the first refresh is in flight.
        let pull = Task { await model.requestRefresh(projectID: "project-alpha", api: hub.client) }
        let pullReady = await hub.waitForPending(atLeast: 1)
        #expect(pullReady)
        #expect(hub.sent("GET", path).count == 2)
        let inFlight = try #require(hub.pendingRequest(method: "GET", path: path))

        await model.requestRefresh(projectID: "project-alpha", api: hub.client)
        await model.requestRefresh(projectID: "project-alpha", api: hub.client)
        #expect(hub.sent("GET", path).count == 2)
        #expect(hub.pendingRequests(method: "GET", path: path).count == 1)

        hub.complete(inFlight.id, json: #"{"records":[{"id":"note-2","type":"outcome","text":"Second"}]}"#)
        let trailingReady = await pumpUntil { hub.sent("GET", path).count == 3 }
        #expect(trailingReady)
        #expect(hub.pendingRequests(method: "GET", path: path).count == 1)
        let trailing = try #require(hub.pendingRequest(method: "GET", path: path))
        hub.complete(trailing.id, json: #"{"records":[{"id":"note-3","type":"outcome","text":"Third"}]}"#)
        await pull.value

        #expect(hub.sent("GET", path).count == 3)
        #expect(model.entries.map(\.id) == ["note-3"])
    }

    @Test func firstFrameOfflineThenRefreshSendsOneRequestEach() async throws {
        let hub = ManualHub()
        let model = KBProjectMemoryModel()
        let path = "/api/v1/kb/projects/project-alpha/memory"
        await model.updateVisibility(mounted: true, tabActive: true, sceneActive: true)

        let first = Task { await model.activate(projectID: "project-alpha", api: hub.client) }
        let firstReady = await hub.waitForPending(atLeast: 1)
        #expect(firstReady)
        let firstGet = try #require(hub.pendingRequest(method: "GET", path: path))
        hub.complete(firstGet.id, error: URLError(.notConnectedToInternet))
        await first.value
        #expect(hub.sent("GET", path).count == 1)
        #expect(model.phase == .error)
        #expect(model.loadError?.isEmpty == false)

        let retry = Task { await model.requestRefresh(projectID: "project-alpha", api: hub.client) }
        let retryReady = await hub.waitForPending(atLeast: 1)
        #expect(retryReady)
        #expect(hub.sent("GET", path).count == 2)
        let retryGet = try #require(hub.pendingRequest(method: "GET", path: path))
        hub.complete(retryGet.id, json: #"{"records":[{"id":"note-1","type":"outcome","text":"Back"}]}"#)
        await retry.value
        #expect(hub.sent("GET", path).count == 2)
        #expect(model.phase == .ready)
        #expect(model.entries.map(\.id) == ["note-1"])
    }

    @Test func failedReadStillRunsOneCoalescedTrailingRead() async throws {
        let hub = ManualHub()
        let model = KBProjectMemoryModel()
        let path = "/api/v1/kb/projects/project-alpha/memory"
        await model.updateVisibility(mounted: true, tabActive: true, sceneActive: true)

        let first = Task { await model.activate(projectID: "project-alpha", api: hub.client) }
        let firstReady = await hub.waitForPending(atLeast: 1)
        #expect(firstReady)
        let firstGet = try #require(hub.pendingRequest(method: "GET", path: path))
        await model.requestRefresh(projectID: "project-alpha", api: hub.client)
        #expect(hub.sent("GET", path).count == 1)

        hub.complete(firstGet.id, error: APIError(status: 500, message: "internal"))
        let trailingReady = await pumpUntil { hub.sent("GET", path).count == 2 }
        #expect(trailingReady)
        let trailing = try #require(hub.pendingRequest(method: "GET", path: path))
        hub.complete(trailing.id, json: #"{"records":[{"id":"note-1","type":"outcome","text":"Recovered"}]}"#)
        await first.value

        #expect(hub.sent("GET", path).count == 2)
        #expect(model.phase == .ready)
        #expect(model.entries.map(\.id) == ["note-1"])
        #expect(model.refreshError == nil)
    }

    @Test func cancellingInFlightReadDropsTrailingAndAllowsOneNewRead() async throws {
        let hub = ManualHub()
        let model = KBProjectMemoryModel()
        let path = "/api/v1/kb/projects/project-alpha/memory"
        await model.updateVisibility(mounted: true, tabActive: true, sceneActive: true)

        let first = Task { await model.activate(projectID: "project-alpha", api: hub.client) }
        let firstReady = await hub.waitForPending(atLeast: 1)
        #expect(firstReady)
        await model.requestRefresh(projectID: "project-alpha", api: hub.client)
        #expect(hub.sent("GET", path).count == 1)

        first.cancel()
        await first.value
        let cleared = await pumpUntil { hub.pendingRequests(method: "GET", path: path).isEmpty }
        #expect(cleared)
        #expect(hub.sent("GET", path).count == 1)
        #expect(model.loadError == nil)
        #expect(model.phase == .loading)

        let second = Task { await model.requestRefresh(projectID: "project-alpha", api: hub.client) }
        let secondReady = await hub.waitForPending(atLeast: 1)
        #expect(secondReady)
        #expect(hub.sent("GET", path).count == 2)
        let secondGet = try #require(hub.pendingRequest(method: "GET", path: path))
        hub.complete(secondGet.id, json: #"{"records":[{"id":"note-1","type":"outcome","text":"After cancel"}]}"#)
        await second.value
        #expect(hub.sent("GET", path).count == 2)
        #expect(model.phase == .ready)
        #expect(model.entries.map(\.id) == ["note-1"])
    }

    @Test func readerStaysOpenWhileRetireIsBusy() async throws {
        let hub = ManualHub()
        let model = KBProjectMemoryModel()
        let path = "/api/v1/kb/projects/project-alpha/memory"
        let deletePath = "\(path)/note-1"

        let initial = Task { await model.load(projectID: "project-alpha", api: hub.client) }
        let firstReady = await hub.waitForPending(atLeast: 1)
        #expect(firstReady)
        let firstGet = try #require(hub.pendingRequest(method: "GET", path: path))
        hub.complete(firstGet.id, json: #"{"records":[{"id":"note-1","type":"outcome","text":"First"}]}"#)
        await initial.value

        model.expand(model.entries[0])
        model.confirm(model.entries[0])
        model.reason = "old"
        let retire = Task { await model.confirm() }
        let deleteReady = await pumpUntil { hub.pendingRequest(method: "DELETE", path: deletePath) != nil }
        #expect(deleteReady)
        let delete = try #require(hub.pendingRequest(method: "DELETE", path: deletePath))
        #expect(model.retireBusy)
        model.close()
        #expect(model.selected?.id == "note-1")

        hub.complete(delete.id, json: #"{"status":"created","records":[]}"#)
        await retire.value
        #expect(model.selected == nil)
        #expect(model.retireBusy == false)
    }

    // MARK: - Project lessons: same visibility refresh and single-flight

    private var lessonsPath: String { "/api/v1/kb/projects/\(projectID)/lessons" }

    private func lessonsJSON(_ ids: [String]) -> String {
        let lessons = ids.map { id in
            #"{"id":"\#(id)","kind":"improvement","text":"Lesson \#(id)","seen":1,"stale":false,"edited":false}"#
        }
        return #"{"enabled":true,"lessons":[\#(lessons.joined(separator: ","))]}"#
    }

    @Test func projectLessonsRefreshOnHiddenReturnPullAndForeground() async throws {
        let hub = FakeHub()
        var reads = 0
        hub.on("GET", lessonsPath) { _ in
            reads += 1
            return Data(self.lessonsJSON(reads == 1 ? ["lesson-1"] : ["lesson-1", "lesson-2"]).utf8)
        }
        let model = KBProjectLessonsModel()
        await model.updateVisibility(mounted: true, tabActive: true, sceneActive: true)
        await model.activate(projectID: projectID, api: hub.client)
        #expect(model.list?.lessons.map(\.id) == ["lesson-1"])
        #expect(hub.sent("GET", lessonsPath).count == 1)

        // Pull refresh while visible reads the remote change.
        await model.requestRefresh(projectID: projectID, api: hub.client)
        #expect(hub.sent("GET", lessonsPath).count == 2)
        #expect(model.list?.lessons.map(\.id) == ["lesson-1", "lesson-2"])

        // Hidden Hello records; coming back catches up once.
        await model.updateVisibility(mounted: false)
        await model.requestRefresh(projectID: projectID, api: hub.client)
        await model.requestRefresh(projectID: projectID, api: hub.client)
        #expect(hub.sent("GET", lessonsPath).count == 2)
        await model.updateVisibility(mounted: true)
        #expect(hub.sent("GET", lessonsPath).count == 3)
        #expect(model.list?.lessons.map(\.id) == ["lesson-1", "lesson-2"])

        // Foreground after background refreshes once.
        await model.updateVisibility(sceneActive: false)
        await model.updateVisibility(sceneActive: true)
        #expect(hub.sent("GET", lessonsPath).count == 4)
        #expect(model.list?.lessons.map(\.id) == ["lesson-1", "lesson-2"])
    }

    @Test func projectLessonsCoalesceToOneInFlightAndOneTrailing() async throws {
        let hub = ManualHub()
        let model = KBProjectLessonsModel()
        let path = "/api/v1/kb/projects/project-alpha/lessons"
        await model.updateVisibility(mounted: true, tabActive: true, sceneActive: true)

        let initial = Task { await model.activate(projectID: "project-alpha", api: hub.client) }
        let initialReady = await hub.waitForPending(atLeast: 1)
        #expect(initialReady)
        let initialGet = try #require(hub.pendingRequest(method: "GET", path: path))
        hub.complete(initialGet.id, json: lessonsJSON(["lesson-1"]))
        await initial.value
        #expect(model.list?.lessons.map(\.id) == ["lesson-1"])

        let first = Task { await model.requestRefresh(projectID: "project-alpha", api: hub.client) }
        let firstReady = await hub.waitForPending(atLeast: 1)
        #expect(firstReady)
        #expect(hub.sent("GET", path).count == 2)
        let inFlight = try #require(hub.pendingRequest(method: "GET", path: path))
        await model.requestRefresh(projectID: "project-alpha", api: hub.client)
        await model.requestRefresh(projectID: "project-alpha", api: hub.client)
        #expect(hub.sent("GET", path).count == 2)

        hub.complete(inFlight.id, json: lessonsJSON(["lesson-1"]))
        let trailingReady = await pumpUntil { hub.sent("GET", path).count == 3 }
        #expect(trailingReady)
        let trailing = try #require(hub.pendingRequest(method: "GET", path: path))
        hub.complete(trailing.id, json: lessonsJSON(["lesson-1", "lesson-2"]))
        await first.value
        #expect(hub.sent("GET", path).count == 3)
        #expect(model.list?.lessons.map(\.id) == ["lesson-1", "lesson-2"])
    }

    @Test func projectLessonsKeepLastListOnFailureAndHideOnOldHub() async throws {
        let hub = FakeHub()
        var reads = 0
        hub.on("GET", lessonsPath) { _ in
            reads += 1
            if reads == 1 { return Data(self.lessonsJSON(["lesson-1"]).utf8) }
            throw APIError(status: 500, message: "internal")
        }
        let model = KBProjectLessonsModel()
        await model.updateVisibility(mounted: true, tabActive: true, sceneActive: true)
        await model.load(projectID: projectID, api: hub.client)
        #expect(model.list?.lessons.map(\.id) == ["lesson-1"])
        await model.requestRefresh(projectID: projectID, api: hub.client)
        #expect(hub.sent("GET", lessonsPath).count == 2)
        #expect(model.list?.lessons.map(\.id) == ["lesson-1"])

        let oldHub = FakeHub()
        oldHub.on("GET", lessonsPath) { _ in throw APIError(status: 404, message: "not found") }
        let oldModel = KBProjectLessonsModel()
        await oldModel.load(projectID: projectID, api: oldHub.client)
        #expect(oldModel.list == nil)
    }

    @Test func knowledgeDetailWiresLessonsAndMemoryToSharedVisibilityRefresh() throws {
        let source = try sourceFile("KnowledgeView.swift")
        #expect(source.contains("KBProjectLessonsSection("))
        #expect(source.contains("KBProjectMemorySection("))
        #expect(source.contains("refreshToken: projectMemoryRefreshToken"))
        #expect(source.contains("pageMounted: projectPageMounted"))
        #expect(source.contains("tabActive: tabIsActive"))
        #expect(source.contains("sceneActive: VisibleScenePolicy.permits(scenePhase)"))
        #expect(!source.contains("KBProjectLessonsSection(projectID: d.id).id("))
        #expect(source.contains("KBProjectSectionMount.shows(kind: d.kind, horizontalSizeClass: horizontalSizeClass)"))
        #expect(source.contains(".onAppear { projectPageMounted = true }"))
        #expect(source.contains("projectPageMounted = false"))
    }

    // MARK: - Hit targets and reader rules

    @Test func projectMemoryButtonsGuarantee44ptHitTargets() throws {
        #expect(Theme.Size.tapTarget == 44)
        let section = try sourceFile("KBProjectMemorySection.swift")
        let reader = try sourceFile("KBProjectMemoryReader.swift")
        let search = #"Image\(systemName: Theme\.Icon\.clear\)[\s\S]{0,180}\.tapTargetOutset\(\.all\)"#
        #expect(section.range(of: search, options: .regularExpression) != nil)
        let filters = #"Text\("Clear Filters"\)[\s\S]{0,120}\.tapTargetOutset\(\)"#
        #expect(section.range(of: filters, options: .regularExpression) != nil)
        let inlineRetire = #"Label\("Retire", systemImage: Theme\.Icon\.delete\)[\s\S]{0,160}\.tapTargetOutset\(\)"#
        #expect(section.range(of: inlineRetire, options: .regularExpression) != nil)
        let readerRetire = #"Label\("Retire", systemImage: Theme\.Icon\.delete\)[\s\S]{0,120}\.tapTargetOutset\(\)"#
        #expect(reader.range(of: readerRetire, options: .regularExpression) != nil)
    }

    @Test func projectMemoryReaderUsesSheetCloseAndLiftsOnlyItsBody() throws {
        let reader = try sourceFile("KBProjectMemoryReader.swift")
        #expect(reader.contains("SheetClose(disabled: model.retireBusy)"))
        #expect(reader.contains("model.close()"))
        #expect(!reader.contains("navigationBarBackButtonHidden"))
        #expect(!reader.contains("topBarLeading"))
        #expect(!reader.contains("Label(\"Back\""))
        let readingUses = reader.components(separatedBy: ".readingContent()").count - 1
        #expect(readingUses == 1)
        let body = #"Text\(entry\.text\)[\s\S]{0,400}\.readingContent\(\)"#
        #expect(reader.range(of: body, options: .regularExpression) != nil)
        #expect(reader.contains(".disabled(model.retireBusy)"))
    }

    private func sourceFile(_ name: String) throws -> String {
        let testsDir = URL(fileURLWithPath: #filePath).deletingLastPathComponent()
        let url = testsDir
            .appendingPathComponent("../Persona/Views/Knowledge/\(name)")
            .standardizedFileURL
        return try String(contentsOf: url, encoding: .utf8)
    }

    // MARK: - Reading desk: filters, search, reader

    private func sixNoteHub() -> FakeHub {
        let hub = FakeHub()
        hub.on("GET", listPath, json: #"{"records":[{"id":"note-1","type":"outcome","text":"Retry the FLOW after a timeout"},{"id":"note-2","type":"decision","text":"Keep the retry flow small"},{"id":"note-3","type":"pitfall","text":"Watch LOCKS during resume"},{"id":"note-4","type":"outcome","text":"Ship smaller batches"},{"id":"note-5","type":"decision","text":"Prefer clear names"},{"id":"note-6","type":"custom","text":"Legacy note about FLOW"}]}"#)
        return hub
    }

    @Test func filtersAndSearchFollowTheDeskRules() async throws {
        let hub = sixNoteHub()
        let model = KBProjectMemoryModel()
        await model.load(projectID: projectID, api: hub.client)
        #expect(model.shownEntries.count == 5)

        model.toggleExpanded()
        #expect(model.showAll)
        #expect(model.filterOptions.map(\.id) == ["all", "decision", "outcome", "pitfall"])
        #expect(model.filterOptions.map(\.count) == [6, 2, 2, 1])

        model.setTypeFilter("pitfall")
        #expect(model.shownEntries.map(\.id) == ["note-3"])
        model.setTypeFilter("not-a-type")
        #expect(model.typeFilter == "all")

        model.setQuery("RETRY flow")
        #expect(model.shownEntries.map(\.id) == ["note-1", "note-2"])
        model.setQuery("flow")
        #expect(model.shownEntries.map(\.id) == ["note-1", "note-2", "note-6"])
        model.setTypeFilter("decision")
        model.setQuery("retry")
        #expect(model.shownEntries.map(\.id) == ["note-2"])
        model.setQuery("missing")
        #expect(model.shownEntries.isEmpty)
        #expect(model.hasNoResults)

        model.cancel(.filters)
        #expect(model.typeFilter == "all")
        #expect(model.query == "")
        #expect(model.shownEntries.count == 6)
        #expect(model.hasNoResults == false)

        model.setQuery("flow")
        model.cancel(.search)
        #expect(model.query == "")
        #expect(model.shownEntries.count == 6)

        model.setTypeFilter("outcome")
        model.setQuery("flow")
        model.toggleExpanded()
        #expect(model.showAll == false)
        #expect(model.typeFilter == "all")
        #expect(model.query == "")
        #expect(model.shownEntries.map(\.id) == ["note-1", "note-2", "note-3", "note-4", "note-5"])

        #expect(KBProjectMemoryModel.kindTint("mystery") == nil)
        #expect(KBProjectMemoryModel.kindTint("pitfall") != nil)
        #expect(KBProjectMemoryModel.kindTint("outcome") != nil)
        #expect(KBProjectMemoryModel.kindTint("decision") != nil)
        #expect(KBProjectMemoryModel.kindLabel("mystery") == KBProjectMemoryModel.kindLabel("unknown"))
        #expect(KBProjectMemoryModel.searchTokens("  FLOW   Retry ") == ["flow", "retry"])
        #expect(KBProjectMemoryModel.matches(model.entries[0], typeFilter: "all", tokens: ["flow", "retry"]))
    }

    @Test func readerOpensTracksFreshTextAndClosesWhenRecordLeaves() async throws {
        let hub = FakeHub()
        var reads = 0
        hub.on("GET", listPath) { _ in
            reads += 1
            switch reads {
            case 1:
                return Data(#"{"records":[{"id":"note-1","type":"outcome","text":"Old text"},{"id":"note-2","type":"decision","text":"Second"}]}"#.utf8)
            case 2:
                return Data(#"{"records":[{"id":"note-1","type":"outcome","text":"New text"},{"id":"note-2","type":"decision","text":"Second"}]}"#.utf8)
            default:
                return Data(#"{"records":[{"id":"note-2","type":"decision","text":"Second"}]}"#.utf8)
            }
        }
        let model = KBProjectMemoryModel()
        await model.load(projectID: projectID, api: hub.client)

        model.expand(model.entries[0])
        #expect(model.selected?.id == "note-1")
        #expect(model.selected?.text == "Old text")
        #expect(model.lastReadID == "note-1")

        await model.load(projectID: projectID, api: hub.client)
        #expect(model.selected?.text == "New text")
        #expect(model.lastReadID == "note-1")

        await model.load(projectID: projectID, api: hub.client)
        #expect(model.selected == nil)
        #expect(model.lastReadID == nil)

        model.expand(model.entries[0])
        #expect(model.lastReadID == "note-2")
        model.close()
        #expect(model.selected == nil)
        #expect(model.lastReadID == "note-2")
    }

    @Test func readerRetireFailureKeepsReaderAndSuccessClosesIt() async throws {
        let hub = FakeHub()
        hub.on("GET", listPath, json: #"{"records":[{"id":"note-1","type":"outcome","text":"First"}]}"#)
        var deletes = 0
        hub.on("DELETE", "/api/v1/kb/projects/\(projectID)/memory/note-1") { _ in
            deletes += 1
            if deletes == 1 {
                throw APIError(status: 500, message: "internal")
            }
            return Data(#"{"status":"created","records":[]}"#.utf8)
        }
        let model = KBProjectMemoryModel()
        await model.load(projectID: projectID, api: hub.client)
        model.expand(model.entries[0])
        model.confirm(model.entries[0])
        model.reason = "old"

        await model.confirm()
        #expect(model.selected?.id == "note-1")
        #expect(model.retiring?.id == "note-1")
        #expect(model.retireError != nil)
        #expect(model.entries.map(\.id) == ["note-1"])

        await model.confirm()
        #expect(model.selected == nil)
        #expect(model.retiring == nil)
        #expect(model.entries.isEmpty)
        #expect(model.retireError == nil)
    }

    @Test func readerRetireNotFoundClosesReaderAndReadsFreshList() async throws {
        let hub = FakeHub()
        var reads = 0
        hub.on("GET", listPath) { _ in
            reads += 1
            if reads == 1 {
                return Data(#"{"records":[{"id":"note-1","type":"outcome","text":"First"},{"id":"note-2","type":"decision","text":"Second"}]}"#.utf8)
            }
            return Data(#"{"records":[{"id":"note-2","type":"decision","text":"Second"}]}"#.utf8)
        }
        hub.on("DELETE", "/api/v1/kb/projects/\(projectID)/memory/note-1") { _ in
            throw APIError(status: 404, message: "gone")
        }
        let model = KBProjectMemoryModel()
        await model.load(projectID: projectID, api: hub.client)
        model.expand(model.entries[0])
        model.confirm(model.entries[0])
        model.reason = "old"

        await model.confirm()

        #expect(model.selected == nil)
        #expect(model.lastReadID == nil)
        #expect(model.retiring == nil)
        #expect(model.entries.map(\.id) == ["note-2"])
        #expect(model.refreshError == nil)
        #expect(hub.sent("GET", listPath).count == 2)
    }

    // MARK: - Seeded bounded state machine against an independent oracle

    @Test func seededRandomDeskMatchesIndependentOracle() async throws {
        let violations = await runSeededDesk(policy: KBProjectMemoryPolicy())
        #expect(violations.isEmpty, "\(violations.joined(separator: "\n"))")
    }

    @Test func productionPolicyMutantsAreCaught() async throws {
        let baseline = await runSeededDesk(policy: KBProjectMemoryPolicy())
        #expect(baseline.isEmpty, "\(baseline.joined(separator: "\n"))")

        var mutants: [(String, KBProjectMemoryPolicy)] = []
        var policy = KBProjectMemoryPolicy(); policy.treatsNotFoundAsRetired = false
        mutants.append(("treatsNotFoundAsRetired", policy))
        policy = KBProjectMemoryPolicy(); policy.removesRowOnNotFound = false
        mutants.append(("removesRowOnNotFound", policy))
        policy = KBProjectMemoryPolicy(); policy.readsFreshAfterNotFound = false
        mutants.append(("readsFreshAfterNotFound", policy))
        policy = KBProjectMemoryPolicy(); policy.queuesRefreshDuringRetire = false
        mutants.append(("queuesRefreshDuringRetire", policy))
        policy = KBProjectMemoryPolicy(); policy.retainsSnapshotOnRefreshFailure = false
        mutants.append(("retainsSnapshotOnRefreshFailure", policy))
        policy = KBProjectMemoryPolicy(); policy.separatesRetireFromLoadGeneration = false
        mutants.append(("separatesRetireFromLoadGeneration", policy))
        policy = KBProjectMemoryPolicy(); policy.resetsRetireOnScopeChange = false
        mutants.append(("resetsRetireOnScopeChange", policy))
        policy = KBProjectMemoryPolicy(); policy.respectsLoadGeneration = false
        mutants.append(("respectsLoadGeneration", policy))
        policy = KBProjectMemoryPolicy(); policy.searchMatchesCaseInsensitively = false
        mutants.append(("searchMatchesCaseInsensitively", policy))
        policy = KBProjectMemoryPolicy(); policy.gatesRefreshByVisibility = false
        mutants.append(("gatesRefreshByVisibility", policy))
        policy = KBProjectMemoryPolicy(); policy.appliesPendingRefreshWhenVisible = false
        mutants.append(("appliesPendingRefreshWhenVisible", policy))
        policy = KBProjectMemoryPolicy(); policy.coalescesLoads = false
        mutants.append(("coalescesLoads", policy))
        policy = KBProjectMemoryPolicy(); policy.queuesTrailingLoad = false
        mutants.append(("queuesTrailingLoad", policy))

        for (name, mutant) in mutants {
            let violations = await runSeededDesk(policy: mutant)
            #expect(!violations.isEmpty, "mutant \(name) survived the seeded model test")
        }
    }
}

// MARK: - Test doubles and the reference oracle

@MainActor
private final class CompletionFlag {
    var isDone = false
}

@MainActor
private final class ManualHub {
    struct Pending {
        let id: Int
        let method: String
        let path: String
        let continuation: CheckedContinuation<Data, Error>
    }

    let url: URL
    private(set) var requests: [(id: Int, method: String, path: String)] = []
    private(set) var pending: [Pending] = []
    private var nextID: Int

    init(url: String = "https://fake-alpha.invalid", firstID: Int = 0) {
        self.url = URL(string: url)!
        self.nextID = firstID
    }

    var client: APIClient {
        var c = APIClient(config: ServerConfig(url: url, token: "t"))
        c.transport = { [self] req in try await self.handle(req) }
        return c
    }

    @MainActor private func handle(_ req: LocalRequest) async throws -> Data {
        let id = nextID
        nextID += 1
        requests.append((id: id, method: req.method, path: req.path))
        return try await withTaskCancellationHandler {
            try await withCheckedThrowingContinuation { (continuation: CheckedContinuation<Data, Error>) in
                pending.append(Pending(id: id, method: req.method, path: req.path, continuation: continuation))
            }
        } onCancel: {
            Task { @MainActor in self.cancel(id) }
        }
    }

    @MainActor private func cancel(_ id: Int) {
        guard let index = pending.firstIndex(where: { $0.id == id }) else { return }
        let request = pending.remove(at: index)
        request.continuation.resume(throwing: CancellationError())
    }

    func sent(_ method: String, _ path: String) -> [Int] {
        requests.filter { $0.method == method && $0.path == path }.map(\.id)
    }

    func pendingRequest(method: String, path: String) -> Pending? {
        pending.first { $0.method == method && $0.path == path }
    }

    func pendingRequests(method: String, path: String) -> [Pending] {
        pending.filter { $0.method == method && $0.path == path }
    }

    func complete(_ id: Int, json: String) {
        complete(id, result: .success(Data(json.utf8)))
    }

    func complete(_ id: Int, error: Error) {
        complete(id, result: .failure(error))
    }

    func complete(_ id: Int, result: Result<Data, Error>) {
        guard let index = pending.firstIndex(where: { $0.id == id }) else { return }
        let request = pending.remove(at: index)
        request.continuation.resume(with: result)
    }

    func waitForPending(atLeast count: Int) async -> Bool {
        await pumpUntil { self.pending.count >= count }
    }
}

@MainActor
private func pumpUntil(_ condition: @MainActor () -> Bool, limit: Int = 4000) async -> Bool {
    if condition() { return true }
    for _ in 0..<limit {
        await Task.yield()
        if condition() { return true }
    }
    return condition()
}

private struct SeededRNG: RandomNumberGenerator {
    var state: UInt64

    mutating func next() -> UInt64 {
        state &+= 0x9E37_79B9_7F4A_7C15
        var z = state
        z = (z ^ (z >> 30)) &* 0xBF58_476D_1CE4_E5B9
        z = (z ^ (z >> 27)) &* 0x94D0_49BB_1331_11EB
        return z ^ (z >> 31)
    }

    mutating func int(_ upper: Int) -> Int {
        precondition(upper > 0)
        return Int(next() % UInt64(upper))
    }
}

nonisolated struct OracleRecord: Equatable, Sendable {
    let id: String
    let type: String
    let text: String
}

nonisolated enum DeskFixtures {
    static let notes: [OracleRecord] = [
        OracleRecord(id: "note-1", type: "outcome", text: "Retry the FLOW after a timeout"),
        OracleRecord(id: "note-2", type: "decision", text: "Keep the retry flow small"),
        OracleRecord(id: "note-3", type: "pitfall", text: "Watch LOCKS during resume"),
        OracleRecord(id: "note-4", type: "outcome", text: "Ship smaller batches"),
        OracleRecord(id: "note-5", type: "decision", text: "Prefer clear names"),
        OracleRecord(id: "note-6", type: "custom", text: "Legacy note about FLOW"),
    ]
    static let changedNote1: [OracleRecord] = notes.map {
        $0.id == "note-1" ? OracleRecord(id: $0.id, type: $0.type, text: "Retry the FLOW after a timeout v2") : $0
    }
    static let withoutNote2 = notes.filter { $0.id != "note-2" }
    static let withoutNote2And3 = notes.filter { $0.id != "note-2" && $0.id != "note-3" }
    static let withoutNote2And3And4 = notes.filter { $0.id != "note-2" && $0.id != "note-3" && $0.id != "note-4" }
    static let beta: [OracleRecord] = [
        OracleRecord(id: "beta-1", type: "decision", text: "Keep beta notes fresh"),
        OracleRecord(id: "beta-2", type: "outcome", text: "Retry beta FLOW"),
    ]
    static let betaChanged: [OracleRecord] = [
        OracleRecord(id: "beta-1", type: "decision", text: "Keep beta notes fresh v2"),
        OracleRecord(id: "beta-2", type: "outcome", text: "Retry beta FLOW"),
    ]
    static let allPools: [[OracleRecord]] = [notes, changedNote1, withoutNote2, beta, betaChanged, []]
}

private enum LoadOutcome {
    case success([OracleRecord])
    case failure(Int?)
}

private enum RetireOutcome {
    case success([OracleRecord])
    case failure(Int?)
}

@MainActor
private final class ReferenceDesk {
    enum LoadStart: Equatable {
        case queued
        case coalesced
        case hidden
        case noop
        case request(generation: Int)
    }

    struct RetireInfo {
        let token: Int
        let targetID: String
        let snapshot: [OracleRecord]
    }

    enum RetireResult {
        case ignored
        case settled(expectsCatchup: Bool)
    }

    var phase: KBProjectMemoryModel.Phase = .loading
    var records: [OracleRecord] = []
    var showAll = false
    var typeFilter = "all"
    var query = ""
    var retiringID: String?
    var reason = ""
    var retireBusy = false
    var retireError = false
    var refreshError = false
    var loadError = false
    var selected: OracleRecord?
    var lastReadID: String?
    var projectID = ""
    var hubURL = ""
    var loadGeneration = 0
    var retireToken = 0
    var trailingLoad = false
    var activeGeneration: Int?
    var hasLoadedScope = false
    var mounted = false
    var tabActive = true
    var sceneActive = true
    var pendingRefresh = false
    var everVisible = false
    var pendingLoads: [Int: Int] = [:]
    var retireInfo: [Int: RetireInfo] = [:]

    var visible: Bool { mounted && tabActive && sceneActive }

    func beginLoad(projectID: String, hubURL: String) -> LoadStart {
        let scopeChanged = projectID != self.projectID || hubURL != self.hubURL
        if scopeChanged { resetScope(projectID: projectID, hubURL: hubURL) }
        pendingRefresh = false
        return beginReadTail(scopeChanged: scopeChanged)
    }

    func beginActivate(projectID: String, hubURL: String) -> LoadStart {
        let scopeChanged = projectID != self.projectID || hubURL != self.hubURL
        if scopeChanged {
            resetScope(projectID: projectID, hubURL: hubURL)
        } else if hasLoadedScope || activeGeneration != nil {
            return .noop
        }
        pendingRefresh = false
        return beginReadTail(scopeChanged: scopeChanged)
    }

    func beginRefresh(projectID: String, hubURL: String) -> LoadStart {
        let scopeChanged = projectID != self.projectID || hubURL != self.hubURL
        if scopeChanged { resetScope(projectID: projectID, hubURL: hubURL) }
        guard visible else {
            pendingRefresh = true
            return .hidden
        }
        pendingRefresh = false
        return beginReadTail(scopeChanged: scopeChanged)
    }

    func updateVisibility(mounted: Bool? = nil, tabActive: Bool? = nil, sceneActive: Bool? = nil) -> LoadStart? {
        let wasVisible = visible
        let wasEverVisible = everVisible
        if let mounted { self.mounted = mounted }
        if let tabActive { self.tabActive = tabActive }
        if let sceneActive { self.sceneActive = sceneActive }
        if visible { everVisible = true }
        let becameVisible = visible && !wasVisible
        let catchUp = becameVisible && pendingRefresh
        if catchUp { pendingRefresh = false }
        guard becameVisible, catchUp || wasEverVisible, !projectID.isEmpty else { return nil }
        return beginReadTail(scopeChanged: false)
    }

    private func beginReadTail(scopeChanged: Bool) -> LoadStart {
        if retireBusy && !scopeChanged {
            loadGeneration += 1
            trailingLoad = true
            return .queued
        }
        if activeGeneration != nil && !scopeChanged {
            trailingLoad = true
            return .coalesced
        }
        loadGeneration += 1
        if phase != .ready { phase = .loading }
        activeGeneration = loadGeneration
        trailingLoad = false
        return .request(generation: loadGeneration)
    }

    private func resetScope(projectID: String, hubURL: String) {
        self.projectID = projectID
        self.hubURL = hubURL
        loadGeneration += 1
        retireToken += 1
        retireBusy = false
        retiringID = nil
        reason = ""
        retireError = false
        refreshError = false
        loadError = false
        trailingLoad = false
        activeGeneration = nil
        hasLoadedScope = false
        pendingRefresh = false
        records = []
        phase = .loading
        showAll = false
        typeFilter = "all"
        query = ""
        selected = nil
        lastReadID = nil
    }

    func completeLoad(requestID: Int, outcome: LoadOutcome) -> Bool {
        guard let generation = pendingLoads.removeValue(forKey: requestID) else { return false }
        let ownedActive = activeGeneration == generation
        if ownedActive { activeGeneration = nil }
        guard generation == loadGeneration else {
            if ownedActive && !retireBusy && trailingLoad {
                trailingLoad = false
                loadGeneration += 1
                if phase != .ready { phase = .loading }
                activeGeneration = loadGeneration
                return true
            }
            return false
        }
        hasLoadedScope = true
        switch outcome {
        case .success(let newRecords):
            records = newRecords
            phase = .ready
            loadError = false
            refreshError = false
            if records.isEmpty {
                showAll = false
                typeFilter = "all"
                query = ""
            }
            reconcileAfterLoad()
        case .failure(let status):
            if let status, [404, 405, 501].contains(status), phase != .ready {
                phase = .unavailable
                records = []
                loadError = false
                refreshError = false
                selected = nil
                lastReadID = nil
            } else if phase == .ready {
                refreshError = true
            } else {
                phase = .error
                loadError = true
                refreshError = false
            }
        }
        if trailingLoad && !retireBusy {
            trailingLoad = false
            loadGeneration += 1
            if phase != .ready { phase = .loading }
            activeGeneration = loadGeneration
            return true
        }
        return false
    }

    func openRetire(targetID: String, reason: String) {
        retiringID = targetID
        self.reason = reason
        retireError = false
    }

    func beginRetire() -> (token: Int, snapshot: [OracleRecord]) {
        guard let targetID = retiringID, !retireBusy else {
            return (retireToken, records)
        }
        let snapshot = records
        retireBusy = true
        retireError = false
        refreshError = false
        retireToken += 1
        loadGeneration += 1
        records.removeAll { $0.id == targetID }
        return (retireToken, snapshot)
    }

    func completeRetire(requestID: Int, outcome: RetireOutcome) -> RetireResult {
        guard let info = retireInfo[requestID] else { return .ignored }
        retireInfo.removeValue(forKey: requestID)
        guard info.token == retireToken else { return .ignored }
        switch outcome {
        case .success(let newRecords):
            records = newRecords
            phase = .ready
            loadError = false
            refreshError = false
            retiringID = nil
            reason = ""
            retireError = false
            if records.isEmpty {
                showAll = false
                typeFilter = "all"
                query = ""
            }
            reconcileAfterRetire(targetID: info.targetID)
        case .failure(let status):
            if status == 404 {
                phase = .ready
                loadError = false
                refreshError = false
                retiringID = nil
                reason = ""
                retireError = false
                if records.isEmpty {
                    showAll = false
                    typeFilter = "all"
                    query = ""
                }
                reconcileAfterRetire(targetID: info.targetID)
                trailingLoad = true
            } else {
                records = info.snapshot
                retireError = true
                reconcileAfterLoad()
            }
        }
        retireBusy = false
        let queued = trailingLoad
        trailingLoad = false
        if queued {
            loadGeneration += 1
            if phase != .ready { phase = .loading }
            activeGeneration = loadGeneration
            return .settled(expectsCatchup: true)
        }
        return .settled(expectsCatchup: false)
    }

    private func reconcileAfterLoad() {
        if let current = selected {
            if let fresh = records.first(where: { $0.id == current.id }) {
                selected = fresh
            } else {
                selected = nil
            }
        }
        if let lastReadID, !records.contains(where: { $0.id == lastReadID }) {
            self.lastReadID = nil
        }
    }

    private func reconcileAfterRetire(targetID: String) {
        if let current = selected {
            if current.id == targetID {
                selected = nil
            } else if let fresh = records.first(where: { $0.id == current.id }) {
                selected = fresh
            } else {
                selected = nil
            }
        }
        if let lastReadID {
            if lastReadID == targetID || !records.contains(where: { $0.id == lastReadID }) {
                self.lastReadID = nil
            }
        }
    }

    func toggleExpanded() {
        showAll.toggle()
        typeFilter = "all"
        query = ""
    }

    func setFilter(_ value: String) {
        typeFilter = ["all", "decision", "outcome", "pitfall"].contains(value) ? value : "all"
    }

    func setQuery(_ value: String) {
        query = value
    }

    func clearSearch() {
        query = ""
    }

    func clearFilters() {
        typeFilter = "all"
        query = ""
    }

    func openReader(_ id: String) {
        guard !retireBusy, let record = records.first(where: { $0.id == id }) else { return }
        selected = record
        lastReadID = id
    }

    func closeReader() {
        guard !retireBusy else { return }
        selected = nil
    }

    func cancelRetire() {
        guard !retireBusy else { return }
        retiringID = nil
        reason = ""
        retireError = false
    }

    var visibleRecords: [OracleRecord] {
        guard showAll else { return Array(records.prefix(KBProjectMemoryModel.shownLimit)) }
        let words = query.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
            .split(whereSeparator: { $0.isWhitespace })
            .map(String.init)
        return records.filter { record in
            (typeFilter == "all" || record.type == typeFilter)
                && words.allSatisfy { record.text.lowercased().contains($0) }
        }
    }

    var hasNoResults: Bool {
        showAll && !records.isEmpty && visibleRecords.isEmpty
    }

    var filterCounts: [(id: String, count: Int)] {
        var decision = 0
        var outcome = 0
        var pitfall = 0
        for record in records {
            switch record.type {
            case "decision": decision += 1
            case "outcome": outcome += 1
            case "pitfall": pitfall += 1
            default: break
            }
        }
        return [("all", records.count), ("decision", decision), ("outcome", outcome), ("pitfall", pitfall)]
    }
}

@MainActor
private final class DeskDriver {
    let model: KBProjectMemoryModel
    let oracle = ReferenceDesk()
    let hubA: ManualHub
    let hubB: ManualHub
    private(set) var violations: [String] = []
    private var pendingLoads: [(hub: ManualHub, requestID: Int, task: Task<Void, Never>, flag: CompletionFlag)] = []
    private var pendingRetires: [(hub: ManualHub, requestID: Int, task: Task<Void, Never>, flag: CompletionFlag)] = []
    private var step = 0

    init(policy: KBProjectMemoryPolicy = KBProjectMemoryPolicy()) {
        self.model = KBProjectMemoryModel(policy: policy)
        self.hubA = ManualHub(url: "https://fake-alpha.invalid", firstID: 1000)
        self.hubB = ManualHub(url: "https://fake-beta.invalid", firstID: 5000)
    }

    var pendingLoadRequestIDs: [Int] { pendingLoads.map(\.requestID) }
    var pendingRetireRequestIDs: [Int] { pendingRetires.map(\.requestID) }
    var currentProjectID: String { oracle.projectID }
    var currentHub: ManualHub { oracle.hubURL == hubB.url.absoluteString ? hubB : hubA }

    func fail(_ message: String) {
        if violations.isEmpty { violations.append("step \(step): \(message)") }
    }

    @discardableResult
    func compare(_ label: String) -> Bool {
        guard violations.isEmpty else { return false }
        var diffs: [String] = []
        if model.phase != oracle.phase {
            diffs.append("phase \(model.phase) != \(oracle.phase)")
        }
        let modelRecords = model.entries.map { OracleRecord(id: $0.id, type: $0.type, text: $0.text) }
        if modelRecords != oracle.records {
            diffs.append("records \(modelRecords.map(\.id)) != \(oracle.records.map(\.id))")
        }
        if model.showAll != oracle.showAll {
            diffs.append("showAll \(model.showAll) != \(oracle.showAll)")
        }
        if model.typeFilter != oracle.typeFilter {
            diffs.append("typeFilter \(model.typeFilter) != \(oracle.typeFilter)")
        }
        if model.query != oracle.query {
            diffs.append("query \(model.query) != \(oracle.query)")
        }
        let shown = model.shownEntries.map(\.id)
        let expectedShown = oracle.visibleRecords.map(\.id)
        if shown != expectedShown {
            diffs.append("shown \(shown) != \(expectedShown)")
        }
        if model.hasNoResults != oracle.hasNoResults {
            diffs.append("hasNoResults \(model.hasNoResults) != \(oracle.hasNoResults)")
        }
        if model.retiring?.id != oracle.retiringID {
            diffs.append("retiring \(String(describing: model.retiring?.id)) != \(String(describing: oracle.retiringID))")
        }
        if model.retireBusy != oracle.retireBusy {
            diffs.append("retireBusy \(model.retireBusy) != \(oracle.retireBusy)")
        }
        if (model.retireError != nil) != oracle.retireError {
            diffs.append("retireError presence mismatch")
        }
        if (model.refreshError != nil) != oracle.refreshError {
            diffs.append("refreshError presence mismatch")
        }
        if (model.loadError != nil) != oracle.loadError {
            diffs.append("loadError presence mismatch")
        }
        let selectedRecord = model.selected.map { OracleRecord(id: $0.id, type: $0.type, text: $0.text) }
        if selectedRecord != oracle.selected {
            diffs.append("selected \(String(describing: selectedRecord)) != \(String(describing: oracle.selected))")
        }
        if model.lastReadID != oracle.lastReadID {
            diffs.append("lastReadID \(String(describing: model.lastReadID)) != \(String(describing: oracle.lastReadID))")
        }
        let modelCounts = model.filterOptions.map { "\($0.id):\($0.count)" }
        let oracleCounts = oracle.filterCounts.map { "\($0.id):\($0.count)" }
        if modelCounts != oracleCounts {
            diffs.append("filterOptions \(modelCounts) != \(oracleCounts)")
        }
        if !diffs.isEmpty {
            fail("\(label): \(diffs.joined(separator: "; "))")
            return false
        }
        return true
    }

    func check(_ label: String, _ body: () -> Void) {
        guard violations.isEmpty else { return }
        step += 1
        body()
        _ = compare(label)
    }

    func startLoad(projectID: String, hub: ManualHub) async {
        await runRead(
            label: "load",
            hub: hub,
            outcome: oracle.beginLoad(projectID: projectID, hubURL: hub.url.absoluteString)
        ) {
            await self.model.load(projectID: projectID, api: hub.client)
        }
    }

    func startActivate(projectID: String, hub: ManualHub) async {
        await runRead(
            label: "activate",
            hub: hub,
            outcome: oracle.beginActivate(projectID: projectID, hubURL: hub.url.absoluteString)
        ) {
            await self.model.activate(projectID: projectID, api: hub.client)
        }
    }

    func requestRefresh(projectID: String, hub: ManualHub) async {
        await runRead(
            label: "refresh",
            hub: hub,
            outcome: oracle.beginRefresh(projectID: projectID, hubURL: hub.url.absoluteString)
        ) {
            await self.model.requestRefresh(projectID: projectID, api: hub.client)
        }
    }

    func updateVisibility(mounted: Bool? = nil, tabActive: Bool? = nil, sceneActive: Bool? = nil) async {
        guard violations.isEmpty else { return }
        let hub = currentHub
        let outcome = oracle.updateVisibility(mounted: mounted, tabActive: tabActive, sceneActive: sceneActive)
        await runRead(label: "visibility", hub: hub, outcome: outcome ?? .noop) {
            await self.model.updateVisibility(mounted: mounted, tabActive: tabActive, sceneActive: sceneActive)
        }
    }

    private func runRead(
        label: String,
        hub: ManualHub,
        outcome: ReferenceDesk.LoadStart,
        operation: @escaping @MainActor () async -> Void
    ) async {
        guard violations.isEmpty else { return }
        step += 1
        let before = hub.pending.count
        let flag = CompletionFlag()
        let task = Task {
            await operation()
            flag.isDone = true
        }
        switch outcome {
        case .hidden, .noop:
            let settled = await pumpUntil { flag.isDone || hub.pending.count > before }
            if hub.pending.count > before {
                fail("\(label) sent a request when hidden or unchanged")
                return
            }
            if !settled || !flag.isDone { fail("\(label) did not finish") }
            _ = compare("\(label) skipped")
        case .queued, .coalesced:
            let appeared = await pumpUntil { hub.pending.count > before || flag.isDone }
            guard appeared else {
                fail("\(label) did not settle")
                return
            }
            if hub.pending.count > before {
                fail("\(label) sent a request during coalescing or retirement")
                return
            }
            let finished = await pumpUntil({ flag.isDone }, limit: 800)
            if !finished { fail("\(label) queued did not finish") }
            _ = compare("\(label) coalesced")
        case .request(let generation):
            let appeared = await pumpUntil { hub.pending.count > before || flag.isDone }
            guard appeared else {
                fail("\(label) did not settle")
                return
            }
            guard hub.pending.count > before, let request = hub.pending.last else {
                fail("\(label) did not send a request")
                return
            }
            oracle.pendingLoads[request.id] = generation
            pendingLoads.append((hub, request.id, task, flag))
            _ = compare("\(label) start")
        }
    }

    func completeLoad(requestID: Int, outcome: LoadOutcome) async {
        guard violations.isEmpty else { return }
        step += 1
        guard let index = pendingLoads.firstIndex(where: { $0.requestID == requestID }) else {
            fail("unknown load request \(requestID)")
            return
        }
        let entry = pendingLoads.remove(at: index)
        let expectsTrailing = oracle.completeLoad(requestID: requestID, outcome: outcome)
        switch outcome {
        case .success(let records):
            entry.hub.complete(requestID, json: jsonFor(records))
        case .failure(let status):
            if let status {
                entry.hub.complete(requestID, error: APIError(status: status, message: "error"))
            } else {
                entry.hub.complete(requestID, error: URLError(.notConnectedToInternet))
            }
        }
        let before = entry.hub.pending.count
        if expectsTrailing {
            let appeared = await pumpUntil { entry.hub.pending.count > before }
            guard appeared, let request = entry.hub.pending.last, request.method == "GET" else {
                fail("expected trailing GET after load \(requestID)")
                return
            }
            oracle.pendingLoads[request.id] = oracle.loadGeneration
            pendingLoads.append((entry.hub, request.id, entry.task, entry.flag))
        } else {
            let settled = await pumpUntil { entry.flag.isDone || entry.hub.pending.count > before }
            if entry.hub.pending.count > before {
                fail("unexpected trailing GET after load \(requestID)")
                return
            }
            if !settled || !entry.flag.isDone {
                fail("load task did not finish after response")
            }
        }
        _ = compare("load complete \(requestID)")
    }

    func startRetire(entryID: String, reason: String, hub: ManualHub) async {
        guard violations.isEmpty else { return }
        step += 1
        guard let entry = model.entries.first(where: { $0.id == entryID }) else {
            fail("retire target \(entryID) is not on screen")
            return
        }
        guard model.retiring == nil, !model.retireBusy else {
            fail("retire started while another dialog or request is open")
            return
        }
        model.confirm(entry)
        model.reason = reason
        oracle.openRetire(targetID: entryID, reason: reason)
        let started = oracle.beginRetire()
        let before = hub.pending.count
        let flag = CompletionFlag()
        let task = Task {
            await model.confirm()
            flag.isDone = true
        }
        let appeared = await pumpUntil { hub.pending.count > before || flag.isDone }
        guard appeared else {
            fail("retire did not start")
            return
        }
        guard hub.pending.count > before, let request = hub.pending.last, request.method == "DELETE" else {
            fail("retire did not send DELETE")
            return
        }
        oracle.retireInfo[request.id] = ReferenceDesk.RetireInfo(
            token: started.token,
            targetID: entryID,
            snapshot: started.snapshot
        )
        pendingRetires.append((hub, request.id, task, flag))
        _ = compare("retire start \(entryID)")
    }

    func completeRetire(requestID: Int, outcome: RetireOutcome) async {
        guard violations.isEmpty else { return }
        step += 1
        guard let index = pendingRetires.firstIndex(where: { $0.requestID == requestID }) else {
            fail("unknown retire request \(requestID)")
            return
        }
        let entry = pendingRetires.remove(at: index)
        let result = oracle.completeRetire(requestID: requestID, outcome: outcome)
        switch outcome {
        case .success(let records):
            entry.hub.complete(requestID, json: jsonFor(records))
        case .failure(let status):
            if let status {
                entry.hub.complete(requestID, error: APIError(status: status, message: "error"))
            } else {
                entry.hub.complete(requestID, error: URLError(.notConnectedToInternet))
            }
        }
        let before = entry.hub.pending.count
        switch result {
        case .ignored:
            let settled = await pumpUntil { entry.flag.isDone || entry.hub.pending.count > before }
            if entry.hub.pending.count > before { fail("ignored retire started a request") }
            if !settled || !entry.flag.isDone { fail("ignored retire task did not finish") }
        case .settled(let expectsCatchup):
            if expectsCatchup {
                let appeared = await pumpUntil { entry.hub.pending.count > before }
                guard appeared,
                      let request = entry.hub.pending.last,
                      request.method == "GET" else {
                    fail("expected catch-up GET after retire")
                    return
                }
                oracle.pendingLoads[request.id] = oracle.loadGeneration
                pendingLoads.append((entry.hub, request.id, entry.task, entry.flag))
            } else {
                let settled = await pumpUntil { entry.flag.isDone || entry.hub.pending.count > before }
                if entry.hub.pending.count > before { fail("unexpected catch-up GET after retire") }
                if !settled || !entry.flag.isDone { fail("retire task did not settle") }
            }
        }
        _ = compare("retire complete \(requestID)")
    }

    private func jsonFor(_ records: [OracleRecord]) -> String {
        let payload: [[String: String]] = records.map {
            ["id": $0.id, "type": $0.type, "text": $0.text, "recorded_at": "2026-12-01T00:00:00Z"]
        }
        let data = try! JSONSerialization.data(withJSONObject: ["records": payload])
        return String(decoding: data, as: UTF8.self)
    }
}

@MainActor
private func runSeededDesk(policy: KBProjectMemoryPolicy) async -> [String] {
    let d = DeskDriver(policy: policy)

    await d.startLoad(projectID: "project-alpha", hub: d.hubA)
    guard let firstGet = d.pendingLoadRequestIDs.first else { return d.violations }
    await d.completeLoad(requestID: firstGet, outcome: .success(DeskFixtures.notes))

    d.check("toggleExpanded") { d.model.toggleExpanded(); d.oracle.toggleExpanded() }
    d.check("filterDecision") { d.model.setTypeFilter("decision"); d.oracle.setFilter("decision") }
    d.check("searchCaseInsensitive") { d.model.setQuery("RETRY flow"); d.oracle.setQuery("RETRY flow") }
    d.check("clearFilters") { d.model.cancel(.filters); d.oracle.clearFilters() }
    d.check("searchFlow") { d.model.setQuery("flow"); d.oracle.setQuery("flow") }
    d.check("clearSearch") { d.model.cancel(.search); d.oracle.clearSearch() }
    d.check("openReaderNote1") {
        if let entry = d.model.entries.first(where: { $0.id == "note-1" }) { d.model.expand(entry) }
        d.oracle.openReader("note-1")
    }
    d.check("closeReader") { d.model.close(); d.oracle.closeReader() }

    await d.startLoad(projectID: "project-alpha", hub: d.hubA)
    guard let refreshFail = d.pendingLoadRequestIDs.first else { return d.violations }
    await d.completeLoad(requestID: refreshFail, outcome: .failure(500))

    await d.startLoad(projectID: "project-alpha", hub: d.hubA)
    guard let refreshOK = d.pendingLoadRequestIDs.first else { return d.violations }
    await d.completeLoad(requestID: refreshOK, outcome: .success(DeskFixtures.notes))

    await d.requestRefresh(projectID: "project-alpha", hub: d.hubA)
    await d.updateVisibility(mounted: true, tabActive: true, sceneActive: true)
    guard let hiddenCatchup = d.pendingLoadRequestIDs.first else { return d.violations }
    await d.completeLoad(requestID: hiddenCatchup, outcome: .success(DeskFixtures.notes))

    await d.updateVisibility(mounted: false)
    await d.requestRefresh(projectID: "project-alpha", hub: d.hubA)
    await d.requestRefresh(projectID: "project-alpha", hub: d.hubA)
    await d.updateVisibility(mounted: true)
    guard let hiddenReturn = d.pendingLoadRequestIDs.first else { return d.violations }
    await d.completeLoad(requestID: hiddenReturn, outcome: .success(DeskFixtures.notes))

    await d.updateVisibility(tabActive: false)
    await d.requestRefresh(projectID: "project-alpha", hub: d.hubA)
    await d.updateVisibility(tabActive: true)
    guard let tabReturn = d.pendingLoadRequestIDs.first else { return d.violations }
    await d.completeLoad(requestID: tabReturn, outcome: .success(DeskFixtures.notes))

    await d.startLoad(projectID: "project-alpha", hub: d.hubA)
    await d.startLoad(projectID: "project-alpha", hub: d.hubA)
    guard let coalescedFirst = d.pendingLoadRequestIDs.first else { return d.violations }
    await d.completeLoad(requestID: coalescedFirst, outcome: .success(DeskFixtures.withoutNote2))
    guard let coalescedTrailing = d.pendingLoadRequestIDs.first else { return d.violations }
    await d.completeLoad(requestID: coalescedTrailing, outcome: .success(DeskFixtures.notes))

    await d.startLoad(projectID: "project-alpha", hub: d.hubA)
    guard let restore = d.pendingLoadRequestIDs.first else { return d.violations }
    await d.completeLoad(requestID: restore, outcome: .success(DeskFixtures.notes))

    d.check("openReaderNote1Again") {
        if let entry = d.model.entries.first(where: { $0.id == "note-1" }) { d.model.expand(entry) }
        d.oracle.openReader("note-1")
    }
    await d.startLoad(projectID: "project-alpha", hub: d.hubA)
    guard let changedRead = d.pendingLoadRequestIDs.first else { return d.violations }
    await d.completeLoad(requestID: changedRead, outcome: .success(DeskFixtures.changedNote1))

    d.check("openReaderNote2") {
        if let entry = d.model.entries.first(where: { $0.id == "note-2" }) { d.model.expand(entry) }
        d.oracle.openReader("note-2")
    }
    await d.startRetire(entryID: "note-2", reason: "outdated", hub: d.hubA)
    guard let retireFail = d.pendingRetireRequestIDs.first else { return d.violations }
    await d.completeRetire(requestID: retireFail, outcome: .failure(500))
    d.check("cancelRetire") { d.model.cancelRetire(); d.oracle.cancelRetire() }
    d.check("closeReader") { d.model.close(); d.oracle.closeReader() }

    await d.startRetire(entryID: "note-2", reason: "outdated", hub: d.hubA)
    guard let retireOK = d.pendingRetireRequestIDs.first else { return d.violations }
    await d.completeRetire(requestID: retireOK, outcome: .success(DeskFixtures.withoutNote2))

    d.check("openReaderNote3") {
        if let entry = d.model.entries.first(where: { $0.id == "note-3" }) { d.model.expand(entry) }
        d.oracle.openReader("note-3")
    }
    await d.startRetire(entryID: "note-3", reason: "gone", hub: d.hubA)
    guard let retire404 = d.pendingRetireRequestIDs.first else { return d.violations }
    await d.completeRetire(requestID: retire404, outcome: .failure(404))
    guard let catchup404 = d.pendingLoadRequestIDs.first else { return d.violations }
    await d.completeLoad(requestID: catchup404, outcome: .success(DeskFixtures.withoutNote2And3))

    await d.startRetire(entryID: "note-4", reason: "old", hub: d.hubA)
    await d.startLoad(projectID: "project-alpha", hub: d.hubA)
    guard let retireWithRefresh = d.pendingRetireRequestIDs.first else { return d.violations }
    await d.completeRetire(requestID: retireWithRefresh, outcome: .success(DeskFixtures.withoutNote2And3And4))
    guard let catchupRefresh = d.pendingLoadRequestIDs.first else { return d.violations }
    await d.completeLoad(requestID: catchupRefresh, outcome: .success(DeskFixtures.withoutNote2And3And4))

    await d.startRetire(entryID: "note-5", reason: "old", hub: d.hubA)
    guard let oldDelete = d.pendingRetireRequestIDs.first else { return d.violations }
    await d.startLoad(projectID: "project-beta", hub: d.hubA)
    guard let betaGet = d.pendingLoadRequestIDs.first else { return d.violations }
    await d.completeLoad(requestID: betaGet, outcome: .success(DeskFixtures.beta))
    await d.completeRetire(requestID: oldDelete, outcome: .success(DeskFixtures.notes))

    await d.startRetire(entryID: "beta-1", reason: "old", hub: d.hubA)
    guard let oldBetaDelete = d.pendingRetireRequestIDs.first else { return d.violations }
    await d.startLoad(projectID: "project-beta", hub: d.hubB)
    guard let hubBGet = d.pendingLoadRequestIDs.first else { return d.violations }
    await d.completeLoad(requestID: hubBGet, outcome: .success(DeskFixtures.betaChanged))
    await d.completeRetire(requestID: oldBetaDelete, outcome: .success(DeskFixtures.beta))

    d.check("openReaderBeta") {
        if let entry = d.model.entries.first(where: { $0.id == "beta-2" }) { d.model.expand(entry) }
        d.oracle.openReader("beta-2")
    }
    await d.startRetire(entryID: "beta-2", reason: "gone", hub: d.hubB)
    guard let beta404 = d.pendingRetireRequestIDs.first else { return d.violations }
    await d.completeRetire(requestID: beta404, outcome: .failure(404))
    guard let catchupBeta = d.pendingLoadRequestIDs.first else { return d.violations }
    await d.completeLoad(requestID: catchupBeta, outcome: .success([]))

    var rng = SeededRNG(state: 0x5EED_C0DE_2026_1229)
    let filters = ["all", "decision", "outcome", "pitfall", "weird"]
    let queries = ["", "flow", "FLOW retry", "locks", "  ", "beta", "missing"]
    let reasons = ["outdated", "no longer true", ""]
    let projects = ["project-alpha", "project-beta"]

    for _ in 0..<80 {
        guard d.violations.isEmpty else { break }
        var actions = ["startLoad", "startLoad", "startActivate", "requestRefresh", "setVisibility", "toggleExpanded", "setFilter", "setQuery", "clearSearch", "clearFilters", "openReader", "closeReader", "cancelRetire"]
        if !d.pendingLoadRequestIDs.isEmpty { actions.append("completeLoad") }
        if !d.pendingRetireRequestIDs.isEmpty { actions.append("completeRetire") }
        if d.model.retiring == nil && !d.model.retireBusy && !d.model.entries.isEmpty {
            actions.append("startRetire")
            actions.append("startRetire")
        }
        if d.model.retireBusy { actions.append("refreshDuringRetire") }
        let action = actions[rng.int(actions.count)]

        switch action {
        case "startLoad":
            let project = projects[rng.int(projects.count)]
            let hub = rng.int(2) == 0 ? d.hubA : d.hubB
            await d.startLoad(projectID: project, hub: hub)
        case "startActivate":
            let project = projects[rng.int(projects.count)]
            let hub = rng.int(2) == 0 ? d.hubA : d.hubB
            await d.startActivate(projectID: project, hub: hub)
        case "requestRefresh":
            let project = projects[rng.int(projects.count)]
            let hub = rng.int(2) == 0 ? d.hubA : d.hubB
            await d.requestRefresh(projectID: project, hub: hub)
        case "setVisibility":
            let mounted = rng.int(3) != 0
            let tabActive = rng.int(4) != 0
            let sceneActive = rng.int(4) != 0
            await d.updateVisibility(mounted: mounted, tabActive: tabActive, sceneActive: sceneActive)
        case "refreshDuringRetire":
            await d.startLoad(projectID: d.currentProjectID, hub: d.currentHub)
        case "completeLoad":
            let ids = d.pendingLoadRequestIDs
            let id = ids[rng.int(ids.count)]
            let roll = rng.int(10)
            let outcome: LoadOutcome
            if roll < 5 {
                outcome = .success(DeskFixtures.allPools[rng.int(DeskFixtures.allPools.count)])
            } else if roll < 8 {
                outcome = .failure([500, 403, 404, 405, 501][rng.int(5)])
            } else {
                outcome = .failure(nil)
            }
            await d.completeLoad(requestID: id, outcome: outcome)
        case "startRetire":
            let ids = d.model.entries.map(\.id)
            let id = ids[rng.int(ids.count)]
            let reason = reasons[rng.int(reasons.count)]
            await d.startRetire(entryID: id, reason: reason, hub: d.currentHub)
        case "completeRetire":
            let ids = d.pendingRetireRequestIDs
            let id = ids[rng.int(ids.count)]
            let roll = rng.int(10)
            let outcome: RetireOutcome
            if roll < 5 {
                outcome = .success(DeskFixtures.allPools[rng.int(DeskFixtures.allPools.count)])
            } else if roll < 8 {
                outcome = .failure([500, 403, 404][rng.int(3)])
            } else {
                outcome = .failure(nil)
            }
            await d.completeRetire(requestID: id, outcome: outcome)
        case "toggleExpanded":
            d.check("toggleExpanded") { d.model.toggleExpanded(); d.oracle.toggleExpanded() }
        case "setFilter":
            let filter = filters[rng.int(filters.count)]
            d.check("setFilter \(filter)") { d.model.setTypeFilter(filter); d.oracle.setFilter(filter) }
        case "setQuery":
            let query = queries[rng.int(queries.count)]
            d.check("setQuery \(query)") { d.model.setQuery(query); d.oracle.setQuery(query) }
        case "clearSearch":
            d.check("clearSearch") { d.model.cancel(.search); d.oracle.clearSearch() }
        case "clearFilters":
            d.check("clearFilters") { d.model.cancel(.filters); d.oracle.clearFilters() }
        case "openReader":
            let ids = d.model.entries.map(\.id)
            if !ids.isEmpty {
                let id = ids[rng.int(ids.count)]
                d.check("openReader \(id)") {
                    if let entry = d.model.entries.first(where: { $0.id == id }) { d.model.expand(entry) }
                    d.oracle.openReader(id)
                }
            }
        case "closeReader":
            d.check("closeReader") { d.model.close(); d.oracle.closeReader() }
        case "cancelRetire":
            d.check("cancelRetire") { d.model.cancelRetire(); d.oracle.cancelRetire() }
        default:
            break
        }
    }

    var drainSteps = 0
    while (!d.pendingLoadRequestIDs.isEmpty || !d.pendingRetireRequestIDs.isEmpty) && d.violations.isEmpty && drainSteps < 200 {
        drainSteps += 1
        if let loadID = d.pendingLoadRequestIDs.first {
            await d.completeLoad(requestID: loadID, outcome: .success(d.oracle.records))
        } else if let retireID = d.pendingRetireRequestIDs.first {
            await d.completeRetire(requestID: retireID, outcome: .success(d.oracle.records))
        }
    }
    if !d.pendingLoadRequestIDs.isEmpty || !d.pendingRetireRequestIDs.isEmpty {
        d.fail("drain did not settle")
    }
    d.check("finalCancelRetire") {
        if d.model.retiring != nil { d.model.cancelRetire(); d.oracle.cancelRetire() }
    }
    if d.model.retireBusy { d.fail("retireBusy stayed true with no request in flight") }
    if d.model.retiring != nil { d.fail("retiring dialog stayed open") }
    return d.violations
}
