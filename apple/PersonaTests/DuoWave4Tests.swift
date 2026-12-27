import Foundation
import Testing
@testable import Persona
import PersonaWire

@Suite("Duo Wave 4 Settings & Capabilities Parity")
@MainActor
struct DuoWave4Tests {
    private func makeMachine(_ extra: String = "") throws -> Machine {
        let json = "{\"id\":\"m1\",\"name\":\"Mac mini\",\"kind\":\"local\",\"online\":true\(extra)}"
        return try JSONDecoder().decode(Machine.self, from: Data(json.utf8))
    }

    @Test("EngineSelectionModel supports multi-host toggle and default selection")
    func multiHostSelectionAndDefault() throws {
        let machine = try makeMachine(",\"engine\":\"herdr\",\"engine_hosts\":[\"herdr\"],\"engine_default\":\"herdr\",\"engines\":[{\"id\":\"herdr\",\"name\":\"herdr\",\"available\":true},{\"id\":\"orca\",\"name\":\"Orca\",\"available\":true},{\"id\":\"paseo\",\"name\":\"Paseo\",\"available\":true}]")
        #expect(EngineSelectionModel.supportsMultiHost(machine, pairing: false))
        #expect(!EngineSelectionModel.supportsMultiHost(machine, pairing: true))

        let model = EngineSelectionModel(machine: machine, pairing: false, deps: .init(api: { nil }, updated: { _ in }))
        model.setMultiMode(true)
        #expect(model.selectedHosts == ["herdr"])
        #expect(model.defaultHost == "herdr")
        #expect(!model.canSaveMultiHost(on: machine))

        model.toggleHost("orca")
        #expect(model.selectedHosts == ["herdr", "orca"])
        #expect(model.orderedSelectedHosts(on: machine) == ["herdr", "orca"])
        #expect(model.canSaveMultiHost(on: machine))

        model.setDefaultHost("orca")
        #expect(model.defaultHost == "orca")

        model.toggleHost("orca")
        #expect(model.selectedHosts == ["herdr"])
        #expect(model.defaultHost == "herdr")
    }

    @Test("ScheduledTask preserves fractional-second nextRunRaw, forwards verbatim on skipNext, and encodes tags")
    func scheduledTaskSkipNextAndTags() async throws {
        let preciseNextRun = "2026-12-27T09:00:00.123456Z"
        let json = """
        {
          "id": "task_1",
          "title": "Morning Brief",
          "prompt": "Summarize today",
          "repeat": "daily",
          "time": "09:00",
          "enabled": true,
          "next_run": "\(preciseNextRun)",
          "can_skip_next": true,
          "tags": ["daily", "briefing"]
        }
        """
        let task = try JSON.decoder.decode(APIClient.ScheduledTask.self, from: Data(json.utf8))
        #expect(task.canSkipNext == true)
        #expect(task.nextRunRaw == preciseNextRun)
        #expect(task.skipNextAt == nil)
        #expect(task.tags == ["daily", "briefing"])

        // Encode round-trip preserves tags.
        let encoded = try JSONEncoder().encode(task)
        let roundTripped = try JSONSerialization.jsonObject(with: encoded) as? [String: Any]
        #expect(roundTripped?["tags"] as? [String] == ["daily", "briefing"])

        // AssistantRoutinesModel.skipNext forwards nextRunRaw verbatim (fractional seconds intact).
        let hub = FakeHub()
        var capturedAt: String?
        hub.on("GET", "/api/v1/assistant/tasks", json: #"{"tasks":[\#(json)]}"#)
        hub.on("GET", "/api/v1/assistant/runs", json: #"{"runs":[]}"#)
        hub.on("POST", "/api/v1/assistant/tasks/task_1/skip-next") { req in
            if let body = req.body,
               let dict = try? JSONSerialization.jsonObject(with: body) as? [String: Any] {
                capturedAt = dict["at"] as? String
            }
            let updated = """
            {
              "task": {
                "id": "task_1",
                "title": "Morning Brief",
                "prompt": "Summarize today",
                "repeat": "daily",
                "time": "09:00",
                "enabled": true,
                "next_run": "\(preciseNextRun)",
                "can_skip_next": true,
                "skip_next_at": "\(preciseNextRun)",
                "skip_next_token": "tok_xyz",
                "tags": ["daily", "briefing"]
              }
            }
            """
            return Data(updated.utf8)
        }
        let routines = AssistantRoutinesModel(deps: .init(api: { hub.client }, report: { _ in }, toast: { _ in }, open: { _ in }))
        await routines.load()
        await routines.skipNext(routines.tasks[0])
        #expect(capturedAt == preciseNextRun)
        #expect(routines.tasks[0].skipNextToken == "tok_xyz")
    }

    @Test("UsageWindows.remainingPercent clamps cleanly to 0...100")
    func remainingPercentBounds() {
        #expect(UsageWindows.remainingPercent(25) == 75)
        #expect(UsageWindows.remainingPercent(0) == 100)
        #expect(UsageWindows.remainingPercent(100) == 0)
        #expect(UsageWindows.remainingPercent(135) == 0)
        #expect(UsageWindows.remainingPercent(-10) == 100)
    }

    @Test("NavigationLayout defaults to Merged sidebar on unfolded regular width and keeps compact outer Tab Bar")
    func navigationLayoutDuoResolution() {
        #expect(NavigationLayout.effective(picked: "", regular: true) == .sidebar)
        #expect(NavigationLayout.effective(picked: "", regular: false) == .tabs)
        #expect(NavigationLayout.effective(picked: NavigationLayout.separate.rawValue, regular: true) == .separate)
    }
}
