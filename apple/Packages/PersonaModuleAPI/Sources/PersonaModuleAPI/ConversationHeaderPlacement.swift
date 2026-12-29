import PersonaWire

/// The controls the Apple conversation header can take from the placement contract. Module views and
/// protected host actions still come from their existing registrations and controllers.
public enum ConversationHeaderPlacement: String, CaseIterable, Sendable {
    case overview = "core/conversation.session-overview"
    case files = "core/conversation.files"
    case newChat = "core/conversation.new-chat"
    case share = "core/conversation.share"
    case knowledge = "core/conversation.knowledge"
    case rename = "core/conversation.rename"
    case terminal = "core/conversation.terminal"
    case find = "core/conversation.find"
    case contextDetails = "core/conversation.context-details"

    public static let region = UIPlacementRegion(
        id: UIPlacementRegionID("core/conversation.header"),
        entries: Set(allCases.map(\.id))
    )

    public var id: UIPlacementID { UIPlacementID(rawValue) }

    public func shows(in projection: UIPlacementProjection?) -> Bool { projection?.visibility(of: id) != .hidden }

    public static func actions(on scope: AppleUIPlacementScope) -> [Self] {
        allCases.filter { $0.isHosted(on: scope) }
    }

    public func isHosted(on scope: AppleUIPlacementScope) -> Bool {
        switch scope {
        case .iPhone:
            // Find in Chat and Context Details are iPad/Duo regular-width only (#45619).
            self == .overview || self == .files || self == .newChat || self == .share
                || self == .knowledge || self == .rename || self == .terminal
        case .iPad: self != .newChat
        case .mac: self == .terminal
        }
    }

    public func visibility(in projection: UIPlacementProjection?, on scope: AppleUIPlacementScope) -> UIPlacementVisibility {
        // These menu-only entries start hidden in the recommendation. Adoption writes the
        // recommendation value into the resolved projection but no device override exists; only
        // an explicit device choice governs, otherwise keep the shipped More position.
        if self == .find || self == .contextDetails {
            if let device = projection?.deviceVisibility(of: id) { return device }
            return fixedPosition ?? defaultVisibility(on: scope)
        }
        return projection?.visibility(of: id) ?? defaultVisibility(on: scope)
    }

    /// Shipped menu position before adoption for entries whose catalog recommendation starts hidden.
    public var fixedPosition: UIPlacementVisibility? {
        switch self {
        case .find, .contextDetails: .more
        default: nil
        }
    }

    /// The Phase 3 recommendations for these hosts, including the form-factor overrides.
    public func defaultVisibility(on scope: AppleUIPlacementScope) -> UIPlacementVisibility {
        guard isHosted(on: scope) else { return .hidden }
        switch self {
        case .overview, .newChat: return .pinned
        case .terminal: return scope == .mac ? .pinned : .more
        case .files, .share, .knowledge, .rename: return .more
        case .find, .contextDetails: return .hidden
        }
    }
}
