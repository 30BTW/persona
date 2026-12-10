import Foundation
import PersonaWire
import Testing
@testable import Persona

/// The same whole-round renderer is compiled into iOS, iPadOS and macOS.
@MainActor struct ChatSupervisionLinesTests {
    private func item(_ seq: Int, role: String = "assistant", kind: ItemKind = .text, text: String = "Synthetic answer") -> Item {
        Item(id: "synthetic-\(seq)#0", seq: seq, role: role, kind: kind, text: text)
    }
    private func input(_ seq: Int = 1, level: String? = "triage") -> Item {
        var value = item(seq, role: "user", text: "Complete synthetic supervision input")
        value.injected = Injected(kind: "system", state: "supervise", line: "Synthetic supervision", level: level)
        return value
    }
    private func build(_ items: [Item], open: Set<String> = [], active: Bool = false, streaming: Bool = false,
                       collaborationRoles: Bool = false) -> [ChatLine] {
        let blocks = ChatStore.rebuild(items, settled: nil).blocks
        let live = active ? blocks.last.flatMap { if case .turn(let t) = $0 { t.id } else { nil } } : nil
        return ChatLines(openWork: [], collaborationRoles: collaborationRoles, foldSupervision: true, openSupervision: open, active: active)
            .build(blocks, live: live, streaming: streaming)
    }
    private func quiet(_ lines: [ChatLine]) -> ChatLine? {
        lines.first { if case .supervision = $0.content { true } else { false } }
    }

    private func narration(_ seq: Int) -> Item {
        var value = item(seq, text: "Checking synthetic evidence")
        value.narration = true
        return value
    }

    // Synthetic projection of the Phase 1 supervision prompt envelope.
    private let review = """
    📋 督办：你派出去的任务有 1 个要你处理
    （这是 Persona 的督办消息，不是用户发的。请检查。）
    <persona-supervision level="user" />
    1. 任务「Review the garden guide」（todo_garden，signal=review+report，链接 https://example.com/todos/todo_garden，来源对话：「Garden notes」（garden-chat））：The draft is ready；在 Sample Mac session_id=sample-session
       它说：The examples are checked.
       它在问：Can we share it?
       它给的证据：https://example.com/garden
    """ // i18n-ignore: synthetic hub envelope

    @Test func promotedSupervisionKeepsReplyAndLinksWithLabsOnAndOff() throws {
        var trigger = input(level: "user")
        trigger.text = review
        var answer = item(2, text: "Would you like me to share the garden guide?")
        answer.model = "claude-sonnet-4-6"
        let legacy = build([trigger, answer])
        let enabled = build([trigger, answer], collaborationRoles: true)
        #expect(enabled.map(\.id) == legacy.map(\.id))
        #expect(legacy.allSatisfy { $0.supervisionActivity == nil })
        #expect(enabled.last?.holds(answer.id) == true)
        let card = try #require(enabled.first?.supervisionActivity)
        let task = try #require(card.tasks?.first)
        #expect(card.status == .handled)
        #expect(card.modelName == answer.model.map(replyModelName))
        #expect(task.id == "todo_garden")
        #expect(task.url?.absoluteString == "https://example.com/todos/todo_garden")
        #expect(task.session == "sample-session" && task.machine == "Sample Mac")
        #expect(task.originID == "garden-chat" && task.originTitle == "Garden notes")
        #expect(task.sections.map(\.kind) == [.report, .question, .evidence])
        #expect(task.sections.map(\.text).prefix(2) == ["The examples are checked.", "Can we share it?"])
    }

    @Test func quietOlderPromptFallsBackAndContinuesToRequireManualToolExpansion() throws {
        var trigger = input()
        trigger.text = "Older notification with https://example.com/detail"
        var call = item(2, kind: .toolUse)
        call.toolName = "Bash"
        call.toolUseID = "synthetic-audit"
        let items = [trigger, call]
        let collapsed = build(items, active: true, collaborationRoles: true)
        let header = try #require(quiet(collapsed))
        #expect(header.supervisionActivity?.status == .processing)
        #expect(header.supervisionActivity?.tasks == nil)
        #expect(collapsed.count == 1)
        let expanded = build(items, open: [header.id], active: true, collaborationRoles: true)
        #expect(!expanded.contains { if case .supervisionInput = $0.content { true } else { false } })
        #expect(expanded.contains { if case .work = $0.content { true } else { false } })
        #expect(!expanded.contains { if case .workStep = $0.content { true } else { false } })
    }

    @Test func rejectsIncompleteOrExplicitlyUserAuthoredSupervisionFrames() {
        let userSource = #"""
        <persona-context kind="message-source" url="">
        {"author":"user"}
        </persona-context>
        """#
        #expect(SupervisionActivity.parse(userSource + "\n" + review) == nil)
        let incomplete = review.replacingOccurrences(of: "1.", with: "2.")
        #expect(SupervisionActivity.parse(incomplete) == nil)
    }

    @Test func quietRoundIsOneLineAndExpansionRestoresOriginalInputAndAnswer() {
        var call = item(2, kind: .toolUse)
        call.toolName = "supervision_finish"
        call.toolUseID = "silent-finish"
        var result = item(3, role: "user", kind: .toolResult, text: #"{"visibility":"silent"}"#)
        result.toolUseID = call.toolUseID
        let items = [input(), call, result, item(4)]
        let folded = build(items)
        #expect(folded.count == 1)
        guard let header = quiet(folded) else { Issue.record("missing supervision header"); return }
        let expanded = build(items, open: [header.id])
        #expect(expanded.count == 4)
        #expect(expanded.contains { if case .supervisionInput(let i) = $0.content { i.text == items[0].text } else { false } })
        #expect(expanded.contains { if case .row(.assistant(let i)) = $0.content { i.id == items[3].id } else { false } })
        #expect(build(items).count == 1)
    }

    @Test func recapsContinuationAndTrailingToolsRemainInsideTheSameRecord() {
        var call = item(3, kind: .toolUse)
        call.toolName = "Bash"
        call.toolUseID = "synthetic-call"
        var result = item(4, role: "user", kind: .toolResult, text: "Synthetic result")
        result.toolUseID = call.toolUseID
        let items = [input(), item(2), call, result, item(5, kind: .recap), narration(6)]
        let folded = build(items)
        #expect(folded.count == 1)
        guard case .supervision(_, let trace, _, _)? = quiet(folded)?.content else { return }
        #expect(trace.contains { if case .work(_, let items, _, _, _) = $0.content { items.contains { if case .step(.call(let c)) = $0 { c.result?.text == "Synthetic result" } else { false } } } else { false } })
        #expect(trace.contains { if case .row(.recap) = $0.content { true } else { false } })
        #expect(trace.contains { if case .row(.assistant(let i)) = $0.content { i.seq == 6 } else { false } })
    }

    @Test func nextQueuedUserInputAndItsAnswerNeverJoinSupervision() {
        var next = item(3, role: "user", text: "Real input")
        next.queued = true
        next.clientMsgID = "synthetic-real-user"
        let lines = build([input(), narration(2), next, item(4)])
        #expect(lines.count == 3)
        #expect(quiet(lines) != nil)
        #expect(lines.contains { if case .row(.user(let i)) = $0.content { i.id == next.id } else { false } })
        #expect(lines.last?.holds("synthetic-4#0") == true)
    }

    @Test func userLevelAndRetainedPromotionDisplayOrdinaryLines() {
        #expect(quiet(build([input(level: "user"), narration(2)])) == nil)
        var answer = narration(2)
        answer.supervisionUser = true
        #expect(quiet(build([input(), answer])) == nil)
    }

    @Test func successfulNotifyShowsTheRoundButKeepsTheCallInsideWork() {
        var call = item(2, kind: .toolUse)
        call.toolName = "mcp__persona__notify_user"
        call.toolUseID = "notify"
        var result = item(3, role: "user", kind: .toolResult, text: "sent")
        result.toolUseID = "notify"
        let lines = build([input(), call, result])
        #expect(quiet(lines) == nil)
        #expect(!lines.contains { if case .workStep = $0.content { true } else { false } })
        #expect(lines.contains { if case .work(_, let items, _, _, _) = $0.content { items.contains { if case .step(.call(let c)) = $0 { c.id == call.id } else { false } } } else { false } })
    }

    @Test func completedReplyAfterFailedNotifyStaysVisibleWithCollapsedWork() throws {
        var call = item(2, kind: .toolUse)
        call.toolName = "mcp__persona__notify_user"
        call.toolUseID = "notify"
        var result = item(3, role: "user", kind: .toolResult, text: "Unavailable")
        result.toolUseID = call.toolUseID
        result.isError = true
        let reply = item(4, text: "The example release is ready.")
        let items = [input(), call, result, reply]
        #expect(quiet(build(items, active: true)) != nil)
        let replay = try JSONDecoder().decode([Item].self, from: JSONEncoder().encode(items))
        let shown = build(replay)
        #expect(quiet(shown) == nil)
        #expect(shown.last?.holds(reply.id) == true)
        #expect(shown.contains { if case .work = $0.content { true } else { false } })
        #expect(!shown.contains { if case .workStep = $0.content { true } else { false } })
    }

    @Test func liveTriageHidesStreamingUntilOpenedAndPendingQuestionPromotes() {
        let items = [input(), item(2)]
        let folded = build(items, active: true, streaming: true)
        guard let header = quiet(folded) else { Issue.record("Expected a quiet supervision record"); return }
        #expect(ChatLines.hidesLiveSupervision(folded, open: []))
        #expect(!ChatLines.hidesLiveSupervision(folded, open: [header.id]))
        #expect(!ChatLines.hidesLiveSupervision(folded, open: [], openAll: true))
        var ask = item(3, kind: .toolUse)
        ask.toolName = "mcp__persona__ask_user"
        ask.toolUseID = "pending-ask"
        #expect(quiet(build(items + [ask], active: true)) == nil)
        #expect(quiet(build(items + [ask], active: false)) != nil)
    }

    @Test func resumedLiveTextAfterRecapRemainsQuiet() {
        let lines = build([input(), item(2), item(3, kind: .recap)], active: true, streaming: true)
        #expect(ChatLines.hidesLiveSupervision(lines, open: []))
    }

    @Test func stoppedQuietRoundStillHidesItsPendingStreamUntilTheNextInput() {
        let folded = build([input(), narration(2)])
        guard let header = quiet(folded) else { Issue.record("Expected a quiet supervision record"); return }
        #expect(ChatLines.hidesLiveSupervision(folded, open: []))
        #expect(ChatLines.hidesLiveSupervision(folded + [.day(Date(timeIntervalSince1970: 0))], open: []))
        #expect(!ChatLines.hidesLiveSupervision(folded, open: [header.id]))
        let next = item(3, role: "user", text: "A genuine next input")
        #expect(!ChatLines.hidesLiveSupervision(build([input(), narration(2), next, item(4)]), open: []))
    }

    @Test func splitInjectedInputPartsAreAllRawAuditContentRatherThanUserBubbles() {
        var extra = item(1, role: "user", text: "Additional synthetic model instructions")
        extra.id = "synthetic-1#1"
        let items = [input(), extra, narration(2)]
        let folded = build(items)
        guard let header = quiet(folded) else { Issue.record("Expected a quiet supervision record"); return }
        let expanded = build(items, open: [header.id])
        #expect(!expanded.contains { if case .row(.user) = $0.content { true } else { false } })
        #expect(expanded.contains { if case .supervisionInput(let i) = $0.content { i.text?.contains("Additional synthetic") == true } else { false } })
    }

    @Test func openingAQuietRecordStillRequiresManualWorkExpansion() {
        var call = item(2, kind: .toolUse)
        call.toolName = "Bash"
        call.toolUseID = "synthetic-live-call"
        let blocks = ChatStore.rebuild([input(), call], settled: nil).blocks
        guard case .turn(let turn)? = blocks.last else { return }
        var renderer = ChatLines(openWork: [], foldSupervision: true, active: true)
        let folded = renderer.build(blocks, live: turn.id)
        #expect(folded.count == 1)
        #expect(ChatLines.hidesLiveSupervision(folded, open: []))
        guard let header = quiet(folded) else { Issue.record("Expected a quiet supervision record"); return }
        renderer.openSupervision = [header.id]
        let expanded = renderer.build(blocks, live: turn.id)
        #expect(!expanded.contains { if case .workStep = $0.content { true } else { false } })
        guard let work = expanded.first(where: { if case .work = $0.content { true } else { false } }) else { Issue.record("Missing work summary"); return }
        renderer.openWork = [work.id]
        #expect(renderer.build(blocks, live: turn.id).contains { if case .workStep(_, .step(.call(let c)), _) = $0.content { c.id == call.id } else { false } })
    }

    @Test(arguments: [false, true], [false, true])
    func allToolsAcrossCompactionFoldTogetherIncludingFailedVisibilityTools(compacted: Bool, failed: Bool) throws {
        var read = item(2, kind: .toolUse)
        read.toolName = "mcp__persona__github_read"
        read.toolUseID = "read"
        var readResult = item(3, role: "user", kind: .toolResult, text: "Synthetic repository")
        readResult.toolUseID = read.toolUseID
        var diff = item(4, kind: .toolUse)
        diff.toolName = "mcp__persona__github_diff"
        diff.toolUseID = "diff"
        var diffResult = item(5, role: "user", kind: .toolResult, text: "Synthetic patch")
        diffResult.toolUseID = diff.toolUseID
        var boundary = item(6, kind: .notice, text: ChatStore.compactedText)
        boundary.compact = Compaction(trigger: "auto", preTokens: 167_000)
        var review = item(7, kind: .toolUse)
        review.toolName = "mcp__persona__task_review"
        review.toolUseID = "review"
        review.toolInput = .object(["verdict": .string("accepted")])
        var reviewResult = item(8, role: "user", kind: .toolResult, text: "Accepted synthetic change")
        reviewResult.toolUseID = review.toolUseID
        var finish = item(9, kind: .toolUse)
        finish.toolName = "mcp__persona__supervision_finish"
        finish.toolUseID = "finish"
        var finishResult = item(10, role: "user", kind: .toolResult, text: #"{"visibility":"user"}"#)
        finishResult.toolUseID = finish.toolUseID
        finishResult.isError = failed
        let items = [input(), read, readResult, diff, diffResult] + (compacted ? [boundary] : [])
            + [review, reviewResult, finish, finishResult, item(11, text: "Final synthetic result")]
        for foldSupervision in [false, true] {
            // Rebuild from serialized history too: failure state and compaction metadata must survive reload.
            for history in [items, try JSONDecoder().decode([Item].self, from: JSONEncoder().encode(items))] {
                let blocks = ChatStore.rebuild(history, settled: nil).blocks
                var renderer = ChatLines(openWork: [], foldSupervision: foldSupervision)
                for live in [nil, history[0].id] {
                    let closed = renderer.build(blocks, live: live)
                    #expect(closed.count == 3)
                    #expect(quiet(closed) == nil, "accepted review promotes the round, not its tool rows")
                    #expect(!closed.contains { if case .workStep = $0.content { true } else { false } })
                    let work = try #require(closed.first { if case .work = $0.content { true } else { false } })
                    guard case .work(_, let steps, _, _, _) = work.content else { return }
                    let calls = steps.compactMap { if case .step(.call(let c)) = $0 { c } else { nil } }
                    #expect(calls.map(\.use.toolUseID) == ["read", "diff", "review", "finish"])
                    #expect(calls.last?.result?.isError == failed)
                    #expect(steps.filter(ChatLines.isCompaction).count == (compacted ? 1 : 0))
                    #expect(closed.last?.holds("synthetic-11#0") == true)
                    renderer.openWork = [work.id]
                    let open = renderer.build(blocks, live: live)
                    #expect(open.filter { if case .workStep = $0.content { true } else { false } }.count == (compacted ? 5 : 4))
                    #expect(open.last?.holds("synthetic-11#0") == true)
                    renderer.openWork = []
                    #expect(renderer.build(blocks, live: live).count == 3)
                }
            }
        }
    }

    @Test func agentConversationDoesNotAdoptMainConversationFolding() {
        let blocks = ChatStore.rebuild([input(), item(2)], settled: nil).blocks
        let baseline = ChatLines(openWork: []).build(blocks, live: nil)
        #expect(quiet(baseline) == nil)
        #expect(baseline.count == 2)
    }

    @Test func enabledRoleCallsAreSiblingsOfSupervisionAndCollapsedOrdinaryWork() {
        let role = tool(4, "mcp__persona__task_spawn", ["tier": .string("@review")])
        let ordinary = tool(5, "Read")
        let otherRole = tool(6, "agent_start", ["tier": .string("audit")])
        var result = item(7, role: "user", kind: .toolResult, text: #"{"session_id":"review-thread"}"#)
        result.toolUseID = role.toolUseID
        let blocks = ChatStore.rebuild([input(), narration(2), item(3, role: "user"), role, ordinary, otherRole, result, item(8)],
                                       settled: nil).blocks

        let enabled = ChatLines(openWork: [], collaborationRoles: true, foldSupervision: true).build(blocks, live: nil)
        #expect(quiet(enabled) != nil)
        #expect(enabled.compactMap { line -> String? in
            if case .collaboration(let activity) = line.content { return activity.handle }
            return nil
        } == ["review", "audit"])
        guard let workIndex = enabled.firstIndex(where: { if case .work = $0.content { return true } else { return false } }),
              case .work(let workID, let steps, _, _, _) = enabled[workIndex].content else {
            Issue.record("Expected collapsed ordinary work")
            return
        }
        #expect(steps.map(\.id) == [ToolStep.call(ToolCall(use: ordinary)).id])
        #expect(enabled[workIndex - 1].holds(role.id))
        #expect(enabled[workIndex - 1].holds(result.id))
        #expect(enabled[workIndex + 1].holds(otherRole.id))

        let opened = ChatLines(openWork: [workID], collaborationRoles: true, foldSupervision: true).build(blocks, live: nil)
        #expect(opened.filter { $0.holds(role.id) }.count == 1)
        #expect(opened.contains { if case .workStep = $0.content { return true } else { return false } })

        let disabled = ChatLines(openWork: [], foldSupervision: true).build(blocks, live: nil)
        #expect(disabled.allSatisfy { if case .collaboration = $0.content { return false } else { return true } })
        #expect(disabled.contains { line in
            if case .work(_, let steps, _, _, _) = line.content {
                return steps.contains { if case .step(.call(let call)) = $0 { return call.id == role.id } else { return false } }
            }
            return false
        })
    }

    @Test func onlyPersonaDispatchCallsWithRoleArgumentsBecomeCollaborationRows() {
        #expect(CollaborationCall.handle(ToolCall(use: tool(1, "mcp_persona_task_spawn"))) == "")
        #expect(CollaborationCall.handle(ToolCall(use: tool(2, "mcp__other__task_spawn", ["tier": .string("review")]))) == nil)
        #expect(CollaborationCall.handle(ToolCall(use: tool(3, "agent_start", ["tier": .string("some model")]))) == nil)
        let task: JSONValue = .object(["tier": .string("@review")])
        #expect(CollaborationCall.handle(ToolCall(use: tool(4, "task_plan", ["tasks": .array([task])]))) == "review")
        #expect(CollaborationCall.handle(ToolCall(use: tool(5, "task_plan", ["tasks": .array([task, task])]))) == nil)
    }

    private func tool(_ seq: Int, _ name: String, _ arguments: [String: JSONValue] = [:]) -> Item {
        var result = item(seq, kind: .toolUse)
        result.toolName = name
        result.toolUseID = "synthetic-tool-\(seq)"
        result.toolInput = .object(arguments)
        return result
    }
}
