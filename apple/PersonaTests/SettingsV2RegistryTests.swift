import Foundation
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
            (.capabilities, [.models, .agents, .integrations]),
            (.system, [.modules, .devices, .hub, .labs])
        ]
        #expect(Registry.groups == expected.map(\.0))
        let categories = Registry.groups.flatMap { Registry.categories(in: $0, for: model) }
        #expect(Set(categories.map(\.id)).count == categories.count)

        for (group, categoryList) in expected {
            #expect(Registry.categories(in: group, for: model) == categoryList)
            #expect(group.assistantScoped == (group == .intelligence || group == .capabilities))
        }
        #expect(Set(categories.filter(\.assistantScoped)) ==
                [.assistant, .memory, .knowledge, .automation, .safety, .models, .agents, .integrations])

        #expect(Registry.entries(in: .hub, for: model).map(\.page) == [.hubs, .hub])
        #expect(Registry.entries(in: .memory, for: model).map(\.page) == [.assistantProfile(.memory), .assistantProfile(.prompts)])
        #expect(Set(Registry.entries(in: .automation, for: model).map(\.page)) ==
                [.assistantProfile(.routines), .triage, .agentFollowUp])
        #expect(Set(Registry.entries(in: .safety, for: model).map(\.page)) ==
                [.standingAuthorizations, .sent, .defaultPermissions])
    }

    @Test func catalogEntriesStayReachableAndSearchOpensTheirOwnPages() throws {
        let model = try makeModel()
        model.handle(.hello(HubHello(features: ["inbox_sources", "extension_manager"])), group: "")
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
        #expect(Registry.search("  ", for: model).entries.isEmpty)
    }

    @Test func featureAndModuleVisibilityAlsoGatesSearch() throws {
        let model = try makeModel()
        let integrations = try #require(SettingsCatalog.entries.first { $0.id == "inbox-sources" })
        let extensions = try #require(SettingsCatalog.entries.first { $0.id == "plugins" })
        let meetings = try #require(SettingsCatalog.entries.first { $0.id == "meetings" })
        let health = try #require(SettingsCatalog.entries.first { $0.id == "health" })
        for (features, showsIntegrations, showsModules) in [
            (["file_upload"], false, true),
            (["modules"], false, false),
            (["modules", "module.recording", "module.health", "inbox_sources", "extension_manager"], true, true)
        ] {
            model.handle(.hello(HubHello(features: features)), group: "")
            for (entry, category, visible) in [
                (integrations, Registry.Category.integrations, showsIntegrations),
                (extensions, .integrations, showsIntegrations),
                (meetings, .modules, showsModules),
                (health, .modules, showsModules)
            ] {
                #expect(Registry.entries(in: category, for: model).contains { $0.id == entry.id } == visible)
                #expect(Registry.search(entry.title, for: model).entries.contains { $0.id == entry.id } == visible)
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
    }

    @Test func modifiedCategoriesUseNativeDefaultsAndIgnoreMissingFields() {
        var state = APIClient.AssistantState(machineID: "node", launcher: "claude", cwd: "/work", conversations: [])
        #expect(Registry.modifiedCategories(state: nil).isEmpty)
        #expect(Registry.modifiedCategories(state: state).isEmpty)

        state.mainTasksQuiet = true
        state.kbTopics = true
        state.settingsV2 = false
        state.defaultPermissionMode = "default"
        state.meetingAttendanceDefault = "off"
        #expect(Registry.modifiedCategories(state: state).isEmpty)

        state.notes = "Keep replies brief."
        state.memoryDreaming = true
        state.kbTopics = false
        state.startRequestedTasks = false
        state.defaultPermissionMode = "plan"
        state.settingsV2 = true
        #expect(Registry.modifiedCategories(state: state, device: .init(language: .ja, colorScheme: .dark)) ==
                [.general, .appearance, .assistant, .memory, .knowledge, .automation, .safety, .labs])
    }
}
