import Foundation
import Observation
import Testing
@testable import Persona
import PersonaWire

/// The action bar's refresh protocol (`ActionBarModel`: idle, queued and working, one more for a change meanwhile, the
/// stamp that keeps a late result from replacing a newer draw) and the bar moving between scopes (`ActionBarModels`),
/// checked on seeded random runs (REVIEW.md, "New-FSM anti-rot"; #41247 review).
///
/// A simulated bar shows one scope (a conversation, its hub group, its key's computer) as the view does: it draws on
/// every revision change, calls `appeared` / `disappeared`, and hands over with `ActionBarModels.moved` when its scope
/// changes in place. Background work parks until the run releases it, in any order. After every action the run lets
/// the main actor go until each model is idle or parked, so what happens depends on the seed alone.
///
/// Checked: whenever the bar's model is idle it holds what its scope's data works out to now; a model never works out
/// two results at once; at the end, with everything released, every model shown again holds its latest data. Over all
/// seeds the runs must have dropped late results, released work out of order and switched computers in place.
@MainActor @Suite(.serialized)
struct ActionBarModelPropertyTests {
    private let start = Date(timeIntervalSince1970: 1_800_000_000)

    struct SplitMix: RandomNumberGenerator {
        var state: UInt64
        mutating func next() -> UInt64 {
            state &+= 0x9E37_79B9_7F4A_7C15
            var z = state
            z = (z ^ (z >> 30)) &* 0xBF58_476D_1CE4_E5B9
            z = (z ^ (z >> 27)) &* 0x94D0_49BB_1331_11EB
            return z ^ (z >> 31)
        }

        mutating func pick(_ count: Int) -> Int { Int(next() % UInt64(count)) }
    }

    @MainActor @Observable final class Source {
        var todos: [TodoItem] = []
    }

    @MainActor final class Clock {
        var now: Date
        init(_ now: Date) { self.now = now }
    }

    /// Background work parked until released, and how many of each model's ran at once.
    @MainActor final class Works {
        private var held: [(model: Int, wake: CheckedContinuation<Void, Never>)] = []
        private var open = false
        private var running: [Int: Int] = [:]
        private(set) var parked: [Int: Int] = [:]
        private(set) var most: [Int: Int] = [:]
        private(set) var outOfOrder = 0
        var waiting: Int { held.count }

        func hold(_ model: Int) async {
            if open { return }
            parked[model, default: 0] += 1
            await withCheckedContinuation { held.append((model, $0)) }
        }

        func release(_ index: Int) {
            guard held.indices.contains(index) else { return }
            if index != 0 { outOfOrder += 1 }
            let one = held.remove(at: index)
            parked[one.model, default: 0] -= 1
            one.wake.resume()
        }

        func releaseAll() {
            open = true
            while !held.isEmpty { release(0) }
        }

        func enter(_ model: Int) {
            running[model, default: 0] += 1
            most[model] = max(most[model] ?? 0, running[model] ?? 0)
        }

        func leave(_ model: Int) { running[model, default: 0] -= 1 }
    }

    private func todo(_ id: String, minutesAgo: Double, running: Bool, done: Bool) -> TodoItem {
        func iso(_ m: Double) -> String { (start - m * 60).formatted(.iso8601) }
        var t: [String: Any] = ["id": id, "title": "task \(id)", "origin": "main", "created_at": iso(minutesAgo),
                                "updated_at": iso(minutesAgo)]
        if running { t["agents"] = [["machine_id": "mac", "session_id": "s-" + id, "linked_at": iso(minutesAgo)]] }
        if done { t["done_at"] = iso(1) }
        return try! JSON.decoder.decode(TodoItem.self, from: JSONSerialization.data(withJSONObject: t))
    }

    private func inputs(_ conversation: String, _ source: Source, _ clock: Clock) -> ActionBarInputs {
        ActionBarInputs(conversation: conversation, main: "main", group: "", isMain: false,
                        todos: Dictionary(uniqueKeysWithValues: source.todos.map { ($0.id, $0) }), sessions: [:], interactions: [],
                        plans: [:], feed: [], now: clock.now, restored: [:], going: [], views: [:], superseded: nil,
                        waitingMessages: [], hiddenDecisions: [], asks: [], groupsNeedsYou: false, titles: [:], summary: nil)
    }

    private static let conversations = ["c0", "c1"], machines = ["m0", "m1"], groups = ["", "g1"]

    struct Totals {
        var dropped = 0, outOfOrder = 0, machineSwitches = 0, groupSwitches = 0
    }

    /// A model that never settles stops the run at once, not after every later step has waited its limit.
    struct Unsettled: Error {}

    @Test(.timeLimit(.minutes(2)))
    func everySeededRunEndsOnTheLatestData() async throws {
        var totals = Totals()
        for seed in 0..<80 { try await run(seed: seed, totals: &totals) }
        #expect(totals.dropped > 0, "late results came after a newer draw and were dropped")
        #expect(totals.outOfOrder > 0, "work was released out of order")
        #expect(totals.machineSwitches > 0 && totals.groupSwitches > 0, "the bar switched computer and hub group in place")
    }

    private func run(seed: Int, totals: inout Totals) async throws {
        var random = SplitMix(state: UInt64(seed) &* 0x2545_F491_4F6C_DD1D &+ 1)
        let clock = Clock(start)
        let works = Works()
        // In a fixed order (a dictionary's order changes from one process to the next, and the seed must replay).
        var sources: [ActionBarModel.Scope: Source] = [:], pushable: [Source] = []
        for c in Self.conversations { for g in Self.groups { for m in Self.machines {
            let source = Source()
            source.todos = (0..<4).map { todo("\(c)-\(g)-\(m)-\($0)", minutesAgo: Double($0 * 7), running: $0 % 2 == 0, done: false) }
            sources[ActionBarModel.Scope(conversation: c, group: g, machine: m)] = source
            pushable.append(source)
        } } }
        var made: [ActionBarModel] = []
        var scopeOf: [ObjectIdentifier: ActionBarModel.Scope] = [:]
        let models = ActionBarModels(currentGroup: { "" }, make: { [self] conversation, key in
            let scope = ActionBarModel.Scope(conversation: conversation, group: key?.group ?? "", machine: key?.machineID)
            let source = sources[scope]!, index = made.count
            let model = ActionBarModel(gather: { [self] in inputs(conversation, source, clock) }, work: { inputs in
                await works.enter(index)
                await works.hold(index)
                let result = AssistantActionBar.work(inputs)
                await works.leave(index)
                return result
            })
            made.append(model)
            scopeOf[ObjectIdentifier(model)] = scope
            return model
        })
        func latest(_ model: ActionBarModel) -> ActionTrayContent {
            let scope = scopeOf[ObjectIdentifier(model)]!
            return AssistantActionBar.work(inputs(scope.conversation, sources[scope]!, clock))
        }

        // The simulated bar.
        var conversation = Self.conversations[random.pick(2)]
        var key = SessionKey(group: Self.groups[random.pick(2)], machineID: Self.machines[random.pick(2)], sessionID: "s")
        var shown = false
        var seen: [ObjectIdentifier: Int] = [:]
        func draw() {
            let model = models.model(conversation, key: key)
            _ = model.current()
            seen[ObjectIdentifier(model)] = model.revision
        }
        func drawIfAsked() {
            guard shown else { return }
            let model = models.model(conversation, key: key)
            if seen[ObjectIdentifier(model)] != model.revision { draw() }
        }
        // The view's scope changing in place: the body draws the new scope, then `onChange(of: barScope)` hands over.
        func change(conversation newConversation: String? = nil, machine: String? = nil, group: String? = nil) {
            let old = models.scope(conversation, key: key)
            conversation = newConversation ?? conversation
            key = SessionKey(group: group ?? key.group, machineID: machine ?? key.machineID, sessionID: key.sessionID)
            guard shown else { return }
            draw()
            models.moved(from: old, to: conversation, key: key)
        }
        // Lets the main actor go until every model is idle or has its work parked.
        func letRun() async throws {
            for _ in 0..<1000 {
                for _ in 0..<5 { await Task.yield() }
                drawIfAsked()
                if made.indices.allSatisfy({ made[$0].idle || (works.parked[$0] ?? 0) > 0 }) { return }
                try await Task.sleep(for: .microseconds(200))
            }
            Issue.record("the models did not settle (seed \(seed))")
            throw Unsettled()
        }

        for _ in 0..<50 {
            switch random.pick(12) {
            case 0:
                if shown { draw() }
            case 1:
                let source = pushable[random.pick(pushable.count)], at = random.pick(4)
                let old = source.todos[at]
                source.todos[at] = todo(old.id, minutesAgo: Double(at * 7), running: at % 2 == 0, done: old.doneAt == nil)
            case 2:
                let source = pushable[random.pick(pushable.count)], at = random.pick(4)
                source.todos[at] = source.todos[at] // the same data, pushed
            case 3:
                if shown {
                    models.model(conversation, key: key).disappeared()
                    shown = false
                }
            case 4:
                if !shown {
                    shown = true
                    draw()
                    models.model(conversation, key: key).appeared()
                }
            case 5:
                if shown { totals.machineSwitches += 1 }
                change(machine: key.machineID == "m0" ? "m1" : "m0") // the same conversation on the other computer
            case 6:
                if shown { totals.groupSwitches += 1 }
                change(group: key.group.isEmpty ? "g1" : "")
            case 7:
                change(conversation: conversation == "c0" ? "c1" : "c0")
            case 8:
                change(conversation: conversation == "c0" ? "c1" : "c0", machine: key.machineID == "m0" ? "m1" : "m0")
            case 9:
                clock.now += 60
                if shown { models.model(conversation, key: key).tick() } // the bar's minute loop
            default:
                if works.waiting > 0 { works.release(random.pick(works.waiting)) }
            }
            drawIfAsked()
            try await letRun()
            if shown {
                let model = models.model(conversation, key: key)
                if model.idle {
                    #expect(model.content == latest(model), "idle on screen, the latest data (seed \(seed))")
                }
            }
        }

        works.releaseAll()
        try await letRun()
        if shown {
            let model = models.model(conversation, key: key)
            #expect(model.content == latest(model), "on screen at the end, the latest data (seed \(seed))")
            model.disappeared()
        }
        for index in made.indices {
            #expect((works.most[index] ?? 0) <= 1, "one result at a time (seed \(seed), model \(index))")
            totals.dropped += made[index].dropped
        }
        totals.outOfOrder += works.outOfOrder
        for model in made {
            _ = model.current()
            model.appeared()
            try await letRun()
            #expect(model.current() == latest(model), "shown again, the latest data (seed \(seed))")
            model.disappeared()
        }
    }
}
