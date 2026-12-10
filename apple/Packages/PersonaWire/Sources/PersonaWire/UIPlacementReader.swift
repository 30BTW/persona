import Foundation
import Observation

/// The optional placement capability and full-access public owner advertised by the Hub.
public struct UIPlacementHello: Decodable, Sendable {
    public static let feature = "ui_placements_v1"
    public static let invalidationType = "ui_placements_changed"
    public static let path = "/api/v1/navigation/placements"

    public let owner: UIPlacementOwnerRef?
    public let advertisesPlacements: Bool
    public var canRead: Bool { owner != nil && advertisesPlacements }

    public init(features: [String], owner: UIPlacementOwnerRef?) {
        self.owner = owner.flatMap { owner in
            owner.kind == .hubPublic && !owner.hubScope.isEmpty && !owner.managerId.rawValue.isEmpty ? owner : nil
        }
        advertisesPlacements = features.contains(Self.feature)
    }

    private enum CodingKeys: String, CodingKey {
        case features
        case owner = "ui_placements_owner"
    }

    public init(from decoder: Decoder) throws {
        let fields = try decoder.container(keyedBy: CodingKeys.self)
        self.init(features: (try? fields.decode([String].self, forKey: .features)) ?? [],
                  owner: try? fields.decode(UIPlacementOwnerRef.self, forKey: .owner))
    }
}

/// Per-pairing placement state for one native region. The last good projection stays usable for the same
/// public owner while it is offline. Editing requires both a current snapshot and a writer for that pairing.
@MainActor @Observable
public final class UIPlacementReader {
    public typealias Read = @MainActor () async throws -> Data
    public typealias Write = @MainActor (UIPlacementPatch) async throws -> Data

    public enum Status: String, Sendable {
        case loading, ready, saving, legacyHub, unavailable, readOnly
    }

    public enum Feedback: String, Sendable {
        case conflict, saveFailed
    }

    public enum Edit: Sendable {
        case setVisibility(UIPlacementVisibility)
        case restoreDefault
    }

    public struct Editor: Equatable, Sendable {
        public let status: Status
        public let visibility: UIPlacementVisibility?
        public let hasOverride: Bool
        public let canRetry: Bool
        public let feedback: Feedback?
    }

    public struct HTTPFailure: Error, Sendable {
        let status: Int
        let code: UIPlacementRejectCode

        public init(status: Int, code: String? = nil) {
            self.status = status
            self.code = UIPlacementRejectCode(rawValue: code ?? "")
        }

        var requiresReread: Bool {
            status == 409 || [.revisionConflict, .recommendationConflict, .anchorUnavailable].contains(code)
        }
    }

    public private(set) var projection: UIPlacementProjection?
    @ObservationIgnored public var onProjectionChanged: (() -> Void)?
    @ObservationIgnored public var onEditorChanged: (() -> Void)?
    private var status: Status = .loading {
        didSet { if oldValue != status { onEditorChanged?() } }
    }
    private var feedback: Feedback? {
        didSet { if oldValue != feedback { onEditorChanged?() } }
    }
    private var entries: [UIPlacementID: UIPlacementProjection.EditEntry] = [:]
    @ObservationIgnored private var owner: UIPlacementOwnerRef?
    @ObservationIgnored private var document: Document?
    @ObservationIgnored private var read: Read?
    @ObservationIgnored private var write: Write?
    @ObservationIgnored private var canRead = false
    @ObservationIgnored private var refresh: Task<Void, Never>?
    @ObservationIgnored private var generation = 0
    @ObservationIgnored private var pendingRevision: UIPlacementRevision?
    @ObservationIgnored private var reconnectedWhileSaving = false
    private let scope: AppleUIPlacementScope
    private let region: UIPlacementRegion

    public init(scope: AppleUIPlacementScope, region: UIPlacementRegion) {
        self.scope = scope
        self.region = region
    }

    @discardableResult
    public func hello(_ hello: UIPlacementHello, write: Write? = nil, read: @escaping Read) -> Task<Void, Never>? {
        refresh?.cancel()
        let sameOwner = owner == hello.owner
        if !sameOwner { install(nil) }
        owner = hello.owner
        self.read = owner == nil ? nil : read
        self.write = owner == nil ? nil : write
        canRead = hello.canRead
        if sameOwner, status == .saving, hello.canRead {
            reconnectedWhileSaving = true
            return nil
        }
        generation += 1
        pendingRevision = nil
        reconnectedWhileSaving = false
        feedback = nil
        if hello.canRead { return reread() }
        status = owner != nil ? .unavailable : hello.advertisesPlacements ? .readOnly : .legacyHub
        return nil
    }

    @discardableResult
    public func invalidate(_ event: UIPlacementInvalidation) -> Task<Void, Never>? {
        // The opted-in event is also a capability signal when the fixed owner was offline at hello.
        guard event.owner == owner, !event.revision.rawValue.isEmpty else { return nil }
        if status == .saving {
            pendingRevision = event.revision
            return nil
        }
        guard event.revision != document?.layout.revision || status == .unavailable else { return nil }
        canRead = true
        return reread()
    }

    public func reset() {
        refresh?.cancel()
        generation += 1
        owner = nil
        read = nil
        write = nil
        canRead = false
        pendingRevision = nil
        reconnectedWhileSaving = false
        feedback = nil
        install(nil)
        status = .loading
    }

    public func editor(for id: UIPlacementID) -> Editor {
        let entry = entries[id]
        return Editor(status: status == .ready && (entry == nil || write == nil) ? .readOnly : status,
                      visibility: projection?.entries.first { $0.id == id }?.visibility,
                      hasOverride: entry?.hasOverride == true,
                      canRetry: status == .unavailable && canRead,
                      feedback: feedback)
    }

    public func retry() {
        guard status == .unavailable, canRead else { return }
        feedback = nil
        reread()
    }

    public func edit(_ edit: Edit, entry id: UIPlacementID) async {
        guard status == .ready, let write, let read, let document, let entry = entries[id] else { return }
        let layout = document.layout
        let target = UIPlacementTarget(scope: UIPlacementScope(scope.rawValue), regionId: region.id, id: id)
        let operations: [UIPlacementOp]
        switch edit {
        case .setVisibility(let visibility):
            guard UIPlacementVisibility.all.contains(visibility) else { return }
            var batch: [UIPlacementOp] = []
            if entry.requiresAdoption {
                batch.append(.adoptRecommendation(UIPlacementAdoptRecommendation(
                    revision: layout.revision, recommendationDigest: document.recommendation.digest,
                    confirmed: [UIPlacementConfirmation(target: target, leaf: .binding)]
                )))
            }
            batch.append(.setVisibility(UIPlacementSetVisibility(target: target, visibility: visibility)))
            operations = batch
        case .restoreDefault:
            guard entry.hasOverride else { return }
            operations = [.clearOverride(UIPlacementClearOverride(target: target, leaf: .visibility))]
        }

        let generation = self.generation
        let patch = UIPlacementPatch(owner: layout.owner, revision: layout.revision, operations: operations)
        feedback = nil
        status = .saving
        do {
            let data = try await write(patch)
            let answer = try await snapshot(data, for: layout.owner, using: document.recommendation)
            guard generation == self.generation else { return }
            install(answer)
            status = .ready
        } catch {
            guard generation == self.generation else { return }
            if let failure = error as? HTTPFailure, failure.requiresReread {
                // Write conflicts require a fresh GET, followed by another explicit choice from the user.
                pendingRevision = nil
                reconnectedWhileSaving = false
                do {
                    let data = try await read()
                    let answer = try await snapshot(data, for: layout.owner)
                    guard generation == self.generation else { return }
                    install(answer)
                    status = .ready
                    feedback = .conflict
                } catch {
                    guard generation == self.generation else { return }
                    status = .unavailable
                }
            } else if let failure = error as? HTTPFailure, failure.status == 503 {
                status = .unavailable
            } else if let failure = error as? HTTPFailure, failure.status == 403 {
                status = .readOnly
            } else {
                status = .ready
                feedback = .saveFailed
            }
        }
        let revision = pendingRevision
        let needsRead = reconnectedWhileSaving || (revision != nil && revision != self.document?.layout.revision)
        pendingRevision = nil
        reconnectedWhileSaving = false
        if needsRead { reread() }
    }

    @discardableResult
    private func reread() -> Task<Void, Never>? {
        guard let owner, let read else { return nil }
        refresh?.cancel()
        status = .loading
        let task = Task { [weak self] in
            do {
                try Task.checkCancellation()
                let data = try await read()
                guard let self else { return }
                let answer = try await self.snapshot(data, for: owner)
                try Task.checkCancellation()
                self.install(answer)
                self.status = .ready
            } catch {
                guard !Task.isCancelled else { return }
                self?.status = .unavailable
            }
        }
        refresh = task
        return task
    }

    private func install(_ answer: Snapshot?) {
        document = answer?.document
        entries = answer?.entries ?? [:]
        let value = answer?.projection
        guard value != projection else { return }
        projection = value
        onProjectionChanged?()
    }

    private struct Document: Decodable, Sendable {
        let layout: UIPlacementLayout
        let recommendation: UIPlacementRecommendation
    }

    private struct Snapshot: Sendable {
        let document: Document
        let projection: UIPlacementProjection
        let entries: [UIPlacementID: UIPlacementProjection.EditEntry]
    }

    private func snapshot(_ data: Data, for owner: UIPlacementOwnerRef,
                          using recommendation: UIPlacementRecommendation? = nil) async throws -> Snapshot {
        try await Self.decode(data, for: owner, using: recommendation, scope: scope, region: region)
    }

    @concurrent private static func decode(_ data: Data, for owner: UIPlacementOwnerRef,
                                           using recommendation: UIPlacementRecommendation?, scope: AppleUIPlacementScope,
                                           region: UIPlacementRegion) async throws -> Snapshot {
        let document: Document
        if let recommendation {
            let receipt = try JSON.decoder.decode(UIPlacementReceipt.self, from: data)
            document = Document(layout: receipt.layout, recommendation: recommendation)
        } else {
            document = try JSON.decoder.decode(Document.self, from: data)
        }
        guard document.layout.owner == owner, !document.layout.revision.rawValue.isEmpty else {
            throw CocoaError(.coderInvalidValue)
        }
        let projection = UIPlacementProjection(layout: document.layout, recommendation: document.recommendation,
                                               scope: scope, region: region)
        let entries = UIPlacementProjection.editEntries(layout: document.layout, recommendation: document.recommendation,
                                                        scope: scope, region: region)
        return Snapshot(document: document, projection: projection, entries: entries)
    }
}
