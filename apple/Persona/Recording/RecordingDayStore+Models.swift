import Foundation

// MARK: - What the phone holds of a day

/// Where an appended sentence sits on the hub: its part and its position (the hub's `segments` order). A position is
/// assigned once, persisted before any request carries it, and changed only by a `PUT`.
nonisolated struct RecordingDayPosition: Codable, Sendable, Hashable {
    var part: Int
    var pos: Int
}

/// One chunk of a day recording as the phone holds it: the watch's header, when it first arrived, and how far
/// transcription and the upload got.
nonisolated struct RecordingDayChunk: Sendable, Equatable {
    /// Transcription: `waiting` until it runs, then `transcribed`, `skipped` (quieter than `silenceDBFS`) or `failed`
    /// (after `maxAttempts` tries). An erased or lost chunk needs none, whatever it says (`needsTranscription`).
    nonisolated enum State: String, Codable, Sendable {
        case waiting, transcribed, skipped, failed

        /// A state a newer build wrote reads as `waiting`: transcribing it again loses nothing.
        init(from decoder: Decoder) throws {
            self = State(rawValue: try decoder.singleValueContainer().decode(String.self)) ?? .waiting
        }
    }

    var seq: Int
    /// The wall clock of the chunk's first sample.
    var startedAt: Date
    /// Seconds of audio.
    var duration: Double
    /// Mean RMS level in dBFS (`RecordingDayLevel`); nil when the watch didn't know it.
    var level: Double? = nil
    /// When the phone first stored it: how long a seq before it has been missing, and the latency the loopback test reads.
    var receivedAt: Date
    var state: State = .waiting
    /// Transcription runs that failed on this chunk (`maxAttempts`).
    var attempts = 0
    /// The text, at seconds from `startedAt`; nil until transcribed. A sentence an erase reached keeps its place here
    /// with no text when it has a position (`positions`), and is gone when it has none.
    var sentences: [RecordingSentence]? = nil
    /// `seg-NNN.m4a` is (or may still be) on disk. An erased or lost chunk keeps it set only until the file is gone.
    var hasAudio = false
    /// Where each of the first `positions.count` sentences went on the hub, in order; nil until the upload or the
    /// transcriber assigns them. Never more than `sentences`.
    var positions: [RecordingDayPosition]? = nil
    /// An erase reached it: its audio is deleted and it is never transcribed (docs/assistant/day-recap.md「Erasing」).
    var erased = false
    /// It came after the day's audio deadline: acknowledged and settled as lost, its audio never kept
    /// (docs/assistant/day-recap.md「Retention and privacy」).
    var lost = false
    /// Part numbers whose audio for this chunk has been confirmed held by the hub (a boundary chunk can span two parts);
    /// nil before any audio upload.
    var audioUploadedParts: [Int]? = nil
    /// A full, untrimmed upload already owns every sample even if late text moves to another part.
    var wholeAudioHubID: UUID? = nil
}

/// One hub recording of a day: the first part has the watch's id, a day too long for one recording continues in more
/// (docs/assistant/day-recap.md「Parts」). Kept and changed by the upload (`RecordingDaySync`), except `needsRepair`,
/// which an erase sets.
nonisolated struct RecordingDayPart: Sendable, Equatable {
    var hubID: UUID
    var part: Int
    /// The day's clock (`recording_started_at`): every part keeps part 1's.
    var startedAt: Date
    /// When the part was closed early (`413 day_full`), or the day recording ended.
    var endedAt: Date? = nil
    /// The create `PUT` was stored.
    var created = false
    /// The revision of the last `PUT`, which appends name.
    var base: Int64? = nil
    /// Positions below this are on the hub; positions below `count` are assigned.
    var next = 0
    var count = 0
    /// Every request's revision is above this.
    var maxSentRevision: Int64 = 0
    /// The hub's stored revision, as its last answer said.
    var hubRevision: Int64? = nil
    /// A repair `PUT` decided on (its revision), sent again after a relaunch until stored.
    var pendingPut: Int64? = nil
    /// An erase took text from a sentence of this part that has a position, which the hub may hold: only a `PUT`
    /// (keeping every other position, an empty segment in place of each erased one) takes it out there. The upload
    /// clears it in the same update that decides that `PUT` (`pendingPut`), so an erase after that sets it again.
    var needsRepair = false
    var complete = false
    /// The hub keeps no text of it any more (`200 expired`).
    var expired = false
    /// Deleted on the hub (`410`, or reconciliation's `deleted`).
    var deleted = false
    /// The hub refused this part (`400`): nothing goes to it until something changes here or a new `hello` comes.
    var problem: String? = nil
    /// Reconciliation's `recap_state`, `recap_final` and `recap_final_at` (when its first final recap was written: the
    /// audio's 3-day clock).
    var recapState: String? = nil
    var recapFinal = false
    var recapFinalAt: Date? = nil
    /// The hub accepted `POST .../audio/complete` for this part (terminal: no further audio uploads or seal calls).
    var audioSealed = false
    /// The hub closed audio staging for this part (`409 transcription_final` or `409 transcript_expired`, terminal).
    var audioClosed = false
    /// The hub's staging deadline for this part's audio (optional, used to prioritize uploads nearing expiry).
    var audioUntil: Date? = nil
    /// Local timestamp when the first audio slice for this part was accepted by the hub.
    var audioStartedAt: Date? = nil
}

/// A stretch the microphone was closed: from a `paused` event to the next `started`, or to the end of the recording.
nonisolated struct RecordingDayPause: Codable, Sendable, Equatable {
    var from: Date
    /// nil while it lasts.
    var to: Date?
    /// `RecordingDayContract.Reason`, or a reason this build doesn't know, kept as it came.
    var reason: String
}

/// Chunks the watch reported it could not keep (a `lost` event), with their times when it knew them.
nonisolated struct RecordingDayLoss: Codable, Sendable, Equatable {
    var fromSeq: Int
    var toSeq: Int
    var from: Date?
    var to: Date?

    var seqs: ClosedRange<Int> { fromSeq...max(fromSeq, toSeq) }
}

/// A wall-clock range erased from the day: by the watch (an `erase` event) or on this phone (`requestErase`).
nonisolated struct RecordingDayErasure: Codable, Sendable, Equatable {
    /// The erase's id; nil from an event that carried none.
    var id: UUID?
    var from: Date
    var to: Date
}

/// A bookmark or a meeting mark [ext] (`mark` event), at its wall-clock moment. `label` is
/// `RecordingDayEvent.Label.bookmark` or `.meeting`.
nonisolated struct RecordingDayMark: Codable, Sendable, Equatable {
    var at: Date
    var label: String
}

/// Hot sync/upload cursor state stored in `sync-state.json` (~1–2 KB) alongside `day.json`.
nonisolated struct RecordingDaySyncOverlay: Codable, Sendable, Equatable {
    var baseHash: UInt64
    var parts: [RecordingDayPart]
    var problem: String?
    var unsupportedUntilHello: Bool
    var audioUploadedParts: [Int: [Int]]
    var wholeAudioHubIDs: [Int: UUID]? = nil
}

/// One append-only transcript/position delta line in `transcripts.jsonl`.
nonisolated struct RecordingDayTranscriptDelta: Codable, Sendable, Equatable {
    var baseHash: UInt64
    var chunks: [Chunk]

    nonisolated struct Chunk: Codable, Sendable, Equatable {
        var seq: Int
        var state: RecordingDayChunk.State
        var attempts: Int
        var sentences: [RecordingSentence]?
        var positions: [RecordingDayPosition]?
    }
}

/// Everything the phone holds of one day recording (`day.json`).
nonisolated struct RecordingDayRecord: Sendable, Equatable {
    var id: UUID
    /// The local date, `YYYY-MM-DD`, in the recording's own time zone (the header's `tz`).
    var day: String
    var timeZone: String
    /// When the watch began recording the day (`recording_started_at`): the clock of every part on the hub.
    var startedAt: Date
    var chunks: [Int: RecordingDayChunk] = [:]
    /// Seqs the watch reported lost (`lost` events) that the phone doesn't hold.
    var lost: Set<Int> = []
    /// The `lost` events as reported, for the times of their gaps.
    var losses: [RecordingDayLoss] = []
    /// The erased ranges, kept for the whole day: a chunk that arrives inside one is dropped.
    var erasures: [RecordingDayErasure] = []
    /// Seqs an erase deleted on the watch before the phone had them (an `erase` event's or an answer's `seqs`): settled.
    var erasedSeqs: Set<Int> = []
    /// When the microphone was closed and why, from the `paused` and `started` events.
    var pauses: [RecordingDayPause] = []
    var marks: [RecordingDayMark] = []
    /// The `closed` event: when the recording ended, and that no chunk at or after `seqCount` will come.
    var closedAt: Date? = nil
    var seqCount: Int? = nil
    /// Events held until the ones before them arrive, by `n`; every `n` below `appliedEvents` has been applied.
    var events: [Int: RecordingDayEvent] = [:]
    var appliedEvents = 0
    var parts: [RecordingDayPart] = []
    /// Why the upload stopped for good (`409 not_day`…), for the day's page.
    var problem: String? = nil
    /// The hub refused the day routes (an older manager): nothing is sent until its next `hello`.
    var unsupportedUntilHello = false
}

// MARK: - Taking in what the watch sends

nonisolated extension RecordingDayChunk {
    /// A chunk as it first arrives.
    init(header: RecordingDayHeader, receivedAt: Date) {
        self.init(seq: header.seq, startedAt: header.startedAt, duration: header.duration, level: header.level,
                  receivedAt: receivedAt)
    }

    var endedAt: Date { startedAt.addingTimeInterval(duration.isFinite ? max(0, duration) : 0) }
    /// No audio and no transcription belong to it any more.
    var isErasedOrLost: Bool { erased || lost }
    /// Audio the transcriber still has to read.
    var needsTranscription: Bool { !isErasedOrLost && hasAudio && state == .waiting }
    /// Its text is final: transcribed (a silent chunk counts, recorded silence is no gap), or none belongs to it (erased,
    /// lost). One the phone failed to transcribe is not: its words never reached the hub.
    var hasSettledText: Bool { isErasedOrLost || state == .transcribed || state == .skipped }
    /// Sentences without a hub position yet: text the hub doesn't have, whatever the parts' counters say.
    var hasUnplacedText: Bool { (positions?.count ?? 0) < (sentences?.count ?? 0) }

    /// Whether the chunk holds audio from the range: half-open, like the watch's (`RecordingSegment.overlapsDay`).
    func overlaps(_ from: Date, _ to: Date) -> Bool {
        RecordingDayRecord.spans(startedAt, endedAt, overlap: from, to)
    }

    /// A sentence's wall-clock span: `startedAt` plus its chunk-relative times (an unreadable time is the chunk's start).
    func span(of sentence: RecordingSentence) -> (start: Date, end: Date) {
        let start = sentence.start.isFinite ? sentence.start : 0
        let end = sentence.end.isFinite ? max(start, sentence.end) : start
        return (startedAt.addingTimeInterval(start), startedAt.addingTimeInterval(end))
    }

    /// Deletes the text said between `from` and `to`: a sentence with a position keeps it, with no text (the hub's
    /// positions must not move), any other goes. Returns the parts whose placed text changed.
    mutating func dropText(from: Date, to: Date) -> Set<Int> {
        guard let held = sentences, !held.isEmpty else { return [] }
        let placed = positions?.count ?? 0
        var kept: [RecordingSentence] = []
        var repaired: Set<Int> = []
        for (index, sentence) in held.enumerated() {
            let span = span(of: sentence)
            guard RecordingDayRecord.spans(span.start, span.end, overlap: from, to) else {
                kept.append(sentence)
                continue
            }
            // Placed sentences are a prefix (`positions` pairs with `sentences` in order), so dropping only later ones
            // keeps every pair.
            guard index < placed else { continue }
            if !sentence.text.isEmpty, let part = positions?[index].part { repaired.insert(part) }
            kept.append(RecordingSentence(start: sentence.start, end: sentence.end, text: ""))
        }
        if kept != held { sentences = kept }
        return repaired
    }

    /// Settled without its audio (`RecordingDaySidecar.Settled`).
    mutating func settle(_ settled: RecordingDaySidecar.Settled) {
        switch settled {
        case .erased: erased = true
        case .lost: lost = true
        }
        hasAudio = false
    }
}

nonisolated extension RecordingDayRecord {
    /// A day as its first chunk names it.
    init(header: RecordingDayHeader) {
        self.init(id: header.recording, day: header.day, timeZone: header.tz, startedAt: header.recordingStartedAt)
    }

    /// A day as its first event names it (an event can come before any chunk).
    init(envelope: RecordingDayEventEnvelope) {
        self.init(id: envelope.recording, day: envelope.day, timeZone: envelope.tz, startedAt: envelope.recordingStartedAt)
    }

    /// Puts a chunk in: it is held now, neither lost nor missing.
    mutating func put(_ chunk: RecordingDayChunk, recordingStartedAt: Date) {
        chunks[chunk.seq] = chunk
        lost.remove(chunk.seq)
        erasedSeqs.remove(chunk.seq)
        // The same in every chunk; the earliest wins should a watch ever disagree with itself.
        startedAt = min(startedAt, recordingStartedAt)
    }

    /// How the phone settles a chunk it doesn't hold, before keeping anything of it: one an erase reached is dropped,
    /// one after the day's audio deadline is lost; nil to keep it.
    func settlement(for chunk: RecordingDayChunk, now: Date, audioDays: Int?) -> RecordingDaySidecar.Settled? {
        if erasedSeqs.contains(chunk.seq) || erasures.contains(where: { chunk.overlaps($0.from, $0.to) }) { return .erased }
        if let deadline = audioDeadline(audioDays: audioDays), now >= deadline { return .lost }
        return nil
    }

    /// Whether `start…end` (a point when they are equal) overlaps `from…to`: half-open for a span, so one that ends
    /// where the range begins holds none of it.
    static func spans(_ start: Date, _ end: Date, overlap from: Date, _ to: Date) -> Bool {
        let end = max(start, end)
        return start == end ? (from <= start && start <= to) : (start < to && from < end)
    }

    // MARK: Control events

    /// Keeps an event the watch sent until it can be applied; false when it was had already (applied, or held).
    mutating func hold(_ event: RecordingDayEvent) -> Bool {
        guard event.n >= appliedEvents, events[event.n] == nil else { return false }
        events[event.n] = event
        return true
    }

    /// Applies the held events that come next, strictly in `n` order and each once; a later one waits for the ones
    /// before it (docs/assistant/day-recap.md「Control events」). Returns the seqs whose audio an erase deleted.
    mutating func applyHeldEvents() -> Set<Int> {
        var gone = Set<Int>()
        while let event = events.removeValue(forKey: appliedEvents) {
            gone.formUnion(apply(event))
            appliedEvents += 1
        }
        return gone
    }

    /// One event. A type this build doesn't know, or a known one missing what it needs, is applied as nothing: holding it
    /// back would hold back every later event.
    private mutating func apply(_ event: RecordingDayEvent) -> Set<Int> {
        switch event.type {
        case .started:
            if let at = event.at { endPause(at: at) }
        case .paused:
            if let at = event.at { beginPause(at: at, reason: event.reason ?? RecordingDayContract.Reason.paused) }
        case .lost:
            recordLoss(event)
        case .erase:
            return erase(id: event.id, from: event.from, to: event.to, seqs: event.erasedSeqs)
        case .closed:
            close(at: event.at, seqCount: event.seqCount)
        case .mark:
            if let at = event.at { marks.append(RecordingDayMark(at: at, label: event.label ?? RecordingDayEvent.Label.bookmark)) }
        default:
            break
        }
        return []
    }

    /// The microphone closed; a second `paused` while closed changes nothing (the first says when and why).
    private mutating func beginPause(at: Date, reason: String) {
        guard pauses.last.map({ $0.to != nil }) ?? true else { return }
        pauses.append(RecordingDayPause(from: at, to: nil, reason: reason))
    }

    /// The microphone opened again (or the recording ended): the open pause ends.
    private mutating func endPause(at: Date) {
        guard let last = pauses.indices.last, pauses[last].to == nil else { return }
        pauses[last].to = max(at, pauses[last].from)
    }

    private mutating func recordLoss(_ event: RecordingDayEvent) {
        guard let seqs = event.lostSeqs else { return }
        losses.append(RecordingDayLoss(fromSeq: seqs.lowerBound, toSeq: seqs.upperBound, from: event.from, to: event.to))
        // A seq the phone holds stays: its copy is the chunk (seqs are never reused), and deleting it would turn a
        // delivery hiccup into lost audio and text. The bound keeps a malformed range from counting forever.
        for seq in RecordingDayRanges.expand([[seqs.lowerBound, seqs.upperBound]]) where !isAccounted(seq) {
            lost.insert(seq)
        }
    }

    /// The recording ended (the first `closed` says when); an open pause ends with it.
    private mutating func close(at: Date?, seqCount: Int?) {
        let end = closedAt ?? at ?? dayEnd ?? startedAt
        closedAt = end
        if let seqCount { self.seqCount = seqCount }
        endPause(at: end)
    }

    // MARK: Erasing

    /// Erases a wall-clock range and settles seqs the watch erased (docs/assistant/day-recap.md「Erasing」): the range is
    /// kept for the day, every chunk overlapping it loses its audio and is never transcribed, and every sentence
    /// overlapping it loses its text (a placed one keeps its position with no text, and its part needs a repair `PUT`).
    /// A seq in `seqs` the phone holds is erased too; one it doesn't is settled. Returns the seqs whose audio file must
    /// go. Applying the same erase again changes nothing.
    @discardableResult
    mutating func erase(id: UUID?, from: Date?, to: Date?, seqs: some Sequence<Int>) -> Set<Int> {
        var gone = Set<Int>()
        if let from, let to, from <= to {
            let erasure = RecordingDayErasure(id: id, from: from, to: to)
            if !erasures.contains(erasure) { erasures.append(erasure) }
            for seq in Array(chunks.keys) {
                guard var chunk = chunks[seq] else { continue }
                if chunk.overlaps(from, to) { chunk.erased = true }
                needRepair(chunk.dropText(from: from, to: to))
                if chunk.erased, chunk.hasAudio { gone.insert(seq) }
                chunks[seq] = chunk
            }
        }
        for seq in seqs {
            guard var chunk = chunks[seq] else {
                erasedSeqs.insert(seq)
                lost.remove(seq)
                continue
            }
            chunk.erased = true
            if chunk.hasAudio { gone.insert(seq) }
            chunks[seq] = chunk
        }
        return gone
    }

    private mutating func needRepair(_ partNumbers: Set<Int>) {
        guard !partNumbers.isEmpty else { return }
        for i in parts.indices where partNumbers.contains(parts[i].part) { parts[i].needsRepair = true }
    }

    /// An erase is final whatever an edit writes: a transcription that started before it and saves its text after it
    /// gets none of the erased text in, an erased or settled chunk stays so (and its seq accounted for, even when an
    /// edit dropped it), and no erased range or settled seq is forgotten.
    mutating func keepSettled(from held: RecordingDayRecord) {
        // Most edits come to a day nothing was erased from: nothing to keep then.
        guard !held.erasures.isEmpty || !held.erasedSeqs.isEmpty || held.chunks.values.contains(where: \.isErasedOrLost) else { return }
        for erasure in held.erasures where !erasures.contains(erasure) { erasures.append(erasure) }
        erasedSeqs.formUnion(held.erasedSeqs.subtracting(chunks.keys))
        var changed: [Int] = []
        for (seq, before) in held.chunks {
            var chunk = chunks[seq] ?? before
            if before.erased { chunk.erased = true }
            if before.lost { chunk.lost = true }
            if before.isErasedOrLost { chunk.hasAudio = chunk.hasAudio && before.hasAudio }
            if chunk != before { changed.append(seq) }
            chunks[seq] = chunk
        }
        changed += chunks.keys.filter { held.chunks[$0] == nil }
        for seq in changed {
            guard var chunk = chunks[seq], chunk.sentences != nil else { continue }
            for erasure in erasures { _ = chunk.dropText(from: erasure.from, to: erasure.to) }
            chunks[seq] = chunk
        }
    }

    // MARK: What the day is

    /// The recording's time zone; nil for an identifier this device doesn't know.
    var zone: TimeZone? { RecordingDayWire.zone(timeZone) }

    /// The midnight that ends the recording's day, in its own zone (a 23- or 25-hour day ends where it does).
    var dayEnd: Date? { zone.flatMap { RecordingDayCalendar.end(of: day, in: $0) } }

    /// The span the recording covers: from its start to its end, or to its day's midnight while open.
    var span: DateInterval? {
        guard let end = closedAt ?? dayEnd, end >= startedAt else { return nil }
        return DateInterval(start: startedAt, end: end)
    }

    /// When the day's final recap was written: once every part the hub keeps has one, the latest of them (the phone's
    /// audio serves them all). nil until then.
    var recapFinalAt: Date? {
        let kept = parts.filter { !$0.deleted && !$0.expired }
        guard !kept.isEmpty, kept.allSatisfy({ $0.recapFinalAt != nil }) else { return nil }
        return kept.compactMap(\.recapFinalAt).max()
    }

    /// The hard upper bound on keeping a day's audio on the phone: the earliest of 7 days after the day and the hub's
    /// `audio_days` after the day (0 is forever and still keeps the 7-day maximum). Never exceeded by upload grace.
    func hardAudioDeadline(audioDays: Int?) -> Date? {
        guard let end = dayEnd else { return nil }
        var deadline = end.addingTimeInterval(RecordingDayContract.audioMaxDays * Self.secondsPerDay)
        if let audioDays, audioDays > 0 {
            deadline = min(deadline, end.addingTimeInterval(Double(audioDays) * Self.secondsPerDay))
        }
        return deadline
    }

    /// The phone's deadline for the day's audio (docs/assistant/day-recap.md「Retention and privacy」): the earliest of
    /// 3 days after its final recap, 7 days after its day, and the hub's `audio_days` after its day (each counted
    /// from the day's midnight in its zone). Audio is deleted then, and a chunk that arrives later is settled as lost.
    /// Forever (`0`) adds no deadline. nil while none can be told (a date this device can't read and no final recap).
    func audioDeadline(audioDays: Int?) -> Date? {
        var deadlines: [Date] = []
        if let hard = hardAudioDeadline(audioDays: audioDays) {
            deadlines.append(hard)
        }
        if let recap = recapFinalAt {
            deadlines.append(recap.addingTimeInterval(RecordingDayContract.audioDaysAfterRecap * Self.secondsPerDay))
        }
        return deadlines.min()
    }

    static let secondsPerDay: TimeInterval = 86_400

    /// The seqs the day is known to have: `seq_count` once closed, else one past the highest seq the phone heard of.
    var knownSeqEnd: Int {
        seqCount ?? (max(chunks.keys.max() ?? -1, lost.max() ?? -1, erasedSeqs.max() ?? -1) + 1)
    }

    /// Whether a seq is accounted for: held, reported lost, or erased before the phone had it.
    func isAccounted(_ seq: Int) -> Bool {
        chunks[seq] != nil || lost.contains(seq) || erasedSeqs.contains(seq)
    }

    /// Seqs below `knownSeqEnd` the phone neither holds nor has settled: the watch still has them (a `pending` gap).
    var missingSeqs: [Int] { (0..<knownSeqEnd).filter { !isAccounted($0) } }

    /// Sentence positions still held in a part: below the part's `count`, a hole is a position whose sentence went.
    func positionsHeld(in part: Int) -> Int {
        chunks.values.reduce(0) { sum, chunk in sum + (chunk.positions ?? []).count(where: { $0.part == part }) }
    }

    /// The hub's copy of the text differs from the phone's, or soon will: the day isn't created there, a part has a
    /// repair waiting or positions assigned but not sent, sentences have no position yet, or a position lost its
    /// sentence. Parts the hub keeps no text of, or refused, are left out: nothing more goes to them.
    var hasUnsentText: Bool {
        guard !parts.isEmpty else { return !chunks.isEmpty || closedAt != nil }
        let live = parts.filter { !$0.expired && !$0.deleted && $0.problem == nil }
        guard !live.isEmpty else { return false }
        if live.contains(where: { !$0.created || $0.pendingPut != nil || $0.needsRepair || $0.next < $0.count }) { return true }
        if chunks.values.contains(where: \.hasUnplacedText) { return true }
        return live.contains { positionsHeld(in: $0.part) < $0.count }
    }

    /// The day recording ended, every seq below its count is held, lost or erased, every chunk held is transcribed (or
    /// erased or lost), and the hub has all the text (docs/assistant/day-recap.md「The recording」). A chunk the phone
    /// could not transcribe keeps the day from being complete: the hub's cutoff final recap covers such a day.
    var isComplete: Bool {
        guard closedAt != nil, seqCount != nil, missingSeqs.isEmpty else { return false }
        return chunks.values.allSatisfy(\.hasSettledText) && !hasUnsentText
    }

    /// The recap's state across the day's parts: failed when one failed, else pending while one is being written, else
    /// ready; nil before any is due. An unknown state of the hub's is shown as it is.
    var recapState: String? {
        let states = parts.filter { !$0.deleted }.compactMap(\.recapState)
        for state in ["failed", "pending", "ready"] where states.contains(state) { return state }
        return states.last
    }

    /// Every part the hub keeps has a final recap ("Final recap" rather than "So far").
    var recapFinal: Bool {
        let kept = parts.filter { !$0.deleted && !$0.expired }
        return !kept.isEmpty && kept.allSatisfy(\.recapFinal)
    }

    /// The hub recordings of the day, in part order.
    var hubIDs: [UUID] { parts.filter { !$0.deleted }.sorted { $0.part < $1.part }.map(\.hubID) }
}
