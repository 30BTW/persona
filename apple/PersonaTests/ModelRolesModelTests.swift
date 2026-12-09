import Foundation
import PersonaWire
import Testing
@testable import Persona

@MainActor
struct ModelRolesModelTests {
    private static let path = "/api/v1/model-roles"

    @Test func offAndLegacySettingsNeverRequestRolesAndAnOptInRestoresSavedRoles() async {
        let hub = FakeHub()
        var setting: Bool?
        let model = ModelRolesModel { setting == true ? hub.client.manager("work") : nil }
        hub.on("GET", Self.path, json: #"{"revision":3,"roles":{"review":{"description":"Review a draft"}}}"#)

        for value in [nil, false] as [Bool?] {
            setting = value
            await model.load()
            await model.load(force: true)
            #expect(model.catalog == nil && model.error == nil)
        }
        #expect(hub.requests.isEmpty)

        setting = true
        await model.load()
        await model.load()
        #expect(hub.sent("GET", Self.path).count == 1)
        #expect(model.catalog?.roles["review"]?.description == "Review a draft")
        #expect(hub.sent("GET", Self.path).first?.headers[APIClient.managerHeader] == "work")

        setting = false
        model.reset()
        await model.load(force: true)
        #expect(model.catalog == nil)
        #expect(hub.requests.count == 1)
        setting = true
        await model.load()
        #expect(hub.requests.count == 2)
        #expect(model.catalog?.roles["review"]?.description == "Review a draft")
    }

    @Test func capCountsOnlyCustomRolesAndBuiltInCannotBeDeleted() async throws {
        let hub = FakeHub()
        let model = ModelRolesModel { hub.client }
        let roles = (1...12).map { #""role\#($0)":{"launcher":"runner"}"# }
        hub.on("GET", Self.path, json: #"{"revision":7,"roles":{"supervise":{},"# + roles.dropLast().joined(separator: ",") + "}}")
        await model.load()
        #expect(model.canAdd)
        let full = #"{"revision":8,"roles":{"supervise":{"built_in":true},"# + roles.joined(separator: ",") + "}}"
        hub.on("PUT", Self.path + "/role12", json: full)
        #expect(await model.save(id: "role12", input: Self.update(7)))
        #expect(!model.canAdd)
        #expect(model.catalog?.roles.count == 13)
        #expect(!(await model.save(id: "extra", input: Self.update(8))))
        #expect(!(await model.delete(id: "supervise", revision: 8)))
        #expect(!(await model.save(id: "renamed", input: Self.update(8, previousID: "supervise"))))
        #expect(hub.requests.count == 2)

        hub.on("PUT", Self.path + "/supervise", json: full)
        #expect(await model.save(id: "supervise", input: Self.update(8)))
        hub.on("DELETE", Self.path + "/role1", json: #"{"revision":9,"roles":{"supervise":{"built_in":true}}}"#)
        #expect(await model.delete(id: "role1", revision: 8))
        let deletion = try #require(hub.sent("DELETE", Self.path + "/role1").first)
        #expect(deletion.query["revision"] == "8")
    }

    @Test func roleWriteKeepsThePrimaryAndOrderedFallbacksAndUsesCatalogRevision() async throws {
        let hub = FakeHub()
        let model = ModelRolesModel { hub.client }
        hub.on("GET", Self.path, json: #"{"revision":5,"roles":{"review":{"launcher":"runner"}}}"#)
        let next = """
        {"revision":6,"roles":{"verify":{"launcher":"runner","candidates":[
            {"launcher":"runner","model":"deep","permission_mode":"default"},
            {"launcher":"backup","model":"fast","runtime":"local"}
        ],"display_name":"Verify","effective_resolved":{"model_name":"Deep"}}}}
        """
        hub.on("PUT", Self.path + "/verify", json: next)
        await model.load()
        var input = Self.update(5, previousID: "review")
        input.primary = ModelExecutionCandidate(launcher: "runner", model: "deep", permissionMode: "default")
        input.fallbacks = [.init(launcher: "backup", model: "fast", runtime: "local")]
        #expect(await model.save(id: "verify", input: input))
        let saved = try #require(hub.sent("PUT", Self.path + "/verify").first)
        let data = try #require(saved.body)
        let body = try #require(try JSONSerialization.jsonObject(with: data) as? [String: Any])
        #expect(body["revision"] as? Int == 5)
        #expect(body["previous_id"] as? String == "review")
        #expect(body["launcher"] as? String == "runner")
        let candidates = try #require(body["candidates"] as? [[String: String]])
        #expect(candidates.map { $0["launcher"] } == ["runner", "backup"])
        #expect(candidates.first?["permission_mode"] == "default")
        #expect(candidates.last?["runtime"] == "local")
        #expect(model.catalog?.roles["verify"]?.primary == input.primary)
        #expect(model.catalog?.roles["verify"]?.fallbacks == input.fallbacks)
        #expect(model.catalog?.roles["verify"]?.effectiveResolved?.modelName == "Deep")
        #expect(!(await model.delete(id: "verify", revision: 5)))
        #expect(model.writeError != nil)
        #expect(hub.sent("DELETE", Self.path + "/verify").isEmpty)
    }

    private static func update(_ revision: Int64, previousID: String? = nil) -> ModelRoleUpdate {
        ModelRoleUpdate(revision: revision, previousID: previousID, displayName: "Verify",
                        description: "Review a draft", prompt: "", primary: .init(launcher: "runner"), fallbacks: [])
    }
}
