import Foundation
import PersonaWire

// MARK: Claude, Codex & Antigravity CLI settings

nonisolated extension APIClient {
    struct ClaudeSetting: Codable, Identifiable, Sendable {
        var key: String
        var title: String
        var detail: String
        var type: String
        var options: [String]?
        var `default`: JSONValue?
        var value: JSONValue?
        var ignoredValue: String? = nil
        var id: String { key }

        enum CodingKeys: String, CodingKey {
            case key, title, detail, type, options, `default`, value
            case ignoredValue = "ignored_value"
        }
    }
    struct ClaudeSettingsResponse: Decodable { var settings: [ClaudeSetting] }
    func claudeSettings(machine: String) async throws -> [ClaudeSetting] {
        try await get("/api/v1/machines/\(machine)/claude-settings", as: ClaudeSettingsResponse.self).settings
    }
    /// Codex's options (~/.codex/config.toml), the same shape as Claude's.
    func codexSettings(machine: String) async throws -> [ClaudeSetting] {
        try await get("/api/v1/machines/\(machine)/codex-settings", as: ClaudeSettingsResponse.self).settings
    }
    func setCodexSetting(machine: String, key: String, value: JSONValue) async throws -> [ClaudeSetting] {
        try await put("/api/v1/machines/\(machine)/codex-settings", body: SetSetting(key: key, value: value), as: ClaudeSettingsResponse.self).settings
    }
    /// Antigravity's options (~/.gemini/antigravity-cli/settings.json), the same shape as Claude's.
    func agySettings(machine: String) async throws -> [ClaudeSetting] {
        try await get("/api/v1/machines/\(machine)/agy-settings", as: ClaudeSettingsResponse.self).settings
    }
    private func agyProfilesPath(_ machine: String) -> String {
        "/api/v1/machines/\(TodosLogic.pathComponent(machine))/agy-profiles"
    }
    func agyProfiles(machine: String) async throws -> AgyProfilesList {
        try await getDecodedOffMain(agyProfilesPath(machine))
    }
    func addAgyProfile(machine: String, body: AgyProfileAddBody) async throws -> AgyProfilesList {
        try await post(agyProfilesPath(machine), body: body)
    }
    func patchAgyProfiles(machine: String, body: AgyProfilesPatchBody) async throws -> AgyProfilesList {
        try await patch(agyProfilesPath(machine), body: body)
    }
    func deleteAgyProfile(machine: String, id: String) async throws -> AgyProfilesList {
        try await delete(agyProfilesPath(machine), query: ["id": id])
    }
    func setAgySetting(machine: String, key: String, value: JSONValue) async throws -> [ClaudeSetting] {
        try await put("/api/v1/machines/\(machine)/agy-settings", body: SetSetting(key: key, value: value), as: ClaudeSettingsResponse.self).settings
    }
    struct SetSetting: Encodable { var key: String; var value: JSONValue }
    func setClaudeSetting(machine: String, key: String, value: JSONValue) async throws -> [ClaudeSetting] {
        try await put("/api/v1/machines/\(machine)/claude-settings", body: SetSetting(key: key, value: value), as: ClaudeSettingsResponse.self).settings
    }

    /// One Claude Code config directory of a machine (CLAUDE_CONFIG_DIR), as Settings › Claude Code › Blocked Config Folders lists it.
    struct ClaudeDir: Codable, Identifiable, Sendable, Equatable {
        var path: String
        var isDefault: Bool?
        var blocked: Bool?
        /// The rule that blocks it, as written (a glob, or its own path).
        var blockedBy: String?
        /// "default", "config" (hub.json), "found" (a running claude used it).
        var source: String
        var running: Int
        var sessions: Int?
        var id: String { path }
        enum CodingKeys: String, CodingKey {
            case path, isDefault = "default", blocked, blockedBy = "blocked_by", source, running, sessions
        }
    }
    struct ClaudeDirsState: Codable, Sendable, Equatable {
        var dirs: [ClaudeDir]
        var blocked: [String]
        var home: String?
        /// false: the hub's own record (the machine is offline or its node is older).
        var live: Bool
    }
    struct SetBlockedClaudeDirs: Encodable { var blocked: [String] }
    func claudeDirs(machine: String) async throws -> ClaudeDirsState {
        try await get("/api/v1/machines/\(machine)/claude-dirs", as: ClaudeDirsState.self)
    }
    func setBlockedClaudeDirs(machine: String, blocked: [String]) async throws -> ClaudeDirsState {
        try await put("/api/v1/machines/\(machine)/claude-dirs/blocked", body: SetBlockedClaudeDirs(blocked: blocked))
    }

    /// Settings › Claude Code › Live Replies (#1309, docs/integrations/claude-integration.md "Live replies (MessageDisplay)"):
    /// whether the Claude sessions Persona starts on the machine send their replies as Claude writes them. On unless
    /// turned off. The general `live-replies` route also names the other engines; only `on` (Claude's choice) is read
    /// here. A hub before v0.18.0 has only the old `claude-live-replies` route: when the new one is provably absent
    /// (the router's pre-handler 404/405 signature, not a business refusal such as an unknown machine), the old route
    /// is tried once.
    struct LiveReplies: Codable, Sendable, Equatable { var on: Bool }
    func liveReplies(machine: String) async throws -> Bool {
        do {
            return try await get("/api/v1/machines/\(machine)/live-replies", as: LiveReplies.self).on
        } catch let error as APIError where TaskRouteFallback.isPreHandlerRouteMissing(error) {
            return try await get("/api/v1/machines/\(machine)/claude-live-replies", as: LiveReplies.self).on
        }
    }
    /// What the hub keeps after the change. PUT sends only `on`, which sets Claude's engine as the old route did.
    func setLiveReplies(machine: String, on: Bool) async throws -> Bool {
        let body = LiveReplies(on: on)
        do {
            return try await put("/api/v1/machines/\(machine)/live-replies", body: body, as: LiveReplies.self).on
        } catch let error as APIError where TaskRouteFallback.isPreHandlerRouteMissing(error) {
            return try await put("/api/v1/machines/\(machine)/claude-live-replies", body: body, as: LiveReplies.self).on
        }
    }
}
