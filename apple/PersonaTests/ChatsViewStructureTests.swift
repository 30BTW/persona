import Foundation
import Testing
@testable import Persona
import PersonaWire

/// Regression tests for the `ChatsView` modular split (ModelsAndTypes / SlotRows / TopBarAndChrome / AgentsListView /
/// BySpace / ByRepo / ByState / Coordinators / Components), removal of nested / row-level `AnyView` wrappers,
/// cached folded-section set parsing, and single-pass todo/direction grouping.
struct ChatsViewStructureTests {
    private static let apple = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()

    @MainActor
    @Test func agentRowBackgroundResolvesConcreteCasesWithoutAnyView() {
        #if os(iOS)
        #expect(AgentRowBackground.resolve(tree: true, selected: true, floating: false) == .repoSelected)
        #expect(AgentRowBackground.resolve(tree: true, selected: false, floating: false) == .groupedCard)
        #expect(AgentRowBackground.resolve(tree: true, selected: true, floating: true) == .clear)
        #expect(AgentRowBackground.resolve(tree: true, selected: false, floating: true) == .clear)
        #else
        #expect(AgentRowBackground.resolve(tree: true, selected: true, floating: false) == nil)
        #endif

        #expect(AgentRowBackground.resolve(tree: false, selected: false, floating: true) == .clear)
        #expect(AgentRowBackground.resolve(tree: false, selected: false, floating: false) == nil)
    }

    @MainActor
    @Test func devGroupingOfferedAndResolvedFallbackChain() {
        let minimal = DevGrouping.offered(supportsTodos: false, supportsDirections: false)
        #expect(!minimal.contains(.todo))
        #expect(!minimal.contains(.direction))
        #expect(DevGrouping.resolved(.direction, supportsTodos: false, supportsDirections: false) == .space)
        #expect(DevGrouping.resolved(.todo, supportsTodos: false, supportsDirections: false) == .space)

        let todosOnly = DevGrouping.offered(supportsTodos: true, supportsDirections: false)
        #expect(todosOnly.contains(.todo))
        #expect(!todosOnly.contains(.direction))
        #expect(DevGrouping.resolved(.direction, supportsTodos: true, supportsDirections: false) == .todo)
        #expect(DevGrouping.resolved(.repo, supportsTodos: true, supportsDirections: false) == .repo)

        let full = DevGrouping.offered(supportsTodos: true, supportsDirections: true)
        #expect(full.contains(.todo))
        #expect(full.contains(.direction))
        #expect(DevGrouping.resolved(.direction, supportsTodos: true, supportsDirections: true) == .direction)
    }

    @Test func foldedCacheReusesParsedSetAndInvalidatesOnChange() {
        var cache = AgentsFoldedCache()
        let first = cache.foldedSet(for: "space/a\n!state/idle\ntodo:none")
        #expect(first == ["space/a", "!state/idle", "todo:none"])
        #expect(cache.parseCount == 1)

        // Repeated reads with the same raw string reuse the cached Set without re-splitting.
        for _ in 0..<25 {
            let repeated = cache.foldedSet(for: "space/a\n!state/idle\ntodo:none")
            #expect(repeated == first)
        }
        #expect(cache.parseCount == 1)

        // Changing the raw string re-parses once and updates the cached Set.
        let updated = cache.foldedSet(for: "space/b\n!todo:none")
        #expect(updated == ["space/b", "!todo:none"])
        #expect(cache.parseCount == 2)

        // Verify fold-state evaluation across normal, default-folded, choice-folded, and active search cases.
        let byChoice: Set<String> = ["todo:none", "todo:manual"]
        let byDefault: (String) -> Bool = { $0 == "state/idle" }

        #expect(AgentsFoldedCache.isFolded("space/b", in: updated, queryEmpty: true, foldedByChoice: byChoice, foldsByDefault: byDefault))
        #expect(!AgentsFoldedCache.isFolded("space/a", in: updated, queryEmpty: true, foldedByChoice: byChoice, foldsByDefault: byDefault))
        #expect(AgentsFoldedCache.isFolded("state/idle", in: updated, queryEmpty: true, foldedByChoice: byChoice, foldsByDefault: byDefault))
        #expect(!AgentsFoldedCache.isFolded("state/idle", in: first, queryEmpty: true, foldedByChoice: byChoice, foldsByDefault: byDefault))
        #expect(!AgentsFoldedCache.isFolded("todo:none", in: updated, queryEmpty: true, otherwise: true, foldedByChoice: byChoice, foldsByDefault: byDefault))
        #expect(AgentsFoldedCache.isFolded("todo:manual", in: updated, queryEmpty: true, otherwise: true, foldedByChoice: byChoice, foldsByDefault: byDefault))
        #expect(!AgentsFoldedCache.isFolded("space/b", in: updated, queryEmpty: false, foldedByChoice: byChoice, foldsByDefault: byDefault))
    }

    @Test func chatsViewSplitFilesStayModularAndAvoidDuplicateWork() throws {
        let files = [
            "Persona/Views/Chats/ChatsView.swift",
            "Persona/Views/Chats/AgentsModelsAndTypes.swift",
            "Persona/Views/Chats/AgentsSlotRows.swift",
            "Persona/Views/Chats/AgentsTopBarAndChrome.swift",
            "Persona/Views/Chats/AgentsListView.swift",
            "Persona/Views/Chats/AgentsListBySpace.swift",
            "Persona/Views/Chats/AgentsListByRepo.swift",
            "Persona/Views/Chats/AgentsListByState.swift",
            "Persona/Views/Chats/AgentsListCoordinators.swift",
            "Persona/Views/Chats/AgentsListComponents.swift",
            "Persona/Views/Chats/AgentsFeed.swift",
        ]
        for rel in files {
            let source = try String(contentsOf: Self.apple.appending(path: rel), encoding: .utf8)
            #expect(!source.contains("AnyView(AnyView("), "\(rel) must not contain nested AnyView(AnyView(...))")
            #expect(!source.contains("listRowBackground(floating ? AnyView("), "\(rel) must use concrete AgentRowBackground")
            #expect(!source.contains("-> AnyView?"), "\(rel) must not erase row backgrounds to AnyView?")
            #expect(!source.contains("() -> AnyView in"), "\(rel) must not erase contextMenu to AnyView")
        }

        let chatsView = try String(contentsOf: Self.apple.appending(path: "Persona/Views/Chats/ChatsView.swift"), encoding: .utf8)
        let chatsViewLines = chatsView.split(separator: "\n", omittingEmptySubsequences: false).count
        #expect(chatsViewLines < 1000, "ChatsView.swift should remain under 1,000 lines, found \(chatsViewLines)")

        let models = try String(contentsOf: Self.apple.appending(path: "Persona/Views/Chats/AgentsModelsAndTypes.swift"), encoding: .utf8)
        let slotRows = try String(contentsOf: Self.apple.appending(path: "Persona/Views/Chats/AgentsSlotRows.swift"), encoding: .utf8)
        let topBarAndChrome = try String(contentsOf: Self.apple.appending(path: "Persona/Views/Chats/AgentsTopBarAndChrome.swift"), encoding: .utf8)
        let listView = try String(contentsOf: Self.apple.appending(path: "Persona/Views/Chats/AgentsListView.swift"), encoding: .utf8)
        let bySpace = try String(contentsOf: Self.apple.appending(path: "Persona/Views/Chats/AgentsListBySpace.swift"), encoding: .utf8)
        let byRepo = try String(contentsOf: Self.apple.appending(path: "Persona/Views/Chats/AgentsListByRepo.swift"), encoding: .utf8)
        let byState = try String(contentsOf: Self.apple.appending(path: "Persona/Views/Chats/AgentsListByState.swift"), encoding: .utf8)
        let coordinators = try String(contentsOf: Self.apple.appending(path: "Persona/Views/Chats/AgentsListCoordinators.swift"), encoding: .utf8)

        #expect(models.contains("enum DevGrouping:"))
        #expect(models.contains("enum AgentSort:"))
        #expect(models.contains("struct SpaceGroup:"))
        #expect(models.contains("struct AgentsFoldedCache:"))
        #expect(slotRows.contains("struct SlotRow: View"))
        #expect(slotRows.contains("struct CompactSlotRow: View"))
        #expect(slotRows.contains("struct SourceLabel: View"))
        #expect(topBarAndChrome.contains("struct AgentsTopBar: View"))
        #expect(topBarAndChrome.contains("struct QuickFilterBar: View"))
        #expect(topBarAndChrome.contains("struct FoldButton<"))
        #expect(listView.contains("struct AgentsList: View"))
        #expect(listView.contains("lookup.foldedSet(for: foldedList)"))
        #expect(!listView.contains("Set(foldedList.split("), "AgentsList.folded must use lookup.foldedSet cache")
        #expect(listView.contains("todoSections(liveUnpinned, precomputed: todoGroups)"))
        #expect(listView.contains("directionSections(liveUnpinned, precomputedLayout: directionLayout, fallbackTodoGroups: todoGroups)"))
        #expect(bySpace.contains("func spaceSections("))
        #expect(byRepo.contains("func repoSections("))
        #expect(byState.contains("func stateSections("))
        #expect(coordinators.contains("struct AgentsListSheetsCoordinator: ViewModifier"))
        #expect(coordinators.contains("struct AgentsListObservationCoordinator: ViewModifier"))
    }

    @Test func agentListUsesNamedViewBoundariesForGroupingBranches() throws {
        let listView = try String(contentsOf: Self.apple.appending(path: "Persona/Views/Chats/AgentsListView.swift"), encoding: .utf8)
        let requiredStructs = [
            "private struct AgentsHighlightsListView: View",
            "private struct AgentsNeedsYouSectionView: View",
            "private struct AgentsPinnedSectionView: View",
            "private struct AgentsByRecentListView: View",
            "private struct AgentsByTodoListView: View",
            "private struct AgentsByDirectionListView: View",
            "private struct AgentsByStateListView: View",
            "private struct AgentsByMachineListView: View",
            "private struct AgentsByAppListView: View",
            "private struct AgentsByRepoListView: View",
            "private struct AgentsBySpaceListView: View",
            "private struct AgentsListFooterSectionsView: View",
            "private struct AgentsSlotRowBodyView: View",
        ]
        for decl in requiredStructs {
            #expect(listView.contains(decl), "AgentsListView.swift must keep nominal View boundary `\(decl)`")
        }
        // Ensure agentList(...) delegates to the named grouping views rather than inlining the @ViewBuilder methods.
        let marker = "func agentList("
        let styledMarker = "func styledAgentList"
        let start = try #require(listView.range(of: marker)?.lowerBound)
        let end = try #require(listView.range(of: styledMarker)?.lowerBound)
        let agentListBody = String(listView[start..<end])
        for viewName in [
            "AgentsHighlightsListView(",
            "AgentsNeedsYouSectionView(",
            "AgentsPinnedSectionView(",
            "AgentsByRecentListView(",
            "AgentsByTodoListView(",
            "AgentsByDirectionListView(",
            "AgentsByStateListView(",
            "AgentsByMachineListView(",
            "AgentsByAppListView(",
            "AgentsByRepoListView(",
            "AgentsBySpaceListView(",
            "AgentsListFooterSectionsView(",
        ] {
            #expect(agentListBody.contains(viewName), "agentList(...) must delegate through `\(viewName)` to bound generic metadata")
        }
        #expect(!agentListBody.contains("AnyView("), "agentList(...) must not introduce inner AnyView wrappers")
    }
}
