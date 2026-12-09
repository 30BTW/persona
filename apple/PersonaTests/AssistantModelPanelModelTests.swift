import Foundation
import PersonaWire
import Testing
@testable import Persona

@MainActor
struct AssistantModelPanelModelTests {
    private final class Recorder {
        var launcherRefreshes: [Bool] = []
        var modelRefreshes: [String: [Bool]] = [:]
        var kept: ModelPick?
        var dropped = false
        var launcherError: APIError?
        var launcherResponse: APIClient.LaunchersResponse?
        var modelLists: [String: LauncherModels] = [:]
        var modelErrors: [String: APIError] = [:]
        var catalog: ExecutionCatalog?
        var canSwitch = false
        var switchState = APIClient.ConversationSwitchState(enabled: true, epoch: 8, supervisionRequired: nil)
        var switchStateHandler: (() async throws -> APIClient.ConversationSwitchState)?
        var switchError: APIError?
        var segmentReads = 0
        var switchRequests: [APIClient.ConversationSwitchRequest] = []
        var pillRefreshes = 0
    }

    private let key = SessionKey(machineID: "box", sessionID: "main")
    private let machine = MachineRef(id: "box")
    private let response = APIClient.LaunchersResponse(
        launchers: [
            Launcher(name: "claude", model: "claude-opus-5-5"),
            Launcher(name: "team-api", model: "claude-sonnet-5-5", agent: "codex"),
            Launcher(name: "agy", model: "gemini", agent: "antigravity", assistant: true, source: "agy"),
            Launcher(name: "agy-capable", model: "gemini", agent: "antigravity", assistant: true,
                     supervisionPolicy: true, source: "agy"),
            Launcher(name: "managed-agy", model: "gemini", agent: "antigravity", assistant: true,
                     supervisionPolicy: true, source: "persona")
        ],
        default: nil,
        unavailable: nil
    )

    private func deps(_ recorder: Recorder) -> AssistantModelPanelModel.Deps {
        .init(
            launchers: { _, refresh in
                recorder.launcherRefreshes.append(refresh)
                if let error = recorder.launcherError { throw error }
                return recorder.launcherResponse ?? response
            },
            models: { _, launcher, refresh in
                recorder.modelRefreshes[launcher, default: []].append(refresh)
                if let error = recorder.modelErrors[launcher] { throw error }
                if let custom = recorder.modelLists[launcher] { return custom }
                return LauncherModels(agent: launcher == "claude" ? "claude" : "codex",
                                      models: [], locked: nil, machine: nil)
            },
            executionCatalog: { _ in recorder.catalog },
            keep: { _, pick in
                recorder.kept = pick
                return true
            },
            drop: { _ in
                recorder.dropped = true
                return true
            },
            canSwitch: { _ in recorder.canSwitch },
            segments: { _ in
                recorder.segmentReads += 1
                if let handler = recorder.switchStateHandler {
                    return try await handler()
                }
                return recorder.switchState
            },
            switchConversation: { _, request in
                recorder.switchRequests.append(request)
                if let error = recorder.switchError { throw error }
            },
            refreshAssistant: { recorder.pillRefreshes += 1 }
        )
    }

    @Test func pullToRefreshRefreshesTheLauncherAndEveryModelCatalog() async throws {
        let recorder = Recorder()
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))

        await panel.load(refresh: true)

        #expect(recorder.launcherRefreshes == [true])
        #expect(recorder.modelRefreshes["claude"] == [true])
        #expect(recorder.modelRefreshes["team-api"] == [true])
        #expect(panel.loading == false)
        #expect(panel.loadError == nil)
    }

    @Test func a404BecomesAnEmptyCatalogInsteadOfLoadingForever() async throws {
        let recorder = Recorder()
        recorder.modelErrors["team-api"] = APIError(status: 404, message: "no models")
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))

        await panel.load()

        #expect(panel.list("team-api")?.models == [])
        #expect(panel.error("team-api") == nil)
        #expect(panel.list("claude")?.models == [])
    }

    @Test func aTemporaryRefreshErrorKeepsTheLastGoodCatalogAndShowsRetry() async throws {
        let recorder = Recorder()
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        await panel.load()
        #expect(panel.list("claude") != nil)

        recorder.modelErrors["claude"] = APIError(status: 502, message: "hub down")
        await panel.load(refresh: true)

        #expect(panel.list("claude") != nil)
        #expect(panel.error("claude") == "hub down")
        #expect(recorder.modelRefreshes["claude"] == [false, true])
    }

    @Test func aLauncherRefreshErrorKeepsTheResponseAndShowsRetry() async throws {
        let recorder = Recorder()
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        await panel.load()
        #expect(panel.response != nil)

        recorder.launcherError = APIError(status: 502, message: "launcher hub down")
        await panel.load(refresh: true)

        #expect(panel.response != nil)
        #expect(panel.loadError == "launcher hub down")
    }

    @Test func aProviderMissingFromBothListsNeedsRecovery() async throws {
        let recorder = Recorder()
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))

        await panel.load()

        #expect(panel.isMissing("old-gw"))
        #expect(!panel.isMissing("claude"))
        #expect(!panel.isMissing("team-api"))
    }

    @Test func chooseAndFollowDefaultCallTheConversationModelEndpoints() async throws {
        let recorder = Recorder()
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        let session = try session()

        let changed = await panel.choose(launcher: "claude", model: "haiku", session: session)
        let reset = await panel.followDefault()

        #expect(changed)
        #expect(recorder.kept == ModelPick(launcher: "claude", model: "haiku", effort: "high"))
        #expect(reset)
        #expect(recorder.dropped)
    }

    @Test func crossEngineCancelSendsNoPickOrSwitchAndClearsUnverifiedEffort() async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        await panel.load()
        #expect(recorder.segmentReads == 1) // Preloaded once when opening the panel.

        let changed = await panel.choose(launcher: "team-api", model: "gpt-standard", session: try session())

        #expect(!changed)
        // Cross-engine switch with no advertised target efforts never leaks the old engine's effort.
        #expect(panel.switchPick == ModelPick(launcher: "team-api", model: "gpt-standard", effort: nil))
        #expect(panel.switchDestination == "team-api")
        #expect(recorder.kept == nil && recorder.segmentReads == 1 && recorder.switchRequests.isEmpty)
        panel.cancelSwitch()
        #expect(panel.switchPick == nil && panel.switchDestination.isEmpty && !panel.switchUncertain && panel.switchError == nil)
        #expect(recorder.kept == nil && recorder.segmentReads == 1 && recorder.switchRequests.isEmpty)
    }

    @Test func claudeToAgyConfirmSwitchesAndRefreshesTheFinalPill() async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        await panel.load()

        let staged = await panel.choose(launcher: "agy", model: "gemini", session: try session())
        #expect(!staged && recorder.kept == nil && recorder.segmentReads == 1 && recorder.switchRequests.isEmpty)

        let changed = await panel.confirmSwitch(session: try session())
        #expect(changed && panel.switchPick == nil && panel.switchError == nil)
        #expect(recorder.segmentReads == 2 && recorder.switchRequests.count == 1)
        #expect(recorder.switchRequests.first?.launcher == "agy" && recorder.switchRequests.first?.model == "gemini")
        #expect(recorder.switchRequests.first?.effort == nil)
        #expect(recorder.pillRefreshes == 1 && recorder.kept == nil)
        #expect(recorder.launcherRefreshes == [false])
    }

    @Test func supervisedAgyToNativeClaudeKeepsTheExistingSwitchBehavior() async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        recorder.switchState.supervisionRequired = true
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        await panel.load()
        #expect(panel.supervisionRequired)
        let agySession = try session(launcher: "agy", agent: "antigravity")

        let staged = await panel.choose(launcher: "claude", model: "claude-opus-5-5", session: agySession)
        #expect(!staged && recorder.switchRequests.isEmpty)
        let changed = await panel.confirmSwitch(session: agySession)

        #expect(changed && panel.switchError == nil)
        #expect(recorder.switchRequests.first?.launcher == "claude")
        #expect(recorder.segmentReads == 2 && recorder.pillRefreshes == 1 && recorder.kept == nil)
        #expect(recorder.launcherRefreshes == [false, true])
    }

    @Test func upfrontSupervisionPreloadBlocksIncapableTargetsAndExemptsCurrentConnection() async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        recorder.switchState.supervisionRequired = true
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        await panel.load()
        #expect(panel.supervisionRequired)

        // From Claude, incapable `agy` is blocked upfront without staging a confirmation dialog.
        let blocked = await panel.choose(launcher: "agy", model: "gemini", session: try session())
        #expect(!blocked && panel.switchPick == nil && recorder.kept == nil && recorder.switchRequests.isEmpty)

        // From `agy` itself (current active connection), picking another model on `agy` stays allowed (exempt).
        let agySession = try session(launcher: "agy", agent: "antigravity")
        let keptCurrent = await panel.choose(launcher: "agy", model: "gemini-3-flash", session: agySession)
        #expect(keptCurrent && panel.switchPick == nil && recorder.kept?.launcher == "agy" && recorder.kept?.model == "gemini-3-flash")
    }

    @Test func supervisionPrecheckAllowsManagedAgyWithExplicitCapability() async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        recorder.switchState.supervisionRequired = true
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        await panel.load()
        #expect(panel.supervisionRequired)

        let staged = await panel.choose(launcher: "managed-agy", model: "gemini", session: try session())
        #expect(!staged && panel.switchPick?.launcher == "managed-agy")

        let changed = await panel.confirmSwitch(session: try session())
        #expect(changed && panel.switchError == nil)
        #expect(recorder.switchRequests.first?.launcher == "managed-agy")
        #expect(recorder.segmentReads == 2 && recorder.pillRefreshes == 1 && recorder.kept == nil)
        #expect(recorder.launcherRefreshes == [false, true])
    }

    @Test func supervisionPrecheckBlocksAnIncapableAgyTargetBeforeTheSwitchWrite() async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        // Suppose supervision became required after panel load (or preload failed): confirmSwitch still refuses safely.
        recorder.switchState.supervisionRequired = false
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        await panel.load()
        #expect(!panel.supervisionRequired)
        _ = await panel.choose(launcher: "agy", model: "gemini", session: try session())
        recorder.switchState.supervisionRequired = true

        let changed = await panel.confirmSwitch(session: try session())

        #expect(!changed && !panel.switchUncertain && panel.switchPick != nil)
        #expect(panel.switchError == String(localized: "This connection cannot receive separate task follow-up instructions."))
        #expect(recorder.segmentReads == 2 && recorder.switchRequests.isEmpty)
        #expect(recorder.pillRefreshes == 0 && recorder.kept == nil)
        #expect(recorder.launcherRefreshes == [false, true])

        panel.cancelSwitch()
        #expect(panel.switchPick == nil && panel.switchError == nil)
        #expect(recorder.segmentReads == 2 && recorder.switchRequests.isEmpty && recorder.pillRefreshes == 0)
    }

    @Test func supervisionPrecheckAllowsAnAgyTargetWithTheExplicitCapability() async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        recorder.switchState.supervisionRequired = true
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        await panel.load()
        _ = await panel.choose(launcher: "agy-capable", model: "gemini", session: try session())

        let changed = await panel.confirmSwitch(session: try session())

        #expect(changed && panel.switchError == nil)
        #expect(recorder.switchRequests.first?.launcher == "agy-capable")
        #expect(recorder.segmentReads == 2 && recorder.pillRefreshes == 1 && recorder.kept == nil)
        #expect(recorder.launcherRefreshes == [false, true])
    }

    @Test func supervisionPrecheckReadsTheLatestTargetCapabilityBeforeTheFirstSwitch() async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        recorder.switchState.supervisionRequired = false
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        await panel.load()
        _ = await panel.choose(launcher: "agy", model: "gemini", session: try session())
        recorder.switchState.supervisionRequired = true
        recorder.launcherResponse = APIClient.LaunchersResponse(
            launchers: [Launcher(name: "agy", model: "gemini", agent: "antigravity", assistant: true,
                                 supervisionPolicy: true, source: "agy")],
            default: nil, unavailable: nil)

        let changed = await panel.confirmSwitch(session: try session())

        #expect(changed && panel.switchError == nil)
        #expect(recorder.switchRequests.first?.launcher == "agy")
        #expect(recorder.launcherRefreshes == [false, true])
        #expect(recorder.segmentReads == 2 && recorder.pillRefreshes == 1 && recorder.kept == nil)
    }

    @Test func supervisionCapabilityRefreshFailureDoesNotSubmitTheSwitch() async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        recorder.switchState.supervisionRequired = true
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        await panel.load()
        _ = await panel.choose(launcher: "agy-capable", model: "gemini", session: try session())
        recorder.launcherError = APIError(status: 502, message: "capability refresh failed")

        let changed = await panel.confirmSwitch(session: try session())

        #expect(!changed && !panel.switchUncertain && panel.switchPick != nil)
        #expect(panel.switchError == "capability refresh failed")
        #expect(recorder.launcherRefreshes == [false, true])
        #expect(recorder.segmentReads == 2 && recorder.switchRequests.isEmpty && recorder.pillRefreshes == 0)
    }

    @Test func uncertainSwitchRetryKeepsTheExactOperation() async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        recorder.modelLists["team-api"] = LauncherModels(
            agent: "codex",
            models: [AgentModel(id: "gpt-standard", name: "GPT Standard", efforts: ["low", "medium", "high"])],
            locked: nil, machine: nil
        )
        recorder.switchState.supervisionRequired = true // Native Codex remains eligible without a runtime policy capability.
        recorder.switchError = APIError(status: 502, message: "response unconfirmed", fields: ["delivered": "unknown"])
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        await panel.load()
        _ = await panel.choose(launcher: "team-api", model: "gpt-standard", session: try session())

        let first = await panel.confirmSwitch(session: try session())
        #expect(!first && panel.switchUncertain && panel.switchPick != nil)
        #expect(panel.switchError?.contains("response unconfirmed") == true)
        #expect(panel.switchError?.contains("Optional(") == false)
        #expect(recorder.kept == nil && recorder.segmentReads == 2 && recorder.switchRequests.count == 1)
        #expect(recorder.pillRefreshes == 0)
        #expect(recorder.launcherRefreshes == [false, true])
        let request = try #require(recorder.switchRequests.first)
        #expect(request.expectedEpoch == 8 && request.sourceMachineID == "box" && request.machineID == "box")
        #expect(request.launcher == "team-api" && request.model == "gpt-standard" && request.effort == "high")
        #expect(request.permissionMode == "acceptEdits")

        recorder.switchError = nil
        let second = await panel.confirmSwitch(session: try session())
        #expect(second && panel.switchPick == nil && !panel.switchUncertain)
        #expect(recorder.switchRequests == [request, request])
        #expect(recorder.segmentReads == 2 && recorder.kept == nil && recorder.pillRefreshes == 1)
        #expect(recorder.launcherRefreshes == [false, true])
    }

    @Test func aDefinitelyUndeliveredSwitchReportsTheRefusalWithoutUncertainty() async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        recorder.switchError = APIError(status: 409, message: "conversation changed", fields: ["delivered": "none"])
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        await panel.load()
        _ = await panel.choose(launcher: "team-api", model: "gpt-standard", session: try session())

        let changed = await panel.confirmSwitch(session: try session())
        #expect(!changed && !panel.switchUncertain && panel.switchError == "conversation changed")
        #expect(recorder.switchRequests.count == 1 && recorder.kept == nil)
        #expect(recorder.launcherRefreshes == [false])
        panel.cancelSwitch()
        #expect(panel.switchPick == nil && panel.switchError == nil)
    }

    @Test func switchEndpointsCarryMachineEpochAndTheExactRequestBody() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/assistant/conversations/chat/segments", json: #"{"enabled":true,"epoch":8}"#)
        hub.on("POST", "/api/v1/assistant/conversations/chat/switch", json: #"{"phase":"preparing"}"#)
        let state = try await hub.client.conversationSwitchState(machine: "box", conversation: "chat")
        let request = APIClient.ConversationSwitchRequest(
            operationID: "3fa85f64-5717-4562-b3fc-2c963f66afa6", expectedEpoch: state.epoch,
            sourceMachineID: "box", machineID: "box", launcher: "agy", model: nil, effort: nil,
            permissionMode: "acceptEdits")
        try await hub.client.switchConversation(machine: "box", conversation: "chat", request: request)

        #expect(state.enabled && state.epoch == 8)
        #expect(hub.sent("GET", "/api/v1/assistant/conversations/chat/segments").first?.query["machine_id"] == "box")
        let sent = try #require(hub.sent("POST", "/api/v1/assistant/conversations/chat/switch").first?.body)
        let body = try #require(JSONSerialization.jsonObject(with: sent) as? [String: Any])
        #expect(body["operation_id"] as? String == request.operationID)
        #expect(body["expected_epoch"] as? Int == 8 && body["source_machine_id"] as? String == "box")
        #expect(body["machine_id"] as? String == "box" && body["launcher"] as? String == "agy")
        #expect(body["permission_mode"] as? String == "acceptEdits")
    }

    @Test func agyToClaudeStagesSwitchEvenWhenMainDefaultIsClaudeAndBlocksPutModelWhenCanSwitchIsFalse() async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        recorder.launcherResponse = APIClient.LaunchersResponse(
            launchers: response.launchers,
            default: LauncherDefault(provider: "launcher.claude", model: "claude-opus-5-5", effort: "high", runtime: nil),
            unavailable: nil
        )
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        await panel.load()
        let agySession = try session(launcher: "agy", agent: "agy")

        // Tapping Claude's configured Main default model on an AGY session must stage POST /switch, never no-op or PUT /model.
        let staged = await panel.choose(launcher: "claude", model: "claude-opus-5-5", session: agySession)
        #expect(!staged)
        #expect(panel.switchPick == ModelPick(launcher: "claude", model: "claude-opus-5-5", effort: nil))
        #expect(panel.switchDestination == "Claude Code")
        #expect(recorder.kept == nil && recorder.switchRequests.isEmpty)

        let confirmed = await panel.confirmSwitch(session: agySession)
        #expect(confirmed)
        #expect(recorder.switchRequests.count == 1)
        #expect(recorder.switchRequests.first?.launcher == "claude")
        #expect(recorder.switchRequests.first?.model == "claude-opus-5-5")
        #expect(recorder.switchRequests.first?.effort == nil)
        #expect(recorder.kept == nil)

        // When canSwitch is false, choosing another known engine (agy -> claude or claude -> agy) never sends PUT /model.
        recorder.canSwitch = false
        let blockedFromAgy = await panel.choose(launcher: "claude", model: "claude-opus-5-5", session: agySession)
        #expect(!blockedFromAgy && panel.switchPick == nil && recorder.kept == nil)
        let blockedToAgy = await panel.choose(launcher: "agy", model: "gemini", session: try session())
        #expect(!blockedToAgy && panel.switchPick == nil && recorder.kept == nil)

        // When hub features arrive after init/load, choose refreshes canSwitch and stages the explicit switch cleanly.
        recorder.canSwitch = true
        let stagedAfterHello = await panel.choose(launcher: "team-api", model: "gpt-standard", session: agySession)
        #expect(!stagedAfterHello)
        #expect(panel.switchPick == ModelPick(launcher: "team-api", model: "gpt-standard", effort: nil))
        #expect(recorder.kept == nil)
    }

    @Test func agySameEngineWithAntigravityAliasUsesInPlacePickWithoutSwitch() async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        await panel.load()
        let agyNameless = try JSON.decoder.decode(Session.self, from: Data(
            #"{"machine_id":"box","session_id":"main","agent":"agy","source_kind":"runtime","source_instance_id":"agy","model":"gemini-3-pro","effort":"high"}"#.utf8))

        let kept = await panel.choose(launcher: "agy", model: "gemini-3-flash", session: agyNameless)
        #expect(kept)
        #expect(panel.switchPick == nil && recorder.switchRequests.isEmpty)
        #expect(recorder.kept == ModelPick(launcher: "agy", model: "gemini-3-flash", effort: "high"))
    }

    @Test func executionCatalogRoutesSupportSupervisedPickingSwitchingAndEffortSanitization() async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        recorder.switchState.supervisionRequired = true
        recorder.catalog = ExecutionCatalog(
            runtimes: [
                ExecutionRuntimeCapability(runtime: "claude", protocols: ["messages"], efforts: ["low", "medium", "high", "max"], managed: true),
                ExecutionRuntimeCapability(runtime: "codex", protocols: ["responses"], efforts: ["low", "medium", "high"], managed: true),
                ExecutionRuntimeCapability(runtime: "agy", protocols: ["gemini"], managed: true),
            ],
            channels: [
                ExecutionChannelSupply(
                    name: "gw", displayName: "Gateway", kind: "managed",
                    runtimes: ["claude", "codex", "agy"],
                    models: [
                        ExecutionChannelModel(canonical: "claude-sonnet-5-5", name: "Sonnet 5.5", efforts: ["low", "high"]),
                        ExecutionChannelModel(canonical: "gpt-5", name: "GPT-5", efforts: ["low", "medium", "high"]),
                    ],
                    modelPolicy: ExecutionModelPolicy(mode: "passthrough")
                )
            ],
            machines: [
                ExecutionMachineReadiness(machine: "box", online: true, known: true, runtimes: ["claude", "codex", "agy"], channels: ["gw"])
            ],
            verdicts: nil
        )
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        await panel.load()
        #expect(panel.supervisionRequired)
        #expect(panel.executionRoutes.count == 3)

        let claudeRoute = try #require(panel.executionRoutes.first { $0.runtime == "claude" })
        let codexRoute = try #require(panel.executionRoutes.first { $0.runtime == "codex" })
        let agyRoute = try #require(panel.executionRoutes.first { $0.runtime == "agy" })

        // Supervised conversation blocks passthrough AGY route upfront.
        let claudeMaxSession = try session(launcher: "claude", agent: "claude", effort: "max")
        #expect(await !panel.chooseRoute(agyRoute, model: "gemini", session: claudeMaxSession))
        #expect(panel.switchPick == nil && recorder.kept == nil)

        // Same-engine passthrough Claude route keeps pick in-place and clears unsupported "max" effort.
        #expect(await panel.chooseRoute(claudeRoute, model: "claude-sonnet-5-5", session: claudeMaxSession))
        #expect(recorder.kept == ModelPick(launcher: "", model: "claude-sonnet-5-5", effort: nil, runtime: "claude", channel: "gw"))

        // Cross-engine passthrough Codex route stages & confirms switch with runtime/channel and cleared incompatible effort.
        #expect(await !panel.chooseRoute(codexRoute, model: "gpt-5", session: claudeMaxSession))
        #expect(panel.switchPick == ModelPick(launcher: "", model: "gpt-5", effort: nil, runtime: "codex", channel: "gw"))
        #expect(await panel.confirmSwitch(session: claudeMaxSession))
        let sent = try #require(recorder.switchRequests.last)
        #expect(sent.launcher == "" && sent.runtime == "codex" && sent.channel == "gw" && sent.model == "gpt-5" && sent.effort == nil)
    }

    @Test func confirmSwitchTargetsExecutionMachineWhileKeepingLogicalSourceMachine() async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        recorder.modelLists["team-api"] = LauncherModels(
            agent: "codex",
            models: [AgentModel(id: "gpt-5", name: "GPT-5", efforts: ["low", "medium", "high"])],
            locked: nil, machine: nil
        )
        let execMachine = MachineRef(id: "node-b")
        let panel = AssistantModelPanelModel(key: key, machine: execMachine, deps: deps(recorder))
        await panel.load()
        let switchedSession = try JSON.decoder.decode(Session.self, from: Data(
            #"{"machine_id":"box","execution_machine_id":"node-b","session_id":"main","launcher":"claude","agent":"claude","model":"opus","effort":"max","permission_mode":"acceptEdits"}"#.utf8))

        // Effort "max" is unsupported by Codex `gpt-5` -> cleared; switch targets `node-b` with source `box`.
        _ = await panel.choose(launcher: "team-api", model: "gpt-5", session: switchedSession)
        #expect(panel.switchPick == ModelPick(launcher: "team-api", model: "gpt-5", effort: nil))
        #expect(await panel.confirmSwitch(session: switchedSession))
        let req = try #require(recorder.switchRequests.last)
        #expect(req.sourceMachineID == "box")
        #expect(req.machineID == "node-b")
        #expect(req.effort == nil)
    }

    @Test func supersededSegmentsPreloadCannotOverwriteNewerRefreshState() async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        var call = 0
        var resumeFirst: CheckedContinuation<APIClient.ConversationSwitchState, Never>?
        recorder.switchStateHandler = {
            call += 1
            if call == 1 {
                return await withCheckedContinuation { resumeFirst = $0 }
            }
            return APIClient.ConversationSwitchState(enabled: true, epoch: 9, supervisionRequired: false)
        }
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        let firstLoad = Task { await panel.load() }
        while resumeFirst == nil { await Task.yield() }

        // A newer refresh completes with supervisionRequired = false before the stale first preload resolves with true.
        await panel.load(refresh: true)
        #expect(!panel.supervisionRequired)

        resumeFirst?.resume(returning: APIClient.ConversationSwitchState(enabled: true, epoch: 8, supervisionRequired: true))
        await firstLoad.value
        #expect(!panel.supervisionRequired)
    }

    private func session(launcher: String = "claude", agent: String = "claude", effort: String = "high") throws -> Session {
        let json = #"{"machine_id":"box","session_id":"main","launcher":"\#(launcher)","agent":"\#(agent)","model":"opus","effort":"\#(effort)","permission_mode":"acceptEdits"}"#
        return try JSON.decoder.decode(Session.self, from: Data(json.utf8))
    }
}
