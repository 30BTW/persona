#if os(iOS) && canImport(PersonaIntegrations)
import Foundation
import PersonaIntegrations
import PersonaWire
import SwiftUI

/// Capability filter chips in the unified Integrations catalog (`docs/design/DESIGN_SYSTEM.md`).
nonisolated enum IntegrationCatalogFilter: String, CaseIterable, Identifiable, Sendable {
    case all
    case channels
    case data
    case tools

    var id: String { rawValue }

    var title: String {
        switch self {
        case .all: String(localized: "All [Integrations Filter]")
        case .channels: String(localized: "Chat channels [Integrations Filter]")
        case .data: String(localized: "Data sources [Integrations Filter]")
        case .tools: String(localized: "Tools & appearance [Integrations Filter]")
        }
    }

    func count(in counts: IntegrationCounts) -> Int {
        switch self {
        case .all: counts.all
        case .channels: counts.channels
        case .data: counts.data
        case .tools: counts.tools
        }
    }

    func matches(_ item: IntegrationCatalogItem) -> Bool {
        switch self {
        case .all: true
        case .channels: item.capabilities.contains(.channels)
        case .data: item.capabilities.contains(.data)
        case .tools: item.capabilities.contains(.tools)
        }
    }
}

/// Semantic tone for integration status badges and alerts.
nonisolated enum IntegrationStatusTone: Equatable, Sendable {
    case positive
    case caution
    case danger
    case neutral

    var color: Color {
        switch self {
        case .positive: Theme.positive
        case .caution: Theme.caution
        case .danger: Theme.danger
        case .neutral: Theme.Hue.gray
        }
    }

    var textColor: Color {
        switch self {
        case .positive: Theme.positive
        case .caution: Theme.cautionText
        case .danger: Theme.danger
        case .neutral: .secondary
        }
    }
}

nonisolated struct IntegrationStatusPresentation: Equatable, Sendable {
    var text: String
    var tone: IntegrationStatusTone
}

/// Pure presentation helpers for projected catalog items, sections, legacy fallback rows and failures.
nonisolated enum IntegrationsPresentation {
    static func isPersonaAppRef(_ ref: IntegrationRef) -> Bool {
        ref.kind == .channel && ref.id.rawValue == "apps"
    }

    enum ExtensionArrayControlKind: Equatable, Sendable {
        case machineSwitches
        case enumMultiSelect
        case stringList
        case preservedEntries
    }

    /// Selects the schema-appropriate editor control for an `array` extension field so enum choices, machine lists,
    /// and structured entry lists never degrade to a free-text string list.
    static func arrayControlKind(_ field: ExtensionField, value: JSONValue?) -> ExtensionArrayControlKind {
        guard field.type == "array", !field.isEntryList else { return .preservedEntries }
        if field.items?.format == "machine" { return .machineSwitches }
        if let choices = field.items?.enum, !choices.isEmpty { return .enumMultiSelect }
        if let itemType = field.items?.type, itemType != "string" { return .preservedEntries }
        if let array = value?.array, array.contains(where: { $0.string == nil }) { return .preservedEntries }
        return .stringList
    }

    /// True only for plain string arrays; enum choices, machine lists, entry lists, and object arrays keep their own controls.
    static func isEditableStringList(_ field: ExtensionField, value: JSONValue?) -> Bool {
        arrayControlKind(field, value: value) == .stringList
    }

    /// True when any field (or nested object child) declares a launcher picker (`format == "launcher"`), or a model
    /// picker that names its launcher (#26266).
    static func hasLauncherPickerField(_ fields: [ExtensionField]) -> Bool {
        fields.contains { field in
            field.picksLauncher
                || field.picksModel
                || hasLauncherPickerField(field.fields ?? [])
                || hasLauncherPickerField(field.items?.fields ?? [])
        }
    }

    static func filteredItems(
        from catalog: IntegrationCatalog,
        filter: IntegrationCatalogFilter
    ) -> [IntegrationCatalogItem] {
        guard filter != .all else { return catalog.items }
        return catalog.items.filter { filter.matches($0) }
    }

    static func status(
        for availability: IntegrationAvailability,
        ref: IntegrationRef? = nil
    ) -> IntegrationStatusPresentation {
        if let ref, isPersonaAppRef(ref), availability.state == .readOnly || availability.state == .available {
            return .init(text: String(localized: "Included by default [Integrations]"), tone: .positive)
        }
        switch availability.state {
        case .available:
            return .init(text: String(localized: "Available [Integrations]"), tone: .positive)
        case .needsSetup:
            return .init(text: String(localized: "Needs setup [Integrations]"), tone: .caution)
        case .disabled:
            return .init(text: String(localized: "Off [Integrations]"), tone: .neutral)
        case .moduleOff:
            return .init(text: String(localized: "Module off [Integrations]"), tone: .neutral)
        case .readOnly:
            return .init(text: String(localized: "Read-only [Integrations]"), tone: .neutral)
        case .unavailable:
            switch availability.reason {
            case .rateLimited:
                return .init(text: String(localized: "Rate limited [Integrations]"), tone: .caution)
            case .notConnected:
                return .init(text: String(localized: "Not connected [Integrations]"), tone: .caution)
            case .runtimeError:
                return .init(text: String(localized: "Error [Integrations]"), tone: .danger)
            case .incompatible:
                return .init(text: String(localized: "Incompatible [Integrations]"), tone: .danger)
            default:
                return .init(text: String(localized: "Unavailable [Integrations]"), tone: .danger)
            }
        case .unknown:
            return .init(text: String(localized: "Unavailable [Integrations]"), tone: .neutral)
        }
    }

    static func originLabel(_ origin: IntegrationOrigin) -> String? {
        switch origin {
        case .builtinService, .builtinExtension: String(localized: "Built-in [Integrations]")
        case .installedExtension: String(localized: "Extension [Integrations]")
        case .configuredExtension: String(localized: "Configured [Integrations]")
        case .standaloneChannel: String(localized: "Channel [Integrations]")
        case .standaloneConnector: String(localized: "Connector [Integrations]")
        case .standalonePushSource: String(localized: "Push source [Integrations]")
        case .standaloneSubscription: String(localized: "Subscription [Integrations]")
        case .unknown: nil
        }
    }

    static func capabilityLabel(_ capability: IntegrationFilterCapability) -> String? {
        switch capability {
        case .channels: String(localized: "Chat channels [Integrations Filter]")
        case .data: String(localized: "Data sources [Integrations Filter]")
        case .tools: String(localized: "Tools & appearance [Integrations Filter]")
        case .unknown: nil
        }
    }

    static func symbol(for item: IntegrationCatalogItem) -> String {
        switch item.ref.kind {
        case .channel: Theme.Icon.channels
        case .connector: Theme.Icon.connectors
        case .extension: Theme.Icon.plugins
        case .pushSource, .subscription: Theme.Icon.subscriptions
        case .service:
            switch item.ref.id.rawValue {
            case "mail": Theme.Icon.mail
            case "feishu-bot", "lark": Theme.Icon.chatBot
            default: Theme.Icon.integrations
            }
        case .unknown: Theme.Icon.integrations
        }
    }

    static func brand(for ref: IntegrationRef) -> String? {
        switch ref.id.rawValue {
        case "feishu", "feishu-bot", "lark", "lark_agent": Theme.Brand.lark
        case "telegram": Theme.Brand.telegram
        default: nil
        }
    }

    static func subtitle(for item: IntegrationCatalogItem) -> String {
        if let issues = item.capabilityAvailability?.filter({ $0.availability.state != .available }), !issues.isEmpty {
            let parts = issues.compactMap { entry -> String? in
                guard let name = capabilityLabel(entry.capability) else { return nil }
                let state = status(for: entry.availability).text
                return String(localized: "\(name): \(state) [Integrations]")
            }
            if !parts.isEmpty { return parts.joined(separator: " · ") }
        }
        if isPersonaAppRef(item.ref) {
            return String(localized: "Works automatically across your Persona apps. [Integrations]")
        }
        let labels = item.capabilities.compactMap(capabilityLabel)
        return labels.joined(separator: " · ")
    }

    static func subscriptionAlertText(_ alert: IntegrationSubscriptionAlert) -> (badge: String, detail: String, tone: IntegrationStatusTone) {
        let stateText: String
        switch alert.state {
        case .failing: stateText = String(localized: "Failing [Integrations Alert]")
        case .needsRecipe: stateText = String(localized: "Needs setup [Integrations]")
        case .rateLimited: stateText = String(localized: "Rate limited [Integrations]")
        case .notConnected: stateText = String(localized: "Not connected [Integrations]")
        case .unknown: stateText = String(localized: "Needs attention [Integrations Alert]")
        }
        let tone: IntegrationStatusTone = alert.state == .failing ? .danger : .caution
        let badge = alert.count > 1 ? String(localized: "\(alert.count) alerts [Integrations Alert]") : stateText
        let label = alert.label?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        let message = alert.message?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        let detail: String
        if !label.isEmpty, !message.isEmpty {
            detail = "\(label): \(message)"
        } else if !label.isEmpty {
            detail = "\(label) · \(stateText)"
        } else if !message.isEmpty {
            detail = message
        } else {
            detail = stateText
        }
        return (badge, detail, tone)
    }

    static func relationshipIssueText(_ issue: IntegrationRelationshipIssue) -> String? {
        switch issue {
        case .ambiguousOwner: String(localized: "Owned by more than one integration. Review its sections carefully. [Integrations]")
        case .ownerMissing: String(localized: "Its owning integration is missing on this assistant. [Integrations]")
        case .ownerUnavailable: String(localized: "Its owning integration is currently unavailable. [Integrations]")
        case .ownerConflict: String(localized: "Conflicts with another integration on this assistant. [Integrations]")
        case .unknown: nil
        }
    }

    static func sourceErrors(in availability: [IntegrationSourceAvailability]) -> [String] {
        availability.compactMap { entry in
            guard entry.availability.reason == .readFailed else { return nil }
            if entry.source == .service, entry.ref?.id.rawValue == "mail" {
                return String(localized: "Mail [Mail Views 730752]")
            }
            if entry.source == .service, entry.ref?.id.rawValue == "feishu-bot" {
                return String(localized: "Lark Bot")
            }
            switch entry.source {
            case .extensions: return String(localized: "Extensions")
            case .channels: return String(localized: "Channels")
            case .connectors: return String(localized: "Connectors")
            case .subscriptions: return String(localized: "Inbox Sources")
            case .service: return String(localized: "Built-in [Integrations]")
            case .unknown: return nil
            }
        }
    }

    static func isSectionReadable(_ section: IntegrationSection) -> Bool {
        if case .unknown = section.availability.state { return false }
        return section.availability.state != .moduleOff && section.availability.reason != .readFailed
    }

    static func isSectionEditable(_ section: IntegrationSection) -> Bool {
        isSectionReadable(section) && section.edit == .settings && section.availability.state != .readOnly
    }

    static func sectionTitle(_ kind: IntegrationSectionKind) -> String? {
        switch kind {
        case .connection: String(localized: "Account & connection [Integrations Section]")
        case .conversationAndPush: String(localized: "Chat & delivery [Integrations Section]")
        case .inboxAndSync: String(localized: "Inbox & sync [Integrations Section]")
        case .externalSources: String(localized: "External sources [Integrations Section]")
        case .extensionConfiguration: String(localized: "Extension settings [Integrations Section]")
        case .informationAccess: String(localized: "Information access [Integrations Section]")
        case .lifecycle: String(localized: "Extension management [Integrations Section]")
        case .unknown: nil
        }
    }

    static func sectionSymbol(_ kind: IntegrationSectionKind) -> String {
        switch kind {
        case .connection: Theme.Icon.connectors
        case .conversationAndPush: Theme.Icon.channels
        case .inboxAndSync, .externalSources: Theme.Icon.subscriptions
        case .extensionConfiguration: Theme.Icon.options
        case .informationAccess: Theme.Icon.permissions
        case .lifecycle: Theme.Icon.plugins
        case .unknown: Theme.Icon.integrations
        }
    }

    static func configurationGroupTitle(_ group: IntegrationConfigurationGroup) -> String? {
        switch group {
        case .connection: String(localized: "Connection [Integrations Config Group]")
        case .channel: String(localized: "Channel [Integrations Config Group]")
        case .inbox: String(localized: "Inbox [Integrations Config Group]")
        case .advanced: String(localized: "Advanced")
        case .general: String(localized: "General [Integrations Config Group]")
        case .unknown: nil
        }
    }

    static func failureMessage(_ failure: IntegrationFailure) -> String {
        switch failure {
        case .unknownManager:
            String(localized: "This assistant wasn't found on the hub. [Integrations Error]")
        case .offline:
            String(localized: "This assistant is offline. Reconnect it and try again. [Integrations Error]")
        case .scopeMismatch:
            String(localized: "The response didn't match the selected assistant. [Integrations Error]")
        case .unsupportedResource:
            String(localized: "This integration doesn't support editing here. [Integrations Error]")
        case .invalidHubURL:
            String(localized: "The hub address isn't valid. [Integrations Error]")
        case .invalidDraft:
            String(localized: "Your changes couldn't be encoded. Review the form and try again. [Integrations Error]")
        case .invalidResponse:
            String(localized: "The hub returned an unexpected response. [Integrations Error]")
        case .transport:
            String(localized: "Couldn't reach the hub. Check your connection and try again. [Integrations Error]")
        case .http(let status, _, let message):
            if let message, !message.isEmpty {
                message
            } else {
                String(localized: "The hub refused this request (HTTP \(status)). [Integrations Error]")
            }
        }
    }

    static func legacyDomainTitle(_ domain: LegacyIntegrationDomain) -> String {
        switch domain {
        case .channels: String(localized: "Channels")
        case .connectors: String(localized: "Connectors")
        case .subscriptions: String(localized: "Inbox Sources")
        case .extensions: String(localized: "Extensions")
        }
    }

    static func legacyDomainSymbol(_ domain: LegacyIntegrationDomain) -> String {
        switch domain {
        case .channels: Theme.Icon.channels
        case .connectors: Theme.Icon.connectors
        case .subscriptions: Theme.Icon.subscriptions
        case .extensions: Theme.Icon.plugins
        }
    }

    static func legacyDomainPage(_ domain: LegacyIntegrationDomain) -> SettingsPage {
        switch domain {
        case .channels: .channels
        case .connectors: .connectors
        case .subscriptions: .inboxSources
        case .extensions: .plugins
        }
    }

    /// Maps a section or legacy item reference to its owning legacy SettingsPage for non-editor flows
    /// (sign-in, binding, external sources, lifecycle, info access).
    static func owningPage(for ref: IntegrationRef, sectionKind: IntegrationSectionKind? = nil, manager: String?) -> SettingsPage? {
        switch ref.kind {
        case .extension:
            return .plugin(ref.id.rawValue, manager: manager)
        case .channel:
            return .channel(ref.id.rawValue, manager: manager)
        case .connector:
            if ref.id.rawValue == "feishu" || ref.id.rawValue == "lark" {
                return .feishu(manager: manager)
            }
            return .connector(ref.id.rawValue, manager: manager)
        case .service:
            switch ref.id.rawValue {
            case "mail": return .mail
            case "feishu-bot": return .feishuBot
            case "lark": return .feishu(manager: manager)
            default: return nil
            }
        case .pushSource, .subscription:
            if sectionKind == .inboxAndSync { return .inboxSources }
            return .subscriptions(state: nil, manager: manager)
        case .unknown:
            return nil
        }
    }

    static func legacyRowName(_ row: LegacyIntegrationRow) -> String {
        if let name = row.fields["name"]?.string?.trimmingCharacters(in: .whitespacesAndNewlines), !name.isEmpty {
            return name
        }
        if let title = row.fields["title"]?.string?.trimmingCharacters(in: .whitespacesAndNewlines), !title.isEmpty {
            return title
        }
        return row.id.rawValue
    }

    static func legacyRowDestination(_ domain: LegacyIntegrationDomain, row: LegacyIntegrationRow, manager: String?) -> SettingsPage {
        switch domain {
        case .extensions: .plugin(row.id.rawValue, manager: manager)
        case .channels: .channel(row.id.rawValue, manager: manager)
        case .connectors: .connector(row.id.rawValue, manager: manager)
        case .subscriptions: .inboxSources
        }
    }
}

// MARK: - Channel routing editor pure helpers

nonisolated struct ChannelFeatureRowState: Identifiable, Equatable, Sendable {
    var id: String
    var title: String
    var description: String?
    var enabled: Bool
}

nonisolated enum ChannelTargetKindSelection: Equatable, Sendable {
    case main
    case new
    case conversation(machineID: String, sessionID: String, title: String?)
    case agent(title: String?)

    var tag: String {
        switch self {
        case .main: "main"
        case .new: "new"
        case .conversation(let machineID, let sessionID, _): "c:\(machineID)/\(sessionID)"
        case .agent: "agent"
        }
    }

    var destination: ChannelDestination? {
        switch self {
        case .main: .main
        case .new: .new
        case .conversation(let machineID, let sessionID, _): .conversation(machineID: machineID, sessionID: sessionID)
        case .agent: nil
        }
    }

    static func fromTag(_ tag: String) -> ChannelDestination? {
        switch tag {
        case "main": return .main
        case "new": return .new
        default:
            guard tag.hasPrefix("c:") else { return nil }
            let rest = tag.dropFirst(2)
            guard let slash = rest.firstIndex(of: "/") else { return nil }
            let machine = String(rest[..<slash])
            let session = String(rest[rest.index(after: slash)...])
            guard !machine.isEmpty, !session.isEmpty else { return nil }
            return .conversation(machineID: machine, sessionID: session)
        }
    }
}

/// Decoded snapshot of a channel's saved routing settings, separate from any unsaved draft patch.
nonisolated struct ChannelSettingsSnapshot: Equatable, Sendable {
    var name: String
    var enabled: Bool
    var savedTarget: ChannelTargetKindSelection
    var targetOverrideMode: String?
    var threadMode: ChannelThreadMode?
    var supportsThreadMode: Bool
    var threadIdleHours: Int?
    var supportsThreadIdleHours: Bool
    var features: [ChannelFeatureRowState]

    init(settings: IntegrationSettings) {
        let fields = settings.fields
        name = fields["name"]?.string?.isEmpty == false ? fields["name"]!.string! : settings.ref.id.rawValue
        enabled = fields["enabled"]?.bool ?? true
        if let targetObj = fields["target"]?.object {
            let kind = targetObj["kind"]?.string ?? "main"
            switch kind {
            case "new": savedTarget = .new
            case "conversation":
                savedTarget = .conversation(
                    machineID: targetObj["machine_id"]?.string ?? "",
                    sessionID: targetObj["session_id"]?.string ?? "",
                    title: targetObj["title"]?.string
                )
            case "agent": savedTarget = .agent(title: targetObj["title"]?.string)
            default: savedTarget = .main
            }
        } else {
            savedTarget = .main
        }
        targetOverrideMode = fields["target_override"]?["mode"]?.string
        if let rawThreadMode = fields["thread_mode"]?.string {
            supportsThreadMode = true
            threadMode = ChannelThreadMode(rawValue: rawThreadMode)
        } else {
            supportsThreadMode = fields["thread_mode"] != nil
            threadMode = nil
        }
        if let hours = fields["thread_idle_hours"]?.int {
            supportsThreadIdleHours = true
            threadIdleHours = hours
        } else if let hoursDouble = fields["thread_idle_hours"]?.double {
            supportsThreadIdleHours = true
            threadIdleHours = Int(hoursDouble)
        } else {
            supportsThreadIdleHours = fields["thread_idle_hours"] != nil
            threadIdleHours = nil
        }
        var parsedFeatures: [ChannelFeatureRowState] = []
        if let array = fields["features"]?.array {
            for item in array {
                guard let obj = item.object, let id = obj["id"]?.string, !id.isEmpty else { continue }
                let title = obj["title"]?.string?.isEmpty == false ? obj["title"]!.string! : id
                let on = obj["on"]?.bool ?? false
                parsedFeatures.append(.init(id: id, title: title, description: obj["description"]?.string, enabled: on))
            }
        } else if let map = fields["features"]?.object {
            for key in map.keys.sorted() {
                if case .bool(let on) = map[key] {
                    parsedFeatures.append(.init(id: key, title: key, description: nil, enabled: on))
                }
            }
        }
        features = parsedFeatures
    }

    static func targetOverrideDescription(_ mode: String) -> String {
        switch mode {
        case "groups_and_topics":
            String(localized: "Active routing override: messages are grouped by chat and topic instead of the saved default destination. [Integrations Channel]")
        case "topics":
            String(localized: "Active routing override: messages follow each topic thread instead of the saved default destination. [Integrations Channel]")
        case "threads":
            String(localized: "Active routing override: messages follow each thread instead of the saved default destination. [Integrations Channel]")
        default:
            String(localized: "Active routing override: this channel currently overrides the saved default destination. [Integrations Channel]")
        }
    }

    static func threadModeTitle(_ mode: ChannelThreadMode) -> String {
        switch mode {
        case .channelDefault: String(localized: "Channel default [Integrations Channel]")
        case .perGroupAndTopic: String(localized: "Per group & topic [Integrations Channel]")
        case .perTopic: String(localized: "Per topic [Integrations Channel]")
        }
    }

    /// Merges a local channel routing patch onto a refreshed server snapshot for conflict resolution.
    static func mergeDraft(_ localDraft: ChannelRoutingEdit, onto latest: IntegrationSettings) -> ChannelRoutingEdit {
        let latestSnapshot = ChannelSettingsSnapshot(settings: latest)
        var merged = localDraft
        if merged.enabled == latestSnapshot.enabled { merged.enabled = nil }
        if let target = merged.target, target == latestSnapshot.savedTarget.destination { merged.target = nil }
        if merged.threadMode == latestSnapshot.threadMode { merged.threadMode = nil }
        if merged.threadIdleHours == latestSnapshot.threadIdleHours { merged.threadIdleHours = nil }
        if let localFeatures = merged.features {
            let latestMap = Dictionary(uniqueKeysWithValues: latestSnapshot.features.map { ($0.id, $0.enabled) })
            let kept = localFeatures.filter { latestMap[$0.key] != $0.value }
            merged.features = kept.isEmpty ? nil : kept
        }
        // Keep the user's explicit local edits even if a field now matches latest, when nothing else remains,
        // so resolving via `.merge` never yields a completely empty patch unexpectedly.
        if merged == ChannelRoutingEdit() { return localDraft }
        return merged
    }
}

// MARK: - Extension configuration editor pure helpers

/// Pure helpers for full extension configuration editing and 3-way conflict merging.
/// Always preserves the full configuration dictionary including fields outside visible groups.
nonisolated enum ExtensionConfigMerge {
    /// Decodes the extension's `form.fields` schema from `IntegrationSettings.fields`, returning `[]` when absent.
    static func decodeFormFields(from settings: IntegrationSettings) -> [ExtensionField] {
        guard let formFields = settings.fields["form"]?["fields"],
              let data = try? JSON.encoder.encode(formFields),
              let decoded = try? JSON.decoder.decode([ExtensionField].self, from: data) else {
            return []
        }
        return decoded
    }

    static func value(in config: [String: JSONValue], at path: [String]) -> JSONValue? {
        guard let first = path.first else { return nil }
        var current: JSONValue = .object(config)
        for segment in path {
            guard case .object(let dict) = current, let next = dict[segment] else { return nil }
            current = next
        }
        _ = first
        return current
    }

    /// Returns a full copy of `config` with `value` written (or removed when `nil`) at `path`.
    static func setting(
        _ config: [String: JSONValue],
        at path: [String],
        to value: JSONValue?
    ) -> [String: JSONValue] {
        guard let head = path.first else { return config }
        var copy = config
        if path.count == 1 {
            if let value {
                copy[head] = value
            } else {
                copy.removeValue(forKey: head)
            }
            return copy
        }
        let child = copy[head]?.object ?? [:]
        let updated = setting(child, at: Array(path.dropFirst()), to: value)
        if updated.isEmpty {
            copy.removeValue(forKey: head)
        } else {
            copy[head] = .object(updated)
        }
        return copy
    }

    /// 3-way merge for 409 `settings_moved` conflict recovery:
    /// Starts from `latestBase` (preserving remote edits on untouched keys), then replays every key
    /// added, changed or removed between `originalBase` and `localDraft`.
    static func threeWayMerge(
        originalBase: [String: JSONValue],
        localDraft: [String: JSONValue],
        latestBase: [String: JSONValue]
    ) -> [String: JSONValue] {
        var result = latestBase
        let allKeys = Set(originalBase.keys).union(localDraft.keys)
        for key in allKeys {
            let origVal = originalBase[key]
            let draftVal = localDraft[key]
            guard origVal != draftVal else { continue }
            if case .object(let origObj)? = origVal,
               case .object(let draftObj)? = draftVal,
               case .object(let latestObj)? = latestBase[key] {
                let mergedChild = threeWayMerge(originalBase: origObj, localDraft: draftObj, latestBase: latestObj)
                result[key] = .object(mergedChild)
            } else if let draftVal {
                result[key] = draftVal
            } else {
                result.removeValue(forKey: key)
            }
        }
        return result
    }

    /// Keys changed remotely between `originalBase` and `latestBase`, for concise conflict review.
    static func remoteChangedKeys(
        originalBase: [String: JSONValue],
        latestBase: [String: JSONValue]
    ) -> [String] {
        let keys = Set(originalBase.keys).union(latestBase.keys)
        return keys.filter { originalBase[$0] != latestBase[$0] }.sorted()
    }
}
#endif
