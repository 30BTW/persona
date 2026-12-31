#if os(iOS)
import Foundation
import Network
import Testing
@testable import Persona
import PersonaWire

/// CarPlay voice startup and resume route through `AppModel`'s hub/tunnel recovery instead of bypassing tunnels with
/// direct HTTPS (`IntentSupport.client()`), and keep background tunnels alive while the CarPlay voice session runs
/// (#18572).
@MainActor
@Suite(.serialized, .timeLimit(.minutes(1)))
struct CarPlayVoiceSessionTests {
    private func makeModel(_ hubs: [PairedHub] = []) -> AppModel {
        let model = AppModel(
            stateFolder: FileManager.default.temporaryDirectory.appending(path: "carplay-voice-" + UUID().uuidString),
            readHubRegistry: { .registry(HubRegistry()) },
            hubSelectionDefaults: UserDefaults(suiteName: "PersonaTests.CarPlayVoice." + UUID().uuidString)!
        )
        model.registry = HubRegistry(hubs: hubs)
        model.buildLinks()
        return model
    }

    private func waitUntil(_ condition: () -> Bool) async throws {
        let deadline = ContinuousClock.now.advanced(by: .seconds(5))
        while !condition(), ContinuousClock.now < deadline { await Task.yield() }
        try #require(condition())
    }

    private static let assistantJSON = #"{"machine_id":"m1","launcher":"claude","cwd":"/tmp","conversations":[],"main":"main-1"}"#
    private static let pluginsJSON = #"{"extensions":[{"id":"voice","name":"Voice","kind":"voice","status":"running"}]}"#

    /// Cold start while the phone app is suspended (`live.suspended == true`, `assistantMain == nil`) with an
    /// unreachable HTTPS hub behind a configured tunnel: `assistant()`, `pluginList()`, and the voice WebSocket all
    /// route through the loopback tunnel, stay alive across background cleanup, close cleanly on call end, and reopen
    /// on `resume()`.
    @Test func coldStartRoutesAssistantPluginsAndWebSocketThroughTunnelAndKeepsItAlive() async throws {
        let fakeHub = try LocalCarPlayHub(assistantJSON: Self.assistantJSON, pluginsJSON: Self.pluginsJSON)
        let proxy = try FakeSOCKS5()
        try await fakeHub.start()
        try await proxy.start()
        defer { fakeHub.stop(); proxy.stop() }

        let hubID = "carplay-cold-" + UUID().uuidString
        let group = "g-" + hubID
        var hub = PairedHub(id: hubID, config: ServerConfig(url: URL(string: "https://\(hubID).invalid:18660")!, token: "t-cold"), group: group)
        hub.localProxy = LocalProxyRoute(port: proxy.port, targetHost: "127.0.0.1", targetPort: fakeHub.port, always: true)
        defer { LocalProxies.shared.close(hubID) }

        let model = makeModel([hub])
        let calls = VoiceCalls()
        model.voiceCallsForTests = calls
        let link = try #require(model.link(group))
        link.live.suspended = true

        #expect(model.assistantMain == nil)
        #expect(HubTransport.via(hub.config.url, pairing: hub.id) == nil)

        let rig = VoiceRig()
        let makeDeps: @MainActor (String) -> VoiceDeps = { g in
            var d = rig.deps
            d.api = { model.api(g) }
            return d
        }

        let failure = await CarPlayVoiceSession.start(
            model: model,
            calls: calls,
            onPhoneCall: { nil },
            micBlockReason: { nil },
            makeDeps: makeDeps
        )
        #expect(failure == nil)
        #expect(fakeHub.paths.contains("/api/v1/assistant"))
        #expect(fakeHub.paths.contains { $0 == "/api/v1/extensions" })
        #expect(LocalProxies.shared.routed.contains(hubID))

        let localURL = try #require(HubTransport.via(hub.config.url, pairing: hub.id))
        #expect(localURL.host() == "127.0.0.1")

        let firstSocket = try #require(rig.socket)
        #expect(firstSocket.request.url?.scheme == "ws")
        #expect(firstSocket.request.url?.host() == "127.0.0.1")
        #expect(firstSocket.request.url?.port == localURL.port)
        #expect(firstSocket.request.url?.path().hasSuffix("/voice/ws") == true)
        #expect(calls.current?.surface == .carPlay)
        #expect(calls.current?.key == SessionKey(group: group, machineID: "m1", sessionID: "main-1"))

        // Background cleanup must keep the tunnel open while the CarPlay call is live.
        model.closeTunnelsForBackground()
        #expect(LocalProxies.shared.routed.contains(hubID))

        // Ending the CarPlay call while the phone app is suspended closes the tunnel but keeps `recent`.
        calls.end(.left, from: .carPlay)
        model.callEnded(group: group)
        #expect(!LocalProxies.shared.routed.contains(hubID))
        #expect(HubTransport.via(hub.config.url, pairing: hub.id) == nil)
        #expect(LocalProxies.shared.recent.contains(hubID))

        // Resuming the ended CarPlay call re-establishes the tunnel before opening the new voice WebSocket.
        let resumeFailure = await CarPlayVoiceSession.resume(
            model: model,
            calls: calls,
            onPhoneCall: { nil },
            micBlockReason: { nil },
            makeDeps: makeDeps
        )
        #expect(resumeFailure == nil)
        #expect(LocalProxies.shared.routed.contains(hubID))
        let resumedLocal = try #require(HubTransport.via(hub.config.url, pairing: hub.id))
        #expect(rig.sockets.count == 2)
        let secondSocket = try #require(rig.socket)
        #expect(secondSocket.request.url?.scheme == "ws")
        #expect(secondSocket.request.url?.host() == "127.0.0.1")
        #expect(secondSocket.request.url?.port == resumedLocal.port)

        calls.end(.user, from: .carPlay)
        model.callEnded(group: group)
        #expect(!LocalProxies.shared.routed.contains(hubID))
    }

    /// Even when `assistantMain` is already cached from an earlier session, if the app was backgrounded and tunnels
    /// were closed, CarPlay still runs `ensureRoute` so `pluginList()` and the voice WebSocket go through the tunnel.
    @Test func cachedAssistantMainStillRecoversClosedTunnelWhenSuspended() async throws {
        let fakeHub = try LocalCarPlayHub(assistantJSON: Self.assistantJSON, pluginsJSON: Self.pluginsJSON)
        let proxy = try FakeSOCKS5()
        try await fakeHub.start()
        try await proxy.start()
        defer { fakeHub.stop(); proxy.stop() }

        let hubID = "carplay-cached-" + UUID().uuidString
        let group = "g-" + hubID
        var hub = PairedHub(id: hubID, config: ServerConfig(url: URL(string: "https://\(hubID).invalid:18660")!, token: "t-cached"), group: group)
        hub.localProxy = LocalProxyRoute(port: proxy.port, targetHost: "127.0.0.1", targetPort: fakeHub.port, always: true)
        defer { LocalProxies.shared.close(hubID) }

        let model = makeModel([hub])
        let calls = VoiceCalls()
        model.voiceCallsForTests = calls
        let cached = try JSONDecoder().decode(APIClient.AssistantState.self, from: Data(Self.assistantJSON.utf8))
        model.assistantSettingsSaved(cached)
        #expect(model.assistantMain == SessionKey(group: group, machineID: "m1", sessionID: "main-1"))

        let link = try #require(model.link(group))
        link.live.suspended = true
        model.closeTunnelsForBackground()
        #expect(HubTransport.via(hub.config.url, pairing: hub.id) == nil)

        let rig = VoiceRig()
        let failure = await CarPlayVoiceSession.start(
            model: model,
            calls: calls,
            onPhoneCall: { nil },
            micBlockReason: { nil },
            makeDeps: { g in
                var d = rig.deps
                d.api = { model.api(g) }
                return d
            }
        )
        #expect(failure == nil)
        #expect(!fakeHub.paths.contains("/api/v1/assistant"), "cached assistantMain skips redundant /api/v1/assistant")
        #expect(fakeHub.paths.contains { $0 == "/api/v1/extensions" })
        #expect(LocalProxies.shared.routed.contains(hubID))
        #expect(rig.socket?.request.url?.host() == "127.0.0.1")

        calls.end(.user, from: .carPlay)
        model.callEnded(group: group)
    }

    /// A hub configured with an SSH tunnel triggers route selection when suspended, and both REST calls and the voice
    /// WebSocket resolve through `HubTransport` once the SSH route installs its loopback forward.
    @Test func sshConfiguredHubRoutesThroughHubTransportOnColdStart() async throws {
        let hubID = "carplay-ssh-" + UUID().uuidString
        let group = "g-" + hubID
        let rawURL = URL(string: "https://\(hubID).invalid")!
        let tunnelURL = URL(string: "http://127.0.0.1:52991")!
        defer { HubTransport.route(rawURL, via: nil, pairing: hubID) }

        var hub = PairedHub(id: hubID, config: ServerConfig(url: rawURL, token: "t-ssh"), group: group)
        hub.ssh = SSHRoute(host: "ssh.example.com", user: "me", hostKey: "SHA256:carplay-test", always: true)

        let model = makeModel([hub])
        #expect(model.hubTunnels(group).map(\.kind) == [.ssh])
        #expect(model.needsRoute(group))

        let fake = FakeHub(url: rawURL.absoluteString)
        fake.on("GET", "/api/v1/assistant", json: Self.assistantJSON)
        fake.on("GET", "/api/v1/extensions", json: Self.pluginsJSON)

        let link = try #require(model.link(group))
        link.transportForTests = fake.client.transport
        link.live.suspended = true

        let hubConfig = hub.config
        var routeCalls = 0
        link.live.route = {
            routeCalls += 1
            HubTransport.route(rawURL, via: tunnelURL, pairing: hubID)
            return hubConfig
        }

        let calls = VoiceCalls()
        model.voiceCallsForTests = calls
        let rig = VoiceRig()
        let failure = await CarPlayVoiceSession.start(
            model: model,
            calls: calls,
            onPhoneCall: { nil },
            micBlockReason: { nil },
            makeDeps: { g in
                var d = rig.deps
                d.api = { model.api(g) }
                return d
            }
        )
        #expect(failure == nil)
        #expect(routeCalls == 1)
        #expect(fake.sent("GET", "/api/v1/assistant").count == 1)
        #expect(rig.socket?.request.url?.scheme == "ws")
        #expect(rig.socket?.request.url?.host() == "127.0.0.1")
        #expect(rig.socket?.request.url?.port == 52991)
    }

    /// When the foreground app is already picking a route (`live.state == .connecting`), CarPlay joins that in-flight
    /// route via `waitForRoute()` without replacing it and waits before issuing `assistant()` / `pluginList()`.
    @Test func foregroundStartJoinsInFlightRouteWithoutReplacingIt() async throws {
        let primary = ServerConfig(url: URL(string: "https://primary.invalid")!, token: "t1")
        let member = ServerConfig(url: URL(string: "https://member.invalid")!, token: "t2")
        let hub = PairedHub(id: "carplay-fg-" + UUID().uuidString, config: primary, group: "g-fg")

        let model = makeModel([hub])
        let fake = FakeHub(url: member.url.absoluteString)
        fake.on("GET", "/api/v1/assistant", json: Self.assistantJSON)
        fake.on("GET", "/api/v1/extensions", json: Self.pluginsJSON)

        let link = try #require(model.link(hub.group))
        link.transportForTests = fake.client.transport
        let gate = HeldCarPlayRoute()
        link.live.route = { await gate.pick() }
        link.live.connect(primary)
        defer { gate.finish(nil); link.live.disconnect() }
        try await waitUntil { gate.isWaiting }

        let calls = VoiceCalls()
        model.voiceCallsForTests = calls
        let rig = VoiceRig()
        let startTask = Task {
            await CarPlayVoiceSession.start(
                model: model,
                calls: calls,
                onPhoneCall: { nil },
                micBlockReason: { nil },
                makeDeps: { g in
                    var d = rig.deps
                    d.api = { model.api(g) }
                    return d
                }
            )
        }
        try await waitUntil { link.live.waitingForRouteForTests == 1 }
        #expect(fake.sent("GET", "/api/v1/assistant").isEmpty)
        #expect(gate.calls == 1, "must join the existing route pick instead of starting a second one")

        gate.finish(member)
        let failure = await startTask.value
        #expect(failure == nil)
        #expect(link.live.currentConfig == member)
        #expect(rig.socket?.request.url?.host() == "member.invalid")
    }

    /// If the phone app backgrounds (`suspendLinks`) while CarPlay is awaiting the foreground route pick, `ensureRoute`
    /// transitions to background route recovery instead of failing with `CancellationError`.
    @Test func backgroundingMidForegroundRouteFallsThroughToBackgroundRecovery() async throws {
        let primary = ServerConfig(url: URL(string: "https://fg-suspend-primary.invalid")!, token: "t1")
        let recovered = ServerConfig(url: URL(string: "https://fg-suspend-recovered.invalid")!, token: "t2")
        let hub = PairedHub(id: "carplay-bg-switch-" + UUID().uuidString, config: primary, group: "g-bg-switch")

        let model = makeModel([hub])
        let fake = FakeHub(url: recovered.url.absoluteString)
        fake.on("GET", "/api/v1/assistant", json: Self.assistantJSON)
        fake.on("GET", "/api/v1/extensions", json: Self.pluginsJSON)

        let link = try #require(model.link(hub.group))
        link.transportForTests = fake.client.transport
        let fgGate = HeldCarPlayRoute()
        link.live.route = { await fgGate.pick() }
        link.live.connect(primary)
        defer { fgGate.finish(nil); link.live.disconnect() }
        try await waitUntil { fgGate.isWaiting }

        let calls = VoiceCalls()
        model.voiceCallsForTests = calls
        let rig = VoiceRig()
        let startTask = Task {
            await CarPlayVoiceSession.start(
                model: model,
                calls: calls,
                onPhoneCall: { nil },
                micBlockReason: { nil },
                makeDeps: { g in
                    var d = rig.deps
                    d.api = { model.api(g) }
                    return d
                }
            )
        }
        try await waitUntil { link.live.waitingForRouteForTests == 1 }

        // Phone enters background: swap to background route picker and suspend the foreground link.
        var backgroundPicks = 0
        link.live.route = {
            backgroundPicks += 1
            return recovered
        }
        link.live.suspended = true
        link.live.disconnect()

        let failure = await startTask.value
        #expect(failure == nil)
        #expect(backgroundPicks == 1)
        #expect(link.live.state == .idle, "main WebSocket stays suspended while phone app is in background")
        #expect(link.live.currentConfig == recovered, "idle link adopts the picked hub for VoiceDeps.live")
        #expect(rig.socket?.request.url?.host() == "fg-suspend-recovered.invalid")
    }

    /// A hung route times out promptly at `routeTimeout` and starts no voice call.
    @Test func hungRouteTimesOutCleanlyWithoutStartingCall() async throws {
        let primary = ServerConfig(url: URL(string: "https://timeout-hub.invalid")!, token: "t")
        let hub = PairedHub(id: "carplay-timeout-" + UUID().uuidString, config: primary, group: "g-timeout")
        let model = makeModel([hub])
        let link = try #require(model.link(hub.group))
        link.live.suspended = true
        let gate = HeldCarPlayRoute()
        link.live.route = { await gate.pick() }
        defer { gate.finish(nil) }

        let calls = VoiceCalls()
        model.voiceCallsForTests = calls
        let rig = VoiceRig()
        let started = ContinuousClock.now
        let failure = await CarPlayVoiceSession.start(
            model: model,
            calls: calls,
            routeTimeout: .milliseconds(120),
            onPhoneCall: { nil },
            micBlockReason: { nil },
            makeDeps: { g in
                var d = rig.deps
                d.api = { model.api(g) }
                return d
            }
        )
        #expect(ContinuousClock.now - started < .seconds(2))
        #expect(failure == IntentFailure.sentence(for: URLError(.timedOut), host: "timeout-hub.invalid"))
        #expect(calls.current == nil)
        #expect(rig.sockets.isEmpty)
    }

    /// Cancelling the CarPlay start task stops waiting immediately, starts no voice call, and does not cancel an
    /// active foreground route pick shared by the main app.
    @Test func cancellingStartReturnsWithoutStartingCallOrCancellingForegroundRoute() async throws {
        let primary = ServerConfig(url: URL(string: "https://cancel-hub.invalid")!, token: "t")
        let hub = PairedHub(id: "carplay-cancel-" + UUID().uuidString, config: primary, group: "g-cancel")
        let model = makeModel([hub])
        let link = try #require(model.link(hub.group))
        let gate = HeldCarPlayRoute()
        link.live.route = { await gate.pick() }
        link.live.connect(primary)
        defer { gate.finish(nil); link.live.disconnect() }
        try await waitUntil { gate.isWaiting }

        let calls = VoiceCalls()
        model.voiceCallsForTests = calls
        let rig = VoiceRig()
        let startTask = Task {
            await CarPlayVoiceSession.start(
                model: model,
                calls: calls,
                onPhoneCall: { nil },
                micBlockReason: { nil },
                makeDeps: { g in
                    var d = rig.deps
                    d.api = { model.api(g) }
                    return d
                }
            )
        }
        try await waitUntil { link.live.waitingForRouteForTests == 1 }

        startTask.cancel()
        let result = await startTask.value
        #expect(result == nil)
        #expect(calls.current == nil)
        #expect(rig.sockets.isEmpty)
        #expect(gate.isWaiting, "cancelling CarPlay's wait must not cancel the foreground app's route pick")
    }

    /// Direct single-address hubs (no tunnels, single candidate) connect without extra route probes, and unpaired
    /// models still report `CarPlayMicGate.noHub`.
    @Test func directSingleAddressHubAndUnpairedBehaviorRemainIntact() async throws {
        let unpaired = makeModel([])
        let unpairedResult = await CarPlayVoiceSession.start(
            model: unpaired,
            calls: VoiceCalls(),
            onPhoneCall: { nil },
            micBlockReason: { nil }
        )
        #expect(unpairedResult == CarPlayMicGate.noHub)

        let directConfig = ServerConfig(url: URL(string: "https://direct-only.invalid")!, token: "t-direct")
        let hub = PairedHub(id: "carplay-direct-" + UUID().uuidString, config: directConfig, group: "g-direct")
        let model = makeModel([hub])
        #expect(!model.needsRoute(hub.group))

        let fake = FakeHub(url: directConfig.url.absoluteString)
        fake.on("GET", "/api/v1/assistant", json: Self.assistantJSON)
        fake.on("GET", "/api/v1/extensions", json: Self.pluginsJSON)

        let link = try #require(model.link(hub.group))
        link.transportForTests = fake.client.transport
        link.live.suspended = true

        let calls = VoiceCalls()
        model.voiceCallsForTests = calls
        let rig = VoiceRig()
        let failure = await CarPlayVoiceSession.start(
            model: model,
            calls: calls,
            onPhoneCall: { nil },
            micBlockReason: { nil },
            makeDeps: { g in
                var d = rig.deps
                d.api = { model.api(g) }
                return d
            }
        )
        #expect(failure == nil)
        #expect(fake.sent("GET", "/api/v1/assistant").count == 1)
        #expect(rig.socket?.request.url?.scheme == "wss")
        #expect(rig.socket?.request.url?.host() == "direct-only.invalid")
    }
}

@MainActor private final class HeldCarPlayRoute {
    private var continuation: CheckedContinuation<ServerConfig?, Never>?
    private(set) var calls = 0
    var isWaiting: Bool { continuation != nil }

    func pick() async -> ServerConfig? {
        calls += 1
        return await withCheckedContinuation { continuation = $0 }
    }

    func finish(_ config: ServerConfig?) {
        let pending = continuation
        continuation = nil
        pending?.resume(returning: config)
    }
}

/// Minimal loopback HTTP server for end-to-end CarPlay tunnel tests through `FakeSOCKS5` and `LocalProxies`.
private final class LocalCarPlayHub: @unchecked Sendable {
    private var server: LoopbackServer!
    private let lock = NSLock()
    private var recordedPaths: [String] = []

    var paths: [String] { lock.withLock { recordedPaths } }
    var port: Int { server.port }

    init(assistantJSON: String, pluginsJSON: String) throws {
        server = try LoopbackServer { [weak self] c in
            Task {
                var request = Data()
                while !request.contains(Data("\r\n\r\n".utf8)), let more = await Wire.readSome(c) { request.append(more) }
                let firstLine = String(decoding: request.prefix(while: { $0 != 13 }), as: UTF8.self)
                let rawTarget = firstLine.split(separator: " ").dropFirst().first.map(String.init) ?? ""
                let path = rawTarget.split(separator: "?", maxSplits: 1).first.map(String.init) ?? rawTarget
                if let self { self.lock.withLock { self.recordedPaths.append(path) } }
                let status: String
                let body: String
                switch path {
                case "/api/v1/health":
                    (status, body) = ("200 OK", #"{"ok":true,"hub_id":"hub-carplay","version":"test"}"#)
                case "/api/v1/assistant":
                    (status, body) = ("200 OK", assistantJSON)
                case "/api/v1/extensions":
                    (status, body) = ("200 OK", pluginsJSON)
                default:
                    (status, body) = ("404 Not Found", #"{"error":"not found"}"#)
                }
                let head = "HTTP/1.1 \(status)\r\nContent-Type: application/json\r\nContent-Length: \(body.utf8.count)\r\nConnection: close\r\n\r\n"
                await Wire.write(c, Array((head + body).utf8))
                c.send(content: nil, contentContext: .finalMessage, isComplete: true, completion: .contentProcessed { _ in c.cancel() })
            }
        }
    }

    func start() async throws { try await server.start() }
    func stop() { server.stop() }
}
#endif
