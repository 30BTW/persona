import Foundation

/// When the phone reads again what the hub's extensions declare for the apps (themes, quick prompts, triage templates)
/// and the extension list (#41159). They change only when an extension is installed, upgraded, uninstalled or switched,
/// or one of its contributions is switched. The hub pushes the first three (`extension_operation`), not the switches: a
/// switch made on another device shows at the next return to the app, or once a copy is `maxAge` old.
///
/// Coming back to the app, an operation that ended and a switch made on this phone make every copy stale at once.
@MainActor enum ExtensionDeclarations {
    /// Bumped by each of those; a copy read under an older one is read again.
    private(set) static var revision = 0
    /// How long a copy of the declarations is used without any of those.
    static let maxAge: Duration = .seconds(600)

    static func changed() { revision += 1 }

    /// When a copy was asked for: taken before the request, so a change while it is under way makes it stale.
    nonisolated struct Stamp: Equatable, Sendable {
        var revision: Int
        var at: ContinuousClock.Instant
    }

    static func stamp(revision: Int = ExtensionDeclarations.revision, at now: ContinuousClock.Instant = .now) -> Stamp {
        Stamp(revision: revision, at: now)
    }

    /// Whether a copy asked for at `stamp` may still be used at `now`.
    static func isFresh(_ stamp: Stamp?, revision: Int = ExtensionDeclarations.revision, maxAge: Duration = ExtensionDeclarations.maxAge,
                        at now: ContinuousClock.Instant = .now) -> Bool {
        guard let stamp else { return false }
        return stamp.revision == revision && now - stamp.at < maxAge
    }

    /// Where a copy is kept: the hub, its group and the manager the request goes to.
    nonisolated static func key(_ api: APIClient) -> String {
        api.group + "|" + api.config.url.absoluteString + "|" + (api.managerID ?? "")
    }
}

/// The extension list (`GET /api/v1/extensions`) for the readers that only look at it, the in-app tunnel at each hello
/// and voice (#41159): one copy per hub and manager, kept `maxAge`, read again once `ExtensionDeclarations` says an
/// extension changed. Settings pages read their own, always.
@MainActor final class ExtensionListCache {
    static let shared = ExtensionListCache()

    private let maxAge: Duration
    private let revision: () -> Int
    private var copies: [String: (stamp: ExtensionDeclarations.Stamp, list: [HubExtension])] = [:]
    private var reads: [String: (revision: Int, read: Task<[HubExtension], any Error>)] = [:]
    /// Counts `forget`s: a read under way at one keeps no copy.
    private var forgets = 0

    /// `revision`: what says a copy is stale (tests count their own).
    init(maxAge: Duration = .seconds(120), revision: @escaping () -> Int = { ExtensionDeclarations.revision }) {
        self.maxAge = maxAge
        self.revision = revision
    }

    /// The list, from the copy while it is fresh; one read at a time per hub, shared by whoever asks meanwhile. A failed
    /// read keeps no copy.
    func plugins(_ api: APIClient) async throws -> [HubExtension] {
        let key = ExtensionDeclarations.key(api)
        let currentRevision = revision()
        if let copy = copies[key], ExtensionDeclarations.isFresh(copy.stamp, revision: currentRevision, maxAge: maxAge) { return copy.list }
        if let running = reads[key], running.revision == currentRevision { return try await running.read.value }
        let stamp = ExtensionDeclarations.stamp(revision: currentRevision)
        let started = forgets
        let read = Task { try await api.plugins() }
        reads[key] = (currentRevision, read)
        defer { if reads[key]?.read == read { reads[key] = nil } }
        let list = try await read.value
        // A list with an extension still starting (just after the hub restarted, or one this phone just changed) is not
        // kept: in a few seconds it says something else, and voice takes only a running one.
        if started == forgets, stamp.revision == revision(), !list.contains(where: { $0.status == "starting" }) { copies[key] = (stamp, list) }
        return list
    }

    /// Drops the copies of `group` (nil: all), and its reads under way, for a reader that was told to ask again
    /// (`VoiceSupport.forget`): the next asker starts a read of its own.
    func forget(group: String?) {
        forgets += 1
        guard let group else { copies = [:]; reads = [:]; return }
        copies = copies.filter { !$0.key.hasPrefix(group + "|") }
        reads = reads.filter { !$0.key.hasPrefix(group + "|") }
    }
}
