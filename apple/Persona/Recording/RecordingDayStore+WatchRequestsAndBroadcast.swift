import Foundation
import os

// MARK: - Requests to the watch

/// The erases and deletes the phone asked the watch for that the watch has not confirmed yet
/// (docs/assistant/day-recap.md「Erasing」「Deleting」): sent again at launch and whenever the watch shows up, until its
/// answer comes or the watch can hold nothing of that day any more.
nonisolated struct RecordingDayWatchRequests: Codable, Sendable, Equatable {
    nonisolated struct Erase: Codable, Sendable, Equatable {
        var recording: UUID
        var id: UUID
        var from: Date
        var to: Date
        var until: Date
    }

    nonisolated struct Delete: Codable, Sendable, Equatable {
        var recording: UUID
        var until: Date
    }

    /// An erase over a stretch of time (`RecordingDayStore.requestErase(from:to:)`), kept for the day recordings the phone
    /// has nothing of yet: one the watch began at midnight whose first chunk is still on its way gets it when that chunk
    /// or an event of it arrives, here and as an `Erase` to the watch (docs/assistant/day-recap.md「Erasing」: an erase
    /// that spans midnight applies to both day recordings).
    nonisolated struct RangeErase: Codable, Sendable, Equatable {
        var id: UUID
        var from: Date
        var to: Date
        var until: Date
        /// Every day the phone held when it was asked has it; nil until then, so a launch after a crash in between
        /// erases them.
        var done: Bool? = nil
    }

    /// What to send now.
    nonisolated struct Pending: Sendable, Equatable {
        var erases: [RecordingDayEraseRequest] = []
        var deletes: [RecordingDayDelete] = []
    }

    var erases: [Erase] = []
    var deletes: [Delete] = []
    /// nil in a file from before.
    var ranges: [RangeErase]? = nil
}

nonisolated extension RecordingDayWatchRequests {
    /// A request is never older than its day, and the watch keeps nothing of a day longer than `maxKeepDays` after it
    /// (`recordingDayKeepDays`): past this a request has nothing left to reach.
    static let lifetime = Double(RecordingDayContract.maxKeepDays + 1) * RecordingDayRecord.secondsPerDay

    /// Drops the requests that expired; whether any did.
    mutating func prune(now: Date) -> Bool {
        let before = (erases.count, deletes.count, ranges?.count ?? 0)
        erases.removeAll { $0.until <= now }
        deletes.removeAll { $0.until <= now }
        ranges?.removeAll { $0.until <= now }
        if ranges?.isEmpty == true { ranges = nil }
        return before != (erases.count, deletes.count, ranges?.count ?? 0)
    }

    var pending: Pending {
        Pending(erases: erases.map { RecordingDayEraseRequest(recording: $0.recording, id: $0.id, from: $0.from, to: $0.to) },
                deletes: deletes.map { RecordingDayDelete(recording: $0.recording) })
    }
}

/// Hands every value to each stream taken from it (each `stream` is a new subscription), from any thread. Bursts are
/// not coalesced here.
nonisolated final class RecordingDayBroadcast<Element: Sendable>: Sendable {
    private let subscribers = OSAllocatedUnfairLock(initialState: [UUID: AsyncStream<Element>.Continuation]())

    var stream: AsyncStream<Element> {
        let (stream, continuation) = AsyncStream.makeStream(of: Element.self)
        let key = UUID()
        subscribers.withLock { $0[key] = continuation }
        continuation.onTermination = { @Sendable [weak self] _ in
            self?.subscribers.withLock { $0[key] = nil }
        }
        return stream
    }

    func yield(_ value: Element) {
        for continuation in subscribers.withLock({ Array($0.values) }) { continuation.yield(value) }
    }
}
