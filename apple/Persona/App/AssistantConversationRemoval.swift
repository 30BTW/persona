import Foundation

/// What protects one assistant's conversations from deletion besides each row's own facts (`conversation_protected`,
/// #45539): its main conversation and background supervisor (and the default assistant's), its leaders, its pins and its
/// sidebar groups (`AppModel.conversationProtection`).
nonisolated struct ConversationProtection: Sendable {
    /// Whose conversations they are: a hub and the manager a row is stamped with.
    nonisolated struct Scope: Hashable, Sendable {
        var group: String
        var owner: String?
    }

    var protectedIDs: Set<String>
    var leaderIDs: Set<String>
    var pinnedIDs: Set<String>
    var groups: [ConversationGroup]
    /// The shown assistant's order scope (`AppModel.conversationOrderScope`): a row's tags are read with this device's
    /// pending edits there. nil for another assistant's conversations: the tags the hub sent.
    var tagScope: String?

    init(protectedIDs: [String], leaderIDs: Set<String>, pinnedIDs: Set<String>, groups: [ConversationGroup],
         tagScope: String?) {
        self.protectedIDs = Set(protectedIDs)
        self.leaderIDs = leaderIDs
        self.pinnedIDs = pinnedIDs
        self.groups = groups
        self.tagScope = tagScope
    }

    /// Whether nothing here protects `row`, grouped by `tags`.
    func allows(_ row: Session, tags: [String]?) -> Bool {
        let id = row.sessionID
        guard !protectedIDs.contains(id), !pinnedIDs.contains(id), !leaderIDs.contains(id) else { return false }
        return row.archived == true || row.deleted == true || ConversationGroups.groupOf(tags, in: groups) == nil
    }
}

/// Answers `AppModel.canDeleteAssistantConversation` for any number of rows, working out each assistant's
/// `ConversationProtection` once and only for a row whose own facts allow it. A row's long-press menu used to work them
/// all out (sets of leaders and pins, the pins filtered, the groups) for every row of the sidebar each time it was drawn.
@MainActor
final class AssistantConversationRemoval {
    private let model: AppModel
    private var protections: [ConversationProtection.Scope: ConversationProtection] = [:]
    #if DEBUG
    /// How many protections were worked out (tests).
    private(set) var protectionsWorkedOut = 0
    #endif

    init(model: AppModel) {
        self.model = model
    }

    func canDelete(_ row: Session) -> Bool {
        guard model.conversationRemovalRowAllows(row) else { return false }
        let protection = protection(for: model.conversationProtectionScope(of: row))
        return protection.allows(row, tags: model.conversationGroupingTags(row, in: protection.tagScope))
    }

    private func protection(for scope: ConversationProtection.Scope) -> ConversationProtection {
        if let held = protections[scope] { return held }
        let worked = model.conversationProtection(scope)
        #if DEBUG
        protectionsWorkedOut += 1
        #endif
        protections[scope] = worked
        return worked
    }
}
