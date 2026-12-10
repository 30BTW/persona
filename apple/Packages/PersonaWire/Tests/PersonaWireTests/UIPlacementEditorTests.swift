import Foundation
import PersonaWire
import Testing

@MainActor struct UIPlacementEditorTests {
    private let entry = UIPlacementID("core/conversation.terminal")
    private let regionID = UIPlacementRegionID("core/conversation.header")
    private let owner = UIPlacementOwnerRef(kind: .hubPublic, hubScope: "example-hub", managerId: UIPlacementManagerID("layout"))
    private let binding = UIPlacementBinding(hosts: ["ios", "macos"])

    @Test(arguments: AppleUIPlacementScope.allCases)
    func adoptsOnlyTheCurrentClientAndRestoresItsInheritedVisibility(scope: AppleUIPlacementScope) async throws {
        let reader = reader(for: scope)
        let initial = layout("before")
        let target = UIPlacementTarget(scope: UIPlacementScope(scope.rawValue), regionId: regionID, id: entry)
        var confirmed = initial
        confirmed.revision = UIPlacementRevision("saved")
        confirmed.baseline = [bucket(scope.rawValue, binding: binding, visibility: .more)]
        confirmed.overrides = [bucket(scope.rawValue, visibility: .hidden), bucket("web:regular", visibility: .pinned)]
        var restored = confirmed
        restored.revision = UIPlacementRevision("restored")
        restored.overrides.removeFirst()
        let receipts = [confirmed, restored]
        var patches: [UIPlacementPatch] = []
        await reader.hello(hello, write: { patch in
            patches.append(patch)
            return try JSON.encoder.encode(UIPlacementReceipt(layout: receipts[patches.count - 1]))
        }) { try document(initial) }?.value

        #expect(reader.editor(for: entry).status == .ready)
        #expect(!reader.editor(for: entry).hasOverride)
        await reader.edit(.setVisibility(.hidden), entry: entry)
        let patch = try #require(patches.first)
        #expect(patch.owner == owner)
        #expect(patch.revision == initial.revision)
        #expect(patch.operations == [
            .adoptRecommendation(.init(revision: initial.revision, recommendationDigest: "digest",
                                       confirmed: [.init(target: target, leaf: .binding)])),
            .setVisibility(.init(target: target, visibility: .hidden))
        ])
        #expect(try JSON.decoder.decode(UIPlacementPatch.self, from: JSON.encoder.encode(patch)) == patch)
        #expect(reader.editor(for: entry).visibility == .hidden)
        #expect(reader.editor(for: entry).hasOverride)
        for other in AppleUIPlacementScope.allCases where other != scope {
            let projection = UIPlacementProjection(layout: confirmed, recommendation: recommendation, scope: other, region: region)
            #expect(projection.entries.isEmpty)
        }

        await reader.edit(.restoreDefault, entry: entry)
        #expect(patches.count == 2)
        #expect(patches.last?.revision == confirmed.revision)
        #expect(patches.last?.operations == [.clearOverride(.init(target: target, leaf: .visibility))])
        #expect(reader.editor(for: entry).visibility == .more)
        #expect(!reader.editor(for: entry).hasOverride)
    }

    @Test(arguments: [(409, ""), (400, "recommendation_conflict"), (400, "revision_conflict")])
    func conflictsRereadOnceWithoutReplaying(status: Int, code: String) async throws {
        let reader = reader(for: .iPhone)
        var reads = 0
        var patches: [UIPlacementPatch] = []
        await reader.hello(hello, write: { patch in
            patches.append(patch)
            throw UIPlacementReader.HTTPFailure(status: status, code: code)
        }) {
            reads += 1
            return try document(layout("rev-\(reads)", baseline: [bucket("global", binding: binding, visibility: reads == 1 ? .more : .pinned)]))
        }?.value

        await reader.edit(.setVisibility(.hidden), entry: entry)
        #expect(reads == 2)
        #expect(patches.count == 1)
        #expect(reader.editor(for: entry).visibility == .pinned)
        #expect(reader.editor(for: entry).feedback == .conflict)
        #expect(reader.editor(for: entry).status == .ready)
        await reader.edit(.setVisibility(.hidden), entry: entry)
        #expect(patches.last?.revision == UIPlacementRevision("rev-2"))
    }

    @Test func legacyAndOfflineAreReadOnlyAndKeepTheLastCanonicalPlacement() async throws {
        let reader = reader(for: .iPad)
        var reads = 0
        var writes = 0
        let legacy = UIPlacementHello(features: [], owner: nil)
        let offline = UIPlacementHello(features: [], owner: owner)
        let initial = layout("accepted", baseline: [bucket("global", binding: binding, visibility: .more)])
        let read: UIPlacementReader.Read = {
            reads += 1
            if reads == 2 { throw UIPlacementReader.HTTPFailure(status: 503) }
            return try document(initial)
        }
        let write: UIPlacementReader.Write = { _ in
            writes += 1
            throw UIPlacementReader.HTTPFailure(status: 503)
        }
        #expect(reader.hello(legacy, write: write, read: read) == nil)
        #expect(reader.editor(for: entry).status == .legacyHub)
        await reader.edit(.setVisibility(.hidden), entry: entry)
        #expect(reads == 0 && writes == 0)

        await reader.hello(hello, write: write, read: read)?.value
        await reader.edit(.setVisibility(.hidden), entry: entry)
        #expect(reader.editor(for: entry).visibility == .more)
        #expect(reader.editor(for: entry).status == .unavailable)
        #expect(reader.editor(for: entry).canRetry)
        await reader.edit(.setVisibility(.pinned), entry: entry)
        #expect(reads == 1 && writes == 1)

        await reader.hello(hello, write: write, read: read)?.value
        #expect(reader.editor(for: entry).status == .unavailable)
        #expect(reader.editor(for: entry).visibility == .more)
        #expect(reader.hello(offline, write: write, read: read) == nil)
        #expect(reader.editor(for: entry).status == .unavailable)
        let event = UIPlacementInvalidation(owner: owner, revision: initial.revision)
        await reader.invalidate(event)?.value
        #expect(reader.editor(for: entry).status == .ready)
        #expect(reads == 3)
    }

    @Test func inFlightWritesSerializeAndIgnoreTheReceiptAfterPairingChanges() async throws {
        let reader = reader(for: .mac)
        let initial = layout("accepted", baseline: [bucket("global", binding: binding, visibility: .pinned)])
        var final = initial
        final.revision = UIPlacementRevision("committed")
        final.overrides = [bucket("macos:regular", visibility: .hidden)]
        let encoded = try JSON.encoder.encode(UIPlacementReceipt(layout: final))
        let (starts, started) = AsyncStream.makeStream(of: Void.self)
        var finish: CheckedContinuation<Data, Never>?
        var writes = 0
        await reader.hello(hello, write: { _ in
            writes += 1
            return await withCheckedContinuation {
                finish = $0
                started.yield()
            }
        }) { try document(initial) }?.value
        let writing = Task { await reader.edit(.setVisibility(.hidden), entry: entry) }
        var iterator = starts.makeAsyncIterator()
        await iterator.next()
        #expect(reader.editor(for: entry).status == .saving)
        #expect(reader.editor(for: entry).visibility == .pinned)
        await reader.edit(.setVisibility(.more), entry: entry)
        #expect(writes == 1)

        reader.reset()
        finish?.resume(returning: encoded)
        await writing.value
        #expect(reader.editor(for: entry).status == .loading)
        #expect(reader.editor(for: entry).visibility == nil)
    }

    private var hello: UIPlacementHello { UIPlacementHello(features: [UIPlacementHello.feature], owner: owner) }
    private var region: UIPlacementRegion { UIPlacementRegion(id: regionID, entries: [entry]) }
    private var recommendation: UIPlacementRecommendation {
        UIPlacementRecommendation(digest: "digest", baseline: [bucket("global", binding: binding, visibility: .more)])
    }

    private func reader(for scope: AppleUIPlacementScope) -> UIPlacementReader { UIPlacementReader(scope: scope, region: region) }

    private func layout(_ revision: String, baseline: [UIPlacementBucket] = []) -> UIPlacementLayout {
        UIPlacementLayout(owner: owner, revision: UIPlacementRevision(revision), baseline: baseline)
    }

    private func bucket(_ scope: String, binding: UIPlacementBinding? = nil, visibility: UIPlacementVisibility) -> UIPlacementBucket {
        UIPlacementBucket(scope: UIPlacementScope(scope), regionId: regionID,
                          entries: [UIPlacementEntry(id: entry, binding: binding, visibility: visibility)])
    }

    private func document(_ layout: UIPlacementLayout) throws -> Data {
        try JSON.encoder.encode(Document(layout: layout, recommendation: recommendation))
    }

    private struct Document: Encodable {
        let layout: UIPlacementLayout
        let recommendation: UIPlacementRecommendation
    }
}
