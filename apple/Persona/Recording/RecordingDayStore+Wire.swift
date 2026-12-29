import Foundation

// MARK: - day.json

// Hand-written so that a field a newer build adds, or one missing from an older file, never makes the whole day
// unreadable: a day that can't be read is rebuilt from its sidecars and events, without its transcript.

nonisolated extension RecordingDayChunk: Codable {
    private nonisolated enum CodingKeys: String, CodingKey {
        case seq, startedAt, duration, level, receivedAt, state, attempts, sentences, hasAudio, positions, erased, lost
        case audioUploadedParts, wholeAudioHubID
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.init(seq: try c.decode(Int.self, forKey: .seq),
                  startedAt: try c.decode(Date.self, forKey: .startedAt),
                  duration: try c.decode(Double.self, forKey: .duration),
                  level: try? c.decodeIfPresent(Double.self, forKey: .level),
                  receivedAt: (try? c.decodeIfPresent(Date.self, forKey: .receivedAt)) ?? .distantPast,
                  state: (try? c.decodeIfPresent(State.self, forKey: .state)) ?? .waiting,
                  attempts: (try? c.decodeIfPresent(Int.self, forKey: .attempts)) ?? 0,
                  sentences: try c.decodeIfPresent([RecordingSentence].self, forKey: .sentences),
                  hasAudio: (try? c.decodeIfPresent(Bool.self, forKey: .hasAudio)) ?? false,
                  positions: try? c.decodeIfPresent([RecordingDayPosition].self, forKey: .positions),
                  erased: (try? c.decodeIfPresent(Bool.self, forKey: .erased)) ?? false,
                  lost: (try? c.decodeIfPresent(Bool.self, forKey: .lost)) ?? false,
                  audioUploadedParts: try? c.decodeIfPresent([Int].self, forKey: .audioUploadedParts),
                  wholeAudioHubID: try? c.decodeIfPresent(UUID.self, forKey: .wholeAudioHubID))
    }

    func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(seq, forKey: .seq)
        try c.encode(startedAt, forKey: .startedAt)
        try c.encode(duration, forKey: .duration)
        try c.encodeIfPresent(level.flatMap { $0.isFinite ? $0 : nil }, forKey: .level)
        try c.encode(receivedAt, forKey: .receivedAt)
        try c.encode(state, forKey: .state)
        try c.encode(attempts, forKey: .attempts)
        try c.encodeIfPresent(sentences, forKey: .sentences)
        try c.encode(hasAudio, forKey: .hasAudio)
        try c.encodeIfPresent(positions, forKey: .positions)
        try c.encode(erased, forKey: .erased)
        try c.encode(lost, forKey: .lost)
        try c.encodeIfPresent(audioUploadedParts, forKey: .audioUploadedParts)
        try c.encodeIfPresent(wholeAudioHubID, forKey: .wholeAudioHubID)
    }
}

nonisolated extension RecordingDayPart: Codable {
    private nonisolated enum CodingKeys: String, CodingKey {
        case hubID, part, startedAt, endedAt, created, base, next, count, maxSentRevision, hubRevision, pendingPut, needsRepair
        case complete, expired, deleted, problem, recapState, recapFinal, recapFinalAt
        case audioSealed, audioClosed, audioUntil, audioStartedAt
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.init(hubID: try c.decode(UUID.self, forKey: .hubID),
                  part: try c.decode(Int.self, forKey: .part),
                  startedAt: try c.decode(Date.self, forKey: .startedAt),
                  endedAt: try c.decodeIfPresent(Date.self, forKey: .endedAt),
                  created: try c.decodeIfPresent(Bool.self, forKey: .created) ?? false,
                  base: try c.decodeIfPresent(Int64.self, forKey: .base),
                  next: try c.decodeIfPresent(Int.self, forKey: .next) ?? 0,
                  count: try c.decodeIfPresent(Int.self, forKey: .count) ?? 0,
                  maxSentRevision: try c.decodeIfPresent(Int64.self, forKey: .maxSentRevision) ?? 0,
                  hubRevision: try c.decodeIfPresent(Int64.self, forKey: .hubRevision),
                  pendingPut: try c.decodeIfPresent(Int64.self, forKey: .pendingPut),
                  needsRepair: try c.decodeIfPresent(Bool.self, forKey: .needsRepair) ?? false,
                  complete: try c.decodeIfPresent(Bool.self, forKey: .complete) ?? false,
                  expired: try c.decodeIfPresent(Bool.self, forKey: .expired) ?? false,
                  deleted: try c.decodeIfPresent(Bool.self, forKey: .deleted) ?? false,
                  problem: try? c.decodeIfPresent(String.self, forKey: .problem),
                  recapState: try? c.decodeIfPresent(String.self, forKey: .recapState),
                  recapFinal: (try? c.decodeIfPresent(Bool.self, forKey: .recapFinal)) ?? false,
                  recapFinalAt: try? c.decodeIfPresent(Date.self, forKey: .recapFinalAt),
                  audioSealed: (try? c.decodeIfPresent(Bool.self, forKey: .audioSealed)) ?? false,
                  audioClosed: (try? c.decodeIfPresent(Bool.self, forKey: .audioClosed)) ?? false,
                  audioUntil: try? c.decodeIfPresent(Date.self, forKey: .audioUntil),
                  audioStartedAt: try? c.decodeIfPresent(Date.self, forKey: .audioStartedAt))
    }

    func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(hubID, forKey: .hubID)
        try c.encode(part, forKey: .part)
        try c.encode(startedAt, forKey: .startedAt)
        try c.encodeIfPresent(endedAt, forKey: .endedAt)
        try c.encode(created, forKey: .created)
        try c.encodeIfPresent(base, forKey: .base)
        try c.encode(next, forKey: .next)
        try c.encode(count, forKey: .count)
        try c.encode(maxSentRevision, forKey: .maxSentRevision)
        try c.encodeIfPresent(hubRevision, forKey: .hubRevision)
        try c.encodeIfPresent(pendingPut, forKey: .pendingPut)
        try c.encode(needsRepair, forKey: .needsRepair)
        try c.encode(complete, forKey: .complete)
        try c.encode(expired, forKey: .expired)
        try c.encode(deleted, forKey: .deleted)
        try c.encodeIfPresent(problem, forKey: .problem)
        try c.encodeIfPresent(recapState, forKey: .recapState)
        try c.encode(recapFinal, forKey: .recapFinal)
        try c.encodeIfPresent(recapFinalAt, forKey: .recapFinalAt)
        if audioSealed { try c.encode(audioSealed, forKey: .audioSealed) }
        if audioClosed { try c.encode(audioClosed, forKey: .audioClosed) }
        try c.encodeIfPresent(audioUntil, forKey: .audioUntil)
        try c.encodeIfPresent(audioStartedAt, forKey: .audioStartedAt)
    }
}

nonisolated extension RecordingDayRecord: Codable {
    /// The layout of `day.json` this build writes: 2 since the control events (1 was the draft's chunk markers).
    static let fileVersion = 2

    private nonisolated enum CodingKeys: String, CodingKey {
        case version, id, day, timeZone, startedAt, chunks, lost, losses, erasures, erasedSeqs, pauses, marks, closedAt
        case seqCount, events, appliedEvents, parts, problem, unsupportedUntilHello
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        // Chunks and held events are lists on disk (a dictionary keyed by Int would be one flat array of keys and values).
        let chunks = try c.decodeIfPresent([RecordingDayChunk].self, forKey: .chunks) ?? []
        let events = (try? c.decodeIfPresent([RecordingDayEvent].self, forKey: .events)) ?? []
        let startedAt = try c.decodeIfPresent(Date.self, forKey: .startedAt) ?? chunks.map(\.startedAt).min()
        self.init(id: try c.decode(UUID.self, forKey: .id),
                  day: try c.decode(String.self, forKey: .day),
                  timeZone: try c.decode(String.self, forKey: .timeZone),
                  startedAt: startedAt ?? Date(timeIntervalSince1970: 0),
                  chunks: Dictionary(chunks.map { ($0.seq, $0) }, uniquingKeysWith: { _, last in last }),
                  lost: Set((try? c.decodeIfPresent([Int].self, forKey: .lost)) ?? []),
                  losses: (try? c.decodeIfPresent([RecordingDayLoss].self, forKey: .losses)) ?? [],
                  erasures: try c.decodeIfPresent([RecordingDayErasure].self, forKey: .erasures) ?? [],
                  erasedSeqs: Set(try c.decodeIfPresent([Int].self, forKey: .erasedSeqs) ?? []),
                  pauses: (try? c.decodeIfPresent([RecordingDayPause].self, forKey: .pauses)) ?? [],
                  marks: (try? c.decodeIfPresent([RecordingDayMark].self, forKey: .marks)) ?? [],
                  closedAt: try? c.decodeIfPresent(Date.self, forKey: .closedAt),
                  seqCount: try? c.decodeIfPresent(Int.self, forKey: .seqCount),
                  events: Dictionary(events.map { ($0.n, $0) }, uniquingKeysWith: { _, last in last }),
                  appliedEvents: (try? c.decodeIfPresent(Int.self, forKey: .appliedEvents)) ?? 0,
                  parts: try c.decodeIfPresent([RecordingDayPart].self, forKey: .parts) ?? [],
                  problem: try? c.decodeIfPresent(String.self, forKey: .problem),
                  unsupportedUntilHello: (try? c.decodeIfPresent(Bool.self, forKey: .unsupportedUntilHello)) ?? false)
    }

    func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(Self.fileVersion, forKey: .version)
        try c.encode(id, forKey: .id)
        try c.encode(day, forKey: .day)
        try c.encode(timeZone, forKey: .timeZone)
        try c.encode(startedAt, forKey: .startedAt)
        try c.encode(chunks.values.sorted { $0.seq < $1.seq }, forKey: .chunks)
        try c.encode(lost.sorted(), forKey: .lost)
        try c.encode(losses, forKey: .losses)
        try c.encode(erasures, forKey: .erasures)
        try c.encode(erasedSeqs.sorted(), forKey: .erasedSeqs)
        try c.encode(pauses, forKey: .pauses)
        try c.encode(marks, forKey: .marks)
        try c.encodeIfPresent(closedAt, forKey: .closedAt)
        try c.encodeIfPresent(seqCount, forKey: .seqCount)
        try c.encode(events.values.sorted { $0.n < $1.n }, forKey: .events)
        try c.encode(appliedEvents, forKey: .appliedEvents)
        try c.encode(parts, forKey: .parts)
        try c.encodeIfPresent(problem, forKey: .problem)
        try c.encode(unsupportedUntilHello, forKey: .unsupportedUntilHello)
    }
}

/// What a day's span needs from `day.json`, read without decoding the day's chunks and text.
nonisolated struct RecordingDayHead: Decodable {
    var id: UUID
    var day: String
    var timeZone: String
    var startedAt: Date
    var closedAt: Date?

    var span: DateInterval? {
        var record = RecordingDayRecord(id: id, day: day, timeZone: timeZone, startedAt: startedAt)
        record.closedAt = closedAt
        return record.span
    }
}

/// A chunk's durable record on the phone (`seg-NNN.json`, beside its audio), written before the chunk is acknowledged:
/// its header as it came, when it first arrived, and whether the phone settled it without keeping its audio.
nonisolated struct RecordingDaySidecar: Sendable, Equatable {
    /// Why a chunk was acknowledged without its audio being kept.
    nonisolated enum Settled: String, Codable, Sendable {
        /// Inside an erased range, or a seq an erase deleted: dropped (erase comes before deduplication).
        case erased
        /// After the day's audio deadline: discarded and counted as lost.
        case lost
    }

    var header: RecordingDayHeader
    var receivedAt: Date
    var settled: Settled? = nil
}

nonisolated extension RecordingDaySidecar: Codable {
    private nonisolated enum CodingKeys: String, CodingKey {
        case header, settled
        case receivedAt = "received_at"
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.init(header: try c.decode(RecordingDayHeader.self, forKey: .header),
                  receivedAt: Date(timeIntervalSince1970: try c.decode(Double.self, forKey: .receivedAt)),
                  settled: try? c.decodeIfPresent(Settled.self, forKey: .settled))
    }

    func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(header, forKey: .header)
        try c.encode(receivedAt.timeIntervalSince1970, forKey: .receivedAt)
        try c.encodeIfPresent(settled, forKey: .settled)
    }
}
