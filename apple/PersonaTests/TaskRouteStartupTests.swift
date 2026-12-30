import Foundation
import Testing
@testable import Persona

@MainActor
struct TaskRouteStartupTests {
    private func pending(_ hub: FakeHub) -> APIClient {
        let advertised = hub.client
        var api = APIClient(config: advertised.config)
        api.transport = advertised.transport
        api.transportResponseHeaders = advertised.transportResponseHeaders
        return api
    }

    @Test func emptyHelloIsAuthoritativeOnlyForItsOwnConnection() {
        let hub = FakeHub()
        let group = UUID().uuidString
        let link = HubLink(group: group, config: hub.client.config,
                           pins: PinsStore(deps: .init(api: { nil }, report: { _ in }, suffix: group)))
        defer { link.live.disconnect() }
        #expect(link.api.taskRouteFeatures.targetUnknown)
        #expect(link.api.taskReadCanonical)
        link.received(HubHello(features: []))
        #expect(!link.api.taskRouteFeatures.targetUnknown)
        #expect(!link.api.taskReadCanonical)
        #expect(!link.api.taskWriteCanonical)
        #expect(link.awaitModuleHello())
        #expect(link.api.taskRouteFeatures.targetUnknown)
        #expect(link.api.taskReadCanonical)
    }

    @Test func startupReadsCoreFirstAndDoesNotReplayHandlerErrors() async throws {
        let hub = FakeHub()
        let api = pending(hub)
        hub.on("GET", "/api/v1/tasks", json: #"{"tasks":[],"counts":{"open":0,"closed":0,"needs_you":0}}"#)
        hub.on("GET", "/api/v1/modules/personal-todos/items", json: #"{"items":[]}"#)
        _ = try await api.todos()
        #expect(hub.sent("GET", "/api/v1/tasks").first?.query["include"] == "owner_rows")
        hub.on("GET", "/api/v1/tasks") { _ in
            throw APIError(status: 404, message: "gone", fields: ["code": "task_not_found"])
        }
        do {
            _ = try await api.todos()
            Issue.record("Expected the handler refusal")
        } catch let error as APIError {
            #expect(error.code == "task_not_found")
        }
        #expect(hub.sent("GET", "/api/v1/todos").isEmpty)
    }

    @Test func missingRouteBoundsStartupWithoutFollowingHistoryOrCachingAPartialLedger() async throws {
        let hub = FakeHub()
        var api = pending(hub)
        api.transportResponseHeaders = { _, _ in ["ETag": "window", APIClient.todoRevisionHeader: "revision"] }
        hub.on("GET", "/api/v1/todos", json: #"{"todos":[{"id":"a","title":"Open"}],"closed_has_more":true,"closed_next_cursor":"old"}"#)
        let page = try await api.todos(etag: nil)
        #expect(page.list?.map(\.id) == ["a"])
        #expect(page.etag == nil && page.revision == nil)
        #expect(hub.sent("GET", "/api/v1/tasks").count == 1)
        #expect(hub.sent("GET", "/api/v1/todos").map(\.query) == [["closed_limit": "50"]])
    }

    @Test func legacyHelloRetriesOnlyARejectedClosedLimitAndKeepsMergedReadsWhole() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/todos") { request in
            if request.query["closed_limit"] != nil {
                throw APIError(status: 400, message: "unsupported", fields: ["code": "invalid_todo_closed_limit"])
            }
            return Data(#"{"todos":[]}"#.utf8)
        }
        _ = try await hub.client.todos()
        #expect(hub.sent("GET", "/api/v1/todos").map(\.query) == [["closed_limit": "50"], [:]])
        hub.taskRouteManagers = ["a": TaskRouteFeatures(), "b": TaskRouteFeatures()]
        hub.taskRouteDefaultManager = "a"
        _ = try await hub.client.todos()
        #expect(hub.sent("GET", "/api/v1/todos").map(\.query) == [["closed_limit": "50"], [:], [:]])
        #expect(hub.sent("GET", "/api/v1/tasks").isEmpty)
    }
}
