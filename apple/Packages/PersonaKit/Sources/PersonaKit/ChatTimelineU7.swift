import Foundation

/// U7 chat timeline causal ordering and convergence (`docs/review/ux-invariants.md`,
/// `spec/fixtures/chat-timeline/README.md`, `docs/protocol/protocol.md` "Chat feed causal anchors").
///
/// Pure deterministic model shared by the live Apple Assistant feed/transcript timeline and the cross-client
/// contract replay: effective causal sequence, unified nanosecond/millisecond time key with Unknown timestamps,
/// unanchored/missing-anchor hold, anchor resolution, settled fallback, clear floor clipping (exclusive wire
/// `clear_floor_seq` + 1 mapping), branch rewind keep/defer/retire with deferred promotion, scope/before-clear
/// reconciliation, non-resurrection, the bounded anchor window, optimistic echo reconciliation and out-of-band
/// surface separation. Every rule mirrors the merged Web reference (`web/src/lib/chat-timeline-u7.ts`) and the
/// shared fixture reference replay (`scripts/test/test_chat_timeline_fixtures.py`).
public nonisolated enum U7 {
    public static let defaultAnchorWindowLimit = 512
    /// Explicit upper bound for the per-conversation deferred branch-rewind card buffer, aligned with the merged Web
    /// client's `MAX_FEED_ITEMS = 2000`. Overflow evicts the oldest deferred entries deterministically.
    public static let defaultDeferredLimit = 2000

    // MARK: - Ordered collection preserving insertion order

    /// Insertion-ordered map mirroring the JavaScript Map / Python dict iteration order the contract replay uses.
    public struct OrderedMap<Key: Hashable, Value> {
        private var order: [Key] = []
        private var storage: [Key: Value] = [:]

        public init() {}

        public init(_ pairs: [(Key, Value)]) {
            for (key, value) in pairs { self[key] = value }
        }

        public var count: Int { order.count }
        public var isEmpty: Bool { order.isEmpty }
        public var keys: [Key] { order }
        public var values: [Value] { order.compactMap { storage[$0] } }
        public var entries: [(key: Key, value: Value)] {
            order.compactMap { key in storage[key].map { (key, $0) } }
        }

        public subscript(key: Key) -> Value? {
            get { storage[key] }
            set {
                if let value = newValue {
                    if storage[key] == nil { order.append(key) }
                    storage[key] = value
                } else if storage.removeValue(forKey: key) != nil {
                    order.removeAll { $0 == key }
                }
            }
        }

        public func has(_ key: Key) -> Bool { storage[key] != nil }
        public func contains(_ key: Key) -> Bool { storage[key] != nil }

        public mutating func removeAll() {
            order.removeAll()
            storage.removeAll()
        }

        public mutating func keep(where include: (Key, Value) -> Bool) {
            var next = OrderedMap<Key, Value>()
            for key in order {
                guard let value = storage[key] else { continue }
                if include(key, value) { next[key] = value }
            }
            self = next
        }
    }


    // MARK: - Timestamps and values

    /// Positive-integer wire inputs; absent, zero, negative, malformed or out-of-range values are nil.
    public static func positive(_ value: Int64?) -> Int64? {
        guard let value, value > 0 else { return nil }
        return value
    }

    public static func nonEmpty(_ value: String?) -> String? {
        guard let value, !value.isEmpty else { return nil }
        return value
    }

    /// Unified nanosecond/millisecond time key. Bucket 0 is known, bucket 1 is Unknown (sorts after every known time).
    public struct Timestamp: Hashable, Sendable {
        public var atNs: Int64?
        public var atMs: Int64?

        public init(atNs: Int64? = nil, atMs: Int64? = nil) {
            self.atNs = atNs
            self.atMs = atMs
        }

        /// A live `Date` at nanosecond resolution; invalid or pre-epoch dates are Unknown.
        public init(date: Date?) {
            guard let date else { return }
            let seconds = date.timeIntervalSince1970
            guard seconds > 0, seconds < 9_000_000_000 else { return }
            let ns = Int64((seconds * 1_000_000_000).rounded())
            if ns > 0 { atNs = ns }
            let ms = Int64((seconds * 1_000).rounded())
            if ms > 0 { atMs = ms }
        }

        public var key: (bucket: Int, valueNs: Int128) {
            if let ns = atNs, ns > 0 { return (0, Int128(ns)) }
            if let ms = atMs, ms > 0 { return (0, Int128(ms) * 1_000_000) }
            return (1, 0)
        }
    }

    public struct Anchor: Hashable, Sendable {
        public var id: String
        public var causalSeq: Int64

        public init(id: String, causalSeq: Int64) {
            self.id = id
            self.causalSeq = causalSeq
        }
    }

    public enum Role: String, Codable, Hashable, Sendable {
        case user
        case assistant
    }

    public struct OutOfBand: Codable, Hashable, Sendable {
        public var surface: String
        public var id: String

        public init(surface: String, id: String) {
            self.surface = surface
            self.id = id
        }
    }

    public struct HubInfo: Codable, Hashable, Sendable {
        public var causalFields: Bool
        public var clockSkew: String?

        public init(causalFields: Bool, clockSkew: String? = nil) {
            self.causalFields = causalFields
            self.clockSkew = clockSkew
        }

        enum CodingKeys: String, CodingKey {
            case causalFields = "causal_fields"
            case clockSkew = "clock_skew"
        }
    }

    // MARK: - Contract records

    private static func lenientInt64<K: CodingKey>(_ container: KeyedDecodingContainer<K>, _ key: K) -> Int64? {
        guard let value = try? container.decodeIfPresent(Int64.self, forKey: key) else { return nil }
        return value
    }

    private static func lenientString<K: CodingKey>(_ container: KeyedDecodingContainer<K>, _ key: K) -> String? {
        guard let value = try? container.decodeIfPresent(String.self, forKey: key) else { return nil }
        return value
    }

    private static func optional<T: Decodable, K: CodingKey>(
        _ container: KeyedDecodingContainer<K>, _ key: K, _ type: T.Type
    ) -> T? {
        (try? container.decodeIfPresent(type, forKey: key)) ?? nil
    }

    public struct Item: Codable, Hashable, Sendable, Identifiable {
        public var id: String
        public var role: Role
        public var turn: Int64
        public var causalSeq: Int64?
        public var turnID: String?
        public var atNs: Int64?
        public var atMs: Int64?

        public init(
            id: String, role: Role, turn: Int64, causalSeq: Int64? = nil, turnID: String? = nil,
            atNs: Int64? = nil, atMs: Int64? = nil
        ) {
            self.id = id
            self.role = role
            self.turn = turn
            self.causalSeq = causalSeq
            self.turnID = turnID
            self.atNs = atNs
            self.atMs = atMs
        }

        /// Live record built from the Apple transcript timestamp.
        public init(
            id: String, role: Role, turn: Int64, causalSeq: Int64? = nil, turnID: String? = nil,
            date: Date?
        ) {
            let ts = Timestamp(date: date)
            self.init(
                id: id, role: role, turn: turn, causalSeq: causalSeq, turnID: turnID,
                atNs: ts.atNs, atMs: ts.atMs
            )
        }

        enum CodingKeys: String, CodingKey {
            case id, role, turn
            case causalSeq = "causal_seq"
            case turnID = "turn_id"
            case atNs = "at_ns"
            case atMs = "at_ms"
        }

        public init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            id = try c.decode(String.self, forKey: .id)
            role = (try c.decode(String.self, forKey: .role)) == "user" ? .user : .assistant
            turn = try c.decode(Int64.self, forKey: .turn)
            causalSeq = U7.lenientInt64(c, .causalSeq)
            turnID = U7.lenientString(c, .turnID)
            atNs = U7.lenientInt64(c, .atNs)
            atMs = U7.lenientInt64(c, .atMs)
        }

        public var timestamp: Timestamp { Timestamp(atNs: atNs, atMs: atMs) }
    }

    public struct FeedCard: Codable, Hashable, Sendable, Identifiable {
        public var id: String
        public var kind: String?
        public var causalSeq: Int64?
        public var causalEpoch: Int64?
        public var turnID: String?
        public var afterItemID: String?
        public var atNs: Int64?
        public var atMs: Int64?

        public init(
            id: String, kind: String? = nil, causalSeq: Int64? = nil, causalEpoch: Int64? = nil,
            turnID: String? = nil, afterItemID: String? = nil, atNs: Int64? = nil, atMs: Int64? = nil
        ) {
            self.id = id
            self.kind = kind
            self.causalSeq = causalSeq
            self.causalEpoch = causalEpoch
            self.turnID = turnID
            self.afterItemID = afterItemID
            self.atNs = atNs
            self.atMs = atMs
        }

        /// Live record built from the Apple feed timestamp.
        public init(
            id: String, kind: String? = nil, causalSeq: Int64? = nil, causalEpoch: Int64? = nil,
            turnID: String? = nil, afterItemID: String? = nil, date: Date?
        ) {
            let ts = Timestamp(date: date)
            self.init(
                id: id, kind: kind, causalSeq: causalSeq, causalEpoch: causalEpoch,
                turnID: turnID, afterItemID: afterItemID, atNs: ts.atNs, atMs: ts.atMs
            )
        }

        enum CodingKeys: String, CodingKey {
            case id, kind
            case causalSeq = "causal_seq"
            case causalEpoch = "causal_epoch"
            case turnID = "turn_id"
            case afterItemID = "after_item_id"
            case atNs = "at_ns"
            case atMs = "at_ms"
        }

        public init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            id = try c.decode(String.self, forKey: .id)
            kind = U7.lenientString(c, .kind)
            causalSeq = U7.lenientInt64(c, .causalSeq)
            causalEpoch = U7.lenientInt64(c, .causalEpoch)
            turnID = U7.lenientString(c, .turnID)
            afterItemID = U7.lenientString(c, .afterItemID)
            atNs = U7.lenientInt64(c, .atNs)
            atMs = U7.lenientInt64(c, .atMs)
        }

        public var timestamp: Timestamp { Timestamp(atNs: atNs, atMs: atMs) }

        public var hasCausalFields: Bool {
            U7.hasCausalFields(
                turnID: turnID, afterItemID: afterItemID, causalSeq: causalSeq, causalEpoch: causalEpoch
            )
        }
    }

    public struct OptimisticBubble: Codable, Hashable, Sendable, Identifiable {
        public var id: String
        public var echoOf: String
        public var turn: Int64
        public var causalSeq: Int64?
        public var atNs: Int64?
        public var atMs: Int64?

        public init(
            id: String, echoOf: String, turn: Int64, causalSeq: Int64? = nil,
            atNs: Int64? = nil, atMs: Int64? = nil
        ) {
            self.id = id
            self.echoOf = echoOf
            self.turn = turn
            self.causalSeq = causalSeq
            self.atNs = atNs
            self.atMs = atMs
        }

        enum CodingKeys: String, CodingKey {
            case id, turn
            case echoOf = "echo_of"
            case causalSeq = "causal_seq"
            case atNs = "at_ns"
            case atMs = "at_ms"
        }

        public init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            id = try c.decode(String.self, forKey: .id)
            echoOf = try c.decode(String.self, forKey: .echoOf)
            turn = try c.decode(Int64.self, forKey: .turn)
            causalSeq = U7.lenientInt64(c, .causalSeq)
            atNs = U7.lenientInt64(c, .atNs)
            atMs = U7.lenientInt64(c, .atMs)
        }

        public var timestamp: Timestamp { Timestamp(atNs: atNs, atMs: atMs) }
    }

    public struct Replacement: Codable, Hashable, Sendable {
        public var items: [Item]
        public var cards: [FeedCard]

        public init(items: [Item] = [], cards: [FeedCard] = []) {
            self.items = items
            self.cards = cards
        }

        enum CodingKeys: String, CodingKey { case items, cards }

        public init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            items = U7.optional(c, .items, [Item].self) ?? []
            cards = U7.optional(c, .cards, [FeedCard].self) ?? []
        }
    }

    public struct Initial: Codable, Hashable, Sendable {
        public var transcript: [Item]
        public var feed: [FeedCard]
        public var held: [String]?
        public var resolved: [String]
        public var settled: [String]
        public var clearFloor: Int64
        public var optimistic: [OptimisticBubble]
        public var outOfBand: [OutOfBand]
        public var beforeClear: Bool

        public init(
            transcript: [Item] = [], feed: [FeedCard] = [], held: [String]? = nil,
            resolved: [String] = [], settled: [String] = [], clearFloor: Int64 = 0,
            optimistic: [OptimisticBubble] = [], outOfBand: [OutOfBand] = [], beforeClear: Bool = false
        ) {
            self.transcript = transcript
            self.feed = feed
            self.held = held
            self.resolved = resolved
            self.settled = settled
            self.clearFloor = clearFloor
            self.optimistic = optimistic
            self.outOfBand = outOfBand
            self.beforeClear = beforeClear
        }

        enum CodingKeys: String, CodingKey {
            case transcript, feed, held, resolved, settled, optimistic
            case clearFloor = "clear_floor"
            case outOfBand = "out_of_band"
            case beforeClear = "before_clear"
        }

        public init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            transcript = U7.optional(c, .transcript, [Item].self) ?? []
            feed = U7.optional(c, .feed, [FeedCard].self) ?? []
            held = U7.optional(c, .held, [String].self)
            resolved = U7.optional(c, .resolved, [String].self) ?? []
            settled = U7.optional(c, .settled, [String].self) ?? []
            let floor = U7.lenientInt64(c, .clearFloor) ?? 0
            clearFloor = floor >= 0 ? floor : 0
            optimistic = U7.optional(c, .optimistic, [OptimisticBubble].self) ?? []
            outOfBand = U7.optional(c, .outOfBand, [OutOfBand].self) ?? []
            beforeClear = U7.optional(c, .beforeClear, Bool.self) ?? false
        }
    }

    // MARK: - Events

    public struct Event: Decodable, Sendable {
        public struct ScopeSwitch: Sendable {
            public var reason: String
            public var items: [Item]?
            public var beforeClear: Bool?
            public var earlierHistoryPending: Bool?
        }

        public enum Kind: Sendable {
            case hubEmitsFeed(card: FeedCard)
            case nodeEmitsUserItem(item: Item)
            case nodeEmitsAssistantItem(item: Item)
            case deliverWsFeed(id: String)
            case deliverWsItem(id: String)
            case disconnect
            case reconnect
            case catchUpFeed(ids: [String])
            case catchUpItems(ids: [String])
            case prependTranscriptPage(items: [Item], earlierHistoryPending: Bool?)
            case prependFeedPage(cards: [FeedCard])
            case deliverOptimisticBubble(bubble: OptimisticBubble)
            case userSendAccepted(id: String)
            case echoUserItem(item: Item)
            case resolveAnchor(id: String)
            case settleFallback(id: String)
            case clearFloor(seq: Int64)
            case branchRewind(toTurn: Int64, replacement: Replacement, earlierHistoryPending: Bool?)
            case enterBeforeClear
            case leaveBeforeClear(earlierHistoryPending: Bool?)
            case scopeSwitch(ScopeSwitch)
            case trimTranscriptPrefix(removeIDs: [String], addItems: [Item]?, earlierHistoryPending: Bool?)
            case renderTimeline
        }

        public var checkpoint: String?
        public var kind: Kind

        public init(checkpoint: String? = nil, kind: Kind) {
            self.checkpoint = checkpoint
            self.kind = kind
        }

        enum CodingKeys: String, CodingKey {
            case type, checkpoint, card, item, id, ids, items, cards, bubble, seq
            case toTurn = "to_turn"
            case replacement, reason
            case beforeClear = "before_clear"
            case earlierHistoryPending = "earlier_history_pending"
            case removeIDs = "remove_ids"
            case addItems = "add_items"
        }

        public init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            let type = try c.decode(String.self, forKey: .type)
            checkpoint = U7.lenientString(c, .checkpoint)
            let pending: Bool? = U7.optional(c, .earlierHistoryPending, Bool.self)
            switch type {
            case "hub_emits_feed":
                kind = .hubEmitsFeed(card: try c.decode(FeedCard.self, forKey: .card))
            case "node_emits_user_item":
                kind = .nodeEmitsUserItem(item: try c.decode(Item.self, forKey: .item))
            case "node_emits_assistant_item":
                kind = .nodeEmitsAssistantItem(item: try c.decode(Item.self, forKey: .item))
            case "deliver_ws_feed":
                kind = .deliverWsFeed(id: try c.decode(String.self, forKey: .id))
            case "deliver_ws_item":
                kind = .deliverWsItem(id: try c.decode(String.self, forKey: .id))
            case "disconnect":
                kind = .disconnect
            case "reconnect":
                kind = .reconnect
            case "catch_up_feed":
                kind = .catchUpFeed(ids: try c.decode([String].self, forKey: .ids))
            case "catch_up_items":
                kind = .catchUpItems(ids: try c.decode([String].self, forKey: .ids))
            case "prepend_transcript_page":
                kind = .prependTranscriptPage(items: try c.decode([Item].self, forKey: .items), earlierHistoryPending: pending)
            case "prepend_feed_page":
                kind = .prependFeedPage(cards: try c.decode([FeedCard].self, forKey: .cards))
            case "deliver_optimistic_bubble":
                kind = .deliverOptimisticBubble(bubble: try c.decode(OptimisticBubble.self, forKey: .bubble))
            case "user_send_accepted":
                kind = .userSendAccepted(id: try c.decode(String.self, forKey: .id))
            case "echo_user_item":
                kind = .echoUserItem(item: try c.decode(Item.self, forKey: .item))
            case "resolve_anchor":
                kind = .resolveAnchor(id: try c.decode(String.self, forKey: .id))
            case "settle_fallback":
                kind = .settleFallback(id: try c.decode(String.self, forKey: .id))
            case "clear_floor":
                kind = .clearFloor(seq: try c.decode(Int64.self, forKey: .seq))
            case "branch_rewind":
                kind = .branchRewind(
                    toTurn: try c.decode(Int64.self, forKey: .toTurn),
                    replacement: try c.decode(Replacement.self, forKey: .replacement),
                    earlierHistoryPending: pending
                )
            case "enter_before_clear":
                kind = .enterBeforeClear
            case "leave_before_clear":
                kind = .leaveBeforeClear(earlierHistoryPending: pending)
            case "scope_switch":
                kind = .scopeSwitch(ScopeSwitch(
                    reason: try c.decode(String.self, forKey: .reason),
                    items: U7.optional(c, .items, [Item].self),
                    beforeClear: U7.optional(c, .beforeClear, Bool.self),
                    earlierHistoryPending: pending
                ))
            case "trim_transcript_prefix":
                kind = .trimTranscriptPrefix(
                    removeIDs: try c.decode([String].self, forKey: .removeIDs),
                    addItems: U7.optional(c, .addItems, [Item].self),
                    earlierHistoryPending: pending
                )
            case "render_timeline":
                kind = .renderTimeline
            default:
                throw DecodingError.dataCorruptedError(
                    forKey: .type, in: c, debugDescription: "Unknown U7 event type \(type)"
                )
            }
        }
    }

    // MARK: - Effective causal sequence and ordering

    /// Positive integer causal_seq when present, otherwise the 1-based turn; 0 when neither is positive.
    public static func effectiveCausalSeq(causalSeq: Int64?, turn: Int64?) -> Int64 {
        positive(causalSeq) ?? positive(turn) ?? 0
    }

    public static func itemCausalSeq(_ item: Item) -> Int64 {
        effectiveCausalSeq(causalSeq: item.causalSeq, turn: item.turn)
    }

    public static func itemCausalSeq(_ bubble: OptimisticBubble) -> Int64 {
        effectiveCausalSeq(causalSeq: bubble.causalSeq, turn: bubble.turn)
    }

    /// Whether a feed entry carries any optional causal anchor field.
    public static func hasCausalFields(
        turnID: String?, afterItemID: String?, causalSeq: Int64?, causalEpoch: Int64?
    ) -> Bool {
        nonEmpty(turnID) != nil || nonEmpty(afterItemID) != nil
            || positive(causalSeq) != nil || positive(causalEpoch) != nil
    }

    /// Wire `clear_floor_seq` is an exclusive lower bound; the contract's inclusive minimum kept effective causal
    /// sequence is `clear_floor_seq + 1` when a clear floor is active, and 0 when none is present.
    public static func clearFloorInclusive(_ wireClearFloorSeq: Int64?) -> Int64 {
        guard let value = wireClearFloorSeq, value >= 0 else { return 0 }
        return value == Int64.max ? Int64.max : value + 1
    }

    public static func compareTime(idA: String, _ a: Timestamp, idB: String, _ b: Timestamp) -> Int {
        let ka = a.key
        let kb = b.key
        if ka.bucket != kb.bucket { return ka.bucket < kb.bucket ? -1 : 1 }
        if ka.valueNs != kb.valueNs { return ka.valueNs < kb.valueNs ? -1 : 1 }
        if idA != idB { return idA < idB ? -1 : 1 }
        return 0
    }

    private struct OrderCandidate {
        var id: String
        var roleRank: Int
        var causalSeq: Int64
        var timestamp: Timestamp
    }

    private static func compareCausal(_ a: OrderCandidate, _ b: OrderCandidate) -> Int {
        if a.causalSeq != b.causalSeq { return a.causalSeq < b.causalSeq ? -1 : 1 }
        if a.roleRank != b.roleRank { return a.roleRank < b.roleRank ? -1 : 1 }
        return compareTime(idA: a.id, a.timestamp, idB: b.id, b.timestamp)
    }

    private static func compareWallClock(_ a: OrderCandidate, _ b: OrderCandidate) -> Int {
        compareTime(idA: a.id, a.timestamp, idB: b.id, b.timestamp)
    }

    private static func compareTranscriptItems(_ a: Item, _ b: Item) -> Bool {
        let seqA = itemCausalSeq(a)
        let seqB = itemCausalSeq(b)
        if seqA != seqB { return seqA < seqB }
        let rankA = a.role == .user ? 0 : 1
        let rankB = b.role == .user ? 0 : 1
        if rankA != rankB { return rankA < rankB }
        return compareTime(idA: a.id, a.timestamp, idB: b.id, b.timestamp) < 0
    }

    // MARK: - Projected entries

    public struct ProjectedEntry: Hashable, Sendable, Identifiable {
        public var id: String
        public var role: Role
        public var turn: Int64?
        public var causalSeq: Int64?
        public var atNs: Int64?
        public var atMs: Int64?
        /// Other transcript item ids covered by this entry mapped to their effective causal sequence.
        public var anchors: [Anchor]

        public init(
            id: String, role: Role, turn: Int64? = nil, causalSeq: Int64? = nil,
            atNs: Int64? = nil, atMs: Int64? = nil, anchors: [Anchor] = []
        ) {
            self.id = id
            self.role = role
            self.turn = turn
            self.causalSeq = causalSeq
            self.atNs = atNs
            self.atMs = atMs
            self.anchors = anchors
        }

        public var effectiveCausalSeq: Int64 {
            U7.effectiveCausalSeq(causalSeq: causalSeq, turn: turn)
        }

        public var timestamp: Timestamp { Timestamp(atNs: atNs, atMs: atMs) }
    }

    public struct AnchorTarget: Hashable, Sendable {
        public var entryID: String
        public var causalSeq: Int64
    }

    public struct ProjectInput: Sendable {
        public var hubCausal: Bool
        public var transcript: [ProjectedEntry]
        public var cards: [FeedCard]
        public var optimistic: [OptimisticBubble]
        public var clearFloor: Int64
        public var resolved: Set<String>
        public var settled: Set<String>

        public init(
            hubCausal: Bool, transcript: [ProjectedEntry], cards: [FeedCard],
            optimistic: [OptimisticBubble] = [], clearFloor: Int64 = 0,
            resolved: Set<String> = [], settled: Set<String> = []
        ) {
            self.hubCausal = hubCausal
            self.transcript = transcript
            self.cards = cards
            self.optimistic = optimistic
            self.clearFloor = clearFloor
            self.resolved = resolved
            self.settled = settled
        }
    }

    public struct ProjectResult: Sendable {
        public var order: [String]
        public var held: [String]
        public var clipped: [String]
        public var effectiveCausalSeq: [String: Int64]
    }

    public static func buildAnchorIndex(_ entries: [ProjectedEntry]) -> [String: AnchorTarget] {
        var index: [String: AnchorTarget] = [:]
        for entry in entries {
            let entrySeq = entry.effectiveCausalSeq
            if index[entry.id] == nil { index[entry.id] = AnchorTarget(entryID: entry.id, causalSeq: entrySeq) }
            for anchor in entry.anchors where index[anchor.id] == nil {
                index[anchor.id] = AnchorTarget(entryID: entry.id, causalSeq: anchor.causalSeq)
            }
        }
        return index
    }

    public static func projectEntries(_ input: ProjectInput) -> ProjectResult {
        let clearFloor = input.clearFloor
        let visibleTranscript = input.transcript.filter { $0.effectiveCausalSeq >= clearFloor }
        let anchors = buildAnchorIndex(visibleTranscript)
        let maxUserSeq: Int64 = {
            var maxSeq: Int64 = 0
            for entry in input.transcript where entry.role == .user {
                let seq = entry.effectiveCausalSeq
                if seq >= clearFloor && seq > maxSeq { maxSeq = seq }
            }
            return maxSeq
        }()
        let resolved = input.resolved
        let settled = input.settled
        var candidates: [OrderCandidate] = []
        candidates.reserveCapacity(input.transcript.count + input.optimistic.count + input.cards.count)
        var effective: [String: Int64] = [:]
        var clipped: [String] = []

        for entry in input.transcript {
            let causal = entry.effectiveCausalSeq
            if causal < clearFloor {
                clipped.append(entry.id)
                continue
            }
            effective[entry.id] = causal
            candidates.append(OrderCandidate(
                id: entry.id, roleRank: entry.role == .user ? 0 : 1,
                causalSeq: causal, timestamp: entry.timestamp
            ))
        }
        for bubble in input.optimistic {
            let causal = itemCausalSeq(bubble)
            if causal < clearFloor {
                clipped.append(bubble.id)
                continue
            }
            effective[bubble.id] = causal
            candidates.append(OrderCandidate(
                id: bubble.id, roleRank: 0, causalSeq: causal, timestamp: bubble.timestamp
            ))
        }

        var cardByID = OrderedMap<String, FeedCard>()
        for card in input.cards { cardByID[card.id] = card }
        func anchorSeqFor(_ card: FeedCard) -> Int64 {
            if let anchorID = nonEmpty(card.afterItemID), let target = anchors[anchorID] {
                return target.causalSeq
            }
            return positive(card.causalSeq) ?? 0
        }
        if input.hubCausal {
            for cardID in resolved.sorted() {
                guard let card = cardByID[cardID] else { continue }
                let causal = anchorSeqFor(card)
                effective[cardID] = causal
                if causal < clearFloor {
                    clipped.append(cardID)
                    continue
                }
                candidates.append(OrderCandidate(id: cardID, roleRank: 2, causalSeq: causal, timestamp: card.timestamp))
            }
            for cardID in settled.sorted() {
                guard let card = cardByID[cardID] else { continue }
                let causal = resolved.contains(cardID) ? anchorSeqFor(card) : maxUserSeq
                effective[cardID] = causal
                if causal < clearFloor {
                    clipped.append(cardID)
                    continue
                }
                candidates.append(OrderCandidate(id: cardID, roleRank: 2, causalSeq: causal, timestamp: card.timestamp))
            }
        } else {
            for cardID in cardByID.keys.sorted() {
                guard let card = cardByID[cardID] else { continue }
                let causal = anchorSeqFor(card)
                effective[cardID] = causal
                if causal < clearFloor {
                    clipped.append(cardID)
                    continue
                }
                candidates.append(OrderCandidate(id: cardID, roleRank: 0, causalSeq: causal, timestamp: card.timestamp))
            }
        }

        let ordered: [OrderCandidate]
        if input.hubCausal {
            ordered = candidates.sorted { compareCausal($0, $1) < 0 }
        } else {
            ordered = candidates.sorted { compareWallClock($0, $1) < 0 }
        }
        let held: [String]
        if input.hubCausal {
            held = cardByID.keys.filter { !resolved.contains($0) && !settled.contains($0) }.sorted()
        } else {
            held = []
        }
        return ProjectResult(
            order: ordered.map(\.id), held: held, clipped: clipped, effectiveCausalSeq: effective
        )
    }

    // MARK: - Branch rewind

    public struct RewindContext: Hashable, Sendable {
        public var toTurn: Int64
        public var anchorCausalSeqs: OrderedMap<String, Int64>
        /// Bounded anchor window in oldest-to-newest order (historical ids first, then the live window).
        public var visibleItemIDs: [String]
        public var removedItemIDs: Set<String>
        public var removedTurnIDs: Set<String>
        public var retiredCardIDs: Set<String>
        public var removedItemIDsTruncated: Bool
        public var removedTurnIDsTruncated: Bool
        public var retiredCardIDsTruncated: Bool
        public var survivingTurnIDs: Set<String>
        public var visibleTranscriptMinSeq: Int64?
        public var earlierHistoryPending: Bool
        public var replacementCards: [FeedCard]
        /// Live-only pre-rewrite causal generation; cards carrying a newer causal_epoch are post-rewrite replacements.
        public var rewriteEpoch: Int64?

        public init(
            toTurn: Int64, anchorCausalSeqs: OrderedMap<String, Int64>, visibleItemIDs: [String],
            removedItemIDs: Set<String>, removedTurnIDs: Set<String>, retiredCardIDs: Set<String>,
            removedItemIDsTruncated: Bool = false, removedTurnIDsTruncated: Bool = false,
            retiredCardIDsTruncated: Bool = false, survivingTurnIDs: Set<String> = [],
            visibleTranscriptMinSeq: Int64? = nil, earlierHistoryPending: Bool = false,
            replacementCards: [FeedCard] = [], rewriteEpoch: Int64? = nil
        ) {
            self.toTurn = toTurn
            self.anchorCausalSeqs = anchorCausalSeqs
            self.visibleItemIDs = visibleItemIDs
            self.removedItemIDs = removedItemIDs
            self.removedTurnIDs = removedTurnIDs
            self.retiredCardIDs = retiredCardIDs
            self.removedItemIDsTruncated = removedItemIDsTruncated
            self.removedTurnIDsTruncated = removedTurnIDsTruncated
            self.retiredCardIDsTruncated = retiredCardIDsTruncated
            self.survivingTurnIDs = survivingTurnIDs
            self.visibleTranscriptMinSeq = visibleTranscriptMinSeq
            self.earlierHistoryPending = earlierHistoryPending
            self.replacementCards = replacementCards
            self.rewriteEpoch = rewriteEpoch
        }
    }

    public enum RewindVerdict: String, Sendable {
        case keep
        case `defer`
        case retire
    }

    public static func retractionEvidenceIncomplete(_ rewind: RewindContext, limit: Int) -> Bool {
        rewind.removedItemIDsTruncated || rewind.removedTurnIDsTruncated || rewind.retiredCardIDsTruncated
            || rewind.removedItemIDs.count > limit || rewind.removedTurnIDs.count > limit
            || rewind.retiredCardIDs.count > limit
    }

    /// Three-state branch-rewind verdict. Never compares a card's independent feed causal_seq with transcript to_turn.
    public static func rewindVerdict(
        _ card: FeedCard, rewind: RewindContext, limit: Int = defaultAnchorWindowLimit
    ) -> RewindVerdict {
        if rewind.replacementCards.contains(where: { $0.id == card.id }) { return .keep }
        let anchor = nonEmpty(card.afterItemID)
        let turnID = nonEmpty(card.turnID)
        if let anchor, rewind.removedItemIDs.contains(anchor) { return .retire }
        if let turnID, rewind.removedTurnIDs.contains(turnID) || rewind.removedItemIDs.contains(turnID) {
            return .retire
        }
        let postRewriteReplacement: Bool = {
            guard let rewriteEpoch = rewind.rewriteEpoch, let epoch = positive(card.causalEpoch) else {
                return false
            }
            return epoch > rewriteEpoch
        }()
        if rewind.retiredCardIDs.contains(card.id) {
            return postRewriteReplacement ? .keep : .retire
        }
        if postRewriteReplacement { return .keep }
        guard let anchor else {
            if let turnID, rewind.visibleItemIDs.contains(turnID) || rewind.survivingTurnIDs.contains(turnID) {
                return .keep
            }
            if turnID != nil, retractionEvidenceIncomplete(rewind, limit: limit) {
                return rewind.earlierHistoryPending ? .defer : .retire
            }
            return .keep
        }
        if let anchorSeq = rewind.anchorCausalSeqs[anchor] {
            return anchorSeq > rewind.toTurn ? .retire : .keep
        }
        if rewind.visibleItemIDs.contains(anchor) { return .keep }
        return .defer
    }

    private static func limitStringSet(_ values: Set<String>, limit: Int) -> Set<String> {
        if values.count <= limit { return values }
        let list = values.sorted()
        return Set(list.suffix(limit))
    }

    /// Enforce the explicit constant bound on every rewind anchor/retraction collection, recording overflow.
    public static func boundRewind(
        _ context: RewindContext, limit: Int, priorityTurnIDs: Set<String>? = nil
    ) -> RewindContext {
        let visible = context.visibleItemIDs.count > limit
            ? Array(context.visibleItemIDs.suffix(limit))
            : context.visibleItemIDs
        var anchorCausalSeqs = context.anchorCausalSeqs
        if anchorCausalSeqs.count > limit {
            var bounded = OrderedMap<String, Int64>()
            for id in visible {
                if bounded.count >= limit { break }
                if let seq = anchorCausalSeqs[id] { bounded[id] = seq }
            }
            if bounded.count < limit {
                let remaining = anchorCausalSeqs.entries.filter { !bounded.contains($0.key) }
                let room = limit - bounded.count
                for entry in remaining.suffix(room) where bounded.count < limit {
                    bounded[entry.key] = entry.value
                }
            }
            anchorCausalSeqs = bounded
        }
        func limitFlagged(
            _ values: Set<String>, already: Bool
        ) -> (ids: Set<String>, truncated: Bool) {
            if values.count <= limit { return (values, already) }
            return (limitStringSet(values, limit: limit), true)
        }
        let removedItems = limitFlagged(context.removedItemIDs, already: context.removedItemIDsTruncated)
        let removedTurns = limitFlagged(context.removedTurnIDs, already: context.removedTurnIDsTruncated)
        let retiredCards = limitFlagged(context.retiredCardIDs, already: context.retiredCardIDsTruncated)
        var survivingTurnIDs = Set<String>()
        for turnID in context.survivingTurnIDs
        where !context.removedItemIDs.contains(turnID) && !context.removedTurnIDs.contains(turnID) {
            survivingTurnIDs.insert(turnID)
        }
        if survivingTurnIDs.count > limit {
            let priority = priorityTurnIDs ?? []
            var bounded = Set<String>()
            for turnID in priority.sorted() where bounded.count < limit {
                if survivingTurnIDs.contains(turnID) { bounded.insert(turnID) }
            }
            let remaining = survivingTurnIDs.subtracting(bounded).sorted()
            let room = limit - bounded.count
            for turnID in remaining.suffix(room) where bounded.count < limit {
                bounded.insert(turnID)
            }
            survivingTurnIDs = bounded
        }
        return RewindContext(
            toTurn: context.toTurn,
            anchorCausalSeqs: anchorCausalSeqs,
            visibleItemIDs: visible,
            removedItemIDs: removedItems.ids,
            removedTurnIDs: removedTurns.ids,
            retiredCardIDs: retiredCards.ids,
            removedItemIDsTruncated: removedItems.truncated,
            removedTurnIDsTruncated: removedTurns.truncated,
            retiredCardIDsTruncated: retiredCards.truncated,
            survivingTurnIDs: survivingTurnIDs,
            visibleTranscriptMinSeq: context.visibleTranscriptMinSeq,
            earlierHistoryPending: context.earlierHistoryPending,
            replacementCards: context.replacementCards,
            rewriteEpoch: context.rewriteEpoch
        )
    }

    public struct FeedClearFence: Equatable, Sendable {
        public var clearEpoch: Int64
        public var clearBeforeSeq: Int64

        public init(clearEpoch: Int64, clearBeforeSeq: Int64) {
            self.clearEpoch = clearEpoch
            self.clearBeforeSeq = clearBeforeSeq
        }
    }

    /// Whether one feed card passes the local feed clear fence. Legacy pre-U7 rows without causal fields keep the
    /// wall-clock path; every other row must reach `clearEpoch` and exceed `clearBeforeSeq`.
    public static func cardSurvivesClearFence(_ card: FeedCard, _ fence: FeedClearFence?) -> Bool {
        guard let fence, fence.clearEpoch > 0 else { return true }
        let epoch = positive(card.causalEpoch) ?? 0
        let seq = positive(card.causalSeq) ?? 0
        if epoch <= 0 && seq <= 0 { return true }
        return epoch >= fence.clearEpoch && seq > fence.clearBeforeSeq
    }

    /// Explicit input to one branch rewind: the surviving boundary and exact retraction evidence derived before the
    /// transcript snapshot is replaced.
    public struct RewindEvidence: Sendable {
        public var toTurn: Int64
        public var removedItemIDs: Set<String>
        public var removedTurnIDs: Set<String>
        public var visibleItemIDs: [String]
        public var survivingTurnIDs: Set<String>
        public var anchorCausalSeqs: OrderedMap<String, Int64>
        public var visibleTranscriptMinSeq: Int64?

        public init(
            toTurn: Int64, removedItemIDs: Set<String>, removedTurnIDs: Set<String>,
            visibleItemIDs: [String], survivingTurnIDs: Set<String>,
            anchorCausalSeqs: OrderedMap<String, Int64>, visibleTranscriptMinSeq: Int64?
        ) {
            self.toTurn = toTurn
            self.removedItemIDs = removedItemIDs
            self.removedTurnIDs = removedTurnIDs
            self.visibleItemIDs = visibleItemIDs
            self.survivingTurnIDs = survivingTurnIDs
            self.anchorCausalSeqs = anchorCausalSeqs
            self.visibleTranscriptMinSeq = visibleTranscriptMinSeq
        }
    }

    /// Derive the rewind boundary and exact retraction evidence from a previous transcript snapshot and the items
    /// that survive. Anchors keep their previous snapshot effective causal sequence; only turn identities that no
    /// surviving item proves stay in `removedTurnIDs`, so a surviving user turn is never retired with same-turn
    /// assistant or tool items.
    public static func rewindEvidence(previous: [Item], current: [Item]) -> RewindEvidence {
        let previousSorted = previous.sorted { compareTranscriptItems($0, $1) }
        let currentSorted = current.sorted { compareTranscriptItems($0, $1) }
        let currentIDs = Set(currentSorted.map(\.id))
        var anchors = OrderedMap<String, Int64>()
        for item in previousSorted { anchors[item.id] = itemCausalSeq(item) }
        let previousIDs = Set(previousSorted.map(\.id))
        let removed = previousIDs.subtracting(currentIDs)
        var survivingTurnIDs = Set(currentSorted.map(\.id))
        for item in currentSorted {
            if let turnID = nonEmpty(item.turnID) { survivingTurnIDs.insert(turnID) }
        }
        var toTurn: Int64 = 0
        for item in previousSorted where currentIDs.contains(item.id) {
            let seq = itemCausalSeq(item)
            if seq > toTurn { toTurn = seq }
        }
        var removedTurnIDs = removed
        for item in previousSorted where removed.contains(item.id) {
            if let turnID = nonEmpty(item.turnID), !survivingTurnIDs.contains(turnID) {
                removedTurnIDs.insert(turnID)
            }
        }
        var minSeq: Int64?
        for item in currentSorted {
            let seq = itemCausalSeq(item)
            if seq > 0 {
                if let existing = minSeq {
                    if seq < existing { minSeq = seq }
                } else {
                    minSeq = seq
                }
            }
        }
        return RewindEvidence(
            toTurn: toTurn, removedItemIDs: removed, removedTurnIDs: removedTurnIDs,
            visibleItemIDs: currentSorted.map(\.id), survivingTurnIDs: survivingTurnIDs,
            anchorCausalSeqs: anchors, visibleTranscriptMinSeq: minSeq
        )
    }

    /// Detect an authoritative remote tail rewrite: the current snapshot removed a non-empty trailing slice of the
    /// previous snapshot (pagination and prepend add items, while a leading-slice trim removes only a leading slice).
    public static func remoteRewindEvidence(previous: [Item], current: [Item]) -> RewindEvidence? {
        let previousSorted = previous.sorted { compareTranscriptItems($0, $1) }
        let currentIDs = Set(current.map(\.id))
        var indexByID: [String: Int] = [:]
        for (index, item) in previousSorted.enumerated() { indexByID[item.id] = index }
        let removed = previousSorted.filter { !currentIDs.contains($0.id) }
        guard !removed.isEmpty else { return nil }
        let lastRetained = previousSorted.lastIndex { currentIDs.contains($0.id) } ?? -1
        guard removed.allSatisfy({ (indexByID[$0.id] ?? -1) > lastRetained }) else { return nil }
        return rewindEvidence(previous: previousSorted, current: current)
    }

    // MARK: - State

    public final class State {
        public var hubCausal: Bool
        public var connected: Bool
        public var rewritten: Bool
        public var clearFloor: Int64
        public var hubLog = OrderedMap<String, FeedCard>()
        public var nodeLog = OrderedMap<String, Item>()
        public var inboxFeed = Set<String>()
        public var missedFeed = Set<String>()
        public var inboxItems = Set<String>()
        public var missedItems = Set<String>()
        public var received = OrderedMap<String, FeedCard>()
        public var transcript = OrderedMap<String, Item>()
        public var optimistic = OrderedMap<String, OptimisticBubble>()
        public var accepted = Set<String>()
        public var resolved = Set<String>()
        public var settled = Set<String>()
        public var outOfBand: [OutOfBand]
        public var beforeClear: Bool
        public var anchorLimit: Int
        /// Live wire reads treat `assistant_feed.causal_seq` as an independent feed counter, never clipping it against
        /// the transcript clear_floor_seq coordinate; contract replay keeps the shared contract rule.
        public var feedSequenceUsesTranscriptFloor: Bool = true
        public var deferredLimit: Int
        public var deferred = OrderedMap<String, FeedCard>()
        public var rewind: RewindContext?
        public var defects: [String] = []

        public init(
            hub: HubInfo, initial: Initial? = nil, context: String = "initial",
            anchorWindowLimit: Int? = nil, deferredLimit: Int? = nil
        ) {
            hubCausal = hub.causalFields
            connected = true
            rewritten = false
            clearFloor = 0
            outOfBand = initial?.outOfBand ?? []
            beforeClear = initial?.beforeClear ?? false
            if let limit = anchorWindowLimit, limit > 0 {
                anchorLimit = limit
            } else {
                anchorLimit = U7.defaultAnchorWindowLimit
            }
            if let limit = deferredLimit, limit > 0 {
                self.deferredLimit = limit
            } else {
                self.deferredLimit = U7.defaultDeferredLimit
            }
            seedInitial(initial ?? Initial(), context: context)
        }

        private func seedInitial(_ initial: Initial, context: String) {
            clearFloor = initial.clearFloor
            for item in initial.transcript {
                transcript[item.id] = item
                nodeLog[item.id] = item
            }
            for card in initial.feed {
                received[card.id] = card
                hubLog[card.id] = card
            }
            for bubble in initial.optimistic { optimistic[bubble.id] = bubble }
            for (key, ids) in [("held", initial.held), ("resolved", initial.resolved), ("settled", initial.settled)] {
                guard let ids else { continue }
                for cardID in ids where !received.contains(cardID) {
                    defect("\(context): initial.\(key): \(cardID) is not in initial.feed")
                }
            }
            for cardID in initial.resolved { resolved.insert(cardID) }
            for cardID in initial.settled { settled.insert(cardID) }
            if !resolved.isDisjoint(with: settled) { defect("\(context): initial: resolved and settled overlap") }
            if let held = initial.held {
                let expected = heldCardIDs()
                if held.sorted() != expected {
                    defect(
                        "\(context): initial.held \(held.sorted()) does not match received minus resolved/settled \(expected)"
                    )
                }
            }
            for item in transcript.values where U7.itemCausalSeq(item) < clearFloor {
                defect("\(context): initial.transcript: \(item.id) is below clear floor \(clearFloor)")
            }
            for bubble in optimistic.values where U7.itemCausalSeq(bubble) < clearFloor {
                defect("\(context): initial.optimistic: \(bubble.id) is below clear floor \(clearFloor)")
            }
            for card in received.values
            where cardCausalSeq(card, transcript: transcript, resolved: resolved, settled: settled, clearFloor: clearFloor) < clearFloor {
                defect("\(context): initial.feed: \(card.id) is below clear floor \(clearFloor)")
            }
        }

        private func defect(_ message: String) {
            defects.append(message)
        }

        /// Held card ids: active received cards and the deferred buffer minus resolved/settled; none on a legacy hub.
        public func heldCardIDs() -> [String] {
            if !hubCausal { return [] }
            var held = Set<String>()
            held.formUnion(received.keys)
            held.formUnion(deferred.keys)
            held.subtract(resolved)
            held.subtract(settled)
            return held.sorted()
        }

        public func windowIDs() -> [String] {
            rewind?.visibleItemIDs.sorted() ?? []
        }

        public func deferredIDs() -> [String] {
            deferred.keys.sorted()
        }

        public func transcriptSnapshot() -> [Item] {
            transcript.values.sorted(by: U7.compareTranscriptItems)
        }

        public func anchorCausalSeq(
            _ card: FeedCard, transcript: OrderedMap<String, Item>
        ) -> Int64 {
            if let anchorID = U7.nonEmpty(card.afterItemID), let item = transcript[anchorID] {
                return U7.itemCausalSeq(item)
            }
            return U7.positive(card.causalSeq) ?? 0
        }

        public func maxVisibleUserCausalSeq(
            _ items: [Item], clearFloor: Int64 = 0
        ) -> Int64 {
            var maxSeq: Int64 = 0
            for item in items where item.role == .user {
                let seq = U7.itemCausalSeq(item)
                if seq >= clearFloor && seq > maxSeq { maxSeq = seq }
            }
            return maxSeq
        }

        public func cardCausalSeq(
            _ card: FeedCard, transcript: OrderedMap<String, Item>,
            resolved: Set<String>, settled: Set<String>, clearFloor: Int64 = 0
        ) -> Int64 {
            if resolved.contains(card.id) { return anchorCausalSeq(card, transcript: transcript) }
            if settled.contains(card.id) {
                return maxVisibleUserCausalSeq(transcript.values, clearFloor: clearFloor)
            }
            return anchorCausalSeq(card, transcript: transcript)
        }

        private func cardCausalSeq(_ card: FeedCard, floor: Int64) -> Int64 {
            cardCausalSeq(card, transcript: transcript, resolved: resolved, settled: settled, clearFloor: floor)
        }

        private func cardTurnProofPriority() -> Set<String> {
            var priority = Set<String>()
            for card in deferred.values + received.values {
                if let turnID = U7.nonEmpty(card.turnID) { priority.insert(turnID) }
            }
            return priority
        }

        // MARK: Feed and transcript delivery

        /// Enforce the explicit deferred buffer bound: when the buffer overflows, evict the oldest feed entries by the
        /// unified time key with the stable id tie-break (the merged Web client's MAX_FEED_ITEMS rule). Retired card
        /// ids never enter the deferred buffer, so eviction cannot resurrect them.
        private func boundDeferred() {
            guard deferred.count > deferredLimit else { return }
            let overflow = deferred.count - deferredLimit
            let stale = deferred.values.sorted { a, b in
                U7.compareTime(idA: a.id, a.timestamp, idB: b.id, b.timestamp) < 0
            }.prefix(overflow)
            for card in stale { deferred[card.id] = nil }
        }

        public func deliverFeedCard(_ card: FeedCard) {
            if feedSequenceUsesTranscriptFloor, cardCausalSeq(card, floor: clearFloor) < clearFloor { return }
            if let rewind {
                let verdict = U7.rewindVerdict(card, rewind: rewind, limit: anchorLimit)
                if verdict == .retire {
                    deferred[card.id] = nil
                    return
                }
                if verdict == .defer {
                    if !received.contains(card.id) && !deferred.contains(card.id) {
                        deferred[card.id] = card
                        boundDeferred()
                    }
                    return
                }
                deferred[card.id] = nil
            } else {
                deferred[card.id] = nil
            }
            if !received.contains(card.id) { received[card.id] = card }
        }

        public func deliverTranscriptItem(_ item: Item) {
            if U7.itemCausalSeq(item) >= clearFloor && !transcript.contains(item.id) {
                transcript[item.id] = item
            }
            reconcileTranscriptChange(earlierHistoryPending: nil)
        }

        public func prependTranscriptPage(_ items: [Item], earlierHistoryPending: Bool? = nil) {
            for item in items where U7.itemCausalSeq(item) >= clearFloor {
                if !transcript.contains(item.id) { transcript[item.id] = item }
            }
            reconcileTranscriptChange(earlierHistoryPending: earlierHistoryPending)
        }

        public func admitOptimisticBubble(_ bubble: OptimisticBubble) {
            if optimistic.contains(bubble.id) || transcript.contains(bubble.echoOf) {
                defect("duplicate or already-echoed optimistic bubble \(bubble.id)")
                return
            }
            if U7.itemCausalSeq(bubble) < clearFloor { return }
            optimistic[bubble.id] = bubble
        }

        public func userSendAccepted(id: String) {
            let matches = optimistic.values.filter { $0.echoOf == id }
            if matches.isEmpty {
                defect("user_send_accepted \(id) has no optimistic bubble")
                return
            }
            accepted.insert(id)
        }

        public func echoUserItem(_ item: Item) {
            if item.role != .user {
                defect("echo_user_item \(item.id) is not a user item")
                return
            }
            if !accepted.contains(item.id) { defect("echo_user_item \(item.id) arrived before user_send_accepted") }
            for (bubbleID, bubble) in optimistic.entries where bubble.echoOf == item.id {
                optimistic[bubbleID] = nil
            }
            accepted.remove(item.id)
            if U7.itemCausalSeq(item) >= clearFloor && !transcript.contains(item.id) {
                transcript[item.id] = item
            }
            reconcileTranscriptChange(earlierHistoryPending: nil)
        }

        public func resolveAnchor(id: String) {
            guard let card = received[id] else {
                defect("resolve_anchor \(id) is not received")
                return
            }
            if !hubCausal {
                defect("resolve_anchor \(id) on a legacy hub without causal fields")
                return
            }
            let anchorID = U7.nonEmpty(card.afterItemID)
            if anchorID == nil || !transcript.contains(anchorID!) {
                defect("resolve_anchor \(id) anchor \(anchorID.map { "'\($0)'" } ?? "null") is not visible")
                return
            }
            if settled.contains(id) {
                defect("resolve_anchor \(id) already settled")
                return
            }
            resolved.insert(id)
        }

        public func settleFallback(id: String) {
            guard received[id] != nil else {
                defect("settle_fallback \(id) is not received")
                return
            }
            if resolved.contains(id) {
                defect("settle_fallback \(id) already resolved")
                return
            }
            settled.insert(id)
        }

        private func pruneAcceptedEchoes() {
            let active = Set(optimistic.values.map(\.echoOf))
            accepted = accepted.intersection(active)
        }

        // MARK: Clear floor

        public func advanceClearFloor(_ seq: Int64) {
            if seq <= clearFloor { defect("clear_floor seq \(seq) does not advance \(clearFloor)") }
            clearFloor = max(clearFloor, seq)
            let floor = clearFloor
            // Evaluate every effective causal sequence before mutating transcript/optimistic so anchored cards
            // inherit their visible anchor's effective causal sequence and settled fallback uses the pre-clip user set.
            let dropCards: [String]
            if feedSequenceUsesTranscriptFloor {
                dropCards = received.keys.filter { cardID in
                    guard let card = received[cardID] else { return false }
                    return cardCausalSeq(card, floor: floor) < floor
                }
            } else {
                dropCards = []
            }
            let keepInboxFeed = Set(inboxFeed.filter { cardID in
                guard let card = hubLog[cardID] else { return false }
                return cardCausalSeq(card, floor: floor) >= floor
            })
            let keepMissedFeed = Set(missedFeed.filter { cardID in
                guard let card = hubLog[cardID] else { return false }
                return cardCausalSeq(card, floor: floor) >= floor
            })
            let keepInboxItems = Set(inboxItems.filter { itemID in
                guard let item = nodeLog[itemID] else { return false }
                return U7.itemCausalSeq(item) >= floor
            })
            let keepMissedItems = Set(missedItems.filter { itemID in
                guard let item = nodeLog[itemID] else { return false }
                return U7.itemCausalSeq(item) >= floor
            })
            for cardID in dropCards {
                received[cardID] = nil
                resolved.remove(cardID)
                settled.remove(cardID)
            }
            for (itemID, item) in transcript.entries where U7.itemCausalSeq(item) < floor {
                transcript[itemID] = nil
            }
            for (bubbleID, bubble) in optimistic.entries where U7.itemCausalSeq(bubble) < floor {
                optimistic[bubbleID] = nil
            }
            pruneAcceptedEchoes()
            inboxFeed = keepInboxFeed
            missedFeed = keepMissedFeed
            inboxItems = keepInboxItems
            missedItems = keepMissedItems
            rewind = nil
            deferred.removeAll()
        }

        // MARK: Rewind window extension and deferred reconciliation

        public func reconcileDeferred() {
            guard !deferred.isEmpty, let rewind else { return }
            var promoted: [FeedCard] = []
            var retired: [String] = []
            var remaining = OrderedMap<String, FeedCard>()
            for (cardID, card) in deferred.entries {
                let verdict = U7.rewindVerdict(card, rewind: rewind, limit: anchorLimit)
                if verdict == .keep {
                    promoted.append(card)
                } else if verdict == .retire {
                    retired.append(cardID)
                } else {
                    remaining[cardID] = card
                }
            }
            if promoted.isEmpty && retired.isEmpty { return }
            deferred = remaining
            boundDeferred()
            if !retired.isEmpty {
                var retiredCardIDs = rewind.retiredCardIDs
                retiredCardIDs.formUnion(retired)
                var next = rewind
                next.retiredCardIDs = retiredCardIDs
                self.rewind = U7.boundRewind(next, limit: anchorLimit, priorityTurnIDs: cardTurnProofPriority())
            }
            for card in promoted {
                if !received.contains(card.id) { received[card.id] = card }
                if let anchor = U7.nonEmpty(card.afterItemID), hubCausal, transcript.contains(anchor) {
                    resolved.insert(card.id)
                    settled.remove(card.id)
                }
            }
        }

        @discardableResult
        public func extendRewindWindow(earlierHistoryPending: Bool? = nil) -> RewindContext? {
            guard let context = rewind else { return nil }
            let limit = anchorLimit
            let snapshot = transcriptSnapshot()
            var liveIDs: [String] = []
            var liveSet = Set<String>()
            var liveSeqByID = OrderedMap<String, Int64>()
            for item in snapshot {
                if !liveSet.contains(item.id) {
                    liveSet.insert(item.id)
                    liveIDs.append(item.id)
                }
                let seq = U7.itemCausalSeq(item)
                if seq > 0 {
                    if let existing = liveSeqByID[item.id] {
                        if seq < existing { liveSeqByID[item.id] = seq }
                    } else {
                        liveSeqByID[item.id] = seq
                    }
                }
            }
            var minSeq = context.visibleTranscriptMinSeq
            for seq in liveSeqByID.values {
                if minSeq == nil || seq < minSeq! { minSeq = seq }
            }
            var seqs = context.anchorCausalSeqs
            for (itemID, seq) in liveSeqByID.entries {
                if let existing = seqs[itemID], existing != seq { seqs[itemID] = seq }
            }
            var protectedLive: [String] = []
            var protectedSeen = Set<String>()
            for card in deferred.values {
                if let anchor = U7.nonEmpty(card.afterItemID), liveSet.contains(anchor), !protectedSeen.contains(anchor) {
                    protectedSeen.insert(anchor)
                    protectedLive.append(anchor)
                }
            }
            let selectedLive: [String]
            if liveIDs.count <= limit {
                selectedLive = liveIDs
            } else {
                var chosen = Set<String>()
                for id in protectedLive where chosen.count < limit { chosen.insert(id) }
                for id in liveIDs.reversed() where chosen.count < limit { chosen.insert(id) }
                selectedLive = liveIDs.filter { chosen.contains($0) }
            }
            let historical = context.visibleItemIDs.filter { !liveSet.contains($0) }
            let room = max(0, limit - selectedLive.count)
            let keptHistorical = room > 0 ? Array(historical.suffix(room)) : []
            let nextOrder = keptHistorical + selectedLive
            let oldOrder = context.visibleItemIDs
            let ordered: [String]
            if Set(oldOrder) == Set(nextOrder) {
                ordered = oldOrder.isEmpty ? nextOrder : oldOrder
            } else {
                ordered = nextOrder
            }
            let pending = earlierHistoryPending ?? context.earlierHistoryPending
            var survivingTurnIDs = Set<String>()
            for turnID in context.survivingTurnIDs
            where !context.removedItemIDs.contains(turnID) && !context.removedTurnIDs.contains(turnID) {
                survivingTurnIDs.insert(turnID)
            }
            for item in snapshot {
                if !context.removedItemIDs.contains(item.id) && !context.removedTurnIDs.contains(item.id) {
                    survivingTurnIDs.insert(item.id)
                }
                if let turnID = U7.nonEmpty(item.turnID),
                   !context.removedItemIDs.contains(turnID), !context.removedTurnIDs.contains(turnID) {
                    survivingTurnIDs.insert(turnID)
                }
            }
            var nextRaw = context
            nextRaw.anchorCausalSeqs = seqs
            nextRaw.visibleItemIDs = ordered
            nextRaw.visibleTranscriptMinSeq = minSeq
            nextRaw.earlierHistoryPending = pending
            nextRaw.survivingTurnIDs = survivingTurnIDs
            let next = U7.boundRewind(nextRaw, limit: limit, priorityTurnIDs: cardTurnProofPriority())
            rewind = next
            reconcileDeferred()
            return next
        }

        public func reconcileTranscriptChange(earlierHistoryPending: Bool? = nil) {
            if rewind != nil && !beforeClear {
                extendRewindWindow(earlierHistoryPending: earlierHistoryPending)
            }
        }

        // MARK: Branch rewind

        public func applyBranchRewind(
            toTurn: Int64, replacement: Replacement, earlierHistoryPending: Bool? = nil,
            rewriteEpoch: Int64? = nil, evidence: RewindEvidence? = nil
        ) {
            rewritten = true
            let previous = rewind
            let boundary = evidence?.toTurn ?? toTurn
            let extraRemovedItems = evidence?.removedItemIDs ?? []
            let survivingSnapshotIDs: Set<String>? = evidence.map { Set($0.visibleItemIDs) }
            let removedItems = Set(transcript.values.filter { item in
                if let survivingSnapshotIDs { return !survivingSnapshotIDs.contains(item.id) }
                return U7.itemCausalSeq(item) > boundary
            }.map(\.id)).union(extraRemovedItems)
            let removedLogItems = Set(nodeLog.values.filter { item in
                if let survivingSnapshotIDs { return !survivingSnapshotIDs.contains(item.id) }
                return U7.itemCausalSeq(item) > boundary
            }.map(\.id)).union(extraRemovedItems)
            let retractedItems = removedItems.union(removedLogItems)
            var anchorCausalSeqs: OrderedMap<String, Int64>
            if let evidence {
                anchorCausalSeqs = evidence.anchorCausalSeqs
            } else {
                anchorCausalSeqs = OrderedMap<String, Int64>()
                for item in transcript.values { anchorCausalSeqs[item.id] = U7.itemCausalSeq(item) }
            }
            var removedTurnIDs = Set(retractedItems)
            removedTurnIDs.formUnion(evidence?.removedTurnIDs ?? [])
            if let evidence {
                let survivingTurns = evidence.survivingTurnIDs
                for itemID in retractedItems {
                    let item = transcript[itemID] ?? nodeLog[itemID]
                    if let turnID = U7.nonEmpty(item?.turnID), !survivingTurns.contains(turnID) {
                        removedTurnIDs.insert(turnID)
                    }
                }
            } else {
                for itemID in retractedItems {
                    let item = transcript[itemID] ?? nodeLog[itemID]
                    if let turnID = U7.nonEmpty(item?.turnID) { removedTurnIDs.insert(turnID) }
                }
            }
            let replacementItems = replacement.items
            let replacementCards = replacement.cards
            let replacementIDs = Set(replacementCards.map(\.id))
            var removedItemIDs = Set(previous?.removedItemIDs ?? [])
            removedItemIDs.formUnion(retractedItems)
            var allRemovedTurnIDs = Set(previous?.removedTurnIDs ?? [])
            allRemovedTurnIDs.formUnion(removedTurnIDs)
            var retiredCardIDs = Set(previous?.retiredCardIDs ?? [])
            retiredCardIDs.subtract(replacementIDs)
            for (itemID, item) in transcript.entries
            where retractedItems.contains(itemID)
                || (survivingSnapshotIDs == nil && U7.itemCausalSeq(item) > boundary) {
                transcript[itemID] = nil
            }
            for (itemID, item) in nodeLog.entries
            where retractedItems.contains(itemID)
                || (survivingSnapshotIDs == nil && U7.itemCausalSeq(item) > boundary) {
                nodeLog[itemID] = nil
            }
            for (bubbleID, bubble) in optimistic.entries where U7.itemCausalSeq(bubble) > boundary {
                optimistic[bubbleID] = nil
            }
            pruneAcceptedEchoes()
            for item in replacementItems {
                nodeLog[item.id] = item
                if U7.itemCausalSeq(item) >= clearFloor {
                    transcript[item.id] = item
                } else {
                    transcript[item.id] = nil
                }
            }
            let postSnapshot = transcriptSnapshot()
            var visibleIDs: [String]
            if let evidence {
                visibleIDs = evidence.visibleItemIDs
            } else {
                visibleIDs = postSnapshot.map(\.id)
            }
            if visibleIDs.count > anchorLimit { visibleIDs = Array(visibleIDs.suffix(anchorLimit)) }
            let minSeqs = postSnapshot.map(U7.itemCausalSeq).filter { $0 > 0 }
            let visibleMin: Int64? = evidence != nil
                ? evidence!.visibleTranscriptMinSeq ?? minSeqs.min() ?? previous?.visibleTranscriptMinSeq
                : minSeqs.min() ?? previous?.visibleTranscriptMinSeq
            var survivingTurnIDs = Set<String>()
            if let evidence {
                for id in evidence.survivingTurnIDs
                where !allRemovedTurnIDs.contains(id) && !removedItemIDs.contains(id) {
                    survivingTurnIDs.insert(id)
                }
            } else {
                for item in postSnapshot {
                    if !allRemovedTurnIDs.contains(item.id) && !removedItemIDs.contains(item.id) {
                        survivingTurnIDs.insert(item.id)
                    }
                    if let turnID = U7.nonEmpty(item.turnID),
                       !allRemovedTurnIDs.contains(turnID), !removedItemIDs.contains(turnID) {
                        survivingTurnIDs.insert(turnID)
                    }
                }
            }
            var context = RewindContext(
                toTurn: boundary,
                anchorCausalSeqs: anchorCausalSeqs,
                visibleItemIDs: visibleIDs,
                removedItemIDs: removedItemIDs,
                removedTurnIDs: allRemovedTurnIDs,
                retiredCardIDs: retiredCardIDs,
                removedItemIDsTruncated: previous?.removedItemIDsTruncated ?? false,
                removedTurnIDsTruncated: previous?.removedTurnIDsTruncated ?? false,
                retiredCardIDsTruncated: previous?.retiredCardIDsTruncated ?? false,
                survivingTurnIDs: survivingTurnIDs,
                visibleTranscriptMinSeq: visibleMin,
                earlierHistoryPending: earlierHistoryPending ?? false,
                replacementCards: replacementCards,
                rewriteEpoch: rewriteEpoch ?? previous?.rewriteEpoch
            )
            var newlyRetired = Set<String>()
            var newReceived = OrderedMap<String, FeedCard>()
            var receivedDeferred: [FeedCard] = []
            let originalDeferred = deferred
            for (cardID, card) in received.entries {
                if replacementIDs.contains(cardID) { continue }
                let verdict = U7.rewindVerdict(card, rewind: context, limit: anchorLimit)
                switch verdict {
                case .retire:
                    newlyRetired.insert(cardID)
                    resolved.remove(cardID)
                    settled.remove(cardID)
                case .defer:
                    resolved.remove(cardID)
                    settled.remove(cardID)
                    receivedDeferred.append(card)
                case .keep:
                    newReceived[cardID] = card
                }
            }
            var newDeferred = OrderedMap<String, FeedCard>()
            for (cardID, card) in originalDeferred.entries {
                let verdict = U7.rewindVerdict(card, rewind: context, limit: anchorLimit)
                switch verdict {
                case .retire:
                    newlyRetired.insert(cardID)
                case .keep:
                    newReceived[cardID] = card
                    if let anchorID = U7.nonEmpty(card.afterItemID), hubCausal, transcript.contains(anchorID) {
                        resolved.insert(cardID)
                        settled.remove(cardID)
                    }
                case .defer:
                    newDeferred[cardID] = card
                }
            }
            for card in receivedDeferred where !newReceived.contains(card.id) {
                newDeferred[card.id] = card
            }
            var newHubLog = OrderedMap<String, FeedCard>()
            for (cardID, card) in hubLog.entries {
                if replacementIDs.contains(cardID) { continue }
                let verdict = U7.rewindVerdict(card, rewind: context, limit: anchorLimit)
                if verdict == .retire {
                    newlyRetired.insert(cardID)
                    continue
                }
                newHubLog[cardID] = card
            }
            context.retiredCardIDs.formUnion(newlyRetired)
            var fullContext = context
            if U7.retractionEvidenceIncomplete(fullContext, limit: anchorLimit) {
                var proof = fullContext.survivingTurnIDs
                for id in fullContext.visibleItemIDs
                where !fullContext.removedItemIDs.contains(id) && !fullContext.removedTurnIDs.contains(id) {
                    proof.insert(id)
                }
                fullContext.survivingTurnIDs = proof
            }
            var priority = Set<String>()
            for card in newReceived.values + newDeferred.values + replacementCards {
                if let turnID = U7.nonEmpty(card.turnID) { priority.insert(turnID) }
            }
            let boundedContext = U7.boundRewind(fullContext, limit: anchorLimit, priorityTurnIDs: priority)
            rewind = boundedContext
            hubLog = newHubLog
            received = newReceived
            var deferredWithoutRetired = OrderedMap<String, FeedCard>()
            for (cardID, card) in newDeferred.entries where !boundedContext.retiredCardIDs.contains(cardID) {
                deferredWithoutRetired[cardID] = card
            }
            deferred = deferredWithoutRetired
            boundDeferred()
            for card in replacementCards {
                resolved.remove(card.id)
                settled.remove(card.id)
                hubLog[card.id] = card
                if cardCausalSeq(card, floor: clearFloor) < clearFloor {
                    received[card.id] = nil
                    deferred[card.id] = nil
                    continue
                }
                received[card.id] = card
                if let anchorID = U7.nonEmpty(card.afterItemID), hubCausal, transcript.contains(anchorID) {
                    resolved.insert(card.id)
                }
            }
            resolved = resolved.filter { received.contains($0) }
            settled = settled.filter { received.contains($0) }
            inboxFeed = inboxFeed.filter { cardID in
                guard let card = hubLog[cardID] else { return false }
                return U7.rewindVerdict(card, rewind: fullContext, limit: anchorLimit) != .retire
            }
            missedFeed = missedFeed.filter { cardID in
                guard let card = hubLog[cardID] else { return false }
                return U7.rewindVerdict(card, rewind: fullContext, limit: anchorLimit) != .retire
            }
            inboxItems = inboxItems.filter { itemID in
                guard let item = nodeLog[itemID] else { return false }
                return U7.itemCausalSeq(item) <= boundary
            }
            missedItems = missedItems.filter { itemID in
                guard let item = nodeLog[itemID] else { return false }
                return U7.itemCausalSeq(item) <= boundary
            }
        }

        // MARK: Scope, before-clear and trim

        public func enterBeforeClear() {
            if beforeClear { defect("enter_before_clear while already in the before-clear view") }
            beforeClear = true
        }

        public func leaveBeforeClear(earlierHistoryPending: Bool? = nil) {
            if !beforeClear { defect("leave_before_clear while not in the before-clear view") }
            beforeClear = false
            reconcileTranscriptChange(earlierHistoryPending: earlierHistoryPending)
        }

        public func scopeSwitch(
            reason: String, items: [Item]?, beforeClear: Bool?, earlierHistoryPending: Bool?
        ) {
            if !["mount", "remount", "conversation_switch", "leave_before_clear"].contains(reason) {
                defect("unknown scope_switch reason \(reason)")
                return
            }
            if let items {
                var replaced = OrderedMap<String, Item>()
                for item in items where U7.itemCausalSeq(item) >= clearFloor {
                    replaced[item.id] = item
                }
                transcript = replaced
            }
            if reason == "leave_before_clear" {
                self.beforeClear = false
            } else if let beforeClear {
                self.beforeClear = beforeClear
            }
            reconcileTranscriptChange(earlierHistoryPending: earlierHistoryPending)
        }

        public func trimTranscriptPrefix(
            removeIDs: [String], addItems: [Item]?, earlierHistoryPending: Bool?
        ) {
            for itemID in removeIDs { transcript[itemID] = nil }
            for item in addItems ?? [] where U7.itemCausalSeq(item) >= clearFloor {
                transcript[item.id] = item
            }
            reconcileTranscriptChange(earlierHistoryPending: earlierHistoryPending)
        }

        // MARK: Event replay

        @discardableResult
        public func apply(_ event: Event, where context: String? = nil) -> State {
            let label = context ?? event.checkpoint ?? "event"
            switch event.kind {
            case .hubEmitsFeed(let card):
                if hubLog.contains(card.id) || received.contains(card.id) || inboxFeed.contains(card.id) {
                    defect("\(label): duplicate hub feed emission \(card.id)")
                    return self
                }
                if missedFeed.contains(card.id) {
                    defect("\(label): duplicate hub feed emission \(card.id)")
                    return self
                }
                hubLog[card.id] = card
                if connected { inboxFeed.insert(card.id) } else { missedFeed.insert(card.id) }
            case .nodeEmitsUserItem(let item):
                applyNodeEmission(item, expectedRole: .user, label: label)
            case .nodeEmitsAssistantItem(let item):
                applyNodeEmission(item, expectedRole: .assistant, label: label)
            case .deliverWsFeed(let cardID):
                if inboxFeed.contains(cardID) {
                    inboxFeed.remove(cardID)
                } else if received.contains(cardID) {
                    return self
                } else {
                    defect("\(label): deliver_ws_feed \(cardID) is not in flight or received")
                    return self
                }
                guard let card = hubLog[cardID] ?? received[cardID] else {
                    defect("\(label): deliver_ws_feed \(cardID) has no card record")
                    return self
                }
                deliverFeedCard(card)
            case .deliverWsItem(let itemID):
                if inboxItems.contains(itemID) {
                    inboxItems.remove(itemID)
                } else if transcript.contains(itemID) {
                    return self
                } else {
                    defect("\(label): deliver_ws_item \(itemID) is not in flight or visible")
                    return self
                }
                guard let item = nodeLog[itemID] ?? transcript[itemID] else {
                    defect("\(label): deliver_ws_item \(itemID) has no item record")
                    return self
                }
                if U7.itemCausalSeq(item) >= clearFloor && !transcript.contains(itemID) {
                    transcript[itemID] = item
                }
                reconcileTranscriptChange(earlierHistoryPending: nil)
            case .disconnect:
                if !connected { defect("\(label): disconnect while already disconnected") }
                connected = false
            case .reconnect:
                if connected { defect("\(label): reconnect while already connected") }
                connected = true
            case .catchUpFeed(let ids):
                if !connected {
                    defect("\(label): catch_up_feed while disconnected")
                    return self
                }
                if Set(ids) != Set(hubLog.keys) {
                    defect("\(label): non-resume catch_up_feed ids \(ids.sorted()) != hub log \(hubLog.keys.sorted())")
                }
                for cardID in ids {
                    guard let card = hubLog[cardID] else {
                        defect("\(label): catch_up_feed unknown card \(cardID)")
                        continue
                    }
                    missedFeed.remove(cardID)
                    deliverFeedCard(card)
                }
            case .catchUpItems(let ids):
                if !connected {
                    defect("\(label): catch_up_items while disconnected")
                    return self
                }
                if Set(ids) != Set(nodeLog.keys) {
                    defect("\(label): non-resume catch_up_items ids \(ids.sorted()) != node log \(nodeLog.keys.sorted())")
                }
                for itemID in ids {
                    guard let item = nodeLog[itemID] else {
                        defect("\(label): catch_up_items unknown item \(itemID)")
                        continue
                    }
                    missedItems.remove(itemID)
                    if U7.itemCausalSeq(item) < clearFloor { continue }
                    if !transcript.contains(itemID) { transcript[itemID] = item }
                    reconcileTranscriptChange(earlierHistoryPending: nil)
                }
            case .prependTranscriptPage(let items, let earlierHistoryPending):
                prependTranscriptPage(items, earlierHistoryPending: earlierHistoryPending)
            case .prependFeedPage(let cards):
                for card in cards { deliverFeedCard(card) }
            case .deliverOptimisticBubble(let bubble):
                admitOptimisticBubble(bubble)
            case .userSendAccepted(let id):
                userSendAccepted(id: id)
            case .echoUserItem(let item):
                echoUserItem(item)
            case .resolveAnchor(let id):
                resolveAnchor(id: id)
            case .settleFallback(let id):
                settleFallback(id: id)
            case .clearFloor(let seq):
                advanceClearFloor(seq)
            case .branchRewind(let toTurn, let replacement, let earlierHistoryPending):
                applyBranchRewind(toTurn: toTurn, replacement: replacement, earlierHistoryPending: earlierHistoryPending)
            case .enterBeforeClear:
                enterBeforeClear()
            case .leaveBeforeClear(let earlierHistoryPending):
                leaveBeforeClear(earlierHistoryPending: earlierHistoryPending)
            case .scopeSwitch(let switchEvent):
                scopeSwitch(
                    reason: switchEvent.reason, items: switchEvent.items,
                    beforeClear: switchEvent.beforeClear,
                    earlierHistoryPending: switchEvent.earlierHistoryPending
                )
            case .trimTranscriptPrefix(let removeIDs, let addItems, let earlierHistoryPending):
                trimTranscriptPrefix(
                    removeIDs: removeIDs, addItems: addItems, earlierHistoryPending: earlierHistoryPending
                )
            case .renderTimeline:
                break
            }
            return self
        }

        private func applyNodeEmission(_ item: Item, expectedRole: Role, label: String) {
            let expectedName = expectedRole == .user ? "user" : "assistant"
            if item.role != expectedRole {
                defect("\(label): node_emits_\(expectedName)_item item \(item.id) has role \(item.role.rawValue)")
                return
            }
            if nodeLog.contains(item.id) || transcript.contains(item.id) || inboxItems.contains(item.id) {
                defect("\(label): duplicate node item emission \(item.id)")
                return
            }
            if missedItems.contains(item.id) {
                defect("\(label): duplicate node item emission \(item.id)")
                return
            }
            nodeLog[item.id] = item
            if connected { inboxItems.insert(item.id) } else { missedItems.insert(item.id) }
        }

        // MARK: Rendering and projection

        public func renderTimeline() -> [String] {
            let entries = transcript.values.map { item in
                ProjectedEntry(
                    id: item.id, role: item.role, turn: item.turn, causalSeq: item.causalSeq,
                    atNs: item.atNs, atMs: item.atMs,
                    anchors: [Anchor(id: item.id, causalSeq: U7.itemCausalSeq(item))]
                )
            }
            return U7.projectEntries(ProjectInput(
                hubCausal: hubCausal,
                transcript: entries,
                cards: received.values,
                optimistic: optimistic.values,
                clearFloor: clearFloor,
                resolved: resolved,
                settled: settled
            )).order
        }

    }

    // MARK: - Invariants

    public struct Placement: Hashable, Sendable {
        public var cardID: String
        public var anchorID: String

        public init(cardID: String, anchorID: String) {
            self.cardID = cardID
            self.anchorID = anchorID
        }
    }

    /// State invariants from the shared U7 contract, used by property runs and diagnostics.
    public static func checkInvariants(
        _ state: State, renderedIDs: [String], placedAfter: inout Set<Placement>
    ) -> [String] {
        var errors: [String] = []
        if !state.resolved.isDisjoint(with: state.settled) {
            errors.append("resolved and settled overlap: \(state.resolved.intersection(state.settled).sorted())")
        }
        if Set(renderedIDs).count != renderedIDs.count {
            errors.append("duplicate inline ids in \(renderedIDs)")
        }
        var index: [String: Int] = [:]
        for (position, id) in renderedIDs.enumerated() where index[id] == nil { index[id] = position }
        for bubble in state.optimistic.values {
            if index[bubble.id] != nil && index[bubble.echoOf] != nil {
                errors.append("optimistic bubble \(bubble.id) rendered with echo \(bubble.echoOf)")
            }
        }
        let activeEchoes = Set(state.optimistic.values.map(\.echoOf))
        let staleAccepted = state.accepted.subtracting(activeEchoes).sorted()
        if !staleAccepted.isEmpty {
            errors.append("accepted optimistic sends without an active bubble: \(staleAccepted)")
        }
        for cardID in state.resolved.sorted() {
            guard let card = state.received[cardID] else {
                errors.append("resolved card \(cardID) is not received")
                continue
            }
            guard let anchorID = nonEmpty(card.afterItemID), state.transcript.contains(anchorID) else {
                errors.append("resolved card \(cardID) has no visible anchor \(state.received[cardID]?.afterItemID ?? "null")")
                continue
            }
            guard let cardPos = index[cardID], let anchorPos = index[anchorID] else {
                errors.append("resolved card \(cardID) or anchor \(anchorID) is not rendered")
                continue
            }
            if anchorPos > cardPos { errors.append("resolved card \(cardID) sorts before its anchor \(anchorID)") }
            let anchorSeq = itemCausalSeq(state.transcript[anchorID]!)
            let nextUsers = state.transcript.values
                .filter { $0.role == .user && itemCausalSeq($0) > anchorSeq && index[$0.id] != nil }
                .sorted { itemCausalSeq($0) != itemCausalSeq($1) ? itemCausalSeq($0) < itemCausalSeq($1) : $0.id < $1.id }
            if let next = nextUsers.first, cardPos > index[next.id]! {
                errors.append("resolved card \(cardID) sorts after next user \(next.id)")
            }
        }
        for cardID in state.settled.sorted() {
            guard state.received.contains(cardID) else {
                errors.append("settled card \(cardID) is not received")
                continue
            }
            guard let cardPos = index[cardID] else {
                errors.append("settled card \(cardID) is not rendered")
                continue
            }
            for item in state.transcript.values
            where item.role == .user && itemCausalSeq(item) >= state.clearFloor && index[item.id] != nil
                && index[item.id]! > cardPos {
                errors.append("settled fallback \(cardID) sorts before known user \(item.id)")
            }
        }
        if !state.rewritten {
            for placement in placedAfter {
                if let cardPos = index[placement.cardID], let anchorPos = index[placement.anchorID],
                   anchorPos > cardPos {
                    errors.append("card \(placement.cardID) jumped before \(placement.anchorID) without a rewrite")
                }
            }
        }
        for entryID in renderedIDs {
            let item = state.transcript[entryID]
            let bubble = state.optimistic[entryID]
            let card = state.received[entryID]
            guard item != nil || bubble != nil || card != nil else {
                errors.append("rendered entry \(entryID) has no source record")
                continue
            }
            let seq: Int64
            if let item {
                seq = itemCausalSeq(item)
            } else if let bubble {
                seq = itemCausalSeq(bubble)
            } else {
                seq = state.cardCausalSeq(
                    card!, transcript: state.transcript,
                    resolved: state.resolved, settled: state.settled, clearFloor: state.clearFloor
                )
            }
            if seq < state.clearFloor { errors.append("rendered entry \(entryID) is below clear floor \(state.clearFloor)") }
        }
        for card in state.received.values
        where state.cardCausalSeq(
            card, transcript: state.transcript, resolved: state.resolved, settled: state.settled,
            clearFloor: state.clearFloor
        ) < state.clearFloor {
            errors.append("received card \(card.id) is below clear floor \(state.clearFloor)")
        }
        for item in state.transcript.values where itemCausalSeq(item) < state.clearFloor {
            errors.append("visible item \(item.id) is below clear floor \(state.clearFloor)")
        }
        for bubble in state.optimistic.values where itemCausalSeq(bubble) < state.clearFloor {
            errors.append("optimistic bubble \(bubble.id) is below clear floor \(state.clearFloor)")
        }
        for cardID in state.deferred.keys {
            if state.received.contains(cardID) { errors.append("card both active and deferred: \(cardID)") }
            if state.resolved.contains(cardID) || state.settled.contains(cardID) {
                errors.append("deferred card resolved/settled: \(cardID)")
            }
            if index[cardID] != nil { errors.append("deferred card \(cardID) is rendered inline") }
        }
        if state.deferred.count > state.deferredLimit {
            errors.append("deferred buffer \(state.deferred.count) exceeds bound \(state.deferredLimit)")
        }
        if let rewind = state.rewind {
            let limit = state.anchorLimit
            if rewind.visibleItemIDs.count > limit {
                errors.append("rewind anchor window \(rewind.visibleItemIDs.count) exceeds bound \(limit)")
            }
            if rewind.anchorCausalSeqs.count > limit {
                errors.append("rewind anchor causal seqs \(rewind.anchorCausalSeqs.count) exceeds bound \(limit)")
            }
            for (label, count) in [
                ("removed_item_ids", rewind.removedItemIDs.count),
                ("removed_turn_ids", rewind.removedTurnIDs.count),
                ("retired_card_ids", rewind.retiredCardIDs.count),
                ("surviving_turn_ids", rewind.survivingTurnIDs.count),
            ] where count > limit {
                errors.append("rewind \(label) \(count) exceeds bound \(limit)")
            }
            for id in rewind.survivingTurnIDs
            where rewind.removedItemIDs.contains(id) || rewind.removedTurnIDs.contains(id) {
                errors.append("rewind surviving_turn_ids contains removed id \(id)")
            }
            for cardID in rewind.retiredCardIDs {
                if state.received.contains(cardID) || state.deferred.contains(cardID) {
                    errors.append("retracted card resurrected: \(cardID)")
                }
                if index[cardID] != nil { errors.append("retracted card \(cardID) rendered inline") }
            }
            if !state.beforeClear {
                for card in state.deferred.values {
                    let anchorID = nonEmpty(card.afterItemID)
                    if let anchorID, state.transcript.contains(anchorID),
                       rewindVerdict(card, rewind: rewind, limit: limit) == .keep {
                        errors.append("deferred card \(card.id) not promoted despite visible anchor \(anchorID)")
                    }
                    let turnID = nonEmpty(card.turnID)
                    if anchorID == nil, let turnID,
                       rewind.survivingTurnIDs.contains(turnID) || rewind.visibleItemIDs.contains(turnID),
                       rewindVerdict(card, rewind: rewind, limit: limit) == .keep {
                        errors.append("deferred turn-only card \(card.id) not promoted despite surviving turn \(turnID)")
                    }
                }
            }
        }
        for cardID in state.resolved.sorted() {
            guard let card = state.received[cardID], let anchorID = nonEmpty(card.afterItemID),
                  let anchorPos = index[anchorID], let cardPos = index[cardID], anchorPos < cardPos else { continue }
            placedAfter.insert(Placement(cardID: cardID, anchorID: anchorID))
        }
        return errors
    }
}

extension U7.OrderedMap: Equatable where Value: Equatable {
    public static func == (lhs: U7.OrderedMap<Key, Value>, rhs: U7.OrderedMap<Key, Value>) -> Bool {
        lhs.keys == rhs.keys && lhs.values == rhs.values
    }
}

extension U7.OrderedMap: Hashable where Value: Hashable {
    public func hash(into hasher: inout Hasher) {
        hasher.combine(keys)
        for value in values { hasher.combine(value) }
    }
}

extension U7.OrderedMap: Sendable where Key: Sendable, Value: Sendable {}
