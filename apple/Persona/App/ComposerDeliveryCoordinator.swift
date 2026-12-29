import Foundation
import Observation
import PersonaKit
import PersonaWire
import SwiftUI
import UIKit

/// Composer drafts, contexts, comments, attachments, queued-message operations, send/outbox delivery, and seen-mark
/// tracking extracted from `AppModel`.
@MainActor @Observable
final class ComposerDeliveryCoordinator {
    /// Images handed to a chat's composer from elsewhere (an image edited in the viewer); the composer takes them.
    var composerInbox: [SessionKey: [UIImage]] = [:]
    /// Page excerpts picked as context for a chat's next message (`<persona-context>`).
    /// Kept across launches with the text (#4578): a quote is the larger part of a reply.
    var composerContexts: [SessionKey: [ContextRef]] = [:] {
        didSet {
            guard !mergingBootDrafts else { return }
            if !bootDraftsLoaded { bootContextsTouched.formUnion(composerContexts.keys); bootContextsTouched.formUnion(oldValue.keys) }
            onContextsDidChange?()
        }
    }
    /// Comments waiting to lead a chat's next message as `> ` blocks (code, a page's element, picked words;
    /// `MessageComments`, #151), kept across launches as the quotes are.
    var composerComments: [SessionKey: [MessageComment]] = [:] {
        didSet {
            guard !mergingBootDrafts else { return }
            if !bootDraftsLoaded { bootCommentsTouched.formUnion(composerComments.keys); bootCommentsTouched.formUnion(oldValue.keys) }
            onCommentsDidChange?()
        }
    }
    /// The chats with something unsent (text or quotes): the Agents rows' Draft (#4578). Apart from `drafts`, which
    /// changes on every key: this changes only when a chat gains or loses a draft, so the rows do not draw again as
    /// one is typed.
    var draftMarks: Set<SessionKey> = []
    /// A chat asked for its composer's keyboard (a message just quoted, #1058); the composer takes it and clears it.
    var composerFocus: SessionKey?
    /// A send the computer refused because its input box holds a draft (SendSafety.swift).
    var sendRefusal: SendRefusal?
    /// Conversations with a `POST …/relays/deliver` request currently in flight (per-conversation double-submit guard).
    var deliveringRelays: Set<SessionKey> = []
    /// Session waiting for owner confirmation to stop running background tasks and send queued messages now (409
    /// `reason == "background_tasks"`, aligned with Web `queue-send-now.ts`).
    var pendingBackgroundSendNow: SessionKey?
    /// Launcher chosen in an assistant chat for its next messages (model switch).
    var assistantLaunchers: [SessionKey: String] = [:]
    /// The model picked for the next message here, with assistantLaunchers (nil: the launcher's default).
    var assistantModels: [SessionKey: String] = [:]
    /// Bumped whenever local seen marks change so paged Unread counts update immediately (#13524).
    var seenRevision: UInt64 = 0
    /// The open agent that was Unread or Just finished: the Agents list keeps it in that section until
    /// its chat is left (`AgentListOrder.held`, #2213).
    var heldInList: SessionKey?
    var heldJustFinished = false
    /// The rows the Agents list showed as Unread or Just finished during this visit and seen since (#12514).
    var seenThisVisit: [SessionKey: AgentListOrder.Held] = [:]

    // MARK: Unobserved draft, attachment, delivery, and seen bookkeeping

    /// Unsent composer text per chat (also where an edited queued message lands); kept across launches.
    /// Backed by unobserved storage plus per-conversation `ComposerDraftState` cells so typing in one chat
    /// never triggers full-dictionary observation or full `draftMarks` scans (#32101).
    @ObservationIgnored var draftStorage: [SessionKey: String] = [:]
    @ObservationIgnored var draftCells: [SessionKey: ComposerDraftState] = [:]
    /// Keys written in memory before the async boot draft read lands, so disk state never overwrites early typing.
    @ObservationIgnored var bootDraftsLoaded = false
    @ObservationIgnored var pendingBootDraftsSave = false
    @ObservationIgnored var pendingBootContextsSave = false
    @ObservationIgnored var pendingBootCommentsSave = false
    @ObservationIgnored var mergingBootDrafts = false
    @ObservationIgnored var bootResetAllDrafts = false
    @ObservationIgnored var bootDraftsTouched: Set<SessionKey> = []
    @ObservationIgnored var bootContextsTouched: Set<SessionKey> = []
    @ObservationIgnored var bootCommentsTouched: Set<SessionKey> = []
    @ObservationIgnored var bootClearedGroups: Set<String> = []
    /// What each chat's composer holds besides its text (#2626): photos, videos and file uploads, in memory.
    @ObservationIgnored var heldAttachments: [SessionKey: ComposerAttachments] = [:]
    /// The new conversation's composer per hub group and page.
    @ObservationIgnored var starterDrafts: [String: StarterDraft] = [:]
    /// Health's checkup reports on their way up, per hub group (#2836).
    @ObservationIgnored var healthReports: [String: FileUploads] = [:]
    @ObservationIgnored let draftWriter = Debouncer()
    @ObservationIgnored let contextWriter = Debouncer()
    @ObservationIgnored let commentWriter = Debouncer()
    /// Keep the operation through a lost reply, including when the caller supplied the ID.
    @ObservationIgnored var directSendRetries: [AppModel.DirectSendRetryKey: AppModel.DirectSend] = [:]
    /// Agents marked seen that the hub has not taken yet (#1588): shown seen, sent again until it has.
    @ObservationIgnored var seenOutbox = SeenOutbox()
    @ObservationIgnored var seenCheckScheduled = false
    /// The rows the list showed as Unread or Just finished during this visit that are still unseen.
    @ObservationIgnored var shownThisVisit: [SessionKey: AgentListOrder.Held] = [:]
    /// Mark All as Seen lets these rows go.
    @ObservationIgnored var batchSeenPending: Set<SessionKey> = []

    /// Wired by `AppModel` to persist & update marks when `composerContexts` / `composerComments` mutate.
    @ObservationIgnored var onContextsDidChange: (() -> Void)?
    @ObservationIgnored var onCommentsDidChange: (() -> Void)?

    #if DEBUG
    @ObservationIgnored var fullDraftMarkScans = 0
    @ObservationIgnored var onBootDraftsDiskReadForTests: (@Sendable (Bool) -> Void)?
    #endif

    // MARK: Boot draft loading & flush

    /// Loads persisted drafts, contexts, and comments once off the main thread on production boot, merging into any
    /// early edits/clears/group removals made before disk I/O finishes without overwriting untouched disk entries.
    func loadComposerDraftsAsync(in model: AppModel) {
        guard !bootDraftsLoaded else { return }
        let folder = model.stateFolder
        #if DEBUG
        let onDiskRead = onBootDraftsDiskReadForTests
        #endif
        CacheWrites.enqueue { [weak self, weak model] in
            #if DEBUG
            onDiskRead?(Thread.isMainThread)
            #endif
            let drafts = AppModel.savedDrafts(in: folder)
            let contexts = AppModel.savedContexts(in: folder)
            let comments = AppModel.savedComments(in: folder)
            Task { @MainActor [weak self, weak model] in
                guard let self, let model else { return }
                self.applyLoadedComposerDrafts(drafts: drafts, contexts: contexts, comments: comments, in: model)
            }
        }
    }

    /// Snapshots early in-memory composer edits/tombstones on `@MainActor` and performs the disk read, merge,
    /// and atomic write in-place on the serial `CacheWrites` queue (zero `@MainActor` disk I/O, FIFO-ordered with
    /// both `loadComposerDraftsAsync()` and subsequent debounced saves).
    func enqueueEarlyBootComposerFlush(in model: AppModel) {
        guard !bootDraftsLoaded, !bootResetAllDrafts else { return }
        let folder = model.stateFolder
        let needDrafts = pendingBootDraftsSave
        let needContexts = pendingBootContextsSave
        let needComments = pendingBootCommentsSave
        guard needDrafts || needContexts || needComments else { return }
        let earlyDrafts = draftStorage
        let earlyContexts = composerContexts
        let earlyComments = composerComments
        let touchedDrafts = bootDraftsTouched
        let touchedContexts = bootContextsTouched
        let touchedComments = bootCommentsTouched
        let clearedGroups = bootClearedGroups
        #if DEBUG
        let onDiskRead = onBootDraftsDiskReadForTests
        #endif
        CacheWrites.enqueue { [weak self, weak model] in
            #if DEBUG
            onDiskRead?(Thread.isMainThread)
            #endif
            let diskDrafts = AppModel.savedDrafts(in: folder)
            let diskContexts = AppModel.savedContexts(in: folder)
            let diskComments = AppModel.savedComments(in: folder)

            if needDrafts {
                var merged = earlyDrafts
                for (key, text) in diskDrafts
                where !clearedGroups.contains(key.group) && !touchedDrafts.contains(key) && merged[key] == nil && !text.isEmpty {
                    merged[key] = text
                }
                AppModel.saveDraftsNow(merged, in: folder)
            }
            if needContexts {
                var merged = earlyContexts
                for (key, refs) in diskContexts
                where !clearedGroups.contains(key.group) && !touchedContexts.contains(key) && merged[key] == nil && !refs.isEmpty {
                    merged[key] = refs
                }
                AppModel.saveContextsNow(merged, in: folder)
            }
            if needComments {
                var merged = earlyComments
                for (key, list) in diskComments
                where !clearedGroups.contains(key.group) && !touchedComments.contains(key) && merged[key] == nil && !list.isEmpty {
                    merged[key] = list
                }
                AppModel.saveCommentsNow(merged, in: folder)
            }

            Task { @MainActor [weak self, weak model] in
                guard let self, let model else { return }
                self.applyLoadedComposerDrafts(drafts: diskDrafts, contexts: diskContexts, comments: diskComments, in: model)
            }
        }
        CacheWrites.hurry()
    }

    func applyLoadedComposerDrafts(
        drafts: [SessionKey: String],
        contexts: [SessionKey: [ContextRef]],
        comments: [SessionKey: [MessageComment]],
        in model: AppModel
    ) {
        guard !bootDraftsLoaded, !bootResetAllDrafts else { return }
        let touchedDrafts = bootDraftsTouched
        let touchedContexts = bootContextsTouched
        let touchedComments = bootCommentsTouched
        let clearedGroups = bootClearedGroups
        let needDraftSave = pendingBootDraftsSave
        let needContextSave = pendingBootContextsSave
        let needCommentSave = pendingBootCommentsSave

        bootDraftsTouched.removeAll()
        bootContextsTouched.removeAll()
        bootCommentsTouched.removeAll()
        bootClearedGroups.removeAll()
        pendingBootDraftsSave = false
        pendingBootContextsSave = false
        pendingBootCommentsSave = false

        mergingBootDrafts = true
        var changed = false
        for (key, text) in drafts
        where !clearedGroups.contains(key.group) && !touchedDrafts.contains(key) && draftStorage[key] == nil && !text.isEmpty {
            draftStorage[key] = text
            draftCells[key]?.sync(text)
            changed = true
        }
        for (key, refs) in contexts
        where !clearedGroups.contains(key.group) && !touchedContexts.contains(key) && composerContexts[key] == nil && !refs.isEmpty {
            composerContexts[key] = refs
            changed = true
        }
        for (key, list) in comments
        where !clearedGroups.contains(key.group) && !touchedComments.contains(key) && composerComments[key] == nil && !list.isEmpty {
            composerComments[key] = list
            changed = true
        }
        mergingBootDrafts = false
        bootDraftsLoaded = true
        if changed { model.markDrafts() }

        if needDraftSave {
            model.saveDrafts()
            draftWriter.flush()
        }
        if needContextSave {
            model.saveContexts()
            contextWriter.flush()
        }
        if needCommentSave {
            model.saveComments()
            commentWriter.flush()
        }
    }

    // MARK: Drafts, contexts, comments, and attachments

    func setAllDrafts(_ newValue: [SessionKey: String], save: () -> Void, mark: () -> Void) {
        if !bootDraftsLoaded { bootDraftsTouched.formUnion(newValue.keys); bootDraftsTouched.formUnion(draftStorage.keys) }
        draftStorage = newValue
        for (key, cell) in draftCells {
            cell.sync(newValue[key] ?? "")
        }
        save()
        mark()
    }

    /// Per-conversation observable draft state; read by `Composer` boundary flags and editor leaves.
    func draftState(_ key: SessionKey) -> ComposerDraftState {
        if let cell = draftCells[key] { return cell }
        let cell = ComposerDraftState(draftStorage[key] ?? "")
        draftCells[key] = cell
        return cell
    }

    #if os(iOS)
    /// Only on replacement of the account in a still-named group. The ordinary editing path stays per key.
    func takePhoneInputs(in group: String, model: AppModel) -> PhoneChatResume.SavedInputs {
        if !bootDraftsLoaded {
            bootClearedGroups.insert(group)
            pendingBootDraftsSave = true
            pendingBootContextsSave = true
            pendingBootCommentsSave = true
        }
        let leaving = PhoneChatResume.SavedInputs(drafts: draftStorage.filter { $0.key.group == group },
                                                  contexts: composerContexts.filter { $0.key.group == group },
                                                  comments: composerComments.filter { $0.key.group == group })
        draftCells = draftCells.filter { $0.key.group != group }
        heldAttachments = heldAttachments.filter { $0.key.group != group }
        composerInbox = composerInbox.filter { $0.key.group != group }
        if !leaving.drafts.isEmpty { model.drafts = draftStorage.filter { $0.key.group != group } }
        if !leaving.contexts.isEmpty { composerContexts = composerContexts.filter { $0.key.group != group } }
        if !leaving.comments.isEmpty { composerComments = composerComments.filter { $0.key.group != group } }
        model.flushDraftCaches()
        return leaving
    }

    func restorePhoneInputs(_ saved: PhoneChatResume.SavedInputs, group: String, excluding edited: Set<SessionKey>, in model: AppModel) {
        func eligible(_ key: SessionKey) -> Bool {
            key.group == group && !edited.contains(key) && !model.isDeletedConversation(key) && !draftMarks.contains(key)
        }
        let text = saved.drafts.filter { eligible($0.key) }
        let refs = saved.contexts.filter { eligible($0.key) }
        let notes = saved.comments.filter { eligible($0.key) }
        if !text.isEmpty { model.drafts.merge(text) { current, _ in current } }
        if !refs.isEmpty { composerContexts.merge(refs) { current, _ in current } }
        if !notes.isEmpty { composerComments.merge(notes) { current, _ in current } }
    }
    #endif

    /// Hot-path single-key draft mutation: syncs only `key`'s cell, updates `draftMarks` in O(1),
    /// and coalesces disk persistence without scanning all drafts (#32101).
    func setDraft(_ text: String, for key: SessionKey, in model: AppModel) {
        if !bootDraftsLoaded {
            bootDraftsTouched.insert(key)
            pendingBootDraftsSave = true
        }
        #if os(iOS)
        model.phoneChats.noteTyping(in: key)
        #endif
        let existing = draftStorage[key]
        if text.isEmpty {
            guard existing != nil else { return }
            draftStorage.removeValue(forKey: key)
        } else {
            guard existing != text else { return }
            draftStorage[key] = text
        }
        draftCells[key]?.sync(text)
        model.updateDraftMark(for: key)
        model.saveDrafts()
    }

    /// Updates composer contexts while recording explicit clears even before async boot draft load completes.
    func setComposerContexts(_ refs: [ContextRef], for key: SessionKey) {
        if !bootDraftsLoaded {
            bootContextsTouched.insert(key)
            pendingBootContextsSave = true
        }
        composerContexts[key] = refs.isEmpty ? nil : refs
    }

    /// Updates composer comments while recording explicit clears even before async boot draft load completes.
    func setComposerComments(_ comments: [MessageComment], for key: SessionKey) {
        if !bootDraftsLoaded {
            bootCommentsTouched.insert(key)
            pendingBootCommentsSave = true
        }
        composerComments[key] = comments.isEmpty ? nil : comments
    }

    /// Clears all persisted composer state immediately (e.g. `-openDraftsFresh`), superseding any pending async boot load.
    func clearAllComposerDrafts(in model: AppModel) {
        bootResetAllDrafts = true
        bootDraftsLoaded = true
        bootDraftsTouched.removeAll()
        bootContextsTouched.removeAll()
        bootCommentsTouched.removeAll()
        bootClearedGroups.removeAll()
        pendingBootDraftsSave = false
        pendingBootContextsSave = false
        pendingBootCommentsSave = false
        model.drafts = [:]
        composerContexts = [:]
        composerComments = [:]
    }

    /// A child's unsent text belongs to the parent page. A parent that already has a draft keeps it.
    func moveDraft(from: SessionKey, to: SessionKey, in model: AppModel) {
        let text = draftStorage[from] ?? ""
        guard !text.isEmpty, (draftStorage[to] ?? "").isEmpty else { return }
        setDraft(text, for: to, in: model)
        setDraft("", for: from, in: model)
    }

    /// The chat's composer's photos, videos and file uploads, made the first time it asks.
    func composerAttachments(_ key: SessionKey) -> ComposerAttachments {
        if let held = heldAttachments[key] { return held }
        let held = ComposerAttachments()
        heldAttachments[key] = held
        return held
    }

    func starterDraft(_ page: String, in model: AppModel) -> StarterDraft {
        #if os(iOS)
        if model.usesPhoneChats, let scope = model.phoneChats.scope, page.isEmpty {
            return model.phoneChats.starter(in: scope, folder: model.stateFolder)
        }
        #endif
        let scope = page.isEmpty ? model.assistantManagerID.map { "assistant:" + $0 } ?? page : page
        let key = model.hubGroup + "/" + scope
        if let draft = starterDrafts[key] { return draft }
        let draft = StarterDraft()
        starterDrafts[key] = draft
        return draft
    }

    func healthReportUploads(for group: String) -> FileUploads {
        if let held = healthReports[group] { return held }
        let held = FileUploads()
        healthReports[group] = held
        return held
    }

    // MARK: Queued message operations

    /// Snapshot fields required by the runtime's queue edit guard: Codex always binds `expected_queue`, and any session
    /// with `queued_unconfirmed` entries binds both `expected_queue` and `expected_unconfirmed` (#31848, #32222).
    nonisolated static func queueEditGuard(for session: Session, ownQueue: [String]) -> (expectedQueue: [String]?, expectedUnconfirmed: [Int]?) {
        let unconfirmed = session.unconfirmedQueuedIndexes
        let expectedUnconfirmed = unconfirmed.isEmpty ? nil : unconfirmed
        let expectedQueue = (session.isCodex || expectedUnconfirmed != nil) ? ownQueue : nil
        return (expectedQueue, expectedUnconfirmed)
    }

    /// Edit or delete one queued message: everything is pulled back out of claude and the others re-queued.
    func editQueued(_ key: SessionKey, index: Int, delete: Bool, in model: AppModel) async {
        guard allowSend(key, in: model), let api = model.api(key.group), let session = model.session(key), let queue = session.queued,
              queue.indices.contains(index), index < session.ownQueuedCount else { return }
        let ownQueue = Array(queue.prefix(session.ownQueuedCount))
        let guardSnapshot = Self.queueEditGuard(for: session, ownQueue: ownQueue)
        do {
            let response = try await api.editQueue(
                key,
                keep: queue.indices.filter { $0 < session.ownQueuedCount && $0 != index },
                expectedQueue: guardSnapshot.expectedQueue,
                expectedUnconfirmed: guardSnapshot.expectedUnconfirmed
            )
            let pulled = response.queue
            let taken = pulled.indices.contains(index) ? pulled[index] : nil
            let local = taken.flatMap { t in model.chat(key).pending.first { $0.state == .sent && PendingMessage.same(t, $0.text) } }?.images ?? []
            let sent = response.images.flatMap { images in images.indices.contains(index) ? images[index] : nil } ?? local
            if let taken, model.chat(key).pulledBack(taken) { model.saveOutbox() }
            var outcome = (left: 0, unpreviewable: 0)
            if !delete, let taken {
                outcome = await restoreQueued(key, QueuedDraft(taken, photoCount: sent.count), sent: sent,
                                              preservePayloads: response.images != nil, in: model)
            }
            Haptics.success()
            if outcome.unpreviewable > 0 {
                model.toast = Toast(String(localized: "Moved back to the input box. \(outcome.unpreviewable) photos could not be previewed; their original data is kept."), style: .info)
            } else {
                model.toast = outcome.left > 0
                    ? Toast(String(localized: "Moved back to the input box. \(outcome.left) attachments couldn't be put back and stay in the message as text."), style: .info)
                    : Toast(delete ? String(localized: "Removed from the queue") : String(localized: "Moved back to the input box. Edit it and send again."), style: .success)
            }
        } catch {
            model.show(error)
        }
    }

    /// A queued message taken back to edit (#3022).
    func restoreQueued(_ key: SessionKey, _ draft: QueuedDraft, sent: [ImagePayload],
                       preservePayloads: Bool, in model: AppModel) async -> (left: Int, unpreviewable: Int) {
        let held = composerAttachments(key)
        var photos: [(path: String?, photo: (UIImage, ImagePayload))] = []
        var left: [String] = []
        var copies: [(UIImage, ImagePayload)] = []
        var unpreviewable = 0
        for payload in sent {
            if let photo = await Self.composerPhoto(payload) {
                copies.append(photo)
            } else if preservePayloads {
                copies.append((UIImage(), payload))
                unpreviewable += 1
            }
        }
        if copies.count >= draft.imagePaths.count {
            photos = copies.enumerated().map { (draft.imagePaths.indices.contains($0.offset) ? draft.imagePaths[$0.offset] : nil, $0.element) }
        } else {
            for path in draft.imagePaths {
                if let photo = await machinePhoto(key, path, in: model) { photos.append((path, photo)) } else { left.append(path) }
            }
        }
        let room = model.imageLimits(key).roomLeft(holding: held.images.count)
        let overflow = photos.dropFirst(room)
        left += overflow.compactMap(\.path)
        held.images += photos.prefix(room).map(\.photo)
        held.images += overflow.filter { $0.path == nil }.map(\.photo)
        left += held.videos.restore(draft.files.filter(\.playable)).map(\.xml)
        left += held.files.restore(draft.files.filter { !$0.playable }).map(\.xml)
        if !draft.contexts.isEmpty { composerContexts[key] = (composerContexts[key] ?? []) + draft.contexts }
        let words = ([draft.text] + left).filter { !$0.isEmpty }.joined(separator: "\n")
        if !words.isEmpty {
            let current = draftStorage[key] ?? ""
            model.drafts[key] = current.isEmpty ? words : current + "\n" + words
        }
        return (left.count, unpreviewable)
    }

    /// A photo as the composer holds it, from the bytes a message carried: decoded off the main actor (P8).
    static func composerPhoto(_ payload: ImagePayload) async -> (UIImage, ImagePayload)? {
        let side = MessagePhotos.maxSide
        let image = await Task.detached(priority: .userInitiated) {
            Data(base64Encoded: payload.data).flatMap { LarkMedia.decode($0, maxPixel: side) }
        }.value
        return image.map { ($0, payload) }
    }

    /// A photo a message carried, read back from the conversation's machine.
    func machinePhoto(_ key: SessionKey, _ path: String, in model: AppModel) async -> (UIImage, ImagePayload)? {
        guard let api = model.api(key.group), let file = try? await api.file(machine: key.machineID, path: path, cwd: nil) else { return nil }
        let mime = file.mime ?? "image/jpeg"
        if let data = file.data, let photo = await Self.composerPhoto(ImagePayload(mime: mime, data: data)) { return photo }
        guard let bytes = try? await api.fileBytes(machine: key.machineID, path: path, cwd: nil) else { return nil }
        return await Self.composerPhoto(ImagePayload(mime: mime, data: bytes.base64EncodedString()))
    }

    /// Moves a queued message one place up or down (#6088): the queue is pulled back and re-queued in the new order.
    func moveQueued(_ key: SessionKey, index: Int, by step: Int, in model: AppModel) async {
        guard allowSend(key, in: model), let api = model.api(key.group), let session = model.session(key), let queue = session.queued,
              let keep = QueueOrder.moved(count: session.ownQueuedCount, index: index, by: step) else { return }
        let ownQueue = Array(queue.prefix(session.ownQueuedCount))
        let guardSnapshot = Self.queueEditGuard(for: session, ownQueue: ownQueue)
        do {
            _ = try await api.editQueue(
                key,
                keep: keep,
                expectedQueue: guardSnapshot.expectedQueue,
                expectedUnconfirmed: guardSnapshot.expectedUnconfirmed
            )
            Haptics.tap()
        } catch {
            model.show(error)
        }
    }

    /// Whether the owner can promote kept quiet or deferred relays in `key` to delivery right now.
    func canDeliverQueuedRelays(_ key: SessionKey, in model: AppModel) -> Bool {
        guard !model.isDemo, model.isLive(key.group), let session = model.session(key) else { return false }
        return Self.canDeliverQueuedRelays(session: session, compactionInFlight: model.compactionRequests[key] != nil)
    }

    nonisolated static func canDeliverQueuedRelays(session: Session, compactionInFlight: Bool = false) -> Bool {
        guard session.assistant,
              session.canSend,
              session.archived != true,
              session.deleted != true,
              session.guest != true,
              session.origin != "aside",
              session.compaction?.state != .running,
              !compactionInFlight,
              let queued = session.queued,
              session.ownQueuedCount < queued.count else { return false }
        return queued.dropFirst(session.ownQueuedCount).contains { QueuedRelay($0)?.noWake == true }
    }

    /// Promotes kept quiet or deferred relays in an assistant conversation to delivery without manufacturing an owner message.
    func deliverQueuedRelays(_ key: SessionKey, in model: AppModel) async {
        guard !deliveringRelays.contains(key), canDeliverQueuedRelays(key, in: model), let api = model.api(key.group) else { return }
        let startedGeneration = model.visibleSessionGeneration
        let startedVisible = model.visibleSession
        deliveringRelays.insert(key)
        defer { deliveringRelays.remove(key) }
        let isSameConversation = { [weak model] () -> Bool in
            guard let model else { return false }
            return model.visibleSession == key
                && model.visibleSessionGeneration == startedGeneration
                && startedVisible == key
        }
        do {
            let reply = try await api.deliverQueuedRelays(key.sessionID)
            guard isSameConversation() else { return }
            if reply.queuedCount > 0 {
                Haptics.success()
                model.toast = Toast(String(localized: "Queued \(reply.queuedCount) messages for delivery. [Queue Strip]"), style: .success)
            } else {
                model.toast = Toast(String(localized: "No messages were waiting for delivery. [Queue Strip]"), style: .info)
                await model.refreshSessionDetail(key, force: true)
            }
        } catch {
            guard isSameConversation() else { return }
            if (error as? APIError)?.code == DemoText.code {
                model.toast = Toast(DemoText.notSent)
                return
            }
            Haptics.error()
            model.toast = Toast(String(localized: "Couldn't queue messages for delivery. Try again. [Queue Strip]"), style: .error)
        }
    }

    /// Gives the agent its queued messages now instead of at its next tool boundary (#6088).
    func sendQueuedNow(_ key: SessionKey, stopBackground: Bool = false, in model: AppModel) async {
        guard allowSend(key, in: model), let api = model.api(key.group), model.session(key)?.hasSendableQueued == true else { return }
        do {
            try await api.sendQueuedNow(key, stopBackground: stopBackground)
            if pendingBackgroundSendNow == key { pendingBackgroundSendNow = nil }
            Haptics.success()
            model.toast = Toast(String(localized: "Sent to the agent now [Queue Strip]"), style: .success)
        } catch let err as APIError where err.status == 409 {
            let reason = err.fields["reason"] ?? err.fields["code"] ?? ""
            if reason == "background_tasks", !stopBackground {
                pendingBackgroundSendNow = key
                return
            }
            if reason == "nothing_queued" {
                await model.refresh()
                return
            }
            model.show(err)
        } catch {
            model.show(error)
        }
    }

    // MARK: Message sending & outbox delivery

    /// An older hub omits this setting. Never borrow a different hub's or manager's preference.
    func followUpPreference(for row: Session, in model: AppModel) -> Bool? {
        let settings = row.group == (model.hub?.group ?? "") ? model.assistantConfig : model.heldAssistant(row.group)
        guard !row.assistant || row.manager == nil || row.manager == settings?.manager else { return nil }
        return settings?.interjectBackground
    }

    /// Check live guards before the first dispatch. The hub binds even an omitted steer to the operation ID.
    func followUpSteer(_ key: SessionKey, text: String, choice: Bool? = nil, in model: AppModel) -> Bool? {
        guard let row = model.latest(key), row.canSend, text != "/clear", text != "/compact",
              let preference = followUpPreference(for: row, in: model) else { return nil }
        if row.state == .needsYou || row.status == .blocked || row.pendingInteractions > 0 ||
            row.pendingSwitch != nil || row.switching == true || row.bypassPending ||
            row.compaction?.state == .running || model.compactionRequests[key] != nil || model.sessionRegistry.hasLiveCompaction(key) ||
            row.undelivered?.contains(where: \.isBackgroundBlocked) == true ||
            !(model.interactionStore.interactionsBySession[key]?.isEmpty ?? true) {
            return false
        }
        guard row.state == .working, !row.backgroundWaiting, !row.backgroundWorking, row.ownQueuedCount == 0 else { return nil }
        if row.assistant {
            if row.guest == true || row.origin == "inbox" { return nil }
            if let launcher = assistantLaunchers[key], launcher != row.launcher { return nil }
            if let modelPick = assistantModels[key], modelPick != row.model && modelPick != row.requestedModel { return nil }
        }
        return choice ?? preference
    }

    /// Check at dispatch time too: capabilities can change while a menu or outbox bubble is on screen.
    func allowSend(_ key: SessionKey, forMessage: Bool = false, in model: AppModel) -> Bool {
        guard let s = model.session(key) else { return false }
        guard s.canSend, !s.isHealth || model.link(key.group)?.loadsHealth == true else {
            model.toast = Toast(s.sourceSubtitle ?? String(localized: "This session is view-only"), style: .error)
            return false
        }
        if forMessage, let away = model.offlineAgent(s), !away.canHold {
            model.toast = Toast(away.line, style: .error)
            return false
        }
        return true
    }

    @discardableResult
    func sendNow(_ key: SessionKey, text: String, images: [ImagePayload] = [], via: APIClient.MessageVia? = nil,
                 isOwnerComposer: Bool = false, in model: AppModel) -> Bool {
        guard allowSend(key, forMessage: true, in: model) else { return false }
        let limits = model.imageLimits(key)
        guard images.count <= limits.perMessage else {
            model.toast = Toast(String(localized: "Up to \(limits.perMessage) at a time"), style: .error)
            return false
        }
        var msg = PendingMessage(text: text, images: images)
        msg.dispatched = false
        msg.via = via
        if via == nil { msg.steer = followUpSteer(key, text: text, in: model) }
        if msg.steer == false || (msg.steer == nil && model.session(key)?.status.isActive == true) { msg.queuedMode = true }
        let store = model.chat(key)
        msg.requiredEffort = model.effortRequests[key] ?? model.latest(key)?.pendingEffort
            ?? store.pending.first(where: {
                $0.requiredEffort != nil && ($0.state == .waiting || $0.state == .sending)
            })?.requiredEffort
        if msg.requiredEffort != nil { msg.state = .waiting }
        #if canImport(PersonaAgentSwitch)
        _ = model.applySwitchPlan(to: &msg, key: key, isOwnerComposer: isOwnerComposer)
        #endif
        store.pending.append(msg)
        model.saveSent()
        Haptics.tap()
        if msg.state == .waiting { model.flushOutbox() } else { deliver(key, msg, in: model) }
        return true
    }

    func clearContext(_ key: SessionKey, in model: AppModel) async -> SessionKey? {
        guard let pane = model.session(key)?.paneID, await send(key, text: "/clear", in: model) else { return nil }
        for _ in 0..<40 {
            try? await Task.sleep(for: .milliseconds(500))
            if let s = model.sessionsByMachine[key.machineRef]?.first(where: { $0.paneID == pane && $0.sessionID != key.sessionID && $0.state.isLive }) {
                return s.key
            }
        }
        model.toast = Toast(String(localized: "Sent /clear. Open the new session from the list once it appears."), style: .info)
        return nil
    }

    func retry(_ key: SessionKey, _ msg: PendingMessage, clearDraft: String? = nil, in model: AppModel) {
        guard allowSend(key, forMessage: true, in: model) else { return }
        let store = model.chat(key)
        guard let i = store.pending.firstIndex(where: { $0.id == msg.id }) else { return }
        if store.pending[i].wordsSeen == true, store.pending[i].state == .waiting || store.pending[i].mayHaveArrived != true {
            store.pending[i].state = .waiting
            store.pending[i].stalledSince = nil
            model.flushOutbox()
            return
        }
        guard store.pending[i].mayHaveArrived == true else {
            let retryingEffort = store.pending[i].state == .failed && store.pending[i].requiredEffort != nil
            if retryingEffort {
                store.pending[i].requiredEffort = nil
                store.pending[i].failure = nil
                store.pending[i].stalledSince = nil
            }
            store.pending[i].state = .sending
            let refused = store.pending[i].refused == true
            if refused {
                store.pending[i].renewAfterRefusal()
                #if canImport(PersonaAgentSwitch)
                model.rebindSwitchIntentForRotatedID(&store.pending[i])
                #endif
            }
            let retryingSwitch = !refused && store.pending[i].switchDispatched != true && (store.pending[i].switchIntent != nil || store.pending[i].waitsForSwitch == true)
            if retryingSwitch {
                store.pending[i].switchIntent = nil
                store.pending[i].waitsForSwitch = nil
                store.pending[i].failure = nil
                store.pending[i].stalledSince = nil
                #if canImport(PersonaAgentSwitch)
                _ = model.applySwitchPlan(to: &store.pending[i], key: key, isOwnerComposer: store.pending[i].via == nil)
                #endif
            }
            if refused || retryingEffort || retryingSwitch { model.saveOutbox() }
            if store.pending[i].state == .waiting { model.flushOutbox() } else { deliver(key, store.pending[i], clearDraft: clearDraft, in: model) }
            return
        }
        model.chat(key).pending[i].state = .sending
        model.chat(key).beginSendFeedback(model.chat(key).pending[i])
        Task {
            let answer: String?
            do { answer = try await model.api(key.group)?.opRecord(msg.id) } catch {
                answer = nil
                model.show(error)
            }
            guard let j = model.chat(key).pending.firstIndex(where: { $0.id == msg.id }) else {
                model.settleSend(key, msg.id, .waiting)
                return
            }
            guard let state = answer else {
                model.settleSend(key, msg.id, .failed)
                return
            }
            if state == "done" {
                model.chat(key).pending[j].mayHaveArrived = nil
                model.agentSwitch.noteSendEchoed(key, id: msg.id)
                model.settleSend(key, msg.id, .sent)
                return
            }
            if state == "pending" {
                model.chat(key).pending[j].mayHaveArrived = nil
                deliver(key, model.chat(key).pending[j], clearDraft: clearDraft, in: model)
                return
            }
            model.agentSwitch.clearUncertainSending(key, id: msg.id)
            model.chat(key).pending[j].id = UUID()
            model.chat(key).pending[j].mayHaveArrived = nil
            model.chat(key).pending[j].wordsSeen = nil
            #if canImport(PersonaAgentSwitch)
            model.rebindSwitchIntentForRotatedID(&model.chat(key).pending[j])
            #endif
            model.saveOutbox()
            deliver(key, model.chat(key).pending[j], clearDraft: clearDraft, in: model)
        }
    }

    func discard(_ key: SessionKey, _ msg: PendingMessage, in model: AppModel) {
        let store = model.chat(key)
        guard let i = store.pending.firstIndex(where: { $0.id == msg.id }) else { return }
        guard store.pending[i].onlyHere else {
            model.toast = Toast(String(localized: "It's already being sent, so it can't be stopped."))
            return
        }
        let gone = store.pending.remove(at: i)
        model.agentSwitch.clearUncertainSending(key, id: gone.id)
        model.saveOutbox()
        model.toast = .messageDeleted { [weak model] in model?.undoDiscard(key, gone, at: i) }
    }

    func undoDiscard(_ key: SessionKey, _ msg: PendingMessage, at i: Int, in model: AppModel) {
        let store = model.chat(key)
        guard !store.pending.contains(where: { $0.id == msg.id }),
              !store.items.contains(where: { PendingMessage.tied($0, to: msg.id) == true }) else { return }
        store.pending.insert(msg, at: min(i, store.pending.count))
        model.saveSent()
        if msg.state == .waiting { model.flushOutbox() }
    }

    func deliver(_ key: SessionKey, _ msg: PendingMessage, clearDraft: String? = nil, in model: AppModel) {
        model.chat(key).beginSendFeedback(msg)
        Task {
            let socket = model.socket(key.group)
            let outcome: SendOutcome = (socket?.takesWrites == true || msg.editGroupID != nil)
                ? await model.sendPending(key, msg, clearDraft: clearDraft) : .waiting
            model.settleSend(key, msg.id, outcome)
            if outcome == .sent, msg.editGroupID != nil {
                Task { await model.refreshBranchOverlay(key) }
            }
        }
    }

    func sendDirect(_ api: APIClient, _ key: SessionKey, text: String, images: [ImagePayload] = [],
                    launcher: String? = nil, model modelPick: String? = nil, clientMsgID: UUID? = nil,
                    in app: AppModel) async throws {
        let retryKey = clientMsgID.map(AppModel.DirectSendRetryKey.explicit) ?? .message(key, text, images.map {
            DeviceCredentialTrade.fingerprint($0.mime + ":" + $0.data)
        })
        let op = directSendRetries[retryKey] ?? AppModel.DirectSend(
            id: clientMsgID ?? UUID(),
            delivery: FollowUpDelivery(steer: followUpSteer(key, text: text, in: app), launcher: launcher, model: modelPick)
        )
        directSendRetries[retryKey] = op
        let socket = app.socket(key.group)
        do {
            try await OpRetry.untilDelivered(keepTrying: { socket?.takesWrites == true }) {
                try await api.send(key, text: text, images: images, launcher: op.delivery.launcher, model: op.delivery.model,
                                   clientMsgID: op.id.uuidString, opID: op.id, steer: op.delivery.steer)
            }
        } catch {
            if Self.directSendDidNotDeliver(error) { directSendRetries[retryKey] = nil }
            throw error
        }
        directSendRetries[retryKey] = nil
    }

    nonisolated static func directSendDidNotDeliver(_ error: Error) -> Bool {
        guard let api = error as? APIError else { return false }
        if api.fields["delivered"] == "none" { return true }
        if (400..<500).contains(api.status), api.status != 408, api.status != 429,
           api.fields["delivered"] != "unknown", api.fields["delivered"] != "yes" {
            return true
        }
        return false
    }

    func send(_ key: SessionKey, text: String, images: [ImagePayload] = [], haptic: Bool = true,
              clientMsgID: UUID? = nil, in model: AppModel) async -> Bool {
        guard allowSend(key, in: model), let api = model.api(key.group) else { return false }
        model.readiness.failure = nil
        do {
            try await sendDirect(api, key, text: text, images: images, launcher: assistantLaunchers[key],
                                 model: assistantModels[key], clientMsgID: clientMsgID, in: model)
            if haptic { Haptics.tap() }
            return true
        } catch {
            model.show(error)
            return false
        }
    }

    // MARK: Seen tracking

    func seenMark(_ key: SessionKey) -> SeenOutbox.Mark? { seenOutbox.marks[key] }

    func markSeen(_ key: SessionKey, in model: AppModel) { seen(key, manual: true, in: model) }

    func sawChat(_ key: SessionKey, in model: AppModel) {
        guard !model.manualRead(in: key.group) else { return }
        seen(key, manual: false, in: model)
    }

    func seen(_ key: SessionKey, manual: Bool, in model: AppModel) {
        guard model.latest(key)?.unlisted != true else { return }
        sendSeen(key, manual: manual, in: model)
        if let list = model.sessionsByMachine[key.machineRef], let i = list.firstIndex(where: { $0.sessionID == key.sessionID }),
           list[i].needsSeen() {
            let unseen = list[i].agentView.isUnseen
            if unseen || list[i].showsJustFinished(muted: model.isMuted(list[i])) {
                let place: AgentListOrder.Held = unseen ? .unread : .justFinished
                if key == model.visibleSession {
                    heldInList = key
                    heldJustFinished = place == .justFinished
                }
                if model.seenRows == .stay, key != model.visibleSession || shownThisVisit[key] != nil || seenThisVisit[key] != nil {
                    shownThisVisit[key] = nil
                    if seenThisVisit[key] != place { seenThisVisit[key] = place }
                }
            }
            seenRevision &+= 1
        }
    }

    func noteShownUnseen(_ rows: [SessionKey: AgentListOrder.Held], in model: AppModel) {
        guard model.seenRows == .stay, !rows.isEmpty else { return }
        shownThisVisit.merge(rows.lazy.filter { !self.batchSeenPending.contains($0.key) }) { _, shown in shown }
        holdNotedSeen(rows.keys, sessionIndex: model.sessionIndex)
    }

    func holdNotedSeen(_ keys: some Sequence<SessionKey>, sessionIndex: [SessionKey: Session]) {
        var held = seenThisVisit, changed = false
        for key in keys {
            guard let place = shownThisVisit[key] else { continue }
            if let s = sessionIndex[key], s.isQuiet, !s.needsSeen() {
                shownThisVisit[key] = nil
            } else if held[key] == nil {
                continue
            }
            if held[key] != place {
                held[key] = place
                changed = true
            }
        }
        if changed { seenThisVisit = held }
    }

    func releaseSeen(_ keys: some Sequence<SessionKey>) {
        var rest = seenThisVisit
        for key in keys {
            rest[key] = nil
            shownThisVisit[key] = nil
        }
        if rest.count != seenThisVisit.count { seenThisVisit = rest }
    }

    func releaseAllSeen(keeping shown: [SessionKey: AgentListOrder.Held] = [:], seenRows: SeenRows) {
        batchSeenPending.removeAll()
        shownThisVisit = seenRows == .stay ? shown : [:]
        if !seenThisVisit.isEmpty { seenThisVisit = [:] }
    }

    func forgetSeen(in groups: Set<String>? = nil, model: AppModel) {
        seenOutbox.forget(groups: groups)
        for group in groups ?? Set(model.readSwitch.values.keys) { model.readSwitch.forget(group) }
        batchSeenPending = batchSeenPending.filter { !(groups?.contains($0.group) ?? true) }
        seenRevision &+= 1
        if let heldInList, groups?.contains(heldInList.group) ?? true {
            self.heldInList = nil
            heldJustFinished = false
        }
        releaseSeen((Array(seenThisVisit.keys) + shownThisVisit.keys).filter { groups?.contains($0.group) ?? true })
    }

    func sendSeen(_ key: SessionKey, manual: Bool, in model: AppModel) {
        if let s = model.sessionIndex[key] { seenOutbox.mark(key, s, at: Date(), manual: manual) }
        deliverSeen(key, manual: manual, in: model)
    }

    func deliverSeen(_ key: SessionKey, overHTTP: Bool = false, manual: Bool? = nil, in model: AppModel) {
        guard model.latest(key)?.unlisted != true else { return }
        let manual = manual ?? seenOutbox.isManual(key)
        guard seenOutbox.marks[key]?.recordedAt == nil else { return }
        if !overHTTP, let socket = model.socket(key.group), socket.state == .connected, !socket.stalled {
            seenOutbox.sent(key, .socket, at: Date())
            var msg: [String: Any] = ["type": "seen", "machine_id": key.machineID, "session_id": key.sessionID]
            if manual { msg["manual"] = true }
            socket.send(msg)
            scheduleSeenCheck(in: model)
        } else if let api = model.api(key.group) {
            let owner = model.link(key.group)
            let markID = seenOutbox.sent(key, .http, at: Date())
            Task {
                guard model.link(key.group) === owner else { return }
                let body: [String: Bool] = manual ? ["manual": true] : [:]
                if (try? await api.post("/api/v1/sessions/\(key.machineID)/\(key.sessionID)/seen", body: body)) != nil {
                    seenOutbox.answered(key, markID: markID)
                }
            }
        }
    }

    func scheduleSeenCheck(in model: AppModel) {
        guard !seenCheckScheduled, let at = seenOutbox.nextDue(at: Date()) else { return }
        seenCheckScheduled = true
        DispatchQueue.main.asyncAfter(deadline: .now() + max(at.timeIntervalSinceNow, 0.1)) { [weak self, weak model] in
            guard let self, let model else { return }
            self.seenCheckScheduled = false
            for key in self.seenOutbox.due(at: Date()) { self.deliverSeen(key, overHTTP: true, in: model) }
            self.scheduleSeenCheck(in: model)
        }
    }

    func markSeen(_ keys: [SessionKey], in model: AppModel) {
        releaseSeen(keys)
        let unread = keys.filter { key in model.sessionIndex[key].map { !$0.unlisted && $0.needsSeen(muted: model.isMuted($0)) } == true }
        guard !unread.isEmpty else { return }
        batchSeenPending.formUnion(unread)
        for key in unread { sendSeen(key, manual: true, in: model) }
        seenRevision &+= 1
        Haptics.success()
    }
}
