import Foundation
import LoomCore
import ServiceManagement

/// This Mac's own preferences (everything the hub does not keep). Hub-side settings stay in the web settings page.
final class MacSettings {
    private let defaults = UserDefaults.standard
    var onChange: ((String) -> Void)?

    static let names = ["launchAtLogin", "island", "notifications", "closeToMenuBar"]

    var island: Bool { defaults.object(forKey: "island") as? Bool ?? true }
    var notifications: Bool { defaults.object(forKey: "notifications") as? Bool ?? true }
    var closeToMenuBar: Bool { defaults.object(forKey: "closeToMenuBar") as? Bool ?? true }
    var launchAtLogin: Bool { SMAppService.mainApp.status == .enabled }

    func set(_ name: String, _ on: Bool) throws {
        guard Self.names.contains(name) else { throw SettingError.unknown }
        if name == "launchAtLogin" {
            if on { try SMAppService.mainApp.register() } else { try SMAppService.mainApp.unregister() }
        } else {
            defaults.set(on, forKey: name)
        }
        onChange?(name)
    }

    func value(hub: String, device: String) -> Value {
        .record([
            "launchAtLogin": .bool(launchAtLogin),
            "island": .bool(island),
            "notifications": .bool(notifications),
            "closeToMenuBar": .bool(closeToMenuBar),
            "hub": .string(hub),
            "device": .string(device),
        ])
    }

    enum SettingError: Error { case unknown }
}
