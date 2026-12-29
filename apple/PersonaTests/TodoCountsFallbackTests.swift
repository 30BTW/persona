import Foundation
import Testing
@testable import Persona
import PersonaWire

/// The counts the app works out from filed rows (`TodoCountsFallback`, for several managers and for hubs that send none)
/// answer every case of spec/fixtures/todo-counts as the hub's projection does: each case's rows are filed in the
/// sections its `expected.order` gives, closed when a row with `done_at` is in Just finished or Done (a failed start
/// elsewhere is open), and their counts and the projects' parts of N are compared with the expected ones.
struct TodoCountsFallbackTests {
    private static let file = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
        .deletingLastPathComponent().appending(path: "spec/fixtures/todo-counts/todo_counts.json")

    private struct Case: Decodable {
        struct Input: Decodable { var todos: [TodoItem] }
        struct Expected: Decodable {
            var counts: TodoCounts
            var places: TodoPlaces
            var order: [String: [String]]?
        }
        var name: String
        var input: Input
        var expected: Expected
    }

    private static func cases() throws -> [Case] {
        struct Root: Decodable { var cases: [Case] }
        return try JSON.decoder.decode(Root.self, from: Data(contentsOf: file)).cases
    }

    private static func filed(_ c: Case) throws -> [TodoFiled] {
        var section: [String: TodoListSection] = [:]
        for (s, ids) in c.expected.order ?? [:] { for id in ids { section[id] = TodoListSection(rawValue: s) } }
        return try c.input.todos.map { row in
            let s = try #require(section[row.id], "\(c.name): \(row.id) has no section in expected.order")
            let closed = row.doneAt != nil && (s == TodoListSection.justFinished || s == TodoListSection.done)
            let ask = row.ask
            let asks = ask.map { ["todo:decision@\($0.askedAt)"] } ?? []
            let briefingDecision = ask?.outcome == "decide" && ask?.isForBriefing == true
            let reason: TodoReason = briefingDecision ? .canWait : (ask != nil ? .ownerDecides : .rest)
            return TodoFiled(id: row.id, manager: row.manager, section: s, closed: closed, rank: 0, inactive: false, byView: true,
                             quiet: row.quiet, partOf: row.partOf, project: row.project, asks: asks,
                             reason: reason,
                             askPresent: row.openAsk != nil,
                             supervisionNeedsUser: row.supervision?.state == "needs_user",
                             deliveryOwner: row.delivery?.waitsForOwner == true,
                             independentAsk: false,
                             forBriefing: ask?.forBriefing)
        }
    }

    @Test func everyCaseCountsAsTheHubDoes() throws {
        let cases = try Self.cases()
        #expect(cases.count == 11)
        for c in cases {
            let rows = try Self.filed(c)
            #expect(TodoCountsFallback.counts(rows) == c.expected.counts, "\(c.name)")
            let parts = TodoCountsFallback.needsYouByProject(rows)
            for place in c.expected.places.places where place.kind == TodoPlaceKind.project {
                #expect(parts[place.project ?? ""] ?? 0 == place.needsYou, "\(c.name): \(place.id)")
            }
            let all = c.expected.places.places.first { $0.kind == TodoPlaceKind.allValue }
            #expect(all?.needsYou == TodoCountsFallback.counts(rows).needsYou, "\(c.name): All carries N")
        }
    }

    /// A step its open parent carries counts with its parent only; under a closed parent it counts as the row it is.
    @Test func aStepCountsOnceWithItsParent() {
        func row(_ id: String, _ section: TodoListSection, closed: Bool = false, partOf: String? = nil, quiet: Bool = false) -> TodoFiled {
            TodoFiled(id: id, section: section, closed: closed, rank: 0, inactive: false, byView: true, quiet: quiet, partOf: partOf,
                      project: nil, asks: [])
        }
        let open = [row("p", TodoListSection.needsYou), row("s", TodoListSection.needsYou, partOf: "p")]
        #expect(TodoCountsFallback.counts(open).needsYou == 1 && TodoCountsFallback.carried(open) == ["s"])
        let closedParent = [row("p", TodoListSection.done, closed: true), row("s", TodoListSection.needsYou, partOf: "p")]
        #expect(TodoCountsFallback.counts(closedParent).needsYou == 1 && TodoCountsFallback.carried(closedParent).isEmpty)
    }

    /// An outside decision's association is not a parent step: neither an open nor a quiet parent can take its row or count.
    @Test func anOutsideDecisionCountsIndependentlyOfItsParent() {
        func row(_ id: String, _ section: TodoListSection, partOf: String? = nil, quiet: Bool = false) -> TodoFiled {
            TodoFiled(id: id, section: section, closed: false, rank: 0, inactive: false, byView: true, quiet: quiet, partOf: partOf,
                      project: nil, asks: [])
        }
        let open = [row("p", TodoListSection.needsYou), row("todo_od_1", TodoListSection.needsYou, partOf: "p")]
        #expect(TodoCountsFallback.counts(open).needsYou == 2 && TodoCountsFallback.carried(open).isEmpty)
        let quietParent = [row("p", TodoListSection.needsYou, quiet: true), row("todo_od_1", TodoListSection.needsYou, partOf: "p")]
        #expect(TodoCountsFallback.counts(quietParent).needsYou == 1 && TodoCountsFallback.carried(quietParent).isEmpty)
    }

    /// A held Can wait decision is listed in Needs you without counting, and counts again when an independent live
    /// request, an owner delivery approval, or a cleared briefing hold alerts the owner.
    @Test func canWaitListedNotCountedUnlessIndependentOrReleased() {
        func row(_ id: String, reason: TodoReason = .canWait, forBriefing: Bool? = true, askPresent: Bool = true,
                 supervisionNeedsUser: Bool = false, deliveryOwner: Bool = false, independentAsk: Bool = false) -> TodoFiled {
            TodoFiled(id: id, section: TodoListSection.needsYou, closed: false, rank: 0, inactive: false, byView: true,
                      quiet: false, partOf: nil, project: "kyoto",
                      asks: askPresent ? ["todo:decision@1"] : [],
                      reason: reason, askPresent: askPresent,
                      supervisionNeedsUser: supervisionNeedsUser, deliveryOwner: deliveryOwner,
                      independentAsk: independentAsk, forBriefing: forBriefing)
        }
        let held = [row("held")]
        #expect(TodoCountsFallback.counts(held).needsYou == 0)
        #expect(TodoCountsFallback.counts(held).sections.needsYou == 1)
        #expect(TodoCountsFallback.needsYouByProject(held)["kyoto"] == nil)
        let independent = [row("independent", independentAsk: true)]
        #expect(TodoCountsFallback.counts(independent).needsYou == 1)
        #expect(TodoCountsFallback.needsYouByProject(independent)["kyoto"] == 1)
        let released = [row("released", reason: .ownerDecides, forBriefing: false)]
        #expect(TodoCountsFallback.counts(released).needsYou == 1)
        let cleared = [row("cleared", reason: .canWait, forBriefing: false)]
        #expect(TodoCountsFallback.counts(cleared).needsYou == 1)
        let ownerDecides = [row("owner_decides", reason: .ownerDecides, forBriefing: nil)]
        #expect(TodoCountsFallback.counts(ownerDecides).needsYou == 1)
        let delivery = [row("delivery", deliveryOwner: true)]
        #expect(TodoCountsFallback.counts(delivery).needsYou == 1)
        let bare = [row("bare", askPresent: false)]
        #expect(TodoCountsFallback.counts(bare).needsYou == 1)
        let supervised = [row("supervised", askPresent: false, supervisionNeedsUser: true)]
        #expect(TodoCountsFallback.counts(supervised).needsYou == 0)
        // The todo-board wire omits `freshness`; view-backed recheck parity belongs to Apple U8 client convergence.
    }

    /// Filing carries the view's Can wait reason and asks into the fallback counts.
    @Test func filingCarriesCanWaitMetadataIntoCounts() throws {
        let now = Date(timeIntervalSince1970: 1_800_000_000)
        let askedAt = "2026-11-10T10:00:00Z"
        let ask = try JSON.decoder.decode(TodoAsk.self, from: Data(#"""
            {"outcome":"decide","verdict":"Needs your decision","asked_at":"\#(askedAt)","question":"Which?","for_briefing":true}
            """#.utf8))
        let row = TodoItem(id: "held", title: "Held", createdAt: now, updatedAt: now, ask: ask)
        let heldView = TodoSummary(
            phase: .needsYou, section: .needsYou, reason: .canWait, rank: 0, canWait: true,
            asks: [OwnerAsk(id: "todo:decision@\(askedAt)", kind: OwnerAskKind.decision, home: OwnerAskHome.todo, canWait: true)]
        )
        #expect(TodoCountsFallback.counts(TodoFiling.file([row], views: ["held": heldView], now: now)).needsYou == 0)
        let independentView = TodoSummary(
            phase: .needsYou, section: .needsYou, reason: .canWait, rank: 0, canWait: true,
            asks: [OwnerAsk(id: "todo:decision@\(askedAt)", kind: OwnerAskKind.decision, home: OwnerAskHome.todo),
                   OwnerAsk(id: "run:question@1", kind: OwnerAskKind.question, home: OwnerAskHome.run)]
        )
        #expect(TodoCountsFallback.counts(TodoFiling.file([row], views: ["held": independentView], now: now)).needsYou == 1)
    }

    /// A non-Can-wait Needs you row carrying only its own briefing-held decision ask still counts, matching the hub's
    /// `needsAttention`: `.interrupted` and `.stoppedUnfinished` are not held as Can wait.
    @Test func briefingAskOnOtherNeedsYouReasonsStillCounts() throws {
        let now = Date(timeIntervalSince1970: 1_800_000_000)
        let askedAt = "2026-11-10T10:00:00Z"
        let json = #"{"outcome":"decide","verdict":"Needs your decision","asked_at":"\#(askedAt)","question":"Which?","for_briefing":true}"#
        let ask = try JSON.decoder.decode(TodoAsk.self, from: Data(json.utf8))
        let row = TodoItem(id: "own-ask", title: "Own ask", createdAt: now, updatedAt: now, ask: ask)
        for reason in [TodoReason.interrupted, TodoReason.stoppedUnfinished] {
            let view = TodoSummary(
                phase: .needsYou, section: .needsYou, reason: reason, rank: 0,
                asks: [OwnerAsk(id: "todo:decision@\(askedAt)", kind: OwnerAskKind.decision, home: OwnerAskHome.todo, canWait: true)]
            )
            let filed = TodoFiling.file([row], views: ["own-ask": view], now: now)
            #expect(TodoCountsFallback.counts(filed).needsYou == 1, "\(reason.rawValue)")
        }
    }
}
