import Foundation
import Observation

/// API entries for quick prompts and triage templates; a contribution id is unique only within its extension.
nonisolated struct ExtensionTextTemplate: Codable, Hashable, Sendable, Identifiable {
    var owner: String
    var ownerName: String
    var contributionID: String
    var title: String
    var text: String
    var id: String { owner + "/" + contributionID }

    enum CodingKeys: String, CodingKey {
        case owner = "extension", ownerName = "extension_name", contributionID = "id", title, text
    }
}

extension APIClient {
    func extensionPrompts() async throws -> [ExtensionTextTemplate] {
        struct Answer: Decodable { var prompts: [ExtensionTextTemplate] }
        let answer: Answer = try await get(extensionPath("/-/prompts"))
        return answer.prompts
    }

    func extensionTriageTemplates() async throws -> [ExtensionTextTemplate] {
        struct Answer: Decodable { var templates: [ExtensionTextTemplate] }
        let answer: Answer = try await get(extensionPath("/-/triage-templates"))
        return answer.templates
    }
}

nonisolated struct ExtensionTextSource: Hashable, Sendable {
    var group: String
    var features: Set<String>
    var hub: String? = nil
    var active = true
}

/// The quick prompts and triage templates every input field of a hub shows (#41159): one copy per hub and manager, read
/// again only once `ExtensionDeclarations` says it is stale, and one read at a time, shared by the fields that ask
/// meanwhile. A read with either half failed keeps no copy.
final class SharedExtensionTexts {
    static let shared = SharedExtensionTexts()

    struct Copy {
        var prompts: [ExtensionTextTemplate]?
        var templates: [ExtensionTextTemplate]?
    }

    private let maxAge: Duration
    private let revision: () -> Int
    private var copies: [String: (stamp: ExtensionDeclarations.Stamp, copy: Copy)] = [:]
    private var reads: [String: (revision: Int, read: Task<Copy, Never>)] = [:]

    /// `revision`: what says a copy is stale (tests count their own).
    init(maxAge: Duration = ExtensionDeclarations.maxAge, revision: @escaping () -> Int = { ExtensionDeclarations.revision }) {
        self.maxAge = maxAge
        self.revision = revision
    }

    func read(_ api: APIClient) async -> Copy {
        let key = ExtensionDeclarations.key(api)
        let currentRevision = revision()
        if let kept = copies[key], ExtensionDeclarations.isFresh(kept.stamp, revision: currentRevision, maxAge: maxAge) { return kept.copy }
        if let running = reads[key], running.revision == currentRevision { return await running.read.value }
        let stamp = ExtensionDeclarations.stamp(revision: currentRevision)
        let read = Task {
            async let prompts = try? api.extensionPrompts()
            async let templates = try? api.extensionTriageTemplates()
            return await Copy(prompts: prompts, templates: templates)
        }
        reads[key] = (currentRevision, read)
        let copy = await read.value
        if reads[key]?.read == read { reads[key] = nil }
        if stamp.revision == revision(), copy.prompts != nil, copy.templates != nil { copies[key] = (stamp, copy) }
        return copy
    }
}

/// Prompts of the hub the current input field belongs to, not carried across groups; a failed read keeps the last result from the same source.
@Observable final class ExtensionTextContributions {
    private(set) var prompts: [ExtensionTextTemplate] = []
    private(set) var templates: [ExtensionTextTemplate] = []
    @ObservationIgnored private var source: String?
    @ObservationIgnored private var generation = 0
    @ObservationIgnored private let shared: SharedExtensionTexts

    init(shared: SharedExtensionTexts = .shared) { self.shared = shared }

    func load(api: APIClient?) async {
        generation += 1
        let mine = generation
        guard let api else { return }
        let next = api.group + "|" + api.config.url.absoluteString
        if next != source {
            source = next
            prompts = []
            templates = []
        }
        guard api.extensionsAPI else {
            prompts = []
            templates = []
            return
        }
        let copy = await shared.read(api)
        guard mine == generation, !Task.isCancelled else { return }
        if let newPrompts = copy.prompts, newPrompts != prompts { prompts = newPrompts }
        if let newTemplates = copy.templates, newTemplates != templates { templates = newTemplates }
    }

    /// Each minute the shared copy is looked at; it goes to the hub only when stale (`SharedExtensionTexts`).
    func refreshWhileActive(api: APIClient?) async {
        await load(api: api)
        guard api?.extensionsAPI == true else { return }
        while !Task.isCancelled {
            try? await Task.sleep(for: .seconds(60))
            guard !Task.isCancelled else { return }
            await load(api: api)
        }
    }

    /// Filling the draft is the only action: the caller decides when to confirm replacing; nothing here sends a message or saves a rule.
    static func filling(_ template: ExtensionTextTemplate) -> String { template.text }
}
