import Foundation

/// Cycle-safe cursor tracker and paginator backed by `Set<String>` to prevent both immediate
/// repeats (`A -> A`) and multi-step cycles (`A -> B -> A`, `A -> B -> C -> A`).
public nonisolated struct CursorPager: Equatable, Sendable {
    public enum StepResult: Equatable, Sendable {
        /// Pagination finished cleanly (no more cursor).
        case finished
        /// Advance to the validated next cursor.
        case next(String)
        /// A cursor was already visited (1-cycle or N-cycle loop detected).
        case cycle(String)
        /// The configured page limit was reached before pagination finished.
        case pageLimitReached
    }

    public let maxPages: Int?
    public private(set) var pagesLoaded: Int
    public private(set) var seenCursors: Set<String>
    public private(set) var currentCursor: String?

    public init(maxPages: Int? = nil, initialCursor: String? = nil) {
        self.maxPages = maxPages
        self.pagesLoaded = 0
        self.seenCursors = []
        let normalized = Self.normalize(initialCursor)
        self.currentCursor = normalized
        if let normalized {
            self.seenCursors.insert(normalized)
        }
    }

    /// Records a newly-fetched page and validates its `nextCursor` against `maxPages` and previously
    /// visited cursors. Checking `maxPages` first avoids inserting an unfetched cursor into `seenCursors`
    /// when pagination stops at the page limit.
    public mutating func advance(nextCursor: String?) -> StepResult {
        pagesLoaded += 1
        guard let normalized = Self.normalize(nextCursor) else {
            currentCursor = nil
            return .finished
        }
        if let maxPages, pagesLoaded >= maxPages {
            currentCursor = nil
            return .pageLimitReached
        }
        guard seenCursors.insert(normalized).inserted else {
            currentCursor = nil
            return .cycle(normalized)
        }
        currentCursor = normalized
        return .next(normalized)
    }

    /// Records a visited cursor in an interactive "load more" flow (typically after the page fetch succeeds),
    /// returning `false` if the cursor is empty or has already been visited (including 2-cycles `A -> B -> A`).
    @discardableResult
    public mutating func markVisited(_ cursor: String?) -> Bool {
        guard let normalized = Self.normalize(cursor) else { return false }
        return seenCursors.insert(normalized).inserted
    }

    /// Checks whether a candidate next cursor has already been visited without mutating state.
    public func hasVisited(_ cursor: String?) -> Bool {
        guard let normalized = Self.normalize(cursor) else { return false }
        return seenCursors.contains(normalized)
    }

    /// Resets pagination state for a fresh query or refresh.
    public mutating func reset(initialCursor: String? = nil) {
        pagesLoaded = 0
        seenCursors.removeAll()
        let normalized = Self.normalize(initialCursor)
        currentCursor = normalized
        if let normalized {
            seenCursors.insert(normalized)
        }
    }

    /// Normalizes a raw cursor by trimming surrounding whitespace and turning empty strings into `nil`.
    public static func normalize(_ raw: String?) -> String? {
        guard let raw else { return nil }
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        return trimmed.isEmpty ? nil : trimmed
    }

    /// Drains all pages from an async page loader, stopping cleanly at end-of-list or throwing on cycle / page limit
    /// via the caller-provided error closures (or stopping gracefully when an error closure returns `nil`).
    public static func collectAll<Page>(
        maxPages: Int? = nil,
        initialCursor: String? = nil,
        isolation: isolated (any Actor)? = #isolation,
        fetch: (_ cursor: String?) async throws -> (page: Page, nextCursor: String?),
        onCycle: ((_ cursor: String) -> (any Error)?)? = nil,
        onPageLimit: (() -> (any Error)?)? = nil
    ) async throws -> [Page] {
        var pager = CursorPager(maxPages: maxPages, initialCursor: initialCursor)
        var pages: [Page] = []
        var cursor = pager.currentCursor
        while true {
            let (page, nextCursor) = try await fetch(cursor)
            pages.append(page)
            switch pager.advance(nextCursor: nextCursor) {
            case .finished:
                return pages
            case .next(let next):
                cursor = next
            case .cycle(let repeated):
                if let error = onCycle?(repeated) { throw error }
                return pages
            case .pageLimitReached:
                if let error = onPageLimit?() { throw error }
                return pages
            }
        }
    }
}
