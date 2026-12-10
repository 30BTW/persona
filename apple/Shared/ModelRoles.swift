import Foundation
import PersonaWire

/// A primary or fallback execution choice. This is the same flat shape the hub uses for the role's primary choice.
nonisolated struct ModelExecutionCandidate: Codable, Hashable, Sendable {
    var launcher: String = ""
    var model: String = ""
    var effort: String = ""
    var speed: String = ""
    var permissionMode: String? = nil
    var runtime: String? = nil
    var channel: String? = nil
    var orchestrator: OrchestratorConfig? = nil

    enum CodingKeys: String, CodingKey {
        case launcher, model, effort, speed, runtime, channel, orchestrator
        case permissionMode = "permission_mode"
    }

    init(launcher: String = "", model: String = "", effort: String = "", speed: String = "",
         permissionMode: String? = nil, runtime: String? = nil, channel: String? = nil,
         orchestrator: OrchestratorConfig? = nil) {
        self.launcher = launcher
        self.model = model
        self.effort = effort
        self.speed = speed
        self.permissionMode = permissionMode
        self.runtime = runtime
        self.channel = channel
        self.orchestrator = orchestrator
    }

    init(from decoder: any Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        launcher = try c.decodeIfPresent(String.self, forKey: .launcher) ?? ""
        model = try c.decodeIfPresent(String.self, forKey: .model) ?? ""
        effort = try c.decodeIfPresent(String.self, forKey: .effort) ?? ""
        speed = try c.decodeIfPresent(String.self, forKey: .speed) ?? ""
        permissionMode = try c.decodeIfPresent(String.self, forKey: .permissionMode)
        runtime = try c.decodeIfPresent(String.self, forKey: .runtime)
        channel = try c.decodeIfPresent(String.self, forKey: .channel)
        orchestrator = try c.decodeIfPresent(OrchestratorConfig.self, forKey: .orchestrator)
    }
}

nonisolated struct ModelRole: Decodable, Hashable, Sendable {
    enum Kind: String, Hashable, Sendable {
        case worker, system, unknown
    }

    static let supervise = "supervise"
    static let customLimit = 12

    var displayName: String
    var description: String
    var prompt: String
    var primary: ModelExecutionCandidate
    var fallbacks: [ModelExecutionCandidate]
    var aliases: [String]
    var builtIn: Bool
    var roleKind: Kind?
    var inherited: Bool
    var effectiveResolved: ResolvedBinding?

    var launcher: String { primary.launcher }
    var model: String { primary.model }
    var effort: String { primary.effort }
    var speed: String { primary.speed }

    enum CodingKeys: String, CodingKey {
        case description, prompt, candidates, aliases, inherited
        case displayName = "display_name"
        case builtIn = "built_in"
        case roleKind = "role_kind"
        case effectiveResolved = "effective_resolved"
    }

    init(from decoder: any Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        displayName = try c.decodeIfPresent(String.self, forKey: .displayName) ?? ""
        description = try c.decodeIfPresent(String.self, forKey: .description) ?? ""
        prompt = try c.decodeIfPresent(String.self, forKey: .prompt) ?? ""
        let candidates = try c.decodeIfPresent([ModelExecutionCandidate].self, forKey: .candidates) ?? []
        primary = try candidates.first ?? ModelExecutionCandidate(from: decoder)
        fallbacks = Array(candidates.dropFirst())
        aliases = try c.decodeIfPresent([String].self, forKey: .aliases) ?? []
        builtIn = try c.decodeIfPresent(Bool.self, forKey: .builtIn) ?? false
        roleKind = try c.decodeIfPresent(String.self, forKey: .roleKind).map { Kind(rawValue: $0) ?? .unknown }
        inherited = try c.decodeIfPresent(Bool.self, forKey: .inherited) ?? false
        effectiveResolved = try c.decodeIfPresent(ResolvedBinding.self, forKey: .effectiveResolved)
    }

    func isBuiltIn(id: String) -> Bool { builtIn || id == Self.supervise }

    /// Older hubs identify system roles through the built-in bit or the reserved supervision handle.
    func isSystem(id: String) -> Bool {
        switch roleKind {
        case .system: true
        case .worker: false
        case .unknown, nil: isBuiltIn(id: id)
        }
    }
}

nonisolated struct ModelRoles: Decodable, Hashable, Sendable {
    var revision: Int64
    var roles: [String: ModelRole]
    var defaultRole: String?
    var effectiveDefaultRole: String?

    enum CodingKeys: String, CodingKey {
        case revision, roles
        case defaultRole = "default_role"
        case effectiveDefaultRole = "effective_default_role"
    }

    // A supporting hub can publish an empty handle when there is no ordinary role.
    var supportsRoleDispatch: Bool { effectiveDefaultRole != nil }

    var canAdd: Bool {
        roles.filter { !$0.value.isSystem(id: $0.key) }.count < ModelRole.customLimit
    }
}

nonisolated struct ModelRoleUpdate: Encodable, Sendable {
    var revision: Int64
    var previousID: String? = nil
    var inherit = false
    var displayName: String
    var description: String
    var prompt: String
    var primary: ModelExecutionCandidate
    var fallbacks: [ModelExecutionCandidate]
    var makeDefault: Bool? = nil

    enum CodingKeys: String, CodingKey {
        case revision, inherit, description, prompt, candidates
        case makeDefault = "default"
        case previousID = "previous_id"
        case displayName = "display_name"
    }

    func encode(to encoder: any Encoder) throws {
        try primary.encode(to: encoder)
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(revision, forKey: .revision)
        try c.encodeIfPresent(previousID, forKey: .previousID)
        try c.encodeIfPresent(makeDefault, forKey: .makeDefault)
        if inherit { try c.encode(true, forKey: .inherit) }
        try c.encode(displayName, forKey: .displayName)
        try c.encode(description, forKey: .description)
        try c.encode(prompt, forKey: .prompt)
        if !inherit, !fallbacks.isEmpty { try c.encode([primary] + fallbacks, forKey: .candidates) }
    }
}

extension APIClient {
    fileprivate static let modelRolesPath = "/api/v1/model-roles"

    func modelRoles() async throws -> ModelRoles {
        try await getDecodedOffMain(Self.modelRolesPath, as: ModelRoles.self)
    }

    func saveModelRole(_ id: String, input: ModelRoleUpdate) async throws -> ModelRoles {
        let data = try await request("PUT", Self.modelRolePath(id), body: input)
        return try JSON.decoder.decode(ModelRoles.self, from: data)
    }

    func deleteModelRole(_ id: String, revision: Int64) async throws -> ModelRoles {
        let data = try await request("DELETE", Self.modelRolePath(id), query: ["revision": String(revision)])
        return try JSON.decoder.decode(ModelRoles.self, from: data)
    }

    private static func modelRolePath(_ id: String) -> String {
        let allowed = CharacterSet.alphanumerics.union(CharacterSet(charactersIn: "-_"))
        return modelRolesPath + "/" + (id.addingPercentEncoding(withAllowedCharacters: allowed) ?? id)
    }
}
