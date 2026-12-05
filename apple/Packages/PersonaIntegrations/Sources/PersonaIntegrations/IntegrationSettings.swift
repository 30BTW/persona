import Foundation
import PersonaWire

/// The saved domain detail used as the base of an editor. Projection detail only describes the sections.
public struct IntegrationSettings: Equatable, Sendable {
    public let ref: IntegrationRef
    public let revision: String?
    public let readOnly: Bool
    public let fields: [String: JSONValue]

    public var configuration: [String: JSONValue]? { fields["config"]?.object }
}

public enum IntegrationDraft: Equatable, Sendable {
    case channel(ChannelRoutingEdit)
    case extensionConfiguration([String: JSONValue])

    func matches(_ kind: IntegrationKind) -> Bool {
        switch (self, kind) {
        case (.channel, .channel), (.extensionConfiguration, .extension): true
        default: false
        }
    }
}

/// Fields absent from an update keep their saved values. The Store adds the expected revision.
public struct ChannelRoutingEdit: Equatable, Sendable {
    public var enabled: Bool?
    public var target: ChannelDestination?
    public var threadMode: ChannelThreadMode?
    public var threadIdleHours: Int?
    public var features: [String: Bool]?

    public init(
        enabled: Bool? = nil, target: ChannelDestination? = nil, threadMode: ChannelThreadMode? = nil,
        threadIdleHours: Int? = nil, features: [String: Bool]? = nil
    ) {
        self.enabled = enabled
        self.target = target
        self.threadMode = threadMode
        self.threadIdleHours = threadIdleHours
        self.features = features
    }
}

public enum ChannelThreadMode: String, Encodable, Sendable {
    case channelDefault = "channel_default"
    case perGroupAndTopic = "per_group_and_topic"
    case perTopic = "per_topic"
}

/// The destinations the server lets a client set. A saved bot-owned destination can still appear in the detail.
public enum ChannelDestination: Equatable, Sendable, Encodable {
    case main
    case new
    case conversation(machineID: String, sessionID: String)

    private enum CodingKeys: String, CodingKey {
        case kind, machineID = "machine_id", sessionID = "session_id"
    }

    public func encode(to encoder: Encoder) throws {
        var fields = encoder.container(keyedBy: CodingKeys.self)
        switch self {
        case .main: try fields.encode("main", forKey: .kind)
        case .new: try fields.encode("new", forKey: .kind)
        case let .conversation(machineID, sessionID):
            try fields.encode("conversation", forKey: .kind)
            try fields.encode(machineID, forKey: .machineID)
            try fields.encode(sessionID, forKey: .sessionID)
        }
    }
}

struct SettingsUpdate: Encodable {
    let draft: IntegrationDraft
    let expectedRevision: String?

    private enum CodingKeys: String, CodingKey {
        case config, enabled, target, features
        case threadMode = "thread_mode"
        case threadIdleHours = "thread_idle_hours"
        case expectedRevision = "expected_revision"
    }

    func encode(to encoder: Encoder) throws {
        var fields = encoder.container(keyedBy: CodingKeys.self)
        try fields.encodeIfPresent(expectedRevision, forKey: .expectedRevision)
        switch draft {
        case .channel(let edit):
            try fields.encodeIfPresent(edit.enabled, forKey: .enabled)
            try fields.encodeIfPresent(edit.target, forKey: .target)
            try fields.encodeIfPresent(edit.features, forKey: .features)
            try fields.encodeIfPresent(edit.threadMode, forKey: .threadMode)
            try fields.encodeIfPresent(edit.threadIdleHours, forKey: .threadIdleHours)
        case .extensionConfiguration(let config):
            try fields.encode(config, forKey: .config)
        }
    }
}
