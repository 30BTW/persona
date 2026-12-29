import Foundation
import SwiftUI
import Testing
import UIKit
@testable import Persona

struct AssistantProfileHubTests {
    @MainActor @Test func profileRouteDestinationsFitMainThreadStack() throws {
        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let model = AppModel(stateFolder: FileManager.default.temporaryDirectory.appending(path: "profile-route-stack-" + UUID().uuidString))
        for route in AssistantProfileRoute.allCases {
            let (bytes, window) = StackPeak.render(NavigationStack { route.destination }.environment(model), in: scene)
            defer { window.isHidden = true }
            print("AssistantProfileRoute stack: \(route.rawValue) \(bytes / 1024) KB (limit \(StackPeak.pageBudget / 1024) KB)")
            #expect(bytes < StackPeak.pageBudget,
                    "AssistantProfileRoute.\(route.rawValue) reached \(bytes / 1024) KB (limit \(StackPeak.pageBudget / 1024) KB)")
        }
    }

    @Test func runsUseLocalCalendarDaysAndKeepTheNewestThree() throws {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = try #require(TimeZone(identifier: "America/Los_Angeles"))
        let now = try date("2026-12-08T08:26:00Z")
        let runs = try [
            run("yesterday", "2026-12-08T07:59:59Z"),
            run("first", "2026-12-08T08:01:00Z"),
            run("fourth", "2026-12-08T08:04:00Z"),
            run("older", "2026-12-07T07:59:59Z"),
            run("future", "2026-12-08T09:00:00Z"),
            run("second", "2026-12-08T08:02:00Z"),
            run("third", "2026-12-08T08:03:00Z"),
        ]
        let days = AssistantProfileRunDay.recent(runs, now: now, calendar: calendar)
        #expect(days.map { $0.runs.map(\.id) } == [["fourth", "third", "second"], ["yesterday"]])
    }

    @Test func memoryMetadataExcludesTheIndex() throws {
        let newer = try date("2026-12-08T08:00:00Z")
        let older = try date("2026-12-07T08:00:00Z")
        let index = APIClient.MemoryFile(name: AssistantMemoryEntry.index, content: "", updatedAt: newer, card: nil)
        let note = APIClient.MemoryFile(name: "sample.md", content: "", updatedAt: older, card: nil)
        let undated = APIClient.MemoryFile(name: "undated.md", content: "", updatedAt: nil, card: nil)
        #expect(AssistantProfileCoverMetadata.memory([index, note, undated]) == .init(count: 2, updated: older))
        #expect(AssistantProfileCoverMetadata.memory([index]) == .init(count: 0, updated: nil))
    }

    @Test func localAboutMeDateOnlyMatchesTheSavedAssistantAndText() async {
        let group = UUID().uuidString
        let note = "Synthetic note"
        await AssistantAboutMeRevision.record(note, group: group, assistant: "sample")
        #expect(await AssistantAboutMeRevision.date(for: note, group: group, assistant: "sample") != nil)
        #expect(await AssistantAboutMeRevision.date(for: note, group: group, assistant: "other") == nil)
        #expect(await AssistantAboutMeRevision.date(for: "Changed elsewhere", group: group, assistant: "sample") == nil)
    }

    private func date(_ value: String) throws -> Date {
        try #require(ISO8601DateFormatter().date(from: value))
    }

    private func run(_ id: String, _ at: String) throws -> APIClient.ScheduleRun {
        let time = try date(at)
        return .init(id: id, kind: "routine", refID: id, title: id, due: time, at: time, status: "ok")
    }
}
