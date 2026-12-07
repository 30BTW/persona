import Foundation
import Observation

/// Sheet-local, nonpersistent controller for Agent conversation sharing.
/// One-time bearer URLs exist in memory only while the `.created` screen is shown and are wiped on leave or dispose.
@MainActor @Observable
final class AgentSharingModel {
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

    var stage: Stage = .list
    var busy = false
    var errorCode: String?
    var shares: [AgentShareMetadata] = []
    var catalog: AgentShareCatalog?
    var target: AgentShareMetadata?
    var canWiden = false
    var widenReason: String?
    var selection: AgentShareSelection = .all
    var includeFuture = false
    var showTools = false
    var lifetime: AgentShareLifetime = .threeDays
    var expiresAt = ""
    var replacing = false
    var sealed: AgentShareMessagePage?
    var removedIDs: [String] = []
    var preview: AgentSharePreview?
    var acknowledged = false
    var transportAcknowledged = false
    var publicURL: String?
    var copied = false
    var isAssistant = false
    var claimPreview: AgentShareOwnershipClaimPreview?
    var claimAcknowledged = false
    private(set) var expiryTick = 0

    @ObservationIgnored private var transport: (any AgentSharingTransport)?
    @ObservationIgnored private var mainActorScopeCheck: (@MainActor () -> Bool)?
    @ObservationIgnored private var onInvalidateAuthority: (() -> Void)?
    @ObservationIgnored private var nowProvider: @Sendable () -> Date = Date.init
    @ObservationIgnored private var disposed = false
    @ObservationIgnored private var epoch: UInt64 = 0
    @ObservationIgnored private var prepared: PreparedPolicy?
    @ObservationIgnored private var seenCatalogCursors: Set<String> = []
    @ObservationIgnored private var seenSealedCursors: Set<String> = []
    @ObservationIgnored private var seenPreviewCursors: Set<String> = []
    @ObservationIgnored private var seenClaimPreviewCursors: Set<String> = []

    /// Trivial initializer for `@State` (P3).
    init() {}

    func configure(
        transport: any AgentSharingTransport,
        isAssistant: Bool = false,
        mainActorScopeCheck: (@MainActor () -> Bool)? = nil,
        onInvalidateAuthority: (() -> Void)? = nil,
        now: @escaping @Sendable () -> Date = Date.init
    ) {
        self.transport = transport
        self.isAssistant = isAssistant
        if isAssistant { self.showTools = false }
        self.mainActorScopeCheck = mainActorScopeCheck
        self.onInvalidateAuthority = onInvalidateAuthority
        self.nowProvider = now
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
        catalog = nil
        sealed = nil
        shares = []
        target = nil
        prepared = nil
        copied = false
        acknowledged = false
        transportAcknowledged = false
        removedIDs = []
        invalidateClaim()
        seenCatalogCursors.removeAll()
        seenSealedCursors.removeAll()
        seenPreviewCursors.removeAll()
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

    var selectedCount: Int? {
        guard let catalog else { return nil }
        switch selection {
        case .all:
            return catalog.totalMessages
        case .individual(let ids):
            return ids.count
        case .from(let id):
            guard !id.isEmpty,
                  let index = catalog.messages.firstIndex(where: { $0.messageID == id }) else {
                return nil
            }
            return max(0, catalog.totalMessages - index)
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
        if needsPreview(for: update, target: target) {
            guard canWiden, removedIDs.isEmpty else { return nil }
            update.expectedContentVersion = target.contentVersion
        }
        return .update(update)
    }

    private func needsPreview(for update: AgentShareUpdatePolicy, target: AgentShareMetadata) -> Bool {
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

    var needsPreview: Bool {
        if stage == .create { return true }
        guard case .update(let update)? = currentPolicy, let target else { return false }
        return needsPreview(for: update, target: target)
    }

    var canRequestPreview: Bool {
        !busy && needsPreview && currentPolicy != nil && removedIDs.isEmpty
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

    var previewValid: Bool {
        _ = expiryTick
        guard let preview,
              !preview.previewID.isEmpty,
              preview.canCreate,
              preview.reason != "empty_after_filter",
              preview.nextCursor == nil,
              let expires = AgentShareDates.parseISO(preview.expiresAt),
              expires > nowProvider(),
              let prepared,
              prepared == currentPolicy,
              isCurrentlyValid() else {
            return false
        }
        return true
    }

    var canSave: Bool {
        guard !busy, currentPolicy != nil else { return false }
        if !needsPreview { return true }
        guard acknowledged, previewValid else { return false }
        if preview?.requiresInsecureTransportAck == true {
            return transportAcknowledged
        }
        return true
    }

    var nextExpiryDeadline: Date? {
        let dates = [preview?.expiresAt, catalog?.expiresAt, claimPreview?.expiresAt]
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

    var isClaimPreviewExpired: Bool {
        _ = expiryTick
        guard let claimPreview else { return false }
        guard let expires = AgentShareDates.parseISO(claimPreview.expiresAt) else { return true }
        return expires <= nowProvider()
    }

    var claimPreviewValid: Bool {
        _ = expiryTick
        guard !isAssistant,
              let claimPreview,
              !claimPreview.verificationID.isEmpty,
              !claimPreview.verificationVersion.isEmpty,
              claimPreview.nextCursor == nil,
              claimPreview.complete,
              let expires = AgentShareDates.parseISO(claimPreview.expiresAt),
              expires > nowProvider(),
              isCurrentlyValid() else {
            return false
        }
        return true
    }

    var canConfirmClaim: Bool {
        !busy && claimAcknowledged && claimPreviewValid
    }

    func markExpiryTick() {
        expiryTick &+= 1
    }

    private func invalidateClaim() {
        claimPreview = nil
        claimAcknowledged = false
        seenClaimPreviewCursors.removeAll()
    }

    func setClaimAcknowledged(_ value: Bool) {
        guard !busy, !disposed else { return }
        claimAcknowledged = value && claimPreviewValid
    }

    func loadClaimPreview() async {
        guard !disposed else { return }
        if isAssistant {
            invalidateClaim()
            errorCode = "source_unsupported"
            return
        }
        guard isClaimingCandidate else { return }
        await run {
            let api = try requireTransport()
            invalidateClaim()
            let loaded = try await api.claimPreview(verificationID: nil, cursor: nil)
            _ = try requireTransport()
            claimPreview = loaded
        }
    }

    func moreClaimPreview() async {
        guard !disposed else { return }
        if isAssistant {
            invalidateClaim()
            errorCode = "source_unsupported"
            return
        }
        guard isClaimingCandidate,
              let base = claimPreview,
              let cursor = base.nextCursor else { return }
        await run {
            let api = try requireTransport()
            guard seenClaimPreviewCursors.insert(cursor).inserted, base.preview.count < 10_000 else {
                invalidateClaim()
                throw AgentShareError(code: "source_limit")
            }
            let page = try await api.claimPreview(verificationID: base.verificationID, cursor: cursor)
            _ = try requireTransport()
            guard page.verificationID == base.verificationID,
                  page.verificationVersion == base.verificationVersion,
                  page.incarnation == base.incarnation,
                  page.expiresAt == base.expiresAt,
                  claimPreview == base else {
                invalidateClaim()
                throw AgentShareError(code: "inspection_changed")
            }
            var merged = page
            merged.preview = base.preview + page.preview
            if merged.preview.count > 10_000 {
                invalidateClaim()
                throw AgentShareError(code: "source_limit")
            }
            claimPreview = merged
        }
    }

    func confirmClaim() async {
        guard !disposed else { return }
        if isAssistant {
            invalidateClaim()
            errorCode = "source_unsupported"
            return
        }
        guard isClaimingCandidate,
              let currentClaim = claimPreview,
              claimAcknowledged,
              !busy else { return }
        guard isCurrentlyValid() else {
            invalidateClaim()
            invalidatePreview()
            publicURL = nil
            errorCode = "scope_changed"
            return
        }
        guard claimPreviewValid else { return }
        await run {
            let api = try requireTransport()
            do {
                _ = try await api.claimConfirm(
                    verificationID: currentClaim.verificationID,
                    verificationVersion: currentClaim.verificationVersion
                )
                _ = try requireTransport()
            } catch {
                invalidateClaim()
                throw error
            }
            invalidateClaim()
            invalidatePreview()
            catalog = nil
            selection = .all
            seenCatalogCursors.removeAll()
            let loaded = try await api.catalog(snapshotID: nil, cursor: nil)
            _ = try requireTransport()
            catalog = loaded
        }
    }

    // MARK: - Local Mutations

    private func invalidatePreview() {
        preview = nil
        prepared = nil
        acknowledged = false
        transportAcknowledged = false
        seenPreviewCursors.removeAll()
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

    func setAcknowledged(_ value: Bool) {
        guard !busy, !disposed else { return }
        acknowledged = value && previewValid
    }

    func setTransportAcknowledged(_ value: Bool) {
        guard !busy, !disposed else { return }
        transportAcknowledged = value && previewValid && (preview?.requiresInsecureTransportAck == true)
    }

    func keepSealedSelection() {
        guard !busy, !disposed else { return }
        replacing = false
        catalog = nil
        invalidatePreview()
    }

    func copyPublicURL(_ write: (String) -> Void) -> Bool {
        guard !disposed, let url = publicURL, isCurrentlyValid() else {
            if transport != nil && !isCurrentlyValid() {
                publicURL = nil
                errorCode = "scope_changed"
            }
            return false
        }
        write(url)
        copied = true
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
                    invalidatePreview()
                    invalidateClaim()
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
            shares = response.shares
            stage = .list
            publicURL = nil
            copied = false
            invalidatePreview()
            invalidateClaim()
        }
    }

    func beginCreate() async {
        await run {
            let api = try requireTransport()
            stage = .create
            target = nil
            publicURL = nil
            copied = false
            catalog = nil
            sealed = nil
            replacing = false
            removedIDs = []
            selection = .all
            includeFuture = false
            showTools = false
            lifetime = .threeDays
            seenCatalogCursors.removeAll()
            invalidatePreview()
            invalidateClaim()
            let loaded = try await api.catalog(snapshotID: nil, cursor: nil)
            _ = try requireTransport()
            catalog = loaded
        }
    }

    func refreshCatalog() async {
        await run {
            let api = try requireTransport()
            invalidatePreview()
            invalidateClaim()
            selection = .all
            seenCatalogCursors.removeAll()
            let loaded = try await api.catalog(snapshotID: nil, cursor: nil)
            _ = try requireTransport()
            catalog = loaded
        }
    }

    func moreCatalog() async {
        guard let base = catalog,
              let snapshotID = base.snapshotID,
              let cursor = base.nextCursor else { return }
        await run {
            let api = try requireTransport()
            guard seenCatalogCursors.insert(cursor).inserted, base.messages.count < 10_000 else {
                throw AgentShareError(code: "source_limit")
            }
            let page = try await api.catalog(snapshotID: snapshotID, cursor: cursor)
            _ = try requireTransport()
            guard page.snapshotID == base.snapshotID,
                  page.snapshotVersion == base.snapshotVersion,
                  catalog == base else {
                throw AgentShareError(code: "revision_conflict")
            }
            var merged = page
            merged.messages = base.messages + page.messages
            if merged.omissions.isEmpty { merged.omissions = base.omissions }
            if merged.omissionCounts.isEmpty { merged.omissionCounts = base.omissionCounts }
            merged.automatedSummaryWarning = merged.automatedSummaryWarning || base.automatedSummaryWarning
            if merged.messages.count > 10_000 { throw AgentShareError(code: "source_limit") }
            catalog = merged
        }
    }

    func edit(shareID: String) async {
        await run {
            let api = try requireTransport()
            let detail = try await api.get(shareID: shareID)
            _ = try requireTransport()
            stage = .edit
            target = detail.share
            canWiden = detail.canWiden
            widenReason = detail.reason
            includeFuture = detail.share.includeFuture
            showTools = isAssistant ? false : detail.share.showTools
            expiresAt = detail.share.expiresAt
            replacing = false
            removedIDs = []
            catalog = nil
            sealed = nil
            publicURL = nil
            copied = false
            seenSealedCursors.removeAll()
            invalidatePreview()
            invalidateClaim()

            let page = try await api.messages(shareID: shareID, cursor: nil)
            _ = try requireTransport()
            guard page.revision == detail.share.revision,
                  page.contentVersion == detail.share.contentVersion else {
                throw AgentShareError(code: "revision_conflict")
            }
            sealed = page
        }
    }

    func moreSealed() async {
        guard let base = sealed, let target, let cursor = base.nextCursor else { return }
        await run {
            let api = try requireTransport()
            guard seenSealedCursors.insert(cursor).inserted, base.messages.count < 10_000 else {
                throw AgentShareError(code: "source_limit")
            }
            let page = try await api.messages(shareID: target.shareID, cursor: cursor)
            _ = try requireTransport()
            guard page.revision == base.revision, page.contentVersion == base.contentVersion else {
                sealed = nil
                removedIDs = []
                throw AgentShareError(code: "revision_conflict")
            }
            var merged = page
            merged.messages = base.messages + page.messages
            if merged.messages.count > 10_000 { throw AgentShareError(code: "source_limit") }
            sealed = merged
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
            invalidateClaim()
            let loaded = try await api.catalog(snapshotID: nil, cursor: nil)
            _ = try requireTransport()
            catalog = loaded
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
        }
    }

    func morePreview() async {
        guard let base = preview, let cursor = base.nextCursor else { return }
        await run {
            let api = try requireTransport()
            guard seenPreviewCursors.insert(cursor).inserted, base.messages.count < 10_000 else {
                invalidatePreview()
                throw AgentShareError(code: "source_limit")
            }
            let page = try await api.previewPage(previewID: base.previewID, cursor: cursor)
            _ = try requireTransport()
            guard page.previewID == base.previewID,
                  page.policyVersion == base.policyVersion,
                  page.expiresAt == base.expiresAt,
                  page.requiresInsecureTransportAck == base.requiresInsecureTransportAck,
                  preview == base else {
                invalidatePreview()
                throw AgentShareError(code: "revision_conflict")
            }
            var merged = page
            merged.messages = base.messages + page.messages
            if merged.omissions.isEmpty { merged.omissions = base.omissions }
            if merged.omissionCounts.isEmpty { merged.omissionCounts = base.omissionCounts }
            merged.automatedSummaryWarning = merged.automatedSummaryWarning || base.automatedSummaryWarning
            if merged.messages.count > 10_000 {
                invalidatePreview()
                throw AgentShareError(code: "source_limit")
            }
            preview = merged
        }
    }

    func save() async {
        guard canSave, let policy = currentPolicy else { return }
        let currentPreview = preview
        let ack: AgentShareAcknowledgement? = needsPreview && currentPreview != nil
            ? AgentShareAcknowledgement(
                sensitiveContent: true,
                policyVersion: currentPreview!.policyVersion,
                previewID: currentPreview!.previewID,
                insecureTransport: (currentPreview!.requiresInsecureTransportAck && transportAcknowledged) ? true : nil
            )
            : nil

        await run {
            let api = try requireTransport()
            switch policy {
            case .create(let createPolicy):
                guard let ack else { throw AgentShareError(code: "preview_required") }
                do {
                    let result = try await api.create(createPolicy, acknowledgement: ack, clientRequestID: UUID().uuidString.lowercased())
                    _ = try requireTransport()
                    guard AgentSharePublicURLValidator.isValid(
                        result.publicURL,
                        hubOrigin: api.hubOrigin,
                        insecureTransportAcknowledged: ack.insecureTransport == true
                    ) else {
                        throw AgentShareError(code: "invalid_response")
                    }
                    publicURL = result.publicURL
                    copied = false
                    target = result.share
                    shares = [result.share] + shares.filter { $0.shareID != result.share.shareID }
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
                        "manager_unsupported",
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
                guard let target else { throw AgentShareError(code: "failure") }
                let result = try await api.update(shareID: target.shareID, policy: updatePolicy, acknowledgement: ack)
                _ = try requireTransport()
                self.target = result.share
                shares = shares.map { $0.shareID == result.share.shareID ? result.share : $0 }
                invalidatePreview()
                sealed = nil
                removedIDs = []
                replacing = false
                includeFuture = result.share.includeFuture
                showTools = isAssistant ? false : result.share.showTools
                expiresAt = result.share.expiresAt
                seenSealedCursors.removeAll()
                let page = try await api.messages(shareID: result.share.shareID, cursor: nil)
                _ = try requireTransport()
                guard page.revision == result.share.revision,
                      page.contentVersion == result.share.contentVersion else {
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
            self.target = updated
            shares = shares.map { $0.shareID == updated.shareID ? updated : $0 }
            sealed = nil
            publicURL = nil
            copied = false
            invalidatePreview()
            invalidateClaim()
        }
    }
}
