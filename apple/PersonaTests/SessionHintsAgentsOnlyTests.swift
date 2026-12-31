import Foundation
import Testing
@testable import Persona
import PersonaAppCore
import PersonaWire

/// What only the Agents list shows (its expanded sections and its headings' counts) reads for `sessions_list` hints at
/// most once a longer window while no Agents list is in sight; the hub's list itself, which the Persona page's
/// conversations and dock come from, keeps its window. Coming into sight releases what waits.
@MainActor
struct SessionHintsAgentsOnlyTests {
    private typealias Page = SessionListPage<Session>

    private static func row(_ title: String) -> Session {
        let json = """
        {"machine_id":"m","session_id":"s","title":"\(title)","cwd":"/tmp/p","status":"working","state":"working"}
        """
        do { return try JSON.decoder.decode(Session.self, from: Data(json.utf8)) }
        catch { fatalError("bad fixture: \(error)") }
    }

    /// A clock the test moves; a window's `sleep` ends once the clock passes its deadline.
    @MainActor private final class ReplayClock {
        private(set) var now = ContinuousClock.now
        private var sleepers: [(deadline: ContinuousClock.Instant, waiter: CheckedContinuation<Void, any Error>)] = []
        private(set) var waits: [Duration] = []

        func window(_ length: @escaping @MainActor () -> Duration) -> HintWindow {
            HintWindow(length: length, now: { [unowned self] in now }, sleep: { [unowned self] wait in
                waits.append(wait)
                let deadline = now.advanced(by: wait)
                try await withCheckedThrowingContinuation { sleepers.append((deadline, $0)) }
            })
        }

        func advance(by step: Duration) async {
            let end = now.advanced(by: step)
            while let next = sleepers.indices.min(by: { sleepers[$0].deadline < sleepers[$1].deadline }),
                  sleepers[next].deadline <= end {
                let sleeper = sleepers.remove(at: next)
                now = sleeper.deadline
                sleeper.waiter.resume()
                await SessionHintsAgentsOnlyTests.drain()
            }
            now = end
        }

        func cancel() { let all = sleepers; sleepers = []; for s in all { s.waiter.resume(throwing: CancellationError()) } }
    }

    private static func drain() async { for _ in 0..<200 { await Task.yield() } }

    @MainActor private final class Hub {
        var revision = "h0"
        private(set) var reads = 0
        func list(_ windowed: HintWindow) -> SessionListModel<Session> {
            SessionListModel<Session>(id: { $0.id }, removalID: { _ in nil }, fetch: { [unowned self] _, _, _ in
                reads += 1
                return Page(sessions: [SessionHintsAgentsOnlyTests.row(revision)], remove: [], hasMore: false, nextCursor: nil,
                            revision: revision, total: 1)
            }, counts: { _ in
                SessionListCounts(total: 1, machine: [:], project: [:], group: [:], state: [:], revision: "counts")
            }, waitForHints: {}, hintWindow: windowed)
        }
    }

    /// A busy fleet's hint every second for a minute, the Persona page in front: the hub's list reads once a 2 s window,
    /// a section once a 10 s window (it read once every 2 s before).
    @Test func outOfSightASectionReadsOnceALongerWindow() async throws {
        let clock = ReplayClock()
        let sessionLists = RuntimeSessionLists()
        sessionLists.makeHintWindow = { clock.window($0) }
        let main = Hub(), section = Hub()
        let list = main.list(sessionLists.hintWindow())
        let page = section.list(sessionLists.agentsOnlyHintWindow())
        defer { list.cancel(); page.cancel(); sessionLists.forget(); clock.cancel() }
        await list.load()
        await page.load()
        let before = (main.reads, section.reads)

        for i in 1...60 {
            main.revision = "h\(i)"
            section.revision = "h\(i)"
            list.invalidate(revision: main.revision)
            page.invalidate(revision: section.revision)
            await Self.drain()
            await clock.advance(by: .seconds(1))
        }
        await clock.advance(by: .seconds(11))
        let mainReads = main.reads - before.0, sectionReads = section.reads - before.1
        #expect(mainReads >= 25 && mainReads <= 31, "the hub's list keeps its 2 s window: \(mainReads)")
        #expect(sectionReads >= 6 && sectionReads <= 7, "a section out of sight reads at most once in 10 s: \(sectionReads)")
        #expect(page.rows.first?.title == "h60" && list.rows.first?.title == "h60", "both end at the last change")
    }

    /// A section waiting out its window reads at once when an Agents list comes into sight, whose window is then the
    /// short one.
    @Test func comingIntoSightReleasesASectionsWait() async throws {
        let clock = ReplayClock()
        let sessionLists = RuntimeSessionLists()
        sessionLists.makeHintWindow = { clock.window($0) }
        let section = Hub()
        let page = section.list(sessionLists.agentsOnlyHintWindow())
        sessionLists.setForTests(page, group: "hub") // released with the hub's lists when one comes into sight
        defer { page.cancel(); sessionLists.forget(); clock.cancel() }
        await page.load()

        section.revision = "h1"
        page.invalidate(revision: section.revision)
        await Self.drain()
        #expect(section.reads == 2, "the first hint after a quiet spell reads at once")
        await clock.advance(by: .milliseconds(100))
        section.revision = "h2"
        page.invalidate(revision: section.revision)
        await Self.drain()
        #expect(clock.waits.contains(RuntimeSessionLists.agentsOnlyOutOfSight - .milliseconds(100)))
        await clock.advance(by: HintWindow.length)
        #expect(section.reads == 2, "still waiting past the hub's list window")

        sessionLists.listInSight(UUID(), true)
        await Self.drain()
        #expect(section.reads == 3 && page.rows.first?.title == "h2", "in sight, what waited reads at once")
    }
}
