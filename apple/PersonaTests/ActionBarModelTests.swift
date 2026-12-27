import Foundation
import Observation
import Testing
@testable import Persona
import PersonaWire

/// The action bar's lists and counts, worked out off the main thread (#40471): only when the data changed, the first draw
/// at once, a burst of pushes followed closely, and a result kept to the conversation it was asked for.
@MainActor @Suite(.serialized)
struct ActionBarModelTests {
    private let now = Date(timeIntervalSince1970: 1_800_000_000)

    @MainActor @Observable final class Source {
        var todos: [TodoItem] = []
        /// Which push the data is (carried to the work in an input it does not read).
        var push = 0
    }

    actor Gate {
        private var open = false
        private var waiters: [CheckedContinuation<Void, Never>] = []
        private(set) var arrived = 0
        func wait() async {
            arrived += 1
            if open { return }
            await withCheckedContinuation { waiters.append($0) }
        }
        func release() {
            open = true
            for waiter in waiters { waiter.resume() }
            waiters = []
        }
    }

    private func todo(_ id: String, at minutesAgo: Double, running: Bool = false, done: Bool = false) -> TodoItem {
        func iso(_ m: Double) -> String { (now - m * 60).formatted(.iso8601) }
        var t: [String: Any] = ["id": id, "title": "task \(id)", "origin": "main", "created_at": iso(minutesAgo), "updated_at": iso(minutesAgo)]
        if running { t["agents"] = [["machine_id": "mac", "session_id": "s-" + id, "linked_at": iso(minutesAgo)]] }
        if done { t["done_at"] = iso(1) }
        return try! JSON.decoder.decode(TodoItem.self, from: JSONSerialization.data(withJSONObject: t))
    }

    private func inputs(_ conversation: String, _ source: Source) -> ActionBarInputs {
        ActionBarInputs(conversation: conversation, main: "main", group: "", isMain: conversation == "main",
                        todos: Dictionary(uniqueKeysWithValues: source.todos.map { ($0.id, $0) }), sessions: [:], interactions: [],
                        plans: [:], feed: [], now: now, restored: [:], going: [], views: [:], superseded: nil, waitingMessages: [],
                        hiddenDecisions: [], asks: [], groupsNeedsYou: false, titles: ["push": "\(source.push)"], summary: nil)
    }

    private func settle(_ model: ActionBarModel) async throws {
        for _ in 0..<400 {
            for _ in 0..<20 { await Task.yield() }
            if model.idle { return }
            try await Task.sleep(for: .milliseconds(5))
        }
        Issue.record("the model did not settle")
    }

    @Test func theFirstDrawIsWorkedOutAtOnce() {
        let source = Source()
        source.todos = (0..<5).map { todo("t\($0)", at: Double($0)) }
        let model = ActionBarModel { [self] in inputs("main", source) }
        let content = model.current()
        #expect(content == AssistantActionBar.work(inputs("main", source)))
        #expect(model.worked == 0, "nothing waited for the background")
    }

    @Test func theSameDataPushedAHundredTimesIsNotWorkedOutAgain() async throws {
        let source = Source()
        source.todos = (0..<20).map { todo("t\($0)", at: Double($0)) }
        let model = ActionBarModel { [self] in inputs("main", source) }
        model.appeared()
        _ = model.current()
        try await settle(model)
        let worked = model.worked, revision = model.revision, refreshed = model.refreshed
        for _ in 0..<100 {
            // An assignment through the subscript notifies the observers even with the same value (a whole equal array
            // assigned notifies no one): the push reaches the model, with the same data.
            source.todos[0] = source.todos[0]
            try await settle(model)
        }
        #expect(model.refreshed >= refreshed + 100, "each push read the inputs again")
        #expect(model.worked == worked, "no work")
        #expect(model.revision == revision, "no redraw")

        source.todos[0] = todo("t0", at: 0, done: true)
        try await settle(model)
        #expect(model.worked == worked + 1)
        #expect(model.revision == revision + 1)
        #expect(model.content == AssistantActionBar.work(inputs("main", source)))
    }

    /// Pushes every 5 ms for 1 s on 300 to-dos: how far behind the bar's counts fall. Each push's lag is the time from the
    /// push to the first result worked out from it or a later push. Printed as ACTION-BAR-LAG for the PR.
    @Test func aBurstOfPushesIsFollowedClosely() async throws {
        let source = Source()
        source.todos = (0..<300).map { todo("t\($0)", at: Double($0), running: $0 % 3 == 0) }
        let model = ActionBarModel { [self] in inputs("main", source) }
        var taken: [(push: Int, at: ContinuousClock.Instant)] = []
        model.taken = { inputs, _ in taken.append((Int(inputs.titles["push"] ?? "") ?? -1, .now)) }
        model.appeared()
        _ = model.current()
        try await settle(model)
        taken = []
        var pushed: [ContinuousClock.Instant] = []
        for i in 1...200 {
            let k = i % 300
            source.todos[k] = todo("t\(k)", at: Double(k), running: k % 3 == 0, done: source.todos[k].doneAt == nil)
            source.push = i
            pushed.append(.now)
            try await Task.sleep(for: .milliseconds(5))
        }
        try await settle(model)
        var lags: [Double] = []
        for (i, at) in pushed.enumerated() {
            guard let first = taken.first(where: { $0.push >= i + 1 && $0.at >= at }) else { Issue.record("push \(i + 1) never taken"); continue }
            lags.append(Double((first.at - at).components.attoseconds) / 1e15 + Double((first.at - at).components.seconds) * 1000)
        }
        let sorted = lags.sorted()
        let p50 = sorted[sorted.count / 2], p95 = sorted[Int(Double(sorted.count) * 0.95)], worst = sorted.last ?? 0
        print(String(format: "ACTION-BAR-LAG pushes=%d results=%d p50=%.1fms p95=%.1fms max=%.1fms last=%.1fms",
                     pushed.count, taken.count, p50, p95, worst, lags.last ?? 0))
        #expect(taken.last?.push == 200, "the last push is shown")
        #expect(model.content == AssistantActionBar.work(inputs("main", source)))
        #expect(worst < 1000)
    }

    /// A result worked out for one conversation, late because the person switched to another meanwhile, lands on its own
    /// conversation's model only.
    @Test func aResultLateFromASwitchStaysWithItsConversation() async throws {
        let a = Source(), b = Source()
        a.todos = [todo("a1", at: 1)]
        b.todos = [todo("b1", at: 1), todo("b2", at: 2)]
        let gate = Gate()
        let modelA = ActionBarModel(gather: { [self] in inputs("main", a) }, work: { inputs in
            await gate.wait()
            return AssistantActionBar.work(inputs)
        })
        let modelB = ActionBarModel { [self] in inputs("main", b) }
        modelA.appeared()
        _ = modelA.current()
        try await waitForRefreshTest { modelA.idle }
        a.todos.append(todo("a2", at: 0))
        for _ in 0..<500 {
            if await gate.arrived > 0 { break }
            try await Task.sleep(for: .milliseconds(2))
        }
        #expect(await gate.arrived == 1, "A's work is under way")

        modelA.disappeared() // the switch
        modelB.appeared()
        let shownB = modelB.current()
        b.todos.append(todo("b3", at: 0))
        try await settle(modelB)
        let revisionB = modelB.revision
        await gate.release()
        try await settle(modelA)
        try await settle(modelB)
        #expect(modelB.revision == revisionB, "A's result did not redraw B")
        #expect(modelB.content == AssistantActionBar.work(inputs("main", b)))
        #expect(modelB.content != shownB)
        #expect(modelA.content == AssistantActionBar.work(inputs("main", a)))
        #expect(modelA.content != modelB.content)
    }

    /// The bar covered by a pushed page while its data changes: coming back asks for a draw, which works it out at once.
    @Test func aChangeWhileAwayRedrawsOnReturn() async throws {
        let source = Source()
        source.todos = (0..<5).map { todo("t\($0)", at: Double($0)) }
        let model = ActionBarModel { [self] in inputs("main", source) }
        model.appeared()
        _ = model.current()
        try await settle(model)
        model.disappeared()
        source.todos[0] = todo("t0", at: 0, done: true)
        try await settle(model)
        let revision = model.revision, worked = model.worked
        model.appeared()
        #expect(model.revision == revision + 1, "a draw is asked for")
        #expect(model.current() == AssistantActionBar.work(inputs("main", source)))
        #expect(model.worked == worked, "worked out in that draw, not waited for")
    }

    /// Away while only the clock moved (a supervisor's review turned overdue meanwhile): coming back works it out again
    /// at once in the background, not at the next minute's tick (#41247 review).
    @Test func aReturnAfterOnlyTheClockMovedWorksItOutAgain() async throws {
        let source = Source()
        source.todos = (0..<5).map { todo("t\($0)", at: Double($0)) }
        var clock = now
        let model = ActionBarModel { [self] in
            var read = inputs("main", source)
            read.now = clock
            return read
        }
        model.appeared()
        _ = model.current()
        try await settle(model)
        model.disappeared()
        clock = now + 60 // the minute: the 1 s skip after a draw stays far below it
        let worked = model.worked
        model.appeared()
        try await settle(model)
        #expect(model.worked == worked + 1, "worked out again for the clock")
        var expected = inputs("main", source)
        expected.now = clock
        #expect(model.content == AssistantActionBar.work(expected))
    }

    /// The first draw works it out at once; the appearance and the bar's loop starting right after it tick, and find
    /// nothing to work out for a clock under a second old (#41247 review).
    @Test func theTicksRightAfterTheFirstDrawWorkNothingOut() async throws {
        let source = Source()
        source.todos = (0..<5).map { todo("t\($0)", at: Double($0)) }
        let model = ActionBarModel { [self] in inputs("main", source) }
        _ = model.current()
        model.appeared()
        model.tick()
        try await settle(model)
        #expect(model.worked == 0, "nothing worked out in the background")
    }

    /// A background result still under way while the bar went away and came back with newer data does not replace what
    /// that return worked out.
    @Test func aLateResultDoesNotReplaceANewerDraw() async throws {
        let source = Source()
        source.todos = (0..<5).map { todo("t\($0)", at: Double($0)) }
        let gate = Gate()
        let model = ActionBarModel(gather: { [self] in inputs("main", source) }, work: { inputs in
            await gate.wait()
            return AssistantActionBar.work(inputs)
        })
        model.appeared()
        _ = model.current()
        try await waitForRefreshTest { model.idle }
        source.todos[1] = todo("t1", at: 1, done: true)
        for _ in 0..<500 {
            if await gate.arrived > 0 { break }
            try await Task.sleep(for: .milliseconds(2))
        }
        model.disappeared()
        source.todos[2] = todo("t2", at: 2, done: true)
        for _ in 0..<20 { await Task.yield() }
        model.appeared()
        let drawn = model.current()
        #expect(drawn == AssistantActionBar.work(inputs("main", source)))
        await gate.release()
        try await settle(model)
        #expect(model.content == AssistantActionBar.work(inputs("main", source)), "the late result did not replace it")
    }

    @Test func eachConversationHasItsOwnModel() {
        let one = ActionBarModel.model("conversation-one", key: nil)
        #expect(ActionBarModel.model("conversation-one", key: nil) === one)
        #expect(ActionBarModel.model("conversation-two", key: nil) !== one)
        // The main conversation moved to another computer: its key's computer changed, and so does the model, which
        // reads the conversation's own asks by that key.
        let onMac = SessionKey(group: "", machineID: "mac-a", sessionID: "conversation-one")
        let onBox = SessionKey(group: "", machineID: "box-b", sessionID: "conversation-one")
        let first = ActionBarModel.model("conversation-one", key: onMac)
        #expect(ActionBarModel.model("conversation-one", key: onMac) === first)
        #expect(ActionBarModel.model("conversation-one", key: onBox) !== first)

        // Switching managers on a multi-manager hub must never hit another manager's cached model.
        let primary = ActionBarModel.model("conversation-one", key: onMac, manager: "assistant")
        let secondary = ActionBarModel.model("conversation-one", key: onMac, manager: "m-second")
        #expect(ActionBarModel.model("conversation-one", key: onMac, manager: "assistant") === primary)
        #expect(ActionBarModel.model("conversation-one", key: onMac, manager: "m-second") === secondary)
        #expect(primary !== secondary)
        #expect(primary !== first)
        #expect(ActionBarModel.existing(for: .init(conversation: "conversation-one", group: "", machine: "mac-a", manager: "m-second")) === secondary)
        #expect(ActionBarModel.existing(for: .init(conversation: "never-created", group: "", machine: nil, manager: "m-second")) == nil)
    }

    @Test func changingShownManagerInvalidatesSameDataAndRecomputes() throws {
        let rosterJSON = #"""
        {"default":"assistant","managers":[
          {"id":"assistant","name":"Primary","online":true,"default":true,"builtin":true},
          {"id":"m-second","name":"Secondary","online":true}]}
        """#
        let roster = ManagerRoster(try JSON.decoder.decode(APIClient.ManagerList.self, from: Data(rosterJSON.utf8)))
        let source = Source()
        source.todos = [todo("t1", at: 5)]

        var primary = inputs("main", source)
        primary.shown = AssistantLists.Shown(roster: roster, manager: "assistant")
        var secondary = primary
        secondary.shown = AssistantLists.Shown(roster: roster, manager: "m-second")

        #expect(!primary.sameData(as: secondary), "switching shown manager must trigger recomputation")
        #expect(AssistantActionBar.work(primary).running.map(\.id) == ["task:t1"])
        #expect(AssistantActionBar.work(secondary).running.isEmpty, "unstamped default task stays out of secondary manager")
    }
}
