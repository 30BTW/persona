import Foundation
import PersonaWire

// MARK: Device credentials & pairing codes (DeviceCredentials.swift)

nonisolated extension APIClient {
    // MARK: Device credentials (DeviceCredentials.swift)

    struct NewToken: Decodable, Sendable { var id: String; var token: String; var role: String }
    struct DeviceToken: Decodable, Identifiable, Hashable, Sendable {
        var id: String
        var name: String
        var kind: String
        var role: String
        var createdAt: Date?
        var lastSeen: Date?
        var revokedAt: Date?
        enum CodingKeys: String, CodingKey {
            case id, name, kind, role, createdAt = "created_at", lastSeen = "last_seen", revokedAt = "revoked_at"
        }
    }
    struct DeviceTokens: Decodable, Sendable {
        var tokens: [DeviceToken]
        var current: String?
        /// Credential IDs with a live connection to the hub; nil from an older hub.
        var online: [String]?
        /// Per credential, the push way of the device it registered last; nil from an older hub.
        var push: [String: PushRoute]?
        /// Which device takes the phone tools' calls (docs/apple/phone-tools.md); nil from an older hub.
        var phone: PhonePrimary?
    }
    /// The hub's primary device for phone calls: `primary` is a credential id ("" = Automatic); `candidates` are the
    /// credentials of the devices that offer phone tools now (the ones that can be chosen), already sorted.
    struct PhonePrimary: Decodable, Hashable, Sendable {
        var primary: String
        var candidates: [String]
    }

    /// Trades this credential for a device's own (kind "watch": answer-only).
    /// When `replaces` names an earlier credential of the same kind, the hub revokes it alongside the exchange.
    func createToken(name: String, kind: String, replaces: String? = nil) async throws -> NewToken {
        let base = ["name": name, "kind": kind]
        if let replaces, !replaces.isEmpty {
            var withReplaces = base
            withReplaces["replaces"] = replaces
            do {
                return try await post("/api/v1/auth/tokens", body: withReplaces)
            } catch let error as APIError where error.status == 400 {
                // An older hub that rejects unknown fields on /auth/tokens answers 400; retry once without `replaces`.
            }
        }
        return try await post("/api/v1/auth/tokens", body: base)
    }
    func deviceTokens(timeout: TimeInterval = 30) async throws -> DeviceTokens {
        try await get("/api/v1/auth/tokens", timeout: timeout)
    }
    func revokeToken(_ id: String, timeout: TimeInterval = 30) async throws {
        try await delete("/api/v1/auth/tokens/\(id)", timeout: timeout)
    }
    /// Chooses the device phone calls go to first; "" goes back to Automatic. The answer is the hub's own view.
    func setPhonePrimary(_ credentialID: String, timeout: TimeInterval = 30) async throws -> PhonePrimary {
        struct Body: Encodable { var credential_id: String }
        return try await put("/api/v1/phone/primary", body: Body(credential_id: credentialID), timeout: timeout)
    }

    /// A QR code's modules as the hub draws them: rows of "0" / "1".
    struct QRRows: Decodable, Hashable, Sendable { var size: Int; var rows: [String] }
    /// A one-time pairing code (`jp_…`, ten minutes, traded once) for another device (docs/protocol/protocol.md「Temporary pairing」).
    struct PairCode: Decodable, Hashable, Sendable {
        var token: String
        var expiresAt: Date
        // Not `pairURL` (a DEBUG launch switch): property names stay in the Release binary, which release.sh checks.
        var pairLink: String
        /// The QR code of `pairLink`; an older hub leaves it out.
        var qr: QRRows?
        /// `<page>#token=…`, asked for with `web`: opening it signs a browser in.
        var webURL: String?
        var webQR: QRRows?
        /// Member hub HTTPS addresses that can relay pairing to the center when the center is unreachable (#19592).
        /// Omitted when there are no eligible member hubs.
        var via: [String]?
        enum CodingKeys: String, CodingKey {
            case token, qr, via, expiresAt = "expires_at", pairLink = "pair_url", webURL = "web_url", webQR = "web_qr"
        }
    }
    /// Settings › Devices › Connect New Device: a signed-in full device asks the hub for a pairing code; `web` is the page address the
    /// browser sign-in link opens.
    func pairCode(web: String?) async throws -> PairCode {
        struct Body: Encodable { var web: String? }
        return try await post("/api/v1/auth/pair-codes", body: Body(web: web))
    }

    /// The hub lets a signed-in device add a computer (pair-codes `add` / `machine`, docs/protocol/protocol.md「Computer pairing codes」).
    static let machinesAddFeature = "machines_add"
    /// Machines carry `trust` / `error_code` and take confirm / reject (docs/protocol/protocol.md「Computer trust」).
    static let machineTrustFeature = "machine_trust"

    /// A computer's pairing code (machine › Add Computer): the app code's fields without `qr`, and the computer's own.
    nonisolated struct ComputerCode: Decodable, Hashable, Sendable {
        nonisolated struct Install: Decodable, Hashable, Sendable { var linux: String? }
        var token: String
        var expiresAt: Date
        /// `persona://link?…`: what the computer's Persona Link pairs with.
        var pairLink: String
        /// The machine id the hub gave it (from the name).
        var machine: String
        var name: String?
        /// `pending` / `confirmed`.
        var trust: String?
        /// This request added it (omitted when a pending one of the same name was reused).
        var added: Bool?
        /// The line that pairs an installed Persona Link.
        var command: String?
        /// One line that installs and pairs; only when the hub knows the site it was published from.
        var install: Install?
        /// The manager the computer belongs to now (`add.manager`); nil from a hub before the field.
        var manager: String?
        enum CodingKeys: String, CodingKey {
            case token, machine, name, trust, added, command, install, manager, expiresAt = "expires_at", pairLink = "pair_url"
        }
    }

    /// Adds a computer, waiting to be confirmed (`add`): `name` may be Chinese (40 characters at most), `os` is
    /// mac / linux / windows (which instructions the app shows), `icon` laptop / desktop / server. `manager` is the assistant
    /// the computer is for (its real id, the default's too); nil leaves it to the hub, as a hub before `add.manager` does.
    func computerCode(addNamed name: String, os: String, icon: String, manager: String? = nil) async throws -> ComputerCode {
        struct Add: Encodable { var name: String; var os: String; var icon: String; var manager: String? }
        struct Body: Encodable { var add: Add }
        return try await post("/api/v1/auth/pair-codes", body: Body(add: Add(name: name, os: os, icon: icon, manager: manager)))
    }

    /// A new code for a computer still waiting to be confirmed (`machine`); a confirmed one is 409 `not_pending`.
    func computerCode(machine id: String) async throws -> ComputerCode {
        struct Body: Encodable { var machine: String }
        return try await post("/api/v1/auth/pair-codes", body: Body(machine: id))
    }
}
