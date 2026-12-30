import PersonaWire
import SwiftUI

/// The hub and assistant whose proposals this model shows. Moving either one starts a fresh list.
nonisolated struct MemoryDreamProposalsScope: Hashable, Sendable {
    var hub: String?
    var assistant: Int
}

nonisolated enum MemoryDreamProposalAction: String, Sendable {
    case approve
    case reject
}

nonisolated enum MemoryDreamProposalDecisionError: Equatable, Sendable {
    case denied
    case forbidden
    case gateConflict
    case conflict
    case failed
}

/// One proposal's decision error, tied to the scope epoch that produced it.
nonisolated struct MemoryDreamProposalDecisionErrorEntry: Equatable, Sendable {
    let epoch: Int
    let error: MemoryDreamProposalDecisionError
}

/// A global-boundary approval confirmation bound to the epoch, list revision and exact proposal the user saw.
nonisolated struct MemoryDreamProposalConfirmation: Equatable, Sendable {
    let scopeEpoch: Int
    let listRevision: Int
    let proposal: MemoryDreamProposal
}

/// Production action rules shared by the model and the views.
nonisolated enum MemoryDreamProposalActionRules {
    static func isKnownScope(_ scope: MemoryDreamProposalScope) -> Bool {
        switch scope {
        case .entityStyle, .globalBoundary: true
        case .unknown: false
        }
    }

    static func isActionable(_ proposal: MemoryDreamProposal) -> Bool {
        proposal.status == .pending && isKnownScope(proposal.scope)
    }

    static func canApprove(_ proposal: MemoryDreamProposal, policy: MemoryDreamProposalsPolicy) -> Bool {
        guard isActionable(proposal) else { return false }
        if policy.enforcesRegressionGate, let regression = proposal.regression, regression.status != .ready {
            return false
        }
        return true
    }

    static func confirmationMatches(
        _ confirmation: MemoryDreamProposalConfirmation?,
        proposal: MemoryDreamProposal,
        scopeEpoch: Int,
        listRevision: Int
    ) -> Bool {
        guard let confirmation else { return false }
        return confirmation.scopeEpoch == scopeEpoch
            && confirmation.listRevision == listRevision
            && confirmation.proposal == proposal
            && proposal.scope == .globalBoundary
            && proposal.status == .pending
    }
}

/// Production rules for the proposal desk. Tests inject copies with one rule changed to prove each check runs.
nonisolated struct MemoryDreamProposalsPolicy: Equatable, Sendable {
    var singleFlightDecisions = true
    var treatsConflictAsSuccess = false
    var enforcesRegressionGate = true
    var clearsProposalsOnScopeChange = true
    var respectsGeneration = true
    var gatesLoadsByVisibility = true
    var degradesMissingRoutes = true
    var sticksUnavailable = true
    var coalescesLoads = true
    var queuesTrailingLoad = true
    var tracksForbiddenReadOnly = true
    var appliesApprovedRun = true
    var reloadsAfterDecision = true
    var notifiesMemoryChanged = true
    var requiresActionableProposal = true
    var bindsGlobalConfirmation = true
    var persistsForbiddenReadOnly = true
    var rechecksTrailingVisibility = true
    var isolatesDecisionErrors = true
    var prunesOrphanErrors = true
}

@Observable @MainActor final class MemoryDreamProposalsModel {
    private(set) var proposals: [MemoryDreamProposal] = []
    private(set) var regressionCount = 0
    private(set) var preferenceEvidence: MemoryDreamPreferenceEvidenceSummary?
    private(set) var loaded = false
    private(set) var loading = false
    private(set) var unavailable = false
    private(set) var listReadOnly = false
    private(set) var decisionReadOnly = false
    var readOnly: Bool { listReadOnly || decisionReadOnly }
    private(set) var failed = false
    private(set) var deciding: Set<MemoryDreamProposalID> = []
    private(set) var decisionErrors: [MemoryDreamProposalID: MemoryDreamProposalDecisionErrorEntry] = [:]
    private(set) var pendingConfirmation: MemoryDreamProposalConfirmation?
    private(set) var listRevision = 0
    private(set) var lastAppliedRun: MemoryDreamRun?
    var onApprovedRun: ((MemoryDreamRun) async -> Void)?
    var onMemoryChanged: (() async -> Void)?

    @ObservationIgnored private let deps: AssistantDeps
    @ObservationIgnored let policy: MemoryDreamProposalsPolicy
    @ObservationIgnored private let path = "/api/v1/assistant/memory/dreams/proposals"
    @ObservationIgnored private var currentScope: MemoryDreamProposalsScope?
    @ObservationIgnored private var currentAPI: APIClient?
    @ObservationIgnored private var revision = 0
    @ObservationIgnored private var scopeEpoch = 0
    @ObservationIgnored private var activeLoadTicket: Int?
    @ObservationIgnored private var trailingLoad = false
    @ObservationIgnored private var trailingLoadEpoch: Int?
    @ObservationIgnored private lazy var gate = MemoryDreamProposalsVisibilityGate()

    init(deps: AssistantDeps = .live, policy: MemoryDreamProposalsPolicy = MemoryDreamProposalsPolicy()) {
        self.deps = deps
        self.policy = policy
    }

    func reset() {
        scopeEpoch += 1
        revision += 1
        listRevision += 1
        activeLoadTicket = nil
        trailingLoad = false
        trailingLoadEpoch = nil
        currentScope = nil
        currentAPI = nil
        proposals = []
        regressionCount = 0
        preferenceEvidence = nil
        loaded = false
        loading = false
        unavailable = false
        listReadOnly = false
        decisionReadOnly = false
        failed = false
        deciding.removeAll()
        decisionErrors.removeAll()
        pendingConfirmation = nil
        lastAppliedRun = nil
        gate.pending = false
    }

    func load(scope: MemoryDreamProposalsScope? = nil, api: APIClient? = nil) async {
        let resolvedAPI = api ?? currentAPI ?? deps.api()
        if let scope {
            switchScope(to: scope, api: resolvedAPI)
        } else if currentAPI == nil, let api {
            currentAPI = api
        }
        guard let resolvedAPI else { return }
        let epoch = scopeEpoch
        if policy.gatesLoadsByVisibility && !gate.isVisible {
            gate.pending = true
            return
        }
        if policy.sticksUnavailable && unavailable { return }
        if policy.coalescesLoads && activeLoadTicket != nil {
            if policy.queuesTrailingLoad {
                trailingLoad = true
                trailingLoadEpoch = epoch
            }
            return
        }
        await performLoad(api: resolvedAPI, epoch: epoch)
        if Task.isCancelled {
            if epoch == scopeEpoch, trailingLoad, trailingLoadEpoch == epoch {
                trailingLoad = false
                trailingLoadEpoch = nil
                if policy.gatesLoadsByVisibility && policy.rechecksTrailingVisibility && !gate.isVisible {
                    gate.pending = true
                }
            }
            return
        }
        guard policy.queuesTrailingLoad,
              epoch == scopeEpoch,
              trailingLoad,
              trailingLoadEpoch == epoch else { return }
        trailingLoad = false
        trailingLoadEpoch = nil
        if policy.gatesLoadsByVisibility && policy.rechecksTrailingVisibility && !gate.isVisible {
            gate.pending = true
            return
        }
        if policy.sticksUnavailable && unavailable { return }
        guard let activeAPI = currentAPI ?? deps.api(),
              activeAPI.sameSettingsScope(as: resolvedAPI) else { return }
        await performLoad(api: activeAPI, epoch: epoch)
    }

    func retry() async {
        await load(scope: currentScope, api: currentAPI ?? deps.api())
    }

    func updateVisibility(
        mounted: Bool? = nil,
        tabActive: Bool? = nil,
        sceneActive: Bool? = nil,
        scope: MemoryDreamProposalsScope? = nil,
        api: APIClient? = nil
    ) async {
        let resolvedAPI = api ?? currentAPI ?? deps.api()
        if let scope {
            switchScope(to: scope, api: resolvedAPI)
        }
        let wasEverVisible = gate.everVisible
        let change = gate.update(mounted: mounted, tabActive: tabActive, sceneActive: sceneActive)
        guard gate.isVisible else { return }
        if change.catchUp
            || (change.becameVisible && (wasEverVisible || !loaded))
            || (!loaded && !loading && !failed) {
            await load(scope: scope, api: resolvedAPI)
        }
    }

    func observe(scope: MemoryDreamProposalsScope, api: APIClient? = nil) async {
        while !Task.isCancelled {
            if gate.isVisible && !(policy.sticksUnavailable && unavailable) {
                await load(scope: scope, api: api)
            }
            if policy.sticksUnavailable && unavailable { break }
            let delay = proposals.isEmpty ? 12.0 : 4.0
            do {
                try await Task.sleep(for: .seconds(delay))
            } catch {
                break
            }
        }
    }

    @discardableResult
    func requestGlobalConfirmation(for id: MemoryDreamProposalID) -> Bool {
        guard isValidProposalID(id.rawValue),
              let proposal = proposals.first(where: { $0.id == id }),
              proposal.scope == .globalBoundary,
              MemoryDreamProposalActionRules.canApprove(proposal, policy: policy) else {
            pendingConfirmation = nil
            return false
        }
        pendingConfirmation = MemoryDreamProposalConfirmation(
            scopeEpoch: scopeEpoch,
            listRevision: listRevision,
            proposal: proposal
        )
        return true
    }

    func cancelGlobalConfirmation() {
        pendingConfirmation = nil
    }

    func confirmPendingGlobalApproval() async {
        guard let confirmation = pendingConfirmation else { return }
        await decide(confirmation.proposal.id, action: .approve, confirmation: confirmation)
    }

    func decide(
        _ id: MemoryDreamProposalID,
        action: MemoryDreamProposalAction,
        confirmation: MemoryDreamProposalConfirmation? = nil
    ) async {
        guard isValidProposalID(id.rawValue) else { return }
        guard let api = currentAPI ?? deps.api() else { return }
        if policy.tracksForbiddenReadOnly && readOnly { return }
        guard let proposal = proposals.first(where: { $0.id == id }) else { return }
        if policy.requiresActionableProposal && !MemoryDreamProposalActionRules.isActionable(proposal) { return }
        if action == .approve, policy.enforcesRegressionGate,
           let regression = proposal.regression, regression.status != .ready {
            return
        }
        var consumesConfirmation = false
        if proposal.scope == .globalBoundary && policy.bindsGlobalConfirmation && action == .approve {
            let expected = confirmation ?? pendingConfirmation
            guard MemoryDreamProposalActionRules.confirmationMatches(
                expected,
                proposal: proposal,
                scopeEpoch: scopeEpoch,
                listRevision: listRevision
            ) else {
                pendingConfirmation = nil
                return
            }
            consumesConfirmation = true
        }
        if policy.singleFlightDecisions && deciding.contains(id) { return }

        let epoch = scopeEpoch
        deciding.insert(id)
        if policy.bindsGlobalConfirmation {
            if consumesConfirmation || pendingConfirmation?.proposal.id == id {
                pendingConfirmation = nil
            }
        }
        if policy.isolatesDecisionErrors {
            decisionErrors[id] = nil
        } else {
            decisionErrors.removeAll()
        }
        lastAppliedRun = nil
        if policy.respectsGeneration {
            revision += 1
            activeLoadTicket = nil
            loading = false
            trailingLoad = false
            trailingLoadEpoch = nil
        }
        let hadRegression = proposal.regression != nil
        do {
            let data = try await api.request(
                "POST",
                "\(path)/\(encodedID(id.rawValue))/\(action.rawValue)",
                timeout: 15
            )
            if policy.respectsGeneration && (epoch != scopeEpoch || Task.isCancelled) {
                if epoch == scopeEpoch { deciding.remove(id) }
                return
            }
            let response = try JSON.decoder.decode(MemoryDreamProposalDecisionResponse.self, from: data)
            setProposals(proposals.filter { $0.id != id })
            if policy.isolatesDecisionErrors {
                decisionErrors[id] = nil
            } else {
                decisionErrors.removeAll()
            }
            if action == .approve {
                if let run = response.appliedRun, policy.appliesApprovedRun {
                    lastAppliedRun = run
                    await onApprovedRun?(run)
                }
                if policy.notifiesMemoryChanged {
                    await onMemoryChanged?()
                }
            }
        } catch {
            if error.isCancellation || Task.isCancelled {
                if epoch == scopeEpoch { deciding.remove(id) }
                return
            }
            if policy.respectsGeneration && epoch != scopeEpoch {
                if epoch == scopeEpoch { deciding.remove(id) }
                return
            }
            if let apiError = error as? APIError {
                switch apiError.status {
                case 422:
                    setDecisionError(.denied, for: id, epoch: epoch)
                case 403:
                    if policy.tracksForbiddenReadOnly { decisionReadOnly = true }
                    setDecisionError(.forbidden, for: id, epoch: epoch)
                case 409:
                    if policy.treatsConflictAsSuccess {
                        setProposals(proposals.filter { $0.id != id })
                        if action == .approve, policy.notifiesMemoryChanged {
                            await onMemoryChanged?()
                        }
                    } else {
                        let code = apiError.code
                        if code == "gate_conflict" || (code != "conflict" && hadRegression) {
                            setDecisionError(.gateConflict, for: id, epoch: epoch)
                        } else {
                            setDecisionError(.conflict, for: id, epoch: epoch)
                        }
                    }
                default:
                    setDecisionError(.failed, for: id, epoch: epoch)
                }
            } else {
                setDecisionError(.failed, for: id, epoch: epoch)
            }
        }
        if epoch == scopeEpoch { deciding.remove(id) }
        if policy.respectsGeneration && epoch != scopeEpoch { return }
        if policy.reloadsAfterDecision && !Task.isCancelled {
            await load(scope: currentScope, api: currentAPI ?? api)
        }
    }

    private func setDecisionError(
        _ error: MemoryDreamProposalDecisionError,
        for id: MemoryDreamProposalID,
        epoch: Int
    ) {
        if !policy.isolatesDecisionErrors {
            decisionErrors.removeAll()
        }
        decisionErrors[id] = MemoryDreamProposalDecisionErrorEntry(epoch: epoch, error: error)
    }

    private func setProposals(_ newProposals: [MemoryDreamProposal]) {
        if proposals != newProposals {
            listRevision += 1
        }
        proposals = newProposals
        if policy.prunesOrphanErrors {
            let ids = Set(newProposals.map(\.id))
            decisionErrors = decisionErrors.filter { ids.contains($0.key) && $0.value.epoch == scopeEpoch }
        }
        if let confirmation = pendingConfirmation {
            let current = newProposals.first { $0.id == confirmation.proposal.id }
            let matches = current.map {
                MemoryDreamProposalActionRules.confirmationMatches(
                    confirmation,
                    proposal: $0,
                    scopeEpoch: scopeEpoch,
                    listRevision: listRevision
                )
            } ?? false
            if policy.bindsGlobalConfirmation && !matches {
                pendingConfirmation = nil
            }
        }
    }

    private func performLoad(api: APIClient, epoch: Int) async {
        revision += 1
        let ticket = revision
        activeLoadTicket = ticket
        loading = true
        failed = false
        defer {
            if activeLoadTicket == ticket {
                activeLoadTicket = nil
                loading = false
            }
        }
        do {
            let data = try await api.request("GET", path, timeout: 8)
            if policy.respectsGeneration {
                guard ticket == revision, epoch == scopeEpoch, !Task.isCancelled else { return }
            }
            let response = try JSON.decoder.decode(MemoryDreamProposalsResponse.self, from: data)
            if policy.respectsGeneration {
                guard ticket == revision, epoch == scopeEpoch, !Task.isCancelled else { return }
            }
            setProposals(response.proposals)
            regressionCount = response.regressionCount
            preferenceEvidence = response.preferenceEvidence
            loaded = true
            unavailable = false
            listReadOnly = false
            if !policy.persistsForbiddenReadOnly {
                decisionReadOnly = false
            }
            failed = false
        } catch {
            if error.isCancellation || Task.isCancelled {
                return
            }
            if policy.respectsGeneration {
                guard ticket == revision, epoch == scopeEpoch else { return }
            }
            if let apiError = error as? APIError, apiError.status == 404 || apiError.status == 405 {
                if policy.degradesMissingRoutes {
                    unavailable = true
                    failed = false
                    setProposals([])
                    regressionCount = 0
                    preferenceEvidence = nil
                    loaded = false
                } else {
                    failed = true
                }
            } else if let apiError = error as? APIError, apiError.status == 403 {
                if policy.tracksForbiddenReadOnly {
                    listReadOnly = true
                    unavailable = true
                    failed = false
                    setProposals([])
                    regressionCount = 0
                    preferenceEvidence = nil
                    loaded = false
                } else {
                    failed = true
                }
            } else {
                failed = true
            }
        }
    }

    private func switchScope(to scope: MemoryDreamProposalsScope, api: APIClient?) {
        let apiChanged: Bool
        switch (currentAPI, api) {
        case (nil, nil):
            apiChanged = false
        case let (old?, new?):
            apiChanged = !new.sameSettingsScope(as: old)
        default:
            apiChanged = true
        }
        let changed = currentScope != scope || apiChanged
        currentScope = scope
        if let api { currentAPI = api }
        guard changed else { return }
        scopeEpoch += 1
        revision += 1
        listRevision += 1
        activeLoadTicket = nil
        trailingLoad = false
        trailingLoadEpoch = nil
        loading = false
        gate.pending = false
        pendingConfirmation = nil
        decisionErrors.removeAll()
        deciding.removeAll()
        lastAppliedRun = nil
        failed = false
        unavailable = false
        listReadOnly = false
        decisionReadOnly = false
        if policy.clearsProposalsOnScopeChange {
            proposals = []
            regressionCount = 0
            preferenceEvidence = nil
            loaded = false
        }
    }

    private func encodedID(_ raw: String) -> String {
        raw.addingPercentEncoding(withAllowedCharacters: CharacterSet(charactersIn: "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-._~")) ?? raw
    }

    private func isValidProposalID(_ raw: String) -> Bool {
        guard !raw.isEmpty, raw.count <= 128 else { return false }
        return raw.range(of: #"^[A-Za-z0-9][A-Za-z0-9._:-]*$"#, options: .regularExpression) != nil
    }
}

private struct MemoryDreamProposalsVisibilityGate {
    var mounted = true
    var tabActive = true
    var sceneActive = true
    var pending = false
    var everVisible = false

    var isVisible: Bool { mounted && tabActive && sceneActive }

    mutating func update(mounted: Bool?, tabActive: Bool?, sceneActive: Bool?) -> (becameVisible: Bool, catchUp: Bool) {
        let wasVisible = isVisible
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
        return (becameVisible, catchUp)
    }
}

struct MemoryDreamProposalsSection: View {
    let model: MemoryDreamProposalsModel
    let scope: MemoryDreamProposalsScope
    let api: APIClient?
    @State private var selected: SelectedProposal?

    private struct SelectedProposal: Identifiable {
        let id: MemoryDreamProposalID
        let proposal: MemoryDreamProposal
    }

    var body: some View {
        if !model.unavailable && (model.loaded || model.failed || !model.proposals.isEmpty) {
            Section("Pending") {
                if model.proposals.isEmpty {
                    if model.loaded {
                        Text("No Memory Changes")
                            .font(Theme.Font.secondary)
                            .foregroundStyle(.secondary)
                    }
                } else {
                    ForEach(model.proposals, id: \.id) { proposal in
                        MemoryDreamProposalCard(
                            proposal: proposal,
                            error: model.decisionErrors[proposal.id]?.error,
                            model: model,
                            showDetails: { expand(proposal) },
                            approveAction: { approve(proposal) },
                            rejectAction: { confirm(proposal, as: .reject) }
                        )
                    }
                }
                if model.failed {
                    HStack(spacing: Theme.Space.s) {
                        Text("Failed")
                            .font(Theme.Font.secondary)
                            .foregroundStyle(Theme.danger)
                        Button("Retry") { retry() }
                            .tapTargetHeight()
                    }
                }
            }
            .sheet(item: $selected) { selection in
                MemoryDreamProposalDetail(proposal: selection.proposal, model: model, preferredHub: scope.hub)
            }
            .alert("Approve", isPresented: Binding(
                get: { model.pendingConfirmation != nil },
                set: { if !$0 { cancel() } }
            )) {
                Button("Cancel", role: .cancel) { cancel() }
                Button("Approve") { confirm() }
            } message: {
                Text("Review required")
            }
        }
    }

    private func expand(_ proposal: MemoryDreamProposal) {
        selected = SelectedProposal(id: proposal.id, proposal: proposal)
    }

    private func approve(_ proposal: MemoryDreamProposal) {
        guard MemoryDreamProposalActionRules.isActionable(proposal) else { return }
        if proposal.scope == .globalBoundary {
            _ = model.requestGlobalConfirmation(for: proposal.id)
        } else {
            confirm(proposal, as: .approve)
        }
    }

    private func confirm() {
        Task { await model.confirmPendingGlobalApproval() }
    }

    private func cancel() {
        model.cancelGlobalConfirmation()
    }

    private func confirm(_ proposal: MemoryDreamProposal, as action: MemoryDreamProposalAction) {
        guard MemoryDreamProposalActionRules.isActionable(proposal) else { return }
        Task { await model.decide(proposal.id, action: action) }
    }

    private func retry() {
        Task { await model.load(scope: scope, api: api) }
    }
}

private struct MemoryDreamProposalCard: View {
    let proposal: MemoryDreamProposal
    let error: MemoryDreamProposalDecisionError?
    let model: MemoryDreamProposalsModel
    let showDetails: () -> Void
    let approveAction: () -> Void
    let rejectAction: () -> Void

    private var busy: Bool { model.deciding.contains(proposal.id) }
    private var actionable: Bool { MemoryDreamProposalActionRules.isActionable(proposal) }
    private var approveBlocked: Bool {
        guard actionable else { return true }
        guard let regression = proposal.regression else { return false }
        return regression.status != .ready
    }

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
                Text(verbatim: proposal.entityLabel)
                    .font(Theme.Font.heading)
                Spacer(minLength: Theme.Space.xs)
                Text(statusText(proposal.status))
                    .font(Theme.Font.secondary)
                    .foregroundStyle(.secondary)
            }
            Text(verbatim: proposal.summary)
                .font(Theme.Font.secondary)
                .foregroundStyle(.secondary)
            if let before = proposal.before, !before.isEmpty {
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    Text("Before")
                        .font(Theme.Font.labelStrong)
                        .foregroundStyle(.secondary)
                    Text(verbatim: before)
                        .lineLimit(3)
                }
            }
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                Text("After Memory Organization")
                    .font(Theme.Font.labelStrong)
                    .foregroundStyle(.secondary)
                Text(verbatim: proposal.after)
                    .lineLimit(4)
            }
            if let regression = proposal.regression {
                HStack(spacing: Theme.Space.s) {
                    Text("Check")
                        .font(Theme.Font.secondary)
                        .foregroundStyle(.secondary)
                    Text(gateStatus(regression.status))
                        .font(Theme.Font.labelStrong)
                    Text("\(regression.pass) passed")
                        .font(Theme.Font.secondary)
                        .foregroundStyle(.secondary)
                    Text("\(regression.hardBlock) blocking")
                        .font(Theme.Font.secondary)
                        .foregroundStyle(.secondary)
                }
            }
            HStack(spacing: Theme.Space.s) {
                Button("Details") { expand() }
                    .tapTargetHeight()
                Spacer(minLength: Theme.Space.xs)
                Button("Reject", role: .destructive) { confirm() }
                    .disabled(busy || model.readOnly || !actionable)
                    .tapTargetHeight()
                Button("Approve") { approve() }
                    .disabled(busy || approveBlocked || model.readOnly)
                    .tapTargetHeight()
            }
            if let error {
                Text(decisionErrorText(error))
                    .font(Theme.Font.secondary)
                    .foregroundStyle(Theme.danger)
            }
        }
        .padding(.vertical, Theme.Space.xxs)
    }

    private func expand() { showDetails() }
    private func approve() { approveAction() }
    private func confirm() { rejectAction() }
}

struct MemoryDreamProposalDetail: View {
    let proposal: MemoryDreamProposal
    let model: MemoryDreamProposalsModel
    var preferredHub: String? = nil
    var onClose: (() -> Void)? = nil
    @Environment(AppModel.self) private var app: AppModel?
    @Environment(\.dismiss) private var dismiss
    @Environment(\.openURL) private var openURL
    @State private var missingSource = false
    @State private var sourceOpener = MemoryDreamProposalSourceOpener()

    var body: some View {
        let sources = safeSources(proposal.sources)
        NavigationStack {
            List {
                Section("Status") {
                    LabeledContent("Status") {
                        Text(statusText(proposal.status))
                    }
                    Text(verbatim: proposal.entityLabel)
                        .font(Theme.Font.heading)
                    Text(verbatim: proposal.summary)
                        .font(Theme.Font.secondary)
                        .foregroundStyle(.secondary)
                }
                if let before = proposal.before, !before.isEmpty {
                    Section("Before Memory Organization") {
                        Text(verbatim: before).textSelection(.enabled).readingContent()
                    }
                }
                Section("After Memory Organization") {
                    Text(verbatim: proposal.after).textSelection(.enabled).readingContent()
                }
                if !proposal.pairs.isEmpty {
                    Section("Style notes (\(proposal.pairs.count))") {
                        ForEach(proposal.pairs.indices, id: \.self) { index in
                            let pair = proposal.pairs[index]
                            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                                Text("Before")
                                    .font(Theme.Font.labelStrong)
                                    .foregroundStyle(.secondary)
                                Text(verbatim: pair.before).textSelection(.enabled).readingContent()
                                Text("Suggestion")
                                    .font(Theme.Font.labelStrong)
                                    .foregroundStyle(.secondary)
                                Text(verbatim: pair.after).textSelection(.enabled).readingContent()
                            }
                        }
                    }
                }
                if let regression = proposal.regression {
                    Section("Check") {
                        LabeledContent("Status") {
                            Text(gateStatus(regression.status))
                        }
                        Text("\(regression.pass) passed")
                            .font(Theme.Font.secondary)
                            .foregroundStyle(.secondary)
                        Text("\(regression.hardBlock) blocking")
                            .font(Theme.Font.secondary)
                            .foregroundStyle(.secondary)
                    }
                }
                if !sources.isEmpty {
                    Section("Memory Sources") {
                        ForEach(sources.indices, id: \.self) { index in
                            let source = sources[index]
                            Button(sourceText(source)) { expand(source) }
                                .lineLimit(1)
                                .tapTargetHeight(alignment: .leading)
                                .disabled(sourceOpener.resolving)
                        }
                    }
                }
            }
            .themedPage()
            .pageTitle(String(localized: "Memory Organization Details"))
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                SheetClose(disabled: model.deciding.contains(proposal.id)) {
                    close()
                }
            }
        }
        .onDisappear { sourceOpener.cancel() }
        .onChange(of: proposal.id) { _, _ in sourceOpener.cancel() }
        .onChange(of: preferredHub) { _, _ in sourceOpener.cancel() }
        .alert("Memory Source Unavailable", isPresented: $missingSource) {
            Button("OK", role: .cancel) {}
        }
    }

    private func close() {
        sourceOpener.cancel()
        onClose?()
        dismiss()
    }

    private func expand(_ source: MemoryDreamSource) {
        sourceOpener.open(source, app: app, preferredHub: preferredHub) { result in
            switch result {
            case .opened:
                close()
            case .openExternally(let url):
                openURL(url)
            case .unavailable:
                missingSource = true
            case .cancelled:
                break
            }
        }
    }
}

nonisolated enum MemoryDreamProposalSourceOpenResult: Equatable, Sendable {
    case opened
    case openExternally(URL)
    case unavailable
    case cancelled
}

/// Resolves and opens a proposal's source link. When a Hub conversation link is not in the phone's currently loaded
/// session list (for example an archived historical chat), looks it up on the source's owning Hub by canonical
/// `machine` + `sessionID` before reporting it unavailable. Enforces single-flight execution and clean cancellation.
@Observable @MainActor final class MemoryDreamProposalSourceOpener {
    private(set) var resolving = false
    @ObservationIgnored private var activeTask: Task<MemoryDreamProposalSourceOpenResult, Never>?
    @ObservationIgnored private var token = 0

    var inFlightTask: Task<MemoryDreamProposalSourceOpenResult, Never>? { activeTask }

    func cancel() {
        token += 1
        activeTask?.cancel()
        activeTask = nil
        resolving = false
    }

    func open(
        _ source: MemoryDreamSource,
        app: AppModel?,
        preferredHub: String? = nil,
        onResult: @escaping @MainActor (MemoryDreamProposalSourceOpenResult) -> Void
    ) {
        guard activeTask == nil else { return }
        guard let url = MemoryDreamProposalSourceURL.safeURL(source.href) else {
            onResult(.unavailable)
            return
        }
        guard HubNaming.accepts(scheme: url.scheme) else {
            onResult(.openExternally(url))
            return
        }
        guard let app else {
            onResult(.openExternally(url))
            return
        }
        if let opened = app.openOwnLink(url, preferring: preferredHub) {
            if case .sheet(let page) = opened { app.linkSheet = page }
            onResult(.opened)
            return
        }
        guard let (group, page) = app.hubPage(url, preferring: preferredHub),
              case .conversation(let sessionID, let item) = page,
              let target = MemoryDreamProposalSourceURL.conversationQuery(url) else {
            onResult(.unavailable)
            return
        }
        let key = SessionKey(group: group, machineID: target.machine, sessionID: sessionID)
        guard !app.isDeletedConversation(key), let api = app.api(group) else {
            onResult(.unavailable)
            return
        }
        let apiURL = api.config.url
        token += 1
        let currentToken = token
        resolving = true
        activeTask = Task { @MainActor [weak self] in
            let isCurrent: @MainActor () -> Bool = { [weak self] in
                guard let self else { return false }
                return self.token == currentToken && !Task.isCancelled
            }
            let result = await Self.resolveOffListConversation(
                key: key,
                item: item,
                manager: target.manager,
                api: api,
                apiURL: apiURL,
                app: app,
                isCurrent: isCurrent
            )
            guard let self, self.token == currentToken, !Task.isCancelled else {
                return .cancelled
            }
            self.activeTask = nil
            self.resolving = false
            onResult(result)
            return result
        }
    }

    private static func resolveOffListConversation(
        key: SessionKey,
        item: String?,
        manager: String?,
        api: APIClient,
        apiURL: URL,
        app: AppModel,
        isCurrent: @MainActor () -> Bool
    ) async -> MemoryDreamProposalSourceOpenResult {
        let answer: SessionDetailAnswer
        do {
            answer = try await api.sessionListDetailAnswer(key, title: "", includingArchived: true)
        } catch {
            if error.isCancellation || Task.isCancelled { return .cancelled }
            return .unavailable
        }
        guard isCurrent() else { return .cancelled }
        guard app.api(key.group)?.config.url == apiURL,
              !app.isDeletedConversation(key),
              var row = answer.row,
              row.deleted != true,
              row.machineID == key.machineID,
              row.sessionID == key.sessionID else {
            return .unavailable
        }
        row.group = key.group
        guard !app.isDeletedConversation(row.key) else { return .unavailable }
        if row.unlisted {
            app.holdHistory(row)
        } else if row.isArchivedAgent {
            app.holdArchivedAgent(row)
        } else {
            app.clearMissingSessionDetail(row.key)
            app.publishSessionDetail(row, for: row.key)
        }
        if row.assistant || row.key == app.assistantMain {
            app.archivedLinkLookup?.cancel()
            app.archivedLinkLookup = nil
            app.messageJump = item.map { MessageJump(key: row.key, item: $0) }
            app.openAssistantConversation(row.key, manager: row.manager ?? manager)
        } else {
            app.openLinked(row.key, item: item)
        }
        return .opened
    }
}

private func safeSources(_ sources: [MemoryDreamSource]?) -> [MemoryDreamSource] {
    MemoryDreamProposalSourceURL.filterSafe(sources)
}

/// Hub relative `/persona/<conversation>?...` deep links (converted to `persona://open...`) and canonical
/// http/https source links only: no userinfo, no path traversal, no raw or percent-encoded control characters.
nonisolated enum MemoryDreamProposalSourceURL {
    static func safeURL(_ href: String) -> URL? {
        guard !href.isEmpty,
              !href.contains("\\"),
              !href.unicodeScalars.contains(where: { CharacterSet.whitespacesAndNewlines.contains($0) }),
              !containsControlCharacters(href),
              percentEscapesAreWellFormed(href),
              let decoded = href.removingPercentEncoding,
              !containsControlCharacters(decoded) else {
            return nil
        }
        if href.hasPrefix("/persona/") {
            return safePersonaRelativeURL(href)
        }
        return safeWebURL(href)
    }

    static func filterSafe(_ sources: [MemoryDreamSource]?) -> [MemoryDreamSource] {
        (sources ?? []).filter { safeURL($0.href) != nil }
    }

    nonisolated struct ConversationQuery: Equatable, Sendable {
        let machine: String
        let manager: String?
    }

    static func conversationQuery(_ url: URL) -> ConversationQuery? {
        guard let components = URLComponents(url: url, resolvingAgainstBaseURL: false),
              let items = components.queryItems,
              let machine = items.first(where: { $0.name == "machine" })?.value,
              !machine.isEmpty,
              machine != ".",
              machine != "..",
              !machine.contains("/"),
              !machine.contains("\\"),
              !containsControlCharacters(machine) else {
            return nil
        }
        let rawManager = items.first(where: { $0.name == "manager" })?.value
        let manager = (rawManager?.isEmpty == false) ? rawManager : nil
        return ConversationQuery(machine: machine, manager: manager)
    }

    private static func safePersonaRelativeURL(_ href: String) -> URL? {
        guard !href.hasPrefix("//"),
              let components = URLComponents(string: href),
              components.scheme == nil,
              components.host == nil,
              components.port == nil,
              components.user == nil,
              components.password == nil,
              components.percentEncodedUser == nil,
              components.percentEncodedPassword == nil else {
            return nil
        }
        let encodedPath = components.percentEncodedPath
        guard encodedPath.hasPrefix("/persona/"),
              !encodedPath.contains("//") else {
            return nil
        }
        let rawSegment = String(encodedPath.dropFirst("/persona/".count))
        guard !rawSegment.isEmpty,
              !rawSegment.contains("/"),
              let decodedSegment = rawSegment.removingPercentEncoding,
              !decodedSegment.isEmpty,
              decodedSegment != ".",
              decodedSegment != "..",
              decodedSegment != "new",
              !decodedSegment.contains("/"),
              !decodedSegment.contains("\\"),
              let url = URL(string: "persona://open" + href),
              let resolved = URLComponents(url: url, resolvingAgainstBaseURL: false),
              resolved.scheme?.lowercased() == "persona",
              resolved.host?.lowercased() == "open",
              resolved.port == nil,
              resolved.user == nil,
              resolved.password == nil,
              !resolved.percentEncodedPath.hasPrefix("//"),
              let appPage = HubPageLink.appPage(url),
              case .conversation = appPage.page else {
            return nil
        }
        return url
    }

    private static func safeWebURL(_ href: String) -> URL? {
        guard let components = URLComponents(string: href),
              let scheme = components.scheme?.lowercased(),
              scheme == "http" || scheme == "https",
              let host = components.host,
              !host.isEmpty,
              components.user == nil,
              components.password == nil,
              components.percentEncodedUser == nil,
              components.percentEncodedPassword == nil,
              let url = components.url else {
            return nil
        }
        return url
    }

    private static func containsControlCharacters(_ string: String) -> Bool {
        string.unicodeScalars.contains { CharacterSet.controlCharacters.contains($0) }
    }

    private static func percentEscapesAreWellFormed(_ string: String) -> Bool {
        let scalars = Array(string.unicodeScalars)
        var index = 0
        while index < scalars.count {
            if scalars[index] == "%" {
                guard index + 2 < scalars.count,
                      isHexDigit(scalars[index + 1]),
                      isHexDigit(scalars[index + 2]) else { return false }
                index += 3
            } else {
                index += 1
            }
        }
        return true
    }

    private static func isHexDigit(_ scalar: Unicode.Scalar) -> Bool {
        switch scalar.value {
        case 48 ... 57, 65 ... 70, 97 ... 102: true
        default: false
        }
    }
}

private func sourceText(_ source: MemoryDreamSource) -> String {
    if let label = source.label, !label.isEmpty { return label }
    return source.kind == .message
        ? String(localized: "Open Source Message")
        : String(localized: "Open Source Conversation")
}

private func statusText(_ status: MemoryDreamProposalStatus) -> LocalizedStringResource {
    switch status {
    case .pending: "Pending"
    case .approved: "Done"
    case .rejected: "Reject"
    case .unknown: "Unavailable"
    }
}

private func gateStatus(_ status: MemoryDreamRegressionGateStatus) -> LocalizedStringResource {
    switch status {
    case .missing: "Missing"
    case .stale: "Stale"
    case .unverified: "Review required"
    case .failed: "Failed"
    case .ready: "Passed"
    case .unknown: "Unavailable"
    }
}

private func decisionErrorText(_ error: MemoryDreamProposalDecisionError) -> LocalizedStringResource {
    switch error {
    case .denied: "Blocked"
    case .forbidden: "Unavailable"
    case .gateConflict: "Review required"
    case .conflict: "Failed"
    case .failed: "Failed"
    }
}
