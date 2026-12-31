import Foundation
import Observation
import PersonaWire
import SwiftUI
import Testing
import UIKit
@testable import Persona

/// The chat's main-thread hot paths while it scrolls, switches and takes typing: the reply usage map compared by
/// revision, the work line's cached words, the leader set and configured flags the fold policy looks up, projected
/// lines kept across chat pages, and composer work that no longer repeats per keystroke.
@MainActor
struct ChatHotPathTests {
    // MARK: Fixtures

    private func usageView(_ label: String, lines: [String] = ["Request details", "Tokens: 12 total"]) -> ReplyUsageView {
        ReplyUsageView(label: label,
                       detail: ReplyUsageDetail(value: "$0.12", estimate: false, shares: [], tokens: nil, duration: nil,
                                                model: nil, lowCache: false),
                       lines: lines, actionLabel: "Request details")
    }

    private func textItem(_ seq: Int, role: String = "assistant", text: String = "Synthetic reply") -> Item {
        Item(id: "\(seq)#0", seq: seq, ts: Date(timeIntervalSince1970: TimeInterval(1_700_000_000 + seq)),
             role: role, kind: .text, text: text,
             toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil)
    }

    private func makeModel(_ name: String) -> AppModel {
        AppModel(stateFolder: FileManager.default.temporaryDirectory.appending(path: "\(name)-\(UUID().uuidString)"))
    }

    private func assistantState(leaders: [String], duplicateSide: Bool = false) throws -> APIClient.AssistantState {
        let leaderList = leaders.map { "\"\($0)\"" }.joined(separator: ",")
        let duplicate = duplicateSide
            ? #",{"machine_id":"box","session_id":"side","title":"Side again","cwd":"/a","status":"idle","state":"idle","assistant":false,"launcher":"claude"}"#
            : ""
        let json = """
        {"machine_id":"box","launcher":"claude","cwd":"/a","main":"main","leaders":[\(leaderList)],
         "conversations":[
           {"machine_id":"box","session_id":"main","title":"Main","cwd":"/a","status":"idle","state":"idle","assistant":true,"launcher":"claude"},
           {"machine_id":"box","session_id":"lead","title":"Lead","cwd":"/a","status":"idle","state":"idle","assistant":true,"launcher":"claude"},
           {"machine_id":"box","session_id":"side","title":"Side","cwd":"/a","status":"idle","state":"idle","assistant":true,"launcher":"claude"}\(duplicate)
         ]}
        """
        return try JSON.decoder.decode(APIClient.AssistantState.self, from: Data(json.utf8))
    }

    // MARK: Reply usage: compared by revision

    @Test func replyUsageMapKeepsItsRevisionWhenTheViewsAreTheSame() {
        var map = ReplyUsageMap()
        #expect(map.isEmpty)
        #expect(map == ReplyUsageMap(), "two empty maps are the same map")

        let first = map.publish(["a#0": usageView("Worth $0.12")])
        #expect(first)
        let published = map
        #expect(published != ReplyUsageMap())
        #expect(map["a#0"]?.label == "Worth $0.12")
        #expect(map["missing"] == nil)

        // The loader computing the same views again (every catalog answer, every new item) leaves the map as it was,
        // so the rows reading it see no change.
        let repeated = map.publish(["a#0": usageView("Worth $0.12")])
        #expect(!repeated)
        #expect(map == published)
        #expect(map.revision == published.revision)
    }

    @Test func replyUsageMapTakesANewRevisionForNewViews() {
        var map = ReplyUsageMap(["a#0": usageView("Worth $0.12")])
        let before = map
        let changed = map.publish(["a#0": usageView("Worth $0.12", lines: ["Request details", "Tokens: 99 total"])])
        #expect(changed)
        #expect(map != before)
        #expect(map.revision != before.revision)

        // Two loaders' maps never pass for each other, even with the same views: their revisions differ.
        let other = ReplyUsageMap(map.views)
        #expect(other != map)

        // Emptied, it is the environment's default again.
        let emptied = map.publish([:])
        #expect(emptied)
        #expect(map == ReplyUsageMap())
    }

    @Test func replyUsageMapEqualityDoesNotCompareTheViews() {
        // Equality is a revision check: a large map compares in constant time.
        let many = Dictionary(uniqueKeysWithValues: (0..<500).map { ("\($0)#0", usageView("Worth $\($0)")) })
        let map = ReplyUsageMap(many)
        let copy = map
        #expect(copy == map)
        #expect(copy.views.count == 500)
    }

    // MARK: Work line words

    @Test func workSummaryCachesItsWordsByTally() {
        // A tally no other test uses, so the cache check is about this one.
        let tally = WorkSummary.Tally(calls: 7_919, thoughts: 3, notices: 0, texts: 2, minimal: false, beautiful: false)
        let first = WorkSummary(tally: tally)
        #expect(WorkSummary.hasCachedWords(for: tally))
        let again = WorkSummary(tally: tally)
        #expect(first == again)
        #expect(first.full == again.full)
        #expect(first.short == again.short)
        #expect(first.steps == 7_924)
        #expect(!first.full.isEmpty)
    }

    @Test func workSummaryFromItemsMatchesItsTallyAndComparesByCounts() {
        let two = [WorkItem.text(textItem(1)), .text(textItem(2))]
        let three = two + [.text(textItem(3))]
        let a = WorkSummary(two)
        let b = WorkSummary(two)
        #expect(a == b)
        #expect(a.steps == 2)
        #expect(a.tally.texts == 2)
        #expect(a != WorkSummary(three))

        // A minimal line counts its steps and makes no words.
        let minimal = WorkSummary(three, minimal: true)
        #expect(minimal.steps == 3)
        #expect(minimal.full.isEmpty && minimal.short.isEmpty)
        #expect(minimal != WorkSummary(three))
    }

    @Test func workLinesWithTheSameStepsAreEqualWithoutRebuildingTheirWords() {
        let items = [WorkItem.text(textItem(1)), .text(textItem(2))]
        let one = WorkLine(items: items, live: false, start: nil, end: nil, open: false, openTerminal: nil) {}
        let two = WorkLine(items: items, live: false, start: nil, end: nil, open: false, openTerminal: nil) {}
        #expect(one == two)
        let more = WorkLine(items: items + [.text(textItem(3))], live: false, start: nil, end: nil, open: false,
                            openTerminal: nil) {}
        #expect(one != more)
    }

    // MARK: Fold policy lookups

    @Test func configuredConversationFlagsAreIndexedOnceWithTheFirstEntryWinning() throws {
        let store = AssistantDomainStore()
        store.assistantConfig = try assistantState(leaders: ["lead"], duplicateSide: true)
        #expect(store.configuredConversationAssistant["main"] == true)
        #expect(store.configuredConversationAssistant["lead"] == true)
        // The list names "side" twice: the first entry wins, as the scan it replaces did.
        #expect(store.configuredConversationAssistant["side"] == true)
        #expect(store.configuredConversationAssistant["unknown"] == nil)

        store.assistantConfig = nil
        #expect(store.configuredConversationAssistant.isEmpty)
    }

    @Test func leaderSetIsBuiltOnceUntilTheLeadersChange() throws {
        let store = AssistantDomainStore()
        store.assistantConfig = try assistantState(leaders: ["lead"])
        let scope = "scope-\(UUID().uuidString)"
        let builds = store.leaderSetBuildsForTests
        for _ in 0..<200 {
            #expect(store.leaderSet(in: scope) == ["lead"])
        }
        #expect(store.leaderSetBuildsForTests == builds + 1, "every frame after the first reads the kept set")

        store.assistantConfig = try assistantState(leaders: ["lead", "lead-2"])
        #expect(store.leaderSet(in: scope) == ["lead", "lead-2"])
        #expect(store.leaderSetBuildsForTests == builds + 2)
        #expect(store.leaderSet(in: scope) == Set(store.assistantLeaders(in: scope)))
    }

    @Test func backgroundFoldConversationLooksUpWithoutRebuilding() throws {
        let model = makeModel("fold-lookup")
        model.assistantSettingsSaved(try assistantState(leaders: ["lead"]))
        let main = SessionKey(machineID: "box", sessionID: "main")
        let lead = SessionKey(machineID: "box", sessionID: "lead")
        let side = SessionKey(machineID: "box", sessionID: "side")
        let builds = model.assistantDomain.leaderSetBuildsForTests
        for _ in 0..<100 {
            #expect(model.isBackgroundFoldConversation(main))
            #expect(model.isBackgroundFoldConversation(lead))
            #expect(!model.isBackgroundFoldConversation(side))
        }
        #expect(model.assistantDomain.leaderSetBuildsForTests <= builds + 1)
    }

    // MARK: Projected lines across chat pages

    private func linesKey(_ store: ChatStore, live: String? = nil) -> ChatScratch.LinesKey {
        ChatScratch.LinesKey(transcript: ChatScratch.Transcript(store, frozenCut: nil), live: live, open: [], runs: [],
                             frozen: nil,
                             branchStamp: ChatScratch.BranchStamp(selectedBranchID: nil, optimisticCutItemID: nil,
                                                                  viewingHistory: false, payloadRevision: 0,
                                                                  overlayVersion: 0))
    }

    private func projection(_ marker: String) -> ChatLinesSwitchCache.Projection {
        .init(lines: [], processParents: [:], planRowIDs: [marker: marker], liveReplyBefore: marker,
              cardReplyPlaces: [:])
    }

    @Test func switchCacheGivesBackTheLinesForTheSameStoreAndKey() {
        let model = makeModel("switch-cache")
        let a = SessionKey(machineID: "box", sessionID: "a-\(UUID().uuidString)")
        let b = SessionKey(machineID: "box", sessionID: "b-\(UUID().uuidString)")
        let storeA = model.chat(a), storeB = model.chat(b)
        let cache = ChatLinesSwitchCache(limit: 4)
        let key = linesKey(storeA)
        cache.store(projection("a"), for: a, store: storeA, key: key, scope: nil)

        #expect(cache.lookup(a, store: storeA, key: key, scope: nil)?.liveReplyBefore == "a")
        #expect(cache.hitsForTests[a] == 1)
        // Anything the projection depends on changed: projected again.
        #expect(cache.lookup(a, store: storeA, key: linesKey(storeA, live: "turn"), scope: nil) == nil)
        // Another store under the same conversation (the model made it again): never its lines.
        #expect(cache.lookup(a, store: storeB, key: key, scope: nil) == nil)
        #expect(!cache.contains(a), "a store mismatch drops the entry")
        #expect(cache.lookup(b, store: storeB, key: linesKey(storeB), scope: nil) == nil)
    }

    @Test func switchCacheKeepsOnlyTheMostRecentConversations() {
        let model = makeModel("switch-cache-lru")
        let keys = (0..<4).map { SessionKey(machineID: "box", sessionID: "c\($0)-\(UUID().uuidString)") }
        let cache = ChatLinesSwitchCache(limit: 2)
        for key in keys.prefix(2) {
            let store = model.chat(key)
            cache.store(projection(key.sessionID), for: key, store: store, key: linesKey(store), scope: nil)
        }
        // Reading the first makes the second the oldest.
        let first = model.chat(keys[0])
        #expect(cache.lookup(keys[0], store: first, key: linesKey(first), scope: nil) != nil)
        let third = model.chat(keys[2])
        cache.store(projection("third"), for: keys[2], store: third, key: linesKey(third), scope: nil)
        #expect(cache.count == 2)
        #expect(cache.contains(keys[0]))
        #expect(!cache.contains(keys[1]))
        #expect(cache.contains(keys[2]))

        cache.removeAll()
        #expect(cache.count == 0)
    }

    @Test func switchCacheTakesOnlyAPersonaConversationsOwnTimeline() {
        #expect(ChatLinesSwitchCache.eligible(style: .assistant, backgroundActivity: false, readOnlyTranscript: false,
                                              viewingSubagent: false, historyActive: false))
        #expect(!ChatLinesSwitchCache.eligible(style: .dev, backgroundActivity: false, readOnlyTranscript: false,
                                               viewingSubagent: false, historyActive: false))
        #expect(!ChatLinesSwitchCache.eligible(style: .assistant, backgroundActivity: true, readOnlyTranscript: false,
                                               viewingSubagent: false, historyActive: false))
        #expect(!ChatLinesSwitchCache.eligible(style: .assistant, backgroundActivity: false, readOnlyTranscript: true,
                                               viewingSubagent: false, historyActive: false))
        #expect(!ChatLinesSwitchCache.eligible(style: .assistant, backgroundActivity: false, readOnlyTranscript: false,
                                               viewingSubagent: true, historyActive: false))
        #expect(!ChatLinesSwitchCache.eligible(style: .assistant, backgroundActivity: false, readOnlyTranscript: false,
                                               viewingSubagent: false, historyActive: true))
    }

    /// Going back to a conversation shown a moment ago is a new chat page: it takes the lines its last page projected.
    @Test func aConversationShownAgainTakesItsKeptLines() async throws {
        let model = makeModel("switch-back")
        let a = SessionKey(group: "switch-\(UUID().uuidString)", machineID: "box", sessionID: "a-\(UUID().uuidString)")
        let b = SessionKey(group: a.group, machineID: "box", sessionID: "b-\(UUID().uuidString)")
        for key in [a, b] {
            let store = model.chat(key)
            store.merge([textItem(1, role: "user", text: "Plan the trip"), textItem(2, text: "Here is a plan")],
                        backlog: true, hasMore: false, authoritative: true)
            for _ in 0..<40 where store.version == 0 { try await Task.sleep(for: .milliseconds(25)) }
            #expect(store.version > 0)
        }

        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        window.frame = CGRect(x: 0, y: 0, width: 390, height: 844)
        window.isHidden = false
        defer { window.isHidden = true }
        func show(_ key: SessionKey) async throws {
            window.rootViewController = UIHostingController(
                rootView: NavigationStack { ChatView(key: key, style: .assistant).id(key) }.environment(model)
            )
            for _ in 0..<60 where !ChatLinesSwitchCache.shared.contains(key) {
                try await Task.sleep(for: .milliseconds(25))
                window.layoutIfNeeded()
            }
            try await Task.sleep(for: .milliseconds(150))
            window.layoutIfNeeded()
        }

        try await show(a)
        #expect(ChatLinesSwitchCache.shared.contains(a), "the first page keeps the lines it projected")
        // Other suites may move shared state (the tasks store) between pages; one clean round trip is enough.
        var reused = false
        for _ in 0..<3 where !reused {
            let hits = ChatLinesSwitchCache.shared.hitsForTests[a] ?? 0
            try await show(b)
            try await show(a)
            reused = (ChatLinesSwitchCache.shared.hitsForTests[a] ?? 0) > hits
        }
        #expect(reused, "a page made again for an unchanged conversation takes its kept lines instead of projecting")
    }

    // MARK: Composer: work that does not repeat per keystroke

    private final class DraftView: UITextView {
        var caretReveals = 0
        var layoutFlushes = 0
        override func layoutIfNeeded() {
            layoutFlushes += 1
            super.layoutIfNeeded()
        }
        override func scrollRangeToVisible(_ range: NSRange) {
            caretReveals += 1
            super.scrollRangeToVisible(range)
        }
    }

    private func overflowingDraft() -> DraftView {
        let view = DraftView(frame: CGRect(x: 0, y: 0, width: 200, height: 80))
        view.font = .systemFont(ofSize: 17)
        view.text = (1...20).map { "Draft line \($0)" }.joined(separator: "\n")
        view.layoutIfNeeded()
        view.selectedRange = NSRange(location: (view.text as NSString).length, length: 0)
        view.setContentOffset(.zero, animated: false)
        view.layoutFlushes = 0
        return view
    }

    private func nextMainQueueTurn() async {
        await withCheckedContinuation { continuation in
            DispatchQueue.main.async { continuation.resume() }
        }
    }

    @Test func settleRequestsInOneTurnRunOnce() async {
        let view = overflowingDraft()
        // One keystroke asks from the edit, the field's update and its layout.
        TextViewScroll.scheduleSettling(view, revealCaret: true, exceedsMaxLines: true)
        TextViewScroll.scheduleSettling(view, revealCaret: false, exceedsMaxLines: true)
        TextViewScroll.scheduleSettling(view, revealCaret: true, exceedsMaxLines: true)
        await nextMainQueueTurn()
        #expect(view.caretReveals == 1)
        #expect(view.layoutFlushes <= 1)
        #expect(view.contentOffset.y > 0)
    }

    @Test func aLaterEditInTheSameTurnStillRevealsTheCaret() async {
        let view = overflowingDraft()
        TextViewScroll.scheduleSettling(view, revealCaret: true, exceedsMaxLines: true)
        // Another edit before the queued settle runs: it compares against the newest request, not the first.
        view.textStorage.append(NSAttributedString(string: "!"))
        view.selectedRange = NSRange(location: view.textStorage.length, length: 0)
        TextViewScroll.scheduleSettling(view, revealCaret: true, exceedsMaxLines: true)
        await nextMainQueueTurn()
        #expect(view.caretReveals == 1)
    }

    @Test func aViewGoneBeforeItsSettleLeavesNothingQueued() async throws {
        var view: DraftView? = overflowingDraft()
        let id = ObjectIdentifier(try #require(view))
        TextViewScroll.scheduleSettling(try #require(view), revealCaret: true, exceedsMaxLines: true)
        #expect(TextViewScroll.isQueued(id))
        view = nil
        await nextMainQueueTurn()
        #expect(!TextViewScroll.isQueued(id), "the queued settle is taken even when its view is gone")
    }

    @Test func composerFocusIsObservedOnItsOwn() {
        let focus = ComposerTypingFocus()
        let changed = FlagBox()
        withObservationTracking {
            _ = focus.typing
        } onChange: {
            changed.set()
        }
        focus.typing = true
        #expect(changed.value, "the views that read the field's focus redraw when it changes")
    }

    @Test func headerRoomOutsideSideBarsDoesNotDependOnTyping() {
        // The chat page reads its header's room everywhere; it reads the field's focus only under side bars.
        for style in [ChatStyle.dev, .assistant] {
            let typing = ChatView.effectiveHeaderRoom(style: style, backgroundActivity: false, sideBars: false,
                                                      composerTyping: true, sideHeaderHeight: 40, sideTopInset: 8,
                                                      chromeHeight: 90, assistantRoom: 60, topExtra: 0)
            let idle = ChatView.effectiveHeaderRoom(style: style, backgroundActivity: false, sideBars: false,
                                                    composerTyping: false, sideHeaderHeight: 40, sideTopInset: 8,
                                                    chromeHeight: 90, assistantRoom: 60, topExtra: 0)
            #expect(typing == idle)
        }
    }
}

/// A flag set from an observation callback, which may run on any thread.
private final class FlagBox: @unchecked Sendable {
    private let lock = NSLock()
    private var flag = false
    var value: Bool { lock.withLock { flag } }
    func set() { lock.withLock { flag = true } }
}
