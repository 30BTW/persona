import Foundation
import SwiftUI
import Testing
@testable import Persona

@MainActor
struct SettingsV2RegistryTests {
    private typealias Registry = SettingsV2Registry

    private func makeModel(demo: Bool = false) throws -> AppModel {
        let hub = FakeHub()
        let folder = FileManager.default.temporaryDirectory.appending(path: "settings-v2-" + UUID().uuidString)
        let model = AppModel(stateFolder: folder)
        model.linkHooksForTests = (transport: try #require(hub.client.transport), socket: { SyncSocket() })
        model.connectOnly(demo ? .demo : ServerConfig(url: hub.url, token: "synthetic"))
        return model
    }

    @Test func layoutAndAssistantScope() throws {
        let model = try makeModel()
        let expected: [(Registry.Group, [Registry.Category])] = [
            (.preferences, [.general, .appearance, .notifications]),
            (.intelligence, [.assistant, .memory, .knowledge, .automation, .safety]),
            (.capabilities, [.models, .agents, .repositories, .skills, .integrations]),
            (.system, [.modules, .devices, .hub, .labs])
        ]
        #expect(Registry.groups == expected.map(\.0))
        let categories = Registry.groups.flatMap { Registry.categories(in: $0, for: model) }
        #expect(Set(categories.map(\.id)).count == categories.count)

        for (group, categoryList) in expected {
            #expect(Registry.categories(in: group, for: model) == categoryList)
            #expect(group.assistantScoped == (group == .intelligence || group == .capabilities))
        }
        #expect(categories.count == 17)
        #expect(Set(categories.filter(\.assistantScoped)) ==
                [.assistant, .memory, .knowledge, .automation, .safety, .models, .agents, .repositories, .skills, .integrations])

        #expect(Registry.entries(in: .hub, for: model).map(\.page) == [.hubs, .hub, .sharingLinks])
        #expect(Registry.entries(in: .memory, for: model).map(\.page) == [.assistantProfile(.memory), .assistantProfile(.notes)])
        #expect(Registry.entries(in: .repositories, for: model).map(\.page) == [.repositories])
        #expect(Registry.entries(in: .skills, for: model).map(\.page) == [.skills, .assistantProfile(.prompts)])
        #expect(Set(Registry.entries(in: .automation, for: model).map(\.page)) ==
                [.assistantProfile(.routines), .triage, .agentFollowUp])
        #expect(Set(Registry.entries(in: .safety, for: model).map(\.page)) ==
                [.standingAuthorizations, .sent, .defaultPermissions])
    }

    @Test func catalogEntriesStayReachableAndSearchOpensTheirOwnPages() throws {
        let model = try makeModel()
        let allCategories = Registry.groups.flatMap { Registry.categories(in: $0, for: model) }
        let entries = allCategories.flatMap { Registry.entries(in: $0, for: model) }
        #expect(Set(entries.map(\.id)).count == entries.count)
        for entry in SettingsCatalog.entries where entry.shows(in: model) {
            #expect(entries.contains { $0.id == entry.id && $0.page == entry.page }, "\(entry.id) is reachable")
            #expect(Registry.search(entry.title, for: model).entries.contains { $0.id == entry.id && $0.entry.page == entry.page },
                    "\(entry.id) is searchable")
        }

        for (id, category, page) in [
            ("notifications", Registry.Category.notifications, SettingsPage.notifications),
            ("themeColor", .appearance, .themeColor),
            ("memory", .memory, .assistantProfile(.memory)),
            ("about-me", .memory, .assistantProfile(.notes)),
            ("repositories", .repositories, .repositories),
            ("skills", .skills, .skills),
            ("integrations", .integrations, .integrations),
            ("saved-prompts", .skills, .assistantProfile(.prompts)),
            ("triage", .automation, .triage),
            ("default-permissions", .safety, .defaultPermissions),
            ("sent", .safety, .sent)
        ] {
            let entry = try #require(entries.first { $0.id == id })
            #expect(Registry.search(entry.title, for: model).entries.contains {
                $0.id == id && $0.category == category && $0.entry.page == page
            })
        }
        #expect(Registry.search("memory", for: model).categories == [.memory])
        #expect(Registry.search("repositories", for: model).categories == [.repositories])
        #expect(Registry.search("skills", for: model).categories == [.skills])
        #expect(Registry.search("CLI", for: model).entries.contains { $0.entry.page == .skills })
        #expect(Registry.search("  ", for: model).entries.isEmpty)
    }

    @Test func integrationsSearchUsesLegacyDomainAliases() throws {
        let model = try makeModel()
        for query in SettingsIntegrationSearchTerms.queries {
            let results = Registry.search(query, for: model).entries
            #expect(results.contains { $0.category == .integrations && $0.entry.page == .integrations }, "\(query)")
            #expect(SettingsIntegrationSearchTerms.legacyIDs.isDisjoint(with: results.map(\.id)), "\(query)")
        }
    }

    @Test func moduleVisibilityGatesSearchAndIntegrationsStaysAvailable() throws {
        let model = try makeModel()
        // Restore the shared Modules.registry and UserDefaults hub-module cache even on early failure.
        defer { model.handle(.hello(HubHello(features: ["file_upload"])), group: "") }
        let meetings = try #require(SettingsCatalog.entries.first { $0.id == "meetings" })
        let health = try #require(SettingsCatalog.entries.first { $0.id == "health" })
        for (features, showsModules) in [
            (["file_upload"], true),
            (["modules"], false),
            (["modules", "module.recording", "module.health", "inbox_sources", "extension_manager"], true)
        ] {
            model.handle(.hello(HubHello(features: features)), group: "")
            #expect(Registry.entries(in: .integrations, for: model).map(\.page) == [.integrations])
            for entry in [meetings, health] {
                #expect(Registry.entries(in: .modules, for: model).contains { $0.id == entry.id } == showsModules)
                #expect(Registry.search(entry.title, for: model).entries.contains { $0.id == entry.id } == showsModules)
            }
        }
    }

    @Test func demoKeepsPairingAndOmitsPairedHubDestinations() throws {
        let model = try makeModel(demo: true)
        let categories = Registry.categories(in: .system, for: model)
        #expect(categories.contains(.devices))
        #expect(!categories.contains(.hub) && !categories.contains(.labs))
        #expect(Registry.entries(in: .devices, for: model).contains { $0.page == .pairing })
        #expect(!Registry.entries(in: .assistant, for: model).contains { $0.page == .managers })
        #expect(!Registry.entries(in: .safety, for: model).contains { $0.page == .sent })
        #expect(Registry.search("hub", for: model).categories.isEmpty)
        #expect(Registry.search("labs", for: model).categories.isEmpty)
        #expect(Registry.search("repositories", for: model).categories.isEmpty)
    }

    @Test func modifiedCategoriesUseNativeDefaultsAndIgnoreMissingFields() {
        var state = APIClient.AssistantState(machineID: "node", launcher: "claude", cwd: "/work", conversations: [])
        #expect(Registry.modifiedCategories(state: nil).isEmpty)
        #expect(Registry.modifiedCategories(state: state).isEmpty)

        state.mainTasksQuiet = true
        state.kbTopics = true
        state.settingsV2 = true
        state.defaultPermissionMode = "default"
        state.meetingAttendanceDefault = "off"
        #expect(Registry.modifiedCategories(state: state).isEmpty)

        state.notes = "Keep replies brief."
        #expect(Registry.modifiedCategories(state: state) == [.memory])
        state.kbTopics = false
        state.startRequestedTasks = false
        state.defaultPermissionMode = "plan"
        state.settingsV2 = false
        #expect(Registry.modifiedCategories(state: state, device: .init(language: .ja, colorScheme: .dark)) ==
                [.general, .appearance, .memory, .knowledge, .automation, .safety, .labs])
    }

    @Test func singleEntryCategoriesJumpDirectlyAndMultiEntryOpenCategoryPage() throws {
        let model = try makeModel()
        #expect(Registry.destination(for: .notifications, model: model) == .notifications)
        #expect(Registry.destination(for: .knowledge, model: model) == .knowledgeSelection)
        #expect(Registry.destination(for: .repositories, model: model) == .repositories)
        #expect(Registry.destination(for: .labs, model: model) == .labs)
        #expect(Registry.destination(for: .integrations, model: model) == .integrations)
        #expect(SettingsPage.repositories.belongsToCurrentAssistant(in: model))
        #expect(SettingsPage.skills.belongsToCurrentAssistant(in: model))

        for category: Registry.Category in [
            .general, .appearance, .assistant, .memory, .automation, .safety,
            .models, .agents, .skills, .devices, .hub
        ] {
            #expect(Registry.destination(for: category, model: model) == .v2Category(category), "\(category.rawValue)")
        }

        // In demo mode, Safety has only Standing Authorizations visible, so it navigates directly.
        let demo = try makeModel(demo: true)
        #expect(Registry.destination(for: .safety, model: demo) == .standingAuthorizations)
        #expect(Registry.destination(for: .devices, model: demo) == .v2Category(.devices))
    }

    @Test func v2CategoryRouteHashabilityAndNavigationPath() throws {
        let model = try makeModel()
        let hubRoute = SettingsPage.v2Category(.hub)
        let generalRoute = SettingsPage.v2Category(.general)
        #expect(hubRoute == .v2Category(.hub))
        #expect(hubRoute != generalRoute)
        #expect(Set([hubRoute, .v2Category(.hub), generalRoute]).count == 2)

        var path = NavigationPath()
        path.append(hubRoute)
        path.append(SettingsPage.hub)
        #expect(path.count == 2)

        // Category wrappers stay openable when an assistant is offline so sibling non-assistant entries remain reachable.
        #expect(!SettingsPage.v2Category(.assistant).belongsToCurrentAssistant(in: model))
        #expect(!SettingsPage.v2Category(.hub).belongsToCurrentAssistant(in: model))
    }

    @Test func sectionsFilterByModifiedCategoriesAndDropEmptyGroups() throws {
        let model = try makeModel()
        let all = Registry.sections(for: model)
        #expect(all.map(\.group) == [.preferences, .intelligence, .capabilities, .system])

        let modified: Set<Registry.Category> = [.appearance, .labs]
        let filtered = Registry.sections(for: model, modifiedOnly: true, modified: modified)
        #expect(filtered == [
            .init(group: .preferences, categories: [.appearance]),
            .init(group: .system, categories: [.labs])
        ])

        let empty = Registry.sections(for: model, modifiedOnly: true, modified: [])
        #expect(empty.isEmpty)
    }

    @Test func hubBadgePrioritizesUpdatesThenConnectionStateThenVersion() throws {
        let available = try JSONDecoder().decode(HubUpdateStatus.self, from: Data(#"""
        {"version":"1.4.0","channel":"release","can_update":true,"state":"available","latest":{"version":"1.5.0","build":2,"newer":true,"bad":false}}
        """#.utf8))
        #expect(Registry.HubBadge.resolve(update: available, looksConnected: true, connectionLabel: "Connected") ==
                .update(String(localized: "Update Available")))

        let docker = try JSONDecoder().decode(HubUpdateStatus.self, from: Data(#"""
        {"version":"1.4.0","channel":"docker","can_update":true,"state":"available","latest":{"version":"1.5.0","build":2,"newer":true,"bad":false}}
        """#.utf8))
        #expect(Registry.HubBadge.resolve(update: docker, looksConnected: true, connectionLabel: "Connected") ==
                .update(String(localized: "New Image")))

        let downloading = try JSONDecoder().decode(HubUpdateStatus.self, from: Data(#"""
        {"version":"1.4.0","channel":"release","can_update":true,"state":"downloading"}
        """#.utf8))
        #expect(Registry.HubBadge.resolve(update: downloading, looksConnected: false, connectionLabel: "Reconnecting…") ==
                .update(downloading.stateTitle))

        let current = try JSONDecoder().decode(HubUpdateStatus.self, from: Data(#"""
        {"version":"1.4.0","channel":"release","can_update":true,"state":"idle"}
        """#.utf8))
        #expect(Registry.HubBadge.resolve(update: current, looksConnected: false, connectionLabel: "Not Connected") ==
                .disconnected("Not Connected"))
        #expect(Registry.HubBadge.resolve(update: current, looksConnected: true, connectionLabel: "Connected") ==
                .connected("1.4.0"))
        #expect(Registry.HubBadge.resolve(update: nil, looksConnected: true, connectionLabel: "Connected") ==
                .connected(String(localized: "Connected [Settings V2]")))
    }
}
