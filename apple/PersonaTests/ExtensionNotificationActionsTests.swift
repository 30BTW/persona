import Foundation
import Testing
import SwiftUI
import UserNotifications
@testable import Persona
import PersonaWire
import PersonaExtensionWire

@MainActor struct ExtensionNotificationActionsTests {
    @Test func typedInputChecksIntegerLimitsUTF8BytesAndListedOptions() {
        func prompt(_ kind: String) -> ExtensionQuickPrompt {
            ExtensionQuickPrompt(title: "Example", spec: .init(inputKind: kind, min: -2, max: 7, maxTextBytes: 4),
                                 options: [.init(id: "first", label: "First")], reply: { _ in })
        }
        let integer = prompt("integer")
        #expect(integer.input("-2")?.integer == -2 && integer.input("7")?.integer == 7)
        for invalid in ["", "-3", "8", "1.5", "99999999999999999999"] {
            #expect(integer.input(invalid) == nil)
        }
        let text = prompt("text")
        #expect(text.input("🌿")?.text == "🌿")
        #expect(text.input("🌿a") == nil && text.input("") == nil && text.input("a\0") == nil)
        let option = prompt("option")
        #expect(option.input("first")?.optionId == "first")
        #expect(option.input("First") == nil && option.input("unknown") == nil)
    }

    @Test(arguments: ["reminder_log", "health_tell", "water_drink"])
    func cancelledPromptCanReopenAndOnlyConfirmedInputReachesTheReceipt(_ shortcut: String) async throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: root) }
        let surfaces = ExtensionSurfaceStore(root: root)
        let credential = ExtensionSurfaceCredential(url: URL(string: "https://hub.example.com")!,
                                                    token: "fixture-token", deviceID: "phone", name: "Phone")
        try surfaces.replaceCredentials(["": credential])
        let state = try #require(surfaces.read().groups[""])
        let now = Date.now
        let hub = QuickHub(now: now)
        let store = ExtensionQuickActionStore(root: nil)
        let client = ExtensionQuickActionClient(group: "", state: state, surfaces: surfaces, store: store,
                                                transport: { try await hub.handle($0) }, clock: { now })
        let legacy = FakeHub()
        let occurrence = "occurrence-123456"
        let info: [AnyHashable: Any] = ["extension_notification": [
            "extension": "health", "actions": [["id": "log", "title": "Log", "foreground": true,
                "quick": ["shortcut": shortcut, "occurrence_ref": occurrence]]]]]
        let event = try #require(ExtensionNotificationEvent(id: UUID().uuidString, info: info,
                                                            category: "ext.health.hash", actionID: "log", text: nil))
        let category = try #require(ExtensionNotificationActions.category(identifier: "ext.health.hash", payload: event.payload))
        #expect(category.actions.first?.options.contains(.foreground) == true)
        var reports: [String] = []
        var prompts = 0
        let expected: ExtensionQuickInput
        let raw: String
        switch shortcut {
        case "reminder_log": raw = "250"; expected = .init(integer: 250)
        case "health_tell": raw = "Example"; expected = .init(text: raw)
        default: raw = "cup"; expected = .init(optionId: raw)
        }
        let deps = ExtensionNotificationHandler.Deps(group: { _ in "" }, api: { _ in legacy.client },
            open: { _, _, _ in Issue.record("Unexpected page") }, report: { _, _, body in reports.append(body) },
            quickClient: { _ in client }, present: { prompt in
                prompts += 1
                if shortcut == "reminder_log" {
                    #expect(prompt.title == "Log water")
                    prompt.finish("3001")
                }
                if shortcut == "water_drink" { #expect(prompt.options.map(\.id) == ["cup"]) }
                prompt.finish(prompts == 1 ? nil : raw)
                prompt.finish(nil)
            })
        await ExtensionNotificationHandler.handle(event, deps: deps)
        #expect(prompts == 1 && reports.isEmpty && store.savedOperations().isEmpty)
        let discovery = shortcut == "water_drink" ? ["discovery", "snapshot"] : ["discovery"]
        #expect(await hub.snapshot().modes == discovery)
        await ExtensionNotificationHandler.handle(event, deps: deps)
        await ExtensionNotificationHandler.handle(event, deps: deps)
        let sent = await hub.snapshot()
        #expect(prompts == 2 && legacy.requests.isEmpty)
        #expect(sent.modes == discovery + discovery + ["prepare", "execute", "receipt"])
        #expect(sent.inputs.compactMap { $0 } == [expected, expected])
        #expect(sent.occurrenceRefs.compactMap { $0 } == [occurrence, occurrence, occurrence])
        #expect(store.savedOperations().first?.receipt?.receiptId == "receipt-1")
        #expect(reports == [String(localized: "Confirming the action…"), String(localized: "Action received")])
    }

    @Test func replacingOrDismissingTheSheetCompletesEachRequestOnce() throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }
        let app = AppModel(stateFolder: folder)
        var results: [ExtensionQuickInput?] = []
        let first = ExtensionQuickPrompt(title: "Count", spec: .init(inputKind: "integer"), options: []) {
            results.append($0)
        }
        let second = ExtensionQuickPrompt(title: "Note", spec: .init(inputKind: "text", maxTextBytes: 16), options: []) {
            results.append($0)
        }
        let live = ExtensionNotificationHandler.live(app)
        live.present?(first)
        live.present?(second)
        first.finish("3")
        #expect(results == [nil])
        app.extensionQuickPrompt = nil
        #expect(results == [nil, nil])
    }

    #if os(iOS)
    @Test(arguments: [DynamicTypeSize.large, .xxxLarge])
    func inputSheetsFitThePhoneInBothAppearances(_ textSize: DynamicTypeSize) async throws {
        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        for style in [UIUserInterfaceStyle.light, .dark] {
            let window = UIWindow(windowScene: scene)
            window.overrideUserInterfaceStyle = style
            defer { window.isHidden = true }
            for kind in ["integer", "text", "option"] {
                let spec = ExtensionQuickActionSpec(inputKind: kind, min: 1, max: 3000,
                                                    maxTextBytes: kind == "text" ? 80 : nil)
                let prompt = ExtensionQuickPrompt(title: "Daily check-in", spec: spec,
                    options: [.init(id: "a", label: "Morning"), .init(id: "b", label: "Evening")], reply: { _ in })
                let sheet = ExtensionQuickInputSheet(prompt: prompt).environment(\.dynamicTypeSize, textSize)
                let host = UIHostingController(rootView: sheet)
                window.rootViewController = host
                window.isHidden = false
                window.layoutIfNeeded()
                let size = host.sizeThatFits(in: window.bounds.size)
                #expect(size.width <= window.bounds.width + 1 && size.height > 0)
                if let directory = ProcessInfo.processInfo.environment["PERSONA_SHOTS"] {
                    try await Task.sleep(for: .milliseconds(200))
                    let image = UIGraphicsImageRenderer(bounds: window.bounds).image { _ in
                        #expect(window.drawHierarchy(in: window.bounds, afterScreenUpdates: true))
                    }
                    let prefix = textSize == .large ? "input" : "largest"
                    let name = "\(prefix)-\(kind)-\(style == .dark ? "dark" : "light").png"
                    try #require(image.pngData()).write(to: URL(fileURLWithPath: directory).appendingPathComponent(name))
                }
            }
        }
    }
    #endif

    @Test func aCategoryKeepsTextInputAndDestructiveForegroundOptions() throws {
        let payload = ExtensionNotification(extension: "sample", ui: "home", state: "range=day", actions: [
            .init(id: "reply", title: "回复", input: .init(placeholder: "说点什么")),
            .init(id: "stop", title: "停用", role: "destructive", foreground: true)])
        let category = try #require(ExtensionNotificationActions.category(identifier: "ext.sample.hash", payload: payload))
        #expect(category.actions.count == 2)
        let input = try #require(category.actions.first as? UNTextInputNotificationAction)
        #expect(input.textInputPlaceholder == "说点什么" && input.textInputButtonTitle == "发送")
        #expect(category.actions[1].options.contains(.destructive))
        #expect(category.actions[1].options.contains(.foreground) && category.actions[1].options.contains(.authenticationRequired))
        #expect(ExtensionNotificationActions.category(identifier: "INTERACTION_PERMISSION", payload: payload) == nil)
    }

    @Test func invalidCategoriesAndReservedSystemActionIDsAreRejected() {
        let repeated = ExtensionNotification(extension: "sample", actions: [.init(id: "same", title: "一"), .init(id: "same", title: "二")])
        #expect(ExtensionNotificationActions.category(identifier: "ext.sample.hash", payload: repeated) == nil)
        let reserved = ExtensionNotification(extension: "sample", actions: [.init(id: UNNotificationDefaultActionIdentifier, title: "执行")])
        #expect(ExtensionNotificationActions.category(identifier: "ext.sample.hash", payload: reserved) == nil)
        let unknown = ExtensionNotification(extension: "sample", actions: [.init(id: "run", title: "执行", role: "unknown")])
        #expect(ExtensionNotificationActions.category(identifier: "ext.sample.hash", payload: unknown) == nil)
    }

    @Test func malformedExecutionFlagsAreNotDecodedAsBackgroundButtons() {
        let malformed: [AnyHashable: Any] = ["extension_notification": ["extension": "sample", "ui": "home", "actions": [
            ["id": "run", "title": "执行", "foreground": "true"]]]]
        #expect(ExtensionNotificationActions.payload(malformed) == nil)
    }

    @Test func registrationAndAppStartupPreserveExistingCategories() async throws {
        let center = UNUserNotificationCenter.current()
        let identifier = "ext.sample." + UUID().uuidString
        let content = UNMutableNotificationContent()
        content.categoryIdentifier = identifier
        content.userInfo = ["extension_notification": ["extension": "sample", "ui": "home", "actions": [["id": "reply", "title": "回复"]]]]
        nonisolated(unsafe) let ready = content.copy() as! UNNotificationContent
        await ExtensionNotificationActions.register(content: ready)
        await ExtensionNotificationActions.preserveAndRegister { NotificationActions.categories }
        let categories = await center.notificationCategories()
        #expect(categories.contains { $0.identifier == identifier && $0.actions.first?.identifier == "reply" })
        #expect(NotificationActions.categories.allSatisfy { item in categories.contains { $0.identifier == item.identifier } })
    }

    @Test func quickOnlyButtonsAreValidWithoutUIButOtherUIlessButtonsRemainRejected() throws {
        let quick: [String: Any] = ["shortcut": "reminder_drink", "occurrence_ref": "water-occurrence-123456"]
        let info: [AnyHashable: Any] = ["extension_notification": [
            "extension": "health",
            "actions": [["id": "drink", "title": "Drink", "quick": quick]]
        ]]
        let payload = try #require(ExtensionNotificationActions.payload(info))
        let category = try #require(ExtensionNotificationActions.category(identifier: "ext.health.hash", payload: payload))
        #expect(category.actions.first is UNNotificationAction)
        #expect(!(category.actions.first is UNTextInputNotificationAction))
        let event = try #require(ExtensionNotificationEvent(id: "notice", info: info, category: "ext.health.hash",
                                                            actionID: "drink", text: nil))
        #expect(event.valid && event.action?.quick?.shortcut == "reminder_drink")

        let traditional: [AnyHashable: Any] = ["extension_notification": [
            "extension": "sample", "actions": [["id": "run", "title": "Run"]]]]
        let oldEvent = ExtensionNotificationEvent(id: "old", info: traditional, category: "ext.sample.hash",
                                                   actionID: "run", text: nil)
        #expect(oldEvent?.valid == false)

        var mixed = info
        mixed["extension_notification"] = ["extension": "health", "ui": "home", "actions": [
            ["id": "drink", "title": "Drink", "quick": quick],
            ["id": "open", "title": "Open"]]]
        #expect(ExtensionNotificationActions.payload(mixed) == nil)

        var legacyInput = info
        legacyInput["extension_notification"] = ["extension": "health", "actions": [
            ["id": "drink", "title": "Drink", "quick": quick, "input": ["placeholder": "Amount"]]]]
        #expect(ExtensionNotificationActions.payload(legacyInput) == nil)

        var badOccurrence = info
        badOccurrence["extension_notification"] = ["extension": "health", "actions": [
            ["id": "drink", "title": "Drink", "quick": ["shortcut": "reminder_drink", "occurrence_ref": "bad"]]]]
        #expect(ExtensionNotificationActions.payload(badOccurrence) == nil)
    }

    @Test func quickShortcutIDsMatchTheManifestGrammar() {
        func payload(_ shortcut: String) -> ExtensionNotification? {
            ExtensionNotificationActions.payload(["extension_notification": [
                "extension": "health",
                "actions": [["id": "drink", "title": "Drink",
                             "quick": ["shortcut": shortcut,
                                       "occurrence_ref": "water-occurrence-123456"]]]
            ]])
        }

        for valid in ["reminder_drink", "1drink", "9", "1-2_3", String(repeating: "a", count: 32)] {
            #expect(payload(valid) != nil)
        }
        for invalid in ["", "-drink", "_drink", "Drink", "1 drink", "drink!", "é-drink",
                        String(repeating: "a", count: 33)] {
            #expect(payload(invalid) == nil)
        }
    }

    @Test func payloadDoesNotAllowPathSegmentsToEscapeTheirExtension() {
        #expect(ExtensionNotificationActions.payload(["extension_notification": ["extension": "sample", "ui": "home"]])?.ui == "home")
        #expect(ExtensionNotificationActions.payload(["extension_notification": ["extension": "../../admin", "ui": "home"]]) == nil)
        #expect(ExtensionNotificationActions.payload(["extension_notification": ["extension": "sample", "ui": "../settings"]]) == nil)
    }
}
