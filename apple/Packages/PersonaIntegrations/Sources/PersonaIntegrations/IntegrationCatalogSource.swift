import PersonaWire

public struct IntegrationRoster: Decodable, Equatable, Sendable {
    public let managers: [IntegrationManager]
    public let defaultManager: IntegrationManagerID

    private enum CodingKeys: String, CodingKey {
        case managers, defaultManager = "default"
    }
}

public struct IntegrationManager: Decodable, Equatable, Sendable {
    public let id: IntegrationManagerID
    public let name: String
    public let online: Bool
    public let integrationsProjectionV1: Bool?

    private enum CodingKeys: String, CodingKey {
        case id, name, online, integrationsProjectionV1 = "integrations_projection_v1"
    }
}

public enum IntegrationCatalogSource: Equatable, Sendable {
    case projection(IntegrationCatalog)
    case legacy(LegacyIntegrationsCatalog)
}

/// Older assistants expose their domain collections independently.
public struct LegacyIntegrationsCatalog: Equatable, Sendable {
    public let manager: IntegrationManagerID
    public let collections: [LegacyIntegrationDomain: IntegrationLoad<[LegacyIntegrationRow]>]
}

public enum LegacyIntegrationDomain: CaseIterable, Hashable, Sendable {
    case extensions, channels, connectors, subscriptions
}

public struct LegacyIntegrationRow: Equatable, Sendable {
    public let id: IntegrationResourceID
    public let fields: [String: JSONValue]
}

public enum IntegrationLoad<Value: Equatable & Sendable>: Equatable, Sendable {
    case idle
    case loading
    case loaded(Value)
    case failed(IntegrationFailure)
}

public enum IntegrationFailure: Error, Equatable, Sendable {
    case unknownManager
    case offline
    case scopeMismatch
    case unsupportedResource
    case invalidHubURL
    case invalidDraft
    case invalidResponse
    case transport
    case http(status: Int, code: String?, message: String?)
}
