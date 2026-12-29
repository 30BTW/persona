import Foundation
import PersonaWire

/// Spaces ("machine/space name") and agents ("machine/session") kept at the top of Develop.
nonisolated struct Pins: Codable, Hashable, Sendable {
    var spaces: [String] = []
    var sessions: [String] = []
    /// Mutes only: agents that keep notifications although their space is muted.
    var allowed: [String] = []

    init() {}

    /// Mute rule (the hub's too): the agent is muted itself, or its space is unless the agent was turned back on.
    func mutes(session: String, space: String?) -> Bool {
        if sessions.contains(session) { return true }
        if allowed.contains(session) { return false }
        return space.map(spaces.contains) ?? false
    }

    /// Flips one agent's notifications on top of its space's setting.
    func togglingMute(session: String, space: String?) -> Pins {
        let wasMuted = mutes(session: session, space: space)
        let spaceMuted = space.map(spaces.contains) ?? false
        var p = self
        p.sessions.removeAll { $0 == session }
        p.allowed.removeAll { $0 == session }
        if !wasMuted { p.sessions.insert(session, at: 0) } else if spaceMuted { p.allowed.insert(session, at: 0) }
        return p
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        spaces = try c.decodeIfPresent([String].self, forKey: .spaces) ?? []
        sessions = try c.decodeIfPresent([String].self, forKey: .sessions) ?? []
        allowed = try c.decodeIfPresent([String].self, forKey: .allowed) ?? []
    }
}

// MARK: Pins, mutes & Agents display settings

nonisolated extension APIClient {
    func pins() async throws -> Pins { try await get("/api/v1/pins") }
    /// Muted spaces / agents: no push notifications, shown quietly (same shape as pins).
    func mutes() async throws -> Pins { try await get("/api/v1/mutes") }
    @discardableResult
    func setMutes(_ p: Pins) async throws -> Pins {
        try await put("/api/v1/mutes", body: p)
    }
    @discardableResult
    func setPins(_ p: Pins) async throws -> Pins {
        try await put("/api/v1/pins", body: p)
    }
    /// Hub-wide Agents display settings (`GET`/`PUT /api/v1/agents/display-settings`,
    /// `server/internal/assistant/agents_display.go`, #13899).
    nonisolated struct AgentsDisplaySettings: Codable, Equatable, Sendable {
        var showBotmux: Bool
        var configured: Bool
        var useHerdrTabName: Bool? = nil
        var sortByActivity: Bool? = nil
        var showFilter: Bool? = nil
        var hideAgentIntroducedUnread: Bool? = nil
        var hideDispatchedAgents: Bool? = nil
        /// The Agents list's order every device follows (#18750): `priority`, `updated` or `structural`, "" while nobody
        /// chose one; nil from an older hub, where the app keeps its own (`AgentsDisplayStore.sort`, #21953).
        var sort: String? = nil

        enum CodingKeys: String, CodingKey {
            case showBotmux = "show_botmux"
            case configured
            case useHerdrTabName = "use_herdr_tab_name"
            case sortByActivity = "sort_by_activity"
            case showFilter = "show_filter"
            case hideAgentIntroducedUnread = "hide_agent_introduced_unread"
            case hideDispatchedAgents = "hide_dispatched_agents"
            case sort
        }
    }

    /// Reads the hub's Agents display settings (`GET /api/v1/agents/display-settings`). 404 on older hubs.
    func agentsDisplaySettings() async throws -> AgentsDisplaySettings {
        try await get("/api/v1/agents/display-settings")
    }

    private func putAgentsDisplay(_ body: [String: Bool]) async throws -> AgentsDisplaySettings {
        try await put("/api/v1/agents/display-settings", body: body)
    }

    /// Persists `use_herdr_tab_name` on the hub (`PUT /api/v1/agents/display-settings`), returning the acknowledged values.
    func setAgentsUseHerdrTabName(_ enabled: Bool) async throws -> AgentsDisplaySettings {
        try await putAgentsDisplay(["use_herdr_tab_name": enabled])
    }

    func setAgentsHideAgentIntroducedUnread(_ enabled: Bool) async throws -> AgentsDisplaySettings { try await putAgentsDisplay(["hide_agent_introduced_unread": enabled]) }

    func setAgentsHideDispatchedAgents(_ enabled: Bool) async throws -> AgentsDisplaySettings { try await putAgentsDisplay(["hide_dispatched_agents": enabled]) }

    /// Saves the Agents list's order on the hub (`PUT {"sort": word}`, #18750), returning the acknowledged values.
    func setAgentsSort(_ word: String) async throws -> AgentsDisplaySettings {
        try await put("/api/v1/agents/display-settings", body: ["sort": word])
    }
}
