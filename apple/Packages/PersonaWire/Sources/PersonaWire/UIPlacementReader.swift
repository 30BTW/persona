import Foundation
import Observation

/// The optional placement capability and full-access public owner advertised by the Hub.
public struct UIPlacementHello: Decodable, Sendable {
    public static let feature = "ui_placements_v1"
    public static let invalidationType = "ui_placements_changed"
    public static let path = "/api/v1/navigation/placements"

    public let owner: UIPlacementOwnerRef?
    public let canRead: Bool

    public init(features: [String], owner: UIPlacementOwnerRef?) {
        self.owner = owner.flatMap { owner in
            owner.kind == .hubPublic && !owner.hubScope.isEmpty && !owner.managerId.rawValue.isEmpty ? owner : nil
        }
        canRead = self.owner != nil && features.contains(Self.feature)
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

/// A per-pairing reader for one native region. A last good projection is usable only while the socket
/// identifies the same public owner, including its Hub scope. A cold start can draw the native default immediately.
@MainActor @Observable
public final class UIPlacementReader {
    public typealias Read = @MainActor () async throws -> Data

    public private(set) var projection: UIPlacementProjection?
    @ObservationIgnored public var onProjectionChanged: (() -> Void)?
    @ObservationIgnored private var owner: UIPlacementOwnerRef?
    @ObservationIgnored private var revision: UIPlacementRevision?
    @ObservationIgnored private var read: Read?
    @ObservationIgnored private var refresh: Task<Void, Never>?
    private let scope: AppleUIPlacementScope
    private let region: UIPlacementRegion

    public init(scope: AppleUIPlacementScope, region: UIPlacementRegion) {
        self.scope = scope
        self.region = region
    }

    @discardableResult
    public func hello(_ hello: UIPlacementHello, read: @escaping Read) -> Task<Void, Never>? {
        refresh?.cancel()
        if owner != hello.owner {
            owner = hello.owner
            revision = nil
            publish(nil)
        }
        self.read = owner == nil ? nil : read
        return hello.canRead ? reread() : nil
    }

    @discardableResult
    public func invalidate(_ event: UIPlacementInvalidation) -> Task<Void, Never>? {
        // The opted-in event is also a capability signal when the fixed owner was offline at hello.
        guard event.owner == owner, !event.revision.rawValue.isEmpty, event.revision != revision else { return nil }
        return reread()
    }

    public func reset() {
        refresh?.cancel()
        owner = nil
        read = nil
        revision = nil
        publish(nil)
    }

    private func reread() -> Task<Void, Never>? {
        guard let owner, let read else { return nil }
        refresh?.cancel()
        let scope = self.scope
        let region = self.region
        let task = Task { [weak self] in
            guard !Task.isCancelled, let data = try? await read(),
                  let answer = await Self.project(data, for: owner, scope: scope, region: region),
                  !Task.isCancelled, let self else { return }
            self.revision = answer.revision
            self.publish(answer.projection)
        }
        refresh = task
        return task
    }

    private func publish(_ value: UIPlacementProjection?) {
        guard value != projection else { return }
        projection = value
        onProjectionChanged?()
    }

    private struct Document: Decodable {
        let layout: UIPlacementLayout
        let recommendation: UIPlacementRecommendation
    }

    @concurrent private static func project(_ data: Data, for owner: UIPlacementOwnerRef, scope: AppleUIPlacementScope,
                                            region: UIPlacementRegion) async -> (revision: UIPlacementRevision, projection: UIPlacementProjection)? {
        guard let document = try? JSON.decoder.decode(Document.self, from: data),
              document.layout.owner == owner, !document.layout.revision.rawValue.isEmpty else { return nil }
        let projection = UIPlacementProjection(layout: document.layout, recommendation: document.recommendation,
                                               scope: scope, region: region)
        return (document.layout.revision, projection)
    }
}
