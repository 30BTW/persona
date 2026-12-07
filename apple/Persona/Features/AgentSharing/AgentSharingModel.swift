import Foundation
import Observation

/// Sheet-local, nonpersistent controller for Agent and Assistant conversation sharing.
@MainActor @Observable
final class AgentSharingModel {
    static let openAtStorageKey = "persona.share.open_at"

    enum Stage: Equatable, Sendable {
        case list
        case create
        case edit
        case created
    }

    enum PreparedPolicy: Equatable, Sendable {
        case create(AgentShareCreatePolicy)
        case update(AgentShareUpdatePolicy)
    }

    struct RecentMessageSummary: Identifiable, Equatable, Sendable {
        var id: String
        var role: String
        var snippet: String
    }

    var stage: Stage = .list
    var busy = false
    var errorCode: String?
    var shares: [AgentShareMetadata] = []
    var catalog: AgentShareCatalog?
    var catalogTimeRange: String?
    var recentMessageSummaries: [RecentMessageSummary] = []
    var target: AgentShareMetadata?
    var canWiden = false
    var widenReason: String?
    var selection: AgentShareSelection = .all
    var includeFuture = false
    var showTools = false
    var openAt: AgentShareOpenAt = .start
    var lifetime: AgentShareLifetime = .threeDays
    var expiresAt = ""
    var replacing = false
    var sealed: AgentShareMessagePage?
    var removedIDs: [String] = []
    var preview: AgentSharePreview?
    var loadingOlderPreview = false
    var loadingMoreCatalog = false
    var loadingMoreSealed = false
    var requiresInsecureTransportAck = false
    var transportWarning: String?
    var transportAcknowledged = false
    var publicURL: String?
    var copied = false
    var copiedShareID: String?
    var issuingLinkID: String?
    var issuedLinkIDs: Set<String> = []
    var linkRecoveryUnavailable = false
    var isAssistant = false
    private(set) var expiryTick = 0

    @ObservationIgnored private var transport: (any AgentSharingTransport)?
    @ObservationIgnored private var mainActorScopeCheck: (@MainActor () -> Bool)?
    @ObservationIgnored private var onInvalidateAuthority: (() -> Void)?
    @ObservationIgnored private var nowProvider: @Sendable () -> Date = Date.init
    @ObservationIgnored private var openAtDefaults: UserDefaults = .standard
    @ObservationIgnored private var disposed = false
    @ObservationIgnored private var epoch: UInt64 = 0
    @ObservationIgnored private var prepared: PreparedPolicy?
    @ObservationIgnored private var seenCatalogCursors: Set<String> = []
    @ObservationIgnored private var seenSealedCursors: Set<String> = []
    @ObservationIgnored private var seenPreviewCursors: Set<String> = []

    /// Trivial initializer for `@State` (P3).
    init() {}

    func configure(
        transport: any AgentSharingTransport,
        isAssistant: Bool = false,
        mainActorScopeCheck: (@MainActor () -> Bool)? = nil,
        onInvalidateAuthority: (() -> Void)? = nil,
        now: @escaping @Sendable () -> Date = Date.init,
        openAtDefaults: UserDefaults = .standard
    ) {
        self.transport = transport
        self.isAssistant = isAssistant
        if isAssistant { self.showTools = false }
        self.mainActorScopeCheck = mainActorScopeCheck
        self.onInvalidateAuthority = onInvalidateAuthority
        self.nowProvider = now
        self.openAtDefaults = openAtDefaults
        self.openAt = loadRememberedOpenAt()
        self.disposed = false
    }

    var hasTransport: Bool { transport != nil }
    var targetKind: AgentShareTargetKind { isAssistant ? .assistant : .agent }

    func setConfigurationError(_ code: String) {
        errorCode = code
    }

    func dispose() {
        disposed = true
        epoch &+= 1
        onInvalidateAuthority?()
        publicURL = nil
        preview = nil
        loadingOlderPreview = false
        loadingMoreCatalog = false
        loadingMoreSealed = false
        catalog = nil
        catalogTimeRange = nil
        recentMessageSummaries = []
        sealed = nil
        shares = []
        target = nil
        prepared = nil
        copied = false
        copiedShareID = nil
        issuingLinkID = nil
        issuedLinkIDs.removeAll()
        linkRecoveryUnavailable = false
        requiresInsecureTransportAck = false
        transportWarning = nil
        transportAcknowledged = false
        removedIDs = []
        seenCatalogCursors.removeAll()
        seenSealedCursors.removeAll()
        seenPreviewCursors.removeAll()
    }

    // MARK: - Local Open-At Memory (P2: read on session setup / create, write only on user choice)

    private func loadRememberedOpenAt() -> AgentShareOpenAt {
        guard let raw = openAtDefaults.string(forKey: Self.openAtStorageKey) else { return .start }
        return AgentShareOpenAt(rawValue: raw) ?? .start
    }

    private func saveRememberedOpenAt(_ value: AgentShareOpenAt) {
        openAtDefaults.set(value.rawValue, forKey: Self.openAtStorageKey)
    }

    // MARK: - Derived State

    var isActiveTarget: Bool {
        guard let target else { return true }
        return target.status == .active
    }

    var maxExpiryDate: Date? {
        guard let target, let created = AgentShareDates.parseISO(target.createdAt) else { return nil }
        return created.addingTimeInterval(30 * 86_400)
    }

    var minExpiryDate: Date {
        nowProvider().addingTimeInterval(60)
    }

    var selectedExpiryDate: Date {
        if let parsed = AgentShareDates.parseISO(expiresAt) { return parsed }
        if let target, let parsed = AgentShareDates.parseISO(target.expiresAt) { return parsed }
        return nowProvider().addingTimeInterval(3 * 86_400)
    }

    var catalogTotalCount: Int {
        guard let catalog else { return 0 }
        return catalog.totalMessages > 0 ? catalog.totalMessages : catalog.messages.count
    }

    /// Up to the latest 3 messages for the compact summary card, falling back to `catalog.messages` on older hubs.
    var recentMessages: [AgentSharePublicMessage] {
        guard let catalog else { return [] }
        if let recent = catalog.recentMessages, !recent.isEmpty {
            return Array(recent.suffix(3))
        }
        return catalog.messages.suffix(3).map {
            AgentSharePublicMessage(messageID: $0.messageID, role: $0.role, text: $0.text, execution: nil)
        }
    }

    var selectedCount: Int? {
        guard let catalog else { return nil }
        switch selection {
        case .all:
            return catalogTotalCount
        case .individual(let ids):
            return ids.count
        case .from(let id):
            guard !id.isEmpty,
                  let index = catalog.messages.firstIndex(where: { $0.messageID == id }) else {
                return nil
            }
            return max(0, catalogTotalCount - index)
        }
    }

    var currentPolicy: PreparedPolicy? {
        _ = expiryTick
        let now = nowProvider()
        let selectionValid: Bool
        switch selection {
        case .all:
            selectionValid = true
        case .from(let id):
            selectionValid = !id.isEmpty
        case .individual(let ids):
            selectionValid = !ids.isEmpty && ids.count <= 1000
        }

        if stage == .create || replacing {
            guard let catalog,
                  catalog.canShare,
                  catalog.complete,
                  let snapshotID = catalog.snapshotID, !snapshotID.isEmpty,
                  let snapshotVersion = catalog.snapshotVersion, !snapshotVersion.isEmpty,
                  let expiresRaw = catalog.expiresAt,
                  let catalogExpiry = AgentShareDates.parseISO(expiresRaw),
                  catalogExpiry > now,
                  selectionValid,
                  !includeFuture || catalog.canIncludeFuture else {
                return nil
            }
            if stage == .create {
                return .create(AgentShareCreatePolicy(
                    snapshotID: snapshotID,
                    snapshotVersion: snapshotVersion,
                    selection: selection,
                    includeFuture: includeFuture,
                    showTools: isAssistant ? false : showTools,
                    openAt: openAt,
                    expiresInDays: lifetime
                ))
            }
        }

        guard let target, target.status == .active,
              let createdAt = AgentShareDates.parseISO(target.createdAt),
              let oldExpiry = AgentShareDates.parseISO(target.expiresAt),
              let parsedExpiry = AgentShareDates.parseISO(expiresAt),
              parsedExpiry > now,
              parsedExpiry <= createdAt.addingTimeInterval(30 * 86_400) else {
            return nil
        }

        var update = AgentShareUpdatePolicy(expectedRevision: target.revision)
        var hasChange = false

        if includeFuture != target.includeFuture || (includeFuture && target.publicationStatus == .paused) {
            update.includeFuture = includeFuture
            hasChange = true
        }
        if !isAssistant, showTools != target.showTools {
            update.showTools = showTools
            hasChange = true
        }
        if openAt != target.effectiveOpenAt {
            update.openAt = openAt
            hasChange = true
        }
        if abs(parsedExpiry.timeIntervalSince(oldExpiry)) >= 1 {
            update.expiresAt = AgentShareDates.formatISO(parsedExpiry)
            hasChange = true
        }
        if replacing, let catalog, let snapshotID = catalog.snapshotID, let snapshotVersion = catalog.snapshotVersion {
            update.snapshotID = snapshotID
            update.snapshotVersion = snapshotVersion
            update.selection = selection
            hasChange = true
        } else if !removedIDs.isEmpty {
            update.removeMessageIDs = removedIDs
            hasChange = true
        }

        guard hasChange else { return nil }
        if isWidening(for: update, target: target) {
            guard canWiden, removedIDs.isEmpty else { return nil }
            update.expectedContentVersion = target.contentVersion
        }
        return .update(update)
    }

    private func isWidening(for update: AgentShareUpdatePolicy, target: AgentShareMetadata) -> Bool {
        if update.selection != nil || update.showTools == true || update.includeFuture == true {
            return true
        }
        if let nextISO = update.expiresAt,
           let nextDate = AgentShareDates.parseISO(nextISO),
           let oldDate = AgentShareDates.parseISO(target.expiresAt),
           nextDate > oldDate {
            return true
        }
        return false
    }

    var isWidening: Bool {
        if stage == .create { return true }
        guard case .update(let update)? = currentPolicy, let target else { return false }
        return isWidening(for: update, target: target)
    }

    var requiresTransportAck: Bool {
        let insecure = requiresInsecureTransportAck || (preview?.requiresInsecureTransportAck == true)
        guard insecure else { return false }
        return stage == .create || isWidening
    }

    var effectiveTransportWarning: String? {
        preview?.transportWarning ?? transportWarning
    }

    var canRequestPreview: Bool {
        !busy && currentPolicy != nil && removedIDs.isEmpty
    }

    private func isCurrentlyValid() -> Bool {
        guard !disposed, let transport, transport.isScopeValid() else { return false }
        if let check = mainActorScopeCheck, !check() {
            onInvalidateAuthority?()
            return false
        }
        return true
    }

    var isCatalogEmptyAfterFilter: Bool {
        guard let catalog else { return false }
        return !catalog.canShare && catalog.reason == "empty_after_filter"
    }

    var isPreviewEmptyAfterFilter: Bool {
        guard let preview else { return false }
        return !preview.canCreate || preview.reason == "empty_after_filter"
    }

    var canSave: Bool {
        guard !busy, currentPolicy != nil else { return false }
        if isPreviewEmptyAfterFilter { return false }
        if requiresTransportAck && !transportAcknowledged { return false }
        return true
    }

    var nextExpiryDeadline: Date? {
        let dates = [preview?.expiresAt, catalog?.expiresAt]
            .compactMap { $0.flatMap(AgentShareDates.parseISO) }
        return dates.min()
    }

    var ownershipExtensionSlot: AgentSharingOwnershipExtensionSlot {
        guard !isAssistant,
              stage == .create,
              let catalog,
              !catalog.canShare,
              catalog.reason == AgentSharingGuidance.Code.ownershipUnbound.rawValue,
              catalog.canClaim else {
            return .none
        }
        return .candidateClaim
    }

    var isClaimingCandidate: Bool {
        ownershipExtensionSlot == .candidateClaim
    }

    var canConfirmClaim: Bool {
        !busy && isClaimingCandidate
    }

    func markExpiryTick() {
        expiryTick &+= 1
    }

    // MARK: - Ownership Claim (Multi-Member Candidate One-Button Confirm)

    func confirmClaim() async {
        guard !disposed else { return }
        if isAssistant {
            errorCode = "source_unsupported"
            return
        }
        guard isClaimingCandidate, !busy else { return }
        guard isCurrentlyValid() else {
            invalidatePreview()
            publicURL = nil
            errorCode = "scope_changed"
            return
        }
        await run {
            let api = try requireTransport()
            _ = try await api.claimConfirm()
            _ = try requireTransport()
            invalidatePreview()
            setCatalog(nil)
            selection = .all
            requiresInsecureTransportAck = false
            transportWarning = nil
            seenCatalogCursors.removeAll()
            let loaded = try await api.catalog(snapshotID: nil, cursor: nil)
            _ = try requireTransport()
            setCatalog(loaded)
            applyTransportMeta(
                requiresInsecureTransportAck: loaded.requiresInsecureTransportAck,
                transportWarning: loaded.transportWarning
            )
        }
    }

    // MARK: - Local Mutations

    private func invalidatePreview() {
        preview = nil
        loadingOlderPreview = false
        prepared = nil
        transportAcknowledged = false
        seenPreviewCursors.removeAll()
    }

    private func setCatalog(_ next: AgentShareCatalog?) {
        catalog = next
        catalogTimeRange = AgentShareDates.displayTimeRange(first: next?.firstMessageAt, last: next?.lastMessageAt)
        let source: [AgentSharePublicMessage]
        if let recent = next?.recentMessages, !recent.isEmpty {
            source = Array(recent.suffix(3))
        } else {
            source = (next?.messages ?? []).suffix(3).map {
                AgentSharePublicMessage(messageID: $0.messageID, role: $0.role, text: $0.text, execution: nil)
            }
        }
        recentMessageSummaries = source.map {
            RecentMessageSummary(
                id: $0.messageID,
                role: $0.role,
                snippet: AgentSharingMarkdown.compactSnippet($0.text)
            )
        }
    }

    private func applyTransportMeta(requiresInsecureTransportAck: Bool, transportWarning: String?) {
        if requiresInsecureTransportAck {
            self.requiresInsecureTransportAck = true
        }
        if let transportWarning, !transportWarning.isEmpty {
            self.transportWarning = transportWarning
        }
    }

    private func sanitizeShare(_ share: AgentShareMetadata, hubOrigin: URL?) -> AgentShareMetadata {
        var copy = share
        if copy.status == .active,
           let raw = copy.publicURL,
           AgentSharePublicURLValidator.isValid(raw, hubOrigin: hubOrigin, insecureTransportAcknowledged: true) {
            copy.publicURL = raw
        } else {
            copy.publicURL = nil
        }
        return copy
    }

    private static func dedupeMessages<T: Identifiable>(_ items: [T]) -> [T] where T.ID == String {
        var seen: Set<String> = []
        var out: [T] = []
        out.reserveCapacity(items.count)
        for item in items where seen.insert(item.id).inserted {
            out.append(item)
        }
        return out
    }

    func setSelection(_ next: AgentShareSelection) {
        guard !busy, !disposed else { return }
        selection = next
        invalidatePreview()
    }

    func setSelectionMode(_ mode: AgentShareSelection.Mode) {
        guard !busy, !disposed else { return }
        switch mode {
        case .all:
            selection = .all
        case .from:
            let first = catalog?.messages.first(where: \.selectable)?.messageID ?? ""
            selection = .from(first)
        case .individual:
            selection = .individual([])
        }
        invalidatePreview()
    }

    func toggleIndividualMessage(_ id: String) {
        guard !busy, !disposed,
              catalog?.messages.contains(where: { $0.messageID == id && $0.selectable }) == true else { return }
        switch selection {
        case .all:
            return
        case .from:
            selection = .from(id)
        case .individual(var ids):
            if let existing = ids.firstIndex(of: id) {
                ids.remove(at: existing)
            } else {
                guard ids.count < 1000 else { return }
                ids.append(id)
            }
            selection = .individual(ids)
        }
        invalidatePreview()
    }

    func toggleRemovedMessage(_ id: String) {
        guard !busy, !disposed, !replacing, isActiveTarget,
              sealed?.messages.contains(where: { $0.messageID == id }) == true else { return }
        if let index = removedIDs.firstIndex(of: id) {
            removedIDs.remove(at: index)
        } else {
            guard removedIDs.count < 1000 else { return }
            removedIDs.append(id)
        }
        invalidatePreview()
    }

    func clearRemoved() {
        guard !busy, !disposed else { return }
        removedIDs = []
        invalidatePreview()
    }

    func setIncludeFuture(_ value: Bool) {
        guard !busy, !disposed else { return }
        includeFuture = value
        invalidatePreview()
    }

    func setShowTools(_ value: Bool) {
        guard !busy, !disposed else { return }
        showTools = isAssistant ? false : value
        invalidatePreview()
    }

    func setOpenAt(_ value: AgentShareOpenAt) {
        guard !busy, !disposed else { return }
        openAt = value
        saveRememberedOpenAt(value)
        invalidatePreview()
    }

    func setLifetime(_ value: AgentShareLifetime) {
        guard !busy, !disposed else { return }
        lifetime = value
        invalidatePreview()
    }

    func setExpiresAt(_ iso: String) {
        guard !busy, !disposed else { return }
        expiresAt = iso
        invalidatePreview()
    }

    func setExpiryDate(_ date: Date) {
        setExpiresAt(AgentShareDates.formatISO(date))
    }

    func setTransportAcknowledged(_ value: Bool) {
        guard !busy, !disposed else { return }
        transportAcknowledged = value && requiresTransportAck
    }

    func keepSealedSelection() {
        guard !busy, !disposed else { return }
        replacing = false
        setCatalog(nil)
        invalidatePreview()
    }

    func copyPublicURL(_ write: (String) -> Void) -> Bool {
        guard let url = publicURL else { return false }
        let ok = copyShareURL(url, shareID: target?.shareID ?? "created", write)
        if ok { copied = true }
        return ok
    }

    func copyShareURL(_ url: String, shareID: String, _ write: (String) -> Void) -> Bool {
        guard !disposed, !url.isEmpty, isCurrentlyValid() else {
            if transport != nil && !isCurrentlyValid() {
                publicURL = nil
                copiedShareID = nil
                errorCode = "scope_changed"
            }
            return false
        }
        write(url)
        copiedShareID = shareID
        if shareID == target?.shareID { copied = true }
        return true
    }

    // MARK: - Network Actions

    private func requireTransport() throws -> any AgentSharingTransport {
        guard !disposed, let transport else {
            throw AgentShareError(code: "authority_unavailable")
        }
        guard isCurrentlyValid() else {
            throw AgentShareError(code: "scope_changed")
        }
        return transport
    }

    private func run(_ operation: () async throws -> Void) async {
        guard !disposed, !busy else { return }
        busy = true
        errorCode = nil
        let captured = epoch
        defer {
            if !disposed, captured == epoch { busy = false }
        }
        do {
            _ = try requireTransport()
            try await operation()
            _ = try requireTransport()
        } catch is CancellationError {
            return
        } catch let error as AgentShareError {
            if !disposed, captured == epoch {
                errorCode = error.code
                if error.code == "scope_changed" {
                    publicURL = nil
                    copiedShareID = nil
                    invalidatePreview()
                }
            }
        } catch {
            if !disposed, captured == epoch {
                errorCode = "failure"
            }
        }
    }

    func list() async {
        await run {
            let api = try requireTransport()
            let response = try await api.list()
            _ = try requireTransport()
            shares = response.shares.map { sanitizeShare($0, hubOrigin: api.hubOrigin) }
            stage = .list
            copied = false
            copiedShareID = nil
            issuingLinkID = nil
            issuedLinkIDs.removeAll()
            requiresInsecureTransportAck = false
            transportWarning = nil
            invalidatePreview()
        }
    }

    func issueLink(shareID: String) async {
        guard !disposed, !busy, issuingLinkID == nil else { return }
        await run {
            let api = try requireTransport()
            issuingLinkID = shareID
            if copiedShareID == shareID { copiedShareID = nil }
            defer {
                if issuingLinkID == shareID { issuingLinkID = nil }
            }
            let result: AgentShareIssueLinkResponse
            do {
                result = try await api.issueLink(shareID: shareID)
                _ = try requireTransport()
            } catch let error as AgentShareError where Self.isMissingOptionalEndpoint(error.code) {
                linkRecoveryUnavailable = true
                return
            }
            guard AgentSharePublicURLValidator.isValid(
                result.publicURL,
                hubOrigin: api.hubOrigin,
                insecureTransportAcknowledged: true
            ) else {
                throw AgentShareError(code: "invalid_response")
            }
            var rawShare = result.share
            rawShare.publicURL = result.publicURL
            let updated = sanitizeShare(rawShare, hubOrigin: api.hubOrigin)
            shares = shares.map { $0.shareID == shareID ? updated : $0 }
            if target?.shareID == shareID {
                target = updated
                if let url = updated.publicURL { publicURL = url }
            }
            issuedLinkIDs.insert(shareID)
        }
    }

    private static func isMissingOptionalEndpoint(_ code: String) -> Bool {
        code == "route_not_found" || code == "method_not_allowed" || code == "not_implemented" || code == "hub_outdated"
    }

    func beginCreate() async {
        await run {
            let api = try requireTransport()
            stage = .create
            target = nil
            publicURL = nil
            copied = false
            copiedShareID = nil
            setCatalog(nil)
            sealed = nil
            replacing = false
            removedIDs = []
            selection = .all
            includeFuture = false
            showTools = false
            openAt = loadRememberedOpenAt()
            lifetime = .threeDays
            requiresInsecureTransportAck = false
            transportWarning = nil
            seenCatalogCursors.removeAll()
            invalidatePreview()
            let loaded = try await api.catalog(snapshotID: nil, cursor: nil)
            _ = try requireTransport()
            setCatalog(loaded)
            applyTransportMeta(
                requiresInsecureTransportAck: loaded.requiresInsecureTransportAck,
                transportWarning: loaded.transportWarning
            )
        }
    }

    func refreshCatalog() async {
        await run {
            let api = try requireTransport()
            invalidatePreview()
            selection = .all
            requiresInsecureTransportAck = false
            transportWarning = nil
            seenCatalogCursors.removeAll()
            let loaded = try await api.catalog(snapshotID: nil, cursor: nil)
            _ = try requireTransport()
            setCatalog(loaded)
            applyTransportMeta(
                requiresInsecureTransportAck: loaded.requiresInsecureTransportAck,
                transportWarning: loaded.transportWarning
            )
        }
    }

    func moreCatalog() async {
        guard !disposed, !busy, !loadingMoreCatalog,
              let base = catalog,
              let snapshotID = base.snapshotID,
              let cursor = base.nextCursor else { return }
        loadingMoreCatalog = true
        errorCode = nil
        let captured = epoch
        defer {
            if !disposed, captured == epoch { loadingMoreCatalog = false }
        }
        do {
            let api = try requireTransport()
            guard seenCatalogCursors.insert(cursor).inserted, base.messages.count < 10_000 else {
                throw AgentShareError(code: "source_limit")
            }
            let page = try await api.catalog(snapshotID: snapshotID, cursor: cursor)
            _ = try requireTransport()
            guard captured == epoch, catalog == base else { return }
            guard page.snapshotID == base.snapshotID,
                  page.snapshotVersion == base.snapshotVersion else {
                throw AgentShareError(code: "revision_conflict")
            }
            var merged = page
            merged.messages = Self.dedupeMessages(base.messages + page.messages)
            if merged.omissions.isEmpty { merged.omissions = base.omissions }
            if merged.omissionCounts.isEmpty { merged.omissionCounts = base.omissionCounts }
            if merged.firstMessageAt == nil { merged.firstMessageAt = base.firstMessageAt }
            if merged.lastMessageAt == nil { merged.lastMessageAt = base.lastMessageAt }
            if base.recentMessages?.isEmpty == false { merged.recentMessages = base.recentMessages }
            merged.automatedSummaryWarning = merged.automatedSummaryWarning || base.automatedSummaryWarning
            merged.requiresInsecureTransportAck = merged.requiresInsecureTransportAck || base.requiresInsecureTransportAck
            if merged.transportWarning == nil { merged.transportWarning = base.transportWarning }
            if merged.messages.count > 10_000 { throw AgentShareError(code: "source_limit") }
            setCatalog(merged)
        } catch is CancellationError {
            return
        } catch let error as AgentShareError {
            if !disposed, captured == epoch {
                errorCode = error.code
                if error.code == "scope_changed" {
                    publicURL = nil
                    copiedShareID = nil
                    invalidatePreview()
                }
            }
        } catch {
            if !disposed, captured == epoch { errorCode = "failure" }
        }
    }

    func edit(shareID: String) async {
        await run {
            let api = try requireTransport()
            let detail = try await api.get(shareID: shareID)
            _ = try requireTransport()
            let previousTargetID = target?.shareID
            let share = sanitizeShare(detail.share, hubOrigin: api.hubOrigin)
            stage = .edit
            target = share
            canWiden = detail.canWiden
            widenReason = detail.reason
            includeFuture = share.includeFuture
            showTools = isAssistant ? false : share.showTools
            openAt = share.effectiveOpenAt
            expiresAt = share.expiresAt
            replacing = false
            removedIDs = []
            setCatalog(nil)
            sealed = nil
            if let activeURL = share.publicURL {
                publicURL = activeURL
            } else if previousTargetID != share.shareID {
                publicURL = nil
            }
            copied = false
            copiedShareID = nil
            requiresInsecureTransportAck = false
            transportWarning = nil
            applyTransportMeta(
                requiresInsecureTransportAck: detail.requiresInsecureTransportAck,
                transportWarning: detail.transportWarning
            )
            seenSealedCursors.removeAll()
            invalidatePreview()

            let page = try await api.messages(shareID: shareID, cursor: nil)
            _ = try requireTransport()
            guard page.revision == share.revision,
                  page.contentVersion == share.contentVersion else {
                throw AgentShareError(code: "revision_conflict")
            }
            sealed = page
        }
    }

    func moreSealed() async {
        guard !disposed, !busy, !loadingMoreSealed,
              let base = sealed, let target, let cursor = base.nextCursor else { return }
        loadingMoreSealed = true
        errorCode = nil
        let captured = epoch
        defer {
            if !disposed, captured == epoch { loadingMoreSealed = false }
        }
        do {
            let api = try requireTransport()
            guard seenSealedCursors.insert(cursor).inserted, base.messages.count < 10_000 else {
                throw AgentShareError(code: "source_limit")
            }
            let page = try await api.messages(shareID: target.shareID, cursor: cursor)
            _ = try requireTransport()
            guard captured == epoch, sealed == base else { return }
            guard page.revision == base.revision, page.contentVersion == base.contentVersion else {
                sealed = nil
                removedIDs = []
                throw AgentShareError(code: "revision_conflict")
            }
            var merged = page
            merged.messages = Self.dedupeMessages(base.messages + page.messages)
            if merged.messages.count > 10_000 { throw AgentShareError(code: "source_limit") }
            sealed = merged
        } catch is CancellationError {
            return
        } catch let error as AgentShareError {
            if !disposed, captured == epoch {
                errorCode = error.code
                if error.code == "scope_changed" {
                    publicURL = nil
                    copiedShareID = nil
                    invalidatePreview()
                }
            }
        } catch {
            if !disposed, captured == epoch { errorCode = "failure" }
        }
    }

    func replaceSelection() async {
        guard canWiden else { return }
        await run {
            let api = try requireTransport()
            replacing = true
            removedIDs = []
            selection = .all
            seenCatalogCursors.removeAll()
            invalidatePreview()
            let loaded = try await api.catalog(snapshotID: nil, cursor: nil)
            _ = try requireTransport()
            setCatalog(loaded)
            applyTransportMeta(
                requiresInsecureTransportAck: loaded.requiresInsecureTransportAck,
                transportWarning: loaded.transportWarning
            )
        }
    }

    func loadPreview() async {
        guard let policy = currentPolicy else { return }
        if case .update(let update) = policy, let removed = update.removeMessageIDs, !removed.isEmpty { return }
        await run {
            let api = try requireTransport()
            invalidatePreview()
            let loaded: AgentSharePreview
            switch policy {
            case .create(let createPolicy):
                loaded = try await api.previewCreate(createPolicy)
            case .update(let updatePolicy):
                guard let shareID = target?.shareID else { throw AgentShareError(code: "failure") }
                loaded = try await api.previewUpdate(updatePolicy, shareID: shareID)
            }
            _ = try requireTransport()
            prepared = policy
            preview = loaded
            applyTransportMeta(
                requiresInsecureTransportAck: loaded.requiresInsecureTransportAck,
                transportWarning: loaded.transportWarning
            )
        }
    }

    func morePreview() async {
        guard !disposed, !busy, !loadingOlderPreview,
              let base = preview, let cursor = base.nextCursor else { return }
        loadingOlderPreview = true
        errorCode = nil
        let captured = epoch
        defer {
            if !disposed, captured == epoch { loadingOlderPreview = false }
        }
        do {
            let api = try requireTransport()
            guard seenPreviewCursors.insert(cursor).inserted, base.messages.count < 10_000 else {
                invalidatePreview()
                throw AgentShareError(code: "source_limit")
            }
            let page = try await api.previewPage(previewID: base.previewID, cursor: cursor)
            _ = try requireTransport()
            guard captured == epoch, preview == base else { return }
            guard page.previewID == base.previewID,
                  page.policyVersion == base.policyVersion,
                  page.expiresAt == base.expiresAt,
                  page.requiresInsecureTransportAck == base.requiresInsecureTransportAck else {
                invalidatePreview()
                throw AgentShareError(code: "revision_conflict")
            }
            var merged = page
            // Preview pages arrive newest-batch-first (order=desc), so older batches prepend above current messages.
            merged.messages = Self.dedupeMessages(page.messages + base.messages)
            if merged.omissions.isEmpty { merged.omissions = base.omissions }
            if merged.omissionCounts.isEmpty { merged.omissionCounts = base.omissionCounts }
            merged.automatedSummaryWarning = merged.automatedSummaryWarning || base.automatedSummaryWarning
            if merged.messages.count > 10_000 {
                invalidatePreview()
                throw AgentShareError(code: "source_limit")
            }
            preview = merged
        } catch is CancellationError {
            return
        } catch let error as AgentShareError {
            if !disposed, captured == epoch {
                errorCode = error.code
                if error.code == "scope_changed" {
                    publicURL = nil
                    copiedShareID = nil
                    invalidatePreview()
                }
            }
        } catch {
            if !disposed, captured == epoch { errorCode = "failure" }
        }
    }

    func save() async {
        guard canSave, let policy = currentPolicy else { return }
        let ack: AgentShareAcknowledgement? = (requiresTransportAck && transportAcknowledged)
            ? AgentShareAcknowledgement(insecureTransport: true)
            : nil

        await run {
            let api = try requireTransport()
            switch policy {
            case .create(let createPolicy):
                do {
                    let result = try await api.create(createPolicy, acknowledgement: ack, clientRequestID: UUID().uuidString.lowercased())
                    _ = try requireTransport()
                    guard AgentSharePublicURLValidator.isValid(
                        result.publicURL,
                        hubOrigin: api.hubOrigin,
                        insecureTransportAcknowledged: ack?.insecureTransport == true
                    ) else {
                        throw AgentShareError(code: "invalid_response")
                    }
                    var rawShare = result.share
                    rawShare.publicURL = result.publicURL
                    let savedShare = sanitizeShare(rawShare, hubOrigin: api.hubOrigin)
                    publicURL = result.publicURL
                    copied = false
                    copiedShareID = nil
                    target = savedShare
                    shares = [savedShare] + shares.filter { $0.shareID != savedShare.shareID }
                    stage = .created
                    invalidatePreview()
                } catch let error as AgentShareError {
                    invalidatePreview()
                    let preserve: Set<String> = [
                        "public_origin_unavailable", "revision_conflict",
                        "owner_enrollment_required", "ownership_unbound", "manager_owner_unbound",
                        "empty_after_filter", "conversation_cleared", "conversation_archived",
                        "hub_outdated", "not_owner", "scope_changed",
                        "source_unsupported", "source_incomplete", "source_limit",
                        "node_outdated", "machine_offline", "mesh_machine_unsupported",
                        "manager_unsupported", "insecure_transport_ack_required",
                    ]
                    if preserve.contains(error.code) { throw error }
                    throw AgentShareError(code: "lost")
                } catch is CancellationError {
                    invalidatePreview()
                    throw CancellationError()
                } catch {
                    invalidatePreview()
                    throw AgentShareError(code: "lost")
                }

            case .update(let updatePolicy):
                guard let currentTarget = target else { throw AgentShareError(code: "failure") }
                let result = try await api.update(shareID: currentTarget.shareID, policy: updatePolicy, acknowledgement: ack)
                _ = try requireTransport()
                var rawShare = result.share
                if rawShare.publicURL == nil, rawShare.status == .active {
                    rawShare.publicURL = currentTarget.publicURL
                }
                let updated = sanitizeShare(rawShare, hubOrigin: api.hubOrigin)
                self.target = updated
                if let activeURL = updated.publicURL {
                    publicURL = activeURL
                }
                shares = shares.map { $0.shareID == updated.shareID ? updated : $0 }
                invalidatePreview()
                sealed = nil
                removedIDs = []
                replacing = false
                includeFuture = updated.includeFuture
                showTools = isAssistant ? false : updated.showTools
                openAt = updated.effectiveOpenAt
                expiresAt = updated.expiresAt
                seenSealedCursors.removeAll()
                let page = try await api.messages(shareID: updated.shareID, cursor: nil)
                _ = try requireTransport()
                guard page.revision == updated.revision,
                      page.contentVersion == updated.contentVersion else {
                    throw AgentShareError(code: "revision_conflict")
                }
                sealed = page
            }
        }
    }

    func revoke() async {
        guard let target, target.status == .active else { return }
        await run {
            let api = try requireTransport()
            let result = try await api.revoke(shareID: target.shareID, expectedRevision: target.revision)
            _ = try requireTransport()
            guard result.shareID == target.shareID,
                  result.status == .revoked,
                  result.revision == target.revision + 1 else {
                throw AgentShareError(code: "invalid_response")
            }
            var updated = target
            updated.status = .revoked
            updated.revision = result.revision
            updated.publicURL = nil
            self.target = updated
            shares = shares.map { $0.shareID == updated.shareID ? updated : $0 }
            sealed = nil
            publicURL = nil
            copied = false
            copiedShareID = nil
            invalidatePreview()
        }
    }
}
