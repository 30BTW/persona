import SwiftUI

/// Vendor-neutral Messages tab preferences (Settings › Messages): controls whether the Messages entry shows on Home,
/// which discovered `contributes.messaging` sources appear in it, and whether personal AI assistants and coding Agents
/// are mixed into the feed. Transparently migrates legacy `integrations.lark.*` keys on first read.
@MainActor @Observable final class MessagesPreference {
    static let shared = MessagesPreference()

    static let enabledKey = "messages.home.enabled"
    static let legacyEnabledKey = "integrations.lark.enabled"
    static let agentsOffKey = "messages.mix.agentsOff"
    static let legacyAgentsOffKey = "integrations.lark.messagesAgentsOff"
    static let codingAgentsKey = "messages.mix.codingAgents"
    static let legacyCodingAgentsKey = "integrations.lark.messagesCodingAgents"
    static let disabledSourcesKey = "messages.disabledSources"

    private let defaults: UserDefaults

    var enabled: Bool {
        didSet {
            defaults.set(enabled, forKey: Self.enabledKey)
            defaults.removeObject(forKey: Self.legacyEnabledKey)
        }
    }

    /// Settings › Messages › AI Assistants in Messages: on by default, stored as an explicit off flag.
    var agentsInMessages: Bool {
        didSet {
            defaults.set(!agentsInMessages, forKey: Self.agentsOffKey)
            defaults.removeObject(forKey: Self.legacyAgentsOffKey)
        }
    }

    /// Settings › Messages › Coding Agents in Messages: opt-in (off by default).
    var codingAgentsInMessages: Bool {
        didSet {
            defaults.set(codingAgentsInMessages, forKey: Self.codingAgentsKey)
            defaults.removeObject(forKey: Self.legacyCodingAgentsKey)
        }
    }

    /// Source IDs explicitly disabled in Settings › Messages (all discovered messaging sources default to enabled).
    var disabledSourceIDs: Set<String> {
        didSet {
            let sorted = disabledSourceIDs.sorted()
            if sorted.isEmpty { defaults.removeObject(forKey: Self.disabledSourcesKey) }
            else { defaults.set(sorted, forKey: Self.disabledSourcesKey) }
        }
    }

    init(defaults: UserDefaults = .standard) {
        self.defaults = defaults
        self.enabled = Self.readMigratedBool(defaults: defaults, key: Self.enabledKey, legacyKey: Self.legacyEnabledKey, defaultValue: false)
        let agentsOff = Self.readMigratedBool(defaults: defaults, key: Self.agentsOffKey, legacyKey: Self.legacyAgentsOffKey, defaultValue: false)
        self.agentsInMessages = !agentsOff
        self.codingAgentsInMessages = Self.readMigratedBool(defaults: defaults, key: Self.codingAgentsKey, legacyKey: Self.legacyCodingAgentsKey, defaultValue: false)
        self.disabledSourceIDs = Set(defaults.stringArray(forKey: Self.disabledSourcesKey) ?? [])
    }

    /// Reads the vendor-neutral key, honoring legacy launch arguments and migrating persistent legacy keys once.
    nonisolated static func readMigratedBool(defaults: UserDefaults, key: String, legacyKey: String, defaultValue: Bool) -> Bool {
        let args = defaults.volatileDomain(forName: UserDefaults.argumentDomain)
        if args[key] != nil {
            return defaults.bool(forKey: key)
        }
        if args[legacyKey] != nil {
            return defaults.bool(forKey: legacyKey)
        }
        if defaults.object(forKey: key) != nil {
            return defaults.bool(forKey: key)
        }
        if defaults.object(forKey: legacyKey) != nil {
            let value = defaults.bool(forKey: legacyKey)
            defaults.set(value, forKey: key)
            defaults.removeObject(forKey: legacyKey)
            return value
        }
        return defaultValue
    }

    func isSourceEnabled(_ sourceID: String) -> Bool {
        !disabledSourceIDs.contains(sourceID)
    }

    func setSource(_ sourceID: String, enabled: Bool) {
        guard !sourceID.isEmpty else { return }
        if enabled { disabledSourceIDs.remove(sourceID) }
        else { disabledSourceIDs.insert(sourceID) }
    }

    /// Independent of any single connector extension: turning on Messages immediately shows the Messages entry.
    var shows: Bool { enabled }

    /// Unobserved read of `shows` for `@State` initializers evaluated in a parent's `body` (P3/P5),
    /// preventing `RootView.body` from subscribing to `MessagesPreference`.
    var showsNow: Bool { _enabled }
}
