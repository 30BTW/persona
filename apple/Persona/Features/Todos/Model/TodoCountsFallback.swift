import Foundation
import PersonaWire

/// The To-dos counts worked out from filed rows (`TodoFiling`), by the hub's rules (proposal 3.7;
/// spec/fixtures/todo-counts/README.md "The rules the cases pin"): for a hub with several managers, whose counts add every
/// manager's up while the pages list the current assistant's, and for a hub that sends none.
///
/// - `open`: every row not closed, in any section but Someday.
/// - `needs_you` (N): the rows in Needs you, quiet tasks left out; Can wait is listed, not counted.
/// - `in_progress`: the rows of Working and Waiting; Just finished is not counted.
/// - `sections`: the rows of each section, every section named.
/// - A step its parent carries (its `part_of` names an open row of the same list) counts with its parent only.
/// - An outside owner decision (`todo_od_…`) keeps its own row and count: `part_of` associates it with existing work,
///   but does not make the request a step of that work (#8235).
nonisolated enum TodoCountsFallback {
    /// The ids of the steps their parents carry.
    static func carried(_ rows: [TodoFiled]) -> Set<String> {
        let open = Set(rows.filter { !$0.closed }.map(\.id))
        return Set(rows.filter { row in
            if row.id.hasPrefix("todo_od_") { return false }
            return row.partOf.map { $0 != row.id && open.contains($0) } ?? false
        }.map(\.id))
    }

    /// Whether a filed row counts in Needs you (N): a Needs you row counts unless quiet or held as Can wait.
    /// Mirrors the hub's `needsAttention`: only a Can wait decision stays listed while it has an owner ask or
    /// needs_user supervision, and it counts again when an independent request, an owner delivery approval, a cleared
    /// briefing hold or the absence of any held decision makes it alert the owner.
    /// The todo-board wire omits `freshness`, so view-backed recheck parity belongs to Apple U8 client convergence.
    static func needsAttention(_ row: TodoFiled) -> Bool {
        guard !row.quiet, row.section == TodoListSection.needsYou else { return false }
        let held = row.forBriefing != false && row.reason == TodoReason.canWait
        if !held || (!row.askPresent && !row.supervisionNeedsUser) || row.deliveryOwner { return true }
        return row.independentAsk
    }

    static func counts(_ rows: [TodoFiled]) -> TodoCounts {
        var c = TodoCounts()
        let skip = carried(rows)
        for row in rows where !skip.contains(row.id) {
            c.sections[row.section] += 1
            if !row.closed && row.section != TodoListSection.someday { c.open += 1 }
            if needsAttention(row) { c.needsYou += 1 }
            if row.section == TodoListSection.working || row.section == TodoListSection.waiting { c.inProgress += 1 }
        }
        return c
    }

    /// Each project's part of N, counted the same way (a project place's `needs_you`).
    static func needsYouByProject(_ rows: [TodoFiled]) -> [String: Int] {
        let skip = carried(rows)
        var out: [String: Int] = [:]
        for row in rows where !skip.contains(row.id) && needsAttention(row) {
            if let project = row.project, !project.isEmpty { out[project, default: 0] += 1 }
        }
        return out
    }
}
