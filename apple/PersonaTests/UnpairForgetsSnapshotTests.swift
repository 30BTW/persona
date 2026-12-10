import Foundation
import Testing
@testable import Persona
import PersonaWire

/// Disconnect and Forget Hub (`unpair`) forgets the lists the app saved for each hub's group too (#28380): the next hub
/// paired takes the first group again, and Demo Mode is in it, so either would restore the forgotten hub's machines,
/// Agents and cards at its next launch.
@MainActor
struct UnpairForgetsSnapshotTests {
    @Test func unpairingDeletesEveryGroupsSavedLists() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: "unpair-" + UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }
        let first = FakeHub(url: "https://first.invalid"), second = FakeHub(url: "https://second.invalid")
        let registry = HubRegistry(hubs: [PairedHub(config: first.client.config), PairedHub(config: second.client.config, group: "second")])
        let defaults = try #require(UserDefaults(suiteName: folder.lastPathComponent))
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(registry) }, hubSelectionDefaults: defaults)
        model.saveRegistryForTests = { _ in }
        let names = ["", "second"].map(AppModel.snapshotName)
        let saved = AppModel.DevSnapshot(machines: [Machine(id: "studio", name: "Studio", kind: "agent", online: true)],
                                         sessions: [], interactions: [], assistant: nil)
        await Task.detached { for name in names { StateCache.saveNow(name, saved, in: folder) } }.value
        let kept = { (name: String) in StateCache.load(name, as: AppModel.DevSnapshot.self, in: folder) != nil }
        #expect(names.allSatisfy(kept), "the lists were not saved to begin with")

        model.unpair()

        // The files go off the main actor: wait for them to go, a moment at most.
        for _ in 0..<50 where names.contains(where: kept) {
            try await Task.sleep(for: .milliseconds(40))
        }
        for name in names {
            #expect(!kept(name), "\(name) outlived Disconnect and Forget Hub")
        }
    }
}
