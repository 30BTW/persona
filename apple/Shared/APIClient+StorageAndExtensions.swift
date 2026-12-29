import Foundation
import PersonaWire

// MARK: Extensions, disk usage map, offload & cross-model review

nonisolated extension APIClient {
    /// GET /api/v1/extensions/-/notification-categories (#13402): every alert category of every enabled extension,
    /// with localized titles and the owner's switch state (`ExtensionAlertCategories`, generated PersonaWire). The
    /// route is a kept route the hub serves while its manager is away. Nil on 404: an older hub or manager without
    /// the route, so Settings › Notifications hides the Extension alerts section. The caller also gates on the
    /// `extension_notify_categories` feature before calling.
    func extensionAlertCategories() async throws -> ExtensionAlertCategories? {
        do {
            return try await get(extensionPath("/-/notification-categories"))
        } catch let error as APIError where error.status == 404 {
            return nil
        }
    }
    /// One folder's sizes, or the overview (`path` ""): answers within `waitMS`, `state: "scanning"` while the node goes on.
    func storageUsage(machine: String, path: String, rescan: Bool = false, waitMS: Int = 1500) async throws -> StorageUsageReport {
        var q = ["path": path, "wait_ms": String(waitMS)]
        if rescan { q["rescan"] = "1" }
        return try await getDecodedOffMain("/api/v1/machines/\(Self.enc(machine))/storage/usage", query: q, timeout: 20)
    }

    func storageTrash(machine: String, paths: [String], dryRun: Bool = false) async throws -> StorageTrashResult {
        struct Body: Encodable { var paths: [String]; var dry_run: Bool?; var confirm: Bool? }
        let body = Body(paths: paths, dry_run: dryRun ? true : nil, confirm: dryRun ? nil : true)
        return try await post("/api/v1/machines/\(Self.enc(machine))/storage/trash", body: body, timeout: 65)
    }

    func storageUntrash(machine: String, trashIDs: [String]) async throws -> StorageUntrashResult {
        struct Body: Encodable { var trash_ids: [String] }
        return try await post("/api/v1/machines/\(Self.enc(machine))/storage/trash/undo",
                              body: Body(trash_ids: trashIDs), timeout: 35)
    }

    func storagePurge(machine: String, trashIDs: [String]) async throws -> StoragePurgeResult {
        struct Body: Encodable { var trash_ids: [String]; var confirm = true }
        return try await post("/api/v1/machines/\(Self.enc(machine))/storage/trash/purge",
                              body: Body(trash_ids: trashIDs), timeout: 125)
    }

    /// The existing cache cleanup (#8037), as the web's disk sheet calls it.
    func machineCleanup(machine: String, ids: [String]) async throws -> MachineCleanupResult {
        struct Body: Encodable { var ids: [String] }
        return try await post("/api/v1/machines/\(Self.enc(machine))/cleanup", body: Body(ids: ids), timeout: 125)
    }

    func offloadProviders(machine: String) async throws -> [OffloadProvider] {
        try await get("/api/v1/extensions/-/offload", query: ["machine": machine], as: OffloadProvidersResponse.self).providers
    }

    private static func offloadPath(_ p: OffloadProvider) -> String { "/api/v1/extensions/\(enc(p.extension))/-/offload/\(enc(p.contribution))" }

    func offloadInventory(_ p: OffloadProvider, machine: String, refresh: Bool = false) async throws -> OffloadInventory {
        var q = ["machine": machine]
        if refresh { q["refresh"] = "1" }
        return try await getDecodedOffMain(Self.offloadPath(p) + "/inventory", query: q, timeout: 25)
    }

    /// A 409 `tool_install_required` carries the tool in `APIError.details["tool"]`; 422 `offload_refused` the items.
    func offloadRun(_ p: OffloadProvider, _ body: OffloadRunRequest) async throws -> OffloadRunResult {
        try await post(Self.offloadPath(p) + "/run", body: body, timeout: 35)
    }

    func offloadJob(_ p: OffloadProvider, machine: String, job: String) async throws -> OffloadJob {
        try await get(Self.offloadPath(p) + "/jobs/\(Self.enc(job))", query: ["machine": machine], timeout: 15)
    }

    func offloadCancel(_ p: OffloadProvider, machine: String, job: String) async throws {
        try await delete(Self.offloadPath(p) + "/jobs/\(Self.enc(job))", query: ["machine": machine])
    }
    /// Requests an independent advisory second opinion on a task plan or pending decision.
    /// Item-scoped: `manager == nil` clears `shownManager` so default-manager items never misroute under multi-manager.
    /// Non-2xx responses throw `APIError` with `secondOpinionError` decoded from `rawBody`.
    func requestSecondOpinion(_ body: SecondOpinionRequest, manager: String? = nil) async throws -> SecondOpinionResponse {
        try await self.manager(manager).post("/api/v1/modules/second-opinion/review", body: body, timeout: 120)
    }
}
