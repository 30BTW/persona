import CoreGraphics
import Foundation
import PersonaKit
import PersonaModuleAPI
import PersonaWire

extension ChatLines {
    // MARK: The assistant's feed

    /// The normal cards read their state from the stores. The phone trace also uses the kind, provenance,
    /// timestamp and contents of a receipt. A push can replace those in place without changing the id.
    enum FeedKey: Equatable {
        case cards([String])
        case phone([FeedItem], process: Bool, activity: Bool)
    }

    static func feedKey(_ feed: [FeedItem], phoneProcess: Bool = false, phoneActivity: Bool = false) -> FeedKey {
        phoneProcess || phoneActivity ? .phone(feed, process: phoneProcess, activity: phoneActivity) : .cards(feed.map(\.id))
    }

    /// U7 causal fields of the drawn feed for the cached lines key: an anchor, turn, sequence, epoch or timestamp change
    /// rebuilds the lines even when the feed ids stay the same.
    static func causalFeedKey(_ feed: [FeedItem]) -> [String] {
        feed.map { item in
            let seq = item.causalSeq.map(String.init) ?? ""
            let epoch = item.causalEpoch.map(String.init) ?? ""
            return "\(item.id)|\(item.afterItemID ?? "")|\(item.turnID ?? "")|\(seq)|\(epoch)|\(item.at.timeIntervalSince1970)"
        }
    }

    /// Live U7 ordering inputs for `mergeFeed`: the loaded transcript items, the conversation's live timeline state and
    /// the current settled, error, has-more, inclusive clear-floor and before-clear flags.
    struct U7Context {
        var items: [Item] = []
        var timeline: U7.LiveTimeline? = nil
        var settled = false
        var error = false
        var hasMore = false
        var clearFloor: Int64? = nil
        var beforeClear = false
        var transcriptAuthoritative = true
        /// Per-card live WebSocket provenance of the cached feed, so a rebuilt timeline keeps live-only post-clear
        /// cards distinct from loaded pre-clear rows.
        var liveCardIDs: Set<String> = []
        /// Complete cached feed of the conversation (including cards hidden from the drawn feed, such as receipts or
        /// silent-round activity) used to rebuild the timeline's causal state; nil falls back to the drawn feed.
        var stateFeed: [FeedItem]? = nil
    }

    /// The feed items an assistant conversation draws (#8237, docs/assistant/unified-entry.md "Receipts"): a task's card
    /// comes once, when it is handed out, and updates in place; how it goes on (a receipt for each stretch of work, its
    /// Agent's reports, its reviews) is its row in Needs You / In Progress, never another card. The hub keeps writing
    /// them all: the tray reads them, and a hub-side reader (the "Today" card) still does.
    static func drawnFeed(_ feed: [FeedItem]) -> [FeedItem] {
        feed.filter { $0.kind != .receipt && $0.kind != .report && $0.kind != .review }
    }

    /// When the oldest loaded transcript item happened (mirrors Web `loadedFrom` in `web/src/lib/feed.ts`); nil when
    /// no loaded item carries a meaningful timestamp.
    static func loadedFrom<S: Sequence>(_ items: S) -> Date? where S.Element == Item {
        items.lazy.compactMap(\.ts).first(where: \.isMeaningful)
    }

    struct FeedWindow: Equatable {
        var holdUnanchored: Bool
        var earliest: Date?
    }

    /// Whether to hold unanchored assistant feed cards and what timestamp cutoff clips historical cards.
    /// Mirrors Web `holdUnanchoredFeed` (`web/src/views/shell/chat/ChatView.tsx`) and `loadedFrom` (`web/src/lib/feed.ts`),
    /// and evaluates against the generation-matched transcript blocks snapshot on iOS: while the initial authoritative
    /// read is in flight (including disk-cache previews, unanchored incremental pushes, and in-flight async rebuilds),
    /// feed cards stay withheld so `TodayCard` does not briefly flash and disappear before the anchored transcript
    /// lands. Once `loadedOnce && anchored` is true—or once an unanchored read has settled into an offline/failed or
    /// degraded-fallback state (`settledUnanchored`)—available feed cards render against the safe window.
    static func feedWindow(
        assistant: Bool,
        viewingBranchHistory: Bool,
        loadedOnce: Bool,
        hasMore: Bool,
        reloadingHistory: Bool,
        earliestTimestamp: Date?,
        anchored: Bool = true,
        settledUnanchored: Bool = false
    ) -> FeedWindow {
        guard assistant, !viewingBranchHistory else {
            return FeedWindow(holdUnanchored: false, earliest: nil)
        }
        guard (loadedOnce && anchored) || settledUnanchored else {
            return FeedWindow(holdUnanchored: true, earliest: nil)
        }
        guard hasMore || reloadingHistory else {
            return FeedWindow(holdUnanchored: false, earliest: nil)
        }
        guard let anchor = earliestTimestamp else {
            return FeedWindow(holdUnanchored: !settledUnanchored, earliest: nil)
        }
        return FeedWindow(holdUnanchored: false, earliest: hasMore ? anchor : nil)
    }

    static func feedWindow<S: Collection>(
        assistant: Bool,
        viewingBranchHistory: Bool,
        loadedOnce: Bool,
        hasMore: Bool,
        reloadingHistory: Bool,
        items: S,
        anchored: Bool = true,
        settledUnanchored: Bool = false
    ) -> FeedWindow where S.Element == Item {
        feedWindow(
            assistant: assistant,
            viewingBranchHistory: viewingBranchHistory,
            loadedOnce: loadedOnce,
            hasMore: hasMore,
            reloadingHistory: reloadingHistory,
            earliestTimestamp: loadedFrom(items),
            anchored: anchored,
            settledUnanchored: settledUnanchored
        )
    }

    /// Finish the same transcript projection for live updates and reloaded history. A phone disclosure is
    /// assembled only after the silent-activity split and before opening any of its reports.
    func assistantTimeline(_ lines: [ChatLine], feed: [FeedItem], earliest: Date? = nil,
                           compactBackgroundSources: Bool = false, evidence: FeedEvidence,
                           streaming: Bool = false, u7: U7Context? = nil) -> [ChatLine] {
        guard phoneProcess else {
            let merged = Self.mergeFeed(lines, feed, earliest: earliest, compactBackgroundSources: compactBackgroundSources, u7: u7)
            let dated = Self.daySections(Self.quickResults(merged))
            guard foldBackground || timelinePolicy != nil else { return dated }
            return Self.groupBackgroundActivity(dated, enabled: true, open: openSupervision, openAll: openAllSupervision,
                                                timelinePolicy: timelinePolicy, timelineEntries: timelineEntries + evidence.entries,
                                                feedEvidence: evidence, phoneProcess: phoneProcess,
                                                expandMember: { member in
                switch member {
                case .round(let round):
                    if case .supervision(_, let trace, _, let source) = round.content {
                        return expandedRound(trace, source: source, activity: round.supervisionActivity, streaming: streaming)
                    }
                    var child = round
                    child.inFoldedRound = true
                    return [child]
                case .serverFold(let item):
                    return backgroundFoldChildren(item, streaming: streaming)
                case .feed:
                    return []
                }
            })
        }
        let records = Set(feed.lazy.filter { item in
            if item.kind == .plan || item.kind == .task {
                return evidence.certifiesSettledDispatch(item, policy: timelinePolicy)
                    && evidence.allows(item, policy: timelinePolicy)
            }
            return (item.kind == .answered || item.relayedAnswer || item.sentByPersona)
                && evidence.allows(item, policy: timelinePolicy)
        }.map(\.id))
        let merged = Self.mergeFeed(lines, feed, earliest: earliest, compactBackgroundSources: compactBackgroundSources,
                                    u7: u7, processRecords: records)
        let quick = Self.quickResults(merged)
        if records.isEmpty, !quick.contains(where: { line in
            switch line.content {
            case .supervision, .backgroundGroup, .backgroundFold: true
            default: false
            }
        }) { return Self.daySections(quick) }
        return phoneWork(quick, records: records, streaming: streaming)
    }

    /// Feed reads request metadata by capability, even when no layout has been adopted. An absent
    /// record on a legacy feed is not the same as an invalid or conflicting record for this item.
    func feedEvidence(_ entries: [TimelineEntryMeta]) -> FeedEvidence {
        FeedEvidence(entries, enabled: true, pending: activePending)
    }

    struct FeedEvidence {
        /// Production rules for feed classification and safety guards. Tests can substitute a mutated policy here.
        nonisolated struct Rule: Sendable {
            var matchesKind: @Sendable (FeedItem.Kind, TimelineEntryClass) -> Bool
            var requiresSettledDispatchEvidence: Bool
            var checksBodySafety: Bool

            static let production = Rule(
                matchesKind: { kind, classId in
                    switch (kind, classId) {
                    case (.routed, .settledDispatch), (.routed, .inboxAutoForward), (.task, .settledDispatch),
                         (.plan, .settledDispatch), (.answered, .answeredReceipt):
                        true
                    default:
                        false
                    }
                },
                requiresSettledDispatchEvidence: true,
                checksBodySafety: true
            )
        }

        let entries: [TimelineEntryMeta]
        fileprivate let enabled: Bool
        private let pending: BackgroundFoldPending?
        private let rule: Rule
        private var byItem: [String: TimelineEntryMeta] = [:]
        private var conflicts: Set<String> = []

        init(_ entries: [TimelineEntryMeta], enabled: Bool, pending: BackgroundFoldPending?,
             rule: Rule = .production) {
            self.entries = entries
            self.enabled = enabled
            self.pending = pending
            self.rule = rule
            guard enabled else { return }
            var anchors: [TimelineEntryID: String] = [:]
            for entry in entries {
                let id = entry.anchor.itemId?.rawValue ?? ""
                if let previous = anchors.updateValue(id, forKey: entry.id), previous != id {
                    conflicts.insert(previous)
                    conflicts.insert(id)
                }
                if let previous = byItem.updateValue(entry, forKey: id), previous != entry {
                    conflicts.insert(id)
                }
            }
        }

        /// A plan or task card may enter a background group only when the server certified its own feed entry as a
        /// movable settled dispatch (and the current layout keeps that class inside). A running, failed, pending or
        /// legacy card without that proof never qualifies.
        func certifiesSettledDispatch(_ item: FeedItem, policy: UIPlacementTimelinePolicy? = nil) -> Bool {
            guard enabled, item.kind == .plan || item.kind == .task else { return false }
            guard rule.requiresSettledDispatchEvidence else { return true }
            guard !item.id.isEmpty, !conflicts.contains(item.id),
                  let entry = byItem[item.id],
                  entry.anchor.sourceKind == .feed,
                  entry.classId == .settledDispatch,
                  ChatLines.movable(entry) else { return false }
            if let policy, !policy.assess(entry).isInside { return false }
            return true
        }

        func allows(_ item: FeedItem, policy: UIPlacementTimelinePolicy? = nil) -> Bool {
            guard enabled else { return true }
            guard !item.id.isEmpty, !conflicts.contains(item.id), !item.failed, !item.turnInterrupted,
                  !item.interrupted, item.receiptError?.isEmpty != false, item.pendingCard == nil else { return false }
            if let entry = byItem[item.id] {
                guard entry.anchor.sourceKind == .feed, ChatLines.movable(entry) else { return false }
                guard rule.matchesKind(item.kind, entry.classId) else { return false }
                if let policy, !policy.assess(entry).isInside { return false }
            } else if !entries.isEmpty || policy != nil {
                return false
            }
            guard rule.checksBodySafety else { return true }
            if let status = item.inboxForwardStatus, !["forwarded", "queued", "resumed"].contains(status) { return false }
            if item.kind == .answered, item.answer?.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty != false,
               !item.answeredItems.contains(where: { !$0.answer.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty }) { return false }
            let body = item.body
            if let id = body?["interaction_id"]?.string, pending?.interactionIDs.contains(id) == true { return false }
            if let id = body?["tool_use_id"]?.string, pending?.toolUseIDs.contains(id) == true { return false }
            if let id = body?["plan_id"]?.string, pending?.planIDs.contains(id) == true { return false }
            if let state = body?["state"], !["done", "completed", "accepted", "answered", "auto_done", "cancelled"].contains(state.string ?? "") { return false }
            if item.sentByPersona && body?["relay"]?.string == "answer" { return false }
            if body?["owner_reference"] != nil { return false }
            return !["still_running", "needs_user", "owner_action", "owner_quoted", "owner_subscribed", "owner_referenced"]
                .contains { body?[$0]?.bool == true }
        }
    }

    /// A real work header and its lazy rows are a unit, regardless of disclosure state. Only an uninterrupted
    /// stretch of settled records can join it. In particular, a second work id belongs to another exchange.
    private func phoneWork(_ lines: [ChatLine], records: Set<String>, streaming: Bool) -> [ChatLine] {
        var out: [ChatLine] = []
        var work: [ChatLine] = []
        var reports: [ChatLine] = []
        var afterAnswer = false
        var day: Date?
        let calendar = Calendar.current
        lazy var historyLocks = PhoneTranscriptLocks(timelineEntries)
        func flush() {
            defer { work = []; reports = []; afterAnswer = false }
            guard let first = reports.first else { out += work; return }
            let anchor = reports.first { openWork.contains("process-" + $0.id) } ?? first
            var head = work.first ?? ChatLine.work(id: "process-" + anchor.id, items: [], live: false, start: nil, end: nil)
            head.processRecords = reports
            out.append(head)
            guard isOpen(head.id, live: false) else { return }
            out += processDetails(head, work: work.dropFirst(), streaming: streaming)
        }
        for (index, line) in lines.enumerated() {
            if line.startsExchange || line.liveReplyBefore { flush() }
            let at: Date?
            switch line.content {
            case .supervision, .backgroundFold, .backgroundGroup: at = Self.inputTime(line)
            case .work where afterAnswer: at = nil // the answer already supplied this exchange's day
            default: at = Self.time(line)
            }
            if let at, let divider = Self.dayDivider(for: at, lastDay: &day, calendar: calendar) {
                flush()
                out.append(.day(divider))
            }
            switch line.content {
            case .row(let row) where row.isAnswer:
                // In the minimal layout the work was explicitly moved below its answer. Only that same
                // exchange's pre-answer receipts move with it; later receipts start a separate interval.
                if let exchange = line.processExchange,
                   let next = lines.dropFirst(index + 1).first(where: { candidate in
                       if case .row(let part) = candidate.content, part.isAnswer, candidate.processExchange == exchange { return false }
                       return true
                   }), case .work(let id, _, _, _, _) = next.content, id == "w-" + exchange,
                   work.isEmpty, reports.allSatisfy({ if case .feed = $0.content { true } else { false } }) {
                    afterAnswer = true
                } else {
                    flush()
                }
                out.append(line)
            case .work:
                if !work.isEmpty { flush() }
                work.append(line)
            case .workStep(let id, _, _) where id == work.first?.id,
                 .workEnd(let id, _, _) where id == work.first?.id,
                 .agents(let id, _, _, false) where id == work.first?.id:
                work.append(line)
            case .toolRun where !work.isEmpty:
                work.append(line)
            case .feed(let item) where records.contains(item.id):
                if afterAnswer { flush() }
                reports.append(line)
            case .supervision(_, _, false, _) where line.backgroundCategory != nil,
                 .backgroundGroup(_, _, false, _):
                if afterAnswer { flush() }
                reports.append(line)
            case .backgroundFold(let item):
                let protected = item.isError == true || item.supervisionUser == true || item.fold?.supervisionUser == true
                let outside = timelinePolicy.map { policy in
                    policy.assess(Self.matchingTimelineMeta(for: [item], in: timelineEntries)).classId == nil
                } ?? historyLocks.overlaps([item])
                if afterAnswer || protected || outside { flush() }
                if protected || outside {
                    out += unfold([line], streaming: streaming)
                } else {
                    reports.append(line)
                }
            case .supervision, .backgroundGroup:
                flush()
                out += unfold([line], streaming: streaming)
            default:
                flush()
                out.append(line)
            }
        }
        flush()
        return out
    }

    /// Insert a receipt by the start of the next step, not the end of the previous parallel call. Keep transcript
    /// order on ties or when clocks are missing. The original rows still own their task links and nested disclosures.
    private func processDetails(_ head: ChatLine, work: ArraySlice<ChatLine>, streaming: Bool) -> [ChatLine] {
        var out: [ChatLine] = []
        var pending = head.processRecords[...]
        var footer = ChatLine.workEnd(group: head.id, count: 0, files: [])
        func insertRecords(before time: Date? = nil) {
            while let record = pending.first {
                if let time, (Self.time(record) ?? Self.inputTime(record) ?? .distantFuture) >= time { break }
                pending = pending.dropFirst()
                var row = record
                row.processSlice = WorkStepSlice(first: out.isEmpty)
                row.inFoldedRound = true
                out += unfold([row], streaming: streaming)
            }
        }
        for line in work {
            switch line.content {
            case .workEnd:
                footer = line
                continue
            case .workStep(_, let item, _):
                let time: Date?
                switch item {
                case .step(let step): time = step.firstTS
                case .text(let words): time = words.ts
                }
                if let time { insertRecords(before: time) }
            case .toolRun(_, let calls, let open, _), .agents(_, let calls, _, let open):
                if let time = calls.first?.use.ts { insertRecords(before: time) }
                // A run isn't contiguous if a receipt landed between its calls. Already opened runs have
                // individual rows immediately below; a closed run or grid needs those real calls here instead.
                if let next = pending.first, let at = Self.time(next) ?? Self.inputTime(next),
                   let last = calls.last?.use.ts, at < last {
                    if !open {
                        for call in calls {
                            if let time = call.use.ts { insertRecords(before: time) }
                            out.append(.workStep(group: head.id, item: .step(.call(call)), first: out.isEmpty))
                        }
                    }
                    continue
                }
            default: break
            }
            out.append(line)
        }
        insertRecords()
        out.append(footer)
        for index in out.indices { out[index].processParentID = head.id }
        return out
    }

    /// The lines with what the hub added to an assistant conversation (docs/assistant/unified-entry.md) among them: an item
    /// goes at the end of the exchange it happened in — before the first message sent after it — so a plan card or a
    /// receipt follows the answer of its turn instead of splitting it; what came after the last message goes last.
    /// `earliest`: while older transcript pages are still unloaded (`hasMore`), the time of the oldest loaded item
    /// (`loadedFrom`); older historical feed cards wait for the page that covers them instead of piling up above the
    /// newest window. An exchange also starts where no message does (`exchangeStarts`): at every wake, also one the
    /// owner's unanswered turn took in, and at the first work after a recap, a model switch or a compaction that ended the
    /// work above it (by hand or while idle). An automatic compaction in the middle of work and the record of a turn's
    /// end start none. Without those times, everything older went below the newest reply.
    static func mergeFeed(_ lines: [ChatLine], _ feed: [FeedItem], earliest: Date? = nil,
                          compactBackgroundSources: Bool = false, u7: U7Context? = nil,
                          processRecords: Set<String>? = nil) -> [ChatLine] {
        let complete = earliest == nil && u7?.hasMore != true
        // nil is the standard timeline. The phone may have an open work disclosure even with no receipts.
        func legacy() -> [ChatLine] {
            let window = feed.filter { item in
                if let earliest, item.at < earliest { return false }
                guard let u7, !u7.beforeClear, let timeline = u7.timeline else { return true }
                return timeline.cardSurvivesFeedClearFence(item.u7Card)
            }
            let shown = compactBackgroundSources ? withoutDuplicateInboxForwards(window, in: lines) : window
            return weaveLegacyFeedCards(lines, shown, processRecords: processRecords ?? [], complete: complete)
        }
        guard let u7, let timeline = u7.timeline else { return legacy() }
        let shown = compactBackgroundSources ? withoutDuplicateInboxForwards(feed, in: lines) : feed
        // Disclosure children have no sequence of their own. Keep them with the header that owns their anchors;
        // otherwise sorting or clipping an open trace can move its steps into a different exchange.
        var details: [String: [ChatLine]] = [:]
        let phone = processRecords != nil
        let roots = phone ? phoneCausalRoots(lines, details: &details) : lines
        let lineEntries = causalLineEntries(roots, rawItems: u7.items)
        // Rebuild causal state from the complete cached feed when provided, while rendering only the drawn subset.
        let stateCards = u7.stateFeed?.map(\.u7Card)
        var input = U7.LiveProjectInput(
            entries: lineEntries.map(\.entry),
            cards: shown.map(\.u7Card),
            transcriptItems: u7.items.u7Items(),
            settled: u7.settled,
            error: u7.error,
            hasMore: u7.hasMore,
            clearFloorOverride: u7.clearFloor,
            beforeClear: u7.beforeClear,
            earlierHistoryPending: u7.hasMore,
            transcriptAuthoritative: u7.transcriptAuthoritative,
            liveCardIDs: u7.liveCardIDs,
            stateCards: stateCards
        )
        input.earliest = U7.Timestamp(date: earliest)
        input.processRecords = processRecords ?? []
        if shown.contains(where: { U7.nonEmpty($0.afterItemID) == nil }) {
            var times: [String: U7.Timestamp] = [:]
            for (line, start) in zip(roots, exchangeStarts(roots, complete: complete)) {
                if let start { times[line.id] = U7.Timestamp(date: start) }
                if !input.processRecords.isEmpty {
                    switch line.content {
                    case .row(.assistant), .row(.page), .row(.notice), .apiError:
                        input.processEnds[line.id] = U7.Timestamp(date: time(line))
                    default: break
                    }
                }
            }
            input.inputTimes = times
        }
        let projection = timeline.project(input)
        guard projection.causalActive else { return legacy() }
        let feedByID = Dictionary(shown.map { ($0.id, $0) }, uniquingKeysWith: { _, newer in newer })
        let lineByID = Dictionary(lineEntries.map { ($0.entry.id, $0.line) }, uniquingKeysWith: { first, _ in first })
        var out: [ChatLine] = []
        out.reserveCapacity(projection.order.count)
        for id in projection.order {
            if let line = lineByID[id] {
                out.append(line)
                if let children = details[id] { out += children }
            } else if let item = feedByID[id] {
                out.append(.feed(item))
            }
        }
        return out
    }

    private static func phoneCausalRoots(_ lines: [ChatLine], details: inout [String: [ChatLine]]) -> [ChatLine] {
        var roots: [ChatLine] = []
        for line in lines {
            if let head = roots.last, case .work(let group, _, _, _, _) = head.content {
                switch line.content {
                case .workStep(let id, _, _) where id == group,
                     .workEnd(let id, _, _) where id == group,
                     .agents(let id, _, _, false) where id == group,
                     .toolRun(let id, _, _, _) where id.hasPrefix(group + "/run-"):
                    details[group, default: []].append(line)
                    continue
                default: break
                }
            }
            roots.append(line)
        }
        return roots
    }

    /// Maps each rendered chat line to its U7 effective causal sequence and covered transcript item anchors: a line
    /// containing a user input opens the next 1-based turn; each transcript item uses its positive effective causal
    /// sequence (`causal_seq` else `seq`), falling back to the turn when it has none; the line takes the minimum.
    /// An exchange no message opened has the place of what opened it. With the place of the message before it, a card
    /// anchored to that message went below every later wake. A line without items, such as an opened step, has the place
    /// of the line above it. The lines of one place keep their order: a step has no time, and work above an answer can
    /// have begun after it.
    private static func causalLineEntries(
        _ lines: [ChatLine], rawItems: [Item]
    ) -> [(line: ChatLine, entry: U7.ProjectedEntry)] {
        let rawByID = Dictionary(rawItems.map { ($0.id, $0) }, uniquingKeysWith: { _, newer in newer })
        let coordinates = rawItems.u7CausalSequences()
        var out: [(line: ChatLine, entry: U7.ProjectedEntry)] = []
        out.reserveCapacity(lines.count)
        var turn: Int64 = 0
        var opened: Int64?
        for (index, line) in lines.enumerated() {
            let items = coveredItems(line)
            let hasUser = items.contains { $0.role == "user" && $0.isUserInput }
            if hasUser { turn += 1 }
            if let opening = opening(line), opening.seq > 0 {
                opened = Int64(opening.seq)
            } else if hasUser {
                opened = nil
            }
            let place = opened ?? (turn > 0 ? turn : 1)
            var anchors: [U7.Anchor] = []
            anchors.reserveCapacity(items.count)
            var effective: Int64 = Int64.max
            for item in items {
                let raw = rawByID[item.id] ?? item
                let explicit = Int64(raw.causalSeq ?? 0)
                let mapped = explicit > 0 ? explicit
                    : opened ?? coordinates[item.id].map(Int64.init) ?? Int64(raw.effectiveCausalSeq)
                let seq = mapped > 0 ? mapped : place
                anchors.append(U7.Anchor(id: item.id, causalSeq: seq))
                if seq < effective { effective = seq }
            }
            let causalSeq = effective != Int64.max ? effective : out.last?.entry.causalSeq ?? place
            out.append((line, U7.ProjectedEntry(
                id: line.id, role: hasUser ? .user : .assistant,
                turn: turn > 0 ? turn : 1, causalSeq: causalSeq,
                atNs: Int64(index + 1), anchors: anchors
            )))
        }
        return out
    }

    /// Weave only the legacy window, in its existing order, without reordering the projected transcript.
    private static func weaveLegacyFeedCards(_ lines: [ChatLine], _ shown: [FeedItem],
                                              processRecords: Set<String>, complete: Bool) -> [ChatLine] {
        guard !shown.isEmpty else { return lines }
        var out: [ChatLine] = []
        out.reserveCapacity(lines.count + shown.count)
        var next = 0
        for (line, start) in zip(lines, exchangeStarts(lines, complete: complete)) {
            if let start {
                while next < shown.count, shown[next].at < start {
                    out.append(.feed(shown[next]))
                    next += 1
                }
            }
            if !processRecords.isEmpty, let at = time(line) {
                // A real reply ends the time slot even when there were no tools. A hand-off or other card
                // is not work: keep its order if a receipt follows it, otherwise keep its usual end slot.
                switch line.content {
                case .row(.assistant), .row(.page), .row(.notice), .apiError:
                    var through = next
                    var cursor = next
                    while cursor < shown.count, shown[cursor].at < at {
                        if processRecords.contains(shown[cursor].id) { through = cursor + 1 }
                        cursor += 1
                    }
                    while next < through {
                        out.append(.feed(shown[next]))
                        next += 1
                    }
                default: break
                }
            }
            out.append(line)
        }
        while next < shown.count {
            out.append(.feed(shown[next]))
            next += 1
        }
        return out
    }

    /// User input items a line holds, including those inside an unexpanded or expanded background group.
    private static func userItems(in line: ChatLine) -> [Item] {
        switch line.content {
        case .row(.user(let item)): return [item]
        case .supervision(_, let trace, _, _): return trace.flatMap(userItems)
        case .backgroundGroup(_, let members, _, _):
            return members.flatMap { member -> [Item] in
                if case .round(let line) = member { return userItems(in: line) }
                return []
            }
        default: return []
        }
    }

    private static func withoutDuplicateInboxForwards(_ feed: [FeedItem], in lines: [ChatLine]) -> [FeedItem] {
        let receipts = Dictionary(grouping: feed.filter { $0.inboxForwardStatus == "fallback" }, by: \.ref)
        guard !receipts.isEmpty else { return feed }
        var duplicates = Set<String>()
        for line in lines where !line.inFoldedRound {
            for item in userItems(in: line) {
                guard let fallback = MessageSource.of(item)?.inboxForwardFallback(item),
                      let id = fallback.inboxItemID, let candidates = receipts[fallback.taskID] else { continue }
                duplicates.formUnion(candidates.lazy.filter { $0.inboxForwardItemID == id }.map(\.id))
            }
        }
        return duplicates.isEmpty ? feed : feed.filter { !duplicates.contains($0.id) }
    }

    /// The hidden rounds and their feed cards in transcript order. A quiet header has no top-level user input for
    /// `mergeFeed` to place against, so Background activity compares the round's own first timestamp instead.
    static func mergeActivityFeed(_ lines: [ChatLine], _ feed: [FeedItem], earliest: Date? = nil) -> [ChatLine] {
        let shown = earliest.map { cutoff in feed.filter { $0.at >= cutoff } } ?? feed
        guard !shown.isEmpty else { return lines }
        func start(_ line: ChatLine) -> Date? {
            switch line.content {
            case .supervision(_, let trace, _, _): return trace.flatMap(Self.lineItems).compactMap(\.ts).min()
            case .backgroundGroup(_, let members, _, _):
                return members.compactMap { member -> Date? in
                    switch member {
                    case .round(let line): return start(line)
                    case .serverFold(let item): return item.ts ?? item.fold?.until
                    case .feed(let item): return item.at
                    }
                }.min()
            case .backgroundFold(let item): return item.ts ?? item.fold?.until
            case .feed(let item): return item.at
            default: return nil
            }
        }
        var out: [ChatLine] = []
        var next = 0
        for line in lines {
            if let at = start(line) {
                while next < shown.count, shown[next].at < at {
                    out.append(.feed(shown[next]))
                    next += 1
                }
            }
            out.append(line)
        }
        while next < shown.count {
            out.append(.feed(shown[next]))
            next += 1
        }
        return out
    }

    /// The permission mode changes the hub recorded (#10297), each at the end of the exchange it happened in, as the
    /// assistant's feed items go (`mergeFeed`): before the first message sent after it, the newest after the last line,
    /// never between a work line and its answer. A change from before `earliest` (the first loaded item, while older
    /// history is still to load) waits for its page instead of piling up at the top; a chat with no lines yet gets none. Ids come from each change's time,
    /// kind and mode, numbered within the same moment, so a list that grows or loses its oldest entry keeps the others'.
    static func mergeModeChanges(_ lines: [ChatLine], _ changes: [APIClient.ModeChange], earliest: Date? = nil) -> [ChatLine] {
        let known: Set<String> = ["set", "restart_done", "restart_failed", "restart_dropped"]
        let shown = changes.filter { c in known.contains(c.kind) && (earliest.map { c.at >= $0 } ?? true) }
            .enumerated().sorted { a, b in a.element.at != b.element.at ? a.element.at < b.element.at : a.offset < b.offset }.map(\.element)
        // nothing to place them by yet: an empty chat keeps its placeholder
        guard !shown.isEmpty, !lines.isEmpty else { return lines }
        var seen: [String: Int] = [:]
        let keyed: [ChatLine] = shown.map { c in
            let base = "mode-\(Int(c.at.timeIntervalSince1970 * 1000))-\(c.kind)-\(c.to ?? "")"
            let n = seen[base, default: 0]
            seen[base] = n + 1
            return .modeChange(id: n == 0 ? base : "\(base)-\(n)", c)
        }
        var out: [ChatLine] = []
        out.reserveCapacity(lines.count + keyed.count)
        var next = 0
        for line in lines {
            if let at = inputTime(line) {
                while next < keyed.count, shown[next].at < at {
                    out.append(keyed[next])
                    next += 1
                }
            }
            out.append(line)
        }
        out.append(contentsOf: keyed[next...])
        return out
    }

    /// The chat's last line that is not a mode change (`mergeModeChanges`): what Retry and the error cards ask about.
    static func lastOfChat(_ lines: [ChatLine]) -> ChatLine? {
        lines.last { if case .modeChange = $0.content { false } else { true } }
    }

    /// Where messages that failed to send go (#6023): one written before a message sent after it goes right before the
    /// first such message (or the day, or the feed card, that came after it), at the end of the exchange it was written
    /// in, as a feed item does (`mergeFeed`). The chat then reads in the order things were written instead of keeping it
    /// under everything sent since. One with nothing after it, one without a time (an outbox from before `createdAt`),
    /// and every message still on its way stay at the end, in the order they were written. `before`: by the id of the
    /// line each goes before, in the order they were written. `writtenAt`: when this phone wrote the messages it sent
    /// (`ChatStore.writtenAt`); a line typed elsewhere goes by the computer's time, two minutes' slack for its clock, so
    /// a near tie leaves the failed message below.
    static func placeFailed(_ lines: [ChatLine], _ pending: [PendingMessage], writtenAt: [String: Date] = [:])
        -> (before: [String: [PendingMessage]], rest: [PendingMessage]) {
        let ordered = pending.enumerated().sorted { a, b in
            let x = a.element.createdAt ?? .distantPast, y = b.element.createdAt ?? .distantPast
            return x != y ? x < y : a.offset < b.offset
        }.map(\.element)
        guard ordered.contains(where: { $0.state == .failed }) else { return ([:], ordered) }
        let after = lines.compactMap { line in placeTime(line, writtenAt).map { (id: line.id, at: $0) } }
        var before: [String: [PendingMessage]] = [:]
        var rest: [PendingMessage] = []
        for msg in ordered {
            guard msg.state == .failed, let at = msg.createdAt, let next = after.first(where: { $0.at > at }) else {
                rest.append(msg)
                continue
            }
            before[next.id, default: []].append(msg)
        }
        return (before, rest)
    }

    /// The unsent messages while the chat is frozen (`ChatView.Frozen`: the user reads history), each where it was drawn
    /// when the freeze began, so nothing moves under the reader: a failed one before the line it sat before then (`at`,
    /// by `frozenKey`: `failedLines` of `placeFailed`), the others at the newest end, in the order they were written. One
    /// whose line is not drawn now, or that failed during the freeze, waits at the end until the freeze lifts. Every one
    /// went to the end before (#1243): an old failed message showed up under the newest ones while the list was pulled,
    /// and went back on release.
    static func placeFrozen(_ lines: [ChatLine], _ pending: [PendingMessage], at: [String: String])
        -> (before: [String: [PendingMessage]], rest: [PendingMessage]) {
        let ordered = pending.enumerated().sorted { a, b in
            let x = a.element.createdAt ?? .distantPast, y = b.element.createdAt ?? .distantPast
            return x != y ? x < y : a.offset < b.offset
        }.map(\.element)
        guard !at.isEmpty else { return ([:], ordered) }
        let drawn = Set(at.values).intersection(lines.map(\.id))
        var before: [String: [PendingMessage]] = [:]
        var rest: [PendingMessage] = []
        for msg in ordered {
            if let line = at[frozenKey(msg)], drawn.contains(line) {
                before[line, default: []].append(msg)
            } else {
                rest.append(msg)
            }
        }
        return (before, rest)
    }

    /// `placeFailed`'s `before` as `placeFrozen` takes it: the line each failed message goes before, by `frozenKey`.
    static func failedLines(_ before: [String: [PendingMessage]]) -> [String: String] {
        before.reduce(into: [:]) { out, entry in
            for msg in entry.value { out[frozenKey(msg)] = entry.key }
        }
    }

    /// What keeps an unsent message the same one through a freeze: when it was written and its words. Its id does not:
    /// a resend gives it a new one (`AppModel.retry`), and a message resent from where it sat must stay there.
    static func frozenKey(_ msg: PendingMessage) -> String {
        "\(msg.createdAt?.timeIntervalSince1970 ?? 0)|\(msg.text)"
    }

    /// Where server-kept `Session.undelivered` messages belong in the timeline (#38509): terminal failures
    /// (`state == "failed"`, including `reason == "receipt_expired"`) with a meaningful timestamp `at` sit right before
    /// the first later line (using `placeTime`, matching `placeFailed`), sorted by `(at, inputIndex)` so equal
    /// timestamps keep server order. Active `waiting` entries, missing or unparseable timestamps (`!at.isMeaningful`),
    /// and failures with no later line stay anchored at the newest end in `rest`, preserving their input order.
    static func placeUndelivered(
        _ lines: [ChatLine],
        _ kept: [UndeliveredMessage],
        writtenAt: [String: Date] = [:]
    ) -> (before: [String: [UndeliveredMessage]], rest: [UndeliveredMessage]) {
        guard kept.contains(where: { $0.gaveUp && $0.at.isMeaningful }) else { return ([:], kept) }
        let after = lines.compactMap { line in placeTime(line, writtenAt).map { (id: line.id, at: $0) } }
        guard !after.isEmpty else { return ([:], kept) }
        let terminal = kept.enumerated().compactMap { index, msg -> (index: Int, at: Date, msg: UndeliveredMessage)? in
            guard msg.gaveUp, msg.at.isMeaningful else { return nil }
            return (index, msg.at, msg)
        }.sorted { a, b in
            a.at != b.at ? a.at < b.at : a.index < b.index
        }
        var before: [String: [UndeliveredMessage]] = [:]
        var placedIndexes = Set<Int>()
        for entry in terminal {
            guard let next = after.first(where: { $0.at > entry.at }) else { continue }
            before[next.id, default: []].append(entry.msg)
            placedIndexes.insert(entry.index)
        }
        let rest = kept.enumerated().compactMap { placedIndexes.contains($0.offset) ? nil : $0.element }
        return (before, rest)
    }

    /// Server-kept undelivered messages while the chat is frozen (`ChatView.Frozen`), keeping each previously placed
    /// failed message before its frozen anchor line (`at`, by `frozenKey`) and leaving all others at the newest end.
    static func placeFrozenUndelivered(
        _ lines: [ChatLine],
        _ kept: [UndeliveredMessage],
        at: [String: String]
    ) -> (before: [String: [UndeliveredMessage]], rest: [UndeliveredMessage]) {
        guard !at.isEmpty else { return ([:], kept) }
        let drawn = Set(at.values).intersection(lines.map(\.id))
        guard !drawn.isEmpty else { return ([:], kept) }
        var before: [String: [UndeliveredMessage]] = [:]
        var placedIndexes = Set<Int>()
        let pinned = kept.enumerated().compactMap { index, msg -> (index: Int, at: Date, line: String, msg: UndeliveredMessage)? in
            guard let line = at[frozenKey(msg)], drawn.contains(line) else { return nil }
            return (index, msg.at.isMeaningful ? msg.at : .distantPast, line, msg)
        }.sorted { a, b in
            a.at != b.at ? a.at < b.at : a.index < b.index
        }
        for entry in pinned {
            before[entry.line, default: []].append(entry.msg)
            placedIndexes.insert(entry.index)
        }
        let rest = kept.enumerated().compactMap { placedIndexes.contains($0.offset) ? nil : $0.element }
        return (before, rest)
    }

    /// `placeUndelivered`'s `before` as `placeFrozenUndelivered` takes it: the line each failed kept message goes before.
    static func failedUndeliveredLines(_ before: [String: [UndeliveredMessage]]) -> [String: String] {
        before.reduce(into: [:]) { out, entry in
            for msg in entry.value { out[frozenKey(msg)] = entry.key }
        }
    }

    /// Stable identity of a server-kept undelivered message through a freeze (retried entries keep the same hub `id`).
    static func frozenKey(_ msg: UndeliveredMessage) -> String {
        "undelivered-" + msg.id
    }

    /// When a line was written, for `placeFailed` and `placeUndelivered`: a top-level message the user sent (this
    /// phone's time for one sent from it), a day's header, a feed card, or a mode change; nil for folded-round
    /// children, non-meaningful sentinel timestamps (Go zero / epoch / pre-2000), and every other line so failed
    /// bubbles never split a folded block or anchor on sentinel dates.
    private static func placeTime(_ line: ChatLine, _ writtenAt: [String: Date]) -> Date? {
        guard !line.inFoldedRound else { return nil }
        func sent(_ i: Item) -> Date? {
            if let id = i.clientMsgID?.uppercased(), let at = writtenAt[id] { return at.isMeaningful ? at : nil }
            guard let ts = i.ts, ts.isMeaningful else { return nil }
            return ts.addingTimeInterval(-120)
        }
        switch line.content {
        case .row(.user(let i)): return sent(i)
        case .row(.image(let i)) where i.role == "user": return sent(i)
        case .userImages(_, let items): return items.lazy.compactMap(sent).first
        case .day(let d): return d.isMeaningful ? d : nil
        case .feed(let f): return f.at.isMeaningful ? f.at : nil
        case .modeChange(_, let c): return c.at.isMeaningful ? c.at : nil
        default: return nil
        }
    }

    /// When a line the user sent was sent, or when a folded round began (its input: a folded round has no top-level
    /// input, and without its time the older feed cards around it went below it, #24154); nil for every other line.
    private static func inputTime(_ line: ChatLine) -> Date? {
        switch line.content {
        case .row(.user(let i)): i.ts
        case .row(.image(let i)) where i.role == "user": i.ts
        case .userImages(_, let items): items.first?.ts
        case .supervision(_, let trace, _, _): trace.flatMap(Self.lineItems).compactMap(\.ts).min()
        case .backgroundGroup(_, let members, _, _):
            members.compactMap { member -> Date? in
                switch member {
                case .round(let line):
                    if case .supervision(_, let trace, _, _) = line.content {
                        return trace.flatMap(Self.lineItems).compactMap(\.ts).min()
                    }
                    return nil
                case .serverFold(let item): return item.ts ?? item.fold?.until
                case .feed(let item): return item.at
                }
            }.min()
        case .backgroundFold(let item): item.ts ?? item.fold?.until
        default: nil
        }
    }

    /// The line's transcript items. A closed round draws none of its own, and its inputs must still resolve feed anchors.
    private static func coveredItems(_ line: ChatLine) -> [Item] {
        switch line.content {
        case .supervision(_, let trace, _, _): return trace.flatMap(coveredItems)
        case .backgroundGroup(_, let members, _, _):
            return members.flatMap { member -> [Item] in
                if case .round(let round) = member { return coveredItems(round) }
                if case .serverFold(let item) = member { return [item] }
                return []
            }
        default: return lineItems(line)
        }
    }

    /// What opened the line's exchange when no message did. A round's lines keep the place of the round, open or folded.
    /// Folded background activity opens one of its own with the first thing it holds.
    private static func opening(_ line: ChatLine) -> ChatLine.ExchangeOpening? {
        if line.inFoldedRound { return nil }
        switch line.content {
        case .backgroundFold, .backgroundGroup:
            return coveredItems(line).first.map {
                .init(itemID: $0.id, seq: $0.effectiveCausalSeq, at: inputTime(line), wake: true)
            }
        default: return line.exchangeOpening
        }
    }

    /// When the exchange each line opens began; nil for a line inside one. The first line of the `complete` transcript
    /// opens one whatever it is. While earlier pages can still load, work without its message at the window's edge
    /// began on one of them, so its first loaded step is no start.
    private static func exchangeStarts(_ lines: [ChatLine], complete: Bool) -> [Date?] {
        var current: ChatLine.ExchangeOpening?
        var started = false
        return lines.map { line in
            let input = inputTime(line), first = !started
            if input != nil || time(line) != nil { started = true }
            if let input {
                current = nil
                return input
            }
            if let opening = opening(line), opening != current {
                current = opening
                return !first || complete || opening.wake ? opening.at : nil
            }
            return first && complete ? time(line) : nil
        }
    }
}
