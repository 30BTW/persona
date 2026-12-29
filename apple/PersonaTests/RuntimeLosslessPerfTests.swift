import Foundation
import PersonaKit
import PersonaWire
import Testing
import UIKit
@testable import Persona

struct RuntimeLosslessPerfTests {
    private func ip(_ a: Int, _ b: Int, _ c: Int, _ d: Int) -> String { "\(a).\(b).\(c).\(d)" }

    @Test func hubProbeTimeoutTightensPrivateLANOnly() throws {
        let lan = try #require(URL(string: "http://\(ip(192, 168, 1, 42)):8080"))
        let rfc1918 = try #require(URL(string: "https://\(ip(10, 0, 0, 5)):8443"))
        let bonjour = try #require(URL(string: "http://hub.local:8080"))
        let pub = try #require(URL(string: "https://hub.example.com"))

        #expect(HubRoute.probeTimeout(for: lan) == HubRoute.privateProbeTimeout)
        #expect(HubRoute.probeTimeout(for: rfc1918) == HubRoute.privateProbeTimeout)
        #expect(HubRoute.probeTimeout(for: bonjour) == HubRoute.privateProbeTimeout)
        #expect(HubRoute.privateProbeTimeout >= 0.8 && HubRoute.privateProbeTimeout <= 1.0)
        #expect(HubRoute.probeTimeout(for: pub) == HubRoute.publicProbeTimeout)
        #expect(HubRoute.publicProbeTimeout == 3.0)
    }

    @Test func routeBackoffResumePolicyPreservesShortSamePathSwitch() {
        let policy = RouteBackoffResumePolicy(preserveWindow: .seconds(60))
        let t0 = ContinuousClock.Instant.now

        // Fresh launch / nil suspendedAt clears backoff.
        #expect(policy.shouldClear(suspendedAt: nil, suspendedPathGeneration: nil, now: t0, currentPathGeneration: 1))

        // Short 15s switch on same path preserves backoff.
        #expect(!policy.shouldClear(suspendedAt: t0, suspendedPathGeneration: 3, now: t0 + .seconds(15), currentPathGeneration: 3))

        // Path generation changed -> clears backoff immediately.
        #expect(policy.shouldClear(suspendedAt: t0, suspendedPathGeneration: 3, now: t0 + .seconds(5), currentPathGeneration: 4))

        // Background duration >= 60s -> clears backoff.
        #expect(policy.shouldClear(suspendedAt: t0, suspendedPathGeneration: 3, now: t0 + .seconds(60), currentPathGeneration: 3))
    }

    @Test func messagePhotosDecodeAndPayloadRunOffMainActor() async throws {
        let renderer = UIGraphicsImageRenderer(size: CGSize(width: 64, height: 64))
        let image = renderer.image { ctx in
            UIColor.systemBlue.setFill()
            ctx.fill(CGRect(x: 0, y: 0, width: 64, height: 64))
        }
        let pngData = try #require(image.pngData())

        nonisolated func isMainThreadSync() -> Bool { Thread.isMainThread }
        let result = await Task.detached(priority: .userInitiated) { () -> (offMain: Bool, ok: Bool) in
            let offMain = !isMainThreadSync()
            let decoded = MessagePhotos.decodeImage(pngData)
            let pair = MessagePhotos.decodeAndPayload(pngData, maxSide: 32)
            let ok = decoded != nil && pair != nil && pair?.encoded.1.mime == "image/jpeg" && !(pair?.encoded.1.data.isEmpty ?? true)
            return (offMain, ok)
        }.value

        #expect(result.offMain)
        #expect(result.ok)
    }

    @MainActor
    @Test func sessionsChangedFastPathMatchesFullRebuild() throws {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("sessions-fastpath-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let model = AppModel(stateFolder: dir)
        model.forgetRestoredForTests()
        let ref = MachineRef(group: "", id: "mac")
        let s1 = try JSON.decoder.decode(Session.self, from: Data(
            #"{"machine_id":"mac","session_id":"s1","title":"Build","cwd":"/tmp","status":"working","state":"working","preview":"step 1","updated_at":"2027-01-15T08:00:00Z"}"#.utf8
        ))
        let s2 = try JSON.decoder.decode(Session.self, from: Data(
            #"{"machine_id":"mac","session_id":"s2","title":"Test","cwd":"/tmp","status":"idle","state":"idle","preview":"done","updated_at":"2027-01-15T07:59:00Z"}"#.utf8
        ))
        model.applySessions([ref: [s1, s2]])
        let baselineFastCount = model.sessionsChangedFastPathCount

        // 1) Identical dictionary -> classified as `.unchanged`, and `applySessions` short-circuits without rebuilding.
        if case .unchanged = SessionIncrementalUpdate.classify(from: [ref: [s1, s2]], to: [ref: [s1, s2]], foldsSidesGroups: []) {
            // expected
        } else {
            Issue.record("Expected .unchanged classification for identical session map")
        }
        model.applySessions([ref: [s1, s2]])
        #expect(model.sessionsChangedFastPathCount == baselineFastCount)

        // 2) Single non-assistant session tick (`updatedAt` / `rev`) -> O(1) single-session fast path.
        var s1Updated = s1
        let tickedAt = Date(timeIntervalSince1970: 1_800_000_123)
        s1Updated.updatedAt = tickedAt
        s1Updated.rev = (s1Updated.rev ?? 0) + 1
        model.applySessions([ref: [s1Updated, s2]])
        #expect(model.sessionsChangedFastPathCount == baselineFastCount + 1)
        #expect(model.session(s1.key)?.updatedAt == tickedAt)
        #expect(model.allSessions.first(where: { $0.key == s1.key })?.updatedAt == tickedAt)

        // 3) Status transition -> falls back to full rebuild (does NOT increment fast path).
        var s1Idle = s1Updated
        s1Idle.status = .idle
        s1Idle.state = .idle
        model.applySessions([ref: [s1Idle, s2]])
        #expect(model.sessionsChangedFastPathCount == baselineFastCount + 1)
        #expect(model.session(s1.key)?.status == .idle)
    }

    @MainActor
    @Test func sessionsChangedFastPathRefreshesChildFoldAndDropsSpentUltracodeAsk() throws {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("sessions-fastpath-child-ask-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let model = AppModel(stateFolder: dir)
        model.forgetRestoredForTests()
        let ref = MachineRef(group: "", id: "mac")
        let parent = try JSON.decoder.decode(Session.self, from: Data(
            #"{"machine_id":"mac","session_id":"p1","title":"Parent","cwd":"/tmp","status":"working","state":"working","last_text":"parent","updated_at":"2027-01-15T08:00:00Z"}"#.utf8
        ))
        let child = try JSON.decoder.decode(Session.self, from: Data(
            #"{"machine_id":"mac","session_id":"c1","is_subagent":true,"parent_session_id":"p1","folded_under":"p1","title":"Child","cwd":"/tmp","status":"working","state":"working","last_text":"step 1","updated_at":"2027-01-15T08:00:00Z"}"#.utf8
        ))
        model.applySessions([ref: [parent, child]])

        // Observe parent's child fold cell so `childFoldCells[parent.key]` is active.
        let initialChildren = model.childRows(parent.key)
        #expect(initialChildren.count == 1)
        #expect(initialChildren.first?.lastText == "step 1")

        // Set a non-sending ultracode ask answered at `child` so the next tick spends it.
        model.setUltracodeAskForTests(Ultracode.Ask(on: true, sending: false, answered: child), for: child.key)
        #expect(model.ultracodeAsks[child.key] != nil)

        // Single-session lastText/rev tick on child takes the O(1) fast path AND refreshes childFoldCells + drops spent ask.
        let beforeFast = model.sessionsChangedFastPathCount
        var childTick = child
        childTick.lastText = "step 2"
        childTick.rev = (child.rev ?? 0) + 1
        childTick.updatedAt = Date(timeIntervalSince1970: 1_800_000_200)
        model.applySessions([ref: [parent, childTick]])

        #expect(model.sessionsChangedFastPathCount == beforeFast + 1)
        #expect(model.childRows(parent.key).first?.lastText == "step 2")
        #expect(model.ultracodeAsks[child.key] == nil)
    }

    @MainActor
    @Test func incrementalStreamChunksMatchesFullSplitCharacterByCharacter() {
        let samples: [String] = [
            // Normal multi-paragraph streaming with headings, inline formulas, and code fences.
            "# Title\n\nFirst paragraph with $x^2 + y^2$.\n\n```swift\nlet a = 1\n\nlet b = 2\n```\n\nClosing paragraph.",
            // Four-backtick outer fence containing triple-backtick inner fence and HTML.
            "Intro\n\n````md\n```html\n<div>inside</div>\n\n<p>keep</p>\n```\n````\n\nAfter fence.",
            // Math blocks ($$ and \[...\]) with blank lines inside.
            "Before\n\n$$\na = 1\n\nb = 2\n$$\n\nMiddle\n\n\\[\nc = 3\n\nd = 4\n\\]\n\nAfter math.",
            // Lists and numbered list markers that look tentative while streaming ("1", "1.", "- ").
            "Header\n\n1. First item\n\n2. Second item\n\n- Bullet\n\nFinal text.",
            // Persona view/card blocks.
            "Before card\n\n```persona-view\n{\"fallback\":\"Summary line\"}\n```\n\nAfter card.",
            // Whole-document triggers: reference definition and HTML block appearing mid-stream.
            "Paragraph one [link][ref]\n\nParagraph two\n\n[ref]: https://example.com\n\nTail.",
            "Paragraph one\n\n<div>\nblock\n</div>\n\nAfter HTML.",
            // CRLF line endings.
            "Line one\r\n\r\nLine two\r\n\r\nLine three",
            // Counterexample 1: whitespace-only blank line without literal `\n\n` or `\r\n\r\n`.
            "Para 1\n \nPara 2",
            // Counterexample 2: CRLF opening code fence with LF blank line inside.
            "Intro\r\n```swift\r\nlet x = 1\n\nAfter",
            // Counterexample 3: CRLF before reference definition mid-stream.
            "See [a][ref]\n\nPara 2\r\n[ref]: https://example.com",
            // Counterexample 4: card block whose `fallback` begins with a list continuation marker (`- `).
            "Intro\n\n```persona-view\n{\"fallback\":\"- item\"}\n```"
        ]

        for sample in samples {
            var incremental = IncrementalStreamChunks()
            var prefix = ""
            for ch in sample {
                prefix.append(ch)
                let got = incremental.update(prefix)
                let expectedParts = StreamChunks.split(AssistantCardText.replacingCards(prefix))
                let expectedFormula = InlineFormula.mayBeIn(prefix)
                #expect(got.done == expectedParts.done, "done mismatch at prefix len \(prefix.count)")
                #expect(got.tail == expectedParts.tail, "tail mismatch at prefix len \(prefix.count)")
                #expect(got.hasFormula == expectedFormula, "formula mismatch at prefix len \(prefix.count)")
            }
        }

        // Verify incremental path actually runs on monotonic streaming and recovers on non-monotonic edit.
        var chunker = IncrementalStreamChunks()
        let first = chunker.update("Para 1\n\nPara 2")
        #expect(first.done == ["Para 1"])
        #expect(first.tail == "Para 2")
        let second = chunker.update("Para 1\n\nPara 2 continued\n\nPara 3")
        #expect(second.done == ["Para 1", "Para 2 continued"])
        #expect(second.tail == "Para 3")
        #expect(chunker.incrementalUpdates >= 1)

        // Non-monotonic edit resets cleanly with exact parity.
        let edited = chunker.update("Edited 1\n\nEdited 2")
        let expectedEdited = StreamChunks.split(AssistantCardText.replacingCards("Edited 1\n\nEdited 2"))
        #expect(edited.done == expectedEdited.done)
        #expect(edited.tail == expectedEdited.tail)
    }

    @MainActor
    @Test func sessionsChangedFastPathSkipsFoldedParentPreservingSideRollup() throws {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("sessions-sidefold-fastpath-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let model = AppModel(stateFolder: dir)
        model.linkHooksForTests = (transport: try #require(FakeHub().client.transport), socket: { SyncSocket() })
        model.connectOnly(.demo)
        defer { model.link("")?.received(HubHello(features: ["sessions_list"])) }
        model.link("")?.received(HubHello(features: ["sessions_list", SideFold.feature]))
        model.refoldSides()

        let ref = MachineRef(group: "", id: "mac")
        let parentOld = try JSON.decoder.decode(Session.self, from: Data(
            #"{"machine_id":"mac","session_id":"p1","title":"Parent","cwd":"/tmp","status":"idle","state":"idle","last_text":"parent step 1","rev":1,"pending_interactions":0,"updated_at":"2027-01-15T08:00:00Z"}"#.utf8
        ))
        let side = try JSON.decoder.decode(Session.self, from: Data(
            #"{"machine_id":"mac","session_id":"s1","title":"Side","cwd":"/tmp","status":"idle","state":"needs_you","folded_under":"p1","folded_as":"side","parent_agent_id":"p1","pending_interactions":2,"updated_at":"2027-01-15T08:05:00Z"}"#.utf8
        ))
        model.applySessions([ref: [parentOld, side]])

        let initialParent = try #require(model.allSessions.first { $0.sessionID == "p1" })
        #expect(model.allSessions.count == 1)
        #expect(initialParent.state == .needsYou)
        #expect(initialParent.pendingInteractions == 2)
        #expect(initialParent.updatedAt == side.updatedAt)
        #expect(initialParent.children?.sides == 1)
        #expect(initialParent.children?.sidesNeedsYou == 1)

        // Single-session tick on the raw parent must NOT take the O(1) fast path and overwrite the folded row.
        let beforeFast = model.sessionsChangedFastPathCount
        var parentTick = parentOld
        parentTick.rev = 2
        parentTick.lastText = "parent step 2"
        parentTick.updatedAt = Date(timeIntervalSince1970: (parentOld.updatedAt?.timeIntervalSince1970 ?? 0) + 10)
        model.applySessions([ref: [parentTick, side]])

        #expect(model.sessionsChangedFastPathCount == beforeFast)
        let afterParent = try #require(model.allSessions.first { $0.sessionID == "p1" })
        #expect(afterParent.state == .needsYou)
        #expect(afterParent.pendingInteractions == 2)
        #expect(afterParent.updatedAt == side.updatedAt)
        #expect(afterParent.children?.sides == 1)
        #expect(afterParent.children?.sidesNeedsYou == 1)
        #expect(afterParent.lastText == "parent step 2")

        // Pure classifier also rejects paged parents carrying `children.sides > 0` when side folding is on.
        let pagedParent = try JSON.decoder.decode(Session.self, from: Data(
            #"{"machine_id":"mac","session_id":"p2","title":"Paged","cwd":"/tmp","status":"idle","state":"idle","rev":1,"children":{"total":1,"sides":1,"sides_needs_you":1},"updated_at":"2027-01-15T08:00:00Z"}"#.utf8
        ))
        var pagedTick = pagedParent
        pagedTick.rev = 2
        #expect(!SessionIncrementalUpdate.canFastPath(old: pagedParent, new: pagedTick, foldsSides: true))
    }
}
