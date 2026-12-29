import Foundation
import Testing
@testable import Persona
import PersonaClientInfo

struct RequestClientMetadataTests {
    @MainActor @Test func localTodoTransportReceivesTheExplicitExecutionSurface() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/todos", json: #"{"todos":[]}"#)
        var client = hub.client
        client.clientMetadata = RequestClientMetadata(platform: .iOS, surface: .intent, version: "1.2+9")
        _ = try await client.todos()
        let request = try #require(hub.sent("GET", "/api/v1/todos").first)
        #expect(request.headers[RequestClientMetadata.headerName] == "ios-intent/1.2+9")
        #expect(request.headers[RequestClientMetadata.clientProtocolHeader] == "3")
        #expect(request.headers[RequestClientMetadata.minHubProtocolHeader] == "1")
        #expect(request.headers[RequestClientMetadata.appBuildHeader] == "9")
    }

    @Test func authorizeAppliesCompatibilityHeadersByDefaultAndHonorsOverrides() {
        let config = ServerConfig(url: URL(string: "https://hub.example.com")!, token: "fixture-token")
        var defaultReq = URLRequest(url: URL(string: "wss://hub.example.com/api/v1/extensions/voice/ws")!)
        config.authorize(&defaultReq)
        #expect(defaultReq.value(forHTTPHeaderField: "Authorization") == "Bearer fixture-token")
        #expect(defaultReq.value(forHTTPHeaderField: RequestClientMetadata.headerName) == RequestClientMetadata.current.value)
        #expect(defaultReq.value(forHTTPHeaderField: RequestClientMetadata.clientProtocolHeader) == String(RequestClientMetadata.clientProtocol))
        #expect(defaultReq.value(forHTTPHeaderField: RequestClientMetadata.minHubProtocolHeader) == String(RequestClientMetadata.minHubProtocol))

        // APIClient.authorize replaces the full header set with api.clientMetadata, including clearing X-Persona-App-Build when nil.
        var client = APIClient(config: config)
        var overrideReq = defaultReq
        let withBuild = RequestClientMetadata(platform: .iOS, surface: .intent, version: "1.2+42")
        client.clientMetadata = withBuild
        client.authorize(&overrideReq)
        #expect(overrideReq.value(forHTTPHeaderField: RequestClientMetadata.headerName) == "ios-intent/1.2+42")
        #expect(overrideReq.value(forHTTPHeaderField: RequestClientMetadata.appBuildHeader) == "42")

        let withoutBuild = RequestClientMetadata(platform: .iOS, surface: .app, version: "1.2")
        client.clientMetadata = withoutBuild
        client.authorize(&overrideReq)
        #expect(overrideReq.value(forHTTPHeaderField: RequestClientMetadata.headerName) == "ios-app/1.2")
        #expect(overrideReq.value(forHTTPHeaderField: RequestClientMetadata.appBuildHeader) == nil)
        #expect(overrideReq.value(forHTTPHeaderField: RequestClientMetadata.clientProtocolHeader) == "3")
        #expect(overrideReq.value(forHTTPHeaderField: RequestClientMetadata.minHubProtocolHeader) == "1")

        // Pre-stamped protocol headers are preserved by default authorize(_:).
        var prestamped = URLRequest(url: URL(string: "https://hub.example.com/api/v1/sessions")!)
        withBuild.apply(to: &prestamped)
        config.authorize(&prestamped)
        #expect(prestamped.value(forHTTPHeaderField: RequestClientMetadata.headerName) == "ios-intent/1.2+42")
        #expect(prestamped.value(forHTTPHeaderField: RequestClientMetadata.appBuildHeader) == "42")
    }
}
