import Foundation
import PersonaWire
import Testing
@testable import Persona

@MainActor
struct AgentSharingTests {
    private static let repoRoot = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent()
        .deletingLastPathComponent()
        .deletingLastPathComponent()

    private static let validToken = String(repeating: "a", count: 64)
    private static let validHTTPSURL = "https://share.example.test/share/\(validToken)"
    private static let validHTTPURL = "http://share.example.test:18081/share/\(validToken)"

    // MARK: - Fixture Parity & Redaction

    @Test func decodesAndEncodesFrozenSpecFixtures() throws {
        let fixtureURL = Self.repoRoot.appending(path: "spec/fixtures/agent-sharing.json")
        let data = try Data(contentsOf: fixtureURL)
        let root = try #require(try JSONSerialization.jsonObject(with: data) as? [String: Any])

        func reencode(_ key: String) throws -> Data {
            let value = try #require(root[key])
            return try JSONSerialization.data(withJSONObject: value)
        }

        let catalog = try JSON.decoder.decode(AgentShareCatalog.self, from: try reencode("catalog"))
        #expect(catalog.canShare)
        #expect(catalog.reason == nil)
        #expect(catalog.canIncludeFuture)
        #expect(catalog.snapshotID == "synthetic-snapshot")
        #expect(catalog.snapshotVersion == "synthetic-snapshot-version")
        #expect(catalog.complete)
        #expect(catalog.totalMessages == 2)
        #expect(catalog.omittedMessages == 1)
        #expect(catalog.omissions == ["unknown_provenance"])
        #expect(catalog.messages.count == 2)
        #expect(catalog.nextCursor == nil)

        let denied = try JSON.decoder.decode(AgentShareCatalog.self, from: try reencode("denied_catalog"))
        #expect(!denied.canShare)
        #expect(denied.reason == "ownership_unbound")
        #expect(!denied.canIncludeFuture)
        #expect(denied.messages.isEmpty)

        let preview = try JSON.decoder.decode(AgentSharePreview.self, from: try reencode("preview"))
        #expect(preview.previewID == "synthetic-preview")
        #expect(preview.policyVersion == 1)
        #expect(preview.selectedCount == 2)
        #expect(preview.omittedCount == 1)
        #expect(preview.requiresInsecureTransportAck)
        #expect(preview.transportWarning?.contains("HTTP") == true)
        #expect(preview.nextCursor == nil)

        let share = try JSON.decoder.decode(AgentShareMetadata.self, from: try reencode("share"))
        #expect(share.shareID == "synthetic-share")
        #expect(share.revision == 1)
        #expect(share.contentVersion == 1)
        #expect(share.selection == AgentShareSelectionSummary(mode: .all, count: 2))
        #expect(share.status == .active)
        #expect(share.publicationStatus == .frozen)
        #expect(share.pauseReason == nil)

        let toolMessage = try JSON.decoder.decode(AgentSharePublicMessage.self, from: try reencode("tool_message"))
        #expect(toolMessage.execution == [
            .text("Synthetic intermediate narration"),
            .tool(toolID: "synthetic-public-tool", name: "command", arguments: "[REDACTED]", results: [AgentShareToolResult(text: "Synthetic tool result")]),
            .agent(toolID: "synthetic-public-agent", text: "Synthetic associated child result"),
        ])

        let revoked = try JSON.decoder.decode(AgentShareRevokeResponse.self, from: try reencode("revoked"))
        #expect(revoked.shareID == "synthetic-share")
        #expect(revoked.revision == 3)
        #expect(revoked.status == .revoked)

        // Selection encodes mutually exclusive JSON shapes without nil/empty fields.
        let allObj = try encodeObject(AgentShareSelection.all)
        #expect(allObj as? [String: String] == ["mode": "all"])

        let fromObj = try encodeObject(AgentShareSelection.from("m-1"))
        #expect(fromObj as? [String: String] == ["mode": "from", "from_message_id": "m-1"])

        let indObj = try encodeObject(AgentShareSelection.individual(["m-1", "m-2"]))
        #expect(indObj["mode"] as? String == "individual")
        #expect(indObj["message_ids"] as? [String] == ["m-1", "m-2"])
        #expect(indObj["from_message_id"] == nil)

        // Create response never leaks the bearer URL/token via String(describing:) or debugDescription.
        let created = AgentShareCreateResponse(share: share, publicURL: Self.validHTTPSURL)
        #expect(!String(describing: created).contains(Self.validToken))
        #expect(!String(reflecting: created).contains(Self.validToken))
        #expect(!String(describing: created).contains("share.example.test"))
    }

    // MARK: - Manager Resolution & Scope Fencing

    @Test func resolvesExplicitManagerAndFailsClosedOnConflictOrUnconfirmedRoster() {
        #expect(AgentSharingScope.resolveManager(sessionManager: "m-sess", machineManager: nil, rosterDefaultID: "assistant", rosterConfirmed: true) == "m-sess")
        #expect(AgentSharingScope.resolveManager(sessionManager: nil, machineManager: "m-mach", rosterDefaultID: "assistant", rosterConfirmed: true) == "m-mach")
        #expect(AgentSharingScope.resolveManager(sessionManager: "m-same", machineManager: "m-same", rosterDefaultID: "assistant", rosterConfirmed: true) == "m-same")
        // Disagreement between session and machine fails closed.
        #expect(AgentSharingScope.resolveManager(sessionManager: "m-a", machineManager: "m-b", rosterDefaultID: "assistant", rosterConfirmed: true) == nil)
        // Confirmed roster default works when single-manager hub omits per-item stamps.
        #expect(AgentSharingScope.resolveManager(sessionManager: nil, machineManager: nil, rosterDefaultID: "assistant", rosterConfirmed: true) == "assistant")
        // Unconfirmed/cached roster or missing roster must not silently guess.
        #expect(AgentSharingScope.resolveManager(sessionManager: nil, machineManager: nil, rosterDefaultID: "assistant", rosterConfirmed: false) == nil)
        #expect(AgentSharingScope.resolveManager(sessionManager: nil, machineManager: nil, rosterDefaultID: nil, rosterConfirmed: true) == nil)

        // Confirming the roster after opening with an explicit session manager keeps the scope valid,
        // while changing credential digest, hub URL, machine UID, or manager retires the scope.
        let hubURL = URL(string: "https://hub.example.test")!
        let digest = AgentSharingScope.tokenHash("tok-1")
        let snapshot = AgentSharingScopeSnapshot(
            hubURL: hubURL, tokenDigest: digest, group: "", manager: "mgr-1",
            machineID: "m1", machineUID: "uid-1", machineHubID: "hub-1",
            sessionID: "s1", sourceInstanceID: "src-1"
        )
        #expect(AgentSharingScopeSnapshot.matches(
            snapshot: snapshot, hubURL: hubURL, tokenDigest: digest,
            sessionManager: "mgr-1", machineManager: "mgr-1", machineUID: "uid-1",
            machineHubID: "hub-1", sourceInstanceID: "src-1",
            rosterDefaultID: "assistant", rosterConfirmed: true
        ))
        #expect(!AgentSharingScopeSnapshot.matches(
            snapshot: snapshot, hubURL: hubURL, tokenDigest: AgentSharingScope.tokenHash("tok-2"),
            sessionManager: "mgr-1", machineManager: "mgr-1", machineUID: "uid-1",
            machineHubID: "hub-1", sourceInstanceID: "src-1",
            rosterDefaultID: "assistant", rosterConfirmed: true
        ))
        #expect(!AgentSharingScopeSnapshot.matches(
            snapshot: snapshot, hubURL: hubURL, tokenDigest: digest,
            sessionManager: "mgr-2", machineManager: "mgr-2", machineUID: "uid-1",
            machineHubID: "hub-1", sourceInstanceID: "src-1",
            rosterDefaultID: "assistant", rosterConfirmed: true
        ))
        #expect(!AgentSharingScopeSnapshot.matches(
            snapshot: snapshot, hubURL: hubURL, tokenDigest: digest,
            sessionManager: "mgr-1", machineManager: "mgr-1", machineUID: "uid-2",
            machineHubID: "hub-1", sourceInstanceID: "src-1",
            rosterDefaultID: "assistant", rosterConfirmed: true
        ))
    }

    @Test func publicURLValidationMatchesContract() {
        let hub = URL(string: "https://hub.example.test:8443")!
        #expect(AgentSharePublicURLValidator.isValid(Self.validHTTPSURL, hubOrigin: hub, insecureTransportAcknowledged: false))
        #expect(!AgentSharePublicURLValidator.isValid(Self.validHTTPURL, hubOrigin: hub, insecureTransportAcknowledged: false))
        #expect(AgentSharePublicURLValidator.isValid(Self.validHTTPURL, hubOrigin: hub, insecureTransportAcknowledged: true))
        // Reject same-origin as hub, short tokens, queries, fragments, userinfo, and non-http schemes.
        #expect(!AgentSharePublicURLValidator.isValid("https://hub.example.test:8443/share/\(Self.validToken)", hubOrigin: hub, insecureTransportAcknowledged: true))
        #expect(!AgentSharePublicURLValidator.isValid("https://share.example.test/share/short", hubOrigin: hub, insecureTransportAcknowledged: true))
        #expect(!AgentSharePublicURLValidator.isValid("\(Self.validHTTPSURL)?x=1", hubOrigin: hub, insecureTransportAcknowledged: true))
        #expect(!AgentSharePublicURLValidator.isValid("\(Self.validHTTPSURL)#frag", hubOrigin: hub, insecureTransportAcknowledged: true))
        #expect(!AgentSharePublicURLValidator.isValid("https://user:pass@share.example.test/share/\(Self.validToken)", hubOrigin: hub, insecureTransportAcknowledged: true))
        #expect(!AgentSharePublicURLValidator.isValid("javascript://share.example.test/share/\(Self.validToken)", hubOrigin: hub, insecureTransportAcknowledged: true))
    }

    // MARK: - HTTP Client Routes, Headers, Bounds & Error Sanitization

    @Test func httpClientCallsExactShareRoutesWithExplicitManagerAndBounds() async throws {
        let hub = FakeHub(url: "https://hub.example.test")
        let valid = LockedFlag(true)
        let client = HTTPAgentSharingClient(
            api: hub.client,
            manager: "mgr-1",
            machineID: "mac/1",
            sessionID: "sess 1",
            scopeValid: { valid.value }
        )

        hub.on("GET", "/api/v1/agent-shares") { req in
            #expect(req.headers["X-Persona-Manager"] == "mgr-1")
            #expect(req.headers["Cache-Control"] == "no-store")
            #expect(req.query["machine"] == "mac/1")
            #expect(req.query["session_id"] == "sess 1")
            return Data(#"{"shares":[]}"#.utf8)
        }
        let listed = try await client.list()
        #expect(listed.shares.isEmpty)

        let sessionPath = "/api/v1/sessions/mac%2F1/sess%201"
        hub.on("GET", "\(sessionPath)/share-catalog") { req in
            #expect(req.headers["X-Persona-Manager"] == "mgr-1")
            #expect(req.query["limit"] == "100")
            #expect(req.query["snapshot_id"] == "snap-1")
            #expect(req.query["cursor"] == "cur-1")
            return Data(#"{"can_share":false,"reason":"ownership_unbound","can_include_future":false,"messages":[]}"#.utf8)
        }
        let cat = try await client.catalog(snapshotID: "snap-1", cursor: "cur-1")
        #expect(!cat.canShare)
        #expect(cat.reason == "ownership_unbound")

        hub.on("POST", "\(sessionPath)/share-preview") { req in
            #expect(req.headers["X-Persona-Manager"] == "mgr-1")
            let body = try #require(req.body.flatMap { try? JSONSerialization.jsonObject(with: $0) as? [String: Any] })
            #expect(body["operation"] as? String == "create")
            #expect(body["expires_in_days"] as? Int == 3)
            return Data(#"{"preview_id":"p1","expires_at":"2099-01-01T00:00:00Z","policy_version":1,"selected_count":1,"omitted_count":0,"messages":[],"next_cursor":null}"#.utf8)
        }
        let preview = try await client.previewCreate(AgentShareCreatePolicy(
            snapshotID: "snap-1", snapshotVersion: "v1", selection: .all,
            includeFuture: false, showTools: false, expiresInDays: .threeDays
        ))
        #expect(preview.previewID == "p1")

        hub.on("DELETE", "/api/v1/agent-shares/sh-1") { req in
            #expect(req.headers["X-Persona-Manager"] == "mgr-1")
            let body = try #require(req.body.flatMap { try? JSONSerialization.jsonObject(with: $0) as? [String: Any] })
            #expect(body["expected_revision"] as? Int == 2)
            return Data(#"{"share_id":"sh-1","revision":3,"status":"revoked"}"#.utf8)
        }
        let revoked = try await client.revoke(shareID: "sh-1", expectedRevision: 2)
        #expect(revoked.revision == 3)
        #expect(revoked.status == .revoked)

        // Structural error codes are preserved; arbitrary upstream error text is discarded.
        hub.on("GET", "/api/v1/agent-shares") { _ in
            throw APIError(status: 403, message: "secret internal detail", fields: ["code": "owner_enrollment_required"])
        }
        await #expect(throws: AgentShareError(code: "owner_enrollment_required", status: 403)) {
            _ = try await client.list()
        }

        // Oversized response (>512 KiB) fails closed with response_limit.
        hub.on("GET", "/api/v1/agent-shares") { _ in
            Data(repeating: 0x20, count: 512 * 1024 + 1)
        }
        await #expect(throws: AgentShareError(code: "response_limit", status: nil)) {
            _ = try await client.list()
        }

        // Scope change fails closed with scope_changed without contacting hub.
        valid.value = false
        await #expect(throws: AgentShareError(code: "scope_changed", status: nil)) {
            _ = try await client.list()
        }
    }

    // MARK: - State Machine (Create, Preview, Ack, HTTP Risk, Edit, Revoke, Dispose)

    @Test func createFlowRequiresBoundPreviewAndSensitiveAndTransportAcknowledgements() async throws {
        let clock = FixedClock("2026-12-06T12:00:00Z")
        let transport = MockSharingTransport()
        transport.catalogResponse = makeCatalog(canIncludeFuture: true)
        transport.previewResponse = makePreview(requiresInsecureTransport: true)
        transport.createResponse = AgentShareCreateResponse(share: makeShare(), publicURL: Self.validHTTPURL)

        let model = AgentSharingModel()
        model.configure(transport: transport, now: { clock.now })

        await model.beginCreate()
        #expect(model.stage == .create)
        #expect(model.selection == .all)
        #expect(!model.includeFuture)
        #expect(!model.showTools)
        #expect(model.lifetime == .threeDays)
        #expect(model.selectedCount == 3)
        #expect(model.needsPreview)
        #expect(!model.canSave)

        // Switching to "from" updates selectedCount against the full catalog.
        model.setSelection(.from("m-2"))
        #expect(model.selectedCount == 2)
        model.setIncludeFuture(true)
        #expect(model.includeFuture)

        await model.loadPreview()
        #expect(model.preview != nil)
        #expect(model.previewValid)
        #expect(!model.canSave, "requires sensitive_content acknowledgement")

        model.setAcknowledged(true)
        #expect(!model.canSave, "HTTP preview also requires insecure_transport acknowledgement")

        model.setTransportAcknowledged(true)
        #expect(model.canSave)

        // Changing any policy invalidates the bound preview and both acknowledgements.
        model.setShowTools(true)
        #expect(model.preview == nil)
        #expect(!model.acknowledged)
        #expect(!model.transportAcknowledged)
        #expect(!model.canSave)

        // Preview again and create.
        await model.loadPreview()
        model.setAcknowledged(true)
        model.setTransportAcknowledged(true)
        await model.save()

        #expect(model.stage == .created)
        #expect(model.publicURL == Self.validHTTPURL)
        #expect(transport.createCalls.count == 1)
        #expect(transport.createCalls.first?.acknowledgement.sensitiveContent == true)
        #expect(transport.createCalls.first?.acknowledgement.insecureTransport == true)

        var copied: String?
        #expect(model.copyPublicURL { copied = $0 })
        #expect(copied == Self.validHTTPURL)

        // Leaving created stage or disposing wipes the one-time token URL from memory.
        model.dispose()
        #expect(model.publicURL == nil)
        #expect(model.preview == nil)
        #expect(model.catalog == nil)
    }

    @Test func editFlowAllowsOfflineNarrowingWithoutPreviewAndRequiresPreviewForWidening() async throws {
        let clock = FixedClock("2026-12-06T12:00:00Z")
        let transport = MockSharingTransport()
        let share = makeShare(includeFuture: true, showTools: true, expiresAt: "2026-12-10T12:00:00Z")
        transport.detailResponse = AgentShareDetailResponse(share: share, canWiden: false, reason: "authority_unavailable")
        transport.messagesResponse = AgentShareMessagePage(
            revision: 1, contentVersion: 1,
            messages: [
                AgentSharePublicMessage(messageID: "e-1", role: "user", text: "Hi", execution: nil),
                AgentSharePublicMessage(messageID: "e-2", role: "assistant", text: "Hello", execution: nil),
            ],
            nextCursor: nil
        )
        transport.updateResponse = AgentShareUpdateResponse(share: makeShare(revision: 2, contentVersion: 2, includeFuture: false, showTools: false, expiresAt: "2026-12-10T12:00:00Z"))

        let model = AgentSharingModel()
        model.configure(transport: transport, now: { clock.now })

        await model.edit(shareID: share.shareID)
        #expect(model.stage == .edit)
        #expect(!model.canWiden)
        #expect(!model.needsPreview)

        // Offline narrowing (remove message + turn off tools/future) needs no preview and works even when canWiden == false.
        model.toggleRemovedMessage("e-1")
        model.setShowTools(false)
        model.setIncludeFuture(false)
        #expect(!model.needsPreview)
        #expect(model.canSave)

        // After save, revision/messages reload.
        transport.messagesResponse = AgentShareMessagePage(revision: 2, contentVersion: 2, messages: [
            AgentSharePublicMessage(messageID: "e-2", role: "assistant", text: "Hello", execution: nil),
        ], nextCursor: nil)
        await model.save()
        #expect(transport.updateCalls.count == 1)
        #expect(transport.updateCalls.first?.policy.removeMessageIDs == ["e-1"])
        #expect(transport.updateCalls.first?.acknowledgement == nil)

        // Revoke verifies revision + 1 and status == revoked.
        transport.revokeResponse = AgentShareRevokeResponse(shareID: share.shareID, revision: 3, status: .revoked)
        await model.revoke()
        #expect(model.target?.status == .revoked)
        #expect(model.target?.revision == 3)
        #expect(model.sealed == nil)
    }

    @Test func failedCreateShowsLostErrorAndDoesNotAutoRetry() async {
        let clock = FixedClock("2026-12-06T12:00:00Z")
        let transport = MockSharingTransport()
        transport.catalogResponse = makeCatalog(canIncludeFuture: false)
        transport.previewResponse = makePreview(requiresInsecureTransport: false)
        transport.createError = AgentShareError(code: "request_failed", status: 500)

        let model = AgentSharingModel()
        model.configure(transport: transport, now: { clock.now })

        await model.beginCreate()
        await model.loadPreview()
        model.setAcknowledged(true)
        await model.save()

        #expect(transport.createCalls.count == 1)
        #expect(model.stage == .create)
        #expect(model.publicURL == nil)
        #expect(model.errorCode == "lost")
        #expect(model.preview == nil)
    }

    // MARK: - Plain-Language Ownership Guidance Across en / zh-Hans / ja

    @Test(arguments: ["en", "zh-Hans", "ja"])
    func plainLanguageOwnershipGuidanceIsDistinctAndActionableInAllLocales(_ localeID: String) throws {
        func text(_ resource: LocalizedStringResource) -> String {
            var localized = resource
            localized.locale = Locale(identifier: localeID)
            return String(localized: localized)
        }

        let unbound = try #require(AgentSharingGuidance.forCode("ownership_unbound"))
        let enroll = try #require(AgentSharingGuidance.forCode("owner_enrollment_required"))
        #expect(AgentSharingGuidance.forCode("not_owner") == nil)

        let unboundTitle = text(unbound.title)
        let unboundWhy = text(unbound.why)
        let unboundNext = text(unbound.nextStep)
        let enrollTitle = text(enroll.title)
        let enrollWhy = text(enroll.why)
        let enrollNext = text(enroll.nextStep)
        let notOwner = text(AgentSharingGuidance.errorResource(for: "not_owner"))
        let unboundFlat = text(AgentSharingGuidance.errorResource(for: "ownership_unbound"))
        let enrollFlat = text(AgentSharingGuidance.errorResource(for: "owner_enrollment_required"))

        #expect(unboundTitle != enrollTitle)
        #expect(unboundFlat != enrollFlat)
        #expect(unboundFlat != notOwner)
        #expect(enrollFlat != notOwner)

        switch localeID {
        case "en":
            #expect(unboundWhy.contains("assistant or Agent"))
            #expect(unboundNext.contains("Hub Admin › Sharing › Claim sessions"))
            #expect(enrollNext.contains("Hub Admin › Devices"))
            #expect(notOwner.contains("verified owner"))
        case "zh-Hans":
            #expect(unboundWhy.contains("助手") && unboundWhy.contains("Agent"))
            #expect(unboundNext.contains("会话分享 › 认领会话"))
            #expect(enrollNext.contains("设备"))
            #expect(notOwner.contains("所有者"))
        case "ja":
            #expect(unboundWhy.contains("アシスタント") && unboundWhy.contains("Agent"))
            #expect(unboundNext.contains("会話共有 › セッションを帰属"))
            #expect(enrollNext.contains("デバイス"))
            #expect(notOwner.contains("所有者"))
        default:
            Issue.record("Unexpected locale \(localeID)")
        }

        // Structural snake_case error codes never echo raw protocol identifiers.
        for code in ["source_unsupported", "source_incomplete", "source_limit", "authority_unavailable",
                     "manager_unsupported", "public_origin_unavailable", "revision_conflict", "preview_changed",
                     "snapshot_changed", "scope_changed", "creation_already_committed", "idempotency_conflict"] {
            let rendered = text(AgentSharingGuidance.errorResource(for: code))
            #expect(!rendered.isEmpty)
            #expect(!rendered.contains(code), "\(localeID): \(code) leaked raw code into '\(rendered)'")
        }
        let lostText = text(AgentSharingGuidance.errorResource(for: "lost"))
        #expect(!lostText.isEmpty && !lostText.contains("creation_uncertain"))
    }

    // MARK: - Agent Menu Entry Point

    @Test func shareMenuItemIsOfferedOnlyForAgentSessionsAndRespectsTopLimit() throws {
        let json = #"{"machine_id":"m","session_id":"s","title":"Example","cwd":"/work","status":"idle","state":"idle"}"#
        var agent = try JSON.decoder.decode(Session.self, from: Data(json.utf8))
        let facts = AgentActionFacts(session: agent, canShare: true)
        #expect(facts.items.contains { $0.id == .share })
        #expect(facts.layout.topLevelCount <= AgentActionLayout.topLimit)

        agent.assistant = true
        let assistantFacts = AgentActionFacts(session: agent, canShare: true)
        #expect(!assistantFacts.items.contains { $0.id == .share })
    }

    @Test func editWideningRequiresPreviewAndEnforcesThirtyDayCap() async throws {
        let clock = FixedClock("2026-12-06T12:00:00Z")
        let transport = MockSharingTransport()
        let share = makeShare(includeFuture: false, showTools: false, expiresAt: "2026-12-09T12:00:00Z")
        transport.detailResponse = AgentShareDetailResponse(share: share, canWiden: true, reason: nil)
        transport.messagesResponse = AgentShareMessagePage(
            revision: 1, contentVersion: 1,
            messages: [AgentSharePublicMessage(messageID: "e-1", role: "user", text: "Hello", execution: nil)],
            nextCursor: nil
        )
        // Paged preview: first page has nextCursor, second page completes it.
        let page1 = AgentSharePreview(
            previewID: "prev-widen", expiresAt: "2026-12-06T12:15:00Z", policyVersion: 1,
            selectedCount: 2, omittedCount: 0,
            messages: [AgentSharePublicMessage(messageID: "p-1", role: "user", text: "Hello", execution: nil)],
            nextCursor: "cur-2", requiresInsecureTransportAck: false, transportWarning: nil
        )
        let page2 = AgentSharePreview(
            previewID: "prev-widen", expiresAt: "2026-12-06T12:15:00Z", policyVersion: 1,
            selectedCount: 2, omittedCount: 0,
            messages: [AgentSharePublicMessage(messageID: "p-2", role: "assistant", text: "World", execution: nil)],
            nextCursor: nil, requiresInsecureTransportAck: false, transportWarning: nil
        )
        transport.previewResponse = page1
        transport.previewPageResponse = page2

        let model = AgentSharingModel()
        model.configure(transport: transport, now: { clock.now })

        await model.edit(shareID: share.shareID)
        // Turning on showTools is widening and requires preview.
        model.setShowTools(true)
        #expect(model.needsPreview)
        #expect(!model.canSave)

        // Extending past created_at + 30 days (2027-01-06 > 2027-01-05) yields nil policy.
        model.setExpiresAt("2027-01-06T12:00:00Z")
        #expect(model.currentPolicy == nil)
        #expect(!model.canRequestPreview)

        // Valid extension within 30 days succeeds.
        model.setExpiresAt("2026-12-20T12:00:00Z")
        #expect(model.canRequestPreview)

        await model.loadPreview()
        #expect(model.preview?.nextCursor == "cur-2")
        #expect(!model.previewValid, "must inspect remaining preview pages before acknowledging")
        model.setAcknowledged(true)
        #expect(!model.acknowledged)

        await model.morePreview()
        #expect(model.preview?.messages.count == 2)
        #expect(model.previewValid)
        model.setAcknowledged(true)
        #expect(model.canSave)

        // Denied catalog surfaces ownership_unbound cleanly.
        transport.catalogResponse = AgentShareCatalog(
            canShare: false, reason: "ownership_unbound", canIncludeFuture: false, messages: []
        )
        await model.beginCreate()
        #expect(model.catalog?.canShare == false)
        #expect(model.catalog?.reason == "ownership_unbound")
        #expect(model.currentPolicy == nil)
        #expect(!model.canSave)
    }

    // MARK: - Helpers

    private func encodeObject<T: Encodable>(_ value: T) throws -> [String: Any] {
        let data = try JSON.encoder.encode(value)
        return try #require(try JSONSerialization.jsonObject(with: data) as? [String: Any])
    }

    private func makeCatalog(canIncludeFuture: Bool) -> AgentShareCatalog {
        AgentShareCatalog(
            canShare: true, reason: nil, canIncludeFuture: canIncludeFuture,
            snapshotID: "snap-1", snapshotVersion: "v1", expiresAt: "2026-12-06T12:15:00Z",
            complete: true, totalMessages: 3, omittedMessages: 0, omissions: [],
            messages: [
                AgentShareCatalogMessage(messageID: "m-1", role: "user", text: "First", selectable: true),
                AgentShareCatalogMessage(messageID: "m-2", role: "assistant", text: "Second", selectable: true),
                AgentShareCatalogMessage(messageID: "m-3", role: "user", text: "Third", selectable: true),
            ],
            nextCursor: nil
        )
    }

    private func makePreview(requiresInsecureTransport: Bool) -> AgentSharePreview {
        AgentSharePreview(
            previewID: "prev-1", expiresAt: "2026-12-06T12:15:00Z", policyVersion: 1,
            selectedCount: 2, omittedCount: 0,
            messages: [
                AgentSharePublicMessage(messageID: "p-1", role: "assistant", text: "Sanitized reply", execution: nil),
            ],
            nextCursor: nil,
            requiresInsecureTransportAck: requiresInsecureTransport,
            transportWarning: requiresInsecureTransport ? "HTTP warning" : nil
        )
    }

    private func makeShare(revision: Int64 = 1, contentVersion: Int64 = 1, includeFuture: Bool = false,
                           showTools: Bool = false, expiresAt: String = "2026-12-09T12:00:00Z") -> AgentShareMetadata {
        AgentShareMetadata(
            shareID: "share-1", revision: revision, contentVersion: contentVersion,
            selection: AgentShareSelectionSummary(mode: .all, count: 2),
            includeFuture: includeFuture, showTools: showTools,
            createdAt: "2026-12-06T12:00:00Z", updatedAt: "2026-12-06T12:00:00Z", expiresAt: expiresAt,
            status: .active, publicationStatus: includeFuture ? .live : .frozen, pauseReason: nil
        )
    }
}

private final class LockedFlag: @unchecked Sendable {
    private let lock = NSLock()
    private var raw: Bool
    init(_ value: Bool) { self.raw = value }
    var value: Bool {
        get { lock.withLock { raw } }
        set { lock.withLock { raw = newValue } }
    }
}

private final class FixedClock: @unchecked Sendable {
    var now: Date
    init(_ iso: String) {
        self.now = try! Date.ISO8601FormatStyle().parse(iso)
    }
}

private final class MockSharingTransport: AgentSharingTransport, @unchecked Sendable {
    var hubOrigin: URL? = URL(string: "https://hub.example.test")
    var scopeValid = true
    var listResponse = AgentShareListResponse(shares: [])
    var catalogResponse: AgentShareCatalog?
    var previewResponse: AgentSharePreview?
    var previewPageResponse: AgentSharePreview?
    var createResponse: AgentShareCreateResponse?
    var createError: Error?
    var detailResponse: AgentShareDetailResponse?
    var messagesResponse: AgentShareMessagePage?
    var updateResponse: AgentShareUpdateResponse?
    var revokeResponse: AgentShareRevokeResponse?

    struct CreateCall { let policy: AgentShareCreatePolicy; let acknowledgement: AgentShareAcknowledgement; let requestID: String }
    struct UpdateCall { let shareID: String; let policy: AgentShareUpdatePolicy; let acknowledgement: AgentShareAcknowledgement? }

    private(set) var createCalls: [CreateCall] = []
    private(set) var updateCalls: [UpdateCall] = []

    func isScopeValid() -> Bool { scopeValid }
    func catalog(snapshotID: String?, cursor: String?) async throws -> AgentShareCatalog {
        guard let catalogResponse else { throw AgentShareError(code: "failure") }
        return catalogResponse
    }
    func previewCreate(_ policy: AgentShareCreatePolicy) async throws -> AgentSharePreview {
        guard let previewResponse else { throw AgentShareError(code: "failure") }
        return previewResponse
    }
    func previewUpdate(_ policy: AgentShareUpdatePolicy, shareID: String) async throws -> AgentSharePreview {
        guard let previewResponse else { throw AgentShareError(code: "failure") }
        return previewResponse
    }
    func previewPage(previewID: String, cursor: String) async throws -> AgentSharePreview {
        if let previewPageResponse { return previewPageResponse }
        guard let previewResponse else { throw AgentShareError(code: "failure") }
        return previewResponse
    }
    func create(_ policy: AgentShareCreatePolicy, acknowledgement: AgentShareAcknowledgement, clientRequestID: String) async throws -> AgentShareCreateResponse {
        createCalls.append(CreateCall(policy: policy, acknowledgement: acknowledgement, requestID: clientRequestID))
        if let createError { throw createError }
        guard let createResponse else { throw AgentShareError(code: "failure") }
        return createResponse
    }
    func list() async throws -> AgentShareListResponse { listResponse }
    func get(shareID: String) async throws -> AgentShareDetailResponse {
        guard let detailResponse else { throw AgentShareError(code: "not_found") }
        return detailResponse
    }
    func messages(shareID: String, cursor: String?) async throws -> AgentShareMessagePage {
        guard let messagesResponse else { throw AgentShareError(code: "not_found") }
        return messagesResponse
    }
    func update(shareID: String, policy: AgentShareUpdatePolicy, acknowledgement: AgentShareAcknowledgement?) async throws -> AgentShareUpdateResponse {
        updateCalls.append(UpdateCall(shareID: shareID, policy: policy, acknowledgement: acknowledgement))
        guard let updateResponse else { throw AgentShareError(code: "failure") }
        return updateResponse
    }
    func revoke(shareID: String, expectedRevision: Int64) async throws -> AgentShareRevokeResponse {
        guard let revokeResponse else { throw AgentShareError(code: "failure") }
        return revokeResponse
    }
}
