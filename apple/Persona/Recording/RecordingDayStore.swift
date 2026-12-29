import Foundation
import os
import PersonaWire

// The phone's side of all-day recording (docs/assistant/day-recap.md「Watch to phone」): what it holds of each day
// recording the watch sends, and what the Recordings page reads of it.
//
// A day lives in the library's folder for its id (`<root>/<id>/`), next to the library's small index row
// (`recording.json`, `RecordingLibrary.adoptDay`), so deleting the recording deletes all of it:
// - `seg-NNN.m4a`: a chunk's audio, until an erase or retention deletes it;
// - `seg-NNN.json`: the chunk's header as it came (`RecordingDaySidecar`), written before the chunk is acknowledged,
//   also for a chunk settled without keeping its audio (inside an erased range, or past the day's audio deadline);
// - `events.log`: the watch's control events, one JSON envelope per line, each written before it is acknowledged;
// - `erases.json`: the ranges erased on this phone, written before the erase is carried out;
// - `day.json`: the whole `RecordingDayRecord` (the events applied, transcription, upload state), written by the
//   store's queue at most every couple of seconds after an edit, and on `flush`, never on the main actor; a chunk or
//   event that only arrived (its sidecar or `events.log` holds it) waits for the day's next write, at most ten minutes;
// - `journal.log`: what was written since `day.json` was (a seq whose sidecar, `events`, `erases`), so a recovery knows
//   what to merge in without trusting file dates; emptied by each write of `day.json`.
// The sidecars, the event log and the erases are the durable record: `day.json` is rebuilt from them (without its
// transcript) when it is missing or unreadable. The erases and deletes the phone asks the watch for, and its erases over a
// stretch of time for days still to come, wait in the recordings folder's `day-requests.json`, which outlives a deleted
// day's folder.
// Foundation and Observation only, so the Mac build compiles it too (the receiver that feeds it is iOS and visionOS
// only).

// MARK: - The store

/// The phone's all-day chunks and events and everything known about them, behind one serial queue: the receiver's
/// stores, the transcriber's and the upload's edits, erases, retention and deletion all happen in one order, so nothing
/// older ever lands after something newer, and nothing written for a day recreates it after the user deleted it.
///
/// The receiver's calls are synchronous, from WatchConnectivity's queue: a chunk or an event is on disk when they
/// return, and only then acknowledged. Everyone else awaits. Never call the synchronous ones on the main actor.
nonisolated final class RecordingDayStore: @unchecked Sendable {
    nonisolated enum StoreResult: Sendable, Equatable {
        /// A seq the phone didn't hold, with its audio.
        case stored
        /// A seq the phone didn't hold, settled without keeping its audio: inside an erased range (or erased on the
        /// watch), or after the day's audio deadline (lost).
        case settled
        /// Already held: acknowledged again, stored once.
        case duplicate
        /// The day was deleted here: acknowledged, so the watch lets go of it, and nothing kept.
        case refused

        /// The day changed.
        var changed: Bool { self == .stored || self == .settled }
    }

    nonisolated enum EventResult: Sendable, Equatable {
        /// Applied, with any later ones it was holding.
        case applied
        /// Kept until the events before it arrive.
        case held
        /// Applied or held already: acknowledged again, applied once.
        case duplicate
        /// The day was deleted here: acknowledged and dropped.
        case refused

        /// The day changed.
        var changed: Bool { self == .applied || self == .held }
    }

    nonisolated enum Failure: Error, Equatable {
        /// Not a header the watch could have written.
        case invalidHeader
        /// A chunk that should carry audio came without it.
        case missingAudio
        /// Not an event the watch could have written.
        case invalidEvent
    }

    static let shared = RecordingDayStore(root: RecordingLibrary.directory, isDeleted: { id in
        RecordingDayStore.appLibrary.withLock { $0 }?.isDeletedSnapshot(id) ?? false
    })

    /// The app library whose tombstones `shared` checks. It is the main actor's, so `shared` can't reach it by itself;
    /// `RecordingDayReceiver.start()` hands it over at launch, before WatchConnectivity can deliver anything.
    private static let appLibrary = OSAllocatedUnfairLock<RecordingLibrary?>(initialState: nil)

    @MainActor static func useTombstones(of library: RecordingLibrary) {
        appLibrary.withLock { $0 = library }
    }

    let root: URL
    private let isDeleted: @Sendable (UUID) -> Bool
    private let now: @Sendable () -> Date
    private let writeDelay: TimeInterval
    private let arrivalWriteDelay: TimeInterval
    private let queue = DispatchQueue(label: "persona.recording-day-store", qos: .utility)
    private let dayChanges = RecordingDayBroadcast<UUID>()
    private let requestChanges = RecordingDayBroadcast<Void>()
    /// The hub's `audio_days` once known (`useAudioDays`), for the audio deadline.
    private let audioDays = OSAllocatedUnfairLock<Int?>(initialState: nil)

    // Only touched on `queue`.
    private var cache: [UUID: RecordingDayRecord] = [:]
    private var lastUse: [UUID: Int] = [:]
    private var uses = 0
    private var dirty: Set<UUID> = []
    /// Days whose hot sync-state (`parts`, `problem`, `unsupportedUntilHello`, `audioUploadedParts`) awaits a
    /// lightweight `sync-state.json` write (~1–2 KB) instead of rewriting the whole multi-MB `day.json`.
    private var syncDirty: Set<UUID> = []
    /// Days whose in-memory state differs from `day.json` only via durable overlays (`sync-state.json` / `transcripts.jsonl`)
    /// and/or sidecar arrivals, waiting for delayed compaction (`arrivalWriteDelay`, background, or `flush`).
    private var overlayPending: Set<UUID> = []
    /// Days with structural edits not representable by hot overlays (erases, audio drops, etc.): must compact to `day.json`.
    private var structuralDirty: Set<UUID> = []
    /// FNV-1a 64-bit hash of the `day.json` bytes last read or written for each day: stamped onto overlays so a crash
    /// between atomic `day.json` compaction and overlay deletion never replays stale overlays (immune to clock rollback).
    private var dayHashes: [UUID: UInt64] = [:]
    private var writeScheduled = false
    private var syncWriteScheduled = false
    private var arrivalWriteScheduled = false
    /// When a refused chunk or event last asked the watch to delete its day (`refuse`), per day.
    private var refusals: [UUID: Date] = [:]
    /// Days this process has brought up to their folder (`reconcile`): every file it writes for them afterwards stays in
    /// `cache` until a later `day.json` holds it, so from then on `day.json` alone is current.
    private var reconciled: Set<UUID> = []
    /// Every folder was brought up to date once (`sweep`): from then on a day without `day.json` is one this process
    /// holds in `cache`.
    private var swept = false
    /// Days whose folder held more than their `day.json` (or had none), not yet returned by `recoverOnLaunch`.
    private var unreported: Set<UUID> = []
    /// `day-requests.json`, once read.
    private var requests: RecordingDayWatchRequests?
    /// `requests` is what `day-requests.json` holds; false after a write of it failed, until one succeeds.
    private var requestsSaved = true
    /// Days erased here while their request to the watch couldn't be written: their journal keeps `asksEntry` through
    /// the day's writes until `day-requests.json` is written, so a launch after the app ended asks the watch again.
    private var unasked: Set<UUID> = []

    /// Days kept decoded at once (today's, the one transcribing, the one uploading, the one on screen); a day is a few
    /// MB of text, and fourteen are kept.
    private static let cacheLimit = 4
    private static let dayFile = "day.json"
    private static let syncStateFile = "sync-state.json"
    private static let transcriptsFile = "transcripts.jsonl"
    private static let eventsFile = "events.log"
    private static let erasesFile = "erases.json"
    private static let unreadableFile = "day-unreadable.json"
    private static let journalFile = "journal.log"
    private static let requestsFile = "day-requests.json"
    /// When the audio's retention pass last ran (`claimRetentionPass`), across launches.
    private static let retentionFile = "day-retention.json"
    /// The journal's lines for an append to `events.log` and a write of `erases.json` (the others are seqs).
    private static let eventsEntry = "events"
    private static let erasesEntry = "erases"
    /// The journal's line for an erase whose request to the watch is not on disk (`unasked`).
    private static let asksEntry = "asks"
    /// How much earlier than `day.json` a file may be dated and still be merged in as possibly newer. The journal is
    /// what recovery relies on; file dates only add to it, for a journal line a crash of the whole system lost.
    private static let clockSlack: TimeInterval = 5
    /// A chunk or an event of a day deleted here asks the watch again to delete that day at most this often.
    static let refusalInterval: TimeInterval = 60
    /// Chunks arrive while the phone is locked in a pocket, and are transcribed then: every file of a day stays readable
    /// and writable once the phone was unlocked after a restart, whatever the app's default protection becomes.
    private static let writing: Data.WritingOptions = [.atomic, .completeFileProtectionUntilFirstUserAuthentication]

    /// - Parameters:
    ///   - root: the recordings folder (the library's).
    ///   - isDeleted: the library's tombstones, readable from any thread (`RecordingLibrary.isDeletedSnapshot`).
    ///   - writeDelay: how long changes gather before `day.json` is written.
    ///   - arrivalWriteDelay: the longest a chunk or an event that a sidecar or `events.log` already holds waits for
    ///     `day.json` (a chunk arrives every ten seconds all day, and rewriting a day of text for each adds nothing a
    ///     recovery doesn't already get from the journal); any other write of the day, `flush` and `flushAll` take it
    ///     sooner.
    init(root: URL, isDeleted: @escaping @Sendable (UUID) -> Bool, now: @escaping @Sendable () -> Date = { .now },
         writeDelay: TimeInterval = 2, arrivalWriteDelay: TimeInterval = 600) {
        self.root = root
        self.isDeleted = isDeleted
        self.now = now
        self.writeDelay = writeDelay
        self.arrivalWriteDelay = max(writeDelay, arrivalWriteDelay)
    }

    func folder(_ id: UUID) -> URL { root.appendingPathComponent(id.uuidString, isDirectory: true) }
    func audioURL(_ id: UUID, seq: Int) -> URL { folder(id).appendingPathComponent(RecordingSegment.fileName(seq)) }
    private func sidecarURL(_ id: UUID, seq: Int) -> URL { folder(id).appendingPathComponent(String(format: "seg-%03d.json", seq)) }
    private func dayURL(_ id: UUID) -> URL { folder(id).appendingPathComponent(Self.dayFile) }
    private func syncStateURL(_ id: UUID) -> URL { folder(id).appendingPathComponent(Self.syncStateFile) }
    private func transcriptsURL(_ id: UUID) -> URL { folder(id).appendingPathComponent(Self.transcriptsFile) }
    private func eventsURL(_ id: UUID) -> URL { folder(id).appendingPathComponent(Self.eventsFile) }
    private func erasesURL(_ id: UUID) -> URL { folder(id).appendingPathComponent(Self.erasesFile) }
    private func journalURL(_ id: UUID) -> URL { folder(id).appendingPathComponent(Self.journalFile) }
    private var requestsURL: URL { root.appendingPathComponent(Self.requestsFile) }

    /// The hub's `audio_days` (nil until known; 0 is forever): a day's audio deadline counts it. Callable from any thread.
    func useAudioDays(_ days: Int?) {
        audioDays.withLock { $0 = days }
    }

    // MARK: Receiver side (synchronous, any queue but the main one)

    /// A chunk from `sendMessageData` (`audio`: the envelope's audio part). Must be called off the main queue.
    func store(header: RecordingDayHeader, audio: Data?) throws -> StoreResult {
        dispatchPrecondition(condition: .notOnQueue(.main))
        return try queue.sync { try commit(header, audio: audio.map(Audio.data)) }
    }

    /// A chunk from `transferFile`: the file is moved in before this returns (the system deletes it right after).
    /// Must be called off the main queue.
    func store(header: RecordingDayHeader, movingFile: URL) throws -> StoreResult {
        dispatchPrecondition(condition: .notOnQueue(.main))
        return try queue.sync { try commit(header, audio: .file(movingFile)) }
    }

    /// A control event: on disk (`events.log`) before this returns, applied in order with the ones before it.
    /// Must be called off the main queue.
    func store(event envelope: RecordingDayEventEnvelope) throws -> EventResult {
        dispatchPrecondition(condition: .notOnQueue(.main))
        return try queue.sync { try commitEvent(envelope) }
    }

    /// Async wrapper for `store(header:audio:)` that executes on the store's serial queue without blocking the caller
    /// (safe to call from `@MainActor`).
    func storeAsync(header: RecordingDayHeader, audio: Data?) async throws -> StoreResult {
        try await onQueueThrowing { try self.commit(header, audio: audio.map(Audio.data)) }
    }

    /// Async wrapper for `store(header:movingFile:)` that executes on the store's serial queue without blocking the
    /// caller (safe to call from `@MainActor`).
    func storeAsync(header: RecordingDayHeader, movingFile: URL) async throws -> StoreResult {
        try await onQueueThrowing { try self.commit(header, audio: .file(movingFile)) }
    }

    /// Async wrapper for `store(event:)` that executes on the store's serial queue without blocking the caller
    /// (safe to call from `@MainActor`).
    func storeAsync(event envelope: RecordingDayEventEnvelope) async throws -> EventResult {
        try await onQueueThrowing { try self.commitEvent(envelope) }
    }

    /// Whether the audio's retention pass (`RecordingDayKeeper`) may run now, counted across launches: it reads every day
    /// the phone holds, and WatchConnectivity can relaunch the app in the background several times an hour. Says yes at
    /// most once per `interval`, and records `now` when it does.
    func claimRetentionPass(now: Date, every interval: TimeInterval) async -> Bool {
        await onQueue {
            let url = self.root.appendingPathComponent(Self.retentionFile)
            if let data = try? Data(contentsOf: url),
               let last = try? JSON.plainDecoder.decode(Date.self, from: data),
               now >= last, now.timeIntervalSince(last) < interval {
                return false
            }
            try? JSON.plainEncoder.encode(now).write(to: url, options: .atomic)
            return true
        }
    }

    #if DEBUG
    /// Screenshots and UI tests (`-showDaySample`): forgets what an earlier run asked the watch about the made-up days
    /// `ids` and every erase over a stretch of time, which there is no watch to confirm. Otherwise an erase made by an
    /// earlier run (kept `RecordingDayWatchRequests.lifetime`) would erase the same day built again at those hours.
    /// `ranges`: also every erase over a stretch of time (only while a sample is being built: they belong to no day, so a
    /// real one kept for a day still to come would go too).
    func forgetSampleRequests(_ ids: Set<UUID>, ranges: Bool) async {
        await onQueue {
            self.updateRequests { requests in
                requests.erases.removeAll { ids.contains($0.recording) }
                requests.deletes.removeAll { ids.contains($0.recording) }
                if ranges { requests.ranges = nil }
            }
        }
    }
    #endif

    // MARK: Everyone else

    /// The day as the phone holds it; nil for a day it doesn't have, or one deleted.
    func record(_ id: UUID) async -> RecordingDayRecord? {
        await onQueue { self.forgetIfDeleted(id) ? nil : self.load(id) }
    }

    /// Changes a day (the transcriber's text, the upload's state), on the store's queue against its newest state. An edit
    /// that changes nothing writes and announces nothing; a day the phone doesn't hold (or deleted) is left alone. An
    /// erase stays final whatever the edit writes (`keepSettled`). Written with the next coalesced write; `flush` when it
    /// must be on disk before something else happens.
    func update(_ id: UUID, _ edit: @escaping @Sendable (inout RecordingDayRecord) -> Void) async {
        await onQueue { self.apply(edit, to: id) }
    }

    /// Writes the day's `day.json` now if it changed since the last write, and returns once it is on disk: true then (or
    /// when there was nothing to write), false when the write failed or the day is gone. The upload sends positions only
    /// after this said true.
    @discardableResult func flush(_ id: UUID) async -> Bool {
        await onQueue { self.write(id) }
    }

    /// Persists hot sync/upload cursor state (`sync-state.json`, ~1–2 KB) without rewriting a multi-megabyte `day.json`
    /// when `day.json` already exists and only hot sync/transcript deltas are pending. Falls back to full `day.json`
    /// write before the first `day.json` exists or when structural edits are pending.
    @discardableResult func flushSyncState(_ id: UUID) async -> Bool {
        await onQueue { self.writeSyncStateIfPossible(id) }
    }

    /// Writes every day changed since its last write (the app is about to be suspended).
    func flushAll() async {
        await onQueue { self.writeDirty() }
    }

    /// Synchronous flush reserved for `willTerminateNotification` (delivered on the main thread), where async tasks may
    /// not finish before process exit. Backgrounding and all other callers must use `flushAll()`.
    func flushAllSync() {
        queue.sync { self.writeDirty() }
    }

    /// Reads the durable on-disk state of a day (`day.json` + matching `transcripts.jsonl` + matching `sync-state.json`)
    /// without mutating files or in-memory state. Useful for crash-recovery verification in tests.
    static func readDurableOnDisk(root: URL, id: UUID) -> RecordingDayRecord? {
        let dir = root.appendingPathComponent(id.uuidString, isDirectory: true)
        let dayURL = dir.appendingPathComponent(Self.dayFile)
        guard let data = try? Data(contentsOf: dayURL),
              var record = try? Self.dayDecoder().decode(RecordingDayRecord.self, from: data),
              record.id == id else { return nil }
        let hash = Self.fnv1a64(data)
        let transcripts = Self.readTranscriptDeltas(at: dir.appendingPathComponent(Self.transcriptsFile))
        Self.applyTranscriptDeltas(transcripts, baseHash: hash, into: &record)
        if let sync = Self.readSyncState(at: dir.appendingPathComponent(Self.syncStateFile)), sync.baseHash == hash {
            Self.applySyncState(sync, into: &record)
        }
        return record
    }

    /// Deletes these chunks' audio (retention); their records, text and sidecars stay. A chunk keeps `hasAudio` until its
    /// file is really gone, so a deletion that fails is tried again by the next retention pass. True when every file is
    /// gone.
    @discardableResult func removeAudio(_ id: UUID, seqs: [Int]) async -> Bool {
        await onQueue { self.dropAudio(id, seqs: seqs) }
    }

    /// Every day the phone holds, deleted ones left out. The first call in a process brings every folder up to date first
    /// (what `recoverOnLaunch` does), so a day a crash left without `day.json` is listed even before the launch's
    /// recovery ran (a background task that starts before it).
    func ids() async -> [UUID] {
        await onQueue {
            if !self.swept { self.sweep() }
            return self.dayIDs()
        }
    }

    /// At launch: brings each day's record up to its folder. A crash can leave chunks and events that were stored and
    /// acknowledged only in their sidecars and `events.log` (no `day.json` yet, or an older one), audio whose sidecar was
    /// never written (never acknowledged: the watch sends it again), or audio an erase didn't get to delete. A day
    /// something reads first (a chunk WatchConnectivity delivers before this runs) is brought up to its folder by that
    /// read, and reported here too. Returns the days that changed and weren't returned before; their `day.json` is
    /// written before this returns.
    func recoverOnLaunch() async -> [UUID] {
        await onQueue { self.recoverAll() }
    }

    /// The library deleted this day (`RecordingLibrary.remove`, which tombstones it first): forgets it now and tells
    /// everyone following `changes`, so its summary, transcription and upload let go of it without waiting for their next
    /// read. Callable from any thread. The watch's copy is `requestWatchDelete`'s.
    func didRemove(_ id: UUID) {
        queue.async {
            _ = self.forgetIfDeleted(id)
            self.dayChanges.yield(id)
        }
    }

    /// Lets go of every decoded day that is on disk as it is (a memory warning); each is read again when next needed.
    /// Callable from any thread.
    func trimMemory() {
        queue.async {
            for id in Array(self.cache.keys) where !self.dirty.contains(id) {
                self.cache[id] = nil
                self.lastUse[id] = nil
            }
        }
    }

    /// The id of each day that changed (a chunk or event stored, an edit, an erase, a recovery, a removal), for as long as
    /// the stream is iterated. Each access is a new subscription, so the transcriber, the upload and the summaries each
    /// get every change.
    var changes: AsyncStream<UUID> { dayChanges.stream }

    // MARK: Erasing and deleting on the phone

    /// Erases a wall-clock range of a day here and on the watch (docs/assistant/day-recap.md「Erasing」): the range is
    /// kept, the audio and sentences overlapping it go now (`RecordingDayRecord.erase`; the upload's repair `PUT`
    /// follows `needsRepair`), and the watch is asked to erase its copies until it confirms (`watchRequests`). True once
    /// the erase and the request to the watch are both on disk; false for a day the phone doesn't hold, an empty range,
    /// or a failed write. The request is taken as soon as `erases.json` holds the erase, before the erase is carried out
    /// and `day.json` written, so what fails after it never loses it: it is still sent while the app runs and written
    /// again with every later look at the requests, and a launch after a crash in between asks it again from
    /// `erases.json` (`merge`). An erase over midnight goes to every day it touches (`requestErase(from:to:)`), with the
    /// same `requestID`.
    func requestErase(_ id: UUID, from: Date, to: Date, requestID: UUID = UUID()) async -> Bool {
        await onQueue { self.commitErase(id, from: from, to: to, requestID: requestID) }
    }

    /// Erases a wall-clock range from every day it touches, as one erase with one id (docs/assistant/day-recap.md
    /// 「Erasing」: an erase that spans midnight applies to both day recordings). The days are the ones the store holds
    /// now, so a day whose first chunk only just came is among them; the range is also kept (`day-requests.json`) for a
    /// day the phone has nothing of yet, which gets it when its first chunk or event arrives (`eraseRanges`). Returns
    /// the days `requestErase` erased now, in the order they began.
    func requestErase(from: Date, to: Date, requestID: UUID = UUID()) async -> [UUID] {
        await onQueue { self.commitErase(from: from, to: to, requestID: requestID) }
    }

    /// The watch carried out an erase the phone asked for: the chunks it deleted before the phone had them are settled,
    /// and the request is done.
    func watchErased(_ answer: RecordingDayErased) async {
        await onQueue { self.commitWatchErased(answer) }
    }

    /// Asks the watch to delete its copy of a day the phone deleted (docs/assistant/day-recap.md「Deleting」), until it
    /// confirms. Kept outside the day's folder, so it outlives the delete; any erase still waiting for that day is
    /// dropped. True once the request is on disk; when it can't be written it is still sent while the app runs and
    /// written again with every later look at the requests.
    @discardableResult func requestWatchDelete(_ id: UUID) async -> Bool {
        await onQueue { self.commitWatchDelete(id) }
    }

    /// The watch deleted its copy.
    func watchDeleted(_ answer: RecordingDayDeleted) async {
        await onQueue { _ = self.updateRequests { $0.deletes.removeAll { $0.recording == answer.recording } } }
    }

    /// What the watch still has to confirm, to send again (expired requests dropped). Requests a write failed for are
    /// written again first.
    func watchRequests() async -> RecordingDayWatchRequests.Pending {
        await onQueue { self.currentRequests().pending }
    }

    /// A request was added: the receiver sends it at once.
    var watchRequestChanges: AsyncStream<Void> { requestChanges.stream }

    // MARK: On the queue

    private nonisolated enum Audio {
        case data(Data)
        case file(URL)

        var isEmpty: Bool {
            if case .data(let data) = self { return data.isEmpty }
            return false
        }
    }

    private func onQueue<T: Sendable>(_ work: @escaping @Sendable () -> T) async -> T {
        await withCheckedContinuation { continuation in
            queue.async { continuation.resume(returning: work()) }
        }
    }

    private func onQueueThrowing<T: Sendable>(_ work: @escaping @Sendable () throws -> T) async throws -> T {
        try await withCheckedThrowingContinuation { continuation in
            queue.async {
                do {
                    continuation.resume(returning: try work())
                } catch {
                    continuation.resume(throwing: error)
                }
            }
        }
    }

    private func commit(_ header: RecordingDayHeader, audio: Audio?) throws -> StoreResult {
        guard header.valid else { throw Failure.invalidHeader }
        let id = header.recording
        // A deleted recording's chunk is acknowledged and dropped (delete comes before deduplication).
        guard !forgetIfDeleted(id) else {
            refuse(id)
            return .refused
        }
        var record = load(id) ?? RecordingDayRecord(header: header)
        // An erase over a stretch of time this day's first chunk came after (erase comes before deduplication too).
        try eraseRanges(&record)
        // Held already: any erase since was applied to the held copy, and audio is never taken twice (retention may have
        // deleted it on purpose).
        guard record.chunks[header.seq] == nil else { return .duplicate }
        var chunk = RecordingDayChunk(header: header, receivedAt: now())
        let settled = record.settlement(for: chunk, now: chunk.receivedAt, audioDays: audioDays.withLock { $0 })
        if let settled {
            chunk.settle(settled)
        } else {
            // The audio first: a sidecar is never without its audio. A crash in between leaves audio without a sidecar,
            // which was never acknowledged; the resend replaces it, and recovery deletes it.
            guard let audio, !audio.isEmpty else { throw Failure.missingAudio }
            try makeFolder(id)
            try put(audio, at: audioURL(id, seq: header.seq))
            chunk.hasAudio = true
        }
        try writeSidecar(RecordingDaySidecar(header: header, receivedAt: chunk.receivedAt, settled: settled), id)
        record.put(chunk, recordingStartedAt: header.recordingStartedAt)
        // A delete that landed while this wrote: the library removed the folder (or is about to), and what was just
        // written must not bring the day back.
        guard !removeIfDeleted(id) else {
            refuse(id)
            return .refused
        }
        // The sidecar holds it: `day.json` takes it with the day's next write.
        keep(record, durable: true)
        return settled == nil ? .stored : .settled
    }

    private func commitEvent(_ envelope: RecordingDayEventEnvelope) throws -> EventResult {
        guard envelope.valid else { throw Failure.invalidEvent }
        let id = envelope.recording
        guard !forgetIfDeleted(id) else {
            refuse(id)
            return .refused
        }
        var record = load(id) ?? RecordingDayRecord(envelope: envelope)
        try eraseRanges(&record)
        guard record.hold(envelope.event) else {
            // Sent again because its acknowledgement never came: an erase whose audio deletion failed tries once more.
            if envelope.event.type == .erase { try purgeAudio(id) }
            return .duplicate
        }
        try makeFolder(id)
        try note(Self.eventsEntry, in: id)
        try appendLine(envelope.data, to: eventsURL(id))
        let applied = record.appliedEvents
        let gone = record.applyHeldEvents()
        guard !removeIfDeleted(id) else {
            refuse(id)
            return .refused
        }
        // `events.log` holds it; an erase (its text gone, its audio about to be) is written soon all the same.
        keep(record, durable: envelope.event.type != .erase && gone.isEmpty)
        // Last, once the record holds the erase, so its text is gone whatever happens to the files. An event is
        // acknowledged only with its audio deleted: when that fails this throws, and the copy the watch sends again tries
        // once more (`purgeAudio`).
        try deleteAudio(id, seqs: gone)
        return record.appliedEvents > applied ? .applied : .held
    }

    private func commitErase(_ id: UUID, from: Date, to: Date, requestID: UUID) -> Bool {
        guard from <= to, from.timeIntervalSince1970.isFinite, to.timeIntervalSince1970.isFinite,
              !forgetIfDeleted(id), var record = load(id) else { return false }
        return (try? eraseHere(&record, RecordingDayErasure(id: requestID, from: from, to: to))) ?? false
    }

    /// Erases a range from a day here and asks the watch to erase it there (`requestErase`), in the order that keeps
    /// each step whatever fails after it: `erases.json` first, so a recovery always erases it again; then the request
    /// to the watch, before anything else can fail, so it waits for the watch even when the day's own write fails or
    /// the app ends; then the erase itself, written to `day.json` at once (the user asked for it). Throws when
    /// `erases.json` could not be written (nothing was done then); returns whether the request and the day are on disk.
    /// `record` is the day as the store now holds it.
    private func eraseHere(_ record: inout RecordingDayRecord, _ erasure: RecordingDayErasure) throws -> Bool {
        let id = record.id
        let until = now().addingTimeInterval(RecordingDayWatchRequests.lifetime)
        guard !record.erasures.contains(erasure) else { return askWatchToErase(id, erasure, until: until) }
        var erases = readLocalErases(id)
        if !erases.contains(erasure) { erases.append(erasure) }
        try makeFolder(id)
        try note(Self.erasesEntry, in: id)
        try JSON.plainEncoder.encode(erases).write(to: erasesURL(id), options: Self.writing)
        let asked = askWatchToErase(id, erasure, until: until)
        if !asked {
            // Only in memory: the journal says so through the day's writes, until the request is written.
            unasked.insert(id)
            try? note(Self.asksEntry, in: id)
        }
        let gone = record.erase(id: erasure.id, from: erasure.from, to: erasure.to, seqs: [])
        guard !removeIfDeleted(id) else { return false }
        keep(record)
        guard write(id) else { return false }
        // A file that can't go now goes with the next write of the day (`purgeLeftoverAudio`).
        try? deleteAudio(id, seqs: gone)
        if let held = cache[id] { record = held }
        return asked
    }

    /// Asks the watch to erase a range of a day until it confirms (`watchRequests`); whether the request is on disk.
    @discardableResult private func askWatchToErase(_ id: UUID, _ erasure: RecordingDayErasure, until: Date) -> Bool {
        guard let requestID = erasure.id else { return false }
        return updateRequests { requests in
            guard !requests.erases.contains(where: { $0.recording == id && $0.id == requestID }) else { return }
            requests.erases.append(.init(recording: id, id: requestID, from: erasure.from, to: erasure.to, until: until))
        }
    }

    /// `requestErase(from:to:)`: the days are found and erased in one turn of the queue, so no chunk lands in between.
    /// The range is kept first (`RecordingDayWatchRequests.RangeErase`), for a day that turns up later and for a launch
    /// after a crash before every day held had it.
    private func commitErase(from: Date, to: Date, requestID: UUID) -> [UUID] {
        guard from <= to, from.timeIntervalSince1970.isFinite, to.timeIntervalSince1970.isFinite else { return [] }
        // A day a crash left without day.json is one too.
        if !swept { sweep() }
        let until = now().addingTimeInterval(RecordingDayWatchRequests.lifetime)
        updateRequests { requests in
            guard !(requests.ranges ?? []).contains(where: { $0.id == requestID }) else { return }
            let range = RecordingDayWatchRequests.RangeErase(id: requestID, from: from, to: to, until: until)
            requests.ranges = (requests.ranges ?? []) + [range]
        }
        let touched = heldDays(overlapping: from, to)
        let erased = touched.filter { commitErase($0, from: from, to: to, requestID: requestID) }
        if erased.count == touched.count { rangeDone(requestID) }
        return erased
    }

    /// The days the store holds whose span overlaps `from…to`, in the order they began.
    private func heldDays(overlapping from: Date, _ to: Date) -> [UUID] {
        var touched: [(id: UUID, start: Date)] = []
        for id in dayIDs() {
            guard let span = span(of: id), span.start < to, from < span.end else { continue }
            touched.append((id, span.start))
        }
        return touched.sorted { ($0.start, $0.id.uuidString) < ($1.start, $1.id.uuidString) }.map(\.id)
    }

    private func rangeDone(_ requestID: UUID) {
        updateRequests { requests in
            guard let i = requests.ranges?.firstIndex(where: { $0.id == requestID }) else { return }
            requests.ranges?[i].done = true
        }
    }

    /// The phone's erases over a stretch of time that are still kept, for days the phone had nothing of when they were
    /// asked (`commitErase(from:to:)`).
    private func pendingRanges() -> [RecordingDayWatchRequests.RangeErase] {
        if requests == nil { requests = readRequests() }
        let at = now()
        return (requests?.ranges ?? []).filter { $0.until > at }
    }

    /// A day whose first chunk or event comes after an erase over a stretch of time that reaches into it gets that
    /// erase, here and on the watch, before anything of it is kept: a day the watch began at midnight whose chunks were
    /// still on their way when the user erased the last ten minutes. Throws when the erase could not be written down
    /// (the chunk or event is then not acknowledged, and comes again).
    private func eraseRanges(_ record: inout RecordingDayRecord) throws {
        let ranges = pendingRanges()
        guard !ranges.isEmpty, let span = record.span else { return }
        for range in ranges where span.start < range.to && range.from < span.end {
            let erasure = RecordingDayErasure(id: range.id, from: range.from, to: range.to)
            guard !record.erasures.contains(erasure) else { continue }
            _ = try eraseHere(&record, erasure)
        }
    }

    /// A launch after a crash (or a failed write) cut an erase over a stretch of time short: the days the phone held
    /// that don't have it yet get it now.
    private func eraseUnfinishedRanges() {
        for range in pendingRanges() where range.done != true {
            let erasure = RecordingDayErasure(id: range.id, from: range.from, to: range.to)
            var finished = true
            for id in heldDays(overlapping: range.from, range.to) {
                guard !forgetIfDeleted(id), var record = load(id), !record.erasures.contains(erasure) else { continue }
                if (try? eraseHere(&record, erasure)) != true { finished = false }
            }
            if finished { rangeDone(range.id) }
        }
    }

    /// A day's span, without decoding its text when it isn't in memory: an erase looks at every day the phone holds.
    private func span(of id: UUID) -> DateInterval? {
        if let record = cache[id] { return record.span }
        if let data = try? Data(contentsOf: dayURL(id)),
           let head = try? Self.dayDecoder().decode(RecordingDayHead.self, from: data), head.id == id {
            return head.span
        }
        return load(id)?.span
    }

    private func commitWatchErased(_ answer: RecordingDayErased) {
        if !forgetIfDeleted(answer.recording), var record = load(answer.recording),
           record.erasures.contains(where: { $0.id == answer.erased }) {
            let held = record
            let gone = record.erase(id: nil, from: nil, to: nil, seqs: answer.erasedSeqs)
            if record != held {
                keep(record)
                // The settled seqs are on disk before the request is dropped: the watch answers a repeat the same way.
                guard write(answer.recording) else { return }
                try? deleteAudio(answer.recording, seqs: gone)
            }
        }
        updateRequests { $0.erases.removeAll { $0.recording == answer.recording && $0.id == answer.erased } }
    }

    @discardableResult private func commitWatchDelete(_ id: UUID) -> Bool {
        let until = now().addingTimeInterval(RecordingDayWatchRequests.lifetime)
        return updateRequests { requests in
            requests.erases.removeAll { $0.recording == id }
            guard !requests.deletes.contains(where: { $0.recording == id }) else { return }
            requests.deletes.append(.init(recording: id, until: until))
        }
    }

    /// A chunk or an event of a day deleted here came: the watch still holds that day, so it is asked (again) to delete
    /// it, on the strength of the library's tombstone and before the acknowledgement goes. The request the delete made
    /// may never have reached `day-requests.json` (the app ended before it, or its write failed), or the delete came a
    /// way that asked nothing of the watch; without this the watch would go on recording into the deleted day, every
    /// chunk acknowledged and dropped. At most once per `refusalInterval` per day; a request still waiting is left as it
    /// is (the receiver sends it again, `RecordingDayIntake`'s `refused`).
    private func refuse(_ id: UUID) {
        let at = now()
        if let last = refusals[id], at >= last, at.timeIntervalSince(last) < Self.refusalInterval { return }
        refusals[id] = at
        commitWatchDelete(id)
    }

    /// The pending requests, read once; expired ones dropped, and written when that or an earlier write left the file
    /// behind what is held here.
    private func currentRequests() -> RecordingDayWatchRequests {
        if requests == nil { requests = readRequests() }
        var current = requests ?? RecordingDayWatchRequests()
        if current.prune(now: now()) || !requestsSaved { saveRequests(current) }
        return current
    }

    /// Changes the pending requests; written, and announced when they changed. Kept in memory even when the write fails,
    /// so they are still sent while the app runs, and written again with the next look at them (a request asked for
    /// again finds it already held, and must not take that for being on disk). Whether they are on disk now.
    @discardableResult private func updateRequests(_ edit: (inout RecordingDayWatchRequests) -> Void) -> Bool {
        let held = currentRequests()
        var next = held
        edit(&next)
        guard next != held else { return requestsSaved }
        saveRequests(next)
        requestChanges.yield(())
        return requestsSaved
    }

    private func saveRequests(_ next: RecordingDayWatchRequests) {
        requests = next
        do {
            try FileManager.default.createDirectory(at: root, withIntermediateDirectories: true)
            try JSON.plainEncoder.encode(next).write(to: requestsURL, options: Self.writing)
            requestsSaved = true
        } catch {
            requestsSaved = false
        }
    }

    private func readRequests() -> RecordingDayWatchRequests {
        guard let data = try? Data(contentsOf: requestsURL) else { return RecordingDayWatchRequests() }
        return (try? JSON.plainDecoder.decode(RecordingDayWatchRequests.self, from: data)) ?? RecordingDayWatchRequests()
    }

    /// The day as it now is, kept and announced; written with the next coalesced write. `durable`: all that changed is
    /// a chunk or an event its sidecar or `events.log` already holds (and the journal names), which a recovery merges in
    /// anyway, so `day.json` takes it with the day's next write of any kind, or at the latest `arrivalWriteDelay` on.
    private func keep(_ record: RecordingDayRecord, durable: Bool = false) {
        cache[record.id] = record
        touch(record.id)
        markDirty(record.id, soon: !durable)
        dayChanges.yield(record.id)
    }

    /// The day's folder, created when missing with the protection its files get (`writing`).
    private func makeFolder(_ id: UUID) throws {
        try FileManager.default.createDirectory(at: folder(id), withIntermediateDirectories: true,
                                                attributes: [.protectionKey: FileProtectionType.completeUntilFirstUserAuthentication])
    }

    private func put(_ audio: Audio, at url: URL) throws {
        switch audio {
        case .data(let data):
            try data.write(to: url, options: Self.writing)
        case .file(let source):
            // A copy from an earlier try whose sidecar was never written would stop the move.
            if FileManager.default.fileExists(atPath: url.path) { try FileManager.default.removeItem(at: url) }
            try FileManager.default.moveItem(at: source, to: url)
            // A moved file keeps the protection it was delivered with; the transcriber reads it while the phone is locked.
            try? FileManager.default.setAttributes([.protectionKey: FileProtectionType.completeUntilFirstUserAuthentication],
                                                   ofItemAtPath: url.path)
        }
    }

    /// The chunk's sidecar, noted in the journal first: a crash between the two leaves a line for a sidecar that is
    /// missing, which merging ignores.
    private func writeSidecar(_ sidecar: RecordingDaySidecar, _ id: UUID) throws {
        try makeFolder(id)
        try note(String(sidecar.header.seq), in: id)
        try JSON.plainEncoder.encode(sidecar).write(to: sidecarURL(id, seq: sidecar.header.seq), options: Self.writing)
    }

    /// Appends a line to the day's journal (a seq whose sidecar is about to be written, or `eventsEntry` /
    /// `erasesEntry`): what `day.json` may not hold yet, for `reconcile`. File dates can't say that: the clock that dates
    /// them can be set back between two writes, and a file dated before `day.json` would be skipped, an erase in it with
    /// it. The folder exists.
    private func note(_ entry: String, in id: UUID) throws {
        try appendLine(Data(entry.utf8), to: journalURL(id))
    }

    /// One line at the end of a file, created (with the day's protection) when missing. A crash can cut the last line
    /// short, and readers skip it; the next line then starts on a line of its own, or it would join the cut one and be
    /// skipped with it (an event acknowledged on the strength of this write, lost at the next recovery). A file that
    /// exists but can't be opened throws rather than being written over.
    private func appendLine(_ line: Data, to url: URL) throws {
        let newline = UInt8(ascii: "\n")
        var data = Data()
        guard FileManager.default.fileExists(atPath: url.path) else {
            data.append(line)
            data.append(newline)
            try data.write(to: url, options: Self.writing)
            return
        }
        let handle = try FileHandle(forUpdating: url)
        defer { try? handle.close() }
        let end = try handle.seekToEnd()
        if end > 0 {
            try handle.seek(toOffset: end - 1)
            if try handle.read(upToCount: 1)?.first != newline { data.append(newline) }
            try handle.seekToEnd()
        }
        data.append(line)
        data.append(newline)
        try handle.write(contentsOf: data)
    }

    /// What the journal names: the seqs whose sidecars were written since `day.json` was, and whether events or local
    /// erases were. A line a crash cut short is skipped.
    private func readJournal(_ id: UUID) -> Unsaved {
        guard let data = try? Data(contentsOf: journalURL(id)) else { return Unsaved() }
        var unsaved = Unsaved()
        for line in String(decoding: data, as: UTF8.self).split(separator: "\n") {
            if line == Self.eventsEntry {
                unsaved.events = true
            } else if line == Self.erasesEntry {
                unsaved.erases = true
            } else if line == Self.asksEntry {
                unsaved.asks = true
            } else if let seq = Int(line), seq >= 0 {
                unsaved.seqs.insert(seq)
            }
        }
        return unsaved
    }

    /// Deletes these chunks' audio files and notes it in the record; done for a file that is gone, whether this deleted
    /// it or it never was there. Any other failure throws: an erase must not be acknowledged while its audio is still on
    /// the phone. What did go is noted before it throws.
    private func deleteAudio(_ id: UUID, seqs: Set<Int>) throws {
        guard !seqs.isEmpty else { return }
        var failure: Error?
        var deleted: [Int] = []
        for seq in seqs.sorted() {
            do {
                try deleteAudioFile(id, seq: seq)
                deleted.append(seq)
            } catch {
                failure = failure ?? error
            }
        }
        if var record = cache[id], deleted.contains(where: { record.chunks[$0]?.hasAudio == true }) {
            for seq in deleted { record.chunks[seq]?.hasAudio = false }
            keep(record)
        }
        if let failure { throw failure }
    }

    private func deleteAudioFile(_ id: UUID, seq: Int) throws {
        let url = audioURL(id, seq: seq)
        do {
            try FileManager.default.removeItem(at: url)
        } catch {
            guard FileManager.default.fileExists(atPath: url.path) else { return }
            throw error
        }
    }

    /// Deletes what erased or lost chunks left on disk (a deletion that failed before); throws while one can't go.
    private func purgeAudio(_ id: UUID) throws {
        guard let record = load(id) else { return }
        try deleteAudio(id, seqs: Set(record.chunks.values.filter { $0.isErasedOrLost && $0.hasAudio }.map(\.seq)))
    }

    private func apply(_ edit: (inout RecordingDayRecord) -> Void, to id: UUID) {
        guard !forgetIfDeleted(id), let record = load(id) else { return }
        var next = record
        edit(&next)
        next.id = id
        next.keepSettled(from: record)
        guard next != record else { return }
        // Fast hot-delta path: once `day.json` exists on disk, route frequent transcript/position and sync-cursor
        // updates to append-only `transcripts.jsonl` and ~1 KB `sync-state.json`, deferring full `day.json` compaction.
        if let baseHash = dayHashes[id], !structuralDirty.contains(id),
           let delta = Self.hotDelta(from: record, to: next, baseHash: baseHash) {
            cache[id] = next
            touch(id)
            dayChanges.yield(id)
            var wroteDelta = true
            if !delta.transcriptChunks.isEmpty {
                let line = RecordingDayTranscriptDelta(baseHash: baseHash, chunks: delta.transcriptChunks)
                if let encoded = try? Self.dayEncoder().encode(line) {
                    do {
                        try makeFolder(id)
                        try appendLine(encoded, to: transcriptsURL(id))
                    } catch {
                        wroteDelta = false
                    }
                } else {
                    wroteDelta = false
                }
            }
            if wroteDelta {
                dirty.insert(id)
                overlayPending.insert(id)
                if delta.syncChanged {
                    syncDirty.insert(id)
                    scheduleSyncWrite()
                }
                markCompactionNeeded(id)
                return
            }
        }
        keep(next)
    }

    private func dropAudio(_ id: UUID, seqs: [Int]) -> Bool {
        // A deleted day's folder goes with it (the library's), its audio too.
        guard !forgetIfDeleted(id), load(id) != nil else { return true }
        // Only the files that went are noted as gone (`deleteAudio`): one that stays keeps `hasAudio`, so the retention
        // pass that finds it past its deadline again tries again.
        let removed = (try? deleteAudio(id, seqs: Set(seqs))) != nil
        // Written at once: a recovery after a crash trusts a current day.json, which would still say the audio is there.
        write(id)
        return removed
    }

    // MARK: Loading, recovery

    /// What `day.json` may not hold yet.
    private nonisolated struct Unsaved {
        var seqs: Set<Int> = []
        var events = false
        var erases = false
        /// An erase's request to the watch may not be on disk, though `day.json` holds the erase (`unasked`).
        var asks = false
        var syncState = false
        var transcripts = false

        var isEmpty: Bool { seqs.isEmpty && !events && !erases && !asks && !syncState && !transcripts }
    }

    /// The day from memory, else from its folder. The first read of a day in this process brings it up to its folder
    /// (`reconcile`), whether the launch's recovery gets there first or a chunk, an event, an edit or a reader does: a
    /// crash can leave sidecars and events newer than `day.json`, and a chunk merged into the older record, or an edit
    /// written over it, would bury them, an erase among them. Later reads trust `day.json`, else rebuild the day from its
    /// folder.
    private func load(_ id: UUID) -> RecordingDayRecord? {
        if let record = cache[id] {
            touch(id)
            return record
        }
        let reconciliation = reconciled.contains(id) ? nil : reconcile(id)
        let read = reconciliation?.record ?? readDayFile(id)
        let rebuilt = read == nil ? rebuild(id) : nil
        guard let record = read ?? rebuilt else { return nil }
        cache[id] = record
        touch(id)
        if reconciliation?.changed == true {
            // Written and announced like the days `recoverOnLaunch` recovers, and reported by it.
            unreported.insert(id)
            markDirty(id)
            dayChanges.yield(id)
        } else if rebuilt != nil {
            markDirty(id)
        }
        trimCache()
        return record
    }

    /// A day without a readable `day.json`, from its whole folder: the app ended before the day's first write, or a
    /// build that reads it differently wrote it (`readDayFile` set it aside).
    private func rebuild(_ id: UUID) -> RecordingDayRecord? {
        let listing = list(id)
        guard listing.isDay else { return nil }
        var record: RecordingDayRecord?
        merge(listing, Unsaved(events: true, erases: true), allSidecars: true, into: &record, id)
        return record
    }

    private func readDayFile(_ id: UUID) -> RecordingDayRecord? {
        readDayFileWithHash(id)?.record
    }

    private func readDayFileWithHash(_ id: UUID) -> (record: RecordingDayRecord, hash: UInt64)? {
        guard let data = try? Data(contentsOf: dayURL(id)) else { return nil }
        if let record = try? Self.dayDecoder().decode(RecordingDayRecord.self, from: data), record.id == id {
            let hash = Self.fnv1a64(data)
            dayHashes[id] = hash
            return (record, hash)
        }
        // Written by a build that reads it differently: kept aside, not overwritten, and the day rebuilt from its folder.
        let aside = folder(id).appendingPathComponent(Self.unreadableFile)
        try? FileManager.default.removeItem(at: aside)
        try? FileManager.default.moveItem(at: dayURL(id), to: aside)
        return nil
    }

    private func readSidecar(_ url: URL) -> RecordingDaySidecar? {
        guard let data = try? Data(contentsOf: url) else { return nil }
        return try? JSON.plainDecoder.decode(RecordingDaySidecar.self, from: data)
    }

    /// The events the watch sent for the day, in the order they came; a line a crash cut short is skipped.
    private func readEvents(_ id: UUID) -> [RecordingDayEventEnvelope] {
        guard let data = try? Data(contentsOf: eventsURL(id)) else { return [] }
        return data.split(separator: UInt8(ascii: "\n")).compactMap { RecordingDayEventEnvelope(data: Data($0)) }
    }

    private func readLocalErases(_ id: UUID) -> [RecordingDayErasure] {
        guard let data = try? Data(contentsOf: erasesURL(id)) else { return [] }
        return (try? JSON.plainDecoder.decode([RecordingDayErasure].self, from: data)) ?? []
    }

    /// A folder's files by kind, with when each sidecar, `day.json`, `events.log` and `erases.json` were last written.
    private nonisolated struct Listing {
        var sidecars: [Int: (url: URL, modified: Date)] = [:]
        var audio: [Int: URL] = [:]
        var dayWrittenAt: Date?
        var eventsWrittenAt: Date?
        var erasesWrittenAt: Date?
        var hasJournal = false
        var hasSyncState = false
        var hasTranscripts = false

        /// A day recording's folder (clips and rolling recordings share the root).
        var isDay: Bool { !sidecars.isEmpty || dayWrittenAt != nil || eventsWrittenAt != nil || erasesWrittenAt != nil }

        /// What is dated at or after `date`.
        func written(since date: Date) -> Unsaved {
            Unsaved(seqs: Set(sidecars.filter { $0.value.modified >= date }.keys),
                    events: eventsWrittenAt.map { $0 >= date } ?? false,
                    erases: erasesWrittenAt.map { $0 >= date } ?? false)
        }
    }

    private func list(_ id: UUID) -> Listing {
        let keys: [URLResourceKey] = [.contentModificationDateKey]
        let files = (try? FileManager.default.contentsOfDirectory(at: folder(id), includingPropertiesForKeys: keys)) ?? []
        var listing = Listing()
        for file in files {
            let name = file.lastPathComponent
            let modified = (try? file.resourceValues(forKeys: Set(keys)))?.contentModificationDate ?? .distantPast
            switch name {
            case Self.dayFile: listing.dayWrittenAt = modified
            case Self.eventsFile: listing.eventsWrittenAt = modified
            case Self.erasesFile: listing.erasesWrittenAt = modified
            case Self.journalFile: listing.hasJournal = true
            case Self.syncStateFile: listing.hasSyncState = true
            case Self.transcriptsFile: listing.hasTranscripts = true
            default:
                if let seq = Self.seq(in: name, ext: "json") {
                    listing.sidecars[seq] = (file, modified)
                } else if let seq = Self.seq(in: name, ext: "m4a") {
                    listing.audio[seq] = file
                }
            }
        }
        return listing
    }

    /// The seq in `seg-NNN.<ext>`.
    private static func seq(in name: String, ext: String) -> Int? {
        guard name.hasPrefix("seg-"), name.hasSuffix("." + ext),
              let seq = Int(name.dropFirst(4).dropLast(ext.count + 1)), seq >= 0 else { return nil }
        return seq
    }

    /// Merges what the folder holds into `record` (created from the first sidecar or event when there is none): the
    /// sidecars of `unsaved.seqs` (all of them with `allSidecars`), the events of `events.log` and the local erases when
    /// `unsaved` names them, then brings the audio flags to the files on disk. Merging what the record already holds
    /// changes nothing: a held seq is never stored twice, an event never applied twice, an erase never repeated.
    private func merge(_ listing: Listing, _ unsaved: Unsaved, allSidecars: Bool, into record: inout RecordingDayRecord?, _ id: UUID) {
        mergeSidecars(listing, unsaved, allSidecars: allSidecars, into: &record, id)
        mergeEventsAndErases(listing, unsaved, into: &record, id)
    }

    /// Loads unsaved (or all) `seg-*.json` sidecars into `record.chunks` so newly arrived chunks exist before
    /// hot overlays (`transcripts.jsonl` / `sync-state.json`) and events/erases are applied.
    private func mergeSidecars(_ listing: Listing, _ unsaved: Unsaved, allSidecars: Bool, into record: inout RecordingDayRecord?, _ id: UUID) {
        for (seq, file) in listing.sidecars.sorted(by: { $0.key < $1.key }) where allSidecars || unsaved.seqs.contains(seq) {
            // A sidecar names its own recording and seq; one that doesn't is not this day's.
            guard let sidecar = readSidecar(file.url), sidecar.header.recording == id, sidecar.header.seq == seq else { continue }
            var current = record ?? RecordingDayRecord(header: sidecar.header)
            if current.chunks[seq] == nil {
                var chunk = RecordingDayChunk(header: sidecar.header, receivedAt: sidecar.receivedAt)
                if let settled = sidecar.settled { chunk.settle(settled) } else { chunk.hasAudio = listing.audio[seq] != nil }
                current.put(chunk, recordingStartedAt: sidecar.header.recordingStartedAt)
            }
            record = current
        }
    }

    /// Replays `events.log` and `erases.json` against post-overlay chunks and reconciles audio files on disk.
    private func mergeEventsAndErases(_ listing: Listing, _ unsaved: Unsaved, into record: inout RecordingDayRecord?, _ id: UUID) {
        if unsaved.events {
            for envelope in readEvents(id) where envelope.recording == id {
                var current = record ?? RecordingDayRecord(envelope: envelope)
                _ = current.hold(envelope.event)
                record = current
            }
        }
        guard var current = record else { return }
        _ = current.applyHeldEvents()
        if unsaved.erases || unsaved.asks {
            for erasure in readLocalErases(id) {
                let held = current.erasures.contains(erasure)
                if !held { current.erase(id: erasure.id, from: erasure.from, to: erasure.to, seqs: []) }
                // An erase the app ended in the middle of, or one whose request couldn't be written: its request to the
                // watch may not be on disk. Asked again for as long as the watch can hold anything of that time (a
                // repeat is answered the same way).
                guard !held || unsaved.asks else { continue }
                let until = erasure.to.addingTimeInterval(RecordingDayWatchRequests.lifetime)
                if until > now(), !askWatchToErase(id, erasure, until: until) { unasked.insert(id) }
            }
        }
        for (seq, chunk) in current.chunks {
            let onDisk = listing.audio[seq] != nil
            if chunk.isErasedOrLost, onDisk {
                // An erase the app ended in the middle of; if this fails too, the next write of the day tries again.
                let gone = (try? deleteAudioFile(id, seq: seq)) != nil
                current.chunks[seq]?.hasAudio = !gone
            } else if chunk.hasAudio != onDisk {
                current.chunks[seq]?.hasAudio = onDisk
            }
        }
        record = current
    }

    /// `recoverOnLaunch`: every folder brought up to date, then the days that changed since the last call.
    private func recoverAll() -> [UUID] {
        sweep()
        eraseUnfinishedRanges()
        let changed = unreported.filter { !forgetIfDeleted($0) }
        unreported = []
        return changed.sorted { $0.uuidString < $1.uuidString }
    }

    /// Brings every folder this process hasn't read yet up to date, writing each day that changed (`reconcile`), and
    /// writes the days an earlier read brought up to date (a chunk came in before this ran). Each is on disk when this
    /// returns, and noted for `recoverOnLaunch`. Folders already read are skipped, so running it again is cheap.
    private func sweep() {
        for id in unreported.sorted(by: { $0.uuidString < $1.uuidString }) where !forgetIfDeleted(id) { write(id) }
        let folders = (try? FileManager.default.contentsOfDirectory(at: root, includingPropertiesForKeys: nil)) ?? []
        for folder in folders {
            // A deleted day's folder is the library's to remove (its init does).
            guard let id = UUID(uuidString: folder.lastPathComponent), !reconciled.contains(id), !forgetIfDeleted(id) else { continue }
            let reconciliation = reconcile(id)
            guard reconciliation.changed, let record = reconciliation.record else { continue }
            cache[id] = record
            touch(id)
            dirty.insert(id)
            // One at a time, so at most `cacheLimit` days stay decoded however many a crash left behind.
            write(id)
            dayChanges.yield(id)
            trimCache()
            unreported.insert(id)
        }
        swept = true
    }

    /// Brings one day up to its folder, the first time this process reads it: the `day.json` an earlier run wrote, with
    /// the sidecars, events and erases written after it merged in (all of them without a readable one). Returns the
    /// record when it read one, and whether the folder changed it; no record when the folder is no day's, or when
    /// `day.json` holds it all (not even decoded then: fourteen days of text at every launch).
    private func reconcile(_ id: UUID) -> (record: RecordingDayRecord?, changed: Bool) {
        reconciled.insert(id)
        var listing = list(id)
        guard listing.isDay else { return (nil, false) }
        // Audio without its sidecar was never acknowledged: the watch still has it and sends it again. (Nothing of this
        // process is half-written here: a chunk's audio and sidecar are written in one turn of the queue.)
        for (seq, url) in listing.audio where listing.sidecars[seq] == nil {
            try? FileManager.default.removeItem(at: url)
            listing.audio[seq] = nil
        }
        let unsaved = unsavedChanges(listing, id)
        if listing.dayWrittenAt != nil, unsaved.isEmpty { return (nil, false) }
        let read = listing.dayWrittenAt == nil ? nil : readDayFileWithHash(id)
        let current = read?.record
        let dayHash = read?.hash
        // Without a readable record everything counts; with one, only what it may not hold.
        // Strict 3-phase order:
        // 1) `mergeSidecars` first so newly arrived `seg-*.json` chunks exist in `merged.chunks`;
        // 2) apply hot overlays (`transcripts.jsonl`, `sync-state.json`) onto those chunks;
        // 3) `mergeEventsAndErases` last so erasures operate on post-overlay sentences and set `needsRepair = true`
        //    after `applySyncState`.
        var merged = current
        let all = current == nil
        let effectiveUnsaved = all ? Unsaved(events: true, erases: true) : unsaved
        mergeSidecars(listing, effectiveUnsaved, allSidecars: all, into: &merged, id)
        if let dayHash, var record = merged {
            if unsaved.transcripts {
                let deltas = Self.readTranscriptDeltas(at: transcriptsURL(id))
                Self.applyTranscriptDeltas(deltas, baseHash: dayHash, into: &record)
            }
            if unsaved.syncState, let sync = Self.readSyncState(at: syncStateURL(id)), sync.baseHash == dayHash {
                Self.applySyncState(sync, into: &record)
            }
            merged = record
        }
        mergeEventsAndErases(listing, effectiveUnsaved, into: &merged, id)
        // Asked again and on disk, with nothing else new: the journal has nothing left to say (no write of the day
        // follows to remove it), so later launches don't ask again.
        if unsaved.asks, merged == current, !unasked.contains(id) { try? FileManager.default.removeItem(at: journalURL(id)) }
        // Stale overlays left behind by a crash right after atomic `day.json` compaction: remove them so later launches skip them.
        if merged == current, current != nil {
            if unsaved.transcripts { try? FileManager.default.removeItem(at: transcriptsURL(id)) }
            if unsaved.syncState { try? FileManager.default.removeItem(at: syncStateURL(id)) }
        }
        return (merged, merged != current)
    }

    /// What `day.json` may not hold: what the journal names (written after it, whatever the dates), and any file dated
    /// after it or a little before (in case a crash of the whole system lost a journal line).
    private func unsavedChanges(_ listing: Listing, _ id: UUID) -> Unsaved {
        var unsaved = listing.hasJournal ? readJournal(id) : Unsaved()
        unsaved.syncState = listing.hasSyncState
        unsaved.transcripts = listing.hasTranscripts
        guard let since = listing.dayWrittenAt?.addingTimeInterval(-Self.clockSlack) else { return unsaved }
        let dated = listing.written(since: since)
        unsaved.seqs.formUnion(dated.seqs)
        unsaved.events = unsaved.events || dated.events
        unsaved.erases = unsaved.erases || dated.erases
        return unsaved
    }

    private func dayIDs() -> [UUID] {
        let folders = (try? FileManager.default.contentsOfDirectory(at: root, includingPropertiesForKeys: nil)) ?? []
        var ids = Set(cache.keys)
        for folder in folders {
            guard let id = UUID(uuidString: folder.lastPathComponent),
                  FileManager.default.fileExists(atPath: folder.appendingPathComponent(Self.dayFile).path) else { continue }
            ids.insert(id)
        }
        var out: [UUID] = []
        for id in ids where !forgetIfDeleted(id) { out.append(id) }
        return out.sorted { $0.uuidString < $1.uuidString }
    }

    // MARK: Writing, deletion, the cache

    /// The day differs from its `day.json` (kept in `cache` until written): written with the coalesced write
    /// `writeDelay` on, or, for an arrival only (`soon` false), with whichever write comes first, at the latest
    /// `arrivalWriteDelay` on.
    private func markDirty(_ id: UUID, soon: Bool = true) {
        dirty.insert(id)
        if soon {
            structuralDirty.insert(id)
            overlayPending.remove(id)
            guard !writeScheduled else { return }
            writeScheduled = true
            queue.asyncAfter(deadline: .now() + writeDelay) { [weak self] in
                guard let self else { return }
                self.writeScheduled = false
                self.writeDirty()
            }
        } else {
            guard !writeScheduled, !arrivalWriteScheduled else { return }
            arrivalWriteScheduled = true
            queue.asyncAfter(deadline: .now() + arrivalWriteDelay) { [weak self] in
                guard let self else { return }
                self.arrivalWriteScheduled = false
                self.writeDirty()
            }
        }
    }

    private func markCompactionNeeded(_ id: UUID) {
        guard !writeScheduled, !arrivalWriteScheduled else { return }
        arrivalWriteScheduled = true
        queue.asyncAfter(deadline: .now() + arrivalWriteDelay) { [weak self] in
            guard let self else { return }
            self.arrivalWriteScheduled = false
            self.writeDirty()
        }
    }

    private func scheduleSyncWrite() {
        guard !syncWriteScheduled else { return }
        syncWriteScheduled = true
        queue.asyncAfter(deadline: .now() + writeDelay) { [weak self] in
            guard let self else { return }
            self.syncWriteScheduled = false
            for id in self.syncDirty.sorted(by: { $0.uuidString < $1.uuidString }) {
                _ = self.writeSyncStateIfPossible(id)
            }
        }
    }

    /// Writes `sync-state.json` (~1–2 KB) when `day.json` exists and only hot overlays are pending; otherwise falls
    /// back to compacting `day.json` so structural edits or the day's first write are durable.
    @discardableResult private func writeSyncStateIfPossible(_ id: UUID) -> Bool {
        guard !forgetIfDeleted(id) else { return false }
        guard dirty.contains(id) || syncDirty.contains(id) else { return true }
        guard let baseHash = dayHashes[id], !structuralDirty.contains(id), overlayPending.contains(id) else {
            return write(id)
        }
        guard syncDirty.contains(id) else { return true }
        guard let record = cache[id] else {
            syncDirty.remove(id)
            return false
        }
        let state = Self.makeSyncState(from: record, baseHash: baseHash)
        do {
            let data = try Self.dayEncoder().encode(state)
            try makeFolder(id)
            try data.write(to: syncStateURL(id), options: Self.writing)
        } catch {
            return false
        }
        syncDirty.remove(id)
        markCompactionNeeded(id)
        return !removeIfDeleted(id)
    }

    private func writeDirty() {
        for id in dirty.sorted(by: { $0.uuidString < $1.uuidString }) { write(id) }
        trimCache()
    }

    /// Writes the day's `day.json` if it changed since its last write. True when it is on disk as the store holds it;
    /// false when the write failed (it stays dirty for the next change or flush; the sidecars and events still hold
    /// everything acknowledged) or the day was deleted.
    @discardableResult private func write(_ id: UUID) -> Bool {
        guard !forgetIfDeleted(id) else { return false }
        guard dirty.contains(id) else { return true }
        guard let record = purgeLeftoverAudio(id) else {
            dirty.remove(id)
            return false
        }
        let writtenHash: UInt64
        let writeStart = Date()
        var writtenBytes = 0
        do {
            let data = try Self.dayEncoder().encode(record)
            writtenBytes = data.count
            try makeFolder(id)
            try data.write(to: dayURL(id), options: Self.writing)
            writtenHash = Self.fnv1a64(data)
        } catch {
            let writeEnd = Date()
            let durationMS = writeEnd.timeIntervalSince(writeStart) * 1000
            if durationMS >= SDKTelemetry.slowOperationFloorMS {
                SDKTelemetry.recordSlowOperation(
                    op: "storage.write",
                    start: writeStart,
                    end: writeEnd,
                    words: ["chunks_bucket": SDKOperations.bucket(record.chunks.count, SDKOperations.rowEdges)],
                    numbers: ["duration_ms": durationMS, "bytes": Double(writtenBytes)],
                    flags: ["ok": false],
                    failed: true
                )
            }
            return false
        }
        dayHashes[id] = writtenHash
        let writeEnd = Date()
        let durationMS = writeEnd.timeIntervalSince(writeStart) * 1000
        if durationMS >= SDKTelemetry.slowOperationFloorMS {
            SDKTelemetry.recordSlowOperation(
                op: "storage.write",
                start: writeStart,
                end: writeEnd,
                words: ["chunks_bucket": SDKOperations.bucket(record.chunks.count, SDKOperations.rowEdges)],
                numbers: ["duration_ms": durationMS, "bytes": Double(writtenBytes)],
                flags: ["ok": true]
            )
        }
        dirty.remove(id)
        syncDirty.remove(id)
        overlayPending.remove(id)
        structuralDirty.remove(id)
        // `day.json` now holds every line of the journal and every hot overlay: the record in `cache` took in everything
        // this process wrote, and what an earlier run left was merged in when the day was first read (`reconcile`).
        // Removing overlays only AFTER `day.json` succeeds ensures zero data loss on crash; `baseHash` guards a crash
        // in the narrow window before removal finishes.
        try? FileManager.default.removeItem(at: journalURL(id))
        try? FileManager.default.removeItem(at: transcriptsURL(id))
        try? FileManager.default.removeItem(at: syncStateURL(id))
        if unasked.contains(id) {
            if requestsSaved { unasked.remove(id) } else { try? note(Self.asksEntry, in: id) }
        }
        return !removeIfDeleted(id)
    }

    /// The cached day after deleting the audio its erased or lost chunks still have on disk (a deletion that failed
    /// earlier); what can't go stays noted for the next write.
    private func purgeLeftoverAudio(_ id: UUID) -> RecordingDayRecord? {
        guard var record = cache[id] else { return nil }
        for chunk in record.chunks.values where chunk.isErasedOrLost && chunk.hasAudio {
            if (try? deleteAudioFile(id, seq: chunk.seq)) != nil { record.chunks[chunk.seq]?.hasAudio = false }
        }
        cache[id] = record
        return record
    }

    /// `day.json`'s coders: a time that is not a number (a transcriber's bad value) is written as text rather than
    /// failing every later write of the day.
    private static let sharedDayEncoder: JSONEncoder = {
        let encoder = JSONEncoder()
        encoder.nonConformingFloatEncodingStrategy = .convertToString(positiveInfinity: "+Infinity", negativeInfinity: "-Infinity", nan: "NaN")
        return encoder
    }()

    private static let sharedDayDecoder: JSONDecoder = {
        let decoder = JSONDecoder()
        decoder.nonConformingFloatDecodingStrategy = .convertFromString(positiveInfinity: "+Infinity", negativeInfinity: "-Infinity", nan: "NaN")
        return decoder
    }()

    private static func dayEncoder() -> JSONEncoder { sharedDayEncoder }

    private static func dayDecoder() -> JSONDecoder { sharedDayDecoder }

    /// The day was deleted: forget it here (the library removes its folder).
    private func forgetIfDeleted(_ id: UUID) -> Bool {
        guard isDeleted(id) else { return false }
        forget(id)
        return true
    }

    /// The day was deleted while this queue wrote into its folder: remove what was written.
    private func removeIfDeleted(_ id: UUID) -> Bool {
        guard isDeleted(id) else { return false }
        try? FileManager.default.removeItem(at: folder(id))
        forget(id)
        return true
    }

    private func forget(_ id: UUID) {
        cache[id] = nil
        lastUse[id] = nil
        dirty.remove(id)
        syncDirty.remove(id)
        overlayPending.remove(id)
        structuralDirty.remove(id)
        dayHashes[id] = nil
    }

    // MARK: Hot overlay helpers (`sync-state.json` & `transcripts.jsonl`)

    private nonisolated struct HotDelta {
        var syncChanged: Bool
        var transcriptChunks: [RecordingDayTranscriptDelta.Chunk]
    }

    private static func hotDelta(from old: RecordingDayRecord, to new: RecordingDayRecord, baseHash: UInt64) -> HotDelta? {
        _ = baseHash
        guard old.chunks.count == new.chunks.count else { return nil }
        var projected = old
        var syncChanged = false
        if old.parts != new.parts { projected.parts = new.parts; syncChanged = true }
        if old.problem != new.problem { projected.problem = new.problem; syncChanged = true }
        if old.unsupportedUntilHello != new.unsupportedUntilHello {
            projected.unsupportedUntilHello = new.unsupportedUntilHello
            syncChanged = true
        }
        var transcriptChunks: [RecordingDayTranscriptDelta.Chunk] = []
        for (seq, newChunk) in new.chunks {
            guard var oldChunk = projected.chunks[seq] else { return nil }
            if oldChunk == newChunk { continue }
            if oldChunk.audioUploadedParts != newChunk.audioUploadedParts || oldChunk.wholeAudioHubID != newChunk.wholeAudioHubID {
                oldChunk.wholeAudioHubID = newChunk.wholeAudioHubID
                oldChunk.audioUploadedParts = newChunk.audioUploadedParts
                syncChanged = true
            }
            let transcriptDiffers = oldChunk.state != newChunk.state
                || oldChunk.attempts != newChunk.attempts
                || oldChunk.sentences != newChunk.sentences
                || oldChunk.positions != newChunk.positions
            if transcriptDiffers {
                oldChunk.state = newChunk.state
                oldChunk.attempts = newChunk.attempts
                oldChunk.sentences = newChunk.sentences
                oldChunk.positions = newChunk.positions
                transcriptChunks.append(.init(
                    seq: seq, state: newChunk.state, attempts: newChunk.attempts,
                    sentences: newChunk.sentences, positions: newChunk.positions
                ))
            }
            if oldChunk != newChunk { return nil }
            projected.chunks[seq] = oldChunk
        }
        guard projected == new else { return nil }
        transcriptChunks.sort { $0.seq < $1.seq }
        return HotDelta(syncChanged: syncChanged, transcriptChunks: transcriptChunks)
    }

    private static func makeSyncState(from record: RecordingDayRecord, baseHash: UInt64) -> RecordingDaySyncOverlay {
        var uploaded: [Int: [Int]] = [:]
        var whole: [Int: UUID] = [:]
        for (seq, chunk) in record.chunks {
            if let parts = chunk.audioUploadedParts { uploaded[seq] = parts }
            if let id = chunk.wholeAudioHubID { whole[seq] = id }
        }
        return RecordingDaySyncOverlay(
            baseHash: baseHash,
            parts: record.parts,
            problem: record.problem,
            unsupportedUntilHello: record.unsupportedUntilHello,
            audioUploadedParts: uploaded, wholeAudioHubIDs: whole.isEmpty ? nil : whole
        )
    }

    private static func readSyncState(at url: URL) -> RecordingDaySyncOverlay? {
        guard let data = try? Data(contentsOf: url) else { return nil }
        return try? Self.dayDecoder().decode(RecordingDaySyncOverlay.self, from: data)
    }

    private static func readTranscriptDeltas(at url: URL) -> [RecordingDayTranscriptDelta] {
        guard let data = try? Data(contentsOf: url) else { return [] }
        let decoder = Self.dayDecoder()
        return data.split(separator: UInt8(ascii: "\n")).compactMap { line in
            try? decoder.decode(RecordingDayTranscriptDelta.self, from: Data(line))
        }
    }

    private static func applyTranscriptDeltas(_ deltas: [RecordingDayTranscriptDelta], baseHash: UInt64, into record: inout RecordingDayRecord) {
        let settled = record
        for delta in deltas where delta.baseHash == baseHash {
            for c in delta.chunks {
                guard var chunk = record.chunks[c.seq], !chunk.isErasedOrLost else { continue }
                chunk.state = c.state
                chunk.attempts = c.attempts
                chunk.sentences = c.sentences
                chunk.positions = c.positions
                record.chunks[c.seq] = chunk
            }
        }
        record.keepSettled(from: settled)
    }

    private static func applySyncState(_ state: RecordingDaySyncOverlay, into record: inout RecordingDayRecord) {
        struct PartKey: Hashable {
            let hubID: UUID
            let part: Int
        }
        let settled = record
        let existingRepair = Dictionary(
            record.parts.map { (PartKey(hubID: $0.hubID, part: $0.part), $0.needsRepair) },
            uniquingKeysWith: { $0 || $1 }
        )
        // Defense-in-depth: never clear an already-true `needsRepair` flag when applying a sync overlay.
        record.parts = state.parts.map { part in
            var merged = part
            if existingRepair[PartKey(hubID: part.hubID, part: part.part)] == true {
                merged.needsRepair = true
            }
            return merged
        }
        record.problem = state.problem
        record.unsupportedUntilHello = state.unsupportedUntilHello
        for seq in Array(record.chunks.keys) {
            let parts = state.audioUploadedParts[seq]
            if let whole = state.wholeAudioHubIDs?[seq], parts != nil {
                record.chunks[seq]?.wholeAudioHubID = whole
            } else if parts == nil {
                record.chunks[seq]?.wholeAudioHubID = nil
            }
            if record.chunks[seq]?.audioUploadedParts != parts {
                record.chunks[seq]?.audioUploadedParts = parts
            }
        }
        record.keepSettled(from: settled)
    }

    private static func fnv1a64(_ data: Data) -> UInt64 {
        var hash: UInt64 = 0xcbf29ce484222325
        for byte in data {
            hash ^= UInt64(byte)
            hash &*= 0x100000001b3
        }
        return hash
    }

    private func touch(_ id: UUID) {
        uses += 1
        lastUse[id] = uses
    }

    /// Drops the least recently used days that are on disk as they are. Days whose arrivals wait for their write
    /// (`markDirty`) are written first when there are more of them than the limit (a backlog of several days), so no
    /// more than `cacheLimit` stay decoded for long.
    private func trimCache() {
        guard cache.count > Self.cacheLimit else { return }
        let clean = cache.keys.filter { !dirty.contains($0) }.sorted { (lastUse[$0] ?? 0) < (lastUse[$1] ?? 0) }
        for id in clean.prefix(cache.count - Self.cacheLimit) {
            cache[id] = nil
            lastUse[id] = nil
        }
        guard cache.count > Self.cacheLimit else { return }
        let waiting = cache.keys.sorted { (lastUse[$0] ?? 0) < (lastUse[$1] ?? 0) }
        for id in waiting.prefix(cache.count - Self.cacheLimit) where write(id) {
            cache[id] = nil
            lastUse[id] = nil
        }
    }
}
