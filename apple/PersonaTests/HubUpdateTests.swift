import Foundation
import Testing
@testable import Persona
import PersonaWire

/// Settings › hub and the line over the Agents list (docs/operations/hub-update.md「In the App」), against a FakeHub.
@MainActor
struct HubUpdateTests {
    static let available = #"{"version":"v1-202611021500","build":202611021500,"channel":"release","can_update":true,"#
        + #""latest":{"version":"v2-202611021700","build":202611021700,"released":"2026-11-02T09:00:00Z","notes":"更快的推送","newer":true,"bad":false},"#
        + #""state":"available","busy":[],"auto":false,"auto_notice":false,"last_check":"2026-11-02T09:05:00.123456789Z","confirmed":true}"#
    static let waiting = #"{"version":"v1","build":202611021500,"channel":"release","can_update":true,"#
        + #""latest":{"version":"v2","build":202611021700,"newer":true,"bad":false},"state":"waiting_idle","#
        + #""busy":[{"machine_id":"box","machine":"Box","session_id":"s1","title":"migrate the db"}],"auto":true,"auto_notice":false,"confirmed":true}"#
    private static let webDevIdle = #"{"source":"web-dev","can_update":true,"supports_preview":true,"state":"idle"}"#
    private static let webDevBuilding = #"{"source":"web-dev","can_update":true,"state":"building","can_cancel":true}"#
    private static let cancelledRecord = #"{"from_version":"web-dev-1","to_version":"web-dev-2","to_build":2,"result":"cancelled","auto":false,"source":"web-dev","commit":"abcdef012345"}"#

    private func model(_ hub: FakeHub, report: @escaping (Error) -> Void = { _ in },
                       published: @escaping (HubUpdateStatus) -> Void = { _ in }) -> HubUpdateModel {
        HubUpdateModel(deps: HubUpdateDeps(api: { hub.client }, report: report, publish: published))
    }

    private func status(_ json: String) throws -> HubUpdateStatus {
        try JSON.decoder.decode(HubUpdateStatus.self, from: Data(json.utf8))
    }

    private func body<T: Equatable>(_ request: LocalRequest, as: T.Type) throws -> T {
        let data = try #require(request.body)
        return try #require(JSONSerialization.jsonObject(with: data) as? T)
    }

    private struct HeldReply {
        private let requested = AsyncStream<Void>.makeStream()
        private let response = AsyncStream<Void>.makeStream()

        func waitForRequest() async { for await _ in requested.stream { break } }
        func hold() async {
            requested.continuation.yield(())
            for await _ in response.stream { break }
        }
        func release() { response.continuation.finish() }
    }

    @Test func decodesTheStatus() throws {
        let s = try JSON.decoder.decode(HubUpdateStatus.self, from: Data(Self.available.utf8))
        #expect(s.installable && s.latest?.version == "v2-202611021700" && s.lastCheck != nil && s.channelTitle == "发布版")
        let w = try JSON.decoder.decode(HubUpdateStatus.self, from: Data(Self.waiting.utf8))
        #expect(w.working && w.busy.first?.title == "migrate the db" && w.stateTitle == "等 1 个在忙的结束")
    }

    @Test func decodesWebDevelopmentStatusAndProgress() throws {
        let json = #"""
        {
          "version":"web-dev-202612061000", "channel":"release", "source":"web-dev", "state":"backing_up",
          "can_update":true, "supports_preview":true, "can_cancel":true, "cancelling":true,
          "development":{"configured":true,"branch":"main","current_commit":"abc0123","current_updated_at":"2026-12-06T10:00:00Z",
                         "backup_directory":"/example/backups","backup_retain":3},
          "development_progress":{"phase":"backing_up","step":"archive_files","step_index":4,"step_total":7,
                                  "steps":["preflight","quiesce","database_dump","archive_files","resume_writers","archive_programs","verify_snapshot"],
                                  "elapsed_seconds":12,"item_label":"files","item_done":0,"item_total":5,
                                  "bytes_done":0,"bytes_total":9000000000,"bytes_per_second":3000000000,"percent":0},
          "latest":{"version":"web-dev-202612071000","build":202612071000,"newer":true,"bad":false,
                    "commit":"def0456","updated_at":"2026-12-07T10:00:00Z","branch":"main","backup_id":"snapshot-2"}
        }
        """#
        let s = try status(json)
        #expect(s.updateSource == .webDev && s.isWebDevSource && s.supportsPreview == true && s.canCancel && s.cancelling)
        #expect(s.runningChannel == "web-dev" && s.channelTitle == String(localized: "Web development"))
        let development = try #require(s.development)
        #expect(development.configured && development.why == nil && development.branch == "main")
        #expect(development.currentCommit == "abc0123" && development.currentUpdatedAt == JSON.parseDate("2026-12-06T10:00:00Z"))
        #expect(development.backupDirectory == "/example/backups" && development.backupRetain == 3)
        let progress = try #require(s.developmentProgress)
        #expect(progress.phase == "backing_up" && progress.step == "archive_files" && progress.stepIndex == 4 && progress.stepTotal == 7)
        #expect(progress.steps?.count == 7 && progress.steps?[3] == "archive_files" && progress.elapsedSeconds == 12)
        #expect(progress.itemLabel == "files" && progress.itemDone == 0 && progress.itemTotal == 5)
        #expect(progress.bytesDone == 0 && progress.bytesTotal == 9_000_000_000 && progress.bytesPerSecond == 3_000_000_000 && progress.percent == 0)
        let latest = try #require(s.latest)
        #expect(latest.commit == "def0456" && latest.branch == "main" && latest.backupID == "snapshot-2")
        #expect(latest.updatedAt == JSON.parseDate("2026-12-07T10:00:00Z"))
        #expect(try JSON.decoder.decode(HubUpdateStatus.self, from: JSON.encoder.encode(s)) == s)

        let sparse = try status(#"{"development":{"configured":false,"branch":"main","why":"Backup settings are required"},"development_progress":{"phase":"building","step":"fetch","step_index":1,"step_total":6,"elapsed_seconds":0}}"#)
        #expect(sparse.development?.configured == false && sparse.development?.why == "Backup settings are required")
        #expect(sparse.development?.backupDirectory == nil && sparse.development?.currentUpdatedAt == nil)
        #expect(sparse.developmentProgress?.itemDone == nil && sparse.developmentProgress?.percent == nil && sparse.developmentProgress?.steps == nil)
    }

    @Test func decodesCancelledAndLegacyHistoryRecords() throws {
        let record = try JSON.decoder.decode(HubUpdateRecord.self, from: Data(Self.cancelledRecord.utf8))
        #expect(record.source == "web-dev" && record.commit == "abcdef012345" && record.result == "cancelled")
        #expect(record.resultTitle == String(localized: "Cancelled [History]"))
        let previous = try JSON.decoder.decode(HubUpdateRecord.self, from: Data(#"{"from_version":"v1","to_version":"v2","to_build":2,"result":"updated","auto":true}"#.utf8))
        #expect(previous.source == nil && previous.commit == nil)
        #expect(previous.resultTitle == String(localized: "Updated [Hub Update 434203]"))
    }

    @Test func runningChannelUsesTheBinaryAndKeepsLegacyDefaults() throws {
        var s = try status(Self.available)
        let latest = try #require(s.latest)
        #expect(s.source == nil && s.updateSource == .release && !s.isWebDevSource)
        #expect(s.supportsPreview == nil && !s.canCancel && !s.cancelling && s.development == nil && s.developmentProgress == nil)
        #expect(latest.commit == nil && latest.updatedAt == nil && latest.branch == nil && latest.backupID == nil)
        s.source = "web-dev"
        #expect(s.runningChannel == "release" && s.channelTitle == String(localized: "Release"))
        s.source = "future-source"
        s.channel = "beta"
        #expect(s.updateSource == .release && s.channelTitle == String(localized: "Beta (prereleases)"))
        s.channel = "docker"
        #expect(s.channelTitle == "Docker")
        s.channel = "dev"
        #expect(s.channelTitle == String(localized: "Development"))
    }

    @Test func workingPhasesHaveTheWebProgressTitles() throws {
        var s = try status(Self.webDevIdle)
        let titles = [
            "resolving": String(localized: "Checking"),
            "building": String(localized: "Building…"),
            "backing_up": String(localized: "Backing up…"),
            "applying_backup": String(localized: "Preparing backup programs…"),
            "downloading": String(localized: "Downloading"),
            "waiting_idle": String(localized: "Waiting for the assistant and agents to go idle"),
            "installing": String(localized: "Restarting; you'll be disconnected briefly"),
            "restarting": String(localized: "Restarting; you'll be disconnected briefly"),
            "confirming": String(localized: "Confirming the new version")
        ]
        for (phase, title) in titles {
            s.state = phase
            #expect(s.working && s.stateTitle == title)
            #expect(!s.shouldAutoCheckAfterSourceSwitch)
        }
        s.state = "checking"
        #expect(!s.working && !s.shouldAutoCheckAfterSourceSwitch)
    }

    @Test func automaticCheckRequiresAnUncheckedSourceAndRespectsAnExplicitPreviewOptOut() throws {
        var s = try status(Self.webDevIdle)
        #expect(s.shouldAutoCheckAfterSourceSwitch)
        s.supportsPreview = nil
        #expect(s.shouldAutoCheckAfterSourceSwitch)
        s.supportsPreview = false
        #expect(!s.shouldAutoCheckAfterSourceSwitch)
        s.source = "beta"
        #expect(s.shouldAutoCheckAfterSourceSwitch)
        s.canUpdate = false
        #expect(!s.shouldAutoCheckAfterSourceSwitch)
        let available = try status(Self.available)
        #expect(!available.shouldAutoCheckAfterSourceSwitch)
    }

    @Test func decodesControlledUpdatesWithTheExistingEventAndStatusDecoders() throws {
        let repo = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        let data = try Data(contentsOf: repo.appending(path: "spec/fixtures/hub-upgrade/events.json"))
        let fixture = try #require(JSONSerialization.jsonObject(with: data) as? [String: Any])
        let cases = try #require(fixture["cases"] as? [[String: Any]])
        for sample in cases {
            let event = try #require(sample["event"] as? [String: Any])
            let bytes = try JSONSerialization.data(withJSONObject: event)
            guard case let .hubUpdate(status)? = ServerEvent.decode(bytes) else {
                Issue.record("Expected a hub_update event")
                continue
            }
            #expect(status.state == sample["state"] as? String)
            #expect(status.working == sample["working"] as? Bool)
            if sample["name"] as? String == "pinned Docker" {
                #expect(!status.canUpdate && status.image?.pinned == true)
                #expect(status.image?.name == "ghcr.io/nwverse/persona")
                #expect(status.image?.tag == "1.0.0")
            } else {
                #expect(status.canUpdate && status.latest?.held?.isEmpty == false)
            }
            #expect(status.stateTitle != String(localized: "Up to Date"))
            var wire = try #require(event["update"] as? [String: Any])
            let http = try JSON.decoder.decode(HubUpdateStatus.self, from: JSONSerialization.data(withJSONObject: wire))
            #expect(status == http)
            wire.removeValue(forKey: "upgrade")
            let legacy = try JSON.decoder.decode(HubUpdateStatus.self, from: JSONSerialization.data(withJSONObject: wire))
            #expect(status == legacy)
        }
    }

    @Test func loadsChecksAndUpdates() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/hub/update", json: Self.available)
        hub.on("GET", "/api/v1/hub/update/history", json: #"{"history":[{"from_version":"v0","to_version":"v1","to_build":202611021500,"result":"updated","auto":true}]}"#)
        hub.on("POST", "/api/v1/hub/update/check", json: Self.available)
        hub.on("POST", "/api/v1/hub/update", json: Self.waiting)
        var published: [HubUpdateStatus] = []
        let m = model(hub, published: { published.append($0) })
        await m.load()
        #expect(m.status?.installable == true && m.history.first?.resultTitle == "已更新" && published.count == 1)
        await m.check()
        #expect(hub.sent("POST", "/api/v1/hub/update/check").count == 1)
        #expect(hub.sent("POST", "/api/v1/hub/update/check").first?.body == nil)
        await m.update(now: false)
        #expect(m.status?.state == "waiting_idle")
        await m.update(now: true) // the second confirmation's Update Now
        let bodies = hub.sent("POST", "/api/v1/hub/update").compactMap { $0.body.flatMap { try? JSONSerialization.jsonObject(with: $0) as? [String: Bool] } }
        #expect(bodies.map { $0["now"] } == [false, true])
    }

    @Test func autoUpdateAndTheNotice() async throws {
        let hub = FakeHub()
        hub.on("PUT", "/api/v1/hub/update/settings") { req in
            let body = (try? JSONSerialization.jsonObject(with: req.body ?? Data()) as? [String: Bool]) ?? [:]
            let auto = body["auto"] ?? true
            return Data((#"{"version":"v1","build":1,"channel":"release","can_update":true,"state":"idle","busy":[],"auto":"# + (auto ? "true" : "false")
                + #","auto_notice":false,"confirmed":true}"#).utf8)
        }
        let m = model(hub)
        await m.setAuto(false)
        #expect(m.status?.auto == false)
        await m.noticeSeen()
        let sent = hub.sent("PUT", "/api/v1/hub/update/settings").compactMap { $0.body.flatMap { try? JSONSerialization.jsonObject(with: $0) as? [String: Bool] } }
        #expect(sent == [["auto": false], ["auto_notice_seen": true]])
    }

    @Test func betaSelectionUsesTheAuthoritativeSource() async throws {
        let hub = FakeHub()
        let beta = #"{"version":"0.6.2","build":1,"channel":"release","source":"beta","can_update":true,"state":"idle","busy":[],"auto":false,"auto_notice":false,"confirmed":true}"#
        hub.on("PUT", "/api/v1/hub/update/settings", json: beta)
        hub.on("POST", "/api/v1/hub/update/check", json: beta)
        let m = model(hub)
        await m.setBeta(true)
        #expect(m.status?.betaUpdates == true)
        let sent = hub.sent("PUT", "/api/v1/hub/update/settings").compactMap { $0.body.flatMap { try? JSONSerialization.jsonObject(with: $0) as? [String: String] } }
        #expect(sent == [["source": "beta"]])
        let older = try JSON.decoder.decode(HubUpdateStatus.self, from: Data(Self.available.utf8))
        #expect(older.source == nil && !older.betaUpdates)
    }

    @Test func legacyBetaSettingStillWritesReleaseAndOtherSettings() async throws {
        let hub = FakeHub()
        hub.on("PUT", "/api/v1/hub/update/settings", json: Self.available)
        _ = try await hub.client.setHubUpdate(auto: false, noticeSeen: true, beta: false)
        let sent = try #require(hub.sent("PUT", "/api/v1/hub/update/settings").first)
        let data = try #require(sent.body)
        let json = try #require(JSONSerialization.jsonObject(with: data) as? [String: Any])
        #expect(json["auto"] as? Bool == false && json["auto_notice_seen"] as? Bool == true && json["source"] as? String == "release")
    }

    @Test func sourceSwitchPreviewsTheSavedSourceAndSupersedesAnOlderCheck() async throws {
        let hub = FakeHub()
        let oldCheck = HeldReply()
        let save = HeldReply()
        let preview = HeldReply()
        defer {
            oldCheck.release()
            save.release()
            preview.release()
        }
        hub.onAsync("PUT", "/api/v1/hub/update/settings") { _ in
            await save.hold()
            return Data(Self.webDevIdle.utf8)
        }
        hub.onAsync("POST", "/api/v1/hub/update/check") { req in
            if req.body == nil {
                await oldCheck.hold()
                return Data(Self.available.utf8)
            }
            await preview.hold()
            return Data(#"{"source":"web-dev","state":"available","latest":{"version":"web-dev-next","build":2,"newer":true,"bad":false}}"#.utf8)
        }
        let m = model(hub)
        m.apply(try status(Self.available))
        let old = Task { await m.check() }
        await oldCheck.waitForRequest()
        #expect(m.checking)

        let switching = Task { await m.setSource(.webDev) }
        await save.waitForRequest()
        #expect(m.savingSource && !m.checking && m.status?.updateSource == .release)
        save.release()
        await preview.waitForRequest()
        #expect(!m.savingSource && m.checking && m.status?.updateSource == .webDev)

        oldCheck.release()
        await old.value
        #expect(m.checking && m.status?.updateSource == .webDev && m.status?.latest == nil)
        preview.release()
        await switching.value
        #expect(!m.checking && m.status?.latest?.version == "web-dev-next")

        let put = try #require(hub.sent("PUT", "/api/v1/hub/update/settings").first)
        #expect(try body(put, as: [String: String].self) == ["source": "web-dev"])
        let post = try #require(hub.sent("POST", "/api/v1/hub/update/check").last)
        #expect(try body(post, as: [String: Bool].self) == ["preview": true])
    }

    @Test func sourceSwitchSkipsPreviewWhenTheHubDisablesIt() async {
        let hub = FakeHub()
        hub.on("PUT", "/api/v1/hub/update/settings", json: #"{"source":"web-dev","can_update":true,"supports_preview":false,"state":"idle"}"#)
        let m = model(hub)
        await m.setSource(.webDev)
        #expect(m.status?.isWebDevSource == true && !m.savingSource && !m.checking)
        #expect(hub.sent("POST", "/api/v1/hub/update/check").isEmpty)
    }

    @Test func previewRejectsAReplyFromADifferentSource() async {
        let hub = FakeHub()
        hub.on("PUT", "/api/v1/hub/update/settings", json: Self.webDevIdle)
        hub.on("POST", "/api/v1/hub/update/check", json: Self.available)
        let m = model(hub)
        await m.setSource(.webDev)
        #expect(hub.sent("POST", "/api/v1/hub/update/check").count == 1)
        #expect(m.status?.isWebDevSource == true && m.status?.latest == nil && !m.checking)
    }

    @Test(arguments: [true, false])
    func aCheckCannotOverwriteAnUpdateStartedLocallyOrObservedByPush(startsLocally: Bool) async throws {
        let hub = FakeHub()
        let reply = HeldReply()
        defer { reply.release() }
        hub.onAsync("POST", "/api/v1/hub/update/check") { _ in
            await reply.hold()
            return Data((startsLocally ? Self.webDevBuilding : Self.webDevIdle).utf8)
        }
        let installing = #"{"source":"web-dev","state":"installing"}"#
        hub.on("POST", "/api/v1/hub/update", json: installing)
        let m = model(hub)
        m.apply(try status(Self.webDevIdle))
        let pending = Task { await m.check() }
        await reply.waitForRequest()
        if startsLocally {
            await m.update(now: false)
            #expect(!m.checking)
        } else {
            m.apply(try status(installing))
        }
        reply.release()
        await pending.value
        #expect(m.status?.state == "installing" && !m.checking)
    }

    @Test func webDevelopmentStartsTheLatestTargetOnlyWithPreviewSupport() async throws {
        let hub = FakeHub()
        hub.on("POST", "/api/v1/hub/update", json: #"{"source":"web-dev","state":"building","supports_preview":true}"#)
        let m = model(hub)
        var initial = try status(Self.webDevIdle)
        m.apply(initial)
        await m.update(now: false)
        #expect(m.status?.working == true)
        await m.update(now: true)
        for support in [false, nil] as [Bool?] {
            initial.supportsPreview = support
            m.apply(initial)
            await m.update(now: false)
        }
        let bodies = hub.sent("POST", "/api/v1/hub/update")
        try #require(bodies.count == 4)
        #expect(try body(bodies[0], as: [String: String].self) == ["target": "latest"])
        #expect(try bodies.dropFirst().map { try body($0, as: [String: Bool].self) } == [["now": true], ["now": false], ["now": false]])
    }

    @Test func cancellationTracksTheRequestAndRefreshesHistoryWhenTheHubGoesIdle() async throws {
        let hub = FakeHub()
        let reply = HeldReply()
        defer { reply.release() }
        hub.onAsync("POST", "/api/v1/hub/update/cancel") { _ in
            await reply.hold()
            return Data(#"{"source":"web-dev","state":"building","can_cancel":true,"cancelling":true}"#.utf8)
        }
        hub.on("GET", "/api/v1/hub/update/history", json: #"{"history":[\#(Self.cancelledRecord)]}"#)
        let m = model(hub)
        m.apply(try status(Self.webDevBuilding))
        let pending = Task { await m.cancel() }
        await reply.waitForRequest()
        #expect(m.cancelling && m.status?.cancelling == false)
        await m.cancel()
        let requests = hub.sent("POST", "/api/v1/hub/update/cancel")
        #expect(requests.count == 1 && requests.first?.body == nil)
        reply.release()
        await pending.value
        #expect(m.cancelling && m.status?.cancelling == true)

        m.apply(try status(Self.webDevIdle))
        let deadline = ContinuousClock.now + .seconds(2)
        while m.history.isEmpty && ContinuousClock.now < deadline { try await Task.sleep(for: .milliseconds(10)) }
        #expect(!m.cancelling && m.history.first?.result == "cancelled")
        #expect(hub.sent("GET", "/api/v1/hub/update/history").count == 1)
    }

    @Test func cancellationFailureIsReportedAndReadsTheAuthoritativeStatus() async throws {
        let hub = FakeHub()
        hub.on("POST", "/api/v1/hub/update/cancel") { _ in throw APIError(status: 409, message: "The update already finished") }
        hub.on("GET", "/api/v1/hub/update", json: Self.webDevIdle)
        hub.on("GET", "/api/v1/hub/update/history", json: #"{"history":[]}"#)
        var reported: [Int] = []
        let m = model(hub, report: { if let apiError = $0 as? APIError { reported.append(apiError.status) } })
        m.apply(try status(Self.webDevBuilding))
        await m.cancel()
        #expect(reported == [409] && m.status?.state == "idle" && !m.cancelling)
        #expect(hub.sent("GET", "/api/v1/hub/update").count == 1)
    }

    /// A hub from before updates in the app answers 404: the page says so instead of failing.
    @Test func anOlderHub() async {
        let hub = FakeHub()
        let m = model(hub)
        await m.load()
        #expect(m.unsupported && m.loaded)
    }

    /// A timeout or no network says so instead of spinning for good; a second load reads it (#3484).
    @Test func anUnreachableHubSaysSo() async {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/hub/update") { _ in throw URLError(.timedOut) }
        let m = model(hub)
        await m.load()
        #expect(m.status == nil && m.loaded && !m.unsupported)
        #expect(m.error == HubUpdateModel.unreachable)
        hub.on("GET", "/api/v1/hub/update", json: Self.available)
        await m.load()
        #expect(m.status?.installable == true && m.error == nil)
    }

    /// Not connected to a hub says so; a cancelled load (the page went away) says nothing.
    @Test func noHubAndACancelledLoad() async {
        let none = HubUpdateModel(deps: HubUpdateDeps(api: { nil }, report: { _ in }, publish: { _ in }))
        await none.load()
        #expect(none.error == HubUpdateModel.noHub && none.loaded)
        let hub = FakeHub()
        hub.on("GET", "/api/v1/hub/update") { _ in throw CancellationError() }
        let m = model(hub)
        await m.load()
        #expect(m.status == nil && m.error == nil)
    }

    @Test func compatibility() {
        #expect(HubCompat.of(nil, appBuild: 100) == .ok)
        #expect(HubCompat.of(HubHello(protocolVersion: 1, minAppBuild: 0), appBuild: 100) == .ok)
        #expect(HubCompat.of(HubHello(), appBuild: 100) == .hubTooOld) // a hub from before protocols
        #expect(HubCompat.of(HubHello(protocolVersion: 1, minAppBuild: 120), appBuild: 100) == .appTooOld)
    }

    @Test func theLineOverTheAgentsList() throws {
        let avail = try JSON.decoder.decode(HubUpdateStatus.self, from: Data(Self.available.utf8))
        let offered = HubNotice.available(version: "v2-202611021700", build: 202611021700)
        #expect(HubNotice.of(avail, compat: .ok, dismissed: []) == offered)
        #expect(HubNotice.of(avail, compat: .ok, dismissed: [offered.dismissKey!]) == nil) // closed for this build
        var auto = avail
        auto.auto = true
        #expect(HubNotice.of(auto, compat: .ok, dismissed: []) == nil) // it will install by itself
        var held = auto
        held.latest?.held = "新版本不包含这个 hub 正在运行的提交"
        #expect(HubNotice.of(held, compat: .ok, dismissed: []) == offered) // held back: it will not, so it is offered
        auto.autoNotice = true
        #expect(HubNotice.of(auto, compat: .ok, dismissed: []) == .autoOn) // told once
        let waiting = try JSON.decoder.decode(HubUpdateStatus.self, from: Data(Self.waiting.utf8))
        #expect(HubNotice.of(waiting, compat: .ok, dismissed: []) == .updating("等 1 个在忙的结束"))
        var back = avail
        (back.state, back.error) = ("rolled_back", "更新到 v2 没成功，已回到 v1：box 没连回来")
        let wentBack = HubNotice.rolledBack("更新到 v2 没成功，已回到 v1：box 没连回来", build: 202611021700)
        #expect(HubNotice.of(back, compat: .ok, dismissed: []) == wentBack)
        // Closing one line lets the next one through, and closing that does not bring the first back.
        #expect(HubNotice.of(back, compat: .ok, dismissed: [wentBack.dismissKey!]) == offered)
        #expect(HubNotice.of(back, compat: .ok, dismissed: [wentBack.dismissKey!, offered.dismissKey!]) == nil)
        #expect(HubNotice.of(nil, compat: .appTooOld, dismissed: []) == .appTooOld)
        #expect(HubNotice.appTooOld.dismissKey == nil) // cannot be closed
        #expect(HubNotice.of(nil, compat: .hubTooOld, dismissed: []) == .hubTooOld)
        #expect(HubNotice.of(nil, compat: .hubTooOld, dismissed: ["hubTooOld"]) == nil)
        var bad = avail
        bad.latest?.bad = true
        #expect(HubNotice.of(bad, compat: .ok, dismissed: []) == nil) // went back before: not offered again
    }

    /// A release auto-update holds back says why (its code may not contain the hub's commit), and so does the history.
    @Test func aHeldRelease() throws {
        let json = Self.available.replacingOccurrences(of: #""bad":false}"#, with: #""bad":false,"held":"新版本不包含它"}"#)
        let s = try JSON.decoder.decode(HubUpdateStatus.self, from: Data(json.utf8))
        #expect(s.latest?.held == "新版本不包含它")
        #expect(try JSON.decoder.decode(HubUpdateStatus.self, from: Data(Self.available.utf8)).latest?.held == nil)
        let r = try JSON.decoder.decode(HubUpdateRecord.self, from: Data(#"{"from_version":"v1","to_version":"v2","to_build":202611021700,"result":"held","reason":"新版本不包含它","auto":true}"#.utf8))
        #expect(r.resultTitle == "没有自动装")
    }

    /// A Docker hub: a newer image gets a line (no Update, the page says what to run), closed per version.
    @Test func aDockerHub() throws {
        let docker = try JSON.decoder.decode(HubUpdateStatus.self, from: Data(Self.docker.utf8))
        #expect(docker.image == .init(name: "ghcr.io/owner/persona", tag: "0.3.0", pinned: true))
        #expect(HubNotice.of(docker, compat: .ok, dismissed: []) == .newImage(version: "0.4.0"))
        #expect(HubNotice.of(docker, compat: .ok, dismissed: ["image:0.4.0"]) == nil)
        #expect(HubNotice.of(docker, compat: .ok, dismissed: ["image:0.3.9"]) == .newImage(version: "0.4.0"))
        var current = docker
        current.latest?.newer = false
        #expect(HubNotice.of(current, compat: .ok, dismissed: []) == nil)
    }

    static let docker = #"{"version":"0.3.0","build":0,"channel":"docker","can_update":false,"why_not":"Docker 里的 hub 由新镜像更新","latest":{"version":"0.4.0","build":0,"newer":true,"bad":false},"state":"available","busy":[],"auto":false,"auto_notice":false,"confirmed":true,"image":{"name":"ghcr.io/owner/persona","tag":"0.3.0","pinned":true}}"#

    @Test func eventsCarryItLive() {
        guard case .hello(let info)? = ServerEvent.decode(Data(#"{"type":"hello","features":["x"],"channel":"release","build":202611021500,"protocol":1,"min_app_build":0}"#.utf8)) else {
            Issue.record("hello"); return
        }
        #expect(info == HubHello(features: ["x"], channel: "release", build: 202611021500, protocolVersion: 1, minAppBuild: 0))
        guard case .hubUpdate(let s)? = ServerEvent.decode(Data((#"{"type":"hub_update","update":"# + Self.waiting + "}").utf8)) else {
            Issue.record("hub_update"); return
        }
        #expect(s.state == "waiting_idle")
    }

    @Test func skills() async {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/skills", json: #"{"machine":"服务器","skills":[{"name":"lark-gateway","description":"飞书","source":"user"}]}"#)
        let m = SkillsModel(api: { hub.client })
        await m.load()
        #expect(m.skills.map(\.name) == ["lark-gateway"] && m.machine == "服务器")
    }

    /// Skills that cannot be read say why: not connected, the hub out of reach, the assistant's machine too slow, or
    /// the hub's own reason; a cancelled load says nothing (#4274).
    @Test func skillsSayWhyTheyCannotBeRead() async {
        let none = SkillsModel(api: { nil })
        await none.load()
        #expect(none.loaded && none.error == SkillsModel.noHub)
        let hub = FakeHub()
        let m = SkillsModel(api: { hub.client })
        hub.on("GET", "/api/v1/skills") { _ in throw URLError(.timedOut) }
        await m.load()
        #expect(m.loaded && m.error == SkillsModel.unreachable)
        hub.on("GET", "/api/v1/skills") { _ in throw APIError(status: 502, message: "context deadline exceeded") }
        await m.load()
        #expect(m.error == SkillsModel.machineSlow)
        hub.on("GET", "/api/v1/skills") { _ in throw APIError(status: 409, message: "还没设置助手跑在哪台电脑上") }
        await m.load()
        #expect(m.error == "还没设置助手跑在哪台电脑上")
        hub.on("GET", "/api/v1/skills", json: #"{"machine":"服务器","skills":[]}"#)
        await m.load()
        #expect(m.error == nil && m.skills.isEmpty)
        let cancelled = SkillsModel(api: { hub.client })
        hub.on("GET", "/api/v1/skills") { _ in throw CancellationError() }
        await cancelled.load()
        #expect(!cancelled.loaded && cancelled.error == nil)
    }

    @Test func sourcePickerOptionsRespectDevelopmentAvailabilityAndOlderHubs() throws {
        let configured = try status(#"""
        {"version":"v1","channel":"release","source":"release","can_update":true,"state":"idle",
         "development":{"configured":true,"branch":"main"}}
        """#)
        #expect(HubUpdatePresentation.showsSourcePicker(configured))
        #expect(HubUpdatePresentation.sourceOptions(for: configured) == [
            .init(source: .release, title: String(localized: "Release"), isSelected: true, isEnabled: true),
            .init(source: .beta, title: String(localized: "Beta (prereleases)"), isSelected: false, isEnabled: true),
            .init(source: .webDev, title: String(localized: "Web development"), isSelected: false, isEnabled: true),
        ])
        #expect(HubUpdatePresentation.developmentUnavailableReason(configured) == nil)

        let unconfigured = try status(#"""
        {"version":"web-dev-1","channel":"release","source":"web-dev","can_update":false,"state":"idle",
         "development":{"configured":false,"branch":"main","why":"Backup settings are required"}}
        """#)
        #expect(HubUpdatePresentation.showsSourcePicker(unconfigured))
        #expect(HubUpdatePresentation.sourceOptions(for: unconfigured) == [
            .init(source: .release, title: String(localized: "Release"), isSelected: false, isEnabled: true),
            .init(source: .beta, title: String(localized: "Beta (prereleases)"), isSelected: false, isEnabled: true),
            .init(source: .webDev, title: String(localized: "Web development"), isSelected: true, isEnabled: false),
        ])
        #expect(HubUpdatePresentation.developmentUnavailableReason(unconfigured) == "Backup settings are required")

        var fallbackWhy = unconfigured
        fallbackWhy.development?.why = "   "
        #expect(HubUpdatePresentation.developmentUnavailableReason(fallbackWhy)
            == String(localized: "Web development updates need a Linux or macOS hub that starts the built-in assistant."))

        let olderHub = try status(#"{"version":"0.6.2","channel":"release","source":"beta","can_update":true,"state":"idle"}"#)
        #expect(HubUpdatePresentation.showsSourcePicker(olderHub))
        #expect(HubUpdatePresentation.sourceOptions(for: olderHub) == [
            .init(source: .release, title: String(localized: "Release"), isSelected: false, isEnabled: true),
            .init(source: .beta, title: String(localized: "Beta (prereleases)"), isSelected: true, isEnabled: true),
        ])
        #expect(HubUpdatePresentation.developmentUnavailableReason(olderHub) == nil)

        let legacy = try status(Self.available)
        #expect(!HubUpdatePresentation.showsSourcePicker(legacy))
        let docker = try status(Self.docker)
        #expect(!HubUpdatePresentation.showsSourcePicker(docker))
    }

    @Test func sourceSwitchingAndActionDisablementAndFooters() throws {
        var idle = try status(#"{"version":"v1","channel":"release","source":"release","can_update":true,"state":"idle"}"#)
        #expect(!HubUpdatePresentation.isSourceSwitchDisabled(idle, savingSource: false))
        #expect(HubUpdatePresentation.isSourceSwitchDisabled(idle, savingSource: true))
        #expect(!HubUpdatePresentation.isCheckDisabled(idle, checking: false, savingSource: false))
        #expect(HubUpdatePresentation.isCheckDisabled(idle, checking: true, savingSource: false))
        #expect(HubUpdatePresentation.isCheckDisabled(idle, checking: false, savingSource: true))
        #expect(!HubUpdatePresentation.isUpdateDisabled(idle, savingSource: false))
        #expect(HubUpdatePresentation.isUpdateDisabled(idle, savingSource: true))

        let building = try status(Self.webDevBuilding)
        #expect(HubUpdatePresentation.isSourceSwitchDisabled(building, savingSource: false))
        #expect(HubUpdatePresentation.isCheckDisabled(building, checking: false, savingSource: false))
        #expect(HubUpdatePresentation.isUpdateDisabled(building, savingSource: false))

        let releaseFooter = HubUpdatePresentation.autoSectionFooter(idle)
        idle.source = "beta"
        let betaFooter = HubUpdatePresentation.autoSectionFooter(idle)
        idle.source = "web-dev"
        let webDevFooter = HubUpdatePresentation.autoSectionFooter(idle)
        idle.source = nil
        let legacyFooter = HubUpdatePresentation.autoSectionFooter(idle)
        #expect(Set([releaseFooter, betaFooter, webDevFooter, legacyFooter]).count == 4)
    }

    @Test func webDevMetadataAndLatestSubtitleStayCleanForStandardReleases() throws {
        let now = try #require(JSON.parseDate("2026-12-07T10:00:20Z"))
        let standardRelease = try status(#"""
        {"version":"v1-202611021500","channel":"release","source":"release","can_update":true,"state":"available",
         "development":{"configured":true,"branch":"main"},
         "latest":{"version":"v2-202611021700","build":2,"newer":true,"bad":false}}
        """#)
        #expect(HubUpdatePresentation.versionMetadata(for: standardRelease, now: now) == nil)
        #expect(HubUpdatePresentation.latestSubtitle(for: try #require(standardRelease.latest), now: now) == nil)

        let webDev = try status(#"""
        {"version":"web-dev-202612061000","channel":"release","source":"web-dev","can_update":true,"state":"available",
         "development":{"configured":true,"branch":"main","current_commit":"abcdef0123456789","current_updated_at":"2026-12-07T10:00:00Z"},
         "latest":{"version":"web-dev-202612071000","build":202612071000,"newer":true,"bad":false,
                   "branch":"main","commit":"fedcba9876543210","updated_at":"2026-12-07T10:00:00Z"}}
        """#)
        let meta = try #require(HubUpdatePresentation.versionMetadata(for: webDev, now: now))
        #expect(meta.branch == "main")
        #expect(meta.commit == "abcdef012345")
        #expect(meta.updatedText == String(localized: "Just now"))

        let latest = try #require(webDev.latest)
        let subtitle = try #require(HubUpdatePresentation.latestSubtitle(for: latest, now: now))
        #expect(subtitle == "main · fedcba987654 · \(String(localized: "Just now"))")
    }

    @Test func structuredDevelopmentProgressFormatsDeterminateIndeterminateAndTelemetry() throws {
        let backingUp = try status(#"""
        {
          "version":"web-dev-1","channel":"release","source":"web-dev","state":"backing_up","can_update":true,
          "can_cancel":true,"cancelling":false,
          "development_progress":{"phase":"backing_up","step":"archive_files","step_index":4,"step_total":7,
                                  "elapsed_seconds":12,"item_label":"files","item_done":2,"item_total":5,
                                  "bytes_done":0,"bytes_total":9000000000,"bytes_per_second":3000000000,"percent":45}
        }
        """#)
        let summary = try #require(HubUpdatePresentation.progressSummary(for: backingUp, cancelling: false))
        #expect(summary.phaseTitle == String(localized: "Backing up…"))
        #expect(summary.stepTitle == String(localized: "Archive history files"))
        #expect(summary.stepCounter == "4/7")
        #expect(summary.fraction == 0.45)
        #expect(summary.percentText == "45%")
        let detail = try #require(summary.detailLine)
        #expect(detail.contains("files"))
        #expect(detail.contains("0 B / 8.38 GB"))
        #expect(detail.contains("2.79 GB/s"))
        #expect(detail.contains(String(localized: "Files \(2)/\(5)")))
        #expect(summary.elapsedText == String(localized: "Elapsed \(String(localized: "\(12) s"))"))

        let cancellingBackup = try #require(HubUpdatePresentation.progressSummary(for: backingUp, cancelling: true))
        #expect(cancellingBackup.phaseTitle == String(localized: "Will stop after backup finishes…"))

        let preflight = try status(#"""
        {"version":"web-dev-1","channel":"release","source":"web-dev","state":"backing_up","can_update":true,
         "development_progress":{"phase":"backing_up","step":"preflight","step_index":1,"step_total":1,"elapsed_seconds":2}}
        """#)
        let cancellingPreflight = try #require(HubUpdatePresentation.progressSummary(for: preflight, cancelling: true))
        #expect(cancellingPreflight.phaseTitle == String(localized: "Cancelling…"))
        #expect(cancellingPreflight.fraction == nil && cancellingPreflight.percentText == nil)

        var sparse = try status(#"""
        {"version":"web-dev-1","channel":"release","source":"web-dev","state":"building","can_update":true,
         "development_progress":{"phase":"building","step":"database_dump","step_index":2,"step_total":6,"elapsed_seconds":125,
                                 "item_done":1,"item_total":3,"bytes_done":1048576,"percent":150}}
        """#)
        let clamped = try #require(HubUpdatePresentation.progressSummary(for: sparse))
        #expect(clamped.fraction == 1.0 && clamped.percentText == "100%")
        #expect(clamped.detailLine == "1.00 MB · \(String(localized: "Databases \(1)/\(3)"))")
        #expect(clamped.elapsedText == String(localized: "Elapsed \(String(localized: "\(2)m \(5)s"))"))

        sparse.developmentProgress?.percent = -10
        sparse.developmentProgress?.step = "custom_hook_step"
        sparse.developmentProgress?.bytesDone = nil
        sparse.developmentProgress?.elapsedSeconds = 3665
        let custom = try #require(HubUpdatePresentation.progressSummary(for: sparse))
        #expect(custom.fraction == 0.0 && custom.percentText == "0%")
        #expect(custom.stepTitle == "custom hook step")
        #expect(custom.detailLine == String(localized: "Items \(1)/\(3)"))
        #expect(custom.elapsedText == String(localized: "Elapsed \(String(localized: "\(1) hr \(1) min"))"))

        sparse.state = "waiting_idle"
        #expect(HubUpdatePresentation.progressSummary(for: sparse) == nil)
        #expect(HubUpdatePresentation.stepTitle("") == String(localized: "Current step"))
        #expect(HubUpdatePresentation.formatDuration(seconds: 120) == String(localized: "\(2) min [Chat View a38788]"))
    }

    @Test func cancelActionAndHistoryMetadataFormatting() throws {
        let idle = try status(Self.webDevIdle)
        #expect(HubUpdatePresentation.cancelAction(for: idle, cancelling: false) == nil)

        let building = try status(Self.webDevBuilding)
        #expect(HubUpdatePresentation.cancelAction(for: building, cancelling: false)
            == .init(title: String(localized: "Cancel Update"), isDisabled: false))
        #expect(HubUpdatePresentation.cancelAction(for: building, cancelling: true)
            == .init(title: String(localized: "Cancelling…"), isDisabled: true))

        var serverCancelling = building
        serverCancelling.cancelling = true
        #expect(HubUpdatePresentation.cancelAction(for: serverCancelling, cancelling: false)
            == .init(title: String(localized: "Cancelling…"), isDisabled: true))

        let webDevRecord = try JSON.decoder.decode(HubUpdateRecord.self, from: Data(Self.cancelledRecord.utf8))
        #expect(HubUpdatePresentation.historySourceBadge(for: webDevRecord) == String(localized: "Web development"))
        #expect(HubUpdatePresentation.historyCommit(for: webDevRecord) == "abcdef012345")

        let duplicateCommit = try JSON.decoder.decode(
            HubUpdateRecord.self,
            from: Data(#"{"from_version":"v1","to_version":"web-dev-abcdef012345","to_build":2,"result":"updated","auto":false,"source":"beta","commit":"abcdef0123456789"}"#.utf8)
        )
        #expect(HubUpdatePresentation.historySourceBadge(for: duplicateCommit) == String(localized: "Beta (prereleases)"))
        #expect(HubUpdatePresentation.historyCommit(for: duplicateCommit) == nil)

        let releaseRecord = try JSON.decoder.decode(
            HubUpdateRecord.self,
            from: Data(#"{"from_version":"v1","to_version":"v2","to_build":2,"result":"updated","auto":true,"source":"release"}"#.utf8)
        )
        #expect(HubUpdatePresentation.historySourceBadge(for: releaseRecord) == nil)
        #expect(HubUpdatePresentation.historyCommit(for: releaseRecord) == nil)
    }
}
