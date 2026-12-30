import CoreGraphics
import Foundation
import PersonaWire
import Testing
@testable import Persona

/// Regression tests for the iOS bottom running work line (`WorkLine` / `ChatPin` / `ChatLiveTurnResolver`):
/// 1. Tapping a running work line at the bottom must not extrapolate LazyVStack older-row growth or apply stale
///    unclamped header-recovery deltas that jump screens upward into old history.
/// 2. Completed commands (e.g. `exit code 1`) and ended turns must settle the bottom work line instead of lingering
///    live with a ticking timer when only background work remains or the transcript has already closed the turn.
@MainActor
struct ChatWorkLineScrollAndTimerTests {
    private let t0 = Date(timeIntervalSince1970: 1_782_000_000)

    private func makeItem(
        _ id: String,
        seq: Int,
        role: String = "assistant",
        kind: ItemKind,
        text: String? = nil,
        toolUseID: String? = nil,
        toolName: String? = nil,
        toolInput: JSONValue? = nil,
        isError: Bool? = nil,
        queued: Bool? = nil,
        wake: Bool? = nil,
        task: TaskNote? = nil,
        turnDuration: TurnDurationInfo? = nil
    ) -> Item {
        var item = Item(
            id: id,
            seq: seq,
            ts: t0.addingTimeInterval(TimeInterval(seq)),
            role: role,
            kind: kind,
            text: text,
            toolUseID: toolUseID,
            toolName: toolName,
            toolInput: toolInput,
            isError: isError,
            image: nil
        )
        item.queued = queued
        item.wake = wake
        item.task = task
        item.turnDuration = turnDuration
        return item
    }

    private func makeSession(_ fields: [String: Any]) throws -> Session {
        var payload: [String: Any] = [
            "machine_id": "m1",
            "session_id": "s1",
            "status": "working",
            "state": "working",
        ]
        for (k, v) in fields { payload[k] = v }
        let data = try JSONSerialization.data(withJSONObject: payload)
        return try JSONDecoder().decode(Session.self, from: data)
    }

    // MARK: - Bug 1: Work line tap scroll stability & header recovery

    @Test func chatPinDoesNotExtrapolateContentSizeGrowthWhileHeaderIsDrawn() {
        #expect(!ChatPin.shouldWatchContentGrowth(reported: false, rowDrawn: true))
        #expect(ChatPin.shouldWatchContentGrowth(reported: false, rowDrawn: false))
        #expect(ChatPin.shouldWatchContentGrowth(reported: false, rowDrawn: nil))
        #expect(!ChatPin.shouldWatchContentGrowth(reported: true, rowDrawn: false))
        #expect(!ChatPin.shouldWatchContentGrowth(reported: true, rowDrawn: true))
    }

    @Test func workHeaderRecoveryTreatsSubToleranceMeasuredGapAsNewest() {
        #expect(ChatWorkHeaderRecovery.isAtNewest(reportedAtNewest: true, measuredNewestGap: 200))
        #expect(ChatWorkHeaderRecovery.isAtNewest(reportedAtNewest: false, measuredNewestGap: 0))
        #expect(ChatWorkHeaderRecovery.isAtNewest(reportedAtNewest: false, measuredNewestGap: 3.5))
        #expect(!ChatWorkHeaderRecovery.isAtNewest(reportedAtNewest: false, measuredNewestGap: 25))
        #expect(!ChatWorkHeaderRecovery.isAtNewest(reportedAtNewest: false, measuredNewestGap: nil))
    }

    @Test func workHeaderRecoveryDetectsEvictedHeaderEvenWhenStaleYLooksVisible() {
        // If watch() or layout evicted the header before WorkHeadReport updated `workHeadY`, the stale `y` still
        // sits inside `[target - 1, listMaxY)`. `needsRecovery` must still return true because `rowDrawn == false`.
        #expect(ChatWorkHeaderRecovery.needsRecovery(rowDrawn: false, y: 320, target: 120, listMaxY: 700))
        #expect(!ChatWorkHeaderRecovery.needsRecovery(rowDrawn: true, y: 320, target: 120, listMaxY: 700))
        #expect(ChatWorkHeaderRecovery.needsRecovery(rowDrawn: true, y: 69, target: 149, listMaxY: 700))
        #expect(ChatWorkHeaderRecovery.needsRecovery(rowDrawn: true, y: 705, target: 149, listMaxY: 700))
    }

    @Test func workHeaderRecoveryClampsValidCorrectionAndRejectsStaleMultiScreenDeltas() {
        // Normal inset refinement (#28057): header at y = 69 for target = 149 (+80 pt toward older).
        let refined = ChatWorkHeaderRecovery.correctedOffset(
            currentOffset: 4905,
            targetY: 149,
            measuredY: 69,
            viewportHeight: 700,
            newestOffset: -80,
            oldestOffset: 9000,
            rowDrawn: true
        )
        #expect(refined == 4985)

        // Clamps to scroll bounds instead of overshooting past newest/oldest edges.
        let clampedBottom = ChatWorkHeaderRecovery.correctedOffset(
            currentOffset: -40,
            targetY: 100,
            measuredY: 300,
            viewportHeight: 700,
            newestOffset: -80,
            oldestOffset: 9000,
            rowDrawn: true
        )
        #expect(clampedBottom == -80)

        let clampedTop = ChatWorkHeaderRecovery.correctedOffset(
            currentOffset: 8900,
            targetY: 300,
            measuredY: 100,
            viewportHeight: 700,
            newestOffset: -80,
            oldestOffset: 9000,
            rowDrawn: true
        )
        #expect(clampedTop == 9000)

        // Rejects stale off-screen geometry when the row is not drawn or delta exceeds one viewport height.
        let undrawn = ChatWorkHeaderRecovery.correctedOffset(
            currentOffset: 0,
            targetY: 149,
            measuredY: 69,
            viewportHeight: 700,
            newestOffset: -80,
            oldestOffset: 9000,
            rowDrawn: false
        )
        #expect(undrawn == nil)

        let staleMultiScreen = ChatWorkHeaderRecovery.correctedOffset(
            currentOffset: 0,
            targetY: 149,
            measuredY: -2400,
            viewportHeight: 700,
            newestOffset: -80,
            oldestOffset: 9000,
            rowDrawn: true
        )
        #expect(staleMultiScreen == nil)
    }

    // MARK: - Bug 2: Finished commands & ended turns must not linger ticking

    @Test func turnDurationInfoDecodesValidAndMalformedPayloadsLossily() throws {
        let validJSON = #"{"id":"d1#0","seq":5,"role":"system","kind":"turn_duration","turn_duration":{"duration_ms":79000,"user_item_id":"u1#0"}}"#
        let decoded = try JSONDecoder().decode(Item.self, from: Data(validJSON.utf8))
        #expect(decoded.kind == .turnDuration)
        #expect(decoded.turnDuration?.durationMS == 79_000)
        #expect(decoded.turnDuration?.userItemID == "u1#0")

        let malformedJSON = #"{"id":"d2#0","seq":6,"role":"system","kind":"turn_duration","turn_duration":{"duration_ms":"bad","user_item_id":42}}"#
        let lossy = try JSONDecoder().decode(Item.self, from: Data(malformedJSON.utf8))
        #expect(lossy.kind == .turnDuration)
        #expect(lossy.turnDuration?.durationMS == nil)
        #expect(lossy.turnDuration?.userItemID == nil)
    }

    @Test func terminalTaskNoticeClearsRunningStateOnToolCallWithoutToolResult() {
        let use = makeItem(
            "t2#0",
            seq: 2,
            kind: .toolUse,
            toolUseID: "call-1",
            toolName: "Bash",
            toolInput: .object(["command": .string("curl live"), "description": .string("Fetch live board.json for baseline comparison")])
        )
        let failedNotice = makeItem(
            "n3#0",
            seq: 3,
            role: "system",
            kind: .notice,
            text: "Background command failed",
            task: TaskNote(kind: "shell", status: "failed", title: "Fetch live board.json for baseline comparison", taskID: "bg-1", toolUseID: "call-1", exitCode: 1)
        )
        let rows = ChatStore.buildRows([makeItem("u1#0", seq: 1, role: "user", kind: .text, text: "Check board"), use, failedNotice])
        let call = rows.compactMap { row -> ToolCall? in
            if case .tools(let steps) = row {
                for case .call(let c) in steps { return c }
            }
            return nil
        }.first
        #expect(call != nil)
        #expect(call?.taskTerminal == true)
        #expect(call?.isRunning == false)

        let picked = WorkNow.pick(call.map { [.step(.call($0))] } ?? [])
        #expect(picked?.running.isEmpty == true)

        // Also resolves via launched taskID when the terminal notice omits toolUseID.
        let useByTask = makeItem(
            "t12#0",
            seq: 12,
            kind: .toolUse,
            toolUseID: "call-bg",
            toolName: "Bash",
            toolInput: .object(["command": .string("sleep 5"), "run_in_background": .bool(true)])
        )
        let launchResult = makeItem(
            "r13#0",
            seq: 13,
            role: "user",
            kind: .toolResult,
            text: "Command running in background with ID: task-99",
            toolUseID: "call-bg",
            task: TaskNote(kind: "shell", status: "running", title: "Background job", taskID: "task-99", toolUseID: "call-bg")
        )
        let exitNotice = makeItem(
            "n14#0",
            seq: 14,
            role: "system",
            kind: .notice,
            text: "Exited",
            task: TaskNote(kind: "shell", status: "failed", title: "Background job", taskID: "task-99", exitCode: 1)
        )
        let rowsByTask = ChatStore.buildRows([makeItem("u11#0", seq: 11, role: "user", kind: .text, text: "Run bg"), useByTask, launchResult, exitNotice])
        let callByTask = rowsByTask.compactMap { row -> ToolCall? in
            if case .tools(let steps) = row {
                for case .call(let c) in steps { return c }
            }
            return nil
        }.first
        #expect(callByTask?.taskTerminal == true)
        #expect(callByTask?.isRunning == false)
    }

    @Test func foregroundStateTracksTurnBoundariesAndLateTurnDuration() {
        let u1 = makeItem("u1#0", seq: 1, role: "user", kind: .text, text: "Fetch baseline")
        let use1 = makeItem(
            "t2#0",
            seq: 2,
            kind: .toolUse,
            toolUseID: "call-1",
            toolName: "Bash",
            toolInput: .object(["description": .string("Fetch live board.json for baseline comparison")])
        )
        let fail1 = makeItem("r3#0", seq: 3, role: "user", kind: .toolResult, text: "exit code 1", toolUseID: "call-1", isError: true)
        let dur1 = makeItem("d4#0", seq: 4, role: "system", kind: .turnDuration, turnDuration: TurnDurationInfo(durationMS: 79_000, userItemID: "u1#0"))

        // While the Bash call has no result yet, foreground tool is pending and turn is open.
        let running = ChatBlock.foregroundState(in: [u1, use1])
        #expect(!running.lastTurnClosed)
        #expect(running.hasPendingForegroundTool)

        // After exit code 1 tool result and matching turn_duration, turn is closed with no pending tool.
        let closed = ChatBlock.foregroundState(in: [u1, use1, fail1, dur1])
        #expect(closed.lastTurnClosed)
        #expect(!closed.hasPendingForegroundTool)

        // A late turn_duration naming u1#0 arriving after a new user input u2#0 must not close u2's turn.
        let u2 = makeItem("u5#0", seq: 5, role: "user", kind: .text, text: "Try again")
        let use2 = makeItem("t6#0", seq: 6, kind: .toolUse, toolUseID: "call-2", toolName: "Bash")
        let lateDur = makeItem("d7#0", seq: 7, role: "system", kind: .turnDuration, turnDuration: TurnDurationInfo(durationMS: 79_000, userItemID: "u1#0"))
        let reopened = ChatBlock.foregroundState(in: [u1, use1, fail1, u2, use2, lateDur])
        #expect(!reopened.lastTurnClosed)
        #expect(reopened.hasPendingForegroundTool)

        // Interrupt notice closes the turn even without turn_duration.
        let interrupted = makeItem("n8#0", seq: 8, role: "system", kind: .notice, text: "Interrupted")
        let stopped = ChatBlock.foregroundState(in: [u1, use1, interrupted])
        #expect(stopped.lastTurnClosed)
        #expect(!stopped.hasPendingForegroundTool)

        // Incremental rebuild matches full rebuild for derived foregroundState.
        let full = ChatStore.rebuildWithDerived([u1, use1, fail1, dur1, u2, use2], settled: nil)
        let incremental = ChatStore.rebuildWithDerived([u1, use1, fail1, dur1, u2, use2, makeItem("r8#0", seq: 8, role: "user", kind: .toolResult, text: "ok", toolUseID: "call-2"), makeItem("d9#0", seq: 9, role: "system", kind: .turnDuration, turnDuration: TurnDurationInfo(durationMS: 1200, userItemID: "u5#0"))], settled: full.settled)
        #expect(incremental.derived.foregroundState.lastTurnClosed)
        #expect(!incremental.derived.foregroundState.hasPendingForegroundTool)
    }

    @Test func liveTurnResolverSettlesBackgroundOnlyAndTranscriptClosedTurns() throws {
        let u1 = makeItem("u1#0", seq: 1, role: "user", kind: .text, text: "Fetch baseline")
        let use1 = makeItem(
            "t2#0",
            seq: 2,
            kind: .toolUse,
            toolUseID: "call-1",
            toolName: "Bash",
            toolInput: .object(["description": .string("Fetch live board.json for baseline comparison")])
        )
        let fail1 = makeItem("r3#0", seq: 3, role: "user", kind: .toolResult, text: "exit code 1", toolUseID: "call-1", isError: true)
        let lastBlock = ChatStore.rebuild([u1, use1, fail1], settled: nil).blocks.last

        // 1. Background-only working session (e.g. finished turn with background_working=true) settles liveTurnID to nil.
        let bgSession = try makeSession(["background_working": true])
        let bgResult = ChatLiveTurnResolver.liveTurnID(
            lastBlock: lastBlock,
            status: .working,
            session: bgSession,
            viewingSubagent: false,
            hasLiveText: false,
            workIsForPending: false,
            sendFeedback: nil,
            sendPhase: nil,
            awaitingTurnID: nil,
            lastTurnClosed: false,
            hasPendingForegroundTool: false
        )
        #expect(bgResult == nil)

        // 2. Same background_working=true session STILL stays live when a foreground tool is pending (#40410).
        let bgWithPendingTool = ChatLiveTurnResolver.liveTurnID(
            lastBlock: lastBlock,
            status: .working,
            session: bgSession,
            viewingSubagent: false,
            hasLiveText: false,
            workIsForPending: false,
            sendFeedback: nil,
            sendPhase: nil,
            awaitingTurnID: nil,
            lastTurnClosed: false,
            hasPendingForegroundTool: true
        )
        #expect(bgWithPendingTool == "u1#0")

        // 3. Stale working status on the hub after transcript closed the turn (turn_duration / interrupt) settles to nil.
        let plainWorking = try makeSession(["background_working": false])
        let staleAfterClose = ChatLiveTurnResolver.liveTurnID(
            lastBlock: lastBlock,
            status: .working,
            session: plainWorking,
            viewingSubagent: false,
            hasLiveText: false,
            workIsForPending: false,
            sendFeedback: nil,
            sendPhase: nil,
            awaitingTurnID: nil,
            lastTurnClosed: true,
            hasPendingForegroundTool: false
        )
        #expect(staleAfterClose == nil)

        // 4. Genuine active foreground turn stays live.
        let activeForeground = ChatLiveTurnResolver.liveTurnID(
            lastBlock: lastBlock,
            status: .working,
            session: plainWorking,
            viewingSubagent: false,
            hasLiveText: false,
            workIsForPending: false,
            sendFeedback: nil,
            sendPhase: nil,
            awaitingTurnID: nil,
            lastTurnClosed: false,
            hasPendingForegroundTool: true
        )
        #expect(activeForeground == "u1#0")

        // 5. Waiting in background (background_waiting=true) also settles the finished turn's work line.
        let bgWaiting = try makeSession(["background_waiting": true])
        let waitingResult = ChatLiveTurnResolver.liveTurnID(
            lastBlock: lastBlock,
            status: .working,
            session: bgWaiting,
            viewingSubagent: false,
            hasLiveText: false,
            workIsForPending: false,
            sendFeedback: nil,
            sendPhase: nil,
            awaitingTurnID: nil,
            lastTurnClosed: false,
            hasPendingForegroundTool: false
        )
        #expect(waitingResult == nil)
    }
}
