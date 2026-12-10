/// The scope each Apple host uses when evaluating accepted placements.
public enum AppleUIPlacementScope: String, CaseIterable, Sendable {
    case iPhone = "ios:compact"
    case iPad = "ios:regular"
    case mac = "macos:regular"

    private var host: String {
        switch self {
        case .iPhone, .iPad: "ios"
        case .mac: "macos"
        }
    }

    fileprivate var layers: [UIPlacementScope] {
        [UIPlacementScope("global"), UIPlacementScope(self == .iPhone ? "compact" : "regular"), UIPlacementScope(rawValue)]
    }

    fileprivate func implements(_ entry: UIPlacementEntry) -> Bool {
        entry.binding?.hosts.contains(host) == true
    }

    fileprivate func buckets(_ sheet: [UIPlacementBucket], in region: UIPlacementRegionID) -> [UIPlacementBucket] {
        layers.compactMap { layer in sheet.first { $0.scope == layer && $0.regionId == region } }
    }
}

/// What the native host has registered for a region. Open IDs on the wire cannot create native controls.
public struct UIPlacementRegion: Sendable {
    public let id: UIPlacementRegionID
    public let entries: Set<UIPlacementID>
    public let variants: Set<UIPlacementVariantID>

    public init(id: UIPlacementRegionID, entries: Set<UIPlacementID>, variants: Set<UIPlacementVariantID> = []) {
        self.id = id
        self.entries = entries
        self.variants = variants
    }
}

/// A host's projection of one region. The accepted sheets determine placement. The recommendation only
/// supplies current availability, so a new entry, host binding or default cannot change a frozen layout.
public struct UIPlacementProjection: Equatable, Sendable {
    public struct Entry: Equatable, Sendable {
        public let id: UIPlacementID
        public let visibility: UIPlacementVisibility
        public let group: String?
    }

    public let entries: [Entry]
    public let limit: Int?
    public let variant: UIPlacementVariantID?

    public init(layout: UIPlacementLayout, recommendation: UIPlacementRecommendation,
                scope: AppleUIPlacementScope, region: UIPlacementRegion) {
        let accepted = scope.buckets(layout.baseline, in: region.id) + scope.buckets(layout.overrides, in: region.id)
        let available = Set(Self.combine(scope.buckets(recommendation.baseline, in: region.id)).filter(scope.implements).map(\.id))
        entries = Self.combine(accepted).compactMap { entry in
            guard region.entries.contains(entry.id), available.contains(entry.id), scope.implements(entry),
                  let visibility = entry.visibility else { return nil }
            if case .unknown = visibility { return nil }
            return Entry(id: entry.id, visibility: visibility, group: entry.binding?.group)
        }
        limit = accepted.reversed().lazy.compactMap(\.limit).first
        variant = accepted.reversed().lazy.compactMap(\.variant).first(where: region.variants.contains)
    }

    struct EditEntry: Equatable, Sendable {
        let requiresAdoption: Bool
        let hasOverride: Bool
    }

    static func editEntries(layout: UIPlacementLayout, recommendation: UIPlacementRecommendation,
                            scope: AppleUIPlacementScope, region: UIPlacementRegion) -> [UIPlacementID: EditEntry] {
        let overrides = scope.buckets(layout.overrides, in: region.id)
        let accepted = Set(combine(scope.buckets(layout.baseline, in: region.id) + overrides).filter(scope.implements).map(\.id))
        let local = overrides.first { $0.scope.rawValue == scope.rawValue }?.entries ?? []
        let available = combine(scope.buckets(recommendation.baseline, in: region.id))
        var entries: [UIPlacementID: EditEntry] = [:]
        for entry in available where region.entries.contains(entry.id) && scope.implements(entry) {
            let visibility = local.first { $0.id == entry.id }?.visibility
            if case .unknown? = visibility { continue }
            let requiresAdoption = !accepted.contains(entry.id)
            if requiresAdoption && recommendation.digest.isEmpty { continue }
            entries[entry.id] = EditEntry(requiresAdoption: requiresAdoption, hasOverride: visibility != nil)
        }
        return entries
    }

    /// Match the shared placement spec: merge leaves, then permute only positions occupied by each order's IDs.
    /// Order-only members can be named before the narrower layer that supplies their binding.
    private static func combine(_ layers: [UIPlacementBucket]) -> [UIPlacementEntry] {
        var byID: [UIPlacementID: UIPlacementEntry] = [:]
        var order: [UIPlacementID] = []
        for layer in layers {
            for entry in layer.entries ?? [] {
                if byID[entry.id] == nil { order.append(entry.id) }
                var value = byID[entry.id] ?? UIPlacementEntry(id: entry.id)
                if let binding = entry.binding { value.binding = binding }
                if let visibility = entry.visibility { value.visibility = visibility }
                byID[entry.id] = value
            }
        }
        for layer in layers {
            for id in layer.order ?? [] where byID[id] == nil {
                order.append(id)
                byID[id] = UIPlacementEntry(id: id)
            }
        }
        for layer in layers {
            guard let ranked = layer.order, !ranked.isEmpty else { continue }
            var members = Set<UIPlacementID>()
            var reordered = ranked.filter { members.insert($0).inserted }.makeIterator()
            for i in order.indices where members.contains(order[i]) {
                if let id = reordered.next() { order[i] = id }
            }
        }
        return order.compactMap { byID[$0] }
    }
}
