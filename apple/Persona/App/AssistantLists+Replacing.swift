import Foundation

/// The incremental path's change to the Persona conversations (`AppModel.landUpdatedRows`, #50715). A row it lands
/// differs from the one held only where no list's membership is decided (`SessionIncrementalUpdate.canFastPath`: the
/// ticks, the last line, the step and its checklist), so each list keeps its rows. Building the lists again filtered and
/// sorted every session and compared every row of every list, on the main actor, for each small delta.
nonisolated extension AssistantLists {
    init(group: String, shown: Shown?, open: [Session], archived: [Session], health: [Session], spaces: [Session]) {
        self.group = group
        self.shown = shown
        self.open = open
        self.archived = archived
        self.health = health
        self.spaces = spaces
    }

    /// The lists with each of `rows` replaced where it is listed; a list a row's `updatedAt` moved in is ordered again,
    /// newest first, the others keeping their order. nil when no listed row changed: nothing to write.
    func replacing(_ rows: [SessionKey: Session]) -> AssistantLists? {
        guard !rows.isEmpty else { return nil }
        var changed = false
        func replaced(_ list: [Session]) -> [Session] {
            var out = list
            var moved = false
            for i in out.indices {
                guard let new = rows[out[i].key], new != out[i] else { continue }
                if new.updatedAt != out[i].updatedAt { moved = true }
                out[i] = new
                changed = true
            }
            return moved ? Self.newestFirst(out) : out
        }
        let next = AssistantLists(group: group, shown: shown, open: replaced(open), archived: replaced(archived),
                                  health: replaced(health), spaces: replaced(spaces))
        return changed ? next : nil
    }

    /// `list` newest first, as `init(_:group:shown:)` orders it; rows of the same moment keep their order.
    static func newestFirst(_ list: [Session]) -> [Session] {
        let at = list.map { $0.updatedAt ?? .distantPast }
        if zip(at, at.dropFirst()).allSatisfy({ $0 >= $1 }) { return list }
        return list.indices.sorted { at[$0] != at[$1] ? at[$0] > at[$1] : $0 < $1 }.map { list[$0] }
    }
}
