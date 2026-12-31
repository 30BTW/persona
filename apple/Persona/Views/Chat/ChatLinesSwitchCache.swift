import Foundation
#if canImport(UIKit)
import UIKit
#endif

/// The projected lines of the Persona conversations shown last, kept across `ChatView`s.
///
/// Each conversation is a new `ChatView` (`.id(visit)` in `AssistantView`), so its `ChatScratch` starts empty and the
/// first `currentLines()` after a switch projected the whole transcript again on the main actor, even for a
/// conversation shown a moment ago whose store had not changed: `ChatLines.projection`, `ModelChanges.markReplyModels`
/// and the U7 causal ordering took about 660 ms of the main thread across the switches of one session on an iPhone.
/// Going back to such a conversation now takes its lines from here when every input the scratch cache compares
/// (`ChatScratch.LinesKey`) is unchanged and its `ChatStore` is still the same object.
///
/// Only the plain timeline of a Persona conversation is kept: an Agent chat's first pass draws only its newest blocks
/// (`ChatTailFirst`) and its earlier engines' history lives in the page, so it projects as before.
@MainActor final class ChatLinesSwitchCache {
    static let shared = ChatLinesSwitchCache()

    /// What one projection left in `ChatScratch` besides its key (the folded children are read again: their stamps are
    /// in the key, their rows are the page's current ones).
    struct Projection {
        var lines: [ChatLine]
        var processParents: [String: String]
        var planRowIDs: [String: String]
        var liveReplyBefore: String?
        var cardReplyPlaces: [String: CardReplyPlace]
    }

    private struct Entry {
        /// The store the lines were projected from. Weak: a store the model let go of and made again starts its
        /// revisions over, so its lines are never taken for the new store's.
        weak var store: ChatStore?
        let key: ChatScratch.LinesKey
        let scope: ChatReadingCheckpoint.Scope?
        let projection: Projection
    }

    /// Conversations kept, most recently stored last.
    let limit: Int
    private var entries: [SessionKey: Entry] = [:]
    private var order: [SessionKey] = []
    private var memoryWarnings: NSObjectProtocol?

    init(limit: Int = 6) {
        self.limit = max(1, limit)
        #if canImport(UIKit) && !os(watchOS)
        memoryWarnings = NotificationCenter.default.addObserver(
            forName: UIApplication.didReceiveMemoryWarningNotification, object: nil, queue: .main
        ) { [weak self] _ in MainActor.assumeIsolated { self?.removeAll() } }
        #endif
    }

    /// Whether a chat page's lines may be kept here: a Persona conversation's own timeline, not a subagent shown in
    /// its place, Background activity, a read-only copy or an edited message's earlier branch.
    static func eligible(style: ChatStyle, backgroundActivity: Bool, readOnlyTranscript: Bool, viewingSubagent: Bool,
                         historyActive: Bool) -> Bool {
        style == .assistant && !backgroundActivity && !readOnlyTranscript && !viewingSubagent && !historyActive
    }

    var count: Int { entries.count }

    /// Whether lines are kept for `session`.
    func contains(_ session: SessionKey) -> Bool { entries[session] != nil }

    #if DEBUG
    /// How many times each conversation's kept lines were taken (tests).
    private(set) var hitsForTests: [SessionKey: Int] = [:]
    #endif

    /// The lines kept for `session` when they were projected from `store` with the same key and reading scope.
    func lookup(_ session: SessionKey, store: ChatStore, key: ChatScratch.LinesKey,
                scope: ChatReadingCheckpoint.Scope?) -> Projection? {
        guard let entry = entries[session] else { return nil }
        guard let kept = entry.store, kept === store else {
            remove(session)
            return nil
        }
        guard entry.key == key, entry.scope == scope else { return nil }
        touch(session)
        #if DEBUG
        hitsForTests[session, default: 0] += 1
        #endif
        return entry.projection
    }

    func store(_ projection: Projection, for session: SessionKey, store: ChatStore, key: ChatScratch.LinesKey,
               scope: ChatReadingCheckpoint.Scope?) {
        entries[session] = Entry(store: store, key: key, scope: scope, projection: projection)
        touch(session)
        while order.count > limit {
            let oldest = order.removeFirst()
            entries[oldest] = nil
        }
    }

    func remove(_ session: SessionKey) {
        entries[session] = nil
        order.removeAll { $0 == session }
    }

    func removeAll() {
        entries.removeAll()
        order.removeAll()
        #if DEBUG
        hitsForTests.removeAll()
        #endif
    }

    private func touch(_ session: SessionKey) {
        if let at = order.firstIndex(of: session) { order.remove(at: at) }
        order.append(session)
    }
}
