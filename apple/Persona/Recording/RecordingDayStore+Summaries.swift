import Foundation
import Observation

// MARK: - What the Recordings page reads

/// A stretch of a day with no text, and why: the contract's `coverage.gaps[]` shape, in seconds since the day's start.
nonisolated struct RecordingDayGap: Codable, Sendable, Equatable {
    /// The contract's gap reasons; an unknown one (a newer watch's `paused` reason) is kept as it is.
    nonisolated enum Reason {
        static let paused = RecordingDayContract.Reason.paused
        static let interrupted = RecordingDayContract.Reason.interrupted
        static let stopped = RecordingDayContract.Reason.stopped
        /// The watch still holds the audio.
        static let pending = "pending"
        /// The watch could not keep it, or it came after the day's audio deadline.
        static let lost = "lost"
        /// The user erased it.
        static let erased = "erased"
        /// [ext] The phone could not transcribe it after `maxAttempts` tries.
        static let untranscribed = "untranscribed"
    }

    var from: Double
    var to: Double
    var reason: String
}

nonisolated extension RecordingDayGap {
    /// Gaps of one reason this close are one (the watch's clocks differ by a fraction of a second); never erased ones.
    static let tolerance = 1.0

    /// The day's stretches without text, as seconds since `base` (the day's start), in time order with touching ones of
    /// one reason merged (docs/assistant/day-recap.md「The recording」): the microphone closed (from the control events,
    /// never inferred from silence or from time between chunks; one still open runs to the recording's end, else to
    /// `now`), seqs the watch still holds (`pending`, from the end of the chunk before to the start of the chunk after),
    /// lost seqs (their reported times when known) and chunks, erased ranges exactly, and chunks the phone could not
    /// transcribe. A pending seq next to a lost one is a gap of its own. Recorded silence is not a gap. Gaps of different
    /// reasons may overlap; the hub mends that.
    static func gaps(in record: RecordingDayRecord, since base: Date, now: Date) -> [RecordingDayGap] {
        var out: [RecordingDayGap] = []
        func add(_ from: Date, _ to: Date, _ reason: String) {
            let start = max(0, from.timeIntervalSince(base)), end = to.timeIntervalSince(base)
            if end > start { out.append(RecordingDayGap(from: start, to: end, reason: reason)) }
        }
        for pause in record.pauses { add(pause.from, pause.to ?? record.closedAt ?? max(pause.from, now), pause.reason) }
        for erasure in record.erasures { add(erasure.from, erasure.to, Reason.erased) }
        for chunk in record.chunks.values {
            if chunk.lost {
                add(chunk.startedAt, chunk.endedAt, Reason.lost)
            } else if !chunk.erased, chunk.state == .failed {
                add(chunk.startedAt, chunk.endedAt, Reason.untranscribed)
            }
        }
        missing(in: record, since: base, add)
        return merged(out)
    }

    /// What the phone knows of a seq it doesn't hold.
    private nonisolated enum Absence: Equatable {
        /// The watch still holds it.
        case pending
        /// The watch reported it lost, with the times of its loss when the report gave both.
        case lost(from: Date?, to: Date?)
        /// An erase deleted it on the watch: inside the erase's range, already a gap.
        case erased
    }

    private static func absence(of seq: Int, in record: RecordingDayRecord) -> Absence {
        if record.erasedSeqs.contains(seq) { return .erased }
        guard record.lost.contains(seq) else { return .pending }
        let loss = record.losses.last { $0.seqs.contains(seq) && $0.from != nil && $0.to != nil }
        return .lost(from: loss?.from, to: loss?.to)
    }

    /// The seqs the phone doesn't hold, between the chunks it does: each run of one kind (pending, lost, and lost with
    /// the same reported times) is its own gap, so audio the watch still holds and audio gone for good are never
    /// mistaken for each other.
    private static func missing(in record: RecordingDayRecord, since base: Date, _ add: (Date, Date, String) -> Void) {
        let end = max(record.knownSeqEnd, (record.chunks.keys.max() ?? -1) + 1)
        var previousEnd = base
        var runs: [Absence] = []
        for seq in 0..<end {
            guard let chunk = record.chunks[seq] else {
                let absence = absence(of: seq, in: record)
                if runs.last != absence { runs.append(absence) }
                continue
            }
            between(runs, after: previousEnd, before: chunk.startedAt, add)
            runs = []
            previousEnd = max(previousEnd, chunk.endedAt)
        }
        between(runs, after: previousEnd, before: record.closedAt, add)
    }

    /// The gaps of the runs of missing seqs, in seq order, from the end of the chunk before (`after`) to the start of the
    /// chunk after (`before`; nil past the last chunk of an open day, where only reported times reach). A loss with
    /// reported times takes them, cut to the chunks around it (its range can cover a chunk the phone holds); a run
    /// without times takes the stretch the runs with times leave it, in the chunks' bounds.
    private static func between(_ runs: [Absence], after: Date, before: Date?, _ add: (Date, Date, String) -> Void) {
        let timed: [(from: Date, to: Date)?] = runs.map { run in
            guard case .lost(let from?, let to?) = run else { return nil }
            let span = (from: max(from, after), to: min(to, before ?? to))
            // Times outside the chunks around them contradict the seqs: the stretch between the chunks is all that is
            // known then.
            return span.to > span.from ? span : nil
        }
        var start = after
        for (index, run) in runs.enumerated() {
            if let span = timed[index] {
                add(span.from, span.to, Reason.lost)
                start = max(start, span.to)
                continue
            }
            if case .erased = run { continue }
            let next = timed[(index + 1)...].lazy.compactMap { $0?.from }.first ?? before
            add(start, next ?? start, run == .pending ? Reason.pending : Reason.lost)
        }
    }

    /// In time order, gaps of one reason that overlap or touch joined (gaps of different reasons are left as they are),
    /// and those `tolerance` apart too, except erased ranges: they are kept exactly, never stretched over time nobody
    /// erased (the recap's withdrawal reads them).
    private static func merged(_ gaps: [RecordingDayGap]) -> [RecordingDayGap] {
        var out: [RecordingDayGap] = []
        for reason in Set(gaps.map(\.reason)) {
            let slack = reason == Reason.erased ? 0 : tolerance
            var open: RecordingDayGap?
            for gap in gaps.filter({ $0.reason == reason }).sorted(by: { ($0.from, $0.to) < ($1.from, $1.to) }) {
                if var current = open, gap.from - current.to <= slack {
                    current.to = max(current.to, gap.to)
                    open = current
                } else {
                    if let open { out.append(open) }
                    open = gap
                }
            }
            if let open { out.append(open) }
        }
        return out.sorted { ($0.from, $0.to, $0.reason) < ($1.from, $1.to, $1.reason) }
    }
}

/// Where the day's text stands with the hub, for the day's rows and page.
nonisolated enum RecordingDaySyncState: String, Sendable, Equatable, CaseIterable {
    /// The hub doesn't list `recording_day`: the text stays on this phone until it does.
    case notOffered
    /// The hub refused the day routes (an older manager): nothing is sent until its next `hello`.
    case unsupported
    /// The upload stopped for good (`RecordingDayRecord.problem`, or the hub refused a part).
    case problem
    /// Text is on its way to the hub.
    case pending
    /// The hub has everything transcribed so far.
    case synced
    /// The hub keeps no text of the day any more (past `recording_text_days`, or deleted there).
    case expired
}

nonisolated extension RecordingDaySyncState {
    init(_ record: RecordingDayRecord, hubOffered: Bool) {
        let kept = record.parts.filter { !$0.expired && !$0.deleted }
        if record.problem != nil || kept.contains(where: { $0.problem != nil }) {
            self = .problem
        } else if record.unsupportedUntilHello {
            self = .unsupported
        } else if !hubOffered {
            self = .notOffered
        } else if !record.parts.isEmpty, kept.isEmpty {
            self = .expired
        } else {
            self = record.hasUnsentText ? .pending : .synced
        }
    }
}

/// What the Recordings page shows of a day, computed off the main actor from its record.
nonisolated struct RecordingDaySummary: Sendable, Equatable {
    var id: UUID
    var day: String
    var timeZone: String
    /// When the day's recording began on the watch (`recording_started_at`): the day's clock.
    var firstAt: Date
    /// When its last audio the phone holds ends.
    var lastAt: Date?
    /// When the recording ended (its `closed` event); nil while it is open.
    var closedAt: Date?
    /// Seconds of audio the phone holds or held (erased and lost chunks left out).
    var recordedSeconds: Double
    /// The end of the transcribed audio: every chunk the phone holds up to here is transcribed (or needs no text).
    var transcribedTo: Date?
    /// Chunks received with their audio (erased and lost ones left out), then by transcription state.
    var chunks: Int
    var waiting: Int
    var skipped: Int
    var failed: Int
    /// Seconds since `firstAt` (`RecordingDayGap.gaps(in:since:now:)`).
    var gaps: [RecordingDayGap]
    var marks: [RecordingDayMark]
    var sync: RecordingDaySyncState
    var recapState: String?
    /// Every part's newest recap is final.
    var recapFinal: Bool
    var hubIDs: [UUID]
    var complete: Bool
    /// Why the upload stopped for good (`sync == .problem`): the day's code, else the first refused part's.
    var problem: String? = nil
}

nonisolated extension RecordingDaySummary {
    init(record: RecordingDayRecord, hubOffered: Bool, now: Date) {
        let ordered = record.chunks.values.sorted { $0.seq < $1.seq }
        let kept = ordered.filter { !$0.isErasedOrLost }
        var transcribedTo: Date?
        for chunk in ordered {
            if chunk.needsTranscription { break }
            transcribedTo = max(transcribedTo ?? chunk.endedAt, chunk.endedAt)
        }
        self.init(id: record.id, day: record.day, timeZone: record.timeZone, firstAt: record.startedAt,
                  lastAt: kept.map(\.endedAt).max(),
                  closedAt: record.closedAt,
                  recordedSeconds: kept.reduce(0) { $0 + max(0, $1.duration) },
                  transcribedTo: transcribedTo,
                  chunks: kept.count,
                  waiting: kept.count(where: { $0.state == .waiting }),
                  skipped: kept.count(where: { $0.state == .skipped }),
                  failed: kept.count(where: { $0.state == .failed }),
                  gaps: RecordingDayGap.gaps(in: record, since: record.startedAt, now: now),
                  marks: record.marks.sorted { $0.at < $1.at },
                  sync: RecordingDaySyncState(record, hubOffered: hubOffered),
                  recapState: record.recapState,
                  recapFinal: record.recapFinal,
                  hubIDs: record.hubIDs,
                  complete: record.isComplete,
                  problem: record.problem
                      ?? record.parts.first { !$0.expired && !$0.deleted && $0.problem != nil }?.problem)
    }

    /// The span the recording covers: from its start to its end, or to its day's midnight while open.
    var span: DateInterval? {
        let zone = RecordingDayWire.zone(timeZone)
        guard let end = closedAt ?? zone.flatMap({ RecordingDayCalendar.end(of: day, in: $0) }), end >= firstAt else { return nil }
        return DateInterval(start: firstAt, end: end)
    }
}

/// The days as the Recordings page and the day's page read them, and the watch's state for the Today row. Changes
/// from the store are gathered for `coalesce` before the summaries are recomputed off the main actor, and a summary is
/// assigned only when it changed: a chunk arrives every ten seconds all day.
@MainActor @Observable final class RecordingDaySummaries {
    static let shared = RecordingDaySummaries()

    private(set) var byID: [UUID: RecordingDaySummary] = [:]
    /// The last state the watch published (`recordingDayWatch`); nil until it has.
    private(set) var watch: RecordingDayWatchState?

    /// Today's day, each day judged in its own time zone: the one the watch is recording if that is today's, else the
    /// latest begun.
    var today: RecordingDaySummary? {
        let at = now()
        let current = byID.values.filter { summary in
            RecordingDayCalendar.day(of: at, in: RecordingDayWire.zone(summary.timeZone) ?? .autoupdatingCurrent) == summary.day
        }
        if let id = watch?.recording, let recording = current.first(where: { $0.id == id }) { return recording }
        return current.max { ($0.firstAt, $0.id.uuidString) < ($1.firstAt, $1.id.uuidString) }
    }

    @ObservationIgnored private let store: RecordingDayStore
    @ObservationIgnored private let hubOffered: @Sendable () -> Bool
    @ObservationIgnored private let now: @Sendable () -> Date
    @ObservationIgnored private let coalesce: Duration
    @ObservationIgnored private var waiting: Set<UUID> = []
    @ObservationIgnored private var pass: Task<Void, Never>?
    @ObservationIgnored private var listening: Task<Void, Never>?

    /// - Parameter hubOffered: whether the hub takes day recordings (the flag cached from its last `hello`).
    init(store: RecordingDayStore = .shared, hubOffered: @escaping @Sendable () -> Bool = { RecordingDayDefaults.offered([]) },
         now: @escaping @Sendable () -> Date = { .now }, coalesce: Duration = .seconds(1)) {
        self.store = store
        self.hubOffered = hubOffered
        self.now = now
        self.coalesce = coalesce
    }

    /// Follows the store from now on: a day that changes is summarized again. Reads no other day; `readAll` does that,
    /// once the app is in front (a launch in the background to take a chunk shows nothing and doesn't decode fourteen
    /// days for it, P9). Idempotent.
    func start() {
        guard listening == nil else { return }
        let changes = store.changes
        listening = Task { [weak self] in
            for await id in changes { self?.changed(id) }
        }
    }

    /// A day changed, or was deleted (its summary goes): recomputed with the next pass.
    func changed(_ id: UUID) {
        waiting.insert(id)
        schedule()
    }

    /// Every day the phone holds, read and summarized: the receiver's call, once per launch with the app in front. Days a
    /// crash left without `day.json` are included even before the launch's recovery is done (`RecordingDayStore.ids`).
    func readAll() {
        Task { [weak self] in
            guard let self else { return }
            let ids = await self.store.ids()
            self.waiting.formUnion(ids)
            self.waiting.formUnion(self.byID.keys)
            self.schedule()
        }
    }

    /// The days already summarized, again: the hub's flag changed (it changes every day's `sync`). Days not read yet get
    /// the new flag when `readAll` reads them, so this reads no more than is already shown, in the background too.
    func refreshAll() {
        waiting.formUnion(byID.keys)
        schedule()
    }

    /// The watch's state (`WatchSync.onDayWatchState`).
    func receive(watch state: RecordingDayWatchState) {
        guard state != watch else { return }
        watch = state
    }

    /// Erases a wall-clock range from every day it touches (an erase over midnight reaches both days' recordings), here
    /// and on the watch, as one erase (`RecordingDayStore.requestErase(from:to:)`). The store finds the days, not these
    /// summaries: a day whose first chunk came a moment ago may not be summarized yet. Returns the days erased.
    func requestErase(from: Date, to: Date) async -> [UUID] {
        let erased = await store.requestErase(from: from, to: to)
        for id in erased {
            RecordingDayAudioSync.shared.cancel(id)
        }
        return erased
    }

    /// Recomputes these days now (a pass calls it; tests await it).
    func refresh(_ ids: Set<UUID>) async {
        guard !ids.isEmpty else { return }
        let store = self.store, offered = self.hubOffered, now = self.now
        let computed = await Task.detached(priority: .utility) {
            let hub = offered(), at = now()
            var out: [UUID: RecordingDaySummary] = [:]
            for id in ids {
                if let record = await store.record(id) { out[id] = RecordingDaySummary(record: record, hubOffered: hub, now: at) }
            }
            return out
        }.value
        var next = byID
        for id in ids { next[id] = computed[id] }
        if next != byID { byID = next }
    }

    private func schedule() {
        guard pass == nil, !waiting.isEmpty else { return }
        pass = Task { [weak self, delay = self.coalesce] in
            try? await Task.sleep(for: delay)
            guard let self else { return }
            let ids = self.waiting
            self.waiting = []
            await self.refresh(ids)
            self.pass = nil
            self.schedule()
        }
    }
}
