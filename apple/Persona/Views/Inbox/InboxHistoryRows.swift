#if os(iOS)
import Foundation
import PersonaWire

/// One line of the Inbox History list (#23228): a record, or a run of a scheduled task's successes in a row folded into
/// one line ("All 2 runs done"). Built when the records change (`AssistantNotificationsStore.items`), never in `body`.
nonisolated enum InboxHistoryItem: Identifiable, Equatable, Sendable {
    case record(AssistantNotificationEntry)
    case runs(InboxHistoryRuns)

    var id: String {
        switch self {
        case .record(let entry): entry.id
        case .runs(let runs): runs.id
        }
    }

    /// When it happened: the record's time, a folded line's newest run's.
    var date: Date? {
        switch self {
        case .record(let entry): entry.date
        case .runs(let runs): runs.date
        }
    }
}

/// Two or more successes of one scheduled task on one day with nothing between them, newest first.
nonisolated struct InboxHistoryRuns: Identifiable, Equatable, Sendable {
    var key: String
    var title: String
    var entries: [AssistantNotificationEntry]

    /// Named for its oldest record, so a new run that joins at the top keeps the line (and whether it is open).
    var id: String { "runs:\(key):\(entries.last?.id ?? "")" }
    var date: Date? { entries.first?.date }
}

/// One day of the History list (the History redesign's P1, approved 2026-12-06): its lines under the day's heading,
/// "Today" or the date. Today's lines say how long ago; an earlier day's say no time, its heading does.
nonisolated struct InboxHistoryDay: Identifiable, Equatable, Sendable {
    /// The day's first moment.
    var day: Date
    var isToday: Bool
    var items: [InboxHistoryItem]

    var id: String { "day:\(Int(day.timeIntervalSince1970))" }
}

/// What a History line looks like (the redesign's P2): its tile (the record's kind and outcome in one color: success
/// green, failure red, a reminder blue, anything else gray) and the outcome word its second line starts with.
nonisolated struct InboxHistoryLook: Equatable, Sendable {
    enum Tone: Equatable, Sendable { case positive, danger, info, quiet }
    enum Status: Equatable, Sendable { case done, failed, skipped, held }

    var icon: String
    var tone: Tone
    var status: Status?
}

nonisolated enum InboxHistoryRows {
    /// The list's lines, in the records' order: each record its own line, except that two or more successes of one
    /// scheduled task in a row on one day fold into one (a fold never reaches across midnight: each day has a heading).
    static func items(_ entries: [AssistantNotificationEntry], calendar: Calendar = .autoupdatingCurrent) -> [InboxHistoryItem] {
        var out: [InboxHistoryItem] = []
        var run: [AssistantNotificationEntry] = []
        var runKey: String?
        var runDay: Date?

        func flush() {
            if run.count >= 2, let runKey {
                // The task's name ("Evening review"), not the newest run's own title (its result's headline).
                let task = run[0].record?.taskTitle?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
                out.append(.runs(InboxHistoryRuns(key: runKey, title: task.isEmpty ? run[0].title : task, entries: run)))
            } else {
                out.append(contentsOf: run.map(InboxHistoryItem.record))
            }
            run = []
            runKey = nil
            runDay = nil
        }

        for entry in entries {
            guard let key = foldKey(entry) else {
                flush()
                out.append(.record(entry))
                continue
            }
            let day = entry.date.map { calendar.startOfDay(for: $0) }
            if key != runKey || day != runDay { flush() }
            runKey = key
            runDay = day
            run.append(entry)
        }
        flush()
        return out
    }

    /// The lines by day, newest day first: each line under the day it happened on (one with no time under today's).
    static func days(_ items: [InboxHistoryItem], now: Date, calendar: Calendar = .autoupdatingCurrent) -> [InboxHistoryDay] {
        let today = calendar.startOfDay(for: now)
        let byDay = Dictionary(grouping: items) { $0.date.map { calendar.startOfDay(for: $0) } ?? today }
        return byDay.keys.sorted(by: >).map { InboxHistoryDay(day: $0, isToday: $0 == today, items: byDay[$0] ?? []) }
    }

    /// The task a scheduled-task success belongs to (its id, else its name); nil for a record that never folds: a
    /// failed or skipped run, a reminder, a held push.
    static func foldKey(_ entry: AssistantNotificationEntry) -> String? {
        guard entry.isRoutine, entry.heldReason == nil, let record = entry.record, look(entry).status == .done else { return nil }
        for candidate in [record.taskID, record.taskTitle, entry.title] {
            if let key = candidate?.trimmingCharacters(in: .whitespacesAndNewlines), !key.isEmpty { return key }
        }
        return nil
    }

    /// What a record's second line says after its outcome word: a held push why it did not ring; anything else its
    /// summary, else (with no word before it) why it did not ring or where it came from.
    static func rest(_ entry: AssistantNotificationEntry, status: InboxHistoryLook.Status?) -> String? {
        let reason = entry.heldReason.map { String(localized: $0.localizedResource) }
        if status == .held { return reason ?? entry.summary }
        if let summary = entry.summary { return status == nil ? [reason, summary].compactMap { $0 }.joined(separator: dot) : summary }
        return status == nil ? reason ?? entry.sourceLabel : nil
    }

    /// The words between a line's outcome and the rest of it.
    static let dot = " · "

    /// What VoiceOver reads for a line: its title, its second line and the exact time (`WhenText.exact`), never the
    /// short "3 hr. ago" the row shows.
    static func spoken(title: String, detail: String?, date: Date?, calendar: Calendar = .autoupdatingCurrent,
                       locale: Locale? = nil) -> String {
        [title, detail, date.map { WhenText.exact($0, calendar: calendar, locale: locale) }]
            .compactMap { $0 }
            .joined(separator: separator)
    }

    private static let separator = String(localized: ", ")

    static func look(_ entry: AssistantNotificationEntry) -> InboxHistoryLook {
        if entry.intercept != nil {
            return InboxHistoryLook(icon: Theme.Icon.notification, tone: .quiet, status: .held)
        }
        guard entry.isRoutine else {
            return InboxHistoryLook(icon: Theme.Icon.notification, tone: .info, status: nil)
        }
        switch entry.record?.runStatus {
        case "failed": return InboxHistoryLook(icon: Theme.Icon.schedule, tone: .danger, status: .failed)
        case "skipped": return InboxHistoryLook(icon: Theme.Icon.schedule, tone: .quiet, status: .skipped)
        default: return InboxHistoryLook(icon: Theme.Icon.schedule, tone: .positive, status: .done)
        }
    }
}
#endif
