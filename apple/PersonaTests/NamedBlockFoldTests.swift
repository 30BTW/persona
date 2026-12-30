import Foundation
import Testing
@testable import Persona
import PersonaWire

/// Antigravity gives the blocks of one planner step one `seq` and names them: `#thinking`, `#text`, `#viz<k>`, `#tool<k>`
/// and `#media<k>` after the step's `#0`, before its prompt notice `#1`. A completed work fold can end on one of them
/// while the next block of the same step (the final reply, an Agent call the server never folds) stays outside it.
@MainActor
struct NamedBlockFoldTests {
    private func block(_ seq: Int, _ suffix: String, _ kind: ItemKind, role: String = "assistant", text: String? = nil,
                       tool: String? = nil, call: String? = nil) -> Item {
        Item(id: "\(seq)@step#\(suffix)", seq: seq, ts: Date(timeIntervalSince1970: TimeInterval(seq)), role: role, kind: kind,
             text: text, toolUseID: call, toolName: tool, toolInput: nil, isError: nil, image: nil)
    }

    private func user(_ seq: Int, _ text: String) -> Item { block(seq, "0", .text, role: "user", text: text) }

    private func agent(_ seq: Int, _ index: Int) -> Item {
        block(seq, "tool\(index)", .toolUse, tool: "Agent", call: "call_\(seq)_\(index)")
    }

    /// A completed work fold from the step at `from` (its first block `firstSuffix`) through `throughID`.
    private func fold(_ from: Int, _ firstSuffix: String, through throughSeq: Int, _ throughSuffix: String, tools: Int) -> Item {
        var f = block(from, firstSuffix, .fold)
        f.id = "fold:\(from)@step#\(firstSuffix)"
        f.fold = Fold(items: throughSeq - from + 1, tools: tools, thoughts: 2, until: Date(timeIntervalSince1970: TimeInterval(throughSeq)),
                      throughSeq: throughSeq, throughID: "\(throughSeq)@step#\(throughSuffix)")
        return f
    }

    private func store() -> ChatStore { ChatStore(key: SessionKey(machineID: "test", sessionID: "named-blocks-\(UUID())")) }

    // MARK: Shape A: two folds with unfoldable Agent calls on their last lines and a checkpoint between them

    private var user1: Item { user(10, "Split the review between two helpers") }
    private var fold1: Item { fold(11, "thinking", through: 20, "tool0", tools: 5) }
    private var agentsAfterFold1: [Item] { [agent(20, 1), agent(20, 2)] }
    private var checkpoint: Item { block(24, "0", .notice, role: "system", text: "Conversation compacted") }
    private var fold2: Item { fold(25, "thinking", through: 35, "thinking", tools: 4) }
    private var agentsAfterFold2: [Item] { [agent(35, 0), agent(35, 1)] }
    private var user2: Item { user(40, "Now summarize what changed") }

    private var shapeA: [Item] {
        [user1, fold1] + agentsAfterFold1 + [checkpoint, fold2] + agentsAfterFold2 + [user2]
    }

    // MARK: Shape B: a completed turn whose fold ends on `#thinking` and whose reply is that step's `#text`

    private var fold3: Item { fold(41, "thinking", through: 55, "thinking", tools: 6) }
    private var thinking3: Item { block(55, "thinking", .thinking, text: "Checking the summary") }
    private var reply3: Item { block(55, "text", .text, text: "Three files changed; the tests pass.") }

    private var shapeB: [Item] { [user2, fold3, reply3] }

    @Test func blocksOfOneStepRankInEmissionOrder() {
        let emitted = ["-1", "0", "thinking", "text", "viz0", "viz1", "tool0", "tool2", "tool10", "media0", "media3", "1", "2"]
        let ranks = emitted.map { Item.part(of: "7@step#\($0)") }
        #expect(ranks == ranks.sorted() && Set(ranks).count == ranks.count)
        // Numbered blocks of other runtimes keep their order, however large.
        let numbered = [-1, 0, 1, 9, 10_000, 123_456_789].map { Item.part(of: "line#\($0)") }
        #expect(numbered == numbered.sorted() && Set(numbered).count == numbered.count)
        #expect(Item.part(of: "line") == 0 && Item.part(of: "line#unknown") == 0 && Item.part(of: "line#tool") == 0)
        #expect(Item.part(of: "line#turn_duration") > Item.part(of: "line#99"))
    }

    @Test func aFoldEndingOnANamedBlockHoldsOnlyTheBlocksUpToIt() {
        #expect(fold3.folds(thinking3))
        #expect(!fold3.folds(reply3))
        #expect(!fold1.folds(agent(20, 1)) && fold1.folds(block(20, "tool0", .toolUse, tool: "Bash", call: "call_20_0")))
        #expect(!fold2.folds(agent(35, 0)))
        #expect(!fold1.folds(checkpoint) && !fold2.folds(user2))
    }

    @Test func completedFoldsSurviveAPageWithTheirSameSeqSiblings() {
        let s = store()
        s.merge(shapeA + [fold3, reply3], backlog: true, hasMore: false)
        #expect(s.items.map(\.id) == (shapeA + [fold3, reply3]).map(\.id))
    }

    @Test func theReplySurvivesItsFoldArrivingAfterIt() {
        let s = store()
        s.merge([user2, thinking3, reply3])
        s.merge([fold3])
        #expect(s.items.map(\.id) == shapeB.map(\.id))
        // The latest page again, folded: the same three rows.
        s.merge(shapeB, backlog: true, hasMore: false)
        #expect(s.items.map(\.id) == shapeB.map(\.id))
    }

    @Test func agentCallsSurviveTheirFoldArrivingAfterThem() {
        let s = store()
        let thought = block(35, "thinking", .thinking, text: "Two helpers can take this")
        s.merge([user1, checkpoint, thought] + agentsAfterFold2)
        s.merge([fold2])
        #expect(s.items.map(\.id) == ([user1, checkpoint, fold2] + agentsAfterFold2).map(\.id))
    }

    @Test func aReloadKeepsBothShapes() {
        let s = store()
        let page = ItemSpan(history: "h", from: nil, to: 55)
        s.replace(with: shapeA + [fold3, reply3], hasMore: false, span: page)
        #expect(s.items.map(\.id) == (shapeA + [fold3, reply3]).map(\.id))
        s.replace(with: shapeA + [fold3, reply3], hasMore: false, span: page)
        #expect(s.items.map(\.id) == (shapeA + [fold3, reply3]).map(\.id))
    }

    @Test func cachedSiblingsOfALiveLineComeBack() {
        let cached = [user1, fold1] + agentsAfterFold1 + [checkpoint, fold2] + agentsAfterFold2 + shapeB
        // The live page lost the second Agent call of fold2's last line and the final reply.
        let live = [user1, fold1] + agentsAfterFold1 + [checkpoint, fold2, agent(35, 0), user2, fold3]
        // A line of another record at a live seq still gives way to the live line.
        let otherRecord = Item(id: "35@other#0", seq: 35, ts: nil, role: "user", kind: .text, text: "Another record",
                               toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil)
        let restored = ChatStore.filterMissingCachedItems(
            fullItems: cached + [thinking3, otherRecord],
            liveItems: live,
            existingIDs: Set(live.map(\.id)),
            droppedIDs: [],
            openedFoldEnds: [:],
            effectiveFloor: 0
        )
        #expect(restored.map(\.id) == [agent(35, 1).id, reply3.id])
    }

    // MARK: Rendering

    private func kinds(_ lines: [ChatLine]) -> [String] {
        lines.map { line in
            switch line.content {
            case .row(.user): "user"
            case .row(.assistant): "answer"
            case .work: "work"
            default: "other"
            }
        }
    }

    @Test func bothShapesRenderTheirWorkRows() {
        let blocks = ChatStore.rebuild(shapeA + [fold3, reply3], settled: nil).blocks
        let lines = ChatLines(openWork: []).build(blocks, live: nil)
        let k = kinds(lines)
        let users = k.indices.filter { k[$0] == "user" }
        #expect(users.count == 2, "lines \(k)")
        guard users.count == 2 else { return }
        // Shape A: the first turn's work sits between its message and the next one.
        #expect(k[users[0]..<users[1]].contains("work"), "lines \(k)")
        // Shape B: the second turn's work row sits above its reply, which is the turn's answer.
        let rest = Array(k[users[1]...])
        let work = rest.firstIndex(of: "work"), answer = rest.firstIndex(of: "answer")
        #expect(work != nil && answer != nil && work! < answer!, "lines \(k)")
        #expect(lines.contains { if case .row(.assistant) = $0.content { $0.holds(reply3.id) } else { false } }, "lines \(k)")
        guard case .turn(let t) = blocks.last else { Issue.record("no turn: \(blocks)"); return }
        #expect(t.toolCount == 6)
        if case .assistant(let a) = t.answer { #expect(a.id == reply3.id) } else { Issue.record("answer") }
    }

    @Test func aStoreRendersTheReplyAfterItsLateFold() async {
        let s = store()
        s.merge([user2, thinking3, reply3])
        s.merge([fold3])
        for _ in 0..<200 {
            if case .turn(let t) = s.blocks.last, t.toolCount == 6 { break }
            try? await Task.sleep(for: .milliseconds(10))
        }
        guard case .turn(let t) = s.blocks.last else { Issue.record("no turn: \(s.blocks)"); return }
        #expect(t.toolCount == 6)
        if case .assistant(let a) = t.answer { #expect(a.id == reply3.id) } else { Issue.record("answer") }
    }
}
