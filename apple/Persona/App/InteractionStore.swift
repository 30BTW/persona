import Foundation
import Observation
import PersonaWire

/// Pending interaction card state, per-session `@Observable` interaction cells, occurrence ordering, replay
/// suppression, delegated answers, screen-step trails, and off-page card-session lookups extracted from `AppModel`.
@Observable
final class InteractionStore {
    struct InteractionOccurrence {
        var wire: String?
        var date: Date?
    }

    struct CardLookup {
        var answered = false
        var tries = 0
        var nextAt = Date.distantPast
    }

    static let endedInteractionOccurrenceLimit = 500
    static let endedInteractionIDLimit = 500
    static let reansweredLimit = 200

    /// Wired by `AppModel` so folded cards appear on their parent / side session only while that session is indexed.
    @ObservationIgnored var sessionExists: (SessionKey) -> Bool = { _ in false }
    /// Wired by `AppModel` to trigger cross-domain reactions (snapshot, badges, notification withdrawal, diff prewarm, lookups).
    @ObservationIgnored var onInteractionsChanged: ((_ settled: [String: Interaction], _ added: [Interaction]) -> Void)?

    #if DEBUG
    @ObservationIgnored var interactionsDidSetCountForTests = 0
    #endif

    /// Pending interactions by `uid` (the hub's id, prefixed with the group for secondary hubs).
    var interactions: [String: Interaction] = [:] {
        didSet {
            #if DEBUG
            interactionsDidSetCountForTests += 1
            #endif
            let settled = oldValue.filter { interactions[$0.key] == nil }
            let wasDeferred = deferLivePendingRefresh
            deferLivePendingRefresh = true
            for uid in settled.keys {
                answerDeliveryChangedAt[uid] = nil
                interactionSourceObservedAt[uid] = nil
            }
            deferLivePendingRefresh = wasDeferred
            refreshInteractionCells()
            let added = interactions.filter { oldValue[$0.key] == nil }.map(\.value)
            onInteractionsChanged?(settled, added)
        }
    }

    /// Pre-sorted cached projections derived once per `interactions` change, updated only when the result changes (P4, P5).
    private(set) var cachedPending: [Interaction] = []
    private(set) var cachedLivePending: [Interaction] = []
    private(set) var cachedAggregate: [Interaction] = []

    /// Pending cards' sessions no list holds, from an exact lookup each (#8584).
    var cardSessionRows: [SessionKey: Session] = [:]
    /// The terminal dialogs of several questions this device answers in, by session (#2970, ScreenStepsLogic).
    var screenTrails: [SessionKey: ScreenTrail] = [:]
    /// A screen card answered in such a dialog, shown greyed until the next card of the dialog comes.
    var screenMoves: [SessionKey: ScreenMove] = [:]
    /// What question cards show while their answers are on the way, or after one failed (#6279).
    var answerAttempts = AnswerAttempts()
    /// Questions the assistant answered for the user, oldest first (#544).
    var delegatedAnswers: [DelegatedAnswer] = [] {
        didSet { refreshDelegatedCells() }
    }
    /// What the user changed an answer to, by `uid`.
    var reanswered: [String: [String: String]] = [:] {
        didSet {
            if reanswered.isEmpty { reansweredOrder.removeAll() }
        }
    }

    // MARK: Unobserved cells, lookup gates, and occurrence bookkeeping

    @ObservationIgnored var cellCacheLimit = AppModel.maxCachedCells
    @ObservationIgnored private var cellTouchTick: UInt64 = 0
    @ObservationIgnored private var interactionCells: [SessionKey: InteractionCell] = [:]
    @ObservationIgnored private(set) var interactionsBySession: [SessionKey: [Interaction]] = [:]
    @ObservationIgnored private var interactionCellUse: [SessionKey: UInt64] = [:]
    @ObservationIgnored private var delegatedCells: [SessionKey: DelegatedCell] = [:]
    @ObservationIgnored private var delegatedBySession: [SessionKey: [DelegatedAnswer]] = [:]
    @ObservationIgnored private var delegatedCellUse: [SessionKey: UInt64] = [:]
    @ObservationIgnored private var reansweredOrder: [String] = []
    @ObservationIgnored private var endedInteractionIDOrder: [String] = []
    @ObservationIgnored private var isUpdatingEndedIDs = false
    @ObservationIgnored private var deferLivePendingRefresh = false

    @ObservationIgnored var cardLookups: [SessionKey: CardLookup] = [:]
    @ObservationIgnored var cardLookupsOut: Set<SessionKey> = []
    @ObservationIgnored var cardLookupWake: (at: Date, task: Task<Void, Never>)?
    @ObservationIgnored var cardLookupsStale: Set<SessionKey> = []
    @ObservationIgnored var cardSessionsListed: Set<SessionKey> = []
    @ObservationIgnored var lastListedRows: [String: [SessionKey: Session]] = [:]
    /// Each hub's listed rows by key, and the lists they were read from (`SessionListModel.rowsStamp`).
    @ObservationIgnored var listedRowsIndex: [String: (stamps: Set<UInt64>, rows: [SessionKey: Session])] = [:]
    @ObservationIgnored var cardSessionsGone: Set<SessionKey> = []

    /// When each group's whole list of pending interactions was last asked for (`NotificationWithdrawal.stale`).
    @ObservationIgnored var interactionsListedAt: [String: Date] = [:]
    /// A snapshot requested earlier cannot undo a newer delivery update for the same card (#21586).
    @ObservationIgnored var answerDeliveryChangedAt: [String: Date] = [:]
    /// Availability comes from the node's inventory; an answer acknowledgement only describes delivery.
    @ObservationIgnored var interactionSourceObservedAt: [String: Date] = [:] {
        didSet {
            guard !deferLivePendingRefresh else { return }
            refreshLivePendingCache()
        }
    }
    /// Interactions ended locally (answered, cancelled or gone), by `uid` (#1688, #1521).
    @ObservationIgnored var endedInteractionIDs: Set<String> = [] {
        didSet {
            guard !isUpdatingEndedIDs else { return }
            if endedInteractionIDs.isEmpty {
                endedInteractionIDOrder.removeAll()
                return
            }
            if endedInteractionIDs.count > oldValue.count {
                for uid in endedInteractionIDs where !oldValue.contains(uid) {
                    endedInteractionIDOrder.append(uid)
                }
            }
            if endedInteractionIDs.count < oldValue.count {
                endedInteractionIDOrder.removeAll { !endedInteractionIDs.contains($0) }
            }
            trimEndedInteractionIDsIfNeeded()
        }
    }
    /// Locally ended occurrences with a creation time (#11310).
    @ObservationIgnored var endedInteractionOccurrences: [String: InteractionOccurrence] = [:]
    /// Cards being answered, and whether the hub ended them meanwhile.
    @ObservationIgnored var answering = AnsweringInteractions()

    // MARK: Derived queries & per-session cells

    var pendingInteractions: [Interaction] { cachedPending }

    /// Pending interactions confirmed by the hub during this process, excluding unverified snapshot cards.
    var livePendingInteractions: [Interaction] { cachedLivePending }

    /// One request wherever cards are aggregated (`pendingInteractions` also retains display mirrors).
    var aggregatePendingInteractions: [Interaction] { cachedAggregate }

    func withDeferredLivePendingRefresh(_ body: () -> Void) {
        let wasDeferred = deferLivePendingRefresh
        deferLivePendingRefresh = true
        body()
        deferLivePendingRefresh = wasDeferred
        if !wasDeferred { refreshLivePendingCache() }
    }

    func refreshLivePendingCache() {
        let live = cachedPending.filter { interactionSourceObservedAt[$0.uid] != nil }
        if cachedLivePending != live { cachedLivePending = live }
    }

    var activeSessionKeys: Set<SessionKey> {
        Set(interactionsBySession.keys)
    }

    var hasAnyInteractionsOrGroups: Bool {
        !interactions.isEmpty || !interactionsBySession.isEmpty
    }

    func interactions(
        for key: SessionKey,
        protected: () -> Set<SessionKey>,
        isLive: (SessionKey) -> Bool
    ) -> [Interaction] {
        cellTouchTick &+= 1
        interactionCellUse[key] = cellTouchTick
        if let cell = interactionCells[key] { return cell.value }
        let cell = InteractionCell(interactionsBySession[key] ?? [])
        interactionCells[key] = cell
        trimInteractionCellsIfNeeded(keeping: key, protected: protected, isLive: isLive)
        return cell.value
    }

    func refreshInteractionCells() {
        if interactions.isEmpty {
            if !cachedPending.isEmpty { cachedPending = [] }
            if !cachedLivePending.isEmpty { cachedLivePending = [] }
            if !cachedAggregate.isEmpty { cachedAggregate = [] }
            if !interactionsBySession.isEmpty { interactionsBySession = [:] }
            for cell in interactionCells.values where !cell.value.isEmpty {
                cell.value = []
            }
            return
        }
        let sorted = interactions.values.sorted {
            let a = $0.createdAt ?? .distantPast
            let b = $1.createdAt ?? .distantPast
            if a != b { return a < b }
            return $0.uid < $1.uid
        }
        if cachedPending != sorted { cachedPending = sorted }
        let live = sorted.filter { interactionSourceObservedAt[$0.uid] != nil }
        if cachedLivePending != live { cachedLivePending = live }
        let aggregate = sorted.filter { !$0.isDisplayMirror }
        if cachedAggregate != aggregate { cachedAggregate = aggregate }
        var grouped: [SessionKey: [Interaction]] = [:]
        grouped.reserveCapacity(sorted.count)
        for ix in sorted {
            grouped[ix.sessionKey, default: []].append(ix)
            // Folded cards can also appear on their parent or in their side session when that session is present.
            let home = ix.requestHomeKey
            if home != ix.sessionKey, sessionExists(home) {
                grouped[home, default: []].append(ix)
            }
            if let sideID = ix.foldedSide {
                let sideKey = SessionKey(group: ix.group, machineID: ix.machineID, sessionID: sideID)
                if sideKey != ix.sessionKey, sideKey != home, sessionExists(sideKey) {
                    grouped[sideKey, default: []].append(ix)
                }
            }
        }
        interactionsBySession = grouped
        for (key, cell) in interactionCells {
            let next = grouped[key] ?? []
            if cell.value != next { cell.value = next }
        }
    }

    // MARK: Occurrence ordering & replay suppression

    func occurrence(_ ix: Interaction) -> InteractionOccurrence {
        InteractionOccurrence(wire: ix.createdAtWire, date: ix.createdAt)
    }

    func laterOccurrence(_ candidate: InteractionOccurrence, than ended: InteractionOccurrence) -> Bool {
        if let a = candidate.wire, let b = ended.wire, let comparison = JSON.compareOccurrenceTimes(a, b) {
            return comparison == .orderedDescending
        }
        guard let current = candidate.date, let previous = ended.date else { return false }
        return current > previous
    }

    func sameOccurrence(_ lhs: InteractionOccurrence, _ rhs: InteractionOccurrence) -> Bool {
        if lhs.wire == rhs.wire { return lhs.date == rhs.date }
        if let a = lhs.wire, let b = rhs.wire, JSON.compareOccurrenceTimes(a, b) == .orderedSame { return true }
        // A locally constructed card may have a Date but no original wire text.
        if (lhs.wire == nil || rhs.wire == nil), let a = lhs.date, let b = rhs.date { return a == b }
        return false
    }

    func endedInteraction(_ ix: Interaction) -> Bool {
        if endedInteractionIDs.contains(ix.uid) { return true }
        guard let ended = endedInteractionOccurrences[ix.uid] else { return false }
        return !laterOccurrence(occurrence(ix), than: ended)
    }

    func markEndedInteraction(_ ix: Interaction) {
        markEndedOccurrence(ix.uid, occurrence(ix))
    }

    func markEndedInteractionID(_ uid: String) {
        isUpdatingEndedIDs = true
        let inserted = endedInteractionIDs.insert(uid).inserted
        isUpdatingEndedIDs = false
        guard inserted else { return }
        endedInteractionIDOrder.append(uid)
        trimEndedInteractionIDsIfNeeded()
    }

    func markEndedOccurrence(_ uid: String, _ current: InteractionOccurrence) {
        guard !endedInteractionIDs.contains(uid) else { return }
        guard current.date != nil else { markEndedInteractionID(uid); return }
        if let previous = endedInteractionOccurrences[uid] {
            if laterOccurrence(previous, than: current) { return }
            if !sameOccurrence(previous, current), !laterOccurrence(current, than: previous) {
                guard let live = interactions[uid], sameOccurrence(occurrence(live), current) else { return }
            }
        }
        if endedInteractionOccurrences[uid] == nil,
           endedInteractionOccurrences.count >= Self.endedInteractionOccurrenceLimit,
           let first = endedInteractionOccurrences.keys.first {
            endedInteractionOccurrences.removeValue(forKey: first)
        }
        endedInteractionOccurrences[uid] = current
    }

    func hasLaterOccurrence(_ ix: Interaction) -> Bool {
        hasLaterOccurrence(ix.uid, than: occurrence(ix))
    }

    func hasLaterOccurrence(_ uid: String, than candidate: InteractionOccurrence) -> Bool {
        var ownsCurrent = false
        if let current = interactions[uid] {
            let live = occurrence(current)
            if laterOccurrence(live, than: candidate) { return true }
            ownsCurrent = sameOccurrence(live, candidate)
            if !ownsCurrent, !laterOccurrence(candidate, than: live) { return true }
        }
        if let ended = endedInteractionOccurrences[uid] {
            if laterOccurrence(ended, than: candidate) { return true }
            if !sameOccurrence(ended, candidate), !laterOccurrence(candidate, than: ended), !ownsCurrent { return true }
        }
        return false
    }

    func forgetEndedInteraction(_ ix: Interaction) {
        if let ended = endedInteractionOccurrences[ix.uid] {
            let current = occurrence(ix)
            if laterOccurrence(ended, than: current) { return }
            let ownsCurrent = interactions[ix.uid].map { sameOccurrence(occurrence($0), current) } ?? false
            if !sameOccurrence(ended, current), !laterOccurrence(current, than: ended), !ownsCurrent { return }
            endedInteractionOccurrences.removeValue(forKey: ix.uid)
            return
        }
        if occurrence(ix).date == nil { endedInteractionIDs.remove(ix.uid) }
    }

    func retainEndedInteractions(_ keep: (String) -> Bool) {
        endedInteractionIDs = endedInteractionIDs.filter(keep)
        endedInteractionOccurrences = endedInteractionOccurrences.filter { keep($0.key) }
    }

    func noteAnswerDelivery(_ ix: Interaction, replacing previous: Interaction) {
        guard ix.answerDelivery != previous.answerDelivery
            || ix.answerQueuedAt != previous.answerQueuedAt
            || ix.answerWaitReason != previous.answerWaitReason
            || ix.canInterruptAnswer != previous.canInterruptAnswer
        else { return }
        answerDeliveryChangedAt[ix.uid] = .now
        if ix.answerDeliveryState?.blocksAnswer == true, case .failed? = answerAttempts.progress(ix.uid) {
            answerAttempts.finishEvent(ix.uid, occurrence: ix.createdAtWire)
        }
    }

    // MARK: Delegated answers

    func delegated(
        for key: SessionKey,
        protected: () -> Set<SessionKey> = { [] },
        isLive: (SessionKey) -> Bool = { _ in false }
    ) -> [DelegatedAnswer] {
        cellTouchTick &+= 1
        delegatedCellUse[key] = cellTouchTick
        if let cell = delegatedCells[key] { return cell.value }
        let cell = DelegatedCell(delegatedBySession[key] ?? [])
        delegatedCells[key] = cell
        trimDelegatedCellsIfNeeded(keeping: key, protected: protected, isLive: isLive)
        return cell.value
    }

    private func refreshDelegatedCells() {
        if delegatedAnswers.isEmpty {
            if !delegatedBySession.isEmpty { delegatedBySession = [:] }
            for cell in delegatedCells.values where !cell.value.isEmpty {
                cell.value = []
            }
            return
        }
        var grouped: [SessionKey: [DelegatedAnswer]] = [:]
        grouped.reserveCapacity(delegatedAnswers.count)
        for entry in delegatedAnswers {
            grouped[entry.interaction.sessionKey, default: []].append(entry)
        }
        delegatedBySession = grouped
        for (key, cell) in delegatedCells {
            let next = grouped[key] ?? []
            if cell.value != next { cell.value = next }
        }
    }

    func keepDelegated(_ ix: Interaction, _ answer: AssistantAnswer) {
        guard ix.kind == .question, !delegatedAnswers.contains(where: { $0.id == ix.uid }) else { return }
        delegatedAnswers.append(DelegatedAnswer(interaction: ix, answers: answer.answers, reason: answer.reason, at: .now))
        if delegatedAnswers.count > Delegated.kept {
            delegatedAnswers.removeFirst(delegatedAnswers.count - Delegated.kept)
        }
    }

    func dropDelegated(_ uid: String) {
        delegatedAnswers.removeAll { $0.id == uid }
    }

    func noteReanswer(_ uid: String, _ answers: [String: String]) {
        guard !answers.isEmpty else { return }
        reanswered[uid, default: [:]].merge(answers) { _, new in new }
        if let idx = reansweredOrder.firstIndex(of: uid) {
            reansweredOrder.remove(at: idx)
        }
        reansweredOrder.append(uid)
        trimReansweredIfNeeded()
    }

    // MARK: Cell cache lifecycle

    func pruneInactiveCells(protected active: Set<SessionKey>, isLive: (SessionKey) -> Bool) {
        trimCellDictionary(&interactionCells, uses: &interactionCellUse, limit: 0, protected: { active.contains($0) }, isLive: isLive)
        trimCellDictionary(&delegatedCells, uses: &delegatedCellUse, limit: 0, protected: { active.contains($0) }, isLive: isLive)
    }

    func forgetCells(inGroups gone: Set<String>) {
        interactionCells = interactionCells.filter { !gone.contains($0.key.group) }
        interactionCellUse = interactionCellUse.filter { !gone.contains($0.key.group) }
        delegatedCells = delegatedCells.filter { !gone.contains($0.key.group) }
        delegatedCellUse = delegatedCellUse.filter { !gone.contains($0.key.group) }
    }

    func clearAllCells() {
        interactionCells.removeAll()
        interactionCellUse.removeAll()
        interactionsBySession.removeAll()
        delegatedCells.removeAll()
        delegatedCellUse.removeAll()
        delegatedBySession.removeAll()
    }

    #if DEBUG
    var cellCountForTests: Int { interactionCells.count }
    var delegatedCellCountForTests: Int { delegatedCells.count }
    #endif

    private func trimEndedInteractionIDsIfNeeded() {
        guard endedInteractionIDs.count > Self.endedInteractionIDLimit else { return }
        isUpdatingEndedIDs = true
        defer { isUpdatingEndedIDs = false }
        var cursor = 0
        while endedInteractionIDs.count > Self.endedInteractionIDLimit, cursor < endedInteractionIDOrder.count {
            let victim = endedInteractionIDOrder[cursor]
            cursor += 1
            endedInteractionIDs.remove(victim)
        }
        if cursor > 0 {
            endedInteractionIDOrder.removeFirst(cursor)
        }
        while endedInteractionIDs.count > Self.endedInteractionIDLimit, let victim = endedInteractionIDs.first {
            endedInteractionIDs.remove(victim)
        }
    }

    private func trimReansweredIfNeeded() {
        guard reanswered.count > Self.reansweredLimit else { return }
        var cursor = 0
        while reanswered.count > Self.reansweredLimit, cursor < reansweredOrder.count {
            let victim = reansweredOrder[cursor]
            cursor += 1
            reanswered.removeValue(forKey: victim)
        }
        if cursor > 0 {
            reansweredOrder.removeFirst(cursor)
        }
        while reanswered.count > Self.reansweredLimit, let victim = reanswered.keys.first {
            reanswered.removeValue(forKey: victim)
        }
    }

    private func trimInteractionCellsIfNeeded(
        keeping newest: SessionKey,
        protected: () -> Set<SessionKey>,
        isLive: (SessionKey) -> Bool
    ) {
        guard interactionCells.count > cellCacheLimit else { return }
        let active = protected()
        trimCellDictionary(
            &interactionCells,
            uses: &interactionCellUse,
            limit: cellCacheLimit,
            protected: { $0 == newest || active.contains($0) },
            isLive: isLive
        )
    }

    private func trimDelegatedCellsIfNeeded(
        keeping newest: SessionKey,
        protected: () -> Set<SessionKey>,
        isLive: (SessionKey) -> Bool
    ) {
        guard delegatedCells.count > cellCacheLimit else { return }
        let active = protected()
        trimCellDictionary(
            &delegatedCells,
            uses: &delegatedCellUse,
            limit: cellCacheLimit,
            protected: { $0 == newest || active.contains($0) },
            isLive: isLive
        )
    }

    private func trimCellDictionary<Cell>(
        _ cells: inout [SessionKey: Cell],
        uses: inout [SessionKey: UInt64],
        limit: Int,
        protected: (SessionKey) -> Bool,
        isLive: (SessionKey) -> Bool
    ) {
        guard cells.count > limit else { return }
        let removable = cells.keys.filter { !protected($0) }
        let excess = cells.count - limit
        guard excess > 0, !removable.isEmpty else { return }
        let dropCount = min(excess, removable.count)
        let ordered = removable.sorted { a, b in
            let aLive = isLive(a)
            let bLive = isLive(b)
            if aLive != bLive { return !aLive }
            return uses[a, default: 0] < uses[b, default: 0]
        }
        for key in ordered.prefix(dropCount) {
            cells[key] = nil
            uses[key] = nil
        }
    }
}

/// One session's pending interactions, observed on its own (`AppModel.interactions(for:)`).
/// Cards arriving or settling for other sessions leave this cell untouched and avoid sorting in view `body`.
@Observable final class InteractionCell {
    var value: [Interaction]
    init(_ value: [Interaction]) { self.value = value }
}

/// One session's delegated answers, observed on its own (`AppModel.delegated(for:)`).
/// Answers added or dropped for other sessions leave this cell untouched and avoid scanning `delegatedAnswers` in `body`.
@Observable final class DelegatedCell {
    var value: [DelegatedAnswer]
    init(_ value: [DelegatedAnswer]) { self.value = value }
}
