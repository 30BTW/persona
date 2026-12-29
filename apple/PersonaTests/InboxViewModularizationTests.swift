import Foundation
import Observation
import Testing
@testable import Persona
import PersonaWire

/// Regression and structural tests for modularized `InboxView`, cached tier grouping & Done history sorting,
/// and narrow per-ID observation in `InboxDetailView` / `InboxStore`.
@MainActor
struct InboxViewModularizationTests {
    private static let repoRoot = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent()
        .deletingLastPathComponent()
        .deletingLastPathComponent()

    private func decodeItem(
        id: String,
        source: String = "lark",
        account: String = "lark",
        title: String = "Title",
        triage: String = "action",
        done: Bool = false,
        updatedAt: String = "2027-01-15T08:00:00Z",
        doneAt: String? = nil
    ) throws -> InboxItem {
        let doneField = doneAt.map { #","done_at":"\#($0)""# } ?? ""
        let json = """
        {"id":"\(id)","source":"\(source)","account":"\(account)","account_name":"\(account)","kind":"dm",
         "title":"\(title)","preview":"hello","count":1,"triage":"\(triage)","done":\(done),
         "updated_at":"\(updatedAt)"\(doneField)}
        """
        return try JSON.decoder.decode(InboxItem.self, from: Data(json.utf8))
    }

    // MARK: - InboxStore narrow per-ID observation

    @Test func itemCellIsolatesObservationPerKeyAcrossItemsAndHistory() throws {
        let itemA = try decodeItem(id: "a", title: "Alpha")
        let itemB = try decodeItem(id: "b", title: "Beta")
        let doneOld = try decodeItem(id: "h1", title: "Archived", done: true, doneAt: "2027-01-10T08:00:00Z")

        let store = InboxStore(saved: .init(items: [itemA, itemB], cursor: nil, hub: nil), cacheFolder: nil, history: [doneOld])

        // Initial resolution finds both active items and Done history items, falling back when absent.
        #expect(store.item(for: itemA.key, fallback: itemA).title == "Alpha")
        #expect(store.item(for: doneOld.key, fallback: itemA).title == "Archived")
        let fallbackOnly = try decodeItem(id: "missing", title: "Fallback")
        #expect(store.item(for: fallbackOnly.key, fallback: fallbackOnly).title == "Fallback")

        // Track observation of item A's cell only.
        var invalidatedA = 0
        withObservationTracking {
            _ = store.item(for: itemA.key, fallback: itemA)
        } onChange: {
            MainActor.assumeIsolated { invalidatedA += 1 }
        }

        // Replacing item B (marking it done) must NOT invalidate item A's observation.
        store.setDone(itemB, true)
        #expect(invalidatedA == 0, "mutating unrelated item B must not invalidate item A's cell")
        #expect(store.item(for: itemB.key, fallback: itemB).isDone)

        // Mutating item A DOES invalidate item A's cell exactly once.
        store.setDone(itemA, true)
        #expect(invalidatedA == 1, "mutating item A must invalidate item A's cell")
        #expect(store.item(for: itemA.key, fallback: itemA).isDone)
    }

    @Test func itemCellCacheEnforcesLRUBound() throws {
        let a = try decodeItem(id: "lru-a", title: "A")
        let b = try decodeItem(id: "lru-b", title: "B")
        let c = try decodeItem(id: "lru-c", title: "C")
        let store = InboxStore(saved: .init(items: [a, b, c], cursor: nil, hub: nil), cacheFolder: nil)
        store.itemCellCacheLimit = 2

        let cellA = store.itemCell(for: a.key)
        _ = store.itemCell(for: b.key)
        // Touch A so B is least-recently-used; requesting C evicts B and keeps A.
        #expect(store.itemCell(for: a.key) === cellA)
        _ = store.itemCell(for: c.key)
        #expect(store.itemCell(for: a.key) === cellA)
    }

    // MARK: - InboxProjection cached tier grouping & Done history sort

    @Test func projectionCachesTierGroupsAndInvalidatesOnModeOrAccountChange() throws {
        let lark1 = try decodeItem(id: "l1", source: "lark", account: "lark", title: "L1", updatedAt: "2027-01-15T09:00:00Z")
        let mail1 = try decodeItem(id: "m1", source: "mail", account: "acc1", title: "M1", updatedAt: "2027-01-14T09:00:00Z")
        let fyi1 = try decodeItem(id: "f1", source: "lark", account: "lark", title: "F1", triage: "fyi", updatedAt: "2027-01-15T07:00:00Z")

        let projection = InboxProjection(items: [lark1, mail1, fyi1], filter: .init())
        let now = try #require(ISO8601DateFormatter().date(from: "2027-01-15T10:00:00Z"))
        let account = try JSON.decoder.decode(MailAccount.self, from: Data(#"{"id":"acc1","email":"me@example.com"}"#.utf8))

        // First call computes once; repeated calls in the same or subsequent body passes hit cache.
        let g1 = projection.groups(for: .action, grouping: "", accounts: [account], now: now)
        let g2 = projection.groups(for: .action, grouping: "", accounts: [account], now: now)
        #expect(g1 == g2)
        #expect(g1.map(\.key) == ["lark", "mail:acc1"])
        #expect(projection.groupComputeCountForTests == 1)

        // Different tier computes independently and caches.
        let f1 = projection.groups(for: .fyi, grouping: "", accounts: [account], now: now)
        let f2 = projection.groups(for: .fyi, grouping: "", accounts: [account], now: now)
        #expect(f1 == f2)
        #expect(projection.groupComputeCountForTests == 2)

        // Switching grouping mode invalidates and recomputes.
        let byTime1 = projection.groups(for: .action, grouping: InboxGroups.Grouping.time.rawValue, accounts: [account], now: now)
        let byTime2 = projection.groups(for: .action, grouping: InboxGroups.Grouping.time.rawValue, accounts: [account], now: now)
        #expect(byTime1 == byTime2)
        #expect(byTime1.map(\.key) == ["today", "yesterday"])
        #expect(projection.groupComputeCountForTests == 3)
    }

    @Test func projectionCachesMergedDoneHistorySortPerRevisionAndFilter() throws {
        let recentDone = try decodeItem(id: "d1", title: "Recent", done: true, doneAt: "2027-01-15T09:00:00Z")
        let histNewer = try decodeItem(id: "d2", title: "Hist Newer", done: true, doneAt: "2027-01-15T10:00:00Z")
        let histDup = try decodeItem(id: "d1", title: "Duplicate", done: true, doneAt: "2027-01-15T09:00:00Z")
        let histOlder = try decodeItem(id: "d3", title: "Hist Older", done: true, doneAt: "2027-01-12T08:00:00Z")

        let filter = InboxProjection.Filter()
        let projection = InboxProjection(items: [recentDone], filter: filter)

        let first = projection.mergedDone(history: [histOlder, histDup, histNewer], historyRevision: 1, filter: filter)
        let second = projection.mergedDone(history: [histOlder, histDup, histNewer], historyRevision: 1, filter: filter)
        #expect(first.map(\.id) == ["d2", "d1", "d3"])
        #expect(second == first)
        #expect(projection.doneMergeSortCountForTests == 1)

        // New history revision invalidates cache and recomputes.
        let histExtra = try decodeItem(id: "d4", title: "Hist Extra", done: true, doneAt: "2027-01-15T11:00:00Z")
        let third = projection.mergedDone(history: [histOlder, histDup, histNewer, histExtra], historyRevision: 2, filter: filter)
        #expect(third.map(\.id) == ["d4", "d2", "d1", "d3"])
        #expect(projection.doneMergeSortCountForTests == 2)
    }

    // MARK: - Structural & modularization contract

    @Test func inboxViewSplitIntoFourFilesWithNarrowDetailObservation() throws {
        let dir = Self.repoRoot.appending(path: "apple/Persona/Views/Inbox")
        let main = try String(contentsOf: dir.appending(path: "InboxView.swift"), encoding: .utf8)
        let detail = try String(contentsOf: dir.appending(path: "InboxDetailView.swift"), encoding: .utf8)
        let rows = try String(contentsOf: dir.appending(path: "InboxRowViews.swift"), encoding: .utf8)
        let filters = try String(contentsOf: dir.appending(path: "InboxFiltersAndEmpty.swift"), encoding: .utf8)

        #expect(main.components(separatedBy: .newlines).count < 1700)
        #expect(main.contains("struct InboxView: View"))
        #expect(main.contains("struct InboxPage: View"))
        #expect(main.contains("struct InboxSourceVisibility"))

        #expect(detail.contains("struct InboxDetailView: View"))
        #expect(detail.contains("InboxStore.shared.item(for: item.key, fallback: item)"))
        #expect(!detail.contains("InboxStore.shared.items"))
        #expect(!detail.contains("InboxStore.shared.history"))

        #expect(rows.contains("struct InboxRow: View"))
        #expect(rows.contains("struct InboxDraftCard: View"))
        #expect(rows.contains("struct InboxAgentRow: View"))

        #expect(filters.contains("enum InboxSplitPlaceholder"))
        #expect(filters.contains("struct DoneGroup"))
        #expect(filters.contains("struct InboxViewSwitch: View"))
    }
}
