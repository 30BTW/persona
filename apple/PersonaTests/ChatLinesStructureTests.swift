import Foundation
import Testing
@testable import Persona
import PersonaWire

/// Regression tests for the `ChatLines` modular split (`ChatLines.swift`, `ChatAssistantFeed.swift`,
/// `ChatStackRows.swift`, `ChatLineRecapAndTools.swift`).
struct ChatLinesStructureTests {
    private static let apple = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()

    @Test func chatLinesSplitFilesMaintainExpectedBoundaries() throws {
        let chatLines = try String(contentsOf: Self.apple.appending(path: "Persona/Views/Chat/ChatLines.swift"), encoding: .utf8)
        let assistantFeed = try String(contentsOf: Self.apple.appending(path: "Persona/Views/Chat/ChatAssistantFeed.swift"), encoding: .utf8)
        let stackRows = try String(contentsOf: Self.apple.appending(path: "Persona/Views/Chat/ChatStackRows.swift"), encoding: .utf8)
        let recapAndTools = try String(contentsOf: Self.apple.appending(path: "Persona/Views/Chat/ChatLineRecapAndTools.swift"), encoding: .utf8)

        let mainLineCount = chatLines.split(separator: "\n", omittingEmptySubsequences: false).count
        #expect(mainLineCount < 1050, "ChatLines.swift should stay compact (~950-970L), found \(mainLineCount)")

        // Core builder stays in ChatLines.swift
        #expect(chatLines.contains("struct ChatLines {"))
        #expect(chatLines.contains("func build("))
        #expect(chatLines.contains("func projection("))
        #expect(chatLines.contains("func flatLines("))

        // Assistant feed, merging, and pending/undelivered placement live in ChatAssistantFeed.swift
        #expect(assistantFeed.contains("enum FeedKey:"))
        #expect(assistantFeed.contains("func assistantTimeline("))
        #expect(assistantFeed.contains("static func mergeFeed("))
        #expect(assistantFeed.contains("static func placeFailed("))
        #expect(assistantFeed.contains("static func placeUndelivered("))

        // Flipped stack row assembly & visibility invariants live in ChatStackRows.swift
        #expect(stackRows.contains("static func stackRows("))
        #expect(stackRows.contains("enum ChatStackRow:"))
        #expect(stackRows.contains("struct ListMendBudget"))
        #expect(stackRows.contains("struct ChatRowSpan:"))

        // Recaps, API error folding, unfolding, background grouping, and tool runs live in ChatLineRecapAndTools.swift
        #expect(recapAndTools.contains("static func foldRecaps("))
        #expect(recapAndTools.contains("static func foldAPIErrors("))
        #expect(recapAndTools.contains("func unfold("))
        #expect(recapAndTools.contains("static func groupBackgroundActivity("))
        #expect(recapAndTools.contains("func runLines("))
        #expect(recapAndTools.contains("struct ChangedFile:"))
    }
}
