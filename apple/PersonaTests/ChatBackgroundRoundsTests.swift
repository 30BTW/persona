import Foundation
import PersonaKit
import SwiftUI
import Testing
import UIKit
@testable import Persona
import PersonaWire

/// Background rounds in the main conversation (docs/apple/ios.md "Background rounds"): rounds another conversation, a
/// follow-up or a scheduled task started fold into one line, keep the supervision rule for what stays shown, never show
/// a scheduled prompt, and group Needs You by supervising conversation. Off, everything is as before.
@MainActor struct ChatBackgroundRoundsTests {
    private func item(_ seq: Int, role: String = "assistant", kind: ItemKind = .text, text: String = "Synthetic answer") -> Item {
        Item(id: "synthetic-\(seq)#0", seq: seq, role: role, kind: kind, text: text)
    }

    private func narration(_ seq: Int) -> Item {
        var value = item(seq, text: "Checking synthetic evidence")
        value.narration = true
        return value
    }

    /// A supervising conversation's message, marked with its source.
    private func relayed(_ seq: Int = 1) -> Item {
        var value = item(seq, role: "user", text: "Synthetic supervisor message")
        value.source = .object(["kind": .string("conversation"), "conversation_id": .string("leader-a"), "title": .string("Release review")])
        return value
    }

    /// A scheduled run (`daily`, so `patrol`) or a follow-up (`once`), marked by the hub.
    private func scheduled(_ seq: Int = 1, state: String) -> Item {
        var value = item(seq, role: "user", text: "Synthetic scheduled prompt for the model")
        value.injected = Injected(kind: "followup", state: state, title: "Morning brief", line: "Synthetic one-line notice",
                                  detail: "Synthetic prompt the user wrote")
        return value
    }

    private func build(_ items: [Item], background: Bool = true, main: Bool = true, relayPreference: Bool? = nil, latestNeedsAttention: Bool = false, open: Set<String> = [], active: Bool = false, pending: BackgroundFoldPending? = nil,
                       presentation: ChatLines.Presentation = .timeline) -> [ChatLine] {
        let blocks = ChatStore.rebuild(items, settled: nil).blocks
        let live = active ? blocks.last.flatMap { if case .turn(let t) = $0 { t.id } else { nil } } : nil
        return ChatLines(openWork: [], foldSupervision: true, foldBackground: background, main: main, foldRoutineRelayReplies: main && relayPreference == true, latestReplyNeedsAttention: latestNeedsAttention, openSupervision: open, active: active, activePending: pending)
            .build(blocks, live: live, presentation: presentation)
    }

    private func toolUse(_ seq: Int, _ name: String, id: String, input: JSONValue? = nil) -> Item {
        var value = item(seq, kind: .toolUse, text: "")
        value.toolName = name
        value.toolUseID = id
        value.toolInput = input
        return value
    }

    private func toolResult(_ seq: Int, of use: Item, text: String, error: Bool = false) -> Item {
        var value = item(seq, role: "user", kind: .toolResult, text: text)
        value.toolUseID = use.toolUseID
        value.isError = error
        return value
    }

    private func supervised(_ seq: Int, text: String = "Synthetic supervision round") -> Item {
        var value = item(seq, role: "user", text: text)
        value.source = .object(["kind": .string("supervision")])
        return value
    }

    private func folded(_ lines: [ChatLine]) -> (line: ChatLine, source: MessageSource?)? {
        for line in lines {
            switch line.content {
            case .supervision(_, _, _, let source):
                return (line, source)
            case .backgroundGroup(_, let members, _, _):
                for member in members {
                    if case .round(let round) = member, case .supervision(_, _, _, let source) = round.content {
                        return (line, source)
                    }
                }
            default:
                continue
            }
        }
        return nil
    }

    private func roundMember(_ line: ChatLine) -> ChatLine? {
        switch line.content {
        case .supervision:
            return line
        case .backgroundGroup(_, let members, _, _):
            for member in members {
                if case .round(let round) = member { return round }
            }
            return nil
        default:
            return nil
        }
    }

    private func askUser(_ seq: Int) -> [Item] {
        var call = item(seq, kind: .toolUse)
        call.toolName = "mcp__persona__ask_user"
        call.toolUseID = "synthetic-ask"
        var result = item(seq + 1, role: "user", kind: .toolResult, text: "Synthetic choice")
        result.toolUseID = call.toolUseID
        return [call, result]
    }

    // MARK: Folding

    @Test func supervisorRoundFoldsAndOpensToItsMessage() throws {
        let items = [relayed(), narration(2)]
        let lines = build(items)
        #expect(lines.count == 1)
        let fold = try #require(folded(lines))
        #expect(fold.source?.kind == "conversation")
        #expect(fold.source?.displayLabel == "Release review")
        let opened = build(items, open: [fold.line.id])
        // The message shows as its source block with its text, not as raw supervision input.
        #expect(!opened.contains { if case .supervisionInput = $0.content { true } else { false } })
        let input = try #require(opened.first { if case .row(.user(let i)) = $0.content { i.id == items[0].id } else { false } })
        #expect(!input.hidesPrompt)
        #expect(opened.contains { if case .row(.assistant(let i)) = $0.content { i.id == items[1].id } else { false } })
    }

    @Test func ownerMarkedInputsStayOpenEvenWithSilentReceipts() {
        var finish = item(2, kind: .toolUse)
        finish.toolName = "mcp__persona__supervision_finish"
        finish.toolUseID = "finish"
        var receipt = item(3, role: "user", kind: .toolResult, text: #"{"visibility":"silent"}"#)
        receipt.toolUseID = "finish"
        for flag in ["owner_subscribed", "owner_quoted"] {
            for kind in ["notice", "conversation", "patrol", "supervision"] {
                var input = item(1, role: "user")
                input.source = .object(["kind": .string(kind), "title": .string("Persona"), flag: .bool(true)])
                let answer = item(4, text: "This answer stays in the main conversation.")
                #expect(MessageSource.of(input)?.ownerVisible == true)
                let lines = build([input, finish, receipt, answer], relayPreference: true)
                #expect(folded(lines) == nil)
                #expect(lines.contains { $0.id == answer.id })
            }
        }
    }

    @Test func collapsedSummaryReadsStructuredOutcomeBeforeReplyAndDropsContext() {
        var finish = item(2, kind: .toolUse)
        finish.toolName = "supervision_finish"
        finish.toolUseID = "finish"
        finish.toolInput = .object(["summary": .string("Previous summary")])
        var result = item(3, role: "user", kind: .toolResult, text: #"{"summary":"**Merged** [review](https://example.com)."}"#)
        result.toolUseID = "finish"
        let answer = item(4, text: "<persona-context kind=\"context\">Private notes</persona-context> **Merged** [review](https://example.com).")
        #expect(ChatLines.backgroundSummary([relayed(), finish, result, answer], results: ["finish": result], source: nil) == "Merged review.")
        #expect(ChatLines.backgroundSummary([relayed(), answer], results: [:], source: nil) == "Merged review.")
    }

    @Test func collapsedSummaryUsesFoldedFinishArguments() {
        var finish = item(2, kind: .toolUse)
        finish.toolName = "persona_call"
        finish.toolUseID = "finish"
        finish.toolInput = .object([
            "name": .string("supervision_finish"),
            "arguments": .object(["summary": .string("The checks passed.")]),
        ])
        #expect(ChatLines.backgroundSummary([relayed(), finish], results: [:], source: nil) == "The checks passed.")
    }

    @Test func inboxFallbackKeepsItsSourceAndCoalescesOnlyTheMatchingReceipt() {
        var notice = item(1, role: "user", text: """
            Inbox auto-forward fallback for task "Release review" (release-task)
            Canonical URL: https://example.com/review/1
            Fallback reason: Agent unavailable

            <persona-untrusted-inbox-event>
            source: example
            inbox_item_id: release-event
            ---
            The release checks have finished.
            </persona-untrusted-inbox-event>
            """)
        notice.source = .object(["kind": .string("notice"), "title": .string("Task Release review")])
        func receipt(_ id: String, task: String, event: String) -> FeedItem {
            FeedItem(id: id, conversation: "main", at: Date(timeIntervalSince1970: 1), kind: .routed, ref: task, body: .object([
                "from": .string("assistant"), "todo_forward_status": .string("fallback"), "inbox_item": .string(event),
                "canonical_url": .string("https://example.com/review/1"),
            ]))
        }
        let matching = receipt("matching", task: "release-task", event: "release-event")
        let otherTask = receipt("other-task", task: "another-task", event: "release-event")
        let otherEvent = receipt("other-event", task: "release-task", event: "another-event")
        let feed = [matching, otherTask, otherEvent]
        let chat = build([notice])
        let lines = ChatLines.mergeFeed(chat, feed, compactBackgroundSources: true)

        #expect(lines.contains { $0.holds(notice.id) })
        #expect(!lines.contains { $0.id == "feed-matching" })
        #expect(lines.contains { $0.id == "feed-other-task" })
        #expect(lines.contains { $0.id == "feed-other-event" })
        #expect(ChatLines.mergeFeed([], [matching], compactBackgroundSources: true).map(\.id) == ["feed-matching"])
        #expect(ChatLines.mergeFeed(chat, feed).contains { $0.id == "feed-matching" })

        var compacted = notice
        compacted.text = compacted.text?.replacingOccurrences(of: "inbox_item_id: release-event\n", with: "")
        #expect(ChatLines.mergeFeed(build([compacted]), [matching], compactBackgroundSources: true)
            .contains { $0.id == "feed-matching" })

        notice.source = nil
        let ownerLines = ChatLines.mergeFeed(build([notice]), feed, compactBackgroundSources: true)
        #expect(ownerLines.contains { $0.id == "feed-matching" })
    }

    @Test(arguments: [nil, false, true] as [Bool?])
    func routineRelayRepliesFoldWithUnifiedBackgroundBoundary(relayPreference: Bool?) throws {
        let answer = item(2, text: "The delegated check finished"), items = [relayed(), narration(2)]
        // The formal reply stays on the timeline whatever the preference; only the unfinished round folds (#38608).
        #expect(folded(build([relayed(), answer], relayPreference: relayPreference)) == nil)
        let lines = build(items, relayPreference: relayPreference)
        let fold = try #require(folded(lines))
        #expect(roundMember(fold.line)?.holds(answer.id) == true)
        #expect(folded(build(items, background: false, relayPreference: relayPreference)) == nil)
        #expect(folded(build(items, main: false, relayPreference: relayPreference)) != nil)
        var direct = item(3, role: "user", text: "What was the result?")
        direct.clientMsgID = "synthetic-user-result"
        let directAnswer = item(4, text: "Here is your requested result.")
        let pending = build(items + [direct, directAnswer, relayed(5)], relayPreference: relayPreference)
        #expect(pending.contains { if case .row(.assistant(let shown)) = $0.content { shown.id == directAnswer.id } else { false } })
    }

    @Test(arguments: [
        #"{"status":"done","awaits_reply":true}"#,
        #"{"status":"done","turn_error_kind":"model_refusal"}"#,
        #"{"status":"blocked"}"#,
        #"{"status":"interrupted"}"#
    ])
    func ownerQuestionsAndAbnormalSessionMarkersStayVisible(_ fields: String) throws {
        let wire = #"{"machine_id":"fixture","session_id":"main","state":"idle","# + fields.dropFirst()
        let session = try JSON.decoder.decode(Session.self, from: Data(wire.utf8))
        let lines = build([relayed(), item(2, text: "Please choose the next step.")],
                          relayPreference: true, latestNeedsAttention: ChatLines.needsReplyAttention(session))
        #expect(folded(lines) == nil)
    }

    @Test func hostFailureCanOverrideASilentRelayReceipt() {
        var finish = item(2, kind: .toolUse)
        finish.toolName = "mcp__persona__supervision_finish"
        finish.toolUseID = "synthetic-silent-finish"
        var receipt = item(3, role: "user", kind: .toolResult, text: #"{"visibility":"silent"}"#)
        receipt.toolUseID = finish.toolUseID
        let reply = item(4, text: "The host reported a failure after this reply.")
        let blocks = ChatStore.rebuild([relayed(), finish, receipt, reply], settled: nil).blocks
        func projection(attention: Bool) -> ChatLines.Projection {
            ChatLines(openWork: [], foldSupervision: true, foldBackground: true, main: true,
                      foldRoutineRelayReplies: true, latestReplyNeedsAttention: attention)
                .projection(blocks, live: nil)
        }
        let failed = projection(attention: true)
        #expect(failed.activity.isEmpty)
        #expect(failed.timeline.contains { $0.holds(reply.id) })

        // Without an attention signal, the same canonical silent round still belongs in Background activity.
        let ordinary = projection(attention: false)
        #expect(ordinary.timeline.isEmpty)
        #expect(ordinary.activity.count == 1)
    }

    @Test func mainRelayReplyStaysFoldedAndInspectable() throws {
        let items = [relayed(), narration(2)]
        let lines = build(items, relayPreference: true)
        let fold = try #require(folded(lines))
        let round = try #require(roundMember(fold.line))
        guard case .supervision(_, let trace, _, _) = round.content else { return }
        #expect(trace.contains { $0.holds(items[1].id) })
        // Plan A: a leader conversation folds the same routine relay reply.
        #expect(folded(build(items, main: false, relayPreference: true)) != nil)
    }

    @Test(arguments: ["daily", "once"])
    func scheduledAndFollowUpRoundsFoldAndHideTheirPrompt(state: String) throws {
        let items = [scheduled(state: state), narration(2)]
        #expect(MessageSource.of(items[0])?.kind == (state == "daily" ? "patrol" : "followup"))
        let lines = build(items)
        let fold = try #require(folded(lines))
        #expect(lines.count == 1)
        let opened = build(items, open: [fold.line.id])
        #expect(!opened.contains { if case .supervisionInput = $0.content { true } else { false } })
        let input = try #require(opened.first { if case .row(.user) = $0.content { true } else { false } })
        #expect(input.hidesPrompt)
        // The final result stays on the timeline (#38608) and the scheduled prompt stays hidden beside it.
        let reply = item(2, text: "The examples are ready.")
        let completed = build([scheduled(state: state), reply])
        #expect(folded(completed) == nil)
        #expect(completed.contains { $0.holds(reply.id) })
        #expect(completed.first { if case .row(.user) = $0.content { true } else { false } }?.hidesPrompt == true)
        // Explicit notification keeps the prompt hidden too.
        var notify = item(3, kind: .toolUse)
        notify.toolName = "mcp__persona__notify_user"
        notify.toolUseID = "synthetic-notify"
        var sent = item(4, role: "user", kind: .toolResult, text: "sent")
        sent.toolUseID = notify.toolUseID
        let shown = build([scheduled(state: state), notify, sent, item(5)])
        #expect(folded(shown) == nil)
        #expect(shown.first { if case .row(.user) = $0.content { true } else { false } }?.hidesPrompt == true)
    }

    @Test func runningLiveTailRoundStaysExpanded() throws {
        let lines = build([relayed(), item(2)], active: true)
        #expect(folded(lines) == nil)
        #expect(lines.contains { if case .row(.assistant(let shown)) = $0.content { shown.id == "synthetic-2#0" } else { false } })
        #expect(!ChatLines.hidesLiveSupervision(lines, open: []))
    }

    @Test func settledAskUserRoundAutoCollapsesWhileActiveCardStaysShown() throws {
        let items = [relayed()] + askUser(2)
        // A settled card (receipt present, no longer pending) collapses into the unified background summary.
        let settled = build(items)
        let fold = try #require(folded(settled))
        let round = try #require(roundMember(fold.line))
        #expect(round.backgroundCategory == .settledApproval)
        #expect(!settled.contains { if case .row(.user) = $0.content { true } else { false } })
        // An active pending interaction or tool call keeps the card fail-visible and expanded.
        let root = ChatStore.rebuild(items, settled: nil).blocks
        for pending in [BackgroundFoldPending(interactionIDs: ["ix-active"]), BackgroundFoldPending(toolUseIDs: ["synthetic-ask"])] {
            var cards = askUser(2)
            cards[1].text = #"{"interaction_id":"ix-active"}"#
            let activeItems = [relayed()] + cards
            let active = ChatLines(openWork: [], foldSupervision: true, foldBackground: true, main: true,
                                   activePending: pending).build(ChatStore.rebuild(activeItems, settled: nil).blocks, live: nil)
            #expect(folded(active) == nil)
            #expect(active.contains { if case .row(.user) = $0.content { true } else { false } })
        }
        _ = root
        // Only a successful call counts: a failed one leaves the round folded without a settled approval.
        var failed = askUser(2)
        failed[1].isError = true
        let failedFold = try #require(folded(build([relayed()] + failed)))
        #expect(try #require(roundMember(failedFold.line)).backgroundCategory == .conversation)
    }

    /// Persona continuing the user's own work keeps the answer shown: a usage-limit continuation, a wake-up, an
    /// untitled follow-up.
    @Test(arguments: ["limit_continue", "wake", "untitled"])
    func continuationOfTheUsersWorkStaysShown(state: String) {
        var question = item(1, role: "user", text: "Synthetic question")
        question.clientMsgID = "synthetic-client"
        var continued = item(3, role: "user", text: "Synthetic continuation")
        if state == "untitled" {
            continued.source = .object(["kind": .string("followup")])
        } else {
            continued.injected = Injected(kind: "followup", state: state, title: state == "wake" ? "Synthetic build" : nil,
                                          line: "Synthetic one-line notice")
        }
        #expect(folded(build([question, item(2), continued, item(4, text: "Synthetic final answer")])) == nil)
    }

    @Test func queuedUserMessageNeverJoinsTheRound() throws {
        var next = item(3, role: "user", text: "A genuine queued message")
        next.queued = true
        next.clientMsgID = "synthetic-sent-by-app"
        let items = [relayed(), narration(2), next, item(4)]
        // The store keeps the queued message in the same turn; the lines cut it out of the round.
        #expect(ChatStore.rebuild(items, settled: nil).blocks.count == 1)
        let lines = build(items)
        #expect(lines.count == 3)
        let fold = try #require(folded(lines))
        #expect(fold.line.id == lines[0].id)
        #expect(lines[1].holds(next.id))
        #expect(lines[2].holds("synthetic-4#0"))
    }

    @Test func recapsInsideStayInside() throws {
        let lines = build([scheduled(state: "daily"), narration(2), item(3, kind: .recap), narration(4)])
        #expect(lines.count == 1)
        let fold = try #require(folded(lines))
        let round = try #require(fold.line.backgroundMemberRound)
        guard case .supervision(_, let trace, _, _) = round.content else { return }
        #expect(trace.contains { if case .row(.recap) = $0.content { true } else { false } })
        #expect(trace.last?.holds("synthetic-4#0") == true)
    }

    // MARK: The switch and other conversations

    @Test func switchOffLooksExactlyAsBefore() {
        for items in [[relayed(), item(2)], [scheduled(state: "daily"), item(2)], [scheduled(state: "once"), item(2)]] {
            let off = build(items, background: false)
            let before = ChatLines(openWork: []).build(ChatStore.rebuild(items, settled: nil).blocks, live: nil)
            #expect(folded(off) == nil)
            #expect(off.map(\.id) == before.map(\.id))
            let hides = off.contains(where: \.hidesPrompt)
            #expect(!hides)
        }
    }

    @Test func onlyTheMainAndLeaderAssistantConversationsFold() {
        #expect(ChatLines.foldsBackground(assistant: true, conversation: "main", main: "main", on: true))
        #expect(!ChatLines.foldsBackground(assistant: true, conversation: "side", main: "main", on: true))
        #expect(!ChatLines.foldsBackground(assistant: true, conversation: "main", main: "main", on: false))
        #expect(!ChatLines.foldsBackground(assistant: false, conversation: "main", main: "main", on: true))
        #expect(!ChatLines.foldsBackground(assistant: true, conversation: "", main: nil, on: true))
        // A leader conversation folds exactly like the main one; another side conversation never does (#6595).
        #expect(ChatLines.foldsBackground(assistant: true, conversation: "lead-1", main: "main", on: true, leaders: ["lead-1", "lead-2"]))
        #expect(ChatLines.foldsBackground(assistant: true, conversation: "lead-2", main: "main", on: true, leaders: ["lead-1", "lead-2"]))
        #expect(!ChatLines.foldsBackground(assistant: true, conversation: "side", main: "main", on: true, leaders: ["lead-1"]))
        #expect(!ChatLines.foldsBackground(assistant: true, conversation: "lead-1", main: "main", on: false, leaders: ["lead-1"]))
        // A missing main still lets a leader fold, and an empty conversation id never does.
        #expect(ChatLines.foldsBackground(assistant: true, conversation: "lead-1", main: nil, on: true, leaders: ["lead-1"]))
        #expect(!ChatLines.foldsBackground(assistant: true, conversation: "", main: nil, on: true, leaders: [""]))
    }

    @Test func aLeaderConversationFoldsTheSameRoundsTheMainChatDoes() throws {
        // The gate on for a leader id drives the same builder option; a relayed round and a patrol round fold while the
        // owner's own exchange stays a normal line.
        var owner = item(5, role: "user", text: "A real request"); owner.clientMsgID = "owner-1"
        let items = [relayed(1), narration(2), scheduled(3, state: "daily"), narration(4), owner, item(6)]
        let lines = build(items, background: true, main: false)
        let sources = lines.flatMap { line -> [MessageSource?] in
            if case .backgroundGroup(_, let members, _, _) = line.content {
                return members.compactMap { member in
                    if case .round(let round) = member, case .supervision(_, _, _, let source) = round.content { return source }
                    return nil
                }
            }
            if case .supervision(_, _, _, let source) = line.content { return [source] }
            return []
        }
        #expect(sources.map { $0?.kind } == ["conversation", "patrol"])
        // the owner's exchange stays outside the folded rounds
        #expect(lines.contains { line in if case .row = line.content { true } else { false } })
        // The same transcript with folding off keeps every exchange open.
        let open = build(items, background: false)
        #expect(open.allSatisfy { line in if case .supervision = line.content { false } else { true } })
    }

    @Test func quietSupervisionRoundsStillOpenToTheirInput() throws {
        var input = item(1, role: "user", text: "Synthetic supervision input")
        input.injected = Injected(kind: "system", state: "supervise", line: "Synthetic supervision", level: "triage")
        let lines = build([input, narration(2)])
        let fold = try #require(folded(lines))
        #expect(fold.source == nil)
        #expect(build([input, narration(2)], open: [fold.line.id]).contains { if case .supervisionInput = $0.content { true } else { false } })
    }

    // MARK: A finished reply (#10440) and the main conversation's supervision (#22931, #24154)

    private func supervisionDigest(_ seq: Int = 1) -> Item {
        var input = item(seq, role: "user", text: "Synthetic supervision digest")
        input.injected = Injected(kind: "system", state: "supervise", line: "Synthetic supervision", level: "triage")
        return input
    }

    /// A supervision round that ends with a formal reply stays shown without a finish receipt, in the main and in a
    /// leader conversation alike, matching the hub and the web (#38608); progress text alone stays folded.
    @Test(arguments: [true, false])
    func aSupervisionRoundsFormalReplyStays(main: Bool) throws {
        let reply = build([supervisionDigest(), item(2)], main: main)
        #expect(folded(reply) == nil)
        #expect(reply.contains { $0.holds("synthetic-2#0") })
        let progress = build([supervisionDigest(), narration(2)], main: main)
        let fold = try #require(folded(progress))
        #expect(fold.source == nil)
        #expect(!progress.contains { if case .supervisionInput = $0.content { true } else { false } })
    }

    @Test func aSourcedBackgroundRoundsFormalReplyStays() {
        let lines = build([relayed(1), item(2)])
        #expect(folded(lines) == nil)
        #expect(lines.contains { $0.holds("synthetic-2#0") })
    }

    /// A folded round sits at its own time among the hub's cards: a card from before the round above it, one from after
    /// it below. Without the round's time the older cards went below the folded line, and the newest round showed above
    /// the cards before it (#24154).
    @Test func aFoldedRoundSitsAtItsTimeAmongFeedCards() throws {
        let t0 = Date(timeIntervalSince1970: 1_800_000_000)
        var first = item(1, role: "user", text: "Synthetic user message")
        first.ts = t0
        var answer = item(2)
        answer.ts = t0.addingTimeInterval(10)
        var digest = supervisionDigest(3)
        digest.ts = t0.addingTimeInterval(600)
        var reply = narration(4)
        reply.ts = t0.addingTimeInterval(610)
        let earlier = FeedItem(id: "earlier-task", conversation: "c1", at: t0.addingTimeInterval(300), kind: .task, ref: "t1", body: nil)
        let later = FeedItem(id: "later-task", conversation: "c1", at: t0.addingTimeInterval(900), kind: .task, ref: "t2", body: nil)
        let merged = ChatLines.mergeFeed(build([first, answer, digest, reply]), [earlier, later])
        let ids = merged.map(\.id)
        let fold = try #require(folded(merged)).line.id
        let card = try #require(ids.firstIndex(of: "feed-earlier-task"))
        let round = try #require(ids.firstIndex(of: fold))
        let next = try #require(ids.firstIndex(of: "feed-later-task"))
        #expect(card < round && round < next, "\(ids)")
    }

    // MARK: Needs You

    private func task(_ id: String) -> ActionTrayContent.Row { .entry(.task(id: id, status: .needsYou, agents: 1)) }

    @Test func needsYouGroupsBySupervisingConversation() {
        let rows: [ActionTrayContent.Row] = [.ask(.init(id: "own", title: "Synthetic ask")), task("t1"), task("t2"), .entry(.plan(id: "p1")),
                                             task("t3"), task("t4"), task("t5")]
        let origins = ["t1": "main", "t2": "leader-a", "t3": "leader-b", "t4": "leader-a"]
        let groups = ActionTrayContent.grouped(rows, conversation: "main", origin: { origins[$0] },
                                               title: { $0 == "leader-a" ? "Release review" : nil })
        #expect(groups.map(\.id) == ["", "leader-a", "leader-b"])
        #expect(groups.map(\.title) == [nil, "Release review", String(localized: "Another conversation")])
        #expect(groups[0].rows.map(\.id) == ["ask:own", "task:t1", "plan:p1", "task:t5"])
        #expect(groups[1].rows.map(\.id) == ["task:t2", "task:t4"])
        #expect(groups.flatMap(\.rows).count == rows.count)
    }

    @Test func needsYouStaysOneListWithOneSupervisorOrTheSwitchOff() {
        let rows = [task("t1"), task("t2")]
        // One other supervisor only, or only the conversation's own: one group, no headers.
        #expect(ActionTrayContent.grouped(rows, conversation: "main", origin: { _ in "leader-a" }, title: { _ in "A" }).isEmpty)
        #expect(ActionTrayContent.grouped(rows, conversation: "main", origin: { _ in "main" }, title: { _ in "A" }).isEmpty)
        var content = ActionTrayContent()
        content.needsYou = rows
        let origins = ["t1": "main", "t2": "leader-a"]
        content.groupNeedsYou(false, conversation: "main", origin: { origins[$0] }, title: { _ in nil })
        #expect(content.needsYouGroups.isEmpty)
        content.groupNeedsYou(true, conversation: "main", origin: { origins[$0] }, title: { _ in nil })
        #expect(content.needsYouGroups.count == 2)
        #expect(content.count(.needsYou) == 2)
    }

    @Test func aFailedOrBlockedReplyShowsOnlyTheAffectedExchange() {
        func silentRound(_ seq: Int) -> [Item] {
            let finish = toolUse(seq + 2, "mcp__persona__supervision_finish", id: "finish-\(seq)")
            return [relayed(seq), item(seq + 1, text: "Synthetic result"), finish,
                    toolResult(seq + 3, of: finish, text: #"{"visibility":"silent"}"#)]
        }
        let items = silentRound(1) + silentRound(5) + [relayed(9)]
        let lines = build(items, relayPreference: true, latestNeedsAttention: true)
        let visible = lines.compactMap { line -> String? in
            if case .row(.assistant(let item)) = line.content { return item.id }
            return nil
        }
        #expect(visible == ["synthetic-6#0"])
        // The other round ended silently: it is on the Background activity page, not folded in the timeline (#13167).
        #expect(!lines.contains { $0.holds("synthetic-2#0") })
        let activity = build(items, relayPreference: true, latestNeedsAttention: true, presentation: .backgroundActivity)
        #expect(folded(activity)?.line.holds("synthetic-2#0") == true)
        #expect(!activity.contains { $0.holds("synthetic-6#0") })
    }

    @Test func aCutOffRelayShowsItsUsualErrorCard() {
        let failure = item(2, text: "API Error: 529 overloaded")
        let lines = build([relayed(), failure], relayPreference: true)
        #expect(lines.contains { if case .apiError(let item, _, _) = $0.content { item.id == failure.id } else { false } })
    }

    // MARK: The setting

    @Test func routineReplyPreferenceWritesWhileBackgroundFoldingIsOff() async throws {
        let hub = FakeHub()
        let model = AppModel(stateFolder: FileManager.default.temporaryDirectory.appending(path: UUID().uuidString))
        model.linkHooksForTests = (transport: try #require(hub.client.transport), socket: { SyncSocket() })
        model.connectOnly(.demo)
        let path = "/api/v1/assistant"
        let expandedOn = #"{"machine_id":"m","launcher":"","cwd":"/tmp","conversations":[],"main_background_folded":false,"fold_routine_relay_replies":true}"#
        let expandedOff = #"{"machine_id":"m","launcher":"","cwd":"/tmp","conversations":[],"main_background_folded":false,"fold_routine_relay_replies":false}"#
        let foldedOff = #"{"machine_id":"m","launcher":"","cwd":"/tmp","conversations":[],"main_background_folded":true,"fold_routine_relay_replies":false}"#
        model.assistantSettingsSaved(try JSON.decoder.decode(APIClient.AssistantState.self, from: Data(expandedOn.utf8)))

        hub.on("PUT", path, json: expandedOff)
        await model.setRoutineRelayReplies(false)
        #expect(hub.sent("PUT", path).count == 1)
        #expect(model.assistantConfig?.foldRoutineRelayReplies == false)
        #expect(!model.mainBackgroundFolded)

        hub.on("PUT", path, json: expandedOn)
        await model.setRoutineRelayReplies(true)
        #expect(hub.sent("PUT", path).count == 2)
        #expect(model.assistantConfig?.foldRoutineRelayReplies == true)
        #expect(!model.mainBackgroundFolded)

        hub.on("PUT", path, json: foldedOff)
        await model.setMainBackgroundFolded(true)
        #expect(hub.sent("PUT", path).count == 3)
        #expect(model.mainBackgroundFolded)
    }

    @Test func settingDecodesOnWhenMissing() throws {
        func decode(_ json: String) throws -> APIClient.AssistantState {
            try JSON.decoder.decode(APIClient.AssistantState.self, from: Data(json.utf8))
        }
        let old = try decode(#"{"machine_id":"box","launcher":"claude","cwd":"/a","conversations":[]}"#)
        #expect(old.mainBackgroundFolded == nil)
        #expect(old.foldRoutineRelayReplies == nil)
        for value in [true, false] {
            let data = Data("{\"machine_id\":\"box\",\"launcher\":\"claude\",\"cwd\":\"/a\",\"conversations\":[],\"fold_routine_relay_replies\":\(value)}".utf8)
            #expect(try JSON.decoder.decode(APIClient.AssistantState.self, from: data).foldRoutineRelayReplies == value)
            let write = try JSONSerialization.jsonObject(with: JSONEncoder().encode(APIClient.AssistantConfigBody(foldRoutineRelayReplies: value))) as? [String: Bool]
            #expect(write == ["fold_routine_relay_replies": value])
        }
        #expect(old.backgroundFolded)
        let off = try decode(#"{"machine_id":"box","launcher":"claude","cwd":"/a","conversations":[],"main_background_folded":false}"#)
        #expect(off.mainBackgroundFolded == false && !off.backgroundFolded)
        let body = try JSONSerialization.jsonObject(with: JSONEncoder().encode(APIClient.AssistantConfigBody(mainBackgroundFolded: false))) as? [String: Any]
        #expect(body?["main_background_folded"] as? Bool == false)
        let other = try JSONSerialization.jsonObject(with: JSONEncoder().encode(APIClient.AssistantConfigBody(timezone: "UTC"))) as? [String: Any]
        #expect(other?["main_background_folded"] == nil)
    }

    @Test func interjectBackgroundDecodesAbsentOnOffAndEncodesSparsely() throws {
        func decode(_ json: String) throws -> APIClient.AssistantState {
            try JSON.decoder.decode(APIClient.AssistantState.self, from: Data(json.utf8))
        }
        let olderHub = try decode(#"{"machine_id":"box","launcher":"claude","cwd":"/a","conversations":[]}"#)
        #expect(olderHub.interjectBackground == nil)
        for value in [false, true] {
            let state = try decode("{\"machine_id\":\"box\",\"launcher\":\"claude\",\"cwd\":\"/a\",\"conversations\":[],\"interject_background\":\(value)}")
            #expect(state.interjectBackground == value)
            let write = try JSONSerialization.jsonObject(with: JSONEncoder().encode(APIClient.AssistantConfigBody(interjectBackground: value))) as? [String: Any]
            #expect(write?["interject_background"] as? Bool == value && write?.count == 1)
        }
        let unrelated = try JSONSerialization.jsonObject(with: JSONEncoder().encode(APIClient.AssistantConfigBody(timezone: "UTC"))) as? [String: Any]
        #expect(unrelated?["interject_background"] == nil)
    }
    // MARK: Unified Plan A boundary (#36137)

    @Test func settledNonUserRoundsMergeIntoOneContiguousBackgroundGroup() throws {
        let patrolAnswer = narration(11)
        let reviewUse = toolUse(21, "mcp__persona__task_review", id: "review-close-10",
                                input: .object(["verdict": .string("accepted"), "summary": .string("all checks pass")]))
        let reviewResult = toolResult(22, of: reviewUse, text: "验收通过，任务已自主关单。")
        let reviewAnswer = narration(23)
        let planUse = toolUse(31, "mcp__persona__task_plan", id: "plan-dispatch",
                              input: .object(["plan_id": .string("plan-done-1")]))
        let planResult = toolResult(32, of: planUse, text: #"{"plan_id":"plan-done-1","state":"completed","dispatched":3}"#)
        let planAnswer = narration(33)
        let followUp = scheduled(40, state: "once")
        let followUpAnswer = narration(41)
        let relay = relayed(50)
        let relayAnswer = narration(51)
        var owner = item(60, role: "user", text: "A real owner follow-up")
        owner.clientMsgID = "synthetic-owner-60"
        let items: [Item] = [
            item(1, role: "user", text: "Synthetic real question"), item(2, text: "Synthetic real answer"),
            scheduled(10, state: "daily"), patrolAnswer,
            supervised(20, text: "Supervise synthetic acceptance"), reviewUse, reviewResult, reviewAnswer,
            supervised(30, text: "Dispatch synthetic plan"), planUse, planResult, planAnswer,
            followUp, followUpAnswer,
            relay, relayAnswer,
            owner, item(61, text: "Synthetic owner answer"),
        ]
        let lines = build(items)
        #expect(lines.count == 5)
        let group = try #require(lines.first { if case .backgroundGroup = $0.content { true } else { false } })
        guard case .backgroundGroup(_, let members, _, let summary) = group.content else { return }
        #expect(members.count == 5)
        #expect(summary.total == 5)
        let counts = Dictionary(uniqueKeysWithValues: summary.parts.map { ($0.category, $0.count) })
        #expect(counts[.patrol] == 2 && counts[.settledApproval] == 2 && counts[.conversation] == 1)
        // No round's progress text opens the group; each stays inside the single expandable background round.
        let rows = lines.compactMap { line -> Item? in
            if case .row(.assistant(let item)) = line.content { return item }
            return nil
        }
        #expect(rows.allSatisfy { $0.id == "synthetic-2#0" || $0.id == "synthetic-61#0" })
        for hidden in [patrolAnswer, reviewAnswer, planAnswer, followUpAnswer, relayAnswer] {
            #expect(!lines.contains { $0.id == hidden.id })
        }
    }

    @Test func openStartCardSplitsTheBackgroundGroupAndStaysVisible() throws {
        let reviewUse = toolUse(21, "mcp__persona__task_review", id: "review-1",
                                input: .object(["verdict": .string("accepted")]))
        let planOpening = supervised(30, text: "Dispatch synthetic plan")
        let planUse = toolUse(31, "mcp__persona__task_plan", id: "plan-dispatch",
                              input: .object(["plan_id": .string("plan-done-1")]))
        let planResult = toolResult(32, of: planUse, text: #"{"plan_id":"plan-done-1","state":"completed","dispatched":3}"#)
        let items: [Item] = [
            scheduled(10, state: "daily"), narration(11),
            supervised(20, text: "Supervise acceptance"), reviewUse,
            toolResult(22, of: reviewUse, text: "验收通过"),
            planOpening, planUse, planResult, item(33, text: "Dispatched 3 tasks — 3 completed."),
            scheduled(40, state: "once"), narration(41),
            relayed(50), narration(51),
        ]
        let lines = build(items, pending: BackgroundFoldPending(planIDs: ["plan-done-1"]))
        let groups = lines.filter { if case .backgroundGroup = $0.content { true } else { false } }
        #expect(groups.count == 2)
        #expect(lines.contains { if case .row(.user(let item)) = $0.content { item.id == planOpening.id } else { false } })
        #expect(!groups.contains { group in
            if case .backgroundGroup(_, let members, _, _) = group.content {
                return members.contains { member in
                    if case .round(let round) = member { return round.holds(planOpening.id) }
                    return false
                }
            }
            return false
        })
    }

    @Test func plainTextStartReceiptWithActivePlanStaysVisibleAndSettledPlanFolds() throws {
        let opening = supervised(10)
        let use = toolUse(11, "mcp__persona__task_plan", id: "plan-plain",
                          input: .object(["plan_id": .string("plan-start-7")]))
        let result = toolResult(12, of: use,
                                text: "Plan plan-start-7 needs the user's Start on its card; nothing has started through this call.")
        let items = [opening, use, result]
        for pending in [BackgroundFoldPending(planIDs: ["plan-start-7"]), BackgroundFoldPending(toolUseIDs: ["plan-plain"])] {
            let active = build(items, pending: pending)
            #expect(folded(active) == nil)
            #expect(active.contains { if case .row(.user(let item)) = $0.content { item.id == opening.id } else { false } })
        }
        let settled = try #require(folded(build(items)))
        #expect(try #require(roundMember(settled.line)).backgroundCategory == .settledApproval)
    }

    @Test func taskReviewBoundariesStayVisibleAndAutonomousAcceptanceFolds() throws {
        func review(_ verdict: String, userCheck: Bool = false) -> (use: Item, result: Item) {
            var input: [String: JSONValue] = ["verdict": .string(verdict)]
            if userCheck { input["user_check"] = .bool(true) }
            let use = toolUse(11, "mcp__persona__task_review", id: "review-1", input: .object(input))
            return (use, toolResult(12, of: use, text: #"{"background":true}"#))
        }
        for (verdict, userCheck) in [("needs_user", false), ("accepted", true)] {
            let call = review(verdict, userCheck: userCheck)
            let lines = build([supervised(10), call.use, call.result, item(13, text: "Please confirm.")])
            #expect(folded(lines) == nil)
            #expect(lines.contains { if case .row(.user(let item)) = $0.content { item.id == "synthetic-10#0" } else { false } })
        }
        // Autonomous acceptance folds even without a background marker, prose conclusion or user_check.
        let accepted = review("accepted")
        let acceptedLines = build([supervised(20), accepted.use, accepted.result, narration(23)])
        let acceptedFold = try #require(folded(acceptedLines))
        #expect(try #require(roundMember(acceptedFold.line)).backgroundCategory == .settledApproval)
        // Clipped or non-object arguments fail closed.
        var clipped = accepted.use
        clipped.fullSize = 128
        #expect(folded(build([supervised(30), clipped, accepted.result])) == nil)
        var malformed = accepted.use
        malformed.toolInput = .array([])
        #expect(folded(build([supervised(40), malformed, accepted.result])) == nil)
        // A parked review the server escalated to the owner stays visible; an internal parked review folds.
        let escalated = review("parked")
        #expect(folded(build([supervised(50), escalated.use,
                              toolResult(51, of: escalated.use, text: "The owner was asked whether to postpone it until tomorrow.")])) == nil)
        let internalParked = review("parked")
        let internalFold = try #require(folded(build([supervised(60), internalParked.use,
                                                       toolResult(61, of: internalParked.use, text: #"{"background":true,"verdict":"parked"}"#)])))
        #expect(try #require(roundMember(internalFold.line)).backgroundCategory == .settledApproval)
    }

    @Test func escalationOwnerBoundaryMatchesServer() throws {
        func escalation(_ text: String) -> [Item] {
            let use = toolUse(11, "mcp__persona__ask_escalate", id: "escalate-1", input: .object([:]))
            return [supervised(10), use, toolResult(12, of: use, text: text)]
        }
        #expect(folded(build(escalation("Escalated to the owner for a decision."))) == nil)
        #expect(folded(build(escalation(#"{"background":true,"message":"climbed"}"#))) != nil)
        #expect(folded(build(escalation("The card went one level up its custody chain, to conv-9."))) != nil)
    }

    @Test func ownerRequestQuoteRelayStaysVisibleWhilePlainRelayFolds() throws {
        let relayBody = """
            <persona-context kind="context" title="来自对话「Research」">
            这条消息不是用户本人发的，是 Persona 的另一段对话（conv-a）用 conversation_send 发来的，第 1 跳（最多 3 跳）。
            按里面说的做。要把结果告诉那段对话就用 conversation_send 发回 conv-a；只是确认收到就不要回，免得两段对话来回发。
            </persona-context>
            """
        let quoted = relayBody + "\n" + """
            <persona-context kind="owner-request" message_id="m-1">
            ship it
            </persona-context>
            """
        #expect(MessageSource.hasOwnerRequestContext(quoted))
        #expect(MessageSource.of(item(1, role: "user", text: quoted))?.kind == "conversation")
        #expect(folded(build([item(1, role: "user", text: quoted), item(2, text: "Relayed answer")])) == nil)
        #expect(!MessageSource.hasOwnerRequestContext(relayBody))
        #expect(folded(build([item(1, role: "user", text: relayBody), narration(2)])) != nil)
    }

    @Test func backgroundFoldConsumesPlacementLeafAndFallsBackToLegacySetting() {
        #expect(AppModel.backgroundFolded(placement: true, assistant: false))
        #expect(!AppModel.backgroundFolded(placement: false, assistant: true))
        #expect(!AppModel.backgroundFolded(placement: nil, assistant: false))
        #expect(AppModel.backgroundFolded(placement: nil, assistant: true))
        #expect(AppModel.backgroundFolded(placement: nil, assistant: nil))
    }

    @Test func pageOnlyScheduledAndSupervisedRoundsStayVisibleAndSummarizeByTitle() {
        func pageItem(_ seq: Int, part: Int = 1, path: String = "latency.html", title: String? = "Latency by region") -> Item {
            var value = Item(id: "synthetic-\(seq)#\(part)", seq: seq, role: "assistant", kind: .visualization, text: nil)
            value.visualization = ReplyPage(path: path, title: title)
            return value
        }

        let soloPage = pageItem(2)
        #expect(Supervision.isAnswerText(soloPage))
        #expect(Supervision.isFormalReply(soloPage))

        // Page-only scheduled (daily patrol & one-shot followup) and supervised rounds stay visible under U3.
        for opening in [scheduled(1, state: "daily"), scheduled(1, state: "once"), supervised(1)] {
            let items = [opening, soloPage]
            #expect(Supervision.lastFormalReply(items)?.id == soloPage.id)
            #expect(Supervision.backgroundReply(items)?.id == soloPage.id)
            #expect(folded(build(items, background: true)) == nil)
            #expect(folded(build(items, background: false)) == nil)
            #expect(build(items, background: true).contains { $0.id == soloPage.id })
        }

        // Words + page round also stays visible.
        let words = item(2, text: "Regional latency rose.")
        let companion = pageItem(2, part: 1)
        #expect(folded(build([scheduled(1, state: "daily"), words, companion], background: true)) == nil)

        // A page displaced by later tool work is no longer the closing formal/background reply and folds away.
        let call = toolUse(3, "Bash", id: "bash-1")
        let result = toolResult(4, of: call, text: "ok")
        let displaced = [supervised(1), soloPage, call, result]
        #expect(Supervision.lastFormalReply(displaced) == nil)
        #expect(Supervision.backgroundReply(displaced) == nil)
        #expect(folded(build(displaced, background: true)) != nil)

        // Summaries: page-only round summarizes to its display title (or localized "Page" when untitled), while words+page keeps words.
        #expect(ChatLines.backgroundSummary([relayed(1), soloPage], results: [:], source: nil) == "Latency by region")
        #expect(ChatLines.backgroundSummary([relayed(1), pageItem(2, path: "", title: nil)], results: [:], source: nil) == "页面")
        #expect(ChatLines.backgroundSummary([relayed(1), words, companion], results: [:], source: nil) == "Regional latency rose.")
    }

}

// MARK: Conversation-first iPhone timeline

extension ChatBackgroundRoundsTests {
    private var phoneDay: Date {
        Calendar.current.startOfDay(for: Date(timeIntervalSince1970: 1_800_000_000)).addingTimeInterval(3600)
    }

    private func timed(_ item: Item, _ second: Int) -> Item {
        var value = item
        value.ts = phoneDay.addingTimeInterval(TimeInterval(second))
        return value
    }

    private func event(_ id: String, _ second: Int, _ kind: FeedItem.Kind, _ fields: [String: JSONValue]) -> FeedItem {
        FeedItem(id: id, conversation: "sample", at: phoneDay.addingTimeInterval(TimeInterval(second)), kind: kind,
                 ref: "sample-task", body: .object(fields))
    }

    private func receipts(_ start: Int) -> [FeedItem] {
        [event("declined-\(start)", start, .answered, ["question": .string("Proceed?"), "answer": .string("Declined")]),
         event("delegated-\(start)", start + 4, .answered, ["by": .string("assistant"), "question": .string("Which?"),
                                                         "answer": .string("Use the first option")]),
         event("sent-\(start)", start + 5, .routed, ["from": .string("assistant"), "text": .string("Check the sample")]),
         event("relay-\(start)", start + 6, .routed, ["relay": .string("answer"), "answer": .string("Option A"),
                                                    "text": .string("Selected option:\nOption A")]),
         event("auto-\(start)", start + 7, .routed, ["from": .string("assistant"), "text": .string("Sample update")])]
    }

    /// Use the real block, silent-round, feed and timeline pipeline, not an array of pre-positioned lines.
    private func phoneRows(_ builder: ChatLines, _ items: [Item], _ feed: [FeedItem],
                           entries: [TimelineEntryMeta] = [], u7: ChatLines.U7Context? = nil,
                           earliest: Date? = nil) -> [ChatLine] {
        let blocks = ChatStore.rebuild(items, settled: nil).blocks
        let live = builder.active ? blocks.last.flatMap { if case .turn(let turn) = $0 { turn.id } else { nil } } : nil
        let evidence = builder.feedEvidence(entries)
        let page = builder.projection(blocks, live: live, presentation: .timeline)
        let visible = page.feed(ChatLines.drawnFeed(feed), for: .timeline, evidence: evidence)
        let marked = ModelChanges.markReplyModels(ModelChanges.mark(page.timeline))
        let rows = builder.assistantTimeline(marked, feed: visible, earliest: earliest,
                                             compactBackgroundSources: builder.main, evidence: evidence, u7: u7)
        return ChatLines.sourceRuns(rows, compactBackgroundSources: builder.main)
    }

    private func withoutDays(_ lines: [ChatLine]) -> [String] {
        lines.compactMap { if case .day = $0.content { nil } else { $0.id } }
    }

    @Test(arguments: [false, true], [false, true])
    func phoneInterleavesReceiptsWithRealSteps(minimal: Bool, chips: Bool) throws {
        let question = timed(item(1, role: "user"), 1)
        let a = timed(toolUse(2, "Read", id: "a"), 2)
        let b = timed(toolUse(4, "Read", id: "b"), 6)
        let answer = timed(item(6, text: "Both samples match."), 15)
        let next = timed(item(7, role: "user"), 20)
        let items = [question, a, timed(toolResult(3, of: a, text: "A"), 3), b,
                     timed(toolResult(5, of: b, text: "B"), 7), answer, next]
        let feed = receipts(4)
        let workID = "w-" + question.id
        var builder = ChatLines(openWork: [], chipRuns: chips, foldSupervision: true, foldBackground: true,
                                main: true, minimalReplies: minimal, phoneProcess: true)
        let closed = phoneRows(builder, items, feed)
        let expected = minimal ? [question.id, answer.id, workID, next.id] : [question.id, workID, answer.id, next.id]
        #expect(withoutDays(closed) == expected)
        let head = try #require(closed.first { $0.id == workID })
        guard case .work(_, let steps, let live, let start, let end) = head.content else {
            Issue.record("Missing the original work header"); return
        }
        #expect(steps.map(\.id) == [a.id, b.id])
        #expect(WorkSummary(steps).steps == 2)
        let label = WorkLine(items: steps, live: live, start: start, end: end, open: false,
                             minimal: minimal, hasRecords: true, openTerminal: nil) {}
        #expect(label.minimal == minimal)
        if !minimal { #expect(label.start == question.ts && label.end == answer.ts) }
        #expect(ChatLines.hasCallTarget("b", in: closed))
        #expect(head.processRecords.map(\.id) == feed.map { "feed-" + $0.id })
        builder.openWork.insert(workID)
        let open = phoneRows(builder, items, feed)
        let detail = open.filter { $0.processParentID == workID }
        let first = [workID + "/" + a.id, "feed-" + feed[0].id, workID + "/" + b.id]
        let expectedDetail = first + feed.dropFirst().map { "feed-" + $0.id } + [workID + "-end"]
        #expect(detail.map(\.id) == expectedDetail)
        let shown: [FeedItem] = detail.compactMap { if case .feed(let value) = $0.content { value } else { nil } }
        #expect(shown == feed)
        #expect(Set(open.map(\.id)).count == open.count)
        #expect(ChatLines.processOwner(of: "feed-" + feed[3].id, in: closed) == workID)
        builder.openWork.removeAll()
        #expect(withoutDays(phoneRows(builder, items, feed)) == expected)
    }

    @Test func phoneMixedFeedUsesCausalOrderAndOnlyWeavesLegacyReceiptsByTime() throws {
        let user = timed(item(1, role: "user"), 1)
        let reply = timed(item(2), 20)
        let next = timed(item(3, role: "user"), 40)
        let items = [user, reply, next]
        let legacy = event("early", 5, .answered, ["answer": .string("Yes")])
        var anchored = event("anchored", 3, .answered, ["answer": .string("No")])
        anchored.afterItemID = user.id
        anchored.causalSeq = 30
        var held = anchored
        held.id = "held"
        held.afterItemID = "not-loaded"
        let feed = [anchored, legacy, held]
        let context = ChatLines.U7Context(items: items, timeline: U7.LiveTimeline(conversation: "sample"), hasMore: true)
        var builder = ChatLines(openWork: [], foldSupervision: true, phoneProcess: true)
        let rows = phoneRows(builder, items, feed, u7: context)
        let groups = rows.filter { !$0.processRecords.isEmpty }
        #expect(groups.flatMap(\.processRecords).map(\.id) == ["feed-early", "feed-anchored"])
        #expect(withoutDays(rows) == [user.id, "process-feed-early", reply.id, "process-feed-anchored", next.id])
        builder.openWork = Set(groups.map(\.id))
        let opened = phoneRows(builder, items, feed, u7: context)
        #expect(opened.filter { $0.id.hasPrefix("feed-") }.map(\.id) == ["feed-early", "feed-anchored"])
        #expect(Set(opened.map(\.id)).count == opened.count)
        let clipped = phoneRows(builder, items, feed, u7: context, earliest: reply.ts)
        #expect(clipped.flatMap(\.processRecords).map(\.id) == ["feed-anchored"])
        builder.phoneProcess = false
        let standard = phoneRows(builder, items, feed, u7: context)
        #expect(withoutDays(standard) == [user.id, reply.id, "feed-anchored", "feed-early", next.id])
        #expect(standard.allSatisfy { $0.processRecords.isEmpty })
        #expect(ChatLines.causalFeedKey([anchored]) != ChatLines.causalFeedKey([legacy]))
    }

    @Test func phoneCausalWorkChildrenStayWithTheirHeaderAcrossTheClearFloor() throws {
        let user = timed(item(10, role: "user"), 1)
        let call = timed(toolUse(11, "Read", id: "sample-read"), 3)
        let result = timed(toolResult(12, of: call, text: "Done"), 5)
        let reply = timed(item(13), 20)
        let items = [user, call, result, reply]
        let legacy = event("old-format", 7, .answered, ["answer": .string("Yes")])
        var causal = event("confirmed", 9, .routed, ["from": .string("assistant"), "text": .string("Update")])
        causal.afterItemID = result.id
        causal.causalSeq = 21
        causal.causalEpoch = 2 // The first clear starts the second feed generation.
        let timeline = U7.LiveTimeline(conversation: "sample")
        let context = ChatLines.U7Context(items: items, timeline: timeline, clearFloor: 10)
        let work = "w-" + user.id
        let builder = ChatLines(openWork: [work], foldSupervision: true, phoneProcess: true)
        let rows = phoneRows(builder, items, [legacy, causal], u7: context)
        #expect(withoutDays(rows) == [user.id, work, work + "/" + call.id, "feed-old-format", work + "-end",
                                      reply.id, "process-feed-confirmed"])
        #expect(rows.filter { $0.processParentID == work }.map(\.id) == [work + "/" + call.id, "feed-old-format", work + "-end"])
        #expect(timeline.feedClearFence == U7.FeedClearFence(clearEpoch: 2, clearBeforeSeq: 0))

        // A valid result anchor and a recent timestamp cannot rescue a missing or stale generation.
        var missingEpoch = causal
        missingEpoch.id = "missing-epoch"
        missingEpoch.causalEpoch = nil
        var staleEpoch = causal
        staleEpoch.id = "stale-epoch"
        staleEpoch.causalEpoch = 1
        let replay = phoneRows(builder, items, [legacy, missingEpoch, staleEpoch, causal], u7: context)
        #expect(withoutDays(replay) == withoutDays(rows))
        #expect(replay.flatMap(\.processRecords).map(\.id) == ["feed-old-format", "feed-confirmed"])
        #expect(!timeline.cardSurvivesFeedClearFence(missingEpoch.u7Card))
        #expect(!timeline.cardSurvivesFeedClearFence(staleEpoch.u7Card))

        let removed = ChatLines.U7Context(items: items, timeline: timeline, clearFloor: 11)
        #expect(phoneRows(builder, items, [causal], u7: removed).isEmpty)
    }

    @Test func phoneBeforeClearHoldsMissingReportAnchorUntilTheEarlierPageArrives() {
        let input = timed(relayed(), 1)
        let progress = timed(narration(2), 2)
        let next = timed(item(42, role: "user"), 40)
        let timeline = U7.LiveTimeline(conversation: "sample")
        timeline.recordClearFloorSeq(41)
        var card = event("older", 4, .answered, ["answer": .string("Ok")])
        card.afterItemID = input.id
        card.causalSeq = 2
        let more = ChatView.u7PendingHistory(storeHasMore: false, beforeClear: true, earlierBefore: 11)
        let pending = ChatLines.U7Context(items: [next], timeline: timeline, settled: true, hasMore: more,
                                          clearFloor: 0, beforeClear: true, transcriptAuthoritative: false)
        let builder = ChatLines(openWork: [], foldSupervision: true, phoneProcess: true)
        #expect(withoutDays(phoneRows(builder, [next], [card], u7: pending)) == [next.id])
        let items = [input, progress, next]
        let loaded = ChatLines.U7Context(items: items, timeline: timeline, clearFloor: 0, beforeClear: true)
        let rows = phoneRows(builder, items, [card], u7: loaded)
        #expect(rows.flatMap(\.processRecords).map(\.id) == ["sv-" + input.id, "feed-older"])
        #expect(withoutDays(rows) == ["process-sv-" + input.id, next.id])
        #expect(timeline.inclusiveClearFloor == 42)
    }

    @Test func phoneReceiptsStayOnTheirSideOfTheReplyAndDay() throws {
        let question = timed(item(1, role: "user"), 1)
        let answer = timed(item(2), 20)
        let next = timed(item(3, role: "user"), 50)
        let items = [question, answer, next]
        let before = receipts(5), after = receipts(30)
        var builder = ChatLines(openWork: [], foldSupervision: true, phoneProcess: true)
        let rows = phoneRows(builder, items, before + after)
        let groups = rows.filter { !$0.processRecords.isEmpty }
        #expect(groups.count == 2)
        let early = try #require(groups.first), late = try #require(groups.last)
        #expect(withoutDays(rows) == [question.id, early.id, answer.id, late.id, next.id])
        #expect(early.processRecords.map(\.id) == before.map { "feed-" + $0.id })
        #expect(late.processRecords.map(\.id) == after.map { "feed-" + $0.id })
        for row in groups {
            guard case .work(_, let steps, let live, let start, let end) = row.content else {
                Issue.record("Missing a record-only disclosure"); return
            }
            #expect(steps.isEmpty && !live && start == nil && end == nil)
            #expect(WorkSummary(steps).steps == 0)
            let label = WorkLine(items: steps, live: live, start: start, end: end, open: false,
                                 hasRecords: true, openTerminal: nil) {}
            #expect(label.minimal && label.compactSummary == String(localized: "Work Steps"))
            builder.openWork.insert(row.id)
        }
        let expanded = phoneRows(builder, items, before + after)
        let shown: [FeedItem] = expanded.compactMap { if case .feed(let value) = $0.content { value } else { nil } }
        #expect(shown == before + after)
        #expect(shown.first?.ref == "sample-task")
        #expect(shown.first(where: \.relayedAnswer)?.relayedAnswerDetail == "Selected option:\nOption A")
        #expect(Set(expanded.map(\.id)).count == expanded.count)
        builder.openWork.removeAll()
        let acrossDays = phoneRows(builder, [], before + receipts(90_000))
        #expect(acrossDays.filter { !$0.processRecords.isEmpty }.count == 2)
        #expect(acrossDays.filter { if case .day = $0.content { true } else { false } }.count == 2)
    }

    @Test func phoneKeepsActionsErrorsAndHumanFollowUpsVisible() {
        let manual = event("human", 10, .routed, ["text": .string("Please use the second option instead.")])
        let cards = [manual, event("plan", 11, .plan, [:]), event("task", 12, .task, [:]),
                     event("draft", 13, .message, [:]), event("reply", 14, .view, [:]),
                     event("alert", 15, .notice, ["text": .string("Check the connection")]),
                     event("failed", 16, .routed, ["from": .string("assistant"), "todo_forward_status": .string("failed")]),
                     event("waiting", 17, .routed, ["from": .string("assistant"), "still_running": .bool(true)]),
                     event("paused", 18, .routed, ["from": .string("assistant"), "interrupted": .bool(true)]),
                     event("urgent", 19, .answered, ["state": .string("failed")])]
        let feed = receipts(1) + cards + receipts(20)
        var error = timed(item(2, text: "The request failed."), 40)
        error.isError = true
        let transcript = [timed(item(1, role: "user"), 0), error]
        let builder = ChatLines(openWork: [], foldSupervision: true, foldBackground: true, phoneProcess: true)
        let closed = phoneRows(builder, transcript, feed)
        let direct: [FeedItem] = closed.compactMap { if case .feed(let value) = $0.content { value } else { nil } }
        #expect(direct == cards)
        #expect(closed.filter { !$0.processRecords.isEmpty }.count == 2)
        #expect(closed.contains { $0.id == error.id })
        #expect(closed.contains { $0.id == transcript[0].id })
    }

    @Test func phonePendingToAnsweredUpdatesTheSameProjection() throws {
        let input = timed(relayed(), 1)
        let ask = timed(toolUse(2, "mcp__persona__ask_user", id: "time"), 2)
        let result = timed(toolResult(3, of: ask, text: #"{"interaction_id":"trip-time"}"#), 3)
        let pending = event("choice", 4, .message, ["text": .string("When should we leave?")])
        let settled = event("choice", 4, .answered, ["interaction_id": .string("trip-time"),
                                                   "question": .string("When?"), "answer": .string("At noon")])
        var builder = ChatLines(openWork: [], foldSupervision: true, foldBackground: true, active: true,
                                activePending: BackgroundFoldPending(toolUseIDs: ["time"], interactionIDs: ["trip-time"]),
                                phoneProcess: true)
        let live = phoneRows(builder, [input, ask], [pending])
        #expect(live.contains { $0.id == input.id })
        #expect(live.contains { $0.id == "feed-choice" })
        #expect(live.contains { if case .work(_, _, true, _, _) = $0.content { true } else { false } })
        builder.active = false
        let items = [input, ask, result]
        let waiting = phoneRows(builder, items, [settled])
        #expect(waiting.contains { $0.id == "feed-choice" })
        #expect(waiting.contains { $0.id == input.id })
        builder.activePending = BackgroundFoldPending.none
        let closed = phoneRows(builder, items, [settled])
        let head = try #require(closed.first { !$0.processRecords.isEmpty })
        #expect(withoutDays(closed) == [head.id])
        #expect(ChatLines.hasCallTarget("time", in: closed))
        let record = try #require(ChatLines.processRecord(holding: input.id, in: closed))
        #expect(ChatLines.readingAnchor(record.id, in: closed) == head.id)
        #expect(ChatLines.processOwner(of: record.id, in: closed) == head.id)
        builder.openWork = [head.id, "w-" + input.id]
        builder.openSupervision = [record.id]
        let details = phoneRows(builder, items, [settled])
        #expect(details.contains { $0.id == "w-" + input.id + "/" + ask.id && $0.processParentID == head.id })
        #expect(details.contains { $0.id == "feed-choice" && $0.processParentID == head.id })
        #expect(ChatLines.feedKey([pending], phoneProcess: true) != ChatLines.feedKey([settled], phoneProcess: true))
        #expect(ChatLines.feedKey([settled], phoneProcess: true) != ChatLines.feedKey([settled]))
    }

    @Test func phoneNestedChildRemainsAddressableWithoutOpeningEveryReport() throws {
        let key = SessionKey(machineID: "box", sessionID: "child-1")
        let opening = timed(relayed(), 1)
        var child = timed(toolUse(2, "Child", id: "launch"), 2)
        child.id = ChildSessions.callID(for: key)
        child.toolInput = .object(["machine_id": .string(key.machineID), "session_id": .string(key.sessionID)])
        let items = [opening, child, timed(toolResult(3, of: child, text: "ok"), 3)]
        let builder = ChatLines(openWork: [], foldSupervision: true, foldBackground: true, phoneProcess: true)
        let rows = phoneRows(builder, items, receipts(5))
        let owner = try #require(rows.first { !$0.processRecords.isEmpty })
        let target = try #require(ChildSessionLines.target(of: key, in: ChatLines.navigationLines(rows)))
        let report = try #require(target.supervisionID)
        #expect(ChatLines.processOwner(of: report, in: rows) == owner.id)
        #expect(target.groupID == "w-" + opening.id)
        #expect(target.stepID == child.id)
    }

    @Test func phoneServerHistoryKeepsItsParentPromptAndPagination() throws {
        let fold = Fold(items: 4, tools: 1, thoughts: 0, throughSeq: 5, throughID: "synthetic-5#0", scope: "background", rounds: 2)
        let history = timed(Item(id: "bg:2#0", seq: 2, role: "assistant", kind: .fold, fold: fold), 10)
        var builder = ChatLines(openWork: [], foldSupervision: true, foldBackground: true, phoneProcess: true)
        let before = event("earlier", 2, .answered, ["answer": .string("Earlier")])
        let after = event("later", 20, .routed, ["from": .string("assistant"), "text": .string("Later")])
        let feed = [before, after]
        let closed = phoneRows(builder, [history], feed)
        let head = try #require(closed.first { !$0.processRecords.isEmpty })
        #expect(withoutDays(closed) == [head.id])
        #expect(head.processRecords.map(\.id) == ["feed-earlier", history.id, "feed-later"])
        builder.openWork = [head.id]
        let open = phoneRows(builder, [history], feed)
        #expect(withoutDays(open) == [head.id, "feed-earlier", history.id, "feed-later", head.id + "-end"])
        builder.openSupervision = [history.id]
        #expect(phoneRows(builder, [history], feed).contains { $0.id == history.id + "-loading" })
        builder.backgroundFoldStates[history.id] = .failed("Sample failure")
        #expect(phoneRows(builder, [history], feed).contains { $0.id == history.id + "-failed" })
        let hidden = timed(scheduled(2, state: "once"), 10)
        let words = timed(narration(3), 11)
        builder.backgroundFoldStates[history.id] = .loaded(ExpandedBackgroundFold(items: [hidden, words], more: true, nextFrom: 4))
        let page = phoneRows(builder, [history], feed)
        let input = try #require(page.first { $0.id == hidden.id })
        #expect(input.inFoldedRound && input.hidesPrompt && input.compactSourceLabel == nil)
        #expect(input.backgroundFoldParentID == history.id && input.processParentID == head.id)
        #expect(page.contains { $0.id == history.id + "-more" && $0.backgroundFoldParentID == history.id })
        #expect(Set(page.map(\.id)).count == page.count)
        builder.openWork.removeAll()
        #expect(withoutDays(phoneRows(builder, [history], feed)) == [head.id])
    }

    @Test func phoneProcessIsLimitedToOptedInAssistantTimelines() {
        func enabled(_ style: ChatStyle = .assistant, reading: Bool = true, shell: Bool = true,
                     activity: Bool = false, child: Bool = false, space: Bool = false, history: Bool = false) -> Bool {
            ChatLines.usesPhoneProcess(style: style, reading: reading, shellChat: shell, backgroundActivity: activity,
                                       viewingChild: child, inSpace: space, history: history)
        }
        #expect(enabled())
        #expect(!enabled(.dev))
        #expect(!enabled(reading: false))
        #expect(!enabled(shell: false))
        #expect(!enabled(activity: true))
        #expect(!enabled(child: true))
        #expect(!enabled(space: true))
        #expect(!enabled(history: true))
        let feed = receipts(2)
        var builder = ChatLines(openWork: [], foldSupervision: true, phoneProcess: enabled())
        #expect(phoneRows(builder, [], feed).filter { !$0.processRecords.isEmpty }.count == 1)
        builder.phoneProcess = enabled(reading: false)
        let original = phoneRows(builder, [], feed)
        #expect(withoutDays(original) == feed.map { "feed-" + $0.id })
        #expect(original.allSatisfy { $0.processRecords.isEmpty })
    }

    @Test func phoneSilentRoundPartitionsTheSameCardsOnBothPages() throws {
        let finish = timed(toolUse(2, "mcp__persona__supervision_finish", id: "finish"), 2)
        var next = timed(item(4, role: "user", text: "Next request"), 10)
        next.clientMsgID = "next-request"
        let items = [timed(relayed(), 1), finish,
                     timed(toolResult(3, of: finish, text: #"{"visibility":"silent"}"#), 3), next]
        let blocks = ChatStore.rebuild(items, settled: nil).blocks
        let sent = event("sent", 1, .routed, ["from": .string("assistant"), "text": .string("Check the sample")])
        let answer = event("answer", 5, .answered, ["question": .string("Ready?"), "answer": .string("Yes")])
        let task = event("task", 9, .task, [:])
        let boundary = event("boundary", 10, .task, [:])
        let feed = [sent, answer, task, boundary]
        let movable = feed.map { card in
            TimelineEntryMeta(id: TimelineEntryID("feed:" + card.id),
                              classId: card.kind == .answered ? .answeredReceipt : .settledDispatch,
                              eligibility: .movable, anchor: TimelineAnchor(sourceKind: .feed, itemId: TimelineItemID(card.id)))
        }
        var main = ChatLines(openWork: [], foldSupervision: true, foldBackground: true, main: true,
                             phoneProcess: true, phoneActivity: true)
        var background = main
        background.phoneProcess = false // A sheet does not use the reading layout or its work groups.
        func check(_ entries: [TimelineEntryMeta], activity: [FeedItem], cards: [FeedItem]) throws {
            let front = main.projection(blocks, live: nil, presentation: .timeline)
            let back = background.projection(blocks, live: nil, presentation: .backgroundActivity)
            #expect(front.intervals == back.intervals)
            let onMain = front.feed(cards, for: .timeline, evidence: main.feedEvidence(entries))
            let onPage = back.feed(cards, for: .backgroundActivity, evidence: background.feedEvidence(entries))
            #expect(onPage == activity)
            #expect(onMain == cards.filter { !activity.contains($0) })
            #expect(onPage.count + onMain.count == cards.count)
            #expect(Set(onPage.map(\.id)).isDisjoint(with: onMain.map(\.id)))
            let rows = phoneRows(main, items, cards, entries: entries)
            let onMainIDs = Set(onMain.map { "feed-" + $0.id })
            let recordIDs = rows.flatMap(\.processRecords).map(\.id)
            let directIDs = rows.compactMap { line -> String? in
                guard case .feed = line.content, line.processParentID == nil else { return nil }
                return line.id
            }
            #expect(Set(directIDs).isDisjoint(with: Set(recordIDs)))
            #expect(Set(recordIDs).isSubset(of: onMainIDs))
            #expect(Set(directIDs).union(recordIDs) == onMainIDs)
            for card in onMain {
                let id = "feed-" + card.id
                if let row = rows.first(where: { $0.id == id && $0.processParentID == nil }) {
                    #expect(row.processParentID == nil)
                } else {
                    #expect(recordIDs.contains(id))
                }
            }
            let page = ChatLines.mergeActivityFeed(back.activity, onPage)
            #expect(page.compactMap { if case .feed(let card) = $0.content { card } else { nil } } == activity)
        }
        for reason: TimelineLockReason in [.pending, .failureOrAlert] {
            var held = movable
            held[0].classId = .activeTaskCard
            held[0].eligibility = .lockedOutside
            held[0].lockReason = reason
            try check(held, activity: [answer, task], cards: feed)
            try check(held + [movable[0]], activity: [answer, task], cards: feed)
            try check([movable[0]] + held, activity: [answer, task], cards: feed)
            for i in 1...2 {
                held[i].eligibility = .lockedOutside
                held[i].lockReason = reason
            }
            try check(held, activity: [], cards: feed)
        }
        try check(Array(movable.dropFirst()), activity: [answer, task], cards: feed)
        try check(movable, activity: [sent, answer, task], cards: feed)
        try check([], activity: [sent, answer], cards: feed)
        let oldHubRows = phoneRows(main, items, feed, entries: [])
        #expect(oldHubRows.contains { $0.id == "feed-" + task.id && $0.processParentID == nil })
        let oldHubFront = main.projection(blocks, live: nil, presentation: .timeline)
        let oldHubBack = background.projection(blocks, live: nil, presentation: .backgroundActivity)
        let oldHubMainCards = oldHubFront.feed(feed, for: .timeline, evidence: main.feedEvidence([]))
        let oldHubPageCards = oldHubBack.feed(feed, for: .backgroundActivity, evidence: background.feedEvidence([]))
        #expect(oldHubMainCards.contains { $0.id == task.id })
        #expect(!oldHubPageCards.contains { $0.id == task.id })
        var failed = sent
        failed.body = .object(["from": .string("assistant"), "text": .string("Check the sample"), "state": .string("failed")])
        try check([], activity: [], cards: [failed, boundary])
        #expect(ChatLines.feedKey([failed], phoneActivity: true) != ChatLines.feedKey([sent], phoneActivity: true))
        #expect(ChatLines.feedKey(feed, phoneActivity: true) != ChatLines.feedKey(feed))
        let locked = TimelineEntryMeta(id: TimelineEntryID("tx:1"), classId: .conversationRelay,
                                       eligibility: .lockedOutside, lockReason: .pending,
                                       anchor: TimelineAnchor(sourceKind: .transcript, seq: 1, throughSeq: 3))
        main.timelineEntries = [locked]
        background.timelineEntries = [locked]
        #expect(main.projection(blocks, live: nil, presentation: .timeline).intervals.isEmpty)
        #expect(background.projection(blocks, live: nil, presentation: .backgroundActivity).activity.isEmpty)
        // Ordinary layout and the new reading layout share one evidence guard. A legacy task card without a
        // settled-dispatch record is never moved by time just because the reading layout is off.
        var ordinaryMain = main
        ordinaryMain.phoneProcess = false
        ordinaryMain.phoneActivity = false
        var ordinaryBackground = background
        ordinaryBackground.phoneProcess = false
        ordinaryBackground.phoneActivity = false
        let layouts: [(name: String, front: ChatLines, back: ChatLines)] = [
            ("reading", main, background),
            ("ordinary", ordinaryMain, ordinaryBackground),
        ]
        for layout in layouts {
            for entries in [[], [locked]] {
                let front = layout.front.projection(blocks, live: nil, presentation: .timeline)
                let back = layout.back.projection(blocks, live: nil, presentation: .backgroundActivity)
                let onMain = front.feed(feed, for: .timeline, evidence: layout.front.feedEvidence(entries))
                let onPage = back.feed(feed, for: .backgroundActivity, evidence: layout.back.feedEvidence(entries))
                #expect(onMain.contains { $0.id == task.id }, "\(layout.name): main keeps the legacy task")
                #expect(!onPage.contains { $0.id == task.id }, "\(layout.name): background page has no legacy task")
                #expect(Set(onMain.map(\.id)).isDisjoint(with: onPage.map(\.id)), "\(layout.name)")
                let rows = phoneRows(layout.front, items, feed, entries: entries)
                #expect(rows.contains { $0.id == "feed-" + task.id && $0.processParentID == nil },
                        "\(layout.name): legacy task is directly visible on the main chat")
                let page = ChatLines.mergeActivityFeed(back.activity, onPage)
                #expect(!page.contains { line in
                    if case .feed(let card) = line.content { return card.id == task.id }
                    return false
                }, "\(layout.name): rendered background page has no legacy task")
            }
        }
    }

    @Test func phoneKeepsServerLockedFeedOutsideWithoutALayout() {
        // The routed body carries no task state. Only the server knows the linked task failed or is pending.
        let sent = event("sent", 5, .routed, ["from": .string("assistant"), "text": .string("Check the sample")])
        let answer = event("answer", 8, .answered, ["question": .string("Ready?"), "answer": .string("Yes")])
        let dispatch = TimelineEntryMeta(id: TimelineEntryID("feed:sent"), classId: .settledDispatch, eligibility: .movable,
                                         anchor: TimelineAnchor(sourceKind: .feed, itemId: TimelineItemID(sent.id)))
        let receipt = TimelineEntryMeta(id: TimelineEntryID("feed:answer"), classId: .answeredReceipt, eligibility: .movable,
                                        anchor: TimelineAnchor(sourceKind: .feed, itemId: TimelineItemID(answer.id)))
        let builder = ChatLines(openWork: [], foldSupervision: true, phoneProcess: true)
        let input = timed(item(1, role: "user"), 1)
        let reply = timed(item(2, text: "The answer is ready."), 10)
        let items = [input, reply]
        for reason: TimelineLockReason in [.pending, .failureOrAlert, .unconfirmed, .ownerContent, .unknownValue, .unknown("future")] {
            var blocked = dispatch
            blocked.classId = .activeTaskCard
            blocked.eligibility = .lockedOutside
            blocked.lockReason = reason
            var held = receipt
            held.eligibility = .lockedOutside
            held.lockReason = reason
            let rows = phoneRows(builder, items, [sent, answer], entries: [blocked, held])
            #expect(withoutDays(rows) == [input.id, reply.id, "feed-sent", "feed-answer"])
            #expect(rows.allSatisfy { $0.processRecords.isEmpty && $0.processParentID == nil })
            let refreshed = phoneRows(builder, items, [sent, answer], entries: [dispatch, held])
            #expect(refreshed.flatMap(\.processRecords).map(\.id) == ["feed-sent"])
            #expect(refreshed.contains { $0.id == "feed-answer" && $0.processParentID == nil })
        }
        // The same IDs become eligible on a later read; a legacy hub sends no metadata at all.
        for entries in [[dispatch, receipt], []] {
            let rows = phoneRows(builder, items, [sent, answer], entries: entries)
            #expect(withoutDays(rows) == [input.id, "process-feed-sent", reply.id])
            #expect(rows.flatMap(\.processRecords).map(\.id) == ["feed-sent", "feed-answer"])
        }
    }

    @Test func phoneRejectsIncompleteAndConflictingFeedMetadataInEitherOrder() {
        let sent = event("plain", 3, .routed, ["from": .string("assistant"), "text": .string("Ready")])
        let entry = TimelineEntryMeta(id: TimelineEntryID("feed:plain"), classId: .settledDispatch, eligibility: .movable,
                                      anchor: TimelineAnchor(sourceKind: .feed, itemId: TimelineItemID(sent.id)))
        let builder = ChatLines(openWork: [], foldSupervision: true, phoneProcess: true)
        var invalid: [TimelineEntryMeta] = []
        var change = entry
        change.id = TimelineEntryID("")
        invalid.append(change)
        change = entry
        change.eligibility = .unknown("later")
        invalid.append(change)
        change = entry
        change.lockReason = .failureOrAlert
        invalid.append(change)
        change = entry
        change.anchor.sourceKind = .unknown("future")
        invalid.append(change)
        for kind: TimelineEntryClass in [.protected, .unknownValue, .unknown("future")] {
            change = entry
            change.classId = kind
            invalid.append(change)
        }
        for bad in invalid {
            for entries in [[bad], [bad, entry], [entry, bad]] {
                let rows = phoneRows(builder, [], [sent], entries: entries)
                #expect(withoutDays(rows) == ["feed-plain"])
                #expect(rows.flatMap(\.processRecords).isEmpty)
            }
        }
        var other = entry
        other.id = TimelineEntryID("feed:second")
        other.classId = .answeredReceipt
        #expect(withoutDays(phoneRows(builder, [], [sent], entries: [entry, other])) == ["feed-plain"])
        var incomplete = entry
        incomplete.anchor.itemId = nil
        #expect(withoutDays(phoneRows(builder, [], [sent], entries: [incomplete])) == ["feed-plain"])
        #expect(withoutDays(phoneRows(builder, [], [sent], entries: [entry, entry])) == ["process-feed-plain"])
    }

    @Test func phoneTranscriptLocksProtectMainLeaderAndStoredHistoryWithoutALayout() {
        let input = relayed(), progress = narration(2)
        let relay = TimelineEntryMeta(id: TimelineEntryID("round:1"), classId: .conversationRelay, eligibility: .movable,
                                      anchor: TimelineAnchor(sourceKind: .transcript, seq: 1, throughSeq: 2))
        var locked = relay
        locked.eligibility = .lockedOutside
        locked.lockReason = .failureOrAlert
        for main in [false, true] {
            var builder = ChatLines(openWork: [], foldSupervision: true, foldBackground: true, main: main,
                                    timelineEntries: [relay, locked], phoneProcess: true)
            let outside = phoneRows(builder, [input, progress], [])
            #expect(outside.contains { $0.id == input.id })
            #expect(outside.allSatisfy { $0.processRecords.isEmpty })
            builder.timelineEntries = [relay]
            #expect(phoneRows(builder, [input, progress], []).flatMap(\.processRecords).count == 1)
            var failure = item(3, text: "The remote endpoint timed out.")
            failure.isError = true
            #expect(phoneRows(builder, [input, progress, failure], []).contains { $0.holds(failure.id) })
        }
        // A recovered tool error is not a failed reply (the shared recovered_tool_error fixture).
        let read = toolUse(2, "Read", id: "first")
        let retry = toolUse(4, "Read", id: "second")
        let recovered = [scheduled(state: "daily"), read, toolResult(3, of: read, text: "Failed", error: true),
                         retry, toolResult(5, of: retry, text: "Ready")]
        let patrol = TimelineEntryMeta(id: TimelineEntryID("round:patrol"), classId: .patrolFollowup, eligibility: .movable,
                                       anchor: TimelineAnchor(sourceKind: .transcript, seq: 1, throughSeq: 5))
        var leader = ChatLines(openWork: [], foldSupervision: true, foldBackground: true,
                               timelineEntries: [patrol], phoneProcess: true)
        #expect(phoneRows(leader, recovered, []).flatMap(\.processRecords).count == 1)
        leader.timelineEntries = [patrol, locked]
        #expect(phoneRows(leader, recovered, []).contains { $0.id == recovered[0].id && $0.hidesPrompt })

        // A lock wholly inside a server fold still applies; adjacent ranges do not.
        let fold = Fold(items: 4, tools: 1, thoughts: 0, throughSeq: 5, throughID: "synthetic-5#0", scope: "background", rounds: 2)
        let history = Item(id: "bg:2#0", seq: 2, role: "assistant", kind: .fold, fold: fold)
        locked.anchor = TimelineAnchor(sourceKind: .transcript, seq: 4, throughSeq: 4)
        var builder = ChatLines(openWork: [], foldSupervision: true, foldBackground: true, timelineEntries: [locked], phoneProcess: true)
        #expect(withoutDays(phoneRows(builder, [history], [])) == [history.id])
        builder.openSupervision.insert(history.id)
        #expect(phoneRows(builder, [history], []).contains { $0.id == history.id + "-loading" })
        locked.anchor = TimelineAnchor(sourceKind: .transcript, seq: 6, throughSeq: 8)
        builder.timelineEntries = [locked]
        #expect(phoneRows(builder, [history], []).flatMap(\.processRecords).map(\.id) == [history.id])
    }

    @Test func phoneHonorsAdoptedTimelineLocksAndMissingEvidence() throws {
        let bucket = UIPlacementTimelineBucket(
            scope: UIPlacementScope("ios:compact"),
            entries: [UIPlacementTimelineEntry(classId: .answeredReceipt, position: .inside),
                      UIPlacementTimelineEntry(classId: .settledDispatch, position: .outside)],
            initialDisclosure: .collapsed, grouping: .adjacent, style: .compact)
        let policy = try #require(UIPlacementTimelinePolicy.resolve(bucket: bucket))
        let entries = [
            TimelineEntryMeta(id: TimelineEntryID("fd:1"), classId: .answeredReceipt, eligibility: .movable,
                              anchor: TimelineAnchor(sourceKind: .feed, itemId: TimelineItemID("declined-2"))),
            TimelineEntryMeta(id: TimelineEntryID("fd:2"), classId: .answeredReceipt, eligibility: .lockedOutside,
                              lockReason: .pending, anchor: TimelineAnchor(sourceKind: .feed, itemId: TimelineItemID("delegated-2"))),
            TimelineEntryMeta(id: TimelineEntryID("fd:3"), classId: .settledDispatch, eligibility: .movable,
                              anchor: TimelineAnchor(sourceKind: .feed, itemId: TimelineItemID("sent-2"))),
            TimelineEntryMeta(id: TimelineEntryID("fd:4"), classId: .protected, eligibility: .lockedOutside,
                              lockReason: .ownerContent, anchor: TimelineAnchor(sourceKind: .feed, itemId: TimelineItemID("relay-2")))
        ]
        let builder = ChatLines(openWork: [], foldSupervision: true, foldBackground: true, main: true,
                                timelinePolicy: policy, phoneProcess: true)
        let rows = phoneRows(builder, [], receipts(2), entries: entries)
        #expect(rows.flatMap(\.processRecords).map(\.id) == ["feed-declined-2"])
        let direct: [String] = rows.compactMap { if case .feed(let value) = $0.content { value.id } else { nil } }
        #expect(direct == ["delegated-2", "sent-2", "relay-2", "auto-2"])
    }
}

extension ChatBackgroundRoundsTests {
    @Test func phoneOrdinaryChatFoldsOnlySettledConversationReports() throws {
        let relay = relayed()
        let progress = narration(2)
        let items = [relay, progress]
        var builder = ChatLines(openWork: [], foldSupervision: true, foldBackground: false, main: false,
                                timelinePolicy: nil, phoneProcess: true)
        let closed = phoneRows(builder, items, [])
        let head = try #require(closed.first)
        #expect(closed.count == 1)
        guard case .work(_, let steps, false, _, _) = head.content else {
            Issue.record("Expected a work disclosure for the settled report"); return
        }
        #expect(steps.isEmpty && head.processRecords.count == 1)
        let record = try #require(head.processRecords.first)
        #expect(record.backgroundCategory == .conversation)
        builder.openWork.insert(head.id)
        #expect(phoneRows(builder, items, []).contains { $0.id == record.id && $0.processParentID == head.id })
        builder.openSupervision.insert(record.id)
        let details = phoneRows(builder, items, []).filter { $0.inFoldedRound && $0.id != record.id }
        #expect(details.map(\.id) == [relay.id, progress.id])
        builder.openWork.removeAll()
        builder.openSupervision.removeAll()

        let answer = item(3, text: "The final report is ready.")
        #expect(phoneRows(builder, items + [answer], []).contains { $0.id == answer.id })
        builder.active = true
        #expect(phoneRows(builder, items, []).contains { $0.id == relay.id })
        builder.active = false
        builder.activePending = BackgroundFoldPending(toolUseIDs: ["synthetic-ask"])
        #expect(phoneRows(builder, [relay] + askUser(2), []).contains { $0.id == relay.id })
        builder.activePending = nil
        var quoted = relay
        quoted.source = .object(["kind": .string("conversation"), "owner_quoted": .bool(true)])
        #expect(phoneRows(builder, [quoted, progress], []).contains { $0.id == quoted.id })
        builder.timelineEntries = [TimelineEntryMeta(id: TimelineEntryID("tx:1"), classId: .protected,
            eligibility: .lockedOutside, lockReason: .ownerContent,
            anchor: TimelineAnchor(sourceKind: .transcript, seq: 1, throughSeq: 2))]
        #expect(phoneRows(builder, items, []).contains { $0.id == relay.id })
        builder.timelineEntries = []
        builder.phoneProcess = false
        #expect(phoneRows(builder, items, []).map(\.id) == [relay.id, progress.id])
    }
}

@MainActor
struct ChatDispatchTimelineRegressionTests {
    @Test func terminalHandoffMetaHidesTheDispatchWakeBadge() {
        let at = Date(timeIntervalSince1970: 1_700_000_000)
        let hidden: [DispatchHandoffCard.Meta] = [
            .covered("Covered"), .waitingPrerequisites(["Prepare data"]), .closedEarly, .closed, .gone,
            .failed("Didn't start"), .agent(at: at, state: .unread, limit: false, autoResumes: false),
            .agent(at: at, state: .followup, limit: false, autoResumes: false),
            .agent(at: at, state: .done, limit: false, autoResumes: false),
            .agent(at: at, state: .failed, limit: false, autoResumes: false),
            .agent(at: at, state: .followup, limit: true, autoResumes: false),
            .agent(at: at, state: .unread, limit: true, autoResumes: false),
        ]
        for meta in hidden {
            #expect(!DispatchHandoffCardBody.showsWakeBadge(for: meta))
        }
        #expect(DispatchHandoffCardBody.showsWakeBadge(for: .starting))
        #expect(DispatchHandoffCardBody.showsWakeBadge(for: .placementWait("Waiting for a computer")))
        #expect(!DispatchHandoffCardBody.showsWakeBadge(for: .interrupted(at: at, reason: "Overloaded")))
        #expect(DispatchHandoffCardBody.showsWakeBadge(for: .interrupted(at: at, reason: "Overloaded"),
                                                       policy: .init(hidesTerminalWakeBadge: false)))
        for state in TaskState.allCases {
            let expected: Bool
            switch state {
            case .needsYou, .working, .waiting, .notStarted: expected = true
            case .unread, .followup, .done, .failed: expected = false
            }
            #expect(DispatchHandoffCardBody.showsWakeBadge(for: .agent(at: at, state: state, limit: false,
                                                                      autoResumes: false)) == expected)
        }
        // A usage-limit wait that resumes by itself is live, even with a terminal-looking task state and no work record.
        #expect(DispatchHandoffCardBody.showsWakeBadge(for: .agent(at: at, state: .followup, limit: true,
                                                                  autoResumes: true)))
        #expect(!DispatchHandoffCardBody.showsWakeBadge(for: .agent(at: at, state: .working, limit: true,
                                                                    autoResumes: false)))
    }

    @Test func activeWakeHandoffCardHidesBadgeForFinishedUnreadAndStoppedFollowupStates() async throws {
        let at = Date(timeIntervalSince1970: 1_700_000_000)
        let entry = DispatchedTasks.Entry(id: "plan:p:0", todoID: "task", title: "Generate the report",
                                          wake: "active", machineID: "box", sessionID: "s1")
        #expect(entry.wake == "active")
        let open = TodoItem(id: "task", title: "Generate the report")
        let done = TodoItem(id: "task", title: "Generate the report", doneAt: at)
        let failed = TodoItem(id: "task", title: "Generate the report", startError: "offline")

        func session(_ state: String, status: String = "idle", extra: String = "") throws -> Session {
            let json = #"{"machine_id":"box","session_id":"s1","title":"Agent","cwd":"/code","status":"\#(status)","state":"\#(state)"\#(extra)}"#
            return try JSON.decoder.decode(Session.self, from: Data(json.utf8))
        }
        let autoResume = try session("idle", extra: #","turn_error":"You've hit your usage limit.","turn_error_kind":"usage_limit","turn_error_resumes":true"#)
        let stoppedLimit = try session("idle", extra: #","turn_error":"You've hit your usage limit.","turn_error_kind":"usage_limit""#)
        let interrupted = try session("idle", extra: #","turn_error":"Overloaded""#)
        let cases: [(name: String, todo: TodoItem, session: Session, state: TaskState, limit: Bool, autoResumes: Bool, badge: Bool)] = [
            ("working", open, try session("working", status: "working"), .working, false, false, true),
            ("needsYou", open, try session("needs_you", status: "blocked"), .needsYou, false, false, true),
            ("waiting", open, try session("idle", extra: #","work":{"phase":"blocked","on":"external"}"#), .waiting, false, false, true),
            ("unread", open, try session("unread", status: "done"), .unread, false, false, false),
            ("followup", open, try session("idle"), .followup, false, false, false),
            ("done", done, try session("idle"), .done, false, false, false),
            ("failed", failed, try session("idle"), .failed, false, false, false),
            ("usageLimitAutoResume", open, autoResume, .followup, true, true, true),
            ("usageLimitStopped", open, stoppedLimit, .followup, true, false, false),
        ]
        for item in cases {
            let meta = DispatchHandoffCard.agentMeta(todo: item.todo, session: item.session)
            guard case .agent(_, let state, let limit, let autoResumes) = meta else {
                Issue.record("Expected an Agent card for \(item.name), got \(meta)"); continue
            }
            #expect(state == item.state)
            #expect(limit == item.limit)
            #expect(autoResumes == item.autoResumes)
            #expect(DispatchHandoffCardBody.showsWakeBadge(for: meta) == item.badge)
        }

        // The real rendered card shows the Active badge for the running card and hides it for the stopped one.
        let activeMeta = DispatchHandoffCard.agentMeta(todo: open, session: try session("working", status: "working"))
        let activeLabel = try await renderedCardLabel(entry: entry, meta: activeMeta)
        let activeBadge = String(localized: "Already Active")
        #expect(!activeBadge.contains("[Task Handoff Badge]"))
        #expect(activeLabel.localizedCaseInsensitiveContains(activeBadge))
        let stoppedMeta = DispatchHandoffCard.agentMeta(todo: open, session: stoppedLimit)
        let stoppedLabel = try await renderedCardLabel(entry: entry, meta: stoppedMeta)
        #expect(!stoppedLabel.localizedCaseInsensitiveContains(activeBadge))
        // A hub-marked auto-resume wait is live even with no work record, so the rendered card keeps its badge.
        let autoResumeMeta = DispatchHandoffCard.agentMeta(todo: open, session: autoResume)
        let autoResumeLabel = try await renderedCardLabel(entry: entry, meta: autoResumeMeta)
        #expect(autoResumeLabel.localizedCaseInsensitiveContains(activeBadge))
        // An ordinary interrupted Agent has stopped: its error text and open action stay, the Active badge goes.
        let interruptedMeta = DispatchHandoffCard.agentMeta(todo: open, session: interrupted)
        guard case .interrupted(_, let interruptedReason) = interruptedMeta else {
            Issue.record("Expected an interrupted card, got \(interruptedMeta)")
            return
        }
        #expect(interruptedReason == "Overloaded")
        #expect(!DispatchHandoffCardBody.showsWakeBadge(for: interruptedMeta))
        try await withAccessibilityWindow(AnyView(DispatchHandoffCardBody(entry: entry, meta: interruptedMeta))) { window in
            let card = try #require(await waitElement(id: "dispatch.task.task", in: window),
                                    "The interrupted card must keep its open action")
            let cardLabel = [card.label, card.value].filter { !$0.isEmpty }.joined(separator: " | ")
            #expect(cardLabel.contains("Overloaded"))
            #expect(!cardLabel.localizedCaseInsensitiveContains(activeBadge))
            #expect(card.object.accessibilityTraits.contains(.button))
        }
    }

    @Test func continuationHandoffCardHidesBadgeWhenEarlierAgentFinishedAndShowsWhenRunning() async throws {
        let at = Date(timeIntervalSince1970: 1_700_000_000)
        let entry = DispatchedTasks.Entry(id: "plan:p:0", todoID: "task", title: "Generate the report",
                                          wake: "continuation", machineID: "box", sessionID: "s1")
        let badge = String(localized: "Continuation [Task Handoff Badge]")
        #expect(!badge.contains("["))
        let running = DispatchHandoffCard.Meta.agent(at: at, state: .working, limit: false, autoResumes: false)
        let finished = DispatchHandoffCard.Meta.agent(at: at, state: .done, limit: false, autoResumes: false)
        #expect(DispatchHandoffCardBody.showsWakeBadge(for: running))
        #expect(!DispatchHandoffCardBody.showsWakeBadge(for: finished))
        let runningLabel = try await renderedCardLabel(entry: entry, meta: running)
        let finishedLabel = try await renderedCardLabel(entry: entry, meta: finished)
        #expect(runningLabel.contains(badge))
        #expect(!finishedLabel.contains(badge))
    }

    @Test func closedHandoffOnlySaysClosedBeforeAgentStartedWithNeverStartedEvidence() async throws {
        let at = Date(timeIntervalSince1970: 1_700_000_000)
        let entry = DispatchedTasks.Entry(id: "plan:p:0", todoID: "report", title: "Generate the report")
        let plain = TodoItem(id: "report", title: "Generate the report", doneAt: at)
        let cancelled = TodoItem(id: "report", title: "Generate the report", doneAt: at, cancelledAt: at)
        let failedError = TodoItem(id: "report", title: "Generate the report", doneAt: at, startError: "offline")
        let failedView = TodoSummary(phase: .working, section: .working, reason: .failedStart)

        #expect(!DispatchHandoffCard.closedBeforeAgentStarted(todo: plain))
        #expect(!DispatchHandoffCard.closedBeforeAgentStarted(todo: cancelled))
        #expect(DispatchHandoffCard.closedBeforeAgentStarted(todo: failedError))
        #expect(DispatchHandoffCard.closedBeforeAgentStarted(todo: plain, view: failedView))

        func resolved(_ todo: TodoItem, view: TodoSummary? = nil, evidence: Bool?) -> DispatchHandoffCard.Meta {
            DispatchHandoffCard.resolveUnstartedMeta(
                entry: entry, todo: todo, view: view, superseded: nil, startFailureCard: nil,
                fallbackFailure: nil, sync: .init(loaded: true), closedBeforeAgentStarted: evidence
            )
        }
        #expect(resolved(plain, evidence: false) == .closed)
        #expect(resolved(cancelled, evidence: false) == .closed)
        #expect(resolved(failedError, evidence: true) == .closedEarly)
        #expect(resolved(plain, view: failedView, evidence: true) == .closedEarly)
        // Direct callers that do not supply the new evidence keep the legacy closedEarly resolution.
        #expect(resolved(plain, evidence: nil) == .closedEarly)

        // The real rendered card says Closed (not Closed before an Agent started) when no never-started evidence exists.
        let closedLabel = try await renderedCardLabel(entry: entry, meta: resolved(plain, evidence: false))
        let closedText = String(localized: "Closed")
        let closedEarlyText = String(localized: "Closed before an Agent started")
        #expect(!closedText.contains("[") && !closedEarlyText.contains("["))
        #expect(closedLabel.contains(closedText))
        #expect(!closedLabel.contains(closedEarlyText))
        let closedEarlyLabel = try await renderedCardLabel(entry: entry, meta: resolved(failedError, evidence: true))
        #expect(closedEarlyLabel.contains(closedEarlyText))
    }
}

extension ChatDispatchTimelineRegressionTests {
    private func timelinePolicy(settledInside: Bool) throws -> UIPlacementTimelinePolicy {
        let bucket = UIPlacementTimelineBucket(
            scope: UIPlacementScope("ios:compact"),
            entries: [UIPlacementTimelineEntry(classId: .settledDispatch,
                                               position: settledInside ? .inside : .outside)],
            initialDisclosure: .collapsed, grouping: .adjacent, style: .compact)
        return try #require(UIPlacementTimelinePolicy.resolve(bucket: bucket))
    }

    private func entry(_ item: FeedItem, classId: TimelineEntryClass = .settledDispatch,
                       eligibility: TimelineEligibility = .movable,
                       lock: TimelineLockReason? = nil) -> TimelineEntryMeta {
        TimelineEntryMeta(id: TimelineEntryID("meta:" + item.id), classId: classId,
                          eligibility: eligibility, lockReason: lock,
                          anchor: TimelineAnchor(sourceKind: .feed, itemId: TimelineItemID(item.id)))
    }

    private func groupedFeedIDs(_ cards: [FeedItem], entries: [TimelineEntryMeta],
                                policy: UIPlacementTimelinePolicy? = nil,
                                feedEvidence: ChatLines.FeedEvidence? = nil) -> (direct: [String], grouped: [String]) {
        let lines = ChatLines.groupBackgroundActivity(cards.map(ChatLine.feed), enabled: true,
                                                      timelinePolicy: policy, timelineEntries: entries,
                                                      feedEvidence: feedEvidence)
        var direct: [String] = []
        var grouped: [String] = []
        for line in lines {
            switch line.content {
            case .feed(let item) where !line.inFoldedRound:
                direct.append(item.id)
            case .backgroundGroup(_, let members, _, _):
                for member in members {
                    if case .feed(let item) = member { grouped.append(item.id) }
                }
            default:
                break
            }
        }
        return (direct, grouped)
    }

    @Test func settledDispatchPlanAndTaskFoldOnlyWithVerifiedMovableEvidence() throws {
        let plan = event("plan-settled", 1, .plan, [:])
        let task = event("task-settled", 2, .task, [:])
        let running = event("plan-running", 3, .plan, ["still_running": .bool(true)])
        let waiting = event("plan-waiting", 4, .plan, ["needs_user": .bool(true)])
        let working = event("task-working", 5, .task, ["state": .string("working")])
        let failed = event("plan-failed", 6, .plan, ["state": .string("failed")])
        let owner = event("plan-owner", 7, .plan, ["owner_reference": .string("owner")])
        let pending = event("plan-pending", 8, .plan, ["card": .object([:])])
        let entries = [entry(plan), entry(task), entry(running), entry(waiting), entry(working),
                       entry(failed), entry(owner), entry(pending)]

        let folded = groupedFeedIDs([plan, task], entries: entries)
        #expect(folded.grouped == [plan.id, task.id])
        #expect(folded.direct.isEmpty)
        let lone = groupedFeedIDs([plan], entries: entries)
        #expect(lone.grouped == [plan.id])
        #expect(lone.direct.isEmpty)

        let unsafe = groupedFeedIDs([running, waiting, working, failed, owner, pending], entries: entries)
        #expect(unsafe.grouped.isEmpty)
        #expect(unsafe.direct == [running.id, waiting.id, working.id, failed.id, owner.id, pending.id])

        let legacy = groupedFeedIDs([plan, task], entries: [])
        #expect(legacy.grouped.isEmpty)
        #expect(legacy.direct == [plan.id, task.id])

        let locked = [entry(plan, eligibility: .lockedOutside, lock: .pending),
                      entry(task, classId: .activeTaskCard, eligibility: .lockedOutside, lock: .failureOrAlert)]
        let blocked = groupedFeedIDs([plan, task], entries: locked)
        #expect(blocked.grouped.isEmpty)
        #expect(blocked.direct == [plan.id, task.id])

        let outside = try timelinePolicy(settledInside: false)
        let inside = try timelinePolicy(settledInside: true)
        let outsideResult = groupedFeedIDs([plan], entries: entries, policy: outside)
        #expect(outsideResult.direct == [plan.id])
        let insideResult = groupedFeedIDs([plan], entries: entries, policy: inside)
        #expect(insideResult.grouped == [plan.id])

        let evidence = ChatLines.FeedEvidence(entries, enabled: true, pending: nil)
        #expect(evidence.allows(plan))
        #expect(evidence.certifiesSettledDispatch(plan))
        #expect(!evidence.allows(running))
        #expect(!evidence.allows(waiting))
        #expect(!evidence.allows(failed))
        #expect(!evidence.allows(owner))
        #expect(!evidence.allows(pending))
        let legacyEvidence = ChatLines.FeedEvidence([], enabled: true, pending: nil)
        #expect(legacyEvidence.allows(plan))
        #expect(!legacyEvidence.certifiesSettledDispatch(plan))
    }

    @Test func daySectionsAdvanceOnlyForwardForOutOfOrderCards() throws {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = TimeZone(secondsFromGMT: 0)!
        let today = try #require(calendar.date(from: DateComponents(year: 2026, month: 12, day: 29, hour: 12)))
        let yesterday = try #require(calendar.date(byAdding: .day, value: -1, to: today))
        let older = try #require(calendar.date(byAdding: .day, value: -2, to: today))
        func feed(_ id: String, _ date: Date, _ kind: FeedItem.Kind = .plan) -> ChatLine {
            ChatLine.feed(FeedItem(id: id, conversation: "sample", at: date, kind: kind,
                                   ref: "sample-task", body: nil))
        }
        func days(_ lines: [ChatLine]) -> [Date] {
            lines.compactMap { if case .day(let day) = $0.content { return day } else { return nil } }
        }
        func feedIDs(_ lines: [ChatLine]) -> [String] {
            lines.compactMap { if case .feed(let item) = $0.content { return item.id } else { return nil } }
        }

        let todayFeed = feed("today", today, .plan)
        let oldPlan = feed("yesterday-plan", yesterday, .plan)
        let oldTask = feed("older-task", older, .task)
        let laterToday = feed("today-task", today.addingTimeInterval(3600), .task)

        let outOfOrder = ChatLines.daySections([todayFeed, oldPlan, oldTask, laterToday], calendar: calendar)
        #expect(days(outOfOrder) == [calendar.startOfDay(for: today)])
        #expect(feedIDs(outOfOrder) == ["today", "yesterday-plan", "older-task", "today-task"])

        let chronological = ChatLines.daySections([oldTask, oldPlan, todayFeed], calendar: calendar)
        #expect(days(chronological) == [calendar.startOfDay(for: older), calendar.startOfDay(for: yesterday),
                                        calendar.startOfDay(for: today)])

        // Upward pagination prepends an older page and scans the whole loaded list from the head again.
        let loaded = [oldPlan, todayFeed]
        #expect(days(ChatLines.daySections(loaded, calendar: calendar))
                == [calendar.startOfDay(for: yesterday), calendar.startOfDay(for: today)])
        let paged = ChatLines.daySections([oldTask] + loaded, calendar: calendar)
        #expect(days(paged) == [calendar.startOfDay(for: older), calendar.startOfDay(for: yesterday),
                                calendar.startOfDay(for: today)])
        #expect(feedIDs(paged) == ["older-task", "yesterday-plan", "today"])
    }
}


// MARK: Dispatch timeline R1 regressions


extension ChatDispatchTimelineRegressionTests {
    private var phoneDay: Date {
        Calendar.current.startOfDay(for: Date(timeIntervalSince1970: 1_800_000_000)).addingTimeInterval(3600)
    }

    private func timed(_ item: Item, _ second: Int) -> Item {
        var value = item
        value.ts = phoneDay.addingTimeInterval(TimeInterval(second))
        return value
    }

    private func item(_ seq: Int, role: String = "assistant", kind: ItemKind = .text,
                      text: String = "Synthetic answer") -> Item {
        Item(id: "synthetic-\(seq)#0", seq: seq, role: role, kind: kind, text: text)
    }

    private func event(_ id: String, _ second: Int, _ kind: FeedItem.Kind, _ fields: [String: JSONValue]) -> FeedItem {
        FeedItem(id: id, conversation: "sample", at: phoneDay.addingTimeInterval(TimeInterval(second)), kind: kind,
                 ref: "sample-task", body: .object(fields))
    }

    /// Use the real block, silent-round, feed and timeline pipeline, not an array of pre-positioned lines.
    private func phoneRows(_ builder: ChatLines, _ items: [Item], _ feed: [FeedItem],
                           entries: [TimelineEntryMeta] = [], u7: ChatLines.U7Context? = nil,
                           earliest: Date? = nil) -> [ChatLine] {
        let blocks = ChatStore.rebuild(items, settled: nil).blocks
        let live = builder.active ? blocks.last.flatMap { if case .turn(let turn) = $0 { turn.id } else { nil } } : nil
        let evidence = builder.feedEvidence(entries)
        let page = builder.projection(blocks, live: live, presentation: .timeline)
        let visible = page.feed(ChatLines.drawnFeed(feed), for: .timeline, evidence: evidence)
        let marked = ModelChanges.markReplyModels(ModelChanges.mark(page.timeline))
        let rows = builder.assistantTimeline(marked, feed: visible, earliest: earliest,
                                             compactBackgroundSources: builder.main, evidence: evidence, u7: u7)
        return ChatLines.sourceRuns(rows, compactBackgroundSources: builder.main)
    }

    private func withoutDays(_ lines: [ChatLine]) -> [String] {
        lines.compactMap { if case .day = $0.content { nil } else { $0.id } }
    }

    private func disclosurePolicy(_ disclosure: UIPlacementTimelineDisclosure) throws -> UIPlacementTimelinePolicy {
        let bucket = UIPlacementTimelineBucket(
            scope: UIPlacementScope("ios:compact"),
            entries: [UIPlacementTimelineEntry(classId: .settledDispatch, position: .inside)],
            initialDisclosure: disclosure, grouping: .adjacent, style: .compact)
        return try #require(UIPlacementTimelinePolicy.resolve(bucket: bucket))
    }

    private func flip(_ open: inout Set<String>, _ id: String) {
        if open.contains(id) { open.remove(id) } else { open.insert(id) }
    }

    private func automation(_ on: Bool) throws {
        let handle = try #require(dlopen("/usr/lib/libAccessibility.dylib", RTLD_NOW))
        let set = try #require(dlsym(handle, "_AXSSetAutomationEnabled"))
        typealias Enable = @convention(c) (Int32) -> Void
        unsafeBitCast(set, to: Enable.self)(on ? 1 : 0)
    }

    private func withAccessibilityWindow<T>(_ view: AnyView,
                                            _ body: (UIWindow) async throws -> T) async throws -> T {
        try automation(true)
        defer { try? automation(false) }
        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        defer { window.isHidden = true }
        window.frame = CGRect(x: 0, y: 0, width: 390, height: 300)
        window.rootViewController = UIHostingController(rootView: view)
        window.isHidden = false
        window.layoutIfNeeded()
        return try await body(window)
    }

    private func windowElements(_ window: UIWindow) -> [RuntimeCLI.Element] {
        window.layoutIfNeeded()
        return RuntimeCLI.elements(matching: [:]).filter { RuntimeCLI.view(of: $0.object)?.window === window }
    }

    private func waitElement(id: String, in window: UIWindow, attempts: Int = 40) async -> RuntimeCLI.Element? {
        for _ in 0..<attempts {
            if let found = windowElements(window).first(where: { $0.id == id }) { return found }
            try? await Task.sleep(for: .milliseconds(50))
        }
        return windowElements(window).first(where: { $0.id == id })
    }

    /// The text VoiceOver reads from a really hosted card (title, badge, subtitle and all).
    private func renderedCardLabel(entry: DispatchedTasks.Entry, meta: DispatchHandoffCard.Meta) async throws -> String {
        try await withAccessibilityWindow(AnyView(DispatchHandoffCardBody(entry: entry, meta: meta))) { window in
            let id = "dispatch.task." + (entry.detailTodoID ?? "")
            let element = try #require(await waitElement(id: id, in: window), "No rendered hand-off card")
            var pieces: [String] = [element.label, element.value]
            for other in windowElements(window) where other.id != id {
                pieces.append(other.label)
                pieces.append(other.value)
            }
            let combined = pieces.filter { !$0.isEmpty }.joined(separator: " | ")
            #expect(!combined.isEmpty)
            return combined
        }
    }

    private func feedIDs(_ lines: [ChatLine]) -> [String] {
        lines.compactMap { if case .feed(let item) = $0.content { return item.id } else { return nil } }
    }

    private func groupID(_ lines: [ChatLine]) throws -> String {
        let group = try #require(lines.first { if case .backgroundGroup = $0.content { true } else { false } })
        guard case .backgroundGroup(let id, _, _, _) = group.content else {
            Issue.record("Expected a background group")
            return ""
        }
        return id
    }

    @Test func phoneEntryFoldsSettledDispatchCardsAndKeepsCounterexamplesVisible() throws {
        let plan = event("plan-settled", 1, .plan, [:])
        let task = event("task-settled", 2, .task, [:])
        let report = event("report-settled", 3, .answered, ["question": .string("Ready?"), "answer": .string("Yes")])
        let entries = [entry(plan), entry(task), entry(report, classId: .answeredReceipt)]
        let builder = ChatLines(openWork: [], foldSupervision: true, foldBackground: true, main: true,
                                phoneProcess: true)

        let singlePlan = phoneRows(builder, [], [plan], entries: entries)
        #expect(withoutDays(singlePlan) == ["process-feed-plan-settled"])
        #expect(singlePlan.first { $0.id == "process-feed-plan-settled" }?.processRecords.map(\.id)
                == ["feed-plan-settled"])
        let singleTask = phoneRows(builder, [], [task], entries: entries)
        #expect(withoutDays(singleTask) == ["process-feed-task-settled"])
        #expect(singleTask.first { $0.id == "process-feed-task-settled" }?.processRecords.map(\.id)
                == ["feed-task-settled"])

        let mixed = phoneRows(builder, [], [plan, report], entries: entries)
        let head = try #require(mixed.first { $0.id == "process-feed-plan-settled" })
        #expect(withoutDays(mixed) == ["process-feed-plan-settled"])
        #expect(head.processRecords.map(\.id) == ["feed-plan-settled", "feed-report-settled"])

        var opened = builder
        opened.openWork = ["process-feed-plan-settled"]
        let expanded = phoneRows(opened, [], [plan, report], entries: entries)
        let expandedIDs = withoutDays(expanded)
        #expect(expandedIDs.first == "process-feed-plan-settled")
        let planIndex = try #require(expandedIDs.firstIndex(of: "feed-plan-settled"))
        let reportIndex = try #require(expandedIDs.firstIndex(of: "feed-report-settled"))
        #expect(planIndex < reportIndex)
        #expect(expanded.filter { $0.processParentID == "process-feed-plan-settled" && $0.id.hasPrefix("feed-") }
            .map(\.id) == ["feed-plan-settled", "feed-report-settled"])
        let collapsedAgain = phoneRows(builder, [], [plan, report], entries: entries)
        #expect(withoutDays(collapsedAgain) == withoutDays(mixed))

        let running = event("plan-running", 10, .plan, ["still_running": .bool(true)])
        let failed = event("plan-failed", 11, .plan, ["state": .string("failed")])
        let needsUser = event("plan-needs-user", 12, .plan, ["needs_user": .bool(true)])
        let owner = event("plan-owner", 13, .plan, ["owner_referenced": .bool(true)])
        let old = event("plan-old", 14, .plan, [:])
        let locked = event("plan-locked", 15, .plan, [:])
        let taskRunning = event("task-running", 16, .task, ["state": .string("working")])
        let blockedEntries = [entry(running), entry(failed), entry(needsUser), entry(owner), entry(taskRunning),
                              entry(locked, eligibility: .lockedOutside, lock: .pending)]
        let blocked = phoneRows(builder, [], [running, failed, needsUser, owner, old, locked, taskRunning],
                                entries: blockedEntries)
        #expect(withoutDays(blocked) == [running, failed, needsUser, owner, old, locked, taskRunning].map { "feed-" + $0.id })
        #expect(blocked.allSatisfy { $0.processRecords.isEmpty && $0.processParentID == nil })
    }

    @Test func phoneDayDividerNeverRewindsForCausallyLateYesterdayCard() throws {
        let today = phoneDay
        let yesterday = today.addingTimeInterval(-86_400)
        let question = timed(item(1, role: "user", text: "Question"), 1)
        let reply = timed(item(2, text: "Today's answer."), 20)
        let next = timed(item(3, role: "user", text: "Next question"), 40)
        var plan = FeedItem(id: "late-plan", conversation: "sample", at: yesterday, kind: .plan,
                            ref: "sample-task", body: .object([:]))
        plan.afterItemID = reply.id
        plan.causalSeq = 30
        var report = FeedItem(id: "late-report", conversation: "sample",
                              at: today.addingTimeInterval(30), kind: .answered, ref: "sample-task",
                              body: .object(["question": .string("Ready?"), "answer": .string("Yes")]))
        report.afterItemID = reply.id
        report.causalSeq = 31
        let entries = [entry(plan), entry(report, classId: .answeredReceipt)]
        let builder = ChatLines(openWork: [], foldSupervision: true, foldBackground: true, main: true,
                                phoneProcess: true)
        let context = ChatLines.U7Context(items: [question, reply, next],
                                          timeline: U7.LiveTimeline(conversation: "sample"), hasMore: true)
        let rows = phoneRows(builder, [question, reply, next], [plan, report], entries: entries, u7: context)
        #expect(withoutDays(rows) == [question.id, reply.id, "process-feed-late-plan", next.id])
        let work = try #require(rows.first { $0.id == "process-feed-late-plan" })
        #expect(work.processRecords.map(\.id) == ["feed-late-plan", "feed-late-report"])
        let days = rows.compactMap { if case .day(let date) = $0.content { date } else { nil } }
        let calendar = Calendar.current
        #expect(days == [calendar.startOfDay(for: today)])
        #expect(!days.contains(calendar.startOfDay(for: yesterday)))
        let replyIndex = try #require(rows.firstIndex { $0.id == reply.id })
        let workIndex = try #require(rows.firstIndex { $0.id == "process-feed-late-plan" })
        let nextIndex = try #require(rows.firstIndex { $0.id == next.id })
        #expect(replyIndex < workIndex && workIndex < nextIndex)
    }

    @Test func backgroundGroupDisclosureMatchesRenderingAndTapForBothDefaults() async throws {
        let expanded = try disclosurePolicy(.expanded)
        let collapsed = try disclosurePolicy(.collapsed)
        let first = event("plan-a", 1, .plan, [:])
        let second = event("plan-b", 2, .task, [:])
        let entries = [entry(first), entry(second)]
        let evidence = ChatLines.FeedEvidence(entries, enabled: true, pending: nil)
        let cards = [ChatLine.feed(first), ChatLine.feed(second)]

        func render(_ policy: UIPlacementTimelinePolicy?, open: Set<String>) -> [ChatLine] {
            ChatLines.groupBackgroundActivity(cards, enabled: true, open: open, timelinePolicy: policy,
                                              timelineEntries: entries, feedEvidence: evidence)
        }

        // Default expanded: members render immediately; one tap hides them.
        let expandedInitial = render(expanded, open: [])
        let expandedID = try groupID(expandedInitial)
        #expect(expandedInitial.count == 3)
        #expect(feedIDs(expandedInitial) == [first.id, second.id])
        #expect(ChatLines.disclosureOpen(expandedID, open: [], openAll: false,
                                         timelinePolicy: expanded, phoneProcess: false))
        var expandedOpen: Set<String> = []
        flip(&expandedOpen, expandedID)
        let expandedAfterTap = render(expanded, open: expandedOpen)
        #expect(expandedAfterTap.count == 1)
        #expect(feedIDs(expandedAfterTap).isEmpty)
        #expect(!ChatLines.disclosureOpen(expandedID, open: expandedOpen, openAll: false,
                                          timelinePolicy: expanded, phoneProcess: false))
        flip(&expandedOpen, expandedID)
        let expandedAgain = render(expanded, open: expandedOpen)
        #expect(expandedAgain.count == 3)
        #expect(feedIDs(expandedAgain) == [first.id, second.id])

        // Default collapsed: members start hidden; one tap shows them.
        let collapsedInitial = render(collapsed, open: [])
        let collapsedID = try groupID(collapsedInitial)
        #expect(collapsedInitial.count == 1)
        #expect(!ChatLines.disclosureOpen(collapsedID, open: [], openAll: false,
                                          timelinePolicy: collapsed, phoneProcess: false))
        var collapsedOpen: Set<String> = []
        flip(&collapsedOpen, collapsedID)
        let collapsedAfterTap = render(collapsed, open: collapsedOpen)
        #expect(collapsedAfterTap.count == 3)
        #expect(feedIDs(collapsedAfterTap) == [first.id, second.id])
        #expect(ChatLines.disclosureOpen(collapsedID, open: collapsedOpen, openAll: false,
                                         timelinePolicy: collapsed, phoneProcess: false))
        flip(&collapsedOpen, collapsedID)
        #expect(render(collapsed, open: collapsedOpen).count == 1)

        // Transcript group unfolding uses the same judgment for member rendering.
        let group = ChatLine.backgroundGroup(id: "transcript-group",
                                             members: [.feed(first), .feed(second)], live: false,
                                             summary: BackgroundFoldSummary.make(members: [.feed(first), .feed(second)],
                                                                                 live: false))
        var builder = ChatLines(openWork: [], foldSupervision: true)
        builder.timelinePolicy = expanded
        let unfoldedExpanded = builder.unfold([group])
        #expect(unfoldedExpanded.count == 3)
        #expect(feedIDs(unfoldedExpanded) == [first.id, second.id])
        builder.openSupervision = ["transcript-group"]
        #expect(builder.unfold([group]).count == 1)
        builder.timelinePolicy = collapsed
        builder.openSupervision = []
        #expect(builder.unfold([group]).count == 1)
        builder.openSupervision = ["transcript-group"]
        #expect(builder.unfold([group]).count == 3)

        // The real disclosure button renders the policy default and flips its accessibility value on an actual tap.
        let expandedValue = String(localized: "Expanded")
        let collapsedValue = String(localized: "Collapsed")
        for (policy, initiallyOpen) in [(expanded, true), (collapsed, false)] {
            let harnessID = "background-fold-group-test"
            try await withAccessibilityWindow(AnyView(BackgroundDisclosureHarness(id: harnessID, policy: policy))) { window in
                var element = try #require(await waitElement(id: "background-fold-group", in: window),
                                           "The disclosure button is not in the rendered accessibility tree")
                #expect(element.value == (initiallyOpen ? expandedValue : collapsedValue))
                #expect(element.object.accessibilityActivate())
                try await Task.sleep(for: .milliseconds(250))
                window.layoutIfNeeded()
                element = try #require(windowElements(window).first { $0.id == "background-fold-group" })
                #expect(element.value == (initiallyOpen ? collapsedValue : expandedValue))
                #expect(element.object.accessibilityActivate())
                try await Task.sleep(for: .milliseconds(250))
                window.layoutIfNeeded()
                element = try #require(windowElements(window).first { $0.id == "background-fold-group" })
                #expect(element.value == (initiallyOpen ? expandedValue : collapsedValue))
            }
        }
    }

    @Test func formalChatViewDisclosureTapTogglesAccessibilityValueAndSameGroupChildren() async throws {
        try automation(true)
        defer { try? automation(false) }
        let folder = FileManager.default.temporaryDirectory.appending(path: "chat-group-disclosure-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: folder) }
        let hub = FakeHub(), model = AppModel(stateFolder: folder)
        model.linkHooksForTests = (transport: hub.client.transport!, socket: { SyncSocket() })
        model.connectOnly(.demo)
        model.forgetRestoredForTests()
        model.apiForTests = hub.client
        model.linksUpForTests = true
        let group = try #require(model.hub?.group)
        let key = SessionKey(group: group, machineID: "box", sessionID: "conv-group")
        let sessionJSON = #"{"machine_id":"box","session_id":"conv-group","title":"Main","status":"idle","state":"idle","assistant":true,"manager":"assistant","cwd":"/tmp"}"#
        hub.on("GET", "/api/v1/assistant", json: """
        {"manager":"assistant","machine_id":"box","launcher":"runner","cwd":"/tmp","main":"conv-group","conversations":[\(sessionJSON)]}
        """)
        hub.on("GET", "/api/v1/sessions/box/conv-group/items", json: #"{"items":[],"history":"h1","has_more":false}"#)
        let formatter = ISO8601DateFormatter()
        let at = Date()
        let firstAt = formatter.string(from: at.addingTimeInterval(-4))
        let secondAt = formatter.string(from: at.addingTimeInterval(-3))
        hub.on("GET", "/api/v1/assistant/conversations/conv-group/feed", json: """
        {"items":[
          {"id":"sent-a","conversation":"conv-group","at":"\(firstAt)","kind":"routed","ref":"task-a",
           "body":{"from":"assistant","text":"First automated update"}},
          {"id":"sent-b","conversation":"conv-group","at":"\(secondAt)","kind":"routed","ref":"task-b",
           "body":{"from":"assistant","text":"Second automated update"}}
        ],
        "timeline_entries":[
          {"id":"feed:sent-a","class_id":"settled_dispatch","eligibility":"movable",
           "anchor":{"source_kind":"feed","item_id":"sent-a"}},
          {"id":"feed:sent-b","class_id":"settled_dispatch","eligibility":"movable",
           "anchor":{"source_kind":"feed","item_id":"sent-b"}}
        ]}
        """)
        model.applySessions([MachineRef(group: group, id: "box"): [try JSON.decoder.decode(Session.self, from: Data(sessionJSON.utf8))]])
        await model.refreshAssistant()
        await model.loadInitial(key)
        TasksStore.shared.forget()
        defer { TasksStore.shared.forget() }

        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        window.frame = CGRect(x: 0, y: 0, width: 390, height: 844)
        window.rootViewController = UIHostingController(
            rootView: NavigationStack { ChatView(key: key, style: .assistant) }.environment(model))
        window.isHidden = false
        defer { window.isHidden = true }

        func waitForElement(_ id: String, attempts: Int = 100) async -> RuntimeCLI.Element? {
            for _ in 0..<attempts {
                if let found = windowElements(window).first(where: { $0.id == id }) { return found }
                try? await Task.sleep(for: .milliseconds(50))
            }
            return windowElements(window).first(where: { $0.id == id })
        }
        let expandedValue = String(localized: "Expanded")
        let collapsedValue = String(localized: "Collapsed")
        func childRows() -> [RuntimeCLI.Element] {
            let elements = windowElements(window)
            let byID = elements.filter { $0.id == "sent-line" || $0.id == "exchange.routed" }
            if !byID.isEmpty { return byID }
            return elements.filter { [$0.label, $0.value].contains { $0.contains("automated update") } }
        }
        func visibleChildText() -> String {
            windowElements(window)
                .flatMap { [$0.label, $0.value] }
                .filter { !$0.isEmpty }
                .joined(separator: " | ")
        }
        var groupElement = try #require(await waitForElement("background-fold-group"),
                                        "The formal ChatView did not render the background group")
        #expect(groupElement.value == collapsedValue)
        #expect(childRows().isEmpty)
        #expect(!visibleChildText().contains("First automated update"))
        #expect(!visibleChildText().contains("Second automated update"))

        #expect(groupElement.object.accessibilityActivate())
        try await Task.sleep(for: .milliseconds(350))
        window.layoutIfNeeded()
        groupElement = try #require(windowElements(window).first { $0.id == "background-fold-group" })
        #expect(groupElement.value == expandedValue)
        var children = childRows()
        #expect(children.count == 2)
        let childText = visibleChildText()
        #expect(childText.contains("First automated update"))
        #expect(childText.contains("Second automated update"))

        #expect(groupElement.object.accessibilityActivate())
        try await Task.sleep(for: .milliseconds(350))
        window.layoutIfNeeded()
        groupElement = try #require(windowElements(window).first { $0.id == "background-fold-group" })
        #expect(groupElement.value == collapsedValue)
        children = childRows()
        #expect(children.isEmpty)
        #expect(!visibleChildText().contains("First automated update"))
        #expect(!visibleChildText().contains("Second automated update"))
    }

    @Test func expandedDispatchGroupRowsHaveUniqueFormalStackRowIDsBeforeAndAfterTap() throws {
        let first = event("plan-a", 1, .plan, [:])
        let second = event("plan-b", 2, .task, [:])
        let entries = [entry(first), entry(second)]
        let evidence = ChatLines.FeedEvidence(entries, enabled: true, pending: nil)
        let policy = try disclosurePolicy(.collapsed)
        let cards = [first, second].map(ChatLine.feed)
        let closed = ChatLines.groupBackgroundActivity(cards, enabled: true, open: [], timelinePolicy: policy,
                                                       timelineEntries: entries, feedEvidence: evidence)
        let groupID = try groupID(closed)
        func stackIDs(_ lines: [ChatLine]) -> [String] {
            ChatLines.stackRows(lines: lines, placed: (before: [:], rest: []),
                                undelivered: (before: [:], rest: [])).map(\.id)
        }
        let closedIDs = stackIDs(closed)
        #expect(closedIDs == [groupID])
        #expect(Set(closedIDs).count == closedIDs.count)
        var open: Set<String> = []
        flip(&open, groupID)
        let opened = ChatLines.groupBackgroundActivity(cards, enabled: true, open: open, timelinePolicy: policy,
                                                       timelineEntries: entries, feedEvidence: evidence)
        let openedIDs = stackIDs(opened)
        #expect(openedIDs.count == 3)
        #expect(openedIDs.contains(groupID))
        #expect(openedIDs.contains("feed-" + first.id))
        #expect(openedIDs.contains("feed-" + second.id))
        #expect(Set(openedIDs).count == openedIDs.count)
    }

    @Test func formalChatViewLateLeadingCardKeepsOpenGroupAndCollapsesOnce() async throws {
        try automation(true)
        defer { try? automation(false) }
        let folder = FileManager.default.temporaryDirectory.appending(path: "chat-late-card-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: folder) }
        let hub = FakeHub(), model = AppModel(stateFolder: folder)
        model.linkHooksForTests = (transport: hub.client.transport!, socket: { SyncSocket() })
        model.connectOnly(.demo)
        model.forgetRestoredForTests()
        model.apiForTests = hub.client
        model.linksUpForTests = true
        let group = try #require(model.hub?.group)
        let key = SessionKey(group: group, machineID: "box", sessionID: "conv-late")
        let sessionJSON = #"{"machine_id":"box","session_id":"conv-late","title":"Main","status":"idle","state":"idle","assistant":true,"manager":"assistant","cwd":"/tmp"}"#
        hub.on("GET", "/api/v1/assistant", json: """
        {"manager":"assistant","machine_id":"box","launcher":"runner","cwd":"/tmp","main":"conv-late","conversations":[\(sessionJSON)]}
        """)
        hub.on("GET", "/api/v1/sessions/box/conv-late/items", json: #"{"items":[],"history":"h1","has_more":false}"#)
        let formatter = ISO8601DateFormatter()
        let base = Date().addingTimeInterval(-3600)
        let lateAt = formatter.string(from: base)
        let firstAt = formatter.string(from: base.addingTimeInterval(1))
        let secondAt = formatter.string(from: base.addingTimeInterval(2))
        func card(_ itemID: String, _ planID: String, _ todoID: String, _ title: String, _ at: String) -> String {
            """
            {"id":"\(itemID)","conversation":"conv-late","at":"\(at)","kind":"plan","ref":"\(planID)",
             "body":{"plan":{"id":"\(planID)","conversation":"conv-late","state":"started",
               "tasks":[{"title":"\(title)","prompt":"p","machine":"box","cwd":"/tmp","todo_id":"\(todoID)"}]}}}
            """
        }
        func meta(_ itemID: String) -> String {
            """
            {"id":"feed:\(itemID)","class_id":"settled_dispatch","eligibility":"movable",
             "anchor":{"source_kind":"feed","item_id":"\(itemID)"}}
            """
        }
        func feedJSON(_ cards: [(id: String, plan: String, todo: String, title: String, at: String)]) -> String {
            let items = cards.map { card($0.id, $0.plan, $0.todo, $0.title, $0.at) }.joined(separator: ",")
            let entries = cards.map { meta($0.id) }.joined(separator: ",")
            return "{\"items\":[\(items)],\"timeline_entries\":[\(entries)]}"
        }
        let first = (id: "feed-a", plan: "plan-a", todo: "task-a", title: "Alpha task card", at: firstAt)
        let second = (id: "feed-b", plan: "plan-b", todo: "task-b", title: "Beta task card", at: secondAt)
        let late = (id: "feed-x", plan: "plan-x", todo: "task-x", title: "Late task card", at: lateAt)
        let feedPath = "/api/v1/assistant/conversations/conv-late/feed"
        hub.on("GET", feedPath, json: feedJSON([first, second]))
        model.applySessions([MachineRef(group: group, id: "box"): [try JSON.decoder.decode(Session.self, from: Data(sessionJSON.utf8))]])
        await model.refreshAssistant()
        await model.loadInitial(key)
        TasksStore.shared.forget()
        defer { TasksStore.shared.forget() }
        if let loaded = TasksStore.shared.load("conv-late", refreshTodos: false, api: hub.client) { await loaded.value }

        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        window.frame = CGRect(x: 0, y: 0, width: 390, height: 844)
        window.rootViewController = UIHostingController(
            rootView: NavigationStack { ChatView(key: key, style: .assistant) }.environment(model))
        window.isHidden = false
        defer { window.isHidden = true }

        func waitForElement(_ id: String, attempts: Int = 100) async -> RuntimeCLI.Element? {
            for _ in 0..<attempts {
                if let found = windowElements(window).first(where: { $0.id == id }) { return found }
                try? await Task.sleep(for: .milliseconds(50))
            }
            return windowElements(window).first(where: { $0.id == id })
        }
        let expandedValue = String(localized: "Expanded")
        let collapsedValue = String(localized: "Collapsed")
        let cardIDs = ["dispatch.task.task-x", "dispatch.task.task-a", "dispatch.task.task-b"]
        func childCards() -> [RuntimeCLI.Element] {
            let elements = windowElements(window)
            return cardIDs.compactMap { id in elements.first { $0.id == id } }
        }
        func waitForChildren(_ count: Int) async -> [RuntimeCLI.Element] {
            for _ in 0..<100 {
                let found = childCards()
                if found.count == count { return found }
                try? await Task.sleep(for: .milliseconds(50))
            }
            return childCards()
        }
        var groupElement = try #require(await waitForElement("background-fold-group"),
                                        "The formal ChatView did not render the task group")
        #expect(groupElement.value == collapsedValue)
        #expect(childCards().isEmpty)

        #expect(groupElement.object.accessibilityActivate())
        try await Task.sleep(for: .milliseconds(350))
        window.layoutIfNeeded()
        groupElement = try #require(windowElements(window).first { $0.id == "background-fold-group" })
        #expect(groupElement.value == expandedValue)
        var children = await waitForChildren(2)
        #expect(children.count == 2)
        #expect(children.contains { $0.id == "dispatch.task.task-a" })
        #expect(children.contains { $0.id == "dispatch.task.task-b" })

        hub.on("GET", feedPath, json: feedJSON([late, first, second]))
        if let refreshed = TasksStore.shared.load("conv-late", refreshTodos: false, api: hub.client) {
            await refreshed.value
        }
        try await Task.sleep(for: .milliseconds(350))
        window.layoutIfNeeded()
        groupElement = try #require(windowElements(window).first { $0.id == "background-fold-group" })
        #expect(groupElement.value == expandedValue)
        children = await waitForChildren(3)
        #expect(children.count == 3)
        #expect(children.map(\.id).sorted() == cardIDs.sorted())
        let visibleText = windowElements(window).flatMap { [$0.label, $0.value] }.joined(separator: " | ")
        #expect(visibleText.contains("Late task card"))
        #expect(visibleText.contains("Alpha task card"))
        #expect(visibleText.contains("Beta task card"))

        #expect(groupElement.object.accessibilityActivate())
        try await Task.sleep(for: .milliseconds(350))
        window.layoutIfNeeded()
        groupElement = try #require(windowElements(window).first { $0.id == "background-fold-group" })
        #expect(groupElement.value == collapsedValue)
        #expect(childCards().isEmpty)
    }

    @Test func formalChatViewExpandingTaskGroupThenMergingBackgroundReportShowsAllDetailsAndCollapsesOnce() async throws {
        try await formalChatViewMixedGroupScenario(reportFirst: false)
    }

    @Test func formalChatViewExpandingBackgroundReportThenMergingTaskCardsShowsAllDetailsAndCollapsesOnce() async throws {
        try await formalChatViewMixedGroupScenario(reportFirst: true)
    }

    private func formalChatViewMixedGroupScenario(reportFirst: Bool) async throws {
        try automation(true)
        defer { try? automation(false) }
        let folder = FileManager.default.temporaryDirectory.appending(path: "chat-mixed-group-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: folder) }
        let hub = FakeHub(), model = AppModel(stateFolder: folder)
        model.linkHooksForTests = (transport: hub.client.transport!, socket: { SyncSocket() })
        model.connectOnly(.demo)
        model.forgetRestoredForTests()
        model.apiForTests = hub.client
        model.linksUpForTests = true
        let group = try #require(model.hub?.group)
        let key = SessionKey(group: group, machineID: "box", sessionID: "conv-mixed")
        let sessionJSON = #"{"machine_id":"box","session_id":"conv-mixed","title":"Main","status":"idle","state":"idle","assistant":true,"manager":"assistant","cwd":"/tmp"}"#
        hub.on("GET", "/api/v1/assistant", json: """
        {"manager":"assistant","machine_id":"box","launcher":"runner","cwd":"/tmp","main":"conv-mixed","conversations":[\(sessionJSON)]}
        """)
        let formatter = ISO8601DateFormatter()
        let base = Date().addingTimeInterval(-3600)
        let firstAt = formatter.string(from: base.addingTimeInterval(1))
        let secondAt = formatter.string(from: base.addingTimeInterval(2))
        let reportAt = base.addingTimeInterval(3)
        let reportFold = Fold(items: 2, tools: 0, thoughts: 0, until: reportAt, throughSeq: 8, throughID: "8#0",
                              scope: "background", rounds: 1, categories: [FoldCategoryCount(kind: "patrol", count: 1)])
        let reportItem = Item(id: "bg:5#0", seq: 5, ts: reportAt, role: "assistant", kind: .fold, fold: reportFold)
        let detailPrompt = Item(id: "s6#0", seq: 6, ts: reportAt.addingTimeInterval(1), role: "user", kind: .text,
                                text: "Background report detail prompt")
        let detailAnswer = Item(id: "s7#0", seq: 7, ts: reportAt.addingTimeInterval(2), role: "assistant", kind: .text,
                                text: "Background report detail answer")
        let reportJSON = String(decoding: try JSON.encoder.encode([reportItem]), as: UTF8.self)
        let detailsJSON = String(decoding: try JSON.encoder.encode([detailPrompt, detailAnswer]), as: UTF8.self)
        var reportVisible = reportFirst
        let itemsPath = "/api/v1/sessions/box/conv-mixed/items"
        hub.on("GET", itemsPath) { request in
            if request.query["from_seq"] != nil {
                return Data("{\"items\":\(detailsJSON),\"more\":false,\"to_seq\":8,\"history\":\"h1\"}".utf8)
            }
            if reportVisible {
                return Data("{\"items\":\(reportJSON),\"history\":\"h1\",\"has_more\":false}".utf8)
            }
            return Data(#"{"items":[],"history":"h1","has_more":false}"#.utf8)
        }
        func card(_ itemID: String, _ planID: String, _ todoID: String, _ title: String, _ at: String) -> String {
            """
            {"id":"\(itemID)","conversation":"conv-mixed","at":"\(at)","kind":"plan","ref":"\(planID)",
             "body":{"plan":{"id":"\(planID)","conversation":"conv-mixed","state":"started",
               "tasks":[{"title":"\(title)","prompt":"p","machine":"box","cwd":"/tmp","todo_id":"\(todoID)"}]}}}
            """
        }
        func meta(_ itemID: String) -> String {
            """
            {"id":"feed:\(itemID)","class_id":"settled_dispatch","eligibility":"movable",
             "anchor":{"source_kind":"feed","item_id":"\(itemID)"}}
            """
        }
        func feedJSON(_ cards: [(id: String, plan: String, todo: String, title: String, at: String)]) -> String {
            let items = cards.map { card($0.id, $0.plan, $0.todo, $0.title, $0.at) }.joined(separator: ",")
            let entries = cards.map { meta($0.id) }.joined(separator: ",")
            return "{\"items\":[\(items)],\"timeline_entries\":[\(entries)]}"
        }
        let first = (id: "feed-a", plan: "plan-a", todo: "task-a", title: "Alpha task card", at: firstAt)
        let second = (id: "feed-b", plan: "plan-b", todo: "task-b", title: "Beta task card", at: secondAt)
        var feedVisible = !reportFirst
        let feedPath = "/api/v1/assistant/conversations/conv-mixed/feed"
        hub.on("GET", feedPath) { _ in
            Data((feedVisible ? feedJSON([first, second]) : #"{"items":[],"timeline_entries":[]}"#).utf8)
        }
        model.applySessions([MachineRef(group: group, id: "box"): [try JSON.decoder.decode(Session.self, from: Data(sessionJSON.utf8))]])
        await model.refreshAssistant()
        await model.loadInitial(key)
        TasksStore.shared.forget()
        defer { TasksStore.shared.forget() }
        if let loaded = TasksStore.shared.load("conv-mixed", refreshTodos: false, api: hub.client) { await loaded.value }

        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        window.frame = CGRect(x: 0, y: 0, width: 390, height: 844)
        window.rootViewController = UIHostingController(
            rootView: NavigationStack { ChatView(key: key, style: .assistant) }.environment(model))
        window.isHidden = false
        defer { window.isHidden = true }

        func waitForElement(_ id: String, attempts: Int = 100) async -> RuntimeCLI.Element? {
            for _ in 0..<attempts {
                if let found = windowElements(window).first(where: { $0.id == id }) { return found }
                try? await Task.sleep(for: .milliseconds(50))
            }
            return windowElements(window).first(where: { $0.id == id })
        }
        func waitForChildIDs(_ ids: [String], attempts: Int = 100) async -> [String] {
            for _ in 0..<attempts {
                let present = Set(windowElements(window).map(\.id))
                if ids.allSatisfy({ present.contains($0) }) { return ids.filter { present.contains($0) } }
                try? await Task.sleep(for: .milliseconds(50))
            }
            let present = Set(windowElements(window).map(\.id))
            return ids.filter { present.contains($0) }
        }
        let detailPromptText = "Background report detail prompt"
        let detailAnswerText = "Background report detail answer"
        let cardIDs = ["dispatch.task.task-a", "dispatch.task.task-b"]
        func childCards() -> [String] {
            let present = Set(windowElements(window).map(\.id))
            return cardIDs.filter { present.contains($0) }
        }
        func visibleText() -> String {
            windowElements(window).flatMap { [$0.label, $0.value] }.filter { !$0.isEmpty }.joined(separator: " | ")
        }
        func hasReportDetails() -> Bool {
            let text = visibleText()
            return text.contains(detailPromptText) && text.contains(detailAnswerText)
        }
        func waitForDetails() async -> Bool {
            for _ in 0..<100 {
                if hasReportDetails() { return true }
                try? await Task.sleep(for: .milliseconds(50))
            }
            return hasReportDetails()
        }
        func waitForMixedGroup() async -> Bool {
            for _ in 0..<100 {
                if childCards().count == cardIDs.count, hasReportDetails() { return true }
                try? await Task.sleep(for: .milliseconds(50))
            }
            return childCards().count == cardIDs.count && hasReportDetails()
        }
        let expandedValue = String(localized: "Expanded")
        let collapsedValue = String(localized: "Collapsed")

        var groupElement = try #require(await waitForElement("background-fold-group"),
                                        "The formal ChatView did not render the group")
        #expect(groupElement.value == collapsedValue)
        #expect(childCards().isEmpty)
        #expect(!hasReportDetails())

        if reportFirst {
            let loaded = await model.expandBackgroundFold(key, reportItem)
            #expect(loaded != nil)
            #expect(groupElement.object.accessibilityActivate())
            try await Task.sleep(for: .milliseconds(350))
            window.layoutIfNeeded()
            groupElement = try #require(windowElements(window).first { $0.id == "background-fold-group" })
            #expect(groupElement.value == expandedValue)
            #expect(await waitForDetails())
            #expect(childCards().isEmpty)

            feedVisible = true
            if let refreshed = TasksStore.shared.load("conv-mixed", refreshTodos: false, api: hub.client) {
                await refreshed.value
            }
        } else {
            let loaded = await model.expandBackgroundFold(key, reportItem)
            #expect(loaded != nil)
            #expect(groupElement.object.accessibilityActivate())
            try await Task.sleep(for: .milliseconds(350))
            window.layoutIfNeeded()
            groupElement = try #require(windowElements(window).first { $0.id == "background-fold-group" })
            #expect(groupElement.value == expandedValue)
            let cards = await waitForChildIDs(cardIDs)
            #expect(cards.count == cardIDs.count)
            #expect(!hasReportDetails())

            reportVisible = true
            await model.loadInitial(key)
        }

        #expect(await waitForMixedGroup(), "The mixed group must show the report details and both task cards together")
        try await Task.sleep(for: .milliseconds(350))
        window.layoutIfNeeded()
        groupElement = try #require(windowElements(window).first { $0.id == "background-fold-group" })
        #expect(groupElement.value == expandedValue)
        #expect(Set(childCards()) == Set(cardIDs))
        let mixedText = visibleText()
        #expect(mixedText.contains(detailPromptText))
        #expect(mixedText.contains(detailAnswerText))
        #expect(mixedText.contains("Alpha task card"))
        #expect(mixedText.contains("Beta task card"))
        let visibleIDs = windowElements(window).map(\.id).filter { $0 == "background-fold-group" || $0.hasPrefix("dispatch.task.") }
        #expect(visibleIDs.count == 3)
        #expect(Set(visibleIDs).count == visibleIDs.count)
        let promptOccurrences = mixedText.components(separatedBy: detailPromptText).count - 1
        let answerOccurrences = mixedText.components(separatedBy: detailAnswerText).count - 1
        #expect(promptOccurrences == 1)
        #expect(answerOccurrences == 1)

        #expect(groupElement.object.accessibilityActivate())
        try await Task.sleep(for: .milliseconds(350))
        window.layoutIfNeeded()
        groupElement = try #require(windowElements(window).first { $0.id == "background-fold-group" })
        #expect(groupElement.value == collapsedValue)
        #expect(childCards().isEmpty)
        #expect(!hasReportDetails())
        #expect(!visibleText().contains("Alpha task card"))
        #expect(!visibleText().contains("Beta task card"))
    }

    @Test func lateLeadingFeedCardKeepsOpenGroupWithUniqueStackRowIDs() throws {
        let first = event("plan-a", 1, .plan, [:])
        let second = event("task-b", 2, .task, [:])
        let late = event("task-x", 0, .task, [:])
        let entries = [entry(first), entry(second), entry(late)]
        let evidence = ChatLines.FeedEvidence(entries, enabled: true, pending: nil)
        let policy = try disclosurePolicy(.collapsed)
        func stackIDs(_ lines: [ChatLine]) -> [String] {
            ChatLines.stackRows(lines: lines, placed: (before: [:], rest: []),
                                undelivered: (before: [:], rest: [])).map(\.id)
        }
        var open: Set<String> = ["feed-group-" + first.id]
        let before = ChatLines.groupBackgroundActivity([ChatLine.feed(first), ChatLine.feed(second)],
                                                       enabled: true, open: open, timelinePolicy: policy,
                                                       timelineEntries: entries, feedEvidence: evidence)
        let beforeGroupID = try groupID(before)
        #expect(beforeGroupID == "feed-group-" + first.id)
        let beforeIDs = stackIDs(before)
        #expect(Set(beforeIDs) == Set(["feed-group-" + first.id, "feed-" + first.id, "feed-" + second.id]))
        #expect(beforeIDs.count == 3)
        #expect(Set(beforeIDs).count == beforeIDs.count)

        let after = ChatLines.groupBackgroundActivity([ChatLine.feed(late), ChatLine.feed(first), ChatLine.feed(second)],
                                                      enabled: true, open: open, timelinePolicy: policy,
                                                      timelineEntries: entries, feedEvidence: evidence)
        let afterIDs = stackIDs(after)
        let afterGroupID = try groupID(after)
        #expect(afterGroupID == "feed-group-" + late.id)
        #expect(Set(afterIDs) == Set(["feed-group-" + late.id, "feed-" + late.id, "feed-" + first.id, "feed-" + second.id]))
        #expect(afterIDs.count == 4)
        #expect(Set(afterIDs).count == afterIDs.count)

        let keys = ChatLines.groupDisclosureKeys(id: "feed-group-" + late.id, members: [.feed(late), .feed(first), .feed(second)])
        #expect(keys.contains("feed-group-" + first.id))
        open.subtract(keys)
        let collapsed = ChatLines.groupBackgroundActivity([ChatLine.feed(late), ChatLine.feed(first), ChatLine.feed(second)],
                                                          enabled: true, open: open, timelinePolicy: policy,
                                                          timelineEntries: entries, feedEvidence: evidence)
        let collapsedGroupID = try groupID(collapsed)
        #expect(collapsedGroupID == "feed-group-" + late.id)
        #expect(Set(stackIDs(collapsed)) == ["feed-group-" + late.id])
        #expect(Set(stackIDs(collapsed)).count == stackIDs(collapsed).count)
    }

    @Test func disclosureRegroupKeepsMembersStableAcrossTapAndNewAdjacentCards() throws {
        let expanded = try disclosurePolicy(.expanded)
        let collapsed = try disclosurePolicy(.collapsed)
        let member = event("plan-member", 1, .plan, [:])
        let adjacent = event("task-adjacent", 2, .task, [:])
        let groupEntries = [entry(member), entry(adjacent)]
        let groupEvidence = ChatLines.FeedEvidence(groupEntries, enabled: true, pending: nil)

        func existingGroup() -> ChatLine {
            let members: [BackgroundFoldMember] = [.feed(member)]
            return ChatLine.backgroundGroup(id: "existing-group", members: members, live: false,
                                            summary: BackgroundFoldSummary.make(members: members, live: false))
        }
        func child(_ item: FeedItem) -> ChatLine {
            var line = ChatLine.feed(item)
            line.inFoldedRound = true
            return line
        }
        func render(_ lines: [ChatLine], _ policy: UIPlacementTimelinePolicy,
                    open: Set<String> = [], entries: [TimelineEntryMeta]? = nil,
                    evidence: ChatLines.FeedEvidence? = nil) -> [ChatLine] {
            ChatLines.groupBackgroundActivity(lines, enabled: true, open: open, timelinePolicy: policy,
                                              timelineEntries: entries ?? groupEntries, feedEvidence: evidence ?? groupEvidence)
        }
        func groups(_ lines: [ChatLine]) -> [(id: String, members: [String], total: Int)] {
            lines.compactMap { line in
                guard case .backgroundGroup(let id, let members, _, let summary) = line.content else { return nil }
                let memberIDs: [String] = members.compactMap { member in
                    if case .feed(let item) = member { return item.id }
                    return nil
                }
                return (id, memberIDs, summary.total)
            }
        }
        func childCards(_ lines: [ChatLine]) -> [String] {
            lines.compactMap { line in
                guard line.inFoldedRound, case .feed(let item) = line.content else { return nil }
                return item.id
            }
        }
        func uniqueIDs(_ lines: [ChatLine]) -> Bool {
            let ids = lines.map(\.id)
            return Set(ids).count == ids.count
        }

        // Membership and header count do not depend on the disclosure default or on a tap. Opening only draws or
        // hides the same child rows, in either adjacency order.
        for policy in [expanded, collapsed] {
            for order in ["after", "before"] {
                let input = order == "after"
                    ? [existingGroup(), child(member), ChatLine.feed(adjacent)]
                    : [ChatLine.feed(adjacent), existingGroup(), child(member)]
                let expectedMembers = order == "after" ? [member.id, adjacent.id] : [adjacent.id, member.id]
                var open: Set<String> = []
                let initial = render(input, policy, open: open)
                let initialGroup = try #require(groups(initial).first, "\(order)")
                #expect(initialGroup.id == "existing-group", "\(order)")
                #expect(initialGroup.members == expectedMembers, "\(order)")
                #expect(initialGroup.total == expectedMembers.count, "\(order)")
                let initialOpen = ChatLines.disclosureOpen(initialGroup.id, open: open, openAll: false,
                                                           timelinePolicy: policy, phoneProcess: false)
                #expect(childCards(initial) == (initialOpen ? expectedMembers : []), "\(order)")
                #expect(uniqueIDs(initial), "\(order)")

                flip(&open, initialGroup.id)
                let afterTap = render(input, policy, open: open)
                let afterGroup = try #require(groups(afterTap).first, "\(order)")
                #expect(afterGroup.id == initialGroup.id, "\(order)")
                #expect(afterGroup.members == expectedMembers, "\(order)")
                #expect(afterGroup.total == expectedMembers.count, "\(order)")
                let afterOpen = ChatLines.disclosureOpen(initialGroup.id, open: open, openAll: false,
                                                         timelinePolicy: policy, phoneProcess: false)
                #expect(afterOpen == !initialOpen, "\(order)")
                #expect(childCards(afterTap) == (afterOpen ? expectedMembers : []), "\(order)")
                #expect(afterGroup.members.count == childCards(afterTap).count || !afterOpen, "\(order)")
                #expect(uniqueIDs(afterTap), "\(order)")

                flip(&open, initialGroup.id)
                let again = render(input, policy, open: open)
                #expect(groups(again).first?.members == expectedMembers, "\(order)")
                #expect(childCards(again) == (initialOpen ? expectedMembers : []), "\(order)")
                #expect(uniqueIDs(again), "\(order)")
            }
        }

        // A new dispatch group header has its own stable id, never the first child's feed-<id> row id.
        let fresh = render([ChatLine.feed(member), ChatLine.feed(adjacent)], expanded)
        let freshGroup = try #require(groups(fresh).first)
        #expect(freshGroup.id == "feed-group-" + member.id)
        #expect(freshGroup.members == [member.id, adjacent.id])
        #expect(childCards(fresh) == [member.id, adjacent.id])
        #expect(!fresh.contains { $0.id == freshGroup.id && $0.inFoldedRound })
        #expect(uniqueIDs(fresh))

        // An expanded group meets an adjacent unfinished/ineligible card: the card stays direct and no card is lost.
        let unfinished = event("plan-unfinished", 3, .plan, ["needs_user": .bool(true)])
        let unfinishedEntries = groupEntries + [entry(unfinished, classId: .activeTaskCard,
                                                  eligibility: .lockedOutside, lock: .failureOrAlert)]
        let unfinishedEvidence = ChatLines.FeedEvidence(unfinishedEntries, enabled: true, pending: nil)
        let withUnfinished = render([existingGroup(), child(member), ChatLine.feed(unfinished)], expanded,
                                    entries: unfinishedEntries, evidence: unfinishedEvidence)
        let unfinishedGroup = try #require(groups(withUnfinished).first)
        #expect(unfinishedGroup.members == [member.id])
        #expect(childCards(withUnfinished) == [member.id])
        #expect(feedIDs(withUnfinished).contains(unfinished.id))
        #expect(uniqueIDs(withUnfinished))

        // A same-day eligible card next to the open group joins it deterministically and both children draw.
        let sameDay = event("task-sameday", 4, .task, [:])
        let sameDayEntries = groupEntries + [entry(sameDay)]
        let sameDayEvidence = ChatLines.FeedEvidence(sameDayEntries, enabled: true, pending: nil)
        let withSameDay = render([existingGroup(), child(member), ChatLine.feed(sameDay)], expanded,
                                 entries: sameDayEntries, evidence: sameDayEvidence)
        let sameDayGroup = try #require(groups(withSameDay).first)
        #expect(sameDayGroup.id == "existing-group")
        #expect(sameDayGroup.members == [member.id, sameDay.id])
        #expect(sameDayGroup.total == 2)
        #expect(childCards(withSameDay) == [member.id, sameDay.id])
        #expect(uniqueIDs(withSameDay))

        // A day divider between them keeps the existing group intact and leaves the next day's card visible on its own
        // side of the divider (either direct or as the member of its own new group), never lost or merged across days.
        let divider = ChatLine.day(Date(timeIntervalSince1970: 1_700_000_000))
        let acrossDay = render([existingGroup(), child(member), divider, ChatLine.feed(sameDay)], expanded,
                               entries: sameDayEntries, evidence: sameDayEvidence)
        let acrossGroups = groups(acrossDay)
        let acrossGroup = try #require(acrossGroups.first)
        #expect(acrossGroup.id == "existing-group")
        #expect(acrossGroup.members == [member.id])
        #expect(acrossGroup.total == 1)
        #expect(acrossDay.contains { $0.id == divider.id })
        let acrossDayGroup = acrossGroups.first { $0.members.contains(sameDay.id) }
        if let acrossDayGroup {
            #expect(acrossDayGroup.members == [sameDay.id])
            #expect(acrossDayGroup.total == 1)
        } else {
            #expect(feedIDs(acrossDay).contains(sameDay.id))
        }
        #expect(childCards(acrossDay) == [member.id, sameDay.id])
        for group in acrossGroups {
            #expect(group.members.count == group.total)
        }
        #expect(acrossGroups.reduce(0) { $0 + $1.total } == childCards(acrossDay).count)
        #expect(uniqueIDs(acrossDay))
    }

    @Test func backgroundFoldSummaryCountsActualMemberTypes() throws {
        let forward = event("forward", 1, .routed,
                            ["from": .string("assistant"), "todo_forward_status": .string("forwarded"),
                             "text": .string("Forwarded update")])
        let routed = event("routed", 2, .routed,
                           ["from": .string("assistant"), "text": .string("Routed update")])
        let plan = event("plan", 3, .plan, [:])
        let task = event("task", 4, .task, [:])
        let entries = [entry(forward, classId: .inboxAutoForward), entry(routed), entry(plan), entry(task)]
        let evidence = ChatLines.FeedEvidence(entries, enabled: true, pending: nil)
        let lines = ChatLines.groupBackgroundActivity([forward, routed, plan, task].map(ChatLine.feed),
                                                      enabled: true, timelineEntries: entries,
                                                      feedEvidence: evidence)
        let group = try #require(lines.first { if case .backgroundGroup = $0.content { true } else { false } })
        guard case .backgroundGroup(_, let members, _, let summary) = group.content else {
            Issue.record("Expected a mixed background group")
            return
        }
        #expect(members.count == 4)
        #expect(summary.total == 4)
        #expect(summary.parts == [
            .init(category: .notice, count: 2),
            .init(category: .autoForward, count: 1),
            .init(category: .autoRouted, count: 1),
        ])

        var round = ChatLine.supervision(id: "round", lines: [], live: false)
        round.backgroundCategory = .conversation
        var server = Item(id: "fold", seq: 5, role: "assistant", kind: .text, text: "")
        server.fold = Fold(items: 3, tools: 0, thoughts: 0, until: nil, throughSeq: 5, throughID: "fold",
                           scope: "background", rounds: 3,
                           categories: [FoldCategoryCount(kind: "patrol", count: 2),
                                        FoldCategoryCount(kind: "scheduled_task", count: 1)])
        let direct = BackgroundFoldSummary.make(
            members: [.round(round), .serverFold(server), .feed(forward), .feed(routed), .feed(plan), .feed(task)],
            live: false)
        #expect(direct.total == 8)
        #expect(direct.parts == [
            .init(category: .conversation, count: 1),
            .init(category: .patrol, count: 2),
            .init(category: .scheduledTask, count: 1),
            .init(category: .notice, count: 2),
            .init(category: .autoForward, count: 1),
            .init(category: .autoRouted, count: 1),
        ])
    }
}

@MainActor
private struct BackgroundDisclosureHarness: View {
    var id: String
    var policy: UIPlacementTimelinePolicy
    @State private var open: Set<String> = []

    var body: some View {
        let isOpen = ChatLines.disclosureOpen(id, open: open, openAll: false,
                                              timelinePolicy: policy, phoneProcess: false)
        BackgroundFoldGroupRow(summary: "2 items", live: false, open: isOpen, toggle: {
            if open.contains(id) { open.remove(id) } else { open.insert(id) }
        }, onOpen: {})
    }
}

/// Fixed-seed state-machine properties and real production-policy mutants for the main-chat dispatch timeline
/// (REVIEW.md:56-61): terminal hand-off badges and closed wording, monotonic day dividers, and settled dispatch
/// folding. Each mutant substitutes a policy value into the real production function and must be caught by the
/// independent oracle.
@MainActor
struct ChatDispatchTimelinePropertyTests {
    private struct SeededGenerator {
        private var state: UInt64

        init(seed: UInt64) {
            state = seed == 0 ? 0x9E37_79B9_7F4A_7C15 : seed
        }

        mutating func next() -> UInt64 {
            state &+= 0x9E37_79B9_7F4A_7C15
            var value = state
            value = (value ^ (value >> 30)) &* 0xBF58_476D_1CE4_E5B9
            value = (value ^ (value >> 27)) &* 0x94D0_49BB_1331_11EB
            return value ^ (value >> 31)
        }

        mutating func int(_ upper: Int) -> Int {
            Int(next() % UInt64(upper))
        }

        mutating func bool() -> Bool {
            next() & 1 == 0
        }
    }

    private enum ClosedTodoCase: CaseIterable {
        case plainDone, cancelledDone, failedStartError, failedStartView, open
    }

    private enum MetaVariant: CaseIterable, Equatable {
        case settledMovable, settledLocked, activeLocked, missing, wrongClass, wrongSource, conflict
    }

    private enum BodyVariant: CaseIterable, Equatable {
        case clean, doneState, stillRunning, needsUser, ownerAction, ownerQuoted, ownerSubscribed,
             ownerReferenced, ownerReference, stateWorking, failedState, interruptedState, pendingCard,
             receiptError, interruptedFlag

        var fields: [String: JSONValue] {
            switch self {
            case .clean: return [:]
            case .doneState: return ["state": .string("done")]
            case .stillRunning: return ["still_running": .bool(true)]
            case .needsUser: return ["needs_user": .bool(true)]
            case .ownerAction: return ["owner_action": .bool(true)]
            case .ownerQuoted: return ["owner_quoted": .bool(true)]
            case .ownerSubscribed: return ["owner_subscribed": .bool(true)]
            case .ownerReferenced: return ["owner_referenced": .bool(true)]
            case .ownerReference: return ["owner_reference": .string("owner")]
            case .stateWorking: return ["state": .string("working")]
            case .failedState: return ["state": .string("failed")]
            case .interruptedState: return ["state": .string("interrupted")]
            case .pendingCard: return ["card": .object([:])]
            case .receiptError: return ["error": .string("boom")]
            case .interruptedFlag: return ["interrupted": .bool(true)]
            }
        }

        var safe: Bool {
            self == .clean || self == .doneState
        }
    }

    private func oracleShowsWakeBadge(_ meta: DispatchHandoffCard.Meta) -> Bool {
        switch meta {
        case .covered, .waitingPrerequisites, .closedEarly, .closed, .gone, .failed:
            return false
        case .agent(_, let state, let limit, let autoResumes):
            if limit { return autoResumes }
            switch state {
            case .needsYou, .working, .waiting, .notStarted: return true
            case .unread, .followup, .done, .failed: return false
            }
        case .interrupted:
            return false
        case .starting, .placementWait:
            return true
        }
    }

    private func oracleNeverStartedEvidence(_ kind: ClosedTodoCase) -> Bool {
        switch kind {
        case .failedStartError, .failedStartView: return true
        case .plainDone, .cancelledDone, .open: return false
        }
    }

    private func oracleClosedMeta(_ kind: ClosedTodoCase) -> DispatchHandoffCard.Meta {
        switch kind {
        case .plainDone, .cancelledDone: return .closed
        case .failedStartError, .failedStartView: return .closedEarly
        case .open: return .starting
        }
    }

    private func makeTodo(_ kind: ClosedTodoCase, at: Date) -> (TodoItem, TodoSummary?) {
        switch kind {
        case .plainDone:
            return (TodoItem(id: "t", title: "T", doneAt: at), nil)
        case .cancelledDone:
            return (TodoItem(id: "t", title: "T", doneAt: at, cancelledAt: at), nil)
        case .failedStartError:
            return (TodoItem(id: "t", title: "T", doneAt: at, startError: "offline"), nil)
        case .failedStartView:
            return (TodoItem(id: "t", title: "T", doneAt: at),
                    TodoSummary(phase: .working, section: .working, reason: .failedStart))
        case .open:
            return (TodoItem(id: "t", title: "T"), nil)
        }
    }

    private func makeEntries(_ variant: MetaVariant, item: FeedItem) -> [TimelineEntryMeta] {
        let target = TimelineItemID(item.id)
        func meta(_ suffix: String, _ classId: TimelineEntryClass, _ eligibility: TimelineEligibility,
                  _ lock: TimelineLockReason? = nil, source: TimelineSourceKind = .feed,
                  itemId: TimelineItemID? = target) -> TimelineEntryMeta {
            let anchor: TimelineAnchor
            if let itemId {
                anchor = TimelineAnchor(sourceKind: source, itemId: itemId)
            } else {
                anchor = TimelineAnchor(sourceKind: .transcript, seq: 1, throughSeq: 1)
            }
            return TimelineEntryMeta(id: TimelineEntryID("meta:" + item.id + ":" + suffix),
                                     classId: classId, eligibility: eligibility, lockReason: lock, anchor: anchor)
        }
        switch variant {
        case .settledMovable:
            return [meta("a", .settledDispatch, .movable)]
        case .settledLocked:
            return [meta("a", .settledDispatch, .lockedOutside, .pending)]
        case .activeLocked:
            return [meta("a", .activeTaskCard, .lockedOutside, .failureOrAlert)]
        case .missing:
            return []
        case .wrongClass:
            return [meta("a", .protected, .lockedOutside, .ownerContent)]
        case .wrongSource:
            return [meta("a", .settledDispatch, .movable, source: .transcript, itemId: nil)]
        case .conflict:
            return [meta("a", .settledDispatch, .movable),
                    meta("b", .activeTaskCard, .lockedOutside, .failureOrAlert)]
        }
    }

    private func foldOutcome(_ cards: [FeedItem], entries: [TimelineEntryMeta],
                             policy: UIPlacementTimelinePolicy?,
                             feedEvidence: ChatLines.FeedEvidence?) -> (direct: Set<String>, grouped: Set<String>) {
        let lines = ChatLines.groupBackgroundActivity(cards.map(ChatLine.feed), enabled: true,
                                                      timelinePolicy: policy, timelineEntries: entries,
                                                      feedEvidence: feedEvidence)
        var direct: Set<String> = []
        var grouped: Set<String> = []
        for line in lines {
            switch line.content {
            case .feed(let item) where !line.inFoldedRound:
                direct.insert(item.id)
            case .backgroundGroup(_, let members, _, _):
                for member in members {
                    if case .feed(let item) = member { grouped.insert(item.id) }
                }
            default:
                break
            }
        }
        return (direct, grouped)
    }

    private func differs(_ outcome: (direct: Set<String>, grouped: Set<String>),
                         expectedDirect: Set<String>, expectedGrouped: Set<String>) -> Bool {
        outcome.direct != expectedDirect || outcome.grouped != expectedGrouped
    }

    @Test func fixedSeedWakeBadgePolicyMatchesOracleAndCatchesTerminalMutant() throws {
        var rng = SeededGenerator(seed: 0xC0FF_EE20_2612_29)
        let mutant = DispatchHandoffCard.Policy(hidesTerminalWakeBadge: false)
        let at = Date(timeIntervalSince1970: 1_700_000_000)
        let entry = DispatchedTasks.Entry(id: "plan:p:0", todoID: "task", title: "Generate the report",
                                          wake: "active", machineID: "box", sessionID: "s1")
        let open = TodoItem(id: "task", title: "Generate the report")
        let done = TodoItem(id: "task", title: "Generate the report", doneAt: at)
        let failed = TodoItem(id: "task", title: "Generate the report", doneAt: at, startError: "offline")
        func session(_ state: String, status: String = "idle", extra: String = "") throws -> Session {
            let json = #"{"machine_id":"box","session_id":"s1","title":"Agent","cwd":"/code","status":"\#(status)","state":"\#(state)"\#(extra)}"#
            return try JSON.decoder.decode(Session.self, from: Data(json.utf8))
        }
        struct Phase {
            var name: String
            var todo: TodoItem
            var session: Session?
            var expectedState: TaskState?
            var limit: Bool
            var autoResumes: Bool
            var closedBeforeStarted: Bool?
            var badge: Bool
        }
        let running = Phase(name: "running", todo: open, session: try session("working", status: "working"),
                            expectedState: .working, limit: false, autoResumes: false,
                            closedBeforeStarted: nil, badge: true)
        let needsConfirmation = Phase(name: "needsConfirmation", todo: open,
                                      session: try session("needs_you", status: "blocked"),
                                      expectedState: .needsYou, limit: false, autoResumes: false,
                                      closedBeforeStarted: nil, badge: true)
        let branches: [Phase] = [
            Phase(name: "unreadFinished", todo: open, session: try session("unread", status: "done"),
                  expectedState: .unread, limit: false, autoResumes: false,
                  closedBeforeStarted: nil, badge: false),
            Phase(name: "doneFinished", todo: done, session: try session("idle"),
                  expectedState: .done, limit: false, autoResumes: false,
                  closedBeforeStarted: nil, badge: false),
            Phase(name: "usageLimitAutoResume", todo: open,
                  session: try session("idle", extra: #","turn_error":"You've hit your usage limit.","turn_error_kind":"usage_limit","turn_error_resumes":true"#),
                  expectedState: .followup, limit: true, autoResumes: true,
                  closedBeforeStarted: nil, badge: true),
            Phase(name: "usageLimitStopped", todo: open,
                  session: try session("idle", extra: #","turn_error":"You've hit your usage limit.","turn_error_kind":"usage_limit""#),
                  expectedState: .followup, limit: true, autoResumes: false,
                  closedBeforeStarted: nil, badge: false),
            Phase(name: "closed", todo: done, session: nil, expectedState: nil, limit: false,
                  autoResumes: false, closedBeforeStarted: false, badge: false),
            Phase(name: "closedEarly", todo: failed, session: nil, expectedState: nil, limit: false,
                  autoResumes: false, closedBeforeStarted: true, badge: false),
        ]
        var checked = 0
        var mutantCaught = 0
        for trial in 0..<120 {
            let branch = branches[rng.int(branches.count)]
            let phases = [running, needsConfirmation, branch]
            for phase in phases {
                let meta: DispatchHandoffCard.Meta
                if let session = phase.session {
                    meta = DispatchHandoffCard.agentMeta(todo: phase.todo, session: session)
                    guard case .agent(_, let state, let limit, let autoResumes) = meta else {
                        Issue.record("Expected an Agent card for \(phase.name) on trial \(trial)"); continue
                    }
                    #expect(state == phase.expectedState)
                    #expect(limit == phase.limit)
                    #expect(autoResumes == phase.autoResumes)
                } else {
                    meta = DispatchHandoffCard.resolveUnstartedMeta(
                        entry: entry, todo: phase.todo, view: nil, superseded: nil, startFailureCard: nil,
                        fallbackFailure: nil, sync: .init(loaded: true),
                        closedBeforeAgentStarted: phase.closedBeforeStarted)
                    let expected: DispatchHandoffCard.Meta = phase.closedBeforeStarted == true ? .closedEarly : .closed
                    #expect(meta == expected)
                }
                let expected = phase.badge
                #expect(oracleShowsWakeBadge(meta) == expected)
                #expect(DispatchHandoffCardBody.showsWakeBadge(for: meta) == expected)
                if DispatchHandoffCardBody.showsWakeBadge(for: meta, policy: mutant) != expected {
                    mutantCaught += 1
                }
                checked += 1
            }
        }

        let terminalMetas: [DispatchHandoffCard.Meta] = [
            .closed, .closedEarly, .gone, .failed("Didn't start"),
            .agent(at: nil, state: .unread, limit: false, autoResumes: false),
            .agent(at: nil, state: .followup, limit: false, autoResumes: false),
            .agent(at: nil, state: .done, limit: false, autoResumes: false),
            .agent(at: nil, state: .failed, limit: true, autoResumes: false),
            .interrupted(at: nil, reason: "Overloaded"),
        ]
        for meta in terminalMetas {
            let expected = oracleShowsWakeBadge(meta)
            #expect(DispatchHandoffCardBody.showsWakeBadge(for: meta) == expected)
            if DispatchHandoffCardBody.showsWakeBadge(for: meta, policy: mutant) != expected {
                mutantCaught += 1
            }
            checked += 1
        }

        #expect(checked > 0)
        #expect(mutantCaught > 0)
    }

    @Test func fixedSeedClosedMetaMatchesOracleAndCatchesNoEvidenceMutant() {
        var rng = SeededGenerator(seed: 0x5EED_2026_1229)
        let entry = DispatchedTasks.Entry(id: "plan:p:0", todoID: "t", title: "T")
        let mutantPolicy = DispatchHandoffCard.Policy(requiresNeverStartedEvidenceForClosedEarly: false)
        let at = Date(timeIntervalSince1970: 1_700_000_000)
        var checked = 0
        var mutantCaught = 0

        for _ in 0..<300 {
            let kind = ClosedTodoCase.allCases[rng.int(ClosedTodoCase.allCases.count)]
            let (todo, view) = makeTodo(kind, at: at)
            let evidence = DispatchHandoffCard.closedBeforeAgentStarted(todo: todo, view: view)
            #expect(evidence == oracleNeverStartedEvidence(kind))
            let expected = oracleClosedMeta(kind)
            let production = DispatchHandoffCard.resolveUnstartedMeta(
                entry: entry, todo: todo, view: view, superseded: nil, startFailureCard: nil,
                fallbackFailure: nil, sync: .init(loaded: true), closedBeforeAgentStarted: evidence
            )
            #expect(production == expected)
            let mutated = DispatchHandoffCard.resolveUnstartedMeta(
                entry: entry, todo: todo, view: view, superseded: nil, startFailureCard: nil,
                fallbackFailure: nil, sync: .init(loaded: true), closedBeforeAgentStarted: evidence,
                policy: mutantPolicy
            )
            if mutated != expected {
                mutantCaught += 1
            }
            checked += 1
        }

        for kind in ClosedTodoCase.allCases {
            let (todo, view) = makeTodo(kind, at: at)
            let evidence = DispatchHandoffCard.closedBeforeAgentStarted(todo: todo, view: view)
            let expected = oracleClosedMeta(kind)
            let mutated = DispatchHandoffCard.resolveUnstartedMeta(
                entry: entry, todo: todo, view: view, superseded: nil, startFailureCard: nil,
                fallbackFailure: nil, sync: .init(loaded: true), closedBeforeAgentStarted: evidence,
                policy: mutantPolicy
            )
            if mutated != expected { mutantCaught += 1 }
            checked += 1
        }

        #expect(checked > 0)
        #expect(mutantCaught > 0)
    }

    @Test func fixedSeedDaySectionsMoveForwardAndCatchRewindMutant() throws {
        var rng = SeededGenerator(seed: 0xDA7E_2026_1229)
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = TimeZone(secondsFromGMT: 0)!
        let base = try #require(calendar.date(from: DateComponents(year: 2026, month: 12, day: 29, hour: 12)))
        var checked = 0
        var mutantCaught = 0

        func dayLines(_ lines: [ChatLine]) -> [Date] {
            lines.compactMap { if case .day(let day) = $0.content { return day } else { return nil } }
        }
        func feedIDs(_ lines: [ChatLine]) -> [String] {
            lines.compactMap { if case .feed(let item) = $0.content { return item.id } else { return nil } }
        }

        for seq in 0..<250 {
            let count = 3 + rng.int(8)
            var cards: [(id: String, at: Date)] = []
            for index in 0..<count {
                let offsetDays: Int
                if seq % 5 == 0 && index == 0 {
                    offsetDays = 0
                } else if seq % 5 == 0 && index == 1 {
                    offsetDays = -1
                } else {
                    offsetDays = rng.int(4) - 2
                }
                let hour = rng.int(24)
                let minute = rng.int(60)
                let at = try #require(calendar.date(byAdding: .day, value: offsetDays, to: base))
                    .addingTimeInterval(TimeInterval(hour * 3600 + minute * 60))
                cards.append(("day-\(seq)-\(index)", at))
            }
            let lines = cards.map { card in
                ChatLine.feed(FeedItem(id: card.id, conversation: "sample", at: card.at,
                                       kind: .plan, ref: "sample-task", body: nil))
            }
            var expectedDays: [Date] = []
            var lastDay: Date?
            for card in cards {
                let day = calendar.startOfDay(for: card.at)
                if lastDay == nil || day > lastDay! {
                    expectedDays.append(day)
                    lastDay = day
                }
            }
            let production = ChatLines.daySections(lines, calendar: calendar)
            #expect(dayLines(production) == expectedDays)
            #expect(feedIDs(production) == cards.map(\.id))
            let ascending = zip(dayLines(production), dayLines(production).dropFirst())
                .allSatisfy { $0 < $1 }
            #expect(ascending)

            let chronologicalCards = cards.sorted { $0.at < $1.at }
            let chronologicalLines = chronologicalCards.map { card in
                ChatLine.feed(FeedItem(id: card.id, conversation: "sample", at: card.at,
                                       kind: .task, ref: "sample-task", body: nil))
            }
            var chronologicalDays: [Date] = []
            for card in chronologicalCards {
                let day = calendar.startOfDay(for: card.at)
                if chronologicalDays.last != day { chronologicalDays.append(day) }
            }
            #expect(dayLines(ChatLines.daySections(chronologicalLines, calendar: calendar)) == chronologicalDays)

            let mutant = ChatLines.daySections(lines, calendar: calendar, startsNewDay: { $0 != $1 })
            if dayLines(mutant) != expectedDays {
                mutantCaught += 1
            }
            checked += 1
        }

        // Upward pagination scans the whole loaded list from the head after prepending an older page.
        let older = base.addingTimeInterval(-2 * 86_400)
        let yesterday = base.addingTimeInterval(-86_400)
        let existing = [yesterday, base].map { at in
            ChatLine.feed(FeedItem(id: "paged-\(Int(at.timeIntervalSince1970))", conversation: "sample",
                                   at: at, kind: .task, ref: "sample-task", body: nil))
        }
        let olderLine = ChatLine.feed(FeedItem(id: "paged-older", conversation: "sample", at: older,
                                               kind: .plan, ref: "sample-task", body: nil))
        let paged = ChatLines.daySections([olderLine] + existing, calendar: calendar)
        #expect(dayLines(paged) == [calendar.startOfDay(for: older), calendar.startOfDay(for: yesterday),
                                    calendar.startOfDay(for: base)])

        #expect(checked > 0)
        #expect(mutantCaught > 0)
    }

    @Test func fixedSeedSettledDispatchFoldingMatchesOracleAndCatchesMutants() throws {
        var rng = SeededGenerator(seed: 0xF01D_2026_1229)
        let base = Date(timeIntervalSince1970: 1_700_000_000)
        let insideBucket = UIPlacementTimelineBucket(
            scope: UIPlacementScope("ios:compact"),
            entries: [UIPlacementTimelineEntry(classId: .settledDispatch, position: .inside)],
            initialDisclosure: .collapsed, grouping: .adjacent, style: .compact)
        let outsideBucket = UIPlacementTimelineBucket(
            scope: UIPlacementScope("ios:compact"),
            entries: [UIPlacementTimelineEntry(classId: .settledDispatch, position: .outside)],
            initialDisclosure: .collapsed, grouping: .adjacent, style: .compact)
        let insidePolicy = try #require(UIPlacementTimelinePolicy.resolve(bucket: insideBucket))
        let outsidePolicy = try #require(UIPlacementTimelinePolicy.resolve(bucket: outsideBucket))

        let baseMatches: @Sendable (FeedItem.Kind, TimelineEntryClass) -> Bool = { kind, classId in
            switch (kind, classId) {
            case (.routed, .settledDispatch), (.routed, .inboxAutoForward), (.task, .settledDispatch),
                 (.plan, .settledDispatch), (.answered, .answeredReceipt):
                true
            default:
                false
            }
        }
        let missingPlanRule = ChatLines.FeedEvidence.Rule(
            matchesKind: { kind, classId in
                if kind == .plan, classId == .settledDispatch { return false }
                return baseMatches(kind, classId)
            },
            requiresSettledDispatchEvidence: true,
            checksBodySafety: true
        )
        let unsafeBodyRule = ChatLines.FeedEvidence.Rule(
            matchesKind: baseMatches,
            requiresSettledDispatchEvidence: true,
            checksBodySafety: false
        )
        let oldHubRule = ChatLines.FeedEvidence.Rule(
            matchesKind: baseMatches,
            requiresSettledDispatchEvidence: false,
            checksBodySafety: true
        )

        let unsafeBodies = BodyVariant.allCases.filter { !$0.safe }
        let safeBodies = BodyVariant.allCases.filter(\.safe)
        let lockedVariants: [MetaVariant] = [.settledLocked, .activeLocked, .wrongClass, .wrongSource, .conflict]
        var checked = 0
        var missingPlanCaught = 0
        var unsafeBodyCaught = 0
        var oldHubMutantCaught = 0

        for seq in 0..<120 {
            let policy: UIPlacementTimelinePolicy?
            let policyAllowsSettled: Bool
            switch seq % 3 {
            case 0:
                policy = nil
                policyAllowsSettled = true
            case 1:
                policy = insidePolicy
                policyAllowsSettled = true
            default:
                policy = outsidePolicy
                policyAllowsSettled = false
            }
            let kind: FeedItem.Kind = rng.bool() ? .plan : .task
            let lockedVariant = lockedVariants[rng.int(lockedVariants.count)]
            let unsafeBody = unsafeBodies[rng.int(unsafeBodies.count)]
            let safeBody = safeBodies[rng.int(safeBodies.count)]

            // One card, one identity: the same receipt moves from no evidence to locked evidence, then to
            // movable settled metadata while its body is still unsettled, and finally to a settled body.
            var card = FeedItem(id: "card-\(seq)", conversation: "sample",
                                at: base.addingTimeInterval(Double(seq)), kind: kind, ref: "sample-task",
                                body: .object(BodyVariant.clean.fields))
            func check(_ entries: [TimelineEntryMeta], foldable: Bool, _ phase: String) {
                let outcome = foldOutcome([card], entries: entries, policy: policy, feedEvidence: nil)
                let expectedDirect: Set<String> = foldable ? [] : [card.id]
                let expectedGrouped: Set<String> = foldable ? [card.id] : []
                #expect(!differs(outcome, expectedDirect: expectedDirect, expectedGrouped: expectedGrouped),
                        "card \(seq) phase \(phase)")
            }

            // Phase 1: an old hub without evidence must leave the card directly visible.
            let missingEntries: [TimelineEntryMeta] = []
            check(missingEntries, foldable: false, "missing evidence")
            let oldHubEvidence = ChatLines.FeedEvidence([], enabled: true, pending: nil, rule: oldHubRule)
            let oldHubOutcome = foldOutcome([card], entries: missingEntries, policy: policy,
                                            feedEvidence: oldHubEvidence)
            if differs(oldHubOutcome, expectedDirect: [card.id], expectedGrouped: []) {
                oldHubMutantCaught += 1
            }

            // Phase 2: locked evidence still keeps the card directly visible.
            let lockedEntries = makeEntries(lockedVariant, item: card)
            check(lockedEntries, foldable: false, "locked evidence")

            // Phase 3: movable settled metadata is not enough while the body still says it is running or unsafe.
            card.body = .object(unsafeBody.fields)
            let movableEntries = makeEntries(.settledMovable, item: card)
            check(movableEntries, foldable: false, "unsettled body")
            let unsafeEvidence = ChatLines.FeedEvidence(movableEntries, enabled: true, pending: nil,
                                                        rule: unsafeBodyRule)
            let unsafeOutcome = foldOutcome([card], entries: movableEntries, policy: policy,
                                            feedEvidence: unsafeEvidence)
            if differs(unsafeOutcome, expectedDirect: [card.id], expectedGrouped: []) {
                unsafeBodyCaught += 1
            }

            // Phase 4: the same card settles; it folds only when the layout allows settled dispatch inside.
            card.body = .object(safeBody.fields)
            let finalFoldable = policyAllowsSettled
            check(movableEntries, foldable: finalFoldable, "settled body")
            let missingPlanEvidence = ChatLines.FeedEvidence(movableEntries, enabled: true, pending: nil,
                                                             rule: missingPlanRule)
            let missingPlanOutcome = foldOutcome([card], entries: movableEntries, policy: policy,
                                                 feedEvidence: missingPlanEvidence)
            let expectedDirect: Set<String> = finalFoldable ? [] : [card.id]
            let expectedGrouped: Set<String> = finalFoldable ? [card.id] : []
            if differs(missingPlanOutcome, expectedDirect: expectedDirect, expectedGrouped: expectedGrouped) {
                missingPlanCaught += 1
            }
            checked += 1
        }

        #expect(checked > 0)
        #expect(missingPlanCaught > 0)
        #expect(unsafeBodyCaught > 0)
        #expect(oldHubMutantCaught > 0)
    }
}
