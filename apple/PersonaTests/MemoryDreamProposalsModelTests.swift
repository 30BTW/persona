import Foundation
import PersonaWire
import SwiftUI
import Testing
#if canImport(UIKit)
import UIKit
#endif
@testable import Persona

private let mdpPath = "/api/v1/assistant/memory/dreams/proposals"
private let mdpAlphaURL = "https://fake-alpha.invalid"
private let mdpBetaURL = "https://fake-beta.invalid"

private struct ProposalFixture: Equatable, Sendable {
    var id: String
    var gate: String?
    var scope: String
    var status: String
    var after: String

    init(
        id: String,
        gate: String? = nil,
        scope: String = "entity_style",
        status: String = "pending",
        after: String = "new"
    ) {
        self.id = id
        self.gate = gate
        self.scope = scope
        self.status = status
        self.after = after
    }
}

private let mdpListA: [ProposalFixture] = [
    ProposalFixture(id: "prop-a", gate: "ready"),
    ProposalFixture(id: "prop-b", gate: "stale")
]
private let mdpListAOnlyA: [ProposalFixture] = [
    ProposalFixture(id: "prop-a", gate: "ready")
]
private let mdpListB: [ProposalFixture] = [
    ProposalFixture(id: "prop-b", gate: "ready"),
    ProposalFixture(id: "prop-c")
]
private let mdpListBOnly: [ProposalFixture] = [
    ProposalFixture(id: "prop-b", gate: "stale")
]
private let mdpListGlobal: [ProposalFixture] = [
    ProposalFixture(id: "prop-global", scope: "global_boundary"),
    ProposalFixture(id: "prop-style")
]
private let mdpListGlobalChanged: [ProposalFixture] = [
    ProposalFixture(id: "prop-global", scope: "global_boundary", after: "changed"),
    ProposalFixture(id: "prop-style")
]
private let mdpListGlobalStatusChanged: [ProposalFixture] = [
    ProposalFixture(id: "prop-global", scope: "global_boundary", status: "approved"),
    ProposalFixture(id: "prop-style")
]
private let mdpListGlobalScopeChanged: [ProposalFixture] = [
    ProposalFixture(id: "prop-global", scope: "entity_style"),
    ProposalFixture(id: "prop-style")
]
private let mdpListGlobalGateChanged: [ProposalFixture] = [
    ProposalFixture(id: "prop-global", gate: "stale", scope: "global_boundary"),
    ProposalFixture(id: "prop-style")
]
private let mdpListStyleOnly: [ProposalFixture] = [
    ProposalFixture(id: "prop-style")
]
private let mdpListBlocked: [ProposalFixture] = [
    ProposalFixture(id: "prop-unknown-scope", scope: "future_scope"),
    ProposalFixture(id: "prop-approved", status: "approved"),
    ProposalFixture(id: "prop-rejected", status: "rejected"),
    ProposalFixture(id: "prop-future-status", status: "future_status"),
    ProposalFixture(id: "prop-actionable", scope: "entity_style")
]

private func mdpProposalJSON(_ fixture: ProposalFixture) -> String {
    var fields = [
        "\"id\":\"\(fixture.id)\"",
        "\"scope\":\"\(fixture.scope)\"",
        "\"status\":\"\(fixture.status)\"",
        "\"entity_key\":\"chats:team\"",
        "\"entity_label\":\"Team\"",
        "\"entity_kind\":\"chats\"",
        "\"lang\":\"en\"",
        "\"after\":\"\(fixture.after)\"",
        "\"pairs\":[{\"before\":\"a\",\"after\":\"b\"}]",
        "\"summary\":\"summary\"",
        "\"created_at\":\"2026-01-02T12:00:00Z\""
    ]
    if let gate = fixture.gate {
        fields.append("\"regression\":{\"status\":\"\(gate)\",\"pass\":2,\"fail\":0,\"unverified\":0,\"executable\":2,\"hard_block\":0,\"required_executable\":2}")
    }
    return "{" + fields.joined(separator: ",") + "}"
}

private func mdpResponseJSON(
    _ fixtures: [ProposalFixture],
    regressionCount: Int = 1,
    evidence: String? = nil
) -> String {
    let proposals = fixtures.map(mdpProposalJSON).joined(separator: ",")
    let evidencePart = evidence.map { ",\"preference_evidence\":\($0)" } ?? ""
    return "{\"proposals\":[\(proposals)],\"regression_count\":\(regressionCount)\(evidencePart)}"
}

private func mdpDecisionJSON(id: String, action: String) -> String {
    let status = action == "approve" ? "approved" : "rejected"
    let proposal = "{\"id\":\"\(id)\",\"scope\":\"entity_style\",\"status\":\"\(status)\",\"entity_key\":\"chats:team\",\"entity_label\":\"Team\",\"entity_kind\":\"chats\",\"lang\":\"en\",\"after\":\"new\",\"pairs\":[],\"summary\":\"summary\",\"created_at\":\"2026-01-02T12:00:00Z\"}"
    if action == "approve" {
        return "{\"proposal\":\(proposal),\"applied_run\":{\"id\":\"run-\(id)\",\"kind\":\"communication_style\",\"state\":\"changed\",\"started_at\":\"2026-01-02T12:00:00Z\"}}"
    }
    return "{\"proposal\":\(proposal)}"
}

private func mdpDecodeProposals(_ fixtures: [ProposalFixture]) throws -> [MemoryDreamProposal] {
    let data = Data(mdpResponseJSON(fixtures).utf8)
    return try JSONDecoder().decode(MemoryDreamProposalsResponse.self, from: data).proposals
}

private func mdpAPIError(status: Int, code: String? = nil) -> APIError {
    var fields: [String: String] = [:]
    if let code { fields["code"] = code }
    return APIError(status: status, message: "error", fields: fields)
}

private final class ProposalCallbackRecorder: @unchecked Sendable {
    private let lock = NSLock()
    private var runs: [String] = []
    private var changes = 0

    func recordRun(_ id: String) { lock.withLock { runs.append(id) } }
    func recordMemoryChange() { lock.withLock { changes += 1 } }
    var approvedRunIDs: [String] { lock.withLock { runs } }
    var memoryChanges: Int { lock.withLock { changes } }
}

private extension FakeHub {
    func sentCount(_ method: String, path: String) -> Int {
        sent(method, path).count
    }
}

private final class ManualProposalsHub: @unchecked Sendable {
    struct Pending {
        let id: Int
        let method: String
        let path: String
        let continuation: CheckedContinuation<Data, Error>
    }

    let url: URL
    private let lock = NSLock()
    private var nextID: Int
    private var pendingStorage: [Pending] = []
    private var requestStorage: [(id: Int, method: String, path: String)] = []

    init(url: String, firstID: Int = 1) {
        self.url = URL(string: url)!
        self.nextID = firstID
    }

    var client: APIClient {
        var c = APIClient(config: ServerConfig(url: url, token: "t"))
        c.transport = { [self] req in try await self.enqueue(req) }
        return c
    }

    var pending: [Pending] { lock.withLock { pendingStorage } }

    func sentCount(_ method: String, path: String) -> Int {
        lock.withLock { requestStorage.filter { $0.method == method && $0.path == path }.count }
    }

    func methodCount(_ method: String) -> Int {
        lock.withLock { requestStorage.filter { $0.method == method }.count }
    }

    func complete(_ id: Int, json: String) {
        complete(id, result: .success(Data(json.utf8)))
    }

    func complete(_ id: Int, error: Error) {
        complete(id, result: .failure(error))
    }

    private func complete(_ id: Int, result: Result<Data, Error>) {
        let removed = lock.withLock { () -> Pending? in
            guard let index = pendingStorage.firstIndex(where: { $0.id == id }) else { return nil }
            return pendingStorage.remove(at: index)
        }
        guard let removed else { return }
        switch result {
        case .success(let data):
            removed.continuation.resume(returning: data)
        case .failure(let error):
            removed.continuation.resume(throwing: error)
        }
    }

    private func enqueue(_ req: LocalRequest) async throws -> Data {
        let id = lock.withLock { () -> Int in
            let id = nextID
            nextID += 1
            requestStorage.append((id: id, method: req.method, path: req.path))
            return id
        }
        return try await withCheckedThrowingContinuation { continuation in
            lock.withLock {
                pendingStorage.append(Pending(id: id, method: req.method, path: req.path, continuation: continuation))
            }
        }
    }
}

@MainActor private final class ProposalsCompletionFlag {
    var isDone = false
}

@MainActor private func startProposalsTask(
    _ body: @escaping @MainActor () async -> Void
) -> (Task<Void, Never>, ProposalsCompletionFlag) {
    let flag = ProposalsCompletionFlag()
    let task = Task { @MainActor in
        await body()
        flag.isDone = true
    }
    return (task, flag)
}

@MainActor private func pumpProposals(
    _ condition: @escaping @MainActor () -> Bool,
    limit: Int = 1500
) async -> Bool {
    for _ in 0 ..< limit {
        if condition() { return true }
        await Task.yield()
    }
    return condition()
}

@MainActor private func waitForProposalsFlag(
    _ flag: ProposalsCompletionFlag,
    limit: Int = 1500
) async -> Bool {
    await pumpProposals({ flag.isDone }, limit: limit)
}

@MainActor private func waitForNewProposalsPending(
    _ hub: ManualProposalsHub,
    method: String,
    path: String,
    excluding: Set<Int>,
    stopFlag: ProposalsCompletionFlag? = nil,
    limit: Int = 1500
) async -> ManualProposalsHub.Pending? {
    let condition: @MainActor () -> Bool = {
        if hub.pending.contains(where: { $0.method == method && $0.path == path && !excluding.contains($0.id) }) {
            return true
        }
        if let stopFlag, stopFlag.isDone { return true }
        return false
    }
    _ = await pumpProposals(condition, limit: limit)
    return hub.pending.first { $0.method == method && $0.path == path && !excluding.contains($0.id) }
}

@MainActor private func makeProposalsModel(
    _ hub: ManualProposalsHub,
    policy: MemoryDreamProposalsPolicy = MemoryDreamProposalsPolicy()
) -> MemoryDreamProposalsModel {
    MemoryDreamProposalsModel(
        deps: AssistantDeps(api: { hub.client }, report: { _ in }, toast: { _ in }, open: { _ in }),
        policy: policy
    )
}

@MainActor private func makeProposalsModel(
    _ hub: FakeHub,
    policy: MemoryDreamProposalsPolicy = MemoryDreamProposalsPolicy()
) -> MemoryDreamProposalsModel {
    MemoryDreamProposalsModel(
        deps: AssistantDeps(api: { hub.client }, report: { _ in }, toast: { _ in }, open: { _ in }),
        policy: policy
    )
}

private enum ProposalsLoadOutcome {
    case success([ProposalFixture], regressionCount: Int)
    case failure(Int?)
}

private enum ProposalsDecisionOutcome {
    case success
    case status(Int, String?)
}

private enum ProposalsExpectedLoad {
    case none
    case request
    case coalesced
}

private enum ProposalsDecisionStart {
    case blocked
    case request(hadRegression: Bool, cancelledActiveLoad: Bool)
}

private struct OracleProposal: Equatable, Sendable {
    let id: String
    let scope: String
    let status: String
    let gate: String?
    let after: String

    init(_ fixture: ProposalFixture) {
        id = fixture.id
        scope = fixture.scope
        status = fixture.status
        gate = fixture.gate
        after = fixture.after
    }

    init(id: String, scope: String, status: String, gate: String?, after: String) {
        self.id = id
        self.scope = scope
        self.status = status
        self.gate = gate
        self.after = after
    }

    var actionable: Bool {
        (scope == "entity_style" || scope == "global_boundary") && status == "pending"
    }
}

private struct OracleConfirmation: Equatable, Sendable {
    let scopeEpoch: Int
    let listRevision: Int
    let proposal: OracleProposal
}

private struct OracleDecisionError: Equatable, Sendable {
    let epoch: Int
    let error: MemoryDreamProposalDecisionError
}

@MainActor private final class ProposalsOracle {
    var scope: String
    var proposals: [OracleProposal] = []
    var regressionCount = 0
    var loaded = false
    var loading = false
    var unavailable = false
    var listReadOnly = false
    var decisionReadOnly = false
    var readOnly: Bool { listReadOnly || decisionReadOnly }
    var failed = false
    var deciding: Set<String> = []
    var decisionErrors: [String: OracleDecisionError] = [:]
    var pendingConfirmation: OracleConfirmation?
    var lastAppliedRun: String?
    var approvedRunIDs: [String] = []
    var memoryChangedCount = 0
    var mounted = true
    var tabActive = true
    var sceneActive = true
    var pending = false
    var everVisible = false
    var activeLoad = false
    var trailingQueued = false
    var expectedGETs = 0
    var expectedPOSTs = 0
    var scopeEpoch = 0
    var listRevision = 0

    init() {
        self.scope = ""
    }

    var isVisible: Bool { mounted && tabActive && sceneActive }

    func proposal(_ id: String) -> OracleProposal? {
        proposals.first { $0.id == id }
    }

    func switchScope(to newScope: String) -> Bool {
        guard scope != newScope else { return false }
        scope = newScope
        scopeEpoch += 1
        listRevision += 1
        proposals = []
        regressionCount = 0
        loaded = false
        loading = false
        unavailable = false
        listReadOnly = false
        decisionReadOnly = false
        failed = false
        deciding = []
        decisionErrors = [:]
        pendingConfirmation = nil
        lastAppliedRun = nil
        pending = false
        activeLoad = false
        trailingQueued = false
        return true
    }

    func updateVisibility(
        mounted: Bool? = nil,
        tabActive: Bool? = nil,
        sceneActive: Bool? = nil,
        scope newScope: String
    ) -> (load: ProposalsExpectedLoad, scopeChanged: Bool) {
        let scopeChanged = switchScope(to: newScope)
        let wasVisible = isVisible
        let wasEverVisible = everVisible
        if let mounted { self.mounted = mounted }
        if let tabActive { self.tabActive = tabActive }
        if let sceneActive { self.sceneActive = sceneActive }
        let nowVisible = isVisible
        if nowVisible { everVisible = true }
        let becameVisible = nowVisible && !wasVisible
        var catchUp = false
        if becameVisible && pending {
            pending = false
            catchUp = true
        }
        guard nowVisible else { return (.none, scopeChanged) }
        if catchUp || (becameVisible && (wasEverVisible || !loaded)) || (!loaded && !loading && !failed) {
            return (expectedLoad(), scopeChanged)
        }
        return (.none, scopeChanged)
    }

    func startLoad(scope newScope: String) -> (load: ProposalsExpectedLoad, scopeChanged: Bool) {
        let scopeChanged = switchScope(to: newScope)
        return (expectedLoad(), scopeChanged)
    }

    func expectedLoad() -> ProposalsExpectedLoad {
        if !isVisible {
            pending = true
            return .none
        }
        if unavailable { return .none }
        if activeLoad {
            trailingQueued = true
            return .coalesced
        }
        activeLoad = true
        loading = true
        failed = false
        expectedGETs += 1
        return .request
    }

    private func consumeTrailingIfNeeded() -> ProposalsExpectedLoad {
        guard trailingQueued else { return .none }
        trailingQueued = false
        if !isVisible {
            pending = true
            return .none
        }
        if unavailable { return .none }
        activeLoad = true
        loading = true
        failed = false
        expectedGETs += 1
        return .request
    }

    func setProposalSnapshots(_ newProposals: [OracleProposal]) {
        if proposals != newProposals { listRevision += 1 }
        proposals = newProposals
        let ids = Set(newProposals.map(\.id))
        decisionErrors = decisionErrors.filter { ids.contains($0.key) && $0.value.epoch == scopeEpoch }
        if let confirmation = pendingConfirmation {
            let current = newProposals.first { $0.id == confirmation.proposal.id }
            let matches = current.map {
                confirmation.scopeEpoch == scopeEpoch
                    && confirmation.listRevision == listRevision
                    && confirmation.proposal == $0
                    && $0.scope == "global_boundary"
                    && $0.status == "pending"
            } ?? false
            if !matches { pendingConfirmation = nil }
        }
    }

    func setProposals(_ fixtures: [ProposalFixture]) {
        setProposalSnapshots(fixtures.map(OracleProposal.init))
    }

    func completeLoad(_ outcome: ProposalsLoadOutcome) -> ProposalsExpectedLoad {
        activeLoad = false
        loading = false
        switch outcome {
        case .success(let fixtures, let count):
            setProposals(fixtures)
            regressionCount = count
            loaded = true
            unavailable = false
            listReadOnly = false
            failed = false
        case .failure(let status):
            if status == 404 || status == 405 {
                unavailable = true
                failed = false
                setProposals([])
                regressionCount = 0
                loaded = false
            } else if status == 403 {
                listReadOnly = true
                unavailable = true
                failed = false
                setProposals([])
                regressionCount = 0
                loaded = false
            } else {
                failed = true
            }
        }
        return consumeTrailingIfNeeded()
    }

    @discardableResult
    func requestGlobalConfirmation(id: String) -> Bool {
        guard isValidProposalID(id),
              let proposal = proposal(id),
              proposal.scope == "global_boundary",
              proposal.actionable,
              proposal.gate == nil || proposal.gate == "ready" else {
            pendingConfirmation = nil
            return false
        }
        pendingConfirmation = OracleConfirmation(
            scopeEpoch: scopeEpoch,
            listRevision: listRevision,
            proposal: proposal
        )
        return true
    }

    func cancelGlobalConfirmation() {
        pendingConfirmation = nil
    }

    func beginDecision(id: String, action: String) -> ProposalsDecisionStart {
        guard isValidProposalID(id) else { return .blocked }
        if readOnly { return .blocked }
        guard let proposal = proposal(id) else { return .blocked }
        guard proposal.actionable else { return .blocked }
        if action == "approve", let gate = proposal.gate, gate != "ready" { return .blocked }
        if proposal.scope == "global_boundary" && action == "approve" {
            guard let confirmation = pendingConfirmation,
                  confirmation.scopeEpoch == scopeEpoch,
                  confirmation.listRevision == listRevision,
                  confirmation.proposal == proposal,
                  proposal.status == "pending" else {
                pendingConfirmation = nil
                return .blocked
            }
        }
        if deciding.contains(id) { return .blocked }
        if pendingConfirmation?.proposal.id == id {
            pendingConfirmation = nil
        }
        deciding.insert(id)
        decisionErrors[id] = nil
        lastAppliedRun = nil
        var cancelledActiveLoad = false
        if activeLoad {
            activeLoad = false
            loading = false
            trailingQueued = false
            cancelledActiveLoad = true
        }
        expectedPOSTs += 1
        return .request(hadRegression: proposal.gate != nil, cancelledActiveLoad: cancelledActiveLoad)
    }

    func completeDecision(
        id: String,
        action: String,
        hadRegression: Bool,
        outcome: ProposalsDecisionOutcome
    ) -> ProposalsExpectedLoad {
        deciding.remove(id)
        switch outcome {
        case .success:
            var remaining = proposals
            remaining.removeAll { $0.id == id }
            setProposalSnapshots(remaining)
            decisionErrors[id] = nil
            if action == "approve" {
                let runID = "run-\(id)"
                lastAppliedRun = runID
                approvedRunIDs.append(runID)
                memoryChangedCount += 1
            }
        case .status(let status, let code):
            let mapped: MemoryDreamProposalDecisionError
            if status == 422 {
                mapped = .denied
            } else if status == 403 {
                decisionReadOnly = true
                mapped = .forbidden
            } else if status == 409 {
                mapped = (code == "gate_conflict" || (code != "conflict" && hadRegression))
                    ? .gateConflict
                    : .conflict
            } else {
                mapped = .failed
            }
            decisionErrors[id] = OracleDecisionError(epoch: scopeEpoch, error: mapped)
        }
        return expectedLoad()
    }

    private func isValidProposalID(_ raw: String) -> Bool {
        guard !raw.isEmpty, raw.count <= 128 else { return false }
        return raw.range(of: #"^[A-Za-z0-9][A-Za-z0-9._:-]*$"#, options: .regularExpression) != nil
    }
}

@MainActor private final class ProposalsDeskDriver {
    private struct PendingLoad {
        let hub: ManualProposalsHub
        let requestID: Int
        let task: Task<Void, Never>
        let flag: ProposalsCompletionFlag
        var stale: Bool
    }

    private struct PendingDecision {
        let hub: ManualProposalsHub
        let requestID: Int
        let task: Task<Void, Never>
        let flag: ProposalsCompletionFlag
        let id: String
        let action: String
        let hadRegression: Bool
        var stale: Bool
    }

    let model: MemoryDreamProposalsModel
    let oracle: ProposalsOracle
    let hubA: ManualProposalsHub
    let hubB: ManualProposalsHub
    let recorder: ProposalCallbackRecorder
    private(set) var violations: [String] = []
    private var step = 0
    private var pendingLoads: [PendingLoad] = []
    private var pendingDecisions: [PendingDecision] = []

    init(policy: MemoryDreamProposalsPolicy) {
        let hubA = ManualProposalsHub(url: mdpAlphaURL, firstID: 1000)
        let hubB = ManualProposalsHub(url: mdpBetaURL, firstID: 5000)
        let recorder = ProposalCallbackRecorder()
        let model = MemoryDreamProposalsModel(
            deps: AssistantDeps(api: { nil }, report: { _ in }, toast: { _ in }, open: { _ in }),
            policy: policy
        )
        model.onApprovedRun = { run in recorder.recordRun(run.id.rawValue) }
        model.onMemoryChanged = { recorder.recordMemoryChange() }
        self.hubA = hubA
        self.hubB = hubB
        self.recorder = recorder
        self.model = model
        self.oracle = ProposalsOracle()
    }

    private func hub(for scope: String) -> ManualProposalsHub {
        scope == "alpha" ? hubA : hubB
    }

    private func modelScope(for scope: String) -> MemoryDreamProposalsScope {
        scope == "alpha"
            ? MemoryDreamProposalsScope(hub: "alpha", assistant: 1)
            : MemoryDreamProposalsScope(hub: "beta", assistant: 2)
    }

    private func encodedID(_ raw: String) -> String {
        raw.addingPercentEncoding(withAllowedCharacters: CharacterSet(charactersIn: "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-._~")) ?? raw
    }

    private func fail(_ message: String) {
        violations.append("step \(step): \(message)")
    }

    private func snapshot(_ proposal: MemoryDreamProposal) -> OracleProposal {
        OracleProposal(
            id: proposal.id.rawValue,
            scope: proposal.scope.rawValue,
            status: proposal.status.rawValue,
            gate: proposal.regression?.status.rawValue,
            after: proposal.after
        )
    }

    private func compare(_ label: String) {
        guard violations.isEmpty else { return }
        var diffs: [String] = []
        let modelSnapshots = model.proposals.map(snapshot)
        if modelSnapshots != oracle.proposals {
            let modelIDs = modelSnapshots.map(\.id)
            let oracleIDs = oracle.proposals.map(\.id)
            diffs.append("proposals \(modelIDs) != \(oracleIDs)")
            if modelIDs == oracleIDs {
                diffs.append("proposal snapshots differ")
            }
        }
        if model.regressionCount != oracle.regressionCount {
            diffs.append("regressionCount \(model.regressionCount) != \(oracle.regressionCount)")
        }
        if model.preferenceEvidence != nil {
            diffs.append("unexpected preferenceEvidence")
        }
        if model.loaded != oracle.loaded {
            diffs.append("loaded \(model.loaded) != \(oracle.loaded)")
        }
        if model.loading != oracle.loading {
            diffs.append("loading \(model.loading) != \(oracle.loading)")
        }
        if model.unavailable != oracle.unavailable {
            diffs.append("unavailable \(model.unavailable) != \(oracle.unavailable)")
        }
        if model.listReadOnly != oracle.listReadOnly {
            diffs.append("listReadOnly \(model.listReadOnly) != \(oracle.listReadOnly)")
        }
        if model.decisionReadOnly != oracle.decisionReadOnly {
            diffs.append("decisionReadOnly \(model.decisionReadOnly) != \(oracle.decisionReadOnly)")
        }
        if model.readOnly != oracle.readOnly {
            diffs.append("readOnly \(model.readOnly) != \(oracle.readOnly)")
        }
        if model.failed != oracle.failed {
            diffs.append("failed \(model.failed) != \(oracle.failed)")
        }
        if model.listRevision != oracle.listRevision {
            diffs.append("listRevision \(model.listRevision) != \(oracle.listRevision)")
        }
        let modelDeciding = model.deciding.map { $0.rawValue }.sorted()
        let oracleDeciding = oracle.deciding.sorted()
        if modelDeciding != oracleDeciding {
            diffs.append("deciding \(modelDeciding) != \(oracleDeciding)")
        }
        let modelErrorIDs = Set(model.decisionErrors.keys.map(\.rawValue))
        let oracleErrorIDs = Set(oracle.decisionErrors.keys)
        if modelErrorIDs != oracleErrorIDs {
            diffs.append("decisionErrorIDs \(modelErrorIDs.sorted()) != \(oracleErrorIDs.sorted())")
        } else {
            for (id, expected) in oracle.decisionErrors {
                if let actual = model.decisionErrors[MemoryDreamProposalID(id)],
                   actual.epoch != expected.epoch || actual.error != expected.error {
                    diffs.append("decisionError \(id) \(actual.epoch)/\(actual.error) != \(expected.epoch)/\(expected.error)")
                }
            }
        }
        switch (model.pendingConfirmation, oracle.pendingConfirmation) {
        case (nil, nil):
            break
        case let (actual?, expected?):
            if actual.scopeEpoch != expected.scopeEpoch
                || actual.listRevision != expected.listRevision
                || snapshot(actual.proposal) != expected.proposal {
                diffs.append("pendingConfirmation \(actual.scopeEpoch)/\(actual.listRevision)/\(snapshot(actual.proposal)) != \(expected.scopeEpoch)/\(expected.listRevision)/\(expected.proposal)")
            }
        case (let actual?, nil):
            diffs.append("unexpected pendingConfirmation \(actual.scopeEpoch)/\(actual.listRevision)/\(snapshot(actual.proposal))")
        case (nil, let expected?):
            diffs.append("missing pendingConfirmation \(expected.scopeEpoch)/\(expected.listRevision)/\(expected.proposal)")
        }
        if model.lastAppliedRun?.id.rawValue != oracle.lastAppliedRun {
            diffs.append("lastAppliedRun \(String(describing: model.lastAppliedRun?.id.rawValue)) != \(String(describing: oracle.lastAppliedRun))")
        }
        if recorder.approvedRunIDs != oracle.approvedRunIDs {
            diffs.append("approvedRunIDs \(recorder.approvedRunIDs) != \(oracle.approvedRunIDs)")
        }
        if recorder.memoryChanges != oracle.memoryChangedCount {
            diffs.append("memoryChanges \(recorder.memoryChanges) != \(oracle.memoryChangedCount)")
        }
        let actualGETs = hubA.methodCount("GET") + hubB.methodCount("GET")
        if actualGETs != oracle.expectedGETs {
            diffs.append("GETs \(actualGETs) != \(oracle.expectedGETs)")
        }
        let actualPOSTs = hubA.methodCount("POST") + hubB.methodCount("POST")
        if actualPOSTs != oracle.expectedPOSTs {
            diffs.append("POSTs \(actualPOSTs) != \(oracle.expectedPOSTs)")
        }
        if !diffs.isEmpty {
            fail("\(label): " + diffs.joined(separator: "; "))
        }
    }

    private func markActiveLoadsStale() {
        for index in pendingLoads.indices where !pendingLoads[index].stale {
            pendingLoads[index].stale = true
        }
    }

    private func markAllLoadsStale() {
        for index in pendingLoads.indices {
            pendingLoads[index].stale = true
        }
    }

    private func markAllDecisionsStale() {
        for index in pendingDecisions.indices {
            pendingDecisions[index].stale = true
        }
    }

    private func pendingIDs(_ hub: ManualProposalsHub) -> Set<Int> {
        Set(hub.pending.map(\.id))
    }

    private func completeLoadRequest(
        _ hub: ManualProposalsHub,
        id: Int,
        outcome: ProposalsLoadOutcome
    ) {
        switch outcome {
        case .success(let fixtures, let count):
            hub.complete(id, json: mdpResponseJSON(fixtures, regressionCount: count))
        case .failure(let status):
            if let status {
                hub.complete(id, error: mdpAPIError(status: status))
            } else {
                hub.complete(id, error: URLError(.notConnectedToInternet))
            }
        }
    }

    private func completeDecisionRequest(
        _ hub: ManualProposalsHub,
        id: Int,
        proposalID: String,
        action: String,
        outcome: ProposalsDecisionOutcome
    ) {
        switch outcome {
        case .success:
            hub.complete(id, json: mdpDecisionJSON(id: proposalID, action: action))
        case .status(let status, let code):
            hub.complete(id, error: mdpAPIError(status: status, code: code))
        }
    }

    private func failUnexpected(
        _ hub: ManualProposalsHub,
        beforePending: Set<Int>,
        label: String,
        flag: ProposalsCompletionFlag
    ) async {
        let settled = await pumpProposals({
            flag.isDone || hub.pending.contains { !beforePending.contains($0.id) }
        })
        if !settled { fail("\(label) did not settle") }
        if let unexpected = hub.pending.first(where: { !beforePending.contains($0.id) }) {
            fail("\(label) sent unexpected \(unexpected.method) \(unexpected.path)")
            hub.complete(unexpected.id, error: mdpAPIError(status: 500))
            _ = await pumpProposals({ flag.isDone }, limit: 300)
        }
    }

    func visibilityOperation(
        mounted: Bool? = nil,
        tabActive: Bool? = nil,
        sceneActive: Bool? = nil,
        scope: String
    ) async {
        guard violations.isEmpty else { return }
        step += 1
        let outcome = oracle.updateVisibility(
            mounted: mounted,
            tabActive: tabActive,
            sceneActive: sceneActive,
            scope: scope
        )
        if outcome.scopeChanged {
            markAllLoadsStale()
            markAllDecisionsStale()
        }
        let hub = hub(for: scope)
        let beforePending = pendingIDs(hub)
        let (task, flag) = startProposalsTask {
            await self.model.updateVisibility(
                mounted: mounted,
                tabActive: tabActive,
                sceneActive: sceneActive,
                scope: self.modelScope(for: scope),
                api: hub.client
            )
        }
        switch outcome.load {
        case .request:
            if let pending = await waitForNewProposalsPending(
                hub,
                method: "GET",
                path: mdpPath,
                excluding: beforePending,
                stopFlag: flag
            ) {
                pendingLoads.append(PendingLoad(
                    hub: hub,
                    requestID: pending.id,
                    task: task,
                    flag: flag,
                    stale: false
                ))
            } else if flag.isDone {
                fail("expected GET from visibility was not sent")
            } else {
                fail("visibility GET did not settle")
            }
        case .none:
            await failUnexpected(hub, beforePending: beforePending, label: "visibility no-load", flag: flag)
        case .coalesced:
            await failUnexpected(hub, beforePending: beforePending, label: "visibility coalesced", flag: flag)
        }
        compare("visibility \(scope)")
    }

    func startLoadOperation(scope: String) async {
        guard violations.isEmpty else { return }
        step += 1
        let outcome = oracle.startLoad(scope: scope)
        if outcome.scopeChanged {
            markAllLoadsStale()
            markAllDecisionsStale()
        }
        let hub = hub(for: scope)
        let beforePending = pendingIDs(hub)
        let (task, flag) = startProposalsTask {
            await self.model.load(scope: self.modelScope(for: scope), api: hub.client)
        }
        switch outcome.load {
        case .request:
            if let pending = await waitForNewProposalsPending(
                hub,
                method: "GET",
                path: mdpPath,
                excluding: beforePending,
                stopFlag: flag
            ) {
                pendingLoads.append(PendingLoad(
                    hub: hub,
                    requestID: pending.id,
                    task: task,
                    flag: flag,
                    stale: false
                ))
            } else if flag.isDone {
                fail("expected GET from load was not sent")
            } else {
                fail("load GET did not settle")
            }
        case .none:
            await failUnexpected(hub, beforePending: beforePending, label: "load no-request", flag: flag)
        case .coalesced:
            await failUnexpected(hub, beforePending: beforePending, label: "coalesced load", flag: flag)
        }
        compare("load \(scope)")
    }

    func completeLoadOperation(index: Int, outcome: ProposalsLoadOutcome) async {
        guard violations.isEmpty, pendingLoads.indices.contains(index) else { return }
        step += 1
        let entry = pendingLoads.remove(at: index)
        guard entry.hub.pending.contains(where: { $0.id == entry.requestID }) else {
            fail("missing pending load request \(entry.requestID)")
            return
        }
        let beforePending = pendingIDs(entry.hub)
        let expectedNext: ProposalsExpectedLoad
        if entry.stale {
            expectedNext = .none
        } else {
            expectedNext = oracle.completeLoad(outcome)
        }
        completeLoadRequest(entry.hub, id: entry.requestID, outcome: outcome)
        switch expectedNext {
        case .request:
            if let pending = await waitForNewProposalsPending(
                entry.hub,
                method: "GET",
                path: mdpPath,
                excluding: beforePending,
                stopFlag: entry.flag
            ) {
                pendingLoads.append(PendingLoad(
                    hub: entry.hub,
                    requestID: pending.id,
                    task: entry.task,
                    flag: entry.flag,
                    stale: false
                ))
            } else if entry.flag.isDone {
                fail("expected trailing GET was not sent")
            } else {
                fail("trailing GET did not settle")
            }
        case .none:
            let settled = await pumpProposals({
                entry.flag.isDone || entry.hub.pending.contains { !beforePending.contains($0.id) }
            })
            if !settled { fail("load completion did not settle") }
            if let unexpected = entry.hub.pending.first(where: { !beforePending.contains($0.id) }) {
                fail("load completion sent unexpected \(unexpected.method) \(unexpected.path)")
                entry.hub.complete(unexpected.id, error: mdpAPIError(status: 500))
                _ = await pumpProposals({ entry.flag.isDone }, limit: 300)
            }
        case .coalesced:
            fail("load completion hit coalesced request")
            _ = await pumpProposals({ entry.flag.isDone }, limit: 300)
        }
        compare(entry.stale ? "stale load completion" : "load completion")
    }

    func requestGlobalConfirmationOperation(id: String) async {
        guard violations.isEmpty else { return }
        step += 1
        let expected = oracle.requestGlobalConfirmation(id: id)
        let actual = model.requestGlobalConfirmation(for: MemoryDreamProposalID(id))
        if actual != expected {
            fail("request confirmation \(id) returned \(actual) != \(expected)")
        }
        compare("request confirmation \(id)")
    }

    func cancelGlobalConfirmationOperation() async {
        guard violations.isEmpty else { return }
        step += 1
        oracle.cancelGlobalConfirmation()
        model.cancelGlobalConfirmation()
        compare("cancel confirmation")
    }

    func beginDecisionOperation(id: String, action: String) async {
        guard violations.isEmpty else { return }
        step += 1
        let usesConfirm = action == "approve" && oracle.pendingConfirmation?.proposal.id == id
        let start = oracle.beginDecision(id: id, action: action)
        let hub = hub(for: oracle.scope)
        let beforePending = pendingIDs(hub)
        let (task, flag) = startProposalsTask {
            if usesConfirm {
                await self.model.confirmPendingGlobalApproval()
            } else {
                await self.model.decide(
                    MemoryDreamProposalID(id),
                    action: action == "approve" ? .approve : .reject
                )
            }
        }
        switch start {
        case .blocked:
            await failUnexpected(hub, beforePending: beforePending, label: "blocked decide \(id) \(action)", flag: flag)
            compare("blocked decide \(id) \(action)")
        case .request(let hadRegression, let cancelledActiveLoad):
            if cancelledActiveLoad { markActiveLoadsStale() }
            let path = "\(mdpPath)/\(encodedID(id))/\(action)"
            if let pending = await waitForNewProposalsPending(
                hub,
                method: "POST",
                path: path,
                excluding: beforePending,
                stopFlag: flag
            ) {
                pendingDecisions.append(PendingDecision(
                    hub: hub,
                    requestID: pending.id,
                    task: task,
                    flag: flag,
                    id: id,
                    action: action,
                    hadRegression: hadRegression,
                    stale: false
                ))
            } else if flag.isDone {
                fail("expected POST \(id) \(action) was not sent")
            } else {
                fail("POST \(id) \(action) did not settle")
            }
            compare("begin decide \(id) \(action)")
        }
    }

    func completeDecisionOperation(index: Int, outcome: ProposalsDecisionOutcome) async {
        guard violations.isEmpty, pendingDecisions.indices.contains(index) else { return }
        step += 1
        let decision = pendingDecisions.remove(at: index)
        let hub = decision.hub
        let beforePending = pendingIDs(hub)
        guard hub.pending.contains(where: { $0.id == decision.requestID }) else {
            fail("missing pending decision request \(decision.requestID)")
            return
        }
        if decision.stale {
            completeDecisionRequest(
                hub,
                id: decision.requestID,
                proposalID: decision.id,
                action: decision.action,
                outcome: outcome
            )
            await failUnexpected(
                hub,
                beforePending: beforePending,
                label: "stale decision completion",
                flag: decision.flag
            )
            compare("stale decision completion \(decision.id) \(decision.action)")
            return
        }
        let expectedReload = oracle.completeDecision(
            id: decision.id,
            action: decision.action,
            hadRegression: decision.hadRegression,
            outcome: outcome
        )
        completeDecisionRequest(
            hub,
            id: decision.requestID,
            proposalID: decision.id,
            action: decision.action,
            outcome: outcome
        )
        switch expectedReload {
        case .request:
            if let pending = await waitForNewProposalsPending(
                hub,
                method: "GET",
                path: mdpPath,
                excluding: beforePending,
                stopFlag: decision.flag
            ) {
                pendingLoads.append(PendingLoad(
                    hub: hub,
                    requestID: pending.id,
                    task: decision.task,
                    flag: decision.flag,
                    stale: false
                ))
            } else if decision.flag.isDone {
                fail("expected reload GET was not sent")
            } else {
                fail("reload GET did not settle")
            }
        case .none:
            let settled = await pumpProposals({
                decision.flag.isDone || hub.pending.contains { !beforePending.contains($0.id) }
            })
            if !settled { fail("decision completion did not settle") }
            if let unexpected = hub.pending.first(where: { !beforePending.contains($0.id) }) {
                fail("decision sent unexpected \(unexpected.method) \(unexpected.path)")
                hub.complete(unexpected.id, error: mdpAPIError(status: 500))
                _ = await pumpProposals({ decision.flag.isDone }, limit: 300)
            }
        case .coalesced:
            let settled = await pumpProposals({
                decision.flag.isDone || hub.pending.contains { !beforePending.contains($0.id) }
            })
            if !settled { fail("coalesced decision reload did not settle") }
            if let unexpected = hub.pending.first(where: { !beforePending.contains($0.id) }) {
                fail("coalesced decision sent unexpected \(unexpected.method) \(unexpected.path)")
                hub.complete(unexpected.id, error: mdpAPIError(status: 500))
                _ = await pumpProposals({ decision.flag.isDone }, limit: 300)
            }
        }
        compare("complete decision \(decision.id) \(decision.action)")
    }

    func doubleTapPendingDecision() async {
        guard violations.isEmpty,
              let decision = pendingDecisions.first(where: { !$0.stale }) else { return }
        step += 1
        let start = oracle.beginDecision(id: decision.id, action: decision.action)
        guard case .blocked = start else {
            fail("oracle expected double tap to be blocked")
            return
        }
        let hub = decision.hub
        let beforePending = pendingIDs(hub)
        let usesConfirm = decision.action == "approve" && oracle.pendingConfirmation?.proposal.id == decision.id
        let (task, flag) = startProposalsTask {
            if usesConfirm {
                await self.model.confirmPendingGlobalApproval()
            } else {
                await self.model.decide(
                    MemoryDreamProposalID(decision.id),
                    action: decision.action == "approve" ? .approve : .reject
                )
            }
        }
        let settled = await pumpProposals({
            flag.isDone || hub.pending.contains { !beforePending.contains($0.id) }
        })
        if !settled { fail("double tap did not settle") }
        if let unexpected = hub.pending.first(where: { !beforePending.contains($0.id) }) {
            fail("double tap sent unexpected \(unexpected.method) \(unexpected.path)")
            hub.complete(unexpected.id, error: mdpAPIError(status: 500))
            _ = await pumpProposals({ flag.isDone }, limit: 300)
        }
        _ = task
        compare("double tap \(decision.id)")
    }

    func toggleVisibility(field: Int) async {
        switch field {
        case 0:
            await visibilityOperation(mounted: !oracle.mounted, scope: oracle.scope)
        case 1:
            await visibilityOperation(tabActive: !oracle.tabActive, scope: oracle.scope)
        default:
            await visibilityOperation(sceneActive: !oracle.sceneActive, scope: oracle.scope)
        }
    }

    func runCoverage() async {
        await visibilityOperation(mounted: true, tabActive: true, sceneActive: true, scope: "alpha")
        guard violations.isEmpty else { return }
        await completeLoadOperation(index: 0, outcome: .success(mdpListA, regressionCount: 2))
        guard violations.isEmpty else { return }

        // Two concurrent decisions: A fails while B stays in flight, B's completion coalesces its reload into A's trailing read.
        await beginDecisionOperation(id: "prop-a", action: "approve")
        guard violations.isEmpty else { return }
        await doubleTapPendingDecision()
        guard violations.isEmpty else { return }
        await beginDecisionOperation(id: "prop-b", action: "reject")
        guard violations.isEmpty else { return }
        await completeDecisionOperation(index: 0, outcome: .status(409, "gate_conflict"))
        guard violations.isEmpty else { return }
        await completeDecisionOperation(index: 0, outcome: .success)
        guard violations.isEmpty else { return }
        await completeLoadOperation(index: 0, outcome: .success(mdpListAOnlyA, regressionCount: 1))
        guard violations.isEmpty else { return }
        await completeLoadOperation(index: 0, outcome: .success([], regressionCount: 0))
        guard violations.isEmpty else { return }

        // A failed decision keeps its error while another proposal starts and fails; the authoritative list prunes orphans.
        await startLoadOperation(scope: "alpha")
        guard violations.isEmpty else { return }
        await completeLoadOperation(index: 0, outcome: .success(mdpListA, regressionCount: 2))
        guard violations.isEmpty else { return }
        await beginDecisionOperation(id: "prop-a", action: "approve")
        guard violations.isEmpty else { return }
        await completeDecisionOperation(index: 0, outcome: .status(422, nil))
        guard violations.isEmpty else { return }
        await completeLoadOperation(index: 0, outcome: .success(mdpListA, regressionCount: 2))
        guard violations.isEmpty else { return }
        await beginDecisionOperation(id: "prop-b", action: "approve")
        guard violations.isEmpty else { return }
        await beginDecisionOperation(id: "prop-b", action: "reject")
        guard violations.isEmpty else { return }
        await completeDecisionOperation(index: 0, outcome: .status(500, nil))
        guard violations.isEmpty else { return }
        await completeLoadOperation(index: 0, outcome: .success(mdpListA, regressionCount: 2))
        guard violations.isEmpty else { return }
        await startLoadOperation(scope: "alpha")
        guard violations.isEmpty else { return }
        await completeLoadOperation(index: 0, outcome: .success([], regressionCount: 0))
        guard violations.isEmpty else { return }

        // Global boundary confirmation binds the exact snapshot and closes on change, disappearance or reappearance.
        await startLoadOperation(scope: "alpha")
        guard violations.isEmpty else { return }
        await completeLoadOperation(index: 0, outcome: .success(mdpListGlobal, regressionCount: 1))
        guard violations.isEmpty else { return }
        await beginDecisionOperation(id: "prop-global", action: "approve")
        guard violations.isEmpty else { return }
        await requestGlobalConfirmationOperation(id: "prop-global")
        guard violations.isEmpty else { return }
        await startLoadOperation(scope: "alpha")
        guard violations.isEmpty else { return }
        await completeLoadOperation(index: 0, outcome: .success(mdpListGlobalChanged, regressionCount: 1))
        guard violations.isEmpty else { return }
        await requestGlobalConfirmationOperation(id: "prop-global")
        guard violations.isEmpty else { return }
        await startLoadOperation(scope: "alpha")
        guard violations.isEmpty else { return }
        await completeLoadOperation(index: 0, outcome: .success(mdpListStyleOnly, regressionCount: 1))
        guard violations.isEmpty else { return }
        await startLoadOperation(scope: "alpha")
        guard violations.isEmpty else { return }
        await completeLoadOperation(index: 0, outcome: .success(mdpListGlobal, regressionCount: 1))
        guard violations.isEmpty else { return }
        await requestGlobalConfirmationOperation(id: "prop-global")
        guard violations.isEmpty else { return }
        await startLoadOperation(scope: "alpha")
        guard violations.isEmpty else { return }
        await completeLoadOperation(index: 0, outcome: .success(mdpListGlobal, regressionCount: 1))
        guard violations.isEmpty else { return }
        await beginDecisionOperation(id: "prop-global", action: "approve")
        guard violations.isEmpty else { return }
        await completeDecisionOperation(index: 0, outcome: .success)
        guard violations.isEmpty else { return }
        await completeLoadOperation(index: 0, outcome: .success(mdpListStyleOnly, regressionCount: 1))
        guard violations.isEmpty else { return }

        // POST 403 makes decisions read-only; the automatic GET 200 must not clear it, and only a scope switch does.
        await startLoadOperation(scope: "alpha")
        guard violations.isEmpty else { return }
        await completeLoadOperation(index: 0, outcome: .success(mdpListA, regressionCount: 2))
        guard violations.isEmpty else { return }
        await beginDecisionOperation(id: "prop-a", action: "approve")
        guard violations.isEmpty else { return }
        await completeDecisionOperation(index: 0, outcome: .status(403, nil))
        guard violations.isEmpty else { return }
        await completeLoadOperation(index: 0, outcome: .success(mdpListA, regressionCount: 2))
        guard violations.isEmpty else { return }
        await beginDecisionOperation(id: "prop-b", action: "reject")
        guard violations.isEmpty else { return }
        await startLoadOperation(scope: "beta")
        guard violations.isEmpty else { return }
        await completeLoadOperation(index: 0, outcome: .success(mdpListB, regressionCount: 1))
        guard violations.isEmpty else { return }

        // Hidden trailing load stays pending and is read only after the page becomes visible again.
        await startLoadOperation(scope: "beta")
        guard violations.isEmpty else { return }
        await startLoadOperation(scope: "beta")
        guard violations.isEmpty else { return }
        await visibilityOperation(mounted: false, scope: "beta")
        guard violations.isEmpty else { return }
        await completeLoadOperation(index: 0, outcome: .success(mdpListB, regressionCount: 1))
        guard violations.isEmpty else { return }
        await visibilityOperation(mounted: true, scope: "beta")
        guard violations.isEmpty else { return }
        await completeLoadOperation(index: 0, outcome: .success(mdpListB, regressionCount: 1))
        guard violations.isEmpty else { return }

        // An old scope's load returning late must not consume the new scope's trailing read or write with the old API.
        await startLoadOperation(scope: "alpha")
        guard violations.isEmpty else { return }
        await startLoadOperation(scope: "alpha")
        guard violations.isEmpty else { return }
        await startLoadOperation(scope: "beta")
        guard violations.isEmpty else { return }
        await startLoadOperation(scope: "beta")
        guard violations.isEmpty else { return }
        await completeLoadOperation(index: 0, outcome: .success(mdpListA, regressionCount: 2))
        guard violations.isEmpty else { return }
        await completeLoadOperation(index: 0, outcome: .success(mdpListB, regressionCount: 1))
        guard violations.isEmpty else { return }
        await completeLoadOperation(index: 0, outcome: .success(mdpListBOnly, regressionCount: 1))
        guard violations.isEmpty else { return }

        // An old scope's decision failure must not remove the new scope's same-ID busy marker or set its read-only state.
        await startLoadOperation(scope: "alpha")
        guard violations.isEmpty else { return }
        await completeLoadOperation(index: 0, outcome: .success(mdpListA, regressionCount: 2))
        guard violations.isEmpty else { return }
        await beginDecisionOperation(id: "prop-a", action: "approve")
        guard violations.isEmpty else { return }
        await startLoadOperation(scope: "beta")
        guard violations.isEmpty else { return }
        await completeLoadOperation(index: 0, outcome: .success(mdpListA, regressionCount: 2))
        guard violations.isEmpty else { return }
        await beginDecisionOperation(id: "prop-a", action: "reject")
        guard violations.isEmpty else { return }
        await completeDecisionOperation(index: 0, outcome: .status(403, nil))
        guard violations.isEmpty else { return }
        await completeDecisionOperation(index: 0, outcome: .success)
        guard violations.isEmpty else { return }
        await completeLoadOperation(index: 0, outcome: .success(mdpListBOnly, regressionCount: 1))
        guard violations.isEmpty else { return }

        // Unknown scope and non-pending proposals keep their raw values but cannot be decided.
        await startLoadOperation(scope: "beta")
        guard violations.isEmpty else { return }
        await completeLoadOperation(index: 0, outcome: .success(mdpListBlocked, regressionCount: 1))
        guard violations.isEmpty else { return }
        for id in ["prop-unknown-scope", "prop-approved", "prop-rejected", "prop-future-status"] {
            await beginDecisionOperation(id: id, action: "approve")
            guard violations.isEmpty else { return }
            await beginDecisionOperation(id: id, action: "reject")
            guard violations.isEmpty else { return }
        }
        await beginDecisionOperation(id: "prop-actionable", action: "approve")
        guard violations.isEmpty else { return }
        await completeDecisionOperation(index: 0, outcome: .success)
        guard violations.isEmpty else { return }
        await completeLoadOperation(index: 0, outcome: .success(mdpListStyleOnly, regressionCount: 1))
        guard violations.isEmpty else { return }

        // A missing route makes the desk unavailable until a scope switch resets it.
        await startLoadOperation(scope: "beta")
        guard violations.isEmpty else { return }
        await completeLoadOperation(index: 0, outcome: .failure(404))
        guard violations.isEmpty else { return }
        await startLoadOperation(scope: "beta")
        guard violations.isEmpty else { return }
        await startLoadOperation(scope: "alpha")
        guard violations.isEmpty else { return }
        await completeLoadOperation(index: 0, outcome: .success(mdpListA, regressionCount: 2))
    }

    func runRandom(seed: UInt64, steps: Int) async {
        var rng = ProposalsSeededRNG(state: seed)
        for _ in 0 ..< steps {
            guard violations.isEmpty else { return }
            var choices: [String] = []
            if pendingDecisions.isEmpty && !oracle.activeLoad {
                choices.append("visibility")
                choices.append("load")
            }
            if !pendingLoads.isEmpty {
                choices.append("completeLoad")
            }
            if oracle.isVisible && !oracle.proposals.isEmpty && pendingDecisions.count < 2 {
                choices.append("decide")
            }
            if !pendingDecisions.isEmpty {
                choices.append("completeDecision")
            }
            if pendingDecisions.contains(where: { !$0.stale }) {
                choices.append("doubleTap")
            }
            if pendingDecisions.count < 2 {
                choices.append("switchScope")
            }
            if oracle.pendingConfirmation == nil,
               oracle.proposals.contains(where: { $0.scope == "global_boundary" && $0.actionable }) {
                choices.append("requestConfirmation")
            }
            if oracle.pendingConfirmation != nil {
                choices.append("cancelConfirmation")
                choices.append("confirmGlobal")
            }
            guard !choices.isEmpty else { return }
            let choice = choices[rng.int(in: 0 ... (choices.count - 1))]
            switch choice {
            case "visibility":
                await toggleVisibility(field: rng.int(in: 0 ... 2))
            case "load":
                await startLoadOperation(scope: oracle.scope)
            case "completeLoad":
                let index = rng.int(in: 0 ... (pendingLoads.count - 1))
                let outcome = randomLoadOutcome(&rng)
                await completeLoadOperation(index: index, outcome: outcome)
            case "decide":
                let id = oracle.proposals[rng.int(in: 0 ... (oracle.proposals.count - 1))].id
                let action = rng.bool() ? "approve" : "reject"
                await beginDecisionOperation(id: id, action: action)
            case "completeDecision":
                let index = rng.int(in: 0 ... (pendingDecisions.count - 1))
                let outcome = randomDecisionOutcome(&rng)
                await completeDecisionOperation(index: index, outcome: outcome)
            case "doubleTap":
                await doubleTapPendingDecision()
            case "switchScope":
                let next = oracle.scope == "alpha" ? "beta" : "alpha"
                await startLoadOperation(scope: next)
            case "requestConfirmation":
                if let proposal = oracle.proposals.first(where: { $0.scope == "global_boundary" && $0.actionable }) {
                    await requestGlobalConfirmationOperation(id: proposal.id)
                }
            case "cancelConfirmation":
                await cancelGlobalConfirmationOperation()
            case "confirmGlobal":
                if let id = oracle.pendingConfirmation?.proposal.id {
                    await beginDecisionOperation(id: id, action: "approve")
                }
            default:
                break
            }
        }
    }

    private func randomLoadOutcome(_ rng: inout ProposalsSeededRNG) -> ProposalsLoadOutcome {
        switch rng.int(in: 0 ... 11) {
        case 0:
            return .success(mdpListA, regressionCount: 2)
        case 1:
            return .success(mdpListB, regressionCount: 1)
        case 2:
            return .success([], regressionCount: 0)
        case 3:
            return .failure(404)
        case 4:
            return .failure(403)
        case 5:
            return .failure(500)
        case 6:
            return .failure(nil)
        case 7:
            return .success(mdpListGlobal, regressionCount: 1)
        case 8:
            return .success(mdpListGlobalChanged, regressionCount: 1)
        case 9:
            return .success(mdpListGlobalStatusChanged, regressionCount: 1)
        case 10:
            return .success(mdpListGlobalScopeChanged, regressionCount: 1)
        default:
            return .success(mdpListGlobalGateChanged, regressionCount: 1)
        }
    }

    private func randomDecisionOutcome(_ rng: inout ProposalsSeededRNG) -> ProposalsDecisionOutcome {
        switch rng.int(in: 0 ... 7) {
        case 0, 1:
            return .success
        case 2:
            return .status(422, nil)
        case 3:
            return .status(403, nil)
        case 4:
            return .status(409, nil)
        case 5:
            return .status(409, "conflict")
        case 6:
            return .status(500, nil)
        default:
            return .status(409, "gate_conflict")
        }
    }

    func cleanup() async {
        for _ in 0 ..< 6 {
            for hub in [hubA, hubB] {
                for pending in hub.pending {
                    hub.complete(pending.id, error: URLError(.cancelled))
                }
            }
            await Task.yield()
        }
    }
}

private struct ProposalsSeededRNG {
    var state: UInt64

    mutating func next() -> UInt64 {
        state &+= 0x9e37_79b9_7f4a_7c15
        var z = state
        z = (z ^ (z >> 30)) &* 0xbf58_476d_1ce4_e5b9
        z = (z ^ (z >> 27)) &* 0x94d0_49bb_1331_11eb
        return z ^ (z >> 31)
    }

    mutating func bool() -> Bool { next() & 1 == 1 }

    mutating func int(in range: ClosedRange<Int>) -> Int {
        let span = UInt64(range.upperBound - range.lowerBound + 1)
        return range.lowerBound + Int(next() % span)
    }
}

@MainActor private func runSeededProposalsDesk(
    policy: MemoryDreamProposalsPolicy
) async -> [String] {
    let driver = ProposalsDeskDriver(policy: policy)
    await driver.runCoverage()
    if driver.violations.isEmpty {
        await driver.runRandom(seed: 0xD3E0_2026_5EED, steps: 80)
    }
    await driver.cleanup()
    return driver.violations
}

#if canImport(UIKit)
@Observable @MainActor private final class ProposalsWatcherEnvState {
    var tabActive = true
    var scenePhase: ScenePhase = .active
    var enabled = true
    var mounted = true
}

@MainActor private final class ProposalsWatcherBodyCounter {
    var count = 0
}

private struct ProposalsWatcherIsolatedHost: View, Equatable {
    let counter: ProposalsWatcherBodyCounter
    let proposals: MemoryDreamProposalsModel
    let enabled: Bool
    let scope: MemoryDreamProposalsScope
    let api: APIClient

    static func == (lhs: Self, rhs: Self) -> Bool {
        lhs.counter === rhs.counter
            && lhs.proposals === rhs.proposals
            && lhs.enabled == rhs.enabled
            && lhs.scope == rhs.scope
    }

    var body: some View {
        counter.count += 1
        return Color.clear
            .background {
                MemoryDreamProposalsVisibilityWatcher(
                    proposals: proposals,
                    enabled: enabled,
                    scope: scope,
                    api: api
                )
            }
    }
}

private struct ProposalsWatcherContainer: View {
    let env: ProposalsWatcherEnvState
    let counter: ProposalsWatcherBodyCounter
    let proposals: MemoryDreamProposalsModel
    let scope: MemoryDreamProposalsScope
    let api: APIClient

    var body: some View {
        Group {
            if env.mounted {
                ProposalsWatcherIsolatedHost(
                    counter: counter,
                    proposals: proposals,
                    enabled: env.enabled,
                    scope: scope,
                    api: api
                )
                .equatable()
            } else {
                Color.clear
            }
        }
        .environment(\.tabIsActive, env.tabActive)
        .environment(\.scenePhase, env.scenePhase)
    }
}
#endif

@MainActor
struct MemoryDreamProposalsModelTests {
    private static let repoRoot = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent()
        .deletingLastPathComponent()
        .deletingLastPathComponent()

    private static let alphaScope = MemoryDreamProposalsScope(hub: "alpha", assistant: 1)
    private static let betaScope = MemoryDreamProposalsScope(hub: "beta", assistant: 2)

    @Test func loadDecodesProposalsAndEvidence() async {
        let hub = FakeHub(url: mdpAlphaURL)
        let evidence = "{\"status\":\"verified\",\"run_id\":\"run-1\",\"source_message_count\":2}"
        hub.on("GET", mdpPath, json: mdpResponseJSON(mdpListA, regressionCount: 3, evidence: evidence))
        let model = makeProposalsModel(hub)

        await model.load(scope: Self.alphaScope, api: hub.client)

        #expect(model.loaded)
        #expect(!model.loading)
        #expect(!model.unavailable)
        #expect(!model.failed)
        #expect(!model.readOnly)
        #expect(model.proposals.map { $0.id.rawValue } == ["prop-a", "prop-b"])
        #expect(model.regressionCount == 3)
        #expect(model.preferenceEvidence?.status == .verified)
        #expect(model.preferenceEvidence?.runID?.rawValue == "run-1")
        #expect(model.preferenceEvidence?.sourceMessageCount == 2)
    }

    @Test func missingRoutesDegradeUnavailableStickily() async {
        for status in [404, 405] {
            let hub = FakeHub(url: mdpAlphaURL)
            hub.on("GET", mdpPath) { _ in throw mdpAPIError(status: status) }
            let model = makeProposalsModel(hub)

            await model.load(scope: Self.alphaScope, api: hub.client)
            #expect(model.unavailable)
            #expect(!model.failed)
            #expect(!model.loaded)
            #expect(!model.loading)
            #expect(model.proposals.isEmpty)
            #expect(hub.sent("GET", mdpPath).count == 1)

            await model.load(scope: Self.alphaScope, api: hub.client)
            #expect(hub.sent("GET", mdpPath).count == 1)

            let beta = FakeHub(url: mdpBetaURL)
            beta.on("GET", mdpPath, json: mdpResponseJSON(mdpListB, regressionCount: 1))
            await model.load(scope: Self.betaScope, api: beta.client)
            #expect(!model.unavailable)
            #expect(model.loaded)
            #expect(model.proposals.map { $0.id.rawValue } == ["prop-b", "prop-c"])
        }
    }

    @Test func forbiddenLoadMarksReadOnlyAndUnavailable() async {
        let hub = FakeHub(url: mdpAlphaURL)
        hub.on("GET", mdpPath) { _ in throw mdpAPIError(status: 403) }
        let model = makeProposalsModel(hub)

        await model.load(scope: Self.alphaScope, api: hub.client)

        #expect(model.readOnly)
        #expect(model.unavailable)
        #expect(!model.failed)
        #expect(!model.loaded)
        #expect(model.proposals.isEmpty)
        #expect(hub.sent("GET", mdpPath).count == 1)

        await model.load(scope: Self.alphaScope, api: hub.client)
        #expect(hub.sent("GET", mdpPath).count == 1)
    }

    @Test func loadFailureAndRetryRecovers() async {
        let hub = FakeHub(url: mdpAlphaURL)
        hub.on("GET", mdpPath) { _ in throw mdpAPIError(status: 500) }
        let model = makeProposalsModel(hub)

        await model.load(scope: Self.alphaScope, api: hub.client)
        #expect(model.failed)
        #expect(!model.unavailable)
        #expect(!model.loaded)
        #expect(hub.sent("GET", mdpPath).count == 1)

        hub.on("GET", mdpPath) { _ in throw URLError(.notConnectedToInternet) }
        await model.retry()
        #expect(model.failed)
        #expect(!model.unavailable)
        #expect(hub.sent("GET", mdpPath).count == 2)

        hub.on("GET", mdpPath, json: mdpResponseJSON(mdpListA, regressionCount: 2))
        await model.retry()
        #expect(!model.failed)
        #expect(model.loaded)
        #expect(model.proposals.map { $0.id.rawValue } == ["prop-a", "prop-b"])
        #expect(hub.sent("GET", mdpPath).count == 3)
    }

    @Test func approveSuccessRemovesProposalRunsCallbacksAndRefreshes() async {
        let hub = FakeHub(url: mdpAlphaURL)
        var gets = 0
        hub.on("GET", mdpPath) { _ in
            gets += 1
            let fixtures = gets == 1 ? mdpListA : mdpListBOnly
            return Data(mdpResponseJSON(fixtures, regressionCount: 1).utf8)
        }
        hub.on("POST", "\(mdpPath)/prop-a/approve", json: mdpDecisionJSON(id: "prop-a", action: "approve"))
        let recorder = ProposalCallbackRecorder()
        let model = makeProposalsModel(hub)
        model.onApprovedRun = { run in recorder.recordRun(run.id.rawValue) }
        model.onMemoryChanged = { recorder.recordMemoryChange() }

        await model.load(scope: Self.alphaScope, api: hub.client)
        #expect(model.proposals.map { $0.id.rawValue } == ["prop-a", "prop-b"])

        await model.decide(MemoryDreamProposalID("prop-a"), action: .approve)

        #expect(hub.sentCount("POST", path: "\(mdpPath)/prop-a/approve") == 1)
        #expect(hub.sent("GET", mdpPath).count == 2)
        #expect(model.proposals.map { $0.id.rawValue } == ["prop-b"])
        #expect(model.deciding.isEmpty)
        #expect(model.decisionErrors.isEmpty)
        #expect(model.lastAppliedRun?.id.rawValue == "run-prop-a")
        #expect(recorder.approvedRunIDs == ["run-prop-a"])
        #expect(recorder.memoryChanges == 1)
        #expect(model.loaded)
        #expect(!model.loading)
    }

    @Test func rejectSuccessRemovesProposalWithoutApprovedCallbacks() async {
        let hub = FakeHub(url: mdpAlphaURL)
        var gets = 0
        hub.on("GET", mdpPath) { _ in
            gets += 1
            let fixtures = gets == 1 ? mdpListA : mdpListBOnly
            return Data(mdpResponseJSON(fixtures, regressionCount: 1).utf8)
        }
        hub.on("POST", "\(mdpPath)/prop-a/reject", json: mdpDecisionJSON(id: "prop-a", action: "reject"))
        let recorder = ProposalCallbackRecorder()
        let model = makeProposalsModel(hub)
        model.onApprovedRun = { run in recorder.recordRun(run.id.rawValue) }
        model.onMemoryChanged = { recorder.recordMemoryChange() }

        await model.load(scope: Self.alphaScope, api: hub.client)
        await model.decide(MemoryDreamProposalID("prop-a"), action: .reject)

        #expect(hub.sentCount("POST", path: "\(mdpPath)/prop-a/reject") == 1)
        #expect(hub.sent("GET", mdpPath).count == 2)
        #expect(model.proposals.map { $0.id.rawValue } == ["prop-b"])
        #expect(model.deciding.isEmpty)
        #expect(model.decisionErrors.isEmpty)
        #expect(model.lastAppliedRun == nil)
        #expect(recorder.approvedRunIDs.isEmpty)
        #expect(recorder.memoryChanges == 0)
    }

    @Test func approveBlockedForEveryNotReadyRegressionGate() async {
        let fixtures = [
            ProposalFixture(id: "prop-missing", gate: "missing"),
            ProposalFixture(id: "prop-stale", gate: "stale"),
            ProposalFixture(id: "prop-unverified", gate: "unverified"),
            ProposalFixture(id: "prop-failed", gate: "failed"),
            ProposalFixture(id: "prop-unknown", gate: "future_gate"),
            ProposalFixture(id: "prop-ready", gate: "ready")
        ]
        let hub = FakeHub(url: mdpAlphaURL)
        var gets = 0
        hub.on("GET", mdpPath) { _ in
            gets += 1
            let visible = gets == 1 ? fixtures : fixtures.filter { $0.id != "prop-ready" }
            return Data(mdpResponseJSON(visible, regressionCount: 1).utf8)
        }
        hub.on("POST", "\(mdpPath)/prop-ready/approve", json: mdpDecisionJSON(id: "prop-ready", action: "approve"))
        let model = makeProposalsModel(hub)

        await model.load(scope: Self.alphaScope, api: hub.client)
        for id in ["prop-missing", "prop-stale", "prop-unverified", "prop-failed", "prop-unknown"] {
            await model.decide(MemoryDreamProposalID(id), action: .approve)
            #expect(hub.sent("POST", "\(mdpPath)/\(id)/approve").isEmpty)
            #expect(model.proposals.contains { $0.id.rawValue == id })
            #expect(model.deciding.isEmpty)
            #expect(model.decisionErrors.isEmpty)
        }

        await model.decide(MemoryDreamProposalID("prop-ready"), action: .approve)
        #expect(hub.sent("POST", "\(mdpPath)/prop-ready/approve").count == 1)
        #expect(!model.proposals.contains { $0.id.rawValue == "prop-ready" })
    }

    @Test func invalidAndUnknownProposalIDsDoNotPost() async {
        let hub = FakeHub(url: mdpAlphaURL)
        hub.on("GET", mdpPath, json: mdpResponseJSON(mdpListA, regressionCount: 2))
        let model = makeProposalsModel(hub)

        await model.load(scope: Self.alphaScope, api: hub.client)
        let longID = String(repeating: "a", count: 129)
        for raw in ["bad id", "", "a/b", "a?b", "a#b", "a%b", "a b", "/", "?", "#", "%", longID, "prop-missing"] {
            await model.decide(MemoryDreamProposalID(raw), action: .approve)
        }

        #expect(hub.sent("POST", "\(mdpPath)/prop-missing/approve").isEmpty)
        #expect(hub.sent("POST", "\(mdpPath)/prop-a/approve").isEmpty)
        #expect(model.deciding.isEmpty)
        #expect(model.decisionErrors.isEmpty)
        #expect(model.proposals.map { $0.id.rawValue } == ["prop-a", "prop-b"])
    }

    @Test func validProposalIDIsPercentEncodedInPostPath() async {
        let hub = FakeHub(url: mdpAlphaURL)
        let fixture = ProposalFixture(id: "prop:one", gate: "ready")
        var gets = 0
        hub.on("GET", mdpPath) { _ in
            gets += 1
            let visible = gets == 1 ? [fixture] : []
            return Data(mdpResponseJSON(visible, regressionCount: 1).utf8)
        }
        hub.on("POST", "\(mdpPath)/prop%3Aone/approve", json: mdpDecisionJSON(id: "prop:one", action: "approve"))
        let model = makeProposalsModel(hub)

        await model.load(scope: Self.alphaScope, api: hub.client)
        await model.decide(MemoryDreamProposalID("prop:one"), action: .approve)

        #expect(hub.sent("POST", "\(mdpPath)/prop%3Aone/approve").count == 1)
        #expect(hub.sent("POST", "\(mdpPath)/prop:one/approve").count == 0)
        #expect(model.proposals.isEmpty)
        #expect(model.decisionErrors.isEmpty)
    }

    @Test func doubleTapSingleFlight() async {
        let hub = ManualProposalsHub(url: mdpAlphaURL)
        let recorder = ProposalCallbackRecorder()
        let model = makeProposalsModel(hub)
        model.onApprovedRun = { run in recorder.recordRun(run.id.rawValue) }
        model.onMemoryChanged = { recorder.recordMemoryChange() }

        let (loadTask, loadFlag) = startProposalsTask {
            await model.load(scope: Self.alphaScope, api: hub.client)
        }
        let initial = await waitForNewProposalsPending(hub, method: "GET", path: mdpPath, excluding: [])
        #expect(initial != nil)
        if let initial {
            hub.complete(initial.id, json: mdpResponseJSON(mdpListA, regressionCount: 2))
        }
        #expect(await waitForProposalsFlag(loadFlag))
        _ = await loadTask.result

        let (decideTask, decideFlag) = startProposalsTask {
            await model.decide(MemoryDreamProposalID("prop-a"), action: .approve)
        }
        let post = await waitForNewProposalsPending(
            hub,
            method: "POST",
            path: "\(mdpPath)/prop-a/approve",
            excluding: []
        )
        #expect(post != nil)
        #expect(model.deciding.contains(MemoryDreamProposalID("prop-a")))

        await model.decide(MemoryDreamProposalID("prop-a"), action: .approve)
        await model.decide(MemoryDreamProposalID("prop-a"), action: .reject)
        #expect(hub.sentCount("POST", path: "\(mdpPath)/prop-a/approve") == 1)
        #expect(hub.sentCount("POST", path: "\(mdpPath)/prop-a/reject") == 0)
        #expect(model.proposals.map { $0.id.rawValue } == ["prop-a", "prop-b"])

        if let post {
            hub.complete(post.id, json: mdpDecisionJSON(id: "prop-a", action: "approve"))
        }
        let reload = await waitForNewProposalsPending(hub, method: "GET", path: mdpPath, excluding: [])
        #expect(reload != nil)
        if let reload {
            hub.complete(reload.id, json: mdpResponseJSON(mdpListBOnly, regressionCount: 1))
        }
        #expect(await waitForProposalsFlag(decideFlag))
        _ = await decideTask.result

        #expect(model.proposals.map { $0.id.rawValue } == ["prop-b"])
        #expect(model.deciding.isEmpty)
        #expect(model.lastAppliedRun?.id.rawValue == "run-prop-a")
        #expect(recorder.approvedRunIDs == ["run-prop-a"])
        #expect(recorder.memoryChanges == 1)
        #expect(hub.sentCount("GET", path: mdpPath) == 2)
        #expect(hub.sentCount("POST", path: "\(mdpPath)/prop-a/approve") == 1)
    }

    @Test func conflict409KeepsProposalAndDoesNotReplay() async {
        let hub = FakeHub(url: mdpAlphaURL)
        hub.on("GET", mdpPath, json: mdpResponseJSON(mdpListA, regressionCount: 2))
        hub.on("POST", "\(mdpPath)/prop-a/approve") { _ in throw mdpAPIError(status: 409, code: "gate_conflict") }
        let recorder = ProposalCallbackRecorder()
        let model = makeProposalsModel(hub)
        model.onMemoryChanged = { recorder.recordMemoryChange() }

        await model.load(scope: Self.alphaScope, api: hub.client)
        await model.decide(MemoryDreamProposalID("prop-a"), action: .approve)

        #expect(hub.sentCount("POST", path: "\(mdpPath)/prop-a/approve") == 1)
        #expect(hub.sent("GET", mdpPath).count == 2)
        #expect(model.proposals.map { $0.id.rawValue } == ["prop-a", "prop-b"])
        #expect(model.decisionErrors[MemoryDreamProposalID("prop-a")]?.error == .gateConflict)
        #expect(model.deciding.isEmpty)
        #expect(model.lastAppliedRun == nil)
        #expect(recorder.memoryChanges == 0)
    }

    @Test func conflict409ClassificationUsesCodeAndRegressionPresence() async {
        let cases: [(gate: String?, code: String?, expected: MemoryDreamProposalDecisionError)] = [
            (nil, nil, .conflict),
            ("ready", nil, .gateConflict),
            ("ready", "conflict", .conflict),
            ("ready", "gate_conflict", .gateConflict),
            (nil, "gate_conflict", .gateConflict)
        ]
        for item in cases {
            let fixture = ProposalFixture(id: "prop-a", gate: item.gate)
            let hub = FakeHub(url: mdpAlphaURL)
            hub.on("GET", mdpPath, json: mdpResponseJSON([fixture], regressionCount: 1))
            hub.on("POST", "\(mdpPath)/prop-a/approve") { _ in throw mdpAPIError(status: 409, code: item.code) }
            let model = makeProposalsModel(hub)
            await model.load(scope: Self.alphaScope, api: hub.client)
            await model.decide(MemoryDreamProposalID("prop-a"), action: .approve)
            #expect(model.decisionErrors[MemoryDreamProposalID("prop-a")]?.error == item.expected)
            #expect(model.proposals.map { $0.id.rawValue } == ["prop-a"])
            #expect(hub.sentCount("POST", path: "\(mdpPath)/prop-a/approve") == 1)
        }
    }

    @Test func decisionErrorsMap422403500And403SurvivesGet200() async {
        for status in [422, 403, 500] {
            let alphaHub = FakeHub(url: mdpAlphaURL)
            alphaHub.on("GET", mdpPath, json: mdpResponseJSON(mdpListA, regressionCount: 2))
            alphaHub.on("POST", "\(mdpPath)/prop-a/approve") { _ in throw mdpAPIError(status: status) }
            let betaHub = FakeHub(url: mdpBetaURL)
            betaHub.on("GET", mdpPath, json: mdpResponseJSON(mdpListB, regressionCount: 1))
            betaHub.on("POST", "\(mdpPath)/prop-b/reject", json: mdpDecisionJSON(id: "prop-b", action: "reject"))
            let model = makeProposalsModel(alphaHub)
            await model.load(scope: Self.alphaScope, api: alphaHub.client)
            await model.decide(MemoryDreamProposalID("prop-a"), action: .approve)

            #expect(model.proposals.map { $0.id.rawValue } == ["prop-a", "prop-b"])
            #expect(model.deciding.isEmpty)
            #expect(alphaHub.sent("POST", "\(mdpPath)/prop-a/approve").count == 1)
            #expect(alphaHub.sent("GET", mdpPath).count == 2)
            switch status {
            case 422:
                #expect(model.decisionErrors[MemoryDreamProposalID("prop-a")]?.error == .denied)
                #expect(!model.readOnly)
                #expect(!model.decisionReadOnly)
            case 403:
                #expect(model.decisionErrors[MemoryDreamProposalID("prop-a")]?.error == .forbidden)
                #expect(model.decisionReadOnly)
                #expect(model.readOnly)
                #expect(model.loaded)
                #expect(model.proposals.count == 2)
                await model.decide(MemoryDreamProposalID("prop-b"), action: .reject)
                #expect(alphaHub.sent("POST", "\(mdpPath)/prop-b/reject").isEmpty)

                await model.load(scope: Self.betaScope, api: betaHub.client)
                #expect(!model.decisionReadOnly)
                #expect(!model.readOnly)
                await model.decide(MemoryDreamProposalID("prop-b"), action: .reject)
                #expect(betaHub.sent("POST", "\(mdpPath)/prop-b/reject").count == 1)
            default:
                #expect(model.decisionErrors[MemoryDreamProposalID("prop-a")]?.error == .failed)
                #expect(!model.readOnly)
                #expect(!model.decisionReadOnly)
            }
        }
    }

    @Test func scopeSwitchClearsOldProposalsWhileNewLoadPending() async {
        let alphaHub = ManualProposalsHub(url: mdpAlphaURL)
        let betaHub = ManualProposalsHub(url: mdpBetaURL)
        let model = makeProposalsModel(alphaHub)

        let (alphaTask, alphaFlag) = startProposalsTask {
            await model.load(scope: Self.alphaScope, api: alphaHub.client)
        }
        let alphaGet = await waitForNewProposalsPending(alphaHub, method: "GET", path: mdpPath, excluding: [])
        #expect(alphaGet != nil)
        if let alphaGet {
            alphaHub.complete(alphaGet.id, json: mdpResponseJSON(mdpListA, regressionCount: 2))
        }
        #expect(await waitForProposalsFlag(alphaFlag))
        _ = await alphaTask.result
        #expect(model.proposals.map { $0.id.rawValue } == ["prop-a", "prop-b"])

        let (betaTask, betaFlag) = startProposalsTask {
            await model.load(scope: Self.betaScope, api: betaHub.client)
        }
        let betaGet = await waitForNewProposalsPending(betaHub, method: "GET", path: mdpPath, excluding: [])
        #expect(betaGet != nil)
        #expect(model.proposals.isEmpty)
        #expect(!model.loaded)
        #expect(model.loading)
        #expect(!model.unavailable)
        #expect(!model.failed)
        #expect(!model.readOnly)
        #expect(alphaHub.sentCount("GET", path: mdpPath) == 1)
        #expect(betaHub.sentCount("GET", path: mdpPath) == 1)

        if let betaGet {
            betaHub.complete(betaGet.id, json: mdpResponseJSON(mdpListB, regressionCount: 1))
        }
        #expect(await waitForProposalsFlag(betaFlag))
        _ = await betaTask.result
        #expect(model.proposals.map { $0.id.rawValue } == ["prop-b", "prop-c"])
        #expect(model.loaded)
        #expect(!model.loading)
    }

    @Test func staleOutOfOrderResponseIgnored() async {
        let alphaHub = ManualProposalsHub(url: mdpAlphaURL)
        let betaHub = ManualProposalsHub(url: mdpBetaURL)
        let model = makeProposalsModel(alphaHub)

        let (oldTask, oldFlag) = startProposalsTask {
            await model.load(scope: Self.alphaScope, api: alphaHub.client)
        }
        let oldGet = await waitForNewProposalsPending(alphaHub, method: "GET", path: mdpPath, excluding: [])
        #expect(oldGet != nil)

        let (newTask, newFlag) = startProposalsTask {
            await model.load(scope: Self.betaScope, api: betaHub.client)
        }
        let newGet = await waitForNewProposalsPending(betaHub, method: "GET", path: mdpPath, excluding: [])
        #expect(newGet != nil)
        if let newGet {
            betaHub.complete(newGet.id, json: mdpResponseJSON(mdpListB, regressionCount: 1))
        }
        #expect(await waitForProposalsFlag(newFlag))
        _ = await newTask.result
        #expect(model.proposals.map { $0.id.rawValue } == ["prop-b", "prop-c"])

        if let oldGet {
            alphaHub.complete(oldGet.id, json: mdpResponseJSON(mdpListA, regressionCount: 2))
        }
        #expect(await waitForProposalsFlag(oldFlag))
        _ = await oldTask.result
        #expect(model.proposals.map { $0.id.rawValue } == ["prop-b", "prop-c"])
        #expect(model.loaded)
        #expect(!model.loading)
    }

    @Test func decisionCancelsActiveLoadAndIgnoresStaleResponse() async {
        let hub = ManualProposalsHub(url: mdpAlphaURL)
        let model = makeProposalsModel(hub)

        let (initialTask, initialFlag) = startProposalsTask {
            await model.load(scope: Self.alphaScope, api: hub.client)
        }
        let initialGet = await waitForNewProposalsPending(hub, method: "GET", path: mdpPath, excluding: [])
        #expect(initialGet != nil)
        if let initialGet {
            hub.complete(initialGet.id, json: mdpResponseJSON(mdpListA, regressionCount: 2))
        }
        #expect(await waitForProposalsFlag(initialFlag))
        _ = await initialTask.result

        let (staleTask, staleFlag) = startProposalsTask {
            await model.load(scope: Self.alphaScope, api: hub.client)
        }
        let staleGet = await waitForNewProposalsPending(hub, method: "GET", path: mdpPath, excluding: [])
        #expect(staleGet != nil)
        #expect(model.loading)

        let (decideTask, decideFlag) = startProposalsTask {
            await model.decide(MemoryDreamProposalID("prop-a"), action: .approve)
        }
        let post = await waitForNewProposalsPending(
            hub,
            method: "POST",
            path: "\(mdpPath)/prop-a/approve",
            excluding: []
        )
        #expect(post != nil)
        #expect(!model.loading)
        #expect(model.deciding.contains(MemoryDreamProposalID("prop-a")))

        if let post {
            hub.complete(post.id, json: mdpDecisionJSON(id: "prop-a", action: "approve"))
        }
        let reload = await waitForNewProposalsPending(
            hub,
            method: "GET",
            path: mdpPath,
            excluding: Set([staleGet?.id].compactMap { $0 })
        )
        #expect(reload != nil)
        if let reload {
            hub.complete(reload.id, json: mdpResponseJSON(mdpListBOnly, regressionCount: 1))
        }
        #expect(await waitForProposalsFlag(decideFlag))
        _ = await decideTask.result
        #expect(model.proposals.map { $0.id.rawValue } == ["prop-b"])

        if let staleGet {
            hub.complete(staleGet.id, json: mdpResponseJSON(mdpListA, regressionCount: 2))
        }
        #expect(await waitForProposalsFlag(staleFlag))
        _ = await staleTask.result
        #expect(model.proposals.map { $0.id.rawValue } == ["prop-b"])
        #expect(model.loaded)
        #expect(!model.loading)
    }

    @Test func hiddenVisibilityDefersLoadUntilVisible() async {
        let cases: [(name: String, hide: @MainActor (MemoryDreamProposalsModel, APIClient) async -> Void, show: @MainActor (MemoryDreamProposalsModel, APIClient) async -> Void)] = [
            (
                "mounted",
                { model, client in
                    await model.updateVisibility(mounted: false, scope: Self.alphaScope, api: client)
                },
                { model, client in
                    await model.updateVisibility(mounted: true, scope: Self.alphaScope, api: client)
                }
            ),
            (
                "tabActive",
                { model, client in
                    await model.updateVisibility(tabActive: false, scope: Self.alphaScope, api: client)
                },
                { model, client in
                    await model.updateVisibility(tabActive: true, scope: Self.alphaScope, api: client)
                }
            ),
            (
                "sceneActive",
                { model, client in
                    await model.updateVisibility(sceneActive: false, scope: Self.alphaScope, api: client)
                },
                { model, client in
                    await model.updateVisibility(sceneActive: true, scope: Self.alphaScope, api: client)
                }
            )
        ]

        for item in cases {
            let hub = ManualProposalsHub(url: mdpAlphaURL)
            let model = makeProposalsModel(hub)
            await item.hide(model, hub.client)
            await model.load(scope: Self.alphaScope, api: hub.client)
            #expect(hub.sentCount("GET", path: mdpPath) == 0, "\(item.name) hidden sent GET")
            #expect(!model.loaded)

            let (showTask, showFlag) = startProposalsTask {
                await item.show(model, hub.client)
            }
            let get = await waitForNewProposalsPending(hub, method: "GET", path: mdpPath, excluding: [])
            #expect(get != nil, "\(item.name) visible did not send GET")
            if let get {
                hub.complete(get.id, json: mdpResponseJSON(mdpListA, regressionCount: 2))
            }
            #expect(await waitForProposalsFlag(showFlag))
            _ = await showTask.result
            #expect(model.loaded)
            #expect(model.proposals.map { $0.id.rawValue } == ["prop-a", "prop-b"])

            let count = hub.sentCount("GET", path: mdpPath)
            await model.updateVisibility(scope: Self.alphaScope, api: hub.client)
            await model.updateVisibility(scope: Self.alphaScope, api: hub.client)
            #expect(hub.sentCount("GET", path: mdpPath) == count)
        }
    }

    @Test func coalescesLoadsAndQueuesSingleTrailingRead() async {
        let hub = ManualProposalsHub(url: mdpAlphaURL)
        let model = makeProposalsModel(hub)

        let (firstTask, firstFlag) = startProposalsTask {
            await model.load(scope: Self.alphaScope, api: hub.client)
        }
        let firstGet = await waitForNewProposalsPending(hub, method: "GET", path: mdpPath, excluding: [])
        #expect(firstGet != nil)
        #expect(model.loading)

        let (secondTask, secondFlag) = startProposalsTask {
            await model.load(scope: Self.alphaScope, api: hub.client)
        }
        #expect(await waitForProposalsFlag(secondFlag))
        _ = await secondTask.result
        #expect(hub.sentCount("GET", path: mdpPath) == 1)
        #expect(model.loading)

        if let firstGet {
            hub.complete(firstGet.id, json: mdpResponseJSON(mdpListA, regressionCount: 2))
        }
        let trailing = await waitForNewProposalsPending(hub, method: "GET", path: mdpPath, excluding: [])
        #expect(trailing != nil)
        #expect(hub.sentCount("GET", path: mdpPath) == 2)
        if let trailing {
            hub.complete(trailing.id, json: mdpResponseJSON(mdpListB, regressionCount: 1))
        }
        #expect(await waitForProposalsFlag(firstFlag))
        _ = await firstTask.result
        #expect(model.proposals.map { $0.id.rawValue } == ["prop-b", "prop-c"])
        #expect(model.loaded)
        #expect(!model.loading)
    }

    @Test func observeStopsWhenUnavailableAndDoesNotPollHidden() async {
        let hub = ManualProposalsHub(url: mdpAlphaURL)
        let model = makeProposalsModel(hub)
        await model.updateVisibility(mounted: false, scope: Self.alphaScope, api: hub.client)

        let hiddenTask = Task { @MainActor in
            await model.observe(scope: Self.alphaScope, api: hub.client)
        }
        for _ in 0 ..< 20 { await Task.yield() }
        #expect(hub.sentCount("GET", path: mdpPath) == 0)
        hiddenTask.cancel()
        await hiddenTask.value

        let visibleHub = ManualProposalsHub(url: mdpAlphaURL)
        let visibleModel = makeProposalsModel(visibleHub)
        let observeFlag = ProposalsCompletionFlag()
        let observeTask = Task { @MainActor in
            await visibleModel.observe(scope: Self.alphaScope, api: visibleHub.client)
            observeFlag.isDone = true
        }
        let get = await waitForNewProposalsPending(visibleHub, method: "GET", path: mdpPath, excluding: [])
        #expect(get != nil)
        if let get {
            visibleHub.complete(get.id, error: mdpAPIError(status: 404))
        }
        #expect(await waitForProposalsFlag(observeFlag, limit: 600))
        #expect(visibleHub.sentCount("GET", path: mdpPath) == 1)
        #expect(visibleModel.unavailable)
        await observeTask.value
    }

    @Test func confirmationSnapshotMatchesAllFields() throws {
        let global = try #require(try mdpDecodeProposals(mdpListGlobal).first)
        let confirmation = MemoryDreamProposalConfirmation(
            scopeEpoch: 7,
            listRevision: 11,
            proposal: global
        )
        #expect(MemoryDreamProposalActionRules.confirmationMatches(
            confirmation,
            proposal: global,
            scopeEpoch: 7,
            listRevision: 11
        ))
        #expect(!MemoryDreamProposalActionRules.confirmationMatches(
            nil,
            proposal: global,
            scopeEpoch: 7,
            listRevision: 11
        ))
        #expect(!MemoryDreamProposalActionRules.confirmationMatches(
            confirmation,
            proposal: global,
            scopeEpoch: 8,
            listRevision: 11
        ))
        #expect(!MemoryDreamProposalActionRules.confirmationMatches(
            confirmation,
            proposal: global,
            scopeEpoch: 7,
            listRevision: 12
        ))

        for fixtures in [
            mdpListGlobalChanged,
            mdpListGlobalStatusChanged,
            mdpListGlobalScopeChanged,
            mdpListGlobalGateChanged,
            [ProposalFixture(id: "prop-global-other", scope: "global_boundary")]
        ] {
            let changed = try #require(try mdpDecodeProposals(fixtures).first)
            #expect(!MemoryDreamProposalActionRules.confirmationMatches(
                confirmation,
                proposal: changed,
                scopeEpoch: 7,
                listRevision: 11
            ))
        }

        let style = try #require(try mdpDecodeProposals(mdpListGlobal).last)
        #expect(!MemoryDreamProposalActionRules.confirmationMatches(
            confirmation,
            proposal: style,
            scopeEpoch: 7,
            listRevision: 11
        ))
        #expect(!MemoryDreamProposalActionRules.confirmationMatches(
            MemoryDreamProposalConfirmation(scopeEpoch: 7, listRevision: 11, proposal: style),
            proposal: style,
            scopeEpoch: 7,
            listRevision: 11
        ))
    }

    @Test func globalConfirmationBindsSnapshotAndClosesOnRefresh() async throws {
        let hub = FakeHub(url: mdpAlphaURL)
        var fixtures = mdpListGlobal
        var gets = 0
        hub.on("GET", mdpPath) { _ in
            gets += 1
            return Data(mdpResponseJSON(fixtures, regressionCount: 1).utf8)
        }
        hub.on("POST", "\(mdpPath)/prop-global/approve", json: mdpDecisionJSON(id: "prop-global", action: "approve"))
        let recorder = ProposalCallbackRecorder()
        let model = makeProposalsModel(hub)
        model.onApprovedRun = { run in recorder.recordRun(run.id.rawValue) }
        model.onMemoryChanged = { recorder.recordMemoryChange() }

        await model.load(scope: Self.alphaScope, api: hub.client)
        #expect(model.proposals.map { $0.id.rawValue } == ["prop-global", "prop-style"])

        await model.decide(MemoryDreamProposalID("prop-global"), action: .approve)
        #expect(hub.sent("POST", "\(mdpPath)/prop-global/approve").count == 0)
        #expect(model.pendingConfirmation == nil)
        #expect(model.proposals.count == 2)

        #expect(model.requestGlobalConfirmation(for: MemoryDreamProposalID("prop-global")))
        let confirmation = try #require(model.pendingConfirmation)
        #expect(confirmation.scopeEpoch == 1)
        #expect(confirmation.listRevision == model.listRevision)
        #expect(confirmation.proposal == model.proposals[0])

        fixtures = mdpListGlobalChanged
        await model.load(scope: Self.alphaScope, api: hub.client)
        #expect(model.pendingConfirmation == nil)

        #expect(model.requestGlobalConfirmation(for: MemoryDreamProposalID("prop-global")))
        fixtures = mdpListStyleOnly
        await model.load(scope: Self.alphaScope, api: hub.client)
        #expect(model.pendingConfirmation == nil)

        fixtures = mdpListGlobal
        await model.load(scope: Self.alphaScope, api: hub.client)
        #expect(model.pendingConfirmation == nil)

        #expect(model.requestGlobalConfirmation(for: MemoryDreamProposalID("prop-global")))
        fixtures = mdpListGlobal
        await model.load(scope: Self.alphaScope, api: hub.client)
        #expect(model.pendingConfirmation != nil)

        fixtures = mdpListGlobalStatusChanged
        await model.load(scope: Self.alphaScope, api: hub.client)
        #expect(model.pendingConfirmation == nil)

        fixtures = mdpListGlobal
        await model.load(scope: Self.alphaScope, api: hub.client)
        #expect(model.requestGlobalConfirmation(for: MemoryDreamProposalID("prop-global")))
        fixtures = mdpListGlobalScopeChanged
        await model.load(scope: Self.alphaScope, api: hub.client)
        #expect(model.pendingConfirmation == nil)

        fixtures = mdpListGlobal
        await model.load(scope: Self.alphaScope, api: hub.client)
        #expect(model.requestGlobalConfirmation(for: MemoryDreamProposalID("prop-global")))
        fixtures = mdpListGlobalGateChanged
        await model.load(scope: Self.alphaScope, api: hub.client)
        #expect(model.pendingConfirmation == nil)

        fixtures = mdpListGlobal
        await model.load(scope: Self.alphaScope, api: hub.client)
        #expect(model.requestGlobalConfirmation(for: MemoryDreamProposalID("prop-global")))
        let pending = try #require(model.pendingConfirmation)
        await model.decide(
            MemoryDreamProposalID("prop-global"),
            action: .approve,
            confirmation: MemoryDreamProposalConfirmation(
                scopeEpoch: pending.scopeEpoch,
                listRevision: pending.listRevision + 1,
                proposal: pending.proposal
            )
        )
        #expect(hub.sent("POST", "\(mdpPath)/prop-global/approve").count == 0)
        #expect(model.pendingConfirmation == nil)

        #expect(model.requestGlobalConfirmation(for: MemoryDreamProposalID("prop-global")))
        fixtures = mdpListStyleOnly
        await model.confirmPendingGlobalApproval()
        #expect(hub.sent("POST", "\(mdpPath)/prop-global/approve").count == 1)
        #expect(model.pendingConfirmation == nil)
        #expect(model.proposals.map { $0.id.rawValue } == ["prop-style"])
        #expect(model.lastAppliedRun?.id.rawValue == "run-prop-global")
        #expect(recorder.approvedRunIDs == ["run-prop-global"])
        #expect(recorder.memoryChanges == 1)
        #expect(gets == 12)
    }

    @Test func unknownScopeAndNonPendingProposalsFailClosed() async throws {
        let hub = FakeHub(url: mdpAlphaURL)
        var gets = 0
        hub.on("GET", mdpPath) { _ in
            gets += 1
            let fixtures = gets == 1 ? mdpListBlocked : mdpListStyleOnly
            return Data(mdpResponseJSON(fixtures, regressionCount: 1).utf8)
        }
        hub.on("POST", "\(mdpPath)/prop-actionable/approve", json: mdpDecisionJSON(id: "prop-actionable", action: "approve"))
        let model = makeProposalsModel(hub)
        await model.load(scope: Self.alphaScope, api: hub.client)

        let unknown = try #require(model.proposals.first { $0.id.rawValue == "prop-unknown-scope" })
        #expect(unknown.scope == .unknown("future_scope"))
        #expect(unknown.scope.rawValue == "future_scope")
        let future = try #require(model.proposals.first { $0.id.rawValue == "prop-future-status" })
        #expect(future.status == .unknown("future_status"))
        #expect(future.status.rawValue == "future_status")

        for id in ["prop-unknown-scope", "prop-approved", "prop-rejected", "prop-future-status"] {
            await model.decide(MemoryDreamProposalID(id), action: .approve)
            await model.decide(MemoryDreamProposalID(id), action: .reject)
            #expect(hub.sent("POST", "\(mdpPath)/\(id)/approve").count == 0)
            #expect(hub.sent("POST", "\(mdpPath)/\(id)/reject").count == 0)
        }
        #expect(model.deciding.isEmpty)
        #expect(model.decisionErrors.isEmpty)
        #expect(model.proposals.count == 5)

        await model.decide(MemoryDreamProposalID("prop-actionable"), action: .approve)
        #expect(hub.sent("POST", "\(mdpPath)/prop-actionable/approve").count == 1)
        #expect(model.proposals.map { $0.id.rawValue } == ["prop-style"])

        let globalHub = FakeHub(url: mdpAlphaURL)
        globalHub.on("GET", mdpPath, json: mdpResponseJSON(mdpListGlobalStatusChanged, regressionCount: 1))
        let globalModel = makeProposalsModel(globalHub)
        await globalModel.load(scope: Self.alphaScope, api: globalHub.client)
        #expect(!globalModel.requestGlobalConfirmation(for: MemoryDreamProposalID("prop-global")))
        #expect(globalModel.pendingConfirmation == nil)
        await globalModel.decide(MemoryDreamProposalID("prop-global"), action: .approve)
        #expect(globalHub.sent("POST", "\(mdpPath)/prop-global/approve").count == 0)
        #expect(globalModel.proposals.count == 2)
    }

    @Test func perProposalErrorsAreIsolatedAndPruned() async throws {
        let successHub = FakeHub(url: mdpAlphaURL)
        var successGets = 0
        successHub.on("GET", mdpPath) { _ in
            successGets += 1
            let fixtures: [ProposalFixture]
            switch successGets {
            case 1, 2: fixtures = mdpListA
            case 3, 4: fixtures = mdpListAOnlyA
            default: fixtures = mdpListBOnly
            }
            return Data(mdpResponseJSON(fixtures, regressionCount: 2).utf8)
        }
        successHub.on("POST", "\(mdpPath)/prop-a/approve") { _ in throw mdpAPIError(status: 422) }
        successHub.on("POST", "\(mdpPath)/prop-b/reject", json: mdpDecisionJSON(id: "prop-b", action: "reject"))
        let model = makeProposalsModel(successHub)
        await model.load(scope: Self.alphaScope, api: successHub.client)
        await model.decide(MemoryDreamProposalID("prop-a"), action: .approve)
        #expect(model.decisionErrors[MemoryDreamProposalID("prop-a")]?.error == .denied)

        await model.decide(MemoryDreamProposalID("prop-b"), action: .reject)
        #expect(model.decisionErrors[MemoryDreamProposalID("prop-a")]?.error == .denied)
        #expect(model.decisionErrors[MemoryDreamProposalID("prop-b")] == nil)
        #expect(model.proposals.map { $0.id.rawValue } == ["prop-a"])

        await model.load(scope: Self.alphaScope, api: successHub.client)
        #expect(model.proposals.map { $0.id.rawValue } == ["prop-a"])
        #expect(model.decisionErrors[MemoryDreamProposalID("prop-a")]?.error == .denied)

        await model.load(scope: Self.alphaScope, api: successHub.client)
        #expect(model.proposals.map { $0.id.rawValue } == ["prop-b"])
        #expect(model.decisionErrors.isEmpty)

        let failureHub = FakeHub(url: mdpAlphaURL)
        var failureGets = 0
        failureHub.on("GET", mdpPath) { _ in
            failureGets += 1
            let fixtures = failureGets == 1 || failureGets == 2 || failureGets == 3 ? mdpListA : mdpListBOnly
            return Data(mdpResponseJSON(fixtures, regressionCount: 2).utf8)
        }
        failureHub.on("POST", "\(mdpPath)/prop-a/approve") { _ in throw mdpAPIError(status: 422) }
        failureHub.on("POST", "\(mdpPath)/prop-b/reject") { _ in throw mdpAPIError(status: 500) }
        let failureModel = makeProposalsModel(failureHub)
        await failureModel.load(scope: Self.alphaScope, api: failureHub.client)
        await failureModel.decide(MemoryDreamProposalID("prop-a"), action: .approve)
        await failureModel.decide(MemoryDreamProposalID("prop-b"), action: .reject)
        #expect(failureModel.decisionErrors[MemoryDreamProposalID("prop-a")]?.error == .denied)
        #expect(failureModel.decisionErrors[MemoryDreamProposalID("prop-b")]?.error == .failed)
        await failureModel.load(scope: Self.alphaScope, api: failureHub.client)
        #expect(failureModel.proposals.map { $0.id.rawValue } == ["prop-b"])
        #expect(failureModel.decisionErrors[MemoryDreamProposalID("prop-a")] == nil)
        #expect(failureModel.decisionErrors[MemoryDreamProposalID("prop-b")]?.error == .failed)
    }

    @Test func hiddenTrailingLoadWaitsUntilVisible() async {
        for field in ["mounted", "tabActive", "sceneActive"] {
            let hub = ManualProposalsHub(url: mdpAlphaURL)
            let model = makeProposalsModel(hub)

            let (initialTask, initialFlag) = startProposalsTask {
                await model.load(scope: Self.alphaScope, api: hub.client)
            }
            let initialGet = await waitForNewProposalsPending(hub, method: "GET", path: mdpPath, excluding: [])
            #expect(initialGet != nil)
            if let initialGet {
                hub.complete(initialGet.id, json: mdpResponseJSON(mdpListA, regressionCount: 2))
            }
            #expect(await waitForProposalsFlag(initialFlag))
            _ = await initialTask.result

            let (firstTask, firstFlag) = startProposalsTask {
                await model.load(scope: Self.alphaScope, api: hub.client)
            }
            let firstGet = await waitForNewProposalsPending(hub, method: "GET", path: mdpPath, excluding: [])
            #expect(firstGet != nil)
            let (secondTask, secondFlag) = startProposalsTask {
                await model.load(scope: Self.alphaScope, api: hub.client)
            }
            #expect(await waitForProposalsFlag(secondFlag))
            _ = await secondTask.result
            #expect(hub.sentCount("GET", path: mdpPath) == 2)

            switch field {
            case "mounted":
                await model.updateVisibility(mounted: false, scope: Self.alphaScope, api: hub.client)
            case "tabActive":
                await model.updateVisibility(tabActive: false, scope: Self.alphaScope, api: hub.client)
            default:
                await model.updateVisibility(sceneActive: false, scope: Self.alphaScope, api: hub.client)
            }
            if let firstGet {
                hub.complete(firstGet.id, json: mdpResponseJSON(mdpListA, regressionCount: 2))
            }
            #expect(await waitForProposalsFlag(firstFlag))
            _ = await firstTask.result
            #expect(hub.sentCount("GET", path: mdpPath) == 2)
            #expect(!model.loading)
            for _ in 0 ..< 40 { await Task.yield() }
            #expect(hub.sentCount("GET", path: mdpPath) == 2)

            let (showTask, showFlag) = startProposalsTask {
                switch field {
                case "mounted":
                    await model.updateVisibility(mounted: true, scope: Self.alphaScope, api: hub.client)
                case "tabActive":
                    await model.updateVisibility(tabActive: true, scope: Self.alphaScope, api: hub.client)
                default:
                    await model.updateVisibility(sceneActive: true, scope: Self.alphaScope, api: hub.client)
                }
            }
            let trailing = await waitForNewProposalsPending(hub, method: "GET", path: mdpPath, excluding: Set([firstGet?.id].compactMap { $0 }))
            #expect(trailing != nil, "\(field) did not read pending trailing load")
            if let trailing {
                hub.complete(trailing.id, json: mdpResponseJSON(mdpListB, regressionCount: 1))
            }
            #expect(await waitForProposalsFlag(showFlag))
            _ = await showTask.result
            #expect(model.proposals.map { $0.id.rawValue } == ["prop-b", "prop-c"])
            #expect(hub.sentCount("GET", path: mdpPath) == 3)
            #expect(!model.loading)
        }
    }

    @Test func crossScopeTrailingLoadStaysBoundToNewScope() async {
        let alphaHub = ManualProposalsHub(url: mdpAlphaURL)
        let betaHub = ManualProposalsHub(url: mdpBetaURL)
        let model = makeProposalsModel(alphaHub)

        let (initialTask, initialFlag) = startProposalsTask {
            await model.load(scope: Self.alphaScope, api: alphaHub.client)
        }
        let initialGet = await waitForNewProposalsPending(alphaHub, method: "GET", path: mdpPath, excluding: [])
        #expect(initialGet != nil)
        if let initialGet {
            alphaHub.complete(initialGet.id, json: mdpResponseJSON(mdpListA, regressionCount: 2))
        }
        #expect(await waitForProposalsFlag(initialFlag))
        _ = await initialTask.result

        let (alphaTask, alphaFlag) = startProposalsTask {
            await model.load(scope: Self.alphaScope, api: alphaHub.client)
        }
        let alphaGet = await waitForNewProposalsPending(
            alphaHub,
            method: "GET",
            path: mdpPath,
            excluding: Set([initialGet?.id].compactMap { $0 })
        )
        #expect(alphaGet != nil)
        let (alphaSecondTask, alphaSecondFlag) = startProposalsTask {
            await model.load(scope: Self.alphaScope, api: alphaHub.client)
        }
        #expect(await waitForProposalsFlag(alphaSecondFlag))
        _ = await alphaSecondTask.result
        #expect(alphaHub.sentCount("GET", path: mdpPath) == 2)

        let (betaTask, betaFlag) = startProposalsTask {
            await model.load(scope: Self.betaScope, api: betaHub.client)
        }
        let betaGet = await waitForNewProposalsPending(betaHub, method: "GET", path: mdpPath, excluding: [])
        #expect(betaGet != nil)
        let (betaSecondTask, betaSecondFlag) = startProposalsTask {
            await model.load(scope: Self.betaScope, api: betaHub.client)
        }
        #expect(await waitForProposalsFlag(betaSecondFlag))
        _ = await betaSecondTask.result
        #expect(betaHub.sentCount("GET", path: mdpPath) == 1)

        if let alphaGet {
            alphaHub.complete(alphaGet.id, json: mdpResponseJSON(mdpListA, regressionCount: 2))
        }
        #expect(await waitForProposalsFlag(alphaFlag))
        _ = await alphaTask.result
        #expect(alphaHub.sentCount("GET", path: mdpPath) == 2)
        #expect(betaHub.sentCount("GET", path: mdpPath) == 1)
        #expect(model.loading)
        #expect(model.proposals.isEmpty)

        if let betaGet {
            betaHub.complete(betaGet.id, json: mdpResponseJSON(mdpListB, regressionCount: 1))
        }
        let betaTrailing = await waitForNewProposalsPending(
            betaHub,
            method: "GET",
            path: mdpPath,
            excluding: Set([betaGet?.id].compactMap { $0 })
        )
        #expect(betaTrailing != nil)
        #expect(betaHub.sentCount("GET", path: mdpPath) == 2)
        #expect(alphaHub.sentCount("GET", path: mdpPath) == 2)
        if let betaTrailing {
            betaHub.complete(betaTrailing.id, json: mdpResponseJSON(mdpListBOnly, regressionCount: 1))
        }
        #expect(await waitForProposalsFlag(betaFlag))
        _ = await betaTask.result
        #expect(model.proposals.map { $0.id.rawValue } == ["prop-b"])
        #expect(!model.loading)
        #expect(alphaHub.sentCount("GET", path: mdpPath) == 2)
    }

    @Test func oldScopeDecisionExitDoesNotTouchNewGeneration() async {
        for staleOutcome in ["success", "forbidden"] {
            let alphaHub = ManualProposalsHub(url: mdpAlphaURL)
            let betaHub = ManualProposalsHub(url: mdpBetaURL)
            let recorder = ProposalCallbackRecorder()
            let model = makeProposalsModel(alphaHub)
            model.onApprovedRun = { run in recorder.recordRun(run.id.rawValue) }
            model.onMemoryChanged = { recorder.recordMemoryChange() }

            let (initialTask, initialFlag) = startProposalsTask {
                await model.load(scope: Self.alphaScope, api: alphaHub.client)
            }
            let initialGet = await waitForNewProposalsPending(alphaHub, method: "GET", path: mdpPath, excluding: [])
            #expect(initialGet != nil)
            if let initialGet {
                alphaHub.complete(initialGet.id, json: mdpResponseJSON(mdpListA, regressionCount: 2))
            }
            #expect(await waitForProposalsFlag(initialFlag))
            _ = await initialTask.result

            let (oldDecisionTask, oldDecisionFlag) = startProposalsTask {
                await model.decide(MemoryDreamProposalID("prop-a"), action: .approve)
            }
            let oldPost = await waitForNewProposalsPending(
                alphaHub,
                method: "POST",
                path: "\(mdpPath)/prop-a/approve",
                excluding: []
            )
            #expect(oldPost != nil)
            #expect(model.deciding.contains(MemoryDreamProposalID("prop-a")))

            let (betaTask, betaFlag) = startProposalsTask {
                await model.load(scope: Self.betaScope, api: betaHub.client)
            }
            let betaGet = await waitForNewProposalsPending(betaHub, method: "GET", path: mdpPath, excluding: [])
            #expect(betaGet != nil)
            if let betaGet {
                betaHub.complete(betaGet.id, json: mdpResponseJSON(mdpListA, regressionCount: 2))
            }
            #expect(await waitForProposalsFlag(betaFlag))
            _ = await betaTask.result
            #expect(model.proposals.map { $0.id.rawValue } == ["prop-a", "prop-b"])

            let (newDecisionTask, newDecisionFlag) = startProposalsTask {
                await model.decide(MemoryDreamProposalID("prop-a"), action: .reject)
            }
            let newPost = await waitForNewProposalsPending(
                betaHub,
                method: "POST",
                path: "\(mdpPath)/prop-a/reject",
                excluding: []
            )
            #expect(newPost != nil)
            #expect(model.deciding.contains(MemoryDreamProposalID("prop-a")))

            if let oldPost {
                if staleOutcome == "success" {
                    alphaHub.complete(oldPost.id, json: mdpDecisionJSON(id: "prop-a", action: "approve"))
                } else {
                    alphaHub.complete(oldPost.id, error: mdpAPIError(status: 403))
                }
            }
            #expect(await waitForProposalsFlag(oldDecisionFlag))
            _ = await oldDecisionTask.result
            #expect(model.deciding.contains(MemoryDreamProposalID("prop-a")))
            #expect(!model.decisionReadOnly)
            #expect(!model.readOnly)
            #expect(model.decisionErrors.isEmpty)
            #expect(model.lastAppliedRun == nil)
            #expect(recorder.approvedRunIDs.isEmpty)
            #expect(recorder.memoryChanges == 0)
            #expect(model.proposals.map { $0.id.rawValue } == ["prop-a", "prop-b"])
            #expect(alphaHub.sentCount("GET", path: mdpPath) == 1)
            #expect(betaHub.sentCount("GET", path: mdpPath) == 1)

            if let newPost {
                betaHub.complete(newPost.id, json: mdpDecisionJSON(id: "prop-a", action: "reject"))
            }
            let reload = await waitForNewProposalsPending(
                betaHub,
                method: "GET",
                path: mdpPath,
                excluding: Set([betaGet?.id].compactMap { $0 })
            )
            #expect(reload != nil)
            if let reload {
                betaHub.complete(reload.id, json: mdpResponseJSON(mdpListBOnly, regressionCount: 1))
            }
            #expect(await waitForProposalsFlag(newDecisionFlag))
            _ = await newDecisionTask.result
            #expect(model.proposals.map { $0.id.rawValue } == ["prop-b"])
            #expect(model.deciding.isEmpty)
            #expect(model.lastAppliedRun == nil)
            #expect(recorder.approvedRunIDs.isEmpty)
            #expect(recorder.memoryChanges == 0)
        }
    }

    @Test func sourceURLValidationRejectsUnsafeLinks() {
        let validRelative: [(href: String, conversation: String, item: String?)] = [
            ("/persona/conv-1", "conv-1", nil),
            ("/persona/conv-1?machine=mac-1", "conv-1", nil),
            ("/persona/conv-1?machine=mac-1&at=msg-42", "conv-1", "msg-42"),
            ("/persona/conv-1?machine=mac-1&manager=2&at=segment%3Atwo%3A4", "conv-1", "segment:two:4"),
            ("/persona/conv-1?at=msg-1#latest", "conv-1", "msg-1"),
            ("/persona/conv%201?at=msg-1", "conv 1", "msg-1")
        ]
        for item in validRelative {
            let url = MemoryDreamProposalSourceURL.safeURL(item.href)
            #expect(url == URL(string: "persona://open" + item.href), "valid relative link rejected: \(item.href)")
            if let url {
                #expect(HubPageLink.appPage(url)?.page == .conversation(id: item.conversation, item: item.item))
            }
        }
        let valid = [
            "http://example.com",
            "https://example.com/path?x=1#frag",
            "https://example.com:8443/a%20b",
            "https://EXAMPLE.com/Path",
            "http://127.0.0.1:8080/x",
            "https://example.com/%E4%B8%AD"
        ]
        for href in valid {
            #expect(MemoryDreamProposalSourceURL.safeURL(href) != nil, "valid link rejected: \(href)")
        }
        let invalid = [
            "",
            "javascript:alert(1)",
            "data:text/plain,hi",
            "file:///tmp/x",
            "ftp://example.com/x",
            "tel:1234",
            "mailto:a@b.com",
            "persona://open/persona/conv-1",
            "//example.com/x",
            "//evil.com/persona/conv-1",
            "/relative/path",
            "/settings",
            "/s/mac/sess",
            "/persona",
            "/persona/",
            "/persona/?at=1",
            "/persona/new",
            "/persona/.",
            "/persona/..",
            "/persona/%2e",
            "/persona/%2e%2e",
            "/persona/..%2fsettings",
            "/persona/conv/extra",
            "/persona/../settings",
            "/persona/conv/../../etc/passwd",
            "/persona/a%2fb",
            "/persona/a%2Fb",
            "/persona/a%5cb",
            "/persona//conv",
            "/persona/conv\\evil",
            "/persona/conv?at=a%0Ab",
            "/persona/conv?at=a%0Db",
            "/persona/conv?at=a%00b",
            "/persona/conv?at=a\nb",
            "/persona/conv?at=a%ZZb",
            "/persona/conv a",
            " /persona/conv",
            "/persona/conv ",
            "https://",
            "https:///path",
            "https://user:pass@example.com/path",
            "https://user@example.com/path",
            "https://user%3Apass@example.com/path",
            "https://example.com/a%0Ab",
            "https://example.com/a%0Db",
            "https://example.com/a%00b",
            "https://example.com/a%7Fb",
            "https://example.com/a%1Fb",
            "https://example.com/a%C2%80b",
            "https://example.com/a%FFb",
            "https://example.com/a%ZZb",
            "https://example.com/a%2",
            "https://example.com/a%b",
            "https://example.com/a\nb",
            "https://example.com/a\tb",
            "https://example.com/a b",
            " https://example.com/a",
            "https://example.com/a ",
            "https://example.com\\evil",
            "https://example.com/%0d%0aSet-Cookie:x"
        ]
        for href in invalid {
            #expect(MemoryDreamProposalSourceURL.safeURL(href) == nil, "unsafe link accepted: \(href)")
        }
    }

    @Test func detailSheetWrapsNavigationStackForTitleAndClose() throws {
        let proposalsURL = Self.repoRoot.appending(path: "apple/Persona/Views/Settings/MemoryDreamProposals.swift")
        let proposalsSource = try String(contentsOf: proposalsURL, encoding: .utf8)
        let detailStart = try #require(proposalsSource.range(of: "struct MemoryDreamProposalDetail: View"))
        let detailSource = String(proposalsSource[detailStart.lowerBound...])
        let navRange = try #require(detailSource.range(of: "NavigationStack {"))
        let listRange = try #require(detailSource.range(of: "List {"))
        let titleRange = try #require(detailSource.range(of: #".pageTitle(String(localized: "Memory Organization Details"))"#))
        let closeRange = try #require(detailSource.range(of: "SheetClose(disabled:"))
        #expect(navRange.lowerBound < listRange.lowerBound)
        #expect(listRange.lowerBound < titleRange.lowerBound)
        #expect(titleRange.lowerBound < closeRange.lowerBound)
    }

    @Test func readingContentIsRestrictedToProposalProseOnly() throws {
        let proposalsURL = Self.repoRoot.appending(path: "apple/Persona/Views/Settings/MemoryDreamProposals.swift")
        let proposalsSource = try String(contentsOf: proposalsURL, encoding: .utf8)
        let occurrences = proposalsSource.components(separatedBy: ".readingContent()").count - 1
        #expect(occurrences == 4, "expected .readingContent() on exactly 4 prose texts, found \(occurrences)")
        #expect(proposalsSource.range(of: #"\}\s*\.readingContent\(\)"#, options: .regularExpression) == nil)
        #expect(proposalsSource.range(of: #"Text\(verbatim:\s*before\)[^\n]*\.readingContent\(\)"#, options: .regularExpression) != nil)
        #expect(proposalsSource.range(of: #"Text\(verbatim:\s*proposal\.after\)[^\n]*\.readingContent\(\)"#, options: .regularExpression) != nil)
        #expect(proposalsSource.range(of: #"Text\(verbatim:\s*pair\.before\)[^\n]*\.readingContent\(\)"#, options: .regularExpression) != nil)
        #expect(proposalsSource.range(of: #"Text\(verbatim:\s*pair\.after\)[^\n]*\.readingContent\(\)"#, options: .regularExpression) != nil)
    }

    @Test func filterSafeKeepsHubRelativePersonaSourcesAndDropsUnsafeOnes() {
        let sources = [
            MemoryDreamSource(href: "/persona/conv-42?machine=mac-1&at=msg-7", kind: .message, label: "Weekly Sync"),
            MemoryDreamSource(href: "/persona/conv-99?machine=mac-1", kind: .conversation, label: "Design Review"),
            MemoryDreamSource(href: "javascript:alert(1)", kind: .conversation, label: "Bad Scheme"),
            MemoryDreamSource(href: "//evil.example/persona/conv-1", kind: .conversation, label: "Proto Relative"),
            MemoryDreamSource(href: "/persona/../settings", kind: .conversation, label: "Traversal"),
            MemoryDreamSource(href: "file:///etc/passwd", kind: .conversation, label: "File URL"),
            MemoryDreamSource(href: "https://example.com/notes", kind: .conversation, label: "Web Note")
        ]
        let kept = MemoryDreamProposalSourceURL.filterSafe(sources)
        #expect(kept.map(\.href) == [
            "/persona/conv-42?machine=mac-1&at=msg-7",
            "/persona/conv-99?machine=mac-1",
            "https://example.com/notes"
        ])
    }

    #if canImport(UIKit)
    @Test @MainActor func detailSheetRendersNavigationBarTitleCloseButtonAndRelativeSources() async throws {
        let proposalJSON = """
        {
          "id": "prop-detail-ui",
          "scope": "entity_style",
          "status": "pending",
          "entity_label": "Weekly Engineering Notes",
          "summary": "Keep action items concise and list owners first.",
          "before": "Earlier summary noted owners at the end of long paragraphs.",
          "after": "List each action item on one line starting with the owner and due date.",
          "pairs": [
            {
              "before": "We should follow up on caching next week (Alex).",
              "after": "Alex: benchmark cache hit rate by Tuesday."
            }
          ],
          "regression": {
            "status": "ready",
            "pass": 8,
            "hard_block": 0
          },
          "sources": [
            {
              "kind": "message",
              "href": "/persona/conv-42?machine=mac-1&at=msg-7",
              "label": "Main Chat - Tuesday Sync"
            },
            {
              "kind": "conversation",
              "href": "javascript:alert(1)",
              "label": "Blocked Source"
            }
          ]
        }
        """
        let proposal = try JSON.decoder.decode(MemoryDreamProposal.self, from: Data(proposalJSON.utf8))
        let model = MemoryDreamProposalsModel()
        var closed = false

        let rootView = MemoryDreamProposalDetail(proposal: proposal, model: model) {
            closed = true
        }
        .environment(\.dynamicTypeSize, .xxxLarge)
        .environment(\.readingTypeSize, .accessibility5)

        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let host = UIHostingController(rootView: rootView)
        let window = UIWindow(windowScene: scene)
        window.frame = CGRect(x: 0, y: 0, width: 375, height: 667)
        window.rootViewController = host
        window.makeKeyAndVisible()
        defer {
            window.isHidden = true
            window.rootViewController = nil
        }
        host.view.setNeedsLayout()
        host.view.layoutIfNeeded()
        try await Task.sleep(for: .milliseconds(350))

        func allViews(in root: UIView) -> [UIView] {
            [root] + root.subviews.flatMap { allViews(in: $0) }
        }
        func allControllers(in root: UIViewController) -> [UIViewController] {
            [root] + root.children.flatMap { allControllers(in: $0) }
        }

        let controllers = allControllers(in: host)
        let navController = try #require(controllers.compactMap { $0 as? UINavigationController }.first)
        let navBar = navController.navigationBar
        #expect(!navBar.isHidden)
        #expect(navBar.frame.height > 0)
        #expect(navController.topViewController?.navigationItem.title == String(localized: "Memory Organization Details"))

        let views = allViews(in: window)
        let navItem = navController.topViewController?.navigationItem
        let barItems = (navItem?.leftBarButtonItems ?? [])
            + (navItem?.leadingItemGroups.flatMap(\.barButtonItems) ?? [])
        let closeControl = views.first(where: { $0.accessibilityIdentifier == "sheet-close" })
        let closeBarItem = barItems.first(where: { $0.accessibilityIdentifier == "sheet-close" }) ?? barItems.first
        #expect(closeControl != nil || closeBarItem != nil, "expected visible SheetClose button in navigation bar")
        if let control = closeControl as? UIControl {
            control.sendActions(for: .touchUpInside)
            try await Task.sleep(for: .milliseconds(100))
            #expect(closed, "tapping SheetClose should invoke close action")
        } else if let item = closeBarItem, let action = item.action {
            UIApplication.shared.sendAction(action, to: item.target, from: item, for: nil)
            try await Task.sleep(for: .milliseconds(100))
            #expect(closed, "activating left bar button item should invoke close action")
        } else if let item = closeBarItem, let customControl = item.customView.flatMap({ allViews(in: $0).compactMap { $0 as? UIControl }.first }) {
            customControl.sendActions(for: .touchUpInside)
            try await Task.sleep(for: .milliseconds(100))
            #expect(closed, "tapping custom SheetClose control should invoke close action")
        } else {
            Issue.record("could not activate SheetClose control in navigation bar")
        }
    }

    @Test @MainActor func offListArchivedSourceLooksUpOwningHubAndOpens() async throws {
        let hub = FakeHub()
        let archivedRow = """
        {"machine_id":"mac-1","session_id":"conv-archived","title":"Archived Sync","assistant":true,"archived":true,"manager":"secondary"}
        """
        hub.on("GET", "/api/v1/sessions") { request in
            if request.query["machine_id"] == "mac-1", request.query["session_id"] == "conv-archived" {
                return Data(#"{"sessions":[\#(archivedRow)],"total":1,"revision":"r1","has_more":false}"#.utf8)
            }
            return Data(#"{"sessions":[],"total":0,"revision":"r1","has_more":false}"#.utf8)
        }
        let folder = FileManager.default.temporaryDirectory.appending(path: "mdp-offlist-single-" + UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }
        let app = AppModel(stateFolder: folder)
        var client = hub.client
        client.sessionLookup = true
        client.agentSessionArchives = true
        app.apiForTests = client
        app.linkHooksForTests = (transport: try #require(client.transport), socket: { SyncSocket() })
        app.connectOnly(ServerConfig(url: hub.url, token: "fixture"))
        let group = try #require(app.hub?.group)
        #expect(app.allSessions.isEmpty)

        let source = MemoryDreamSource(
            href: "/persona/conv-archived?machine=mac-1&manager=secondary&at=msg-7",
            kind: .message,
            label: "Archived Sync"
        )
        let opener = MemoryDreamProposalSourceOpener()
        var closed = false
        var missingSource = false
        opener.open(source, app: app, preferredHub: group) { result in
            switch result {
            case .opened: closed = true
            case .unavailable: missingSource = true
            case .openExternally, .cancelled: break
            }
        }
        let task = try #require(opener.inFlightTask)
        let result = await task.value

        let expectedKey = SessionKey(group: group, machineID: "mac-1", sessionID: "conv-archived")
        let lookups = hub.sent("GET", "/api/v1/sessions")
        #expect(result == .opened)
        #expect(lookups.count == 1)
        #expect(lookups.first?.query["machine_id"] == "mac-1")
        #expect(lookups.first?.query["session_id"] == "conv-archived")
        #expect(lookups.first?.query["include_archived"] == "1")
        #expect(app.assistantCurrent == expectedKey)
        #expect(app.assistantItemManagers[expectedKey] == "secondary")
        #expect(app.messageJump?.key == expectedKey)
        #expect(app.messageJump?.item == "msg-7")
        #expect(app.selectedTab == .assistant)
        #expect(app.session(expectedKey)?.title == "Archived Sync")
        #expect(closed)
        #expect(!missingSource)
    }

    @Test @MainActor func offListSourceLookupQueriesOwningHubInMultiHubAndOpensArchivedConversation() async throws {
        let hubA = FakeHub(url: mdpAlphaURL)
        let hubB = FakeHub(url: mdpBetaURL)
        let archivedRow = """
        {"machine_id":"mac-b","session_id":"conv-b-old","title":"Old Hub B Chat","assistant":true,"archived":true,"manager":"mgr-b"}
        """
        hubA.on("GET", "/api/v1/sessions", json: #"{"sessions":[],"total":0,"revision":"a1","has_more":false}"#)
        hubB.on("GET", "/api/v1/sessions") { request in
            if request.query["machine_id"] == "mac-b", request.query["session_id"] == "conv-b-old" {
                return Data(#"{"sessions":[\#(archivedRow)],"total":1,"revision":"b1","has_more":false}"#.utf8)
            }
            return Data(#"{"sessions":[],"total":0,"revision":"b1","has_more":false}"#.utf8)
        }

        let suite = "persona.mdp.multihub.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }
        let folder = FileManager.default.temporaryDirectory.appending(path: "mdp-multihub-" + UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }

        let app = AppModel(stateFolder: folder)
        let pinsA = PinsStore(deps: .init(api: { nil }, report: { _ in }, defaults: defaults, suffix: "a"))
        let pinsB = PinsStore(deps: .init(api: { nil }, report: { _ in }, defaults: defaults, suffix: "b"))
        let linkA = HubLink(group: "hub-a", config: ServerConfig(url: hubA.url, token: "ta"), pins: pinsA)
        let linkB = HubLink(group: "hub-b", config: ServerConfig(url: hubB.url, token: "tb"), pins: pinsB)
        defer {
            linkA.live.disconnect()
            linkB.live.disconnect()
        }
        linkA.transportForTests = hubA.client.transport
        linkA.received(HubHello(features: ["sessions_lookup", "agent_session_archives"]))
        linkB.transportForTests = hubB.client.transport
        linkB.received(HubHello(features: ["sessions_lookup", "agent_session_archives"]))
        app.links = [linkA, linkB]
        app.selectHub("hub-a")

        let opener = MemoryDreamProposalSourceOpener()
        var outcomes: [MemoryDreamProposalSourceOpenResult] = []
        let source = MemoryDreamSource(
            href: "/persona/conv-b-old?machine=mac-b&manager=mgr-b&at=msg-9",
            kind: .message,
            label: "Old Hub B Chat"
        )
        opener.open(source, app: app, preferredHub: "hub-b") { outcomes.append($0) }
        let task = try #require(opener.inFlightTask)
        let result = await task.value

        let expectedKey = SessionKey(group: "hub-b", machineID: "mac-b", sessionID: "conv-b-old")
        #expect(result == .opened)
        #expect(outcomes == [.opened])
        #expect(!opener.resolving)
        #expect(hubA.sent("GET", "/api/v1/sessions").isEmpty)
        let lookupsB = hubB.sent("GET", "/api/v1/sessions")
        #expect(lookupsB.count == 1)
        #expect(lookupsB.first?.query["machine_id"] == "mac-b")
        #expect(lookupsB.first?.query["session_id"] == "conv-b-old")
        #expect(lookupsB.first?.query["include_archived"] == "1")
        #expect(app.assistantCurrent == expectedKey)
        #expect(app.assistantItemManagers[expectedKey] == "mgr-b")
        #expect(app.messageJump?.key == expectedKey)
        #expect(app.messageJump?.item == "msg-9")
        #expect(app.selectedTab == .assistant)
        #expect(app.session(expectedKey)?.title == "Old Hub B Chat")
        #expect(app.allSessions.isEmpty)
    }

    @Test @MainActor func offListSourceLookupFailureAndMissingMachineReportUnavailable() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: "mdp-offlist-fail-" + UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }

        // 1. Missing session on hub (empty sessions + 404 info) -> unavailable.
        let missingHub = FakeHub()
        missingHub.on("GET", "/api/v1/sessions", json: #"{"sessions":[],"total":0,"revision":"r1","has_more":false}"#)
        missingHub.on("GET", "/api/v1/sessions/mac-1/conv-gone/info") { _ in
            throw APIError(status: 404, message: "", rawBody: Data(#"{"code":"not_found"}"#.utf8))
        }
        let app = AppModel(stateFolder: folder)
        var client = missingHub.client
        client.sessionLookup = true
        client.agentSessionArchives = true
        app.apiForTests = client
        app.linkHooksForTests = (transport: try #require(client.transport), socket: { SyncSocket() })
        app.connectOnly(ServerConfig(url: missingHub.url, token: "fixture"))

        let opener = MemoryDreamProposalSourceOpener()
        var outcomes: [MemoryDreamProposalSourceOpenResult] = []
        opener.open(
            MemoryDreamSource(href: "/persona/conv-gone?machine=mac-1&at=msg-1", kind: .message, label: "Gone"),
            app: app
        ) { outcomes.append($0) }
        _ = await opener.inFlightTask?.value
        #expect(outcomes == [.unavailable])
        #expect(!opener.resolving)
        #expect(app.assistantCurrent == nil)
        #expect(app.messageJump == nil)

        // 2. Network error during lookup -> unavailable.
        missingHub.on("GET", "/api/v1/sessions") { _ in
            throw APIError(status: 500, message: "boom")
        }
        outcomes.removeAll()
        opener.open(
            MemoryDreamSource(href: "/persona/conv-err?machine=mac-1", kind: .conversation, label: "Err"),
            app: app
        ) { outcomes.append($0) }
        _ = await opener.inFlightTask?.value
        #expect(outcomes == [.unavailable])
        #expect(app.assistantCurrent == nil)

        // 3. Deleted row returned by hub -> unavailable.
        missingHub.on("GET", "/api/v1/sessions", json: #"{"sessions":[{"machine_id":"mac-1","session_id":"conv-del","assistant":true,"deleted":true}],"total":1,"revision":"r2","has_more":false}"#)
        outcomes.removeAll()
        opener.open(
            MemoryDreamSource(href: "/persona/conv-del?machine=mac-1", kind: .conversation, label: "Deleted"),
            app: app
        ) { outcomes.append($0) }
        _ = await opener.inFlightTask?.value
        #expect(outcomes == [.unavailable])
        #expect(app.assistantCurrent == nil)

        // 4. Missing machine query on off-list source -> unavailable without issuing lookup.
        let beforeCount = missingHub.sent("GET", "/api/v1/sessions").count
        outcomes.removeAll()
        opener.open(
            MemoryDreamSource(href: "/persona/conv-nomachine?at=msg-2", kind: .message, label: "No Machine"),
            app: app
        ) { outcomes.append($0) }
        #expect(opener.inFlightTask == nil)
        #expect(outcomes == [.unavailable])
        #expect(missingHub.sent("GET", "/api/v1/sessions").count == beforeCount)
    }

    @Test @MainActor func offListSourceLookupEnforcesSingleFlightAndCancelsOnCloseOrHubSwitch() async throws {
        let manual = ManualProposalsHub(url: mdpAlphaURL)
        let folder = FileManager.default.temporaryDirectory.appending(path: "mdp-offlist-race-" + UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }

        let app = AppModel(stateFolder: folder)
        var client = manual.client
        client.sessionLookup = true
        client.agentSessionArchives = true
        app.apiForTests = client
        app.linkHooksForTests = (transport: try #require(client.transport), socket: { SyncSocket() })
        app.connectOnly(ServerConfig(url: manual.url, token: "fixture"))

        let opener = MemoryDreamProposalSourceOpener()
        var outcomes: [MemoryDreamProposalSourceOpenResult] = []
        let source = MemoryDreamSource(href: "/persona/conv-race?machine=mac-1&at=msg-3", kind: .message, label: "Race")

        // Rapid double tap: second call while in flight must not send a second request.
        opener.open(source, app: app) { outcomes.append($0) }
        opener.open(source, app: app) { outcomes.append($0) }
        let pendingFirst = try #require(await waitForNewProposalsPending(manual, method: "GET", path: "/api/v1/sessions", excluding: []))
        #expect(manual.sentCount("GET", path: "/api/v1/sessions") == 1)
        #expect(opener.resolving)

        // Rapid close / cancel before response arrives: cancelled cleanly, no open, no unavailable alert.
        let cancelledTask = try #require(opener.inFlightTask)
        opener.cancel()
        #expect(!opener.resolving)
        #expect(opener.inFlightTask == nil)
        manual.complete(
            pendingFirst.id,
            json: #"{"sessions":[{"machine_id":"mac-1","session_id":"conv-race","assistant":true,"archived":true}],"total":1,"revision":"r1","has_more":false}"#
        )
        let cancelOutcome = await cancelledTask.value
        #expect(cancelOutcome == .cancelled)
        #expect(outcomes.isEmpty)
        #expect(app.assistantCurrent == nil)
        #expect(app.messageJump == nil)

        // Hub switched while lookup is in flight: stale response must not open on the new hub.
        let seenIDs: Set<Int> = [pendingFirst.id]
        opener.open(source, app: app) { outcomes.append($0) }
        let pendingSecond = try #require(await waitForNewProposalsPending(manual, method: "GET", path: "/api/v1/sessions", excluding: seenIDs))
        let switchedTask = try #require(opener.inFlightTask)
        var switchedClient = ManualProposalsHub(url: mdpBetaURL).client
        switchedClient.sessionLookup = true
        switchedClient.agentSessionArchives = true
        app.apiForTests = switchedClient
        manual.complete(
            pendingSecond.id,
            json: #"{"sessions":[{"machine_id":"mac-1","session_id":"conv-race","assistant":true,"archived":true}],"total":1,"revision":"r2","has_more":false}"#
        )
        let switchOutcome = await switchedTask.value
        #expect(switchOutcome == .unavailable)
        #expect(outcomes == [.unavailable])
        #expect(app.assistantCurrent == nil)
    }
    #endif

    @Test func designSystemAndWiringSourceRules() throws {
        let proposalsURL = Self.repoRoot.appending(path: "apple/Persona/Views/Settings/MemoryDreamProposals.swift")
        let proposalsSource = try String(contentsOf: proposalsURL, encoding: .utf8)
        let compact = proposalsSource.replacingOccurrences(of: #"\s+"#, with: " ", options: .regularExpression)

        #expect(proposalsSource.contains("SheetClose(disabled:"))
        #expect(proposalsSource.contains("Text(verbatim: proposal.entityLabel)"))
        #expect(proposalsSource.contains("Text(verbatim: proposal.summary)"))
        #expect(proposalsSource.contains("Text(verbatim: proposal.after)"))
        #expect(proposalsSource.contains("Text(verbatim: pair.before)"))
        #expect(proposalsSource.contains("Text(verbatim: pair.after)"))
        #expect(proposalsSource.range(of: #"(?<![A-Za-z])Text\(proposal\."#, options: .regularExpression) == nil)
        #expect(proposalsSource.contains("scheme == \"http\" || scheme == \"https\""))
        #expect(proposalsSource.contains("guard let url = MemoryDreamProposalSourceURL.safeURL(source.href) else {"))
        #expect(proposalsSource.contains("app.openOwnLink(url, preferring: preferredHub)"))
        #expect(proposalsSource.contains("api.sessionListDetailAnswer(key, title: \"\", includingArchived: true)"))
        #expect(proposalsSource.contains("sourceOpener.open(source, app: app, preferredHub: preferredHub)"))
        #expect(proposalsSource.contains("MemoryDreamProposalDetail(proposal: selection.proposal, model: model, preferredHub: scope.hub)"))
        #expect(proposalsSource.contains(".disabled(sourceOpener.resolving)"))
        #expect(proposalsSource.contains(".onDisappear { sourceOpener.cancel() }"))
        #expect(proposalsSource.contains(".onChange(of: proposal.id) { _, _ in sourceOpener.cancel() }"))
        #expect(proposalsSource.contains(".onChange(of: preferredHub) { _, _ in sourceOpener.cancel() }"))
        #expect(proposalsSource.contains("sourceOpener.cancel()"))
        #expect(proposalsSource.contains("components.user == nil"))
        #expect(proposalsSource.contains("components.password == nil"))
        #expect(proposalsSource.contains("percentEscapesAreWellFormed(href)"))
        #expect(proposalsSource.contains("if proposal.scope == .globalBoundary"))
        #expect(proposalsSource.contains(".alert(\"Approve\""))
        #expect(proposalsSource.contains("model.pendingConfirmation != nil"))
        #expect(proposalsSource.contains("model.confirmPendingGlobalApproval()"))
        #expect(proposalsSource.contains("model.requestGlobalConfirmation(for: proposal.id)"))
        #expect(proposalsSource.contains("MemoryDreamProposalActionRules.isActionable(proposal)"))
        #expect(proposalsSource.contains("error: model.decisionErrors[proposal.id]?.error"))
        #expect(proposalsSource.contains(".readingContent()"))

        #expect(compact.contains("Button(\"Retry\") { retry() } .tapTargetHeight()"))
        #expect(compact.contains("Button(\"Details\") { expand() } .tapTargetHeight()"))
        #expect(compact.contains("Button(\"Reject\", role: .destructive) { confirm() } .disabled(busy || model.readOnly || !actionable) .tapTargetHeight()"))
        #expect(compact.contains("Button(\"Approve\") { approve() } .disabled(busy || approveBlocked || model.readOnly) .tapTargetHeight()"))
        #expect(compact.contains("Button(sourceText(source)) { expand(source) } .lineLimit(1) .tapTargetHeight(alignment: .leading)"))

        let proactiveURL = Self.repoRoot.appending(path: "apple/Persona/Views/Settings/AssistantProactiveViews.swift")
        let proactiveSource = try String(contentsOf: proactiveURL, encoding: .utf8)
        #expect(proactiveSource.contains("MemoryDreamProposalsSection(model: dreamProposals, scope: proposalsScope, api: model.api)"))
        #expect(proactiveSource.contains("MemoryDreamProposalsVisibilityWatcher("))
        #expect(proactiveSource.contains("dreamProposals.onApprovedRun"))
        #expect(proactiveSource.contains("dreamProposals.onMemoryChanged"))
        #expect(proactiveSource.contains("proposals.updateVisibility("))
        #expect(proactiveSource.contains("dreamProposals.observe"))
        #expect(proactiveSource.contains("dreamProposals.reset()"))
        #expect(proactiveSource.contains("VisibleScenePolicy.permits(scenePhase)"))
        #expect(proactiveSource.contains("proposalsVisibility"))
        #expect(proactiveSource.contains("proposalsScope"))
    }

    @Test func loadTicketAndLoadingClearOnCancellationAfterGetReturns() async throws {
        // 1. Pull-to-refresh recovers after a cancelled load returns past the GET.
        let refreshHub = ManualProposalsHub(url: mdpAlphaURL)
        let refreshModel = makeProposalsModel(refreshHub)
        let (firstTask, firstFlag) = startProposalsTask {
            await refreshModel.load(scope: Self.alphaScope, api: refreshHub.client)
        }
        let firstGet = try #require(await waitForNewProposalsPending(refreshHub, method: "GET", path: mdpPath, excluding: []))
        #expect(refreshModel.loading)
        firstTask.cancel()
        refreshHub.complete(firstGet.id, json: mdpResponseJSON(mdpListA, regressionCount: 2))
        #expect(await waitForProposalsFlag(firstFlag))
        _ = await firstTask.result
        #expect(!refreshModel.loading, "cancelled early-return must clear loading")
        #expect(!refreshModel.loaded)
        #expect(refreshModel.proposals.isEmpty)

        let (retryTask, retryFlag) = startProposalsTask {
            await refreshModel.load(scope: Self.alphaScope, api: refreshHub.client)
        }
        let retryGet = await waitForNewProposalsPending(refreshHub, method: "GET", path: mdpPath, excluding: [firstGet.id])
        #expect(retryGet != nil, "pull-to-refresh must issue a new GET instead of coalescing behind a stale ticket")
        if let retryGet {
            refreshHub.complete(retryGet.id, json: mdpResponseJSON(mdpListA, regressionCount: 2))
        }
        #expect(await waitForProposalsFlag(retryFlag))
        _ = await retryTask.result
        #expect(refreshModel.loaded)
        #expect(!refreshModel.loading)
        #expect(refreshModel.proposals.map(\.id.rawValue) == ["prop-a", "prop-b"])

        // 2. Visibility transitions recover after a cancelled load returns past the GET.
        let visibilityHub = ManualProposalsHub(url: mdpAlphaURL)
        let visibilityModel = makeProposalsModel(visibilityHub)
        await visibilityModel.updateVisibility(mounted: true, tabActive: true, sceneActive: false, scope: Self.alphaScope, api: visibilityHub.client)
        let (visTask, visFlag) = startProposalsTask {
            await visibilityModel.updateVisibility(sceneActive: true, scope: Self.alphaScope, api: visibilityHub.client)
        }
        let visFirstGet = try #require(await waitForNewProposalsPending(visibilityHub, method: "GET", path: mdpPath, excluding: []))
        visTask.cancel()
        visibilityHub.complete(visFirstGet.id, json: mdpResponseJSON(mdpListA, regressionCount: 1))
        #expect(await waitForProposalsFlag(visFlag))
        _ = await visTask.result
        #expect(!visibilityModel.loading)

        await visibilityModel.updateVisibility(tabActive: false, scope: Self.alphaScope, api: visibilityHub.client)
        let (visRecoverTask, visRecoverFlag) = startProposalsTask {
            await visibilityModel.updateVisibility(tabActive: true, scope: Self.alphaScope, api: visibilityHub.client)
        }
        let visSecondGet = await waitForNewProposalsPending(visibilityHub, method: "GET", path: mdpPath, excluding: [visFirstGet.id])
        #expect(visSecondGet != nil, "visibility update must issue a fresh GET after cancelled early-return")
        if let visSecondGet {
            visibilityHub.complete(visSecondGet.id, json: mdpResponseJSON(mdpListB, regressionCount: 1))
        }
        #expect(await waitForProposalsFlag(visRecoverFlag))
        _ = await visRecoverTask.result
        #expect(visibilityModel.loaded)
        #expect(!visibilityModel.loading)
        #expect(visibilityModel.proposals.map(\.id.rawValue) == ["prop-b", "prop-c"])

        // 3. Subsequent observe polling recovers after a cancelled observe returns past the GET.
        let pollHub = ManualProposalsHub(url: mdpAlphaURL)
        let pollModel = makeProposalsModel(pollHub)
        let (obsTask1, obsFlag1) = startProposalsTask {
            await pollModel.observe(scope: Self.alphaScope, api: pollHub.client)
        }
        let pollFirstGet = try #require(await waitForNewProposalsPending(pollHub, method: "GET", path: mdpPath, excluding: []))
        obsTask1.cancel()
        pollHub.complete(pollFirstGet.id, json: mdpResponseJSON(mdpListA, regressionCount: 1))
        #expect(await waitForProposalsFlag(obsFlag1))
        _ = await obsTask1.result
        #expect(!pollModel.loading)

        let (obsTask2, obsFlag2) = startProposalsTask {
            await pollModel.observe(scope: Self.alphaScope, api: pollHub.client)
        }
        let pollSecondGet = await waitForNewProposalsPending(pollHub, method: "GET", path: mdpPath, excluding: [pollFirstGet.id])
        #expect(pollSecondGet != nil, "later observe loop must issue a fresh GET instead of coalescing behind a stale ticket")
        if let pollSecondGet {
            pollHub.complete(pollSecondGet.id, json: mdpResponseJSON(mdpListAOnlyA, regressionCount: 0))
        }
        #expect(await pumpProposals({ pollModel.loaded && !pollModel.loading }))
        obsTask2.cancel()
        #expect(await waitForProposalsFlag(obsFlag2))
        _ = await obsTask2.result
        #expect(pollModel.proposals.map(\.id.rawValue) == ["prop-a"])
    }

    @Test func cancelledLoadWithQueuedTrailingLoadClearsTicketAndRecovers() async throws {
        let hub = ManualProposalsHub(url: mdpAlphaURL)
        let model = makeProposalsModel(hub)

        let (firstTask, firstFlag) = startProposalsTask {
            await model.load(scope: Self.alphaScope, api: hub.client)
        }
        let firstGet = try #require(await waitForNewProposalsPending(hub, method: "GET", path: mdpPath, excluding: []))
        #expect(model.loading)

        let (coalescedTask, coalescedFlag) = startProposalsTask {
            await model.load(scope: Self.alphaScope, api: hub.client)
        }
        #expect(await waitForProposalsFlag(coalescedFlag))
        _ = await coalescedTask.result
        #expect(hub.sentCount("GET", path: mdpPath) == 1)

        firstTask.cancel()
        hub.complete(firstGet.id, json: mdpResponseJSON(mdpListA, regressionCount: 1))
        #expect(await waitForProposalsFlag(firstFlag))
        _ = await firstTask.result

        #expect(!model.loading, "cancelled load with queued trailing flag must clear loading")
        #expect(hub.sentCount("GET", path: mdpPath) == 1, "cancelled task must not launch a doomed trailing GET")

        let (freshTask, freshFlag) = startProposalsTask {
            await model.load(scope: Self.alphaScope, api: hub.client)
        }
        let freshGet = await waitForNewProposalsPending(hub, method: "GET", path: mdpPath, excluding: [firstGet.id])
        #expect(freshGet != nil, "fresh load after cancelled trailing load must issue a GET")
        if let freshGet {
            hub.complete(freshGet.id, json: mdpResponseJSON(mdpListB, regressionCount: 1))
        }
        #expect(await waitForProposalsFlag(freshFlag))
        _ = await freshTask.result
        #expect(hub.sentCount("GET", path: mdpPath) == 2, "stale trailing flag must not cause a duplicate GET")
        #expect(model.loaded)
        #expect(!model.loading)
        #expect(model.proposals.map(\.id.rawValue) == ["prop-b", "prop-c"])
    }

    @Test func staleCancelledLoadDoesNotClearNewerTicketOrLoading() async throws {
        // 1. Scope switch + newer load in flight: stale cancelled load must not clear newer ticket or loading.
        let hubA = ManualProposalsHub(url: mdpAlphaURL, firstID: 100)
        let hubB = ManualProposalsHub(url: mdpBetaURL, firstID: 200)
        let model = MemoryDreamProposalsModel(
            deps: AssistantDeps(api: { nil }, report: { _ in }, toast: { _ in }, open: { _ in })
        )

        let (oldTask, oldFlag) = startProposalsTask {
            await model.load(scope: Self.alphaScope, api: hubA.client)
        }
        let oldGet = try #require(await waitForNewProposalsPending(hubA, method: "GET", path: mdpPath, excluding: []))
        #expect(model.loading)

        let (newTask, newFlag) = startProposalsTask {
            await model.load(scope: Self.betaScope, api: hubB.client)
        }
        let newGet = try #require(await waitForNewProposalsPending(hubB, method: "GET", path: mdpPath, excluding: []))
        #expect(model.loading)

        oldTask.cancel()
        hubA.complete(oldGet.id, json: mdpResponseJSON(mdpListA, regressionCount: 2))
        #expect(await waitForProposalsFlag(oldFlag))
        _ = await oldTask.result

        #expect(model.loading, "stale cancelled load must not clear newer scope loading state")
        let (coalescedTask, coalescedFlag) = startProposalsTask {
            await model.load(scope: Self.betaScope, api: hubB.client)
        }
        let coalescedSettled = await waitForProposalsFlag(coalescedFlag)
        #expect(coalescedSettled, "stale cancelled load must not clear newer activeLoadTicket")
        if !coalescedSettled {
            coalescedTask.cancel()
            for req in hubB.pending where req.id != newGet.id {
                hubB.complete(req.id, error: URLError(.cancelled))
            }
        }
        _ = await coalescedTask.result
        #expect(hubB.sentCount("GET", path: mdpPath) == 1, "stale cancelled load must not clear newer activeLoadTicket")

        hubB.complete(newGet.id, json: mdpResponseJSON(mdpListB, regressionCount: 1))
        if let trailingGet = await waitForNewProposalsPending(hubB, method: "GET", path: mdpPath, excluding: [newGet.id]) {
            hubB.complete(trailingGet.id, json: mdpResponseJSON(mdpListBOnly, regressionCount: 0))
        }
        if !(await waitForProposalsFlag(newFlag)) {
            newTask.cancel()
            for req in hubB.pending { hubB.complete(req.id, error: URLError(.cancelled)) }
        }
        _ = await newTask.result
        #expect(model.loaded)
        #expect(!model.loading)
        #expect(model.proposals.map(\.id.rawValue) == ["prop-b"])

        // 2. Same-scope decision reload takeover: stale cancelled load must not clear decision reload ticket.
        let sameHub = ManualProposalsHub(url: mdpAlphaURL, firstID: 300)
        let sameModel = makeProposalsModel(sameHub)
        let (seedTask, seedFlag) = startProposalsTask {
            await sameModel.load(scope: Self.alphaScope, api: sameHub.client)
        }
        let seedGet = try #require(await waitForNewProposalsPending(sameHub, method: "GET", path: mdpPath, excluding: []))
        sameHub.complete(seedGet.id, json: mdpResponseJSON(mdpListA, regressionCount: 1))
        #expect(await waitForProposalsFlag(seedFlag))
        _ = await seedTask.result

        let (staleTask, staleFlag) = startProposalsTask {
            await sameModel.load(scope: Self.alphaScope, api: sameHub.client)
        }
        let staleGet = try #require(await waitForNewProposalsPending(sameHub, method: "GET", path: mdpPath, excluding: [seedGet.id]))

        let (decideTask, decideFlag) = startProposalsTask {
            await sameModel.decide(MemoryDreamProposalID("prop-a"), action: .reject)
        }
        let postReq = try #require(await waitForNewProposalsPending(sameHub, method: "POST", path: "\(mdpPath)/prop-a/reject", excluding: []))
        sameHub.complete(postReq.id, json: mdpDecisionJSON(id: "prop-a", action: "reject"))
        let reloadGet = try #require(await waitForNewProposalsPending(sameHub, method: "GET", path: mdpPath, excluding: [seedGet.id, staleGet.id]))
        #expect(sameModel.loading)

        staleTask.cancel()
        sameHub.complete(staleGet.id, json: mdpResponseJSON(mdpListA, regressionCount: 1))
        #expect(await waitForProposalsFlag(staleFlag))
        _ = await staleTask.result

        #expect(sameModel.loading, "stale cancelled load must not clear decision reload loading state")
        let (probeTask, probeFlag) = startProposalsTask {
            await sameModel.load(scope: Self.alphaScope, api: sameHub.client)
        }
        let probeSettled = await waitForProposalsFlag(probeFlag)
        #expect(probeSettled, "probe load must coalesce behind active decision reload ticket")
        if !probeSettled {
            probeTask.cancel()
            for req in sameHub.pending where req.id != reloadGet.id {
                sameHub.complete(req.id, error: URLError(.cancelled))
            }
        }
        _ = await probeTask.result
        #expect(sameHub.sentCount("GET", path: mdpPath) == 3, "probe load must coalesce behind active decision reload ticket")

        sameHub.complete(reloadGet.id, json: mdpResponseJSON(mdpListBOnly, regressionCount: 0))
        if let postTrailingGet = await waitForNewProposalsPending(sameHub, method: "GET", path: mdpPath, excluding: [seedGet.id, staleGet.id, reloadGet.id]) {
            sameHub.complete(postTrailingGet.id, json: mdpResponseJSON(mdpListBOnly, regressionCount: 0))
        }
        if !(await waitForProposalsFlag(decideFlag)) {
            decideTask.cancel()
            for req in sameHub.pending { sameHub.complete(req.id, error: URLError(.cancelled)) }
        }
        _ = await decideTask.result
        #expect(!sameModel.loading)
        #expect(sameModel.proposals.map(\.id.rawValue) == ["prop-b"])
    }

    @Test func assistantMemoryViewIsolatesVisibilityReadsIntoWatcher() throws {
        let proactiveURL = Self.repoRoot.appending(path: "apple/Persona/Views/Settings/AssistantProactiveViews.swift")
        let proactiveSource = try String(contentsOf: proactiveURL, encoding: .utf8)

        let viewStart = try #require(proactiveSource.range(of: "struct AssistantMemoryView: View {"))
        let viewEnd = try #require(proactiveSource.range(of: "\n}\n", range: viewStart.upperBound..<proactiveSource.endIndex))
        let memoryViewSlice = String(proactiveSource[viewStart.lowerBound..<viewEnd.upperBound])

        #expect(!memoryViewSlice.contains("@Environment(\\.scenePhase)"), "AssistantMemoryView must not read scenePhase directly")
        #expect(!memoryViewSlice.contains("@Environment(\\.tabIsActive)"), "AssistantMemoryView must not read tabIsActive directly")
        #expect(!memoryViewSlice.contains("scenePhase"), "AssistantMemoryView must not reference scenePhase")
        #expect(!memoryViewSlice.contains("tabIsActive"), "AssistantMemoryView must not reference tabIsActive")
        #expect(!memoryViewSlice.contains("proposalsMounted"), "AssistantMemoryView must not track proposalsMounted in view state")
        #expect(memoryViewSlice.contains("MemoryDreamProposalsVisibilityWatcher("), "AssistantMemoryView must delegate visibility observation to a dedicated watcher")

        let watcherStart = try #require(proactiveSource.range(of: "struct MemoryDreamProposalsVisibilityWatcher: View {"))
        let watcherTail = String(proactiveSource[watcherStart.lowerBound..<proactiveSource.endIndex])
        #expect(watcherTail.contains("@Environment(\\.scenePhase)"))
        #expect(watcherTail.contains("@Environment(\\.tabIsActive)"))
        #expect(watcherTail.contains("VisibleScenePolicy.permits(scenePhase)"))
        #expect(watcherTail.contains("proposals.updateVisibility("))
    }

    @Test func visibilityWatcherSnapshotBoundaries() {
        let visible = MemoryDreamProposalsVisibilityWatcher.snapshot(
            mounted: true,
            enabled: true,
            tabActive: true,
            scenePhase: .active
        )
        #expect(visible == .init(mounted: true, tabActive: true, sceneActive: true))

        let disabled = MemoryDreamProposalsVisibilityWatcher.snapshot(
            mounted: true,
            enabled: false,
            tabActive: true,
            scenePhase: .active
        )
        #expect(disabled == .init(mounted: false, tabActive: true, sceneActive: true))

        let unmounted = MemoryDreamProposalsVisibilityWatcher.snapshot(
            mounted: false,
            enabled: true,
            tabActive: true,
            scenePhase: .active
        )
        #expect(unmounted == .init(mounted: false, tabActive: true, sceneActive: true))

        let hiddenTab = MemoryDreamProposalsVisibilityWatcher.snapshot(
            mounted: true,
            enabled: true,
            tabActive: false,
            scenePhase: .active
        )
        #expect(hiddenTab == .init(mounted: true, tabActive: false, sceneActive: true))

        let backgroundScene = MemoryDreamProposalsVisibilityWatcher.snapshot(
            mounted: true,
            enabled: true,
            tabActive: true,
            scenePhase: .background
        )
        #expect(backgroundScene == .init(mounted: true, tabActive: true, sceneActive: false))

        let inactiveScene = MemoryDreamProposalsVisibilityWatcher.snapshot(
            mounted: true,
            enabled: true,
            tabActive: true,
            scenePhase: .inactive
        )
        #expect(inactiveScene == .init(mounted: true, tabActive: true, sceneActive: VisibleScenePolicy.permits(.inactive)))
    }

    #if canImport(UIKit)
    @Test @MainActor func visibilityWatcherDrivesProposalLoadingWithoutInvalidatingParentBody() async throws {
        let hub = ManualProposalsHub(url: mdpAlphaURL)
        let model = makeProposalsModel(hub)
        let env = ProposalsWatcherEnvState()
        let counter = ProposalsWatcherBodyCounter()

        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let host = UIHostingController(
            rootView: ProposalsWatcherContainer(
                env: env,
                counter: counter,
                proposals: model,
                scope: Self.alphaScope,
                api: hub.client
            )
        )
        let window = UIWindow(windowScene: scene)
        window.frame = CGRect(x: 0, y: 0, width: 320, height: 240)
        window.rootViewController = host
        window.makeKeyAndVisible()
        defer {
            window.isHidden = true
            window.rootViewController = nil
        }

        host.view.setNeedsLayout()
        host.view.layoutIfNeeded()
        let firstGet = try #require(await waitForNewProposalsPending(hub, method: "GET", path: mdpPath, excluding: []))
        hub.complete(firstGet.id, json: mdpResponseJSON(mdpListA, regressionCount: 1))
        #expect(await pumpProposals({ model.loaded && !model.loading }))
        try await Task.sleep(for: .milliseconds(80))
        let baselineBodies = counter.count
        #expect(baselineBodies >= 1)

        @MainActor func probeGatedLoad(expectedSentCount: Int, message: Comment) async {
            let existing = Set(hub.pending.map(\.id))
            let (probeTask, probeFlag) = startProposalsTask {
                await model.load(scope: Self.alphaScope, api: hub.client)
            }
            let settled = await waitForProposalsFlag(probeFlag, limit: 200)
            #expect(settled, message)
            #expect(hub.sentCount("GET", path: mdpPath) == expectedSentCount, message)
            if !settled {
                probeTask.cancel()
                for req in hub.pending where !existing.contains(req.id) {
                    hub.complete(req.id, error: URLError(.cancelled))
                }
            }
            _ = await probeTask.result
        }

        // Switching tabIsActive must update proposal gating without re-evaluating parent body.
        env.tabActive = false
        host.view.setNeedsLayout()
        host.view.layoutIfNeeded()
        try await Task.sleep(for: .milliseconds(80))
        await probeGatedLoad(expectedSentCount: 1, message: "hidden tab must gate proposal loads")
        #expect(counter.count == baselineBodies, "tabIsActive false must not re-evaluate parent body")

        env.tabActive = true
        host.view.setNeedsLayout()
        host.view.layoutIfNeeded()
        let tabResumeGet = try #require(await waitForNewProposalsPending(hub, method: "GET", path: mdpPath, excluding: [firstGet.id]))
        hub.complete(tabResumeGet.id, json: mdpResponseJSON(mdpListB, regressionCount: 1))
        #expect(await pumpProposals({ !model.loading && model.proposals.map(\.id.rawValue) == ["prop-b", "prop-c"] }))
        #expect(counter.count == baselineBodies, "tabIsActive true must not re-evaluate parent body")

        // Switching scenePhase must update proposal gating without re-evaluating parent body.
        env.scenePhase = .background
        host.view.setNeedsLayout()
        host.view.layoutIfNeeded()
        try await Task.sleep(for: .milliseconds(80))
        await probeGatedLoad(expectedSentCount: 2, message: "background scene must gate proposal loads")
        #expect(counter.count == baselineBodies, "scenePhase background must not re-evaluate parent body")

        env.scenePhase = .active
        host.view.setNeedsLayout()
        host.view.layoutIfNeeded()
        let sceneResumeGet = try #require(await waitForNewProposalsPending(hub, method: "GET", path: mdpPath, excluding: [firstGet.id, tabResumeGet.id]))
        hub.complete(sceneResumeGet.id, json: mdpResponseJSON(mdpListAOnlyA, regressionCount: 0))
        #expect(await pumpProposals({ !model.loading && model.proposals.map(\.id.rawValue) == ["prop-a"] }))
        #expect(counter.count == baselineBodies, "scenePhase active must not re-evaluate parent body")

        // Unmounting watcher (onDisappear) must mark proposals unmounted and gate loads.
        env.mounted = false
        host.view.setNeedsLayout()
        host.view.layoutIfNeeded()
        try await Task.sleep(for: .milliseconds(80))
        await probeGatedLoad(expectedSentCount: 3, message: "unmounted watcher must gate proposal loads")
    }
    #endif

    @Test func seededRandomInterleavingsMatchIndependentOracle() async {
        let violations = await runSeededProposalsDesk(policy: MemoryDreamProposalsPolicy())
        #expect(violations.isEmpty, "production diverged: \(violations.joined(separator: " | "))")
    }

    @Test func productionPolicyMutantsAreCaughtByIndependentOracle() async {
        let mutants: [(name: String, apply: (inout MemoryDreamProposalsPolicy) -> Void)] = [
            ("singleFlightDecisions", { $0.singleFlightDecisions = false }),
            ("treatsConflictAsSuccess", { $0.treatsConflictAsSuccess = true }),
            ("enforcesRegressionGate", { $0.enforcesRegressionGate = false }),
            ("clearsProposalsOnScopeChange", { $0.clearsProposalsOnScopeChange = false }),
            ("respectsGeneration", { $0.respectsGeneration = false }),
            ("gatesLoadsByVisibility", { $0.gatesLoadsByVisibility = false }),
            ("degradesMissingRoutes", { $0.degradesMissingRoutes = false }),
            ("sticksUnavailable", { $0.sticksUnavailable = false }),
            ("coalescesLoads", { $0.coalescesLoads = false }),
            ("queuesTrailingLoad", { $0.queuesTrailingLoad = false }),
            ("tracksForbiddenReadOnly", { $0.tracksForbiddenReadOnly = false }),
            ("appliesApprovedRun", { $0.appliesApprovedRun = false }),
            ("reloadsAfterDecision", { $0.reloadsAfterDecision = false }),
            ("notifiesMemoryChanged", { $0.notifiesMemoryChanged = false }),
            ("requiresActionableProposal", { $0.requiresActionableProposal = false }),
            ("bindsGlobalConfirmation", { $0.bindsGlobalConfirmation = false }),
            ("persistsForbiddenReadOnly", { $0.persistsForbiddenReadOnly = false }),
            ("rechecksTrailingVisibility", { $0.rechecksTrailingVisibility = false }),
            ("isolatesDecisionErrors", { $0.isolatesDecisionErrors = false }),
            ("prunesOrphanErrors", { $0.prunesOrphanErrors = false })
        ]

        for mutant in mutants {
            var policy = MemoryDreamProposalsPolicy()
            mutant.apply(&policy)
            let violations = await runSeededProposalsDesk(policy: policy)
            #expect(!violations.isEmpty, "mutant \(mutant.name) escaped independent oracle")
        }
    }
}
