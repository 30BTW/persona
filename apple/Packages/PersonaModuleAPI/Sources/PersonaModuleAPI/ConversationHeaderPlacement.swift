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
    case runHistory = "core/conversation.run-history"

    public static let region = UIPlacementRegion(
        id: UIPlacementRegionID("core/conversation.header"),
        entries: Set(allCases.map(\.id))
    )

    public var id: UIPlacementID { UIPlacementID(rawValue) }

    public func shows(in projection: UIPlacementProjection?) -> Bool {
        if self == .runHistory { return projection?.visibility(of: id) == .more }
        return projection?.visibility(of: id) != .hidden
    }

    public static func actions(on scope: AppleUIPlacementScope) -> [Self] {
        allCases.filter { $0.isHosted(on: scope) }
    }

    /// Header rows that settings lists only in a regular-width window (iPad, unfolded Duo).
    public static let regularWidthOnlyIDs: Set<UIPlacementID> = [find.id, contextDetails.id]

    public func isHosted(on scope: AppleUIPlacementScope) -> Bool {
        // Find in Chat and Context Details are hosted on iPhone Duo's regular window as well
        // as iPad; the settings list hides them on a compact window (#45619 follow-up).
        switch scope {
        case .iPhone: true
        case .iPad:
            self == .overview || self == .files || self == .share
                || self == .knowledge || self == .rename || self == .terminal
                || self == .find || self == .contextDetails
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
        case .find, .contextDetails, .runHistory: return .hidden
        }
    }
}
