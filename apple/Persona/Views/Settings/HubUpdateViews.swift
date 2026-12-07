import BeautifulUI
import PersonaWire
import SwiftUI

/// What the hub page needs from the app: the hub, error reporting, and where the status lives for the rest of the app
/// (AppModel.hubUpdate: the line over the Agents list, the connection title). Tests pass a FakeHub's client.
struct HubUpdateDeps {
    var api: () -> APIClient?
    var report: (Error) -> Void
    var publish: (HubUpdateStatus) -> Void

    static var live: HubUpdateDeps {
        let model = AppModel.shared
        return HubUpdateDeps(api: { model.api }, report: { model.show($0) }, publish: { s in if model.hubUpdate != s { model.hubUpdate = s } })
    }
}

/// Settings › hub (docs/operations/hub-update.md「In the App」): the hub's version and channel, checking for and installing a release,
/// what an update waits for, turning auto-update on and off, and the history.
@Observable final class HubUpdateModel {
    private(set) var status: HubUpdateStatus?
    private(set) var history: [HubUpdateRecord] = []
    private(set) var loaded = false
    /// The hub predates updates in the app (no /api/v1/hub/update).
    private(set) var unsupported = false
    private(set) var checking = false
    private(set) var savingSource = false
    var cancelling: Bool { cancelInFlight || status?.cancelling == true }
    private(set) var error: String?
    private var cancelInFlight = false
    @ObservationIgnored private let deps: HubUpdateDeps
    @ObservationIgnored private var checkSeq = 0
    /// A status applied while a request is in flight takes precedence over its reply.
    @ObservationIgnored private var statusRevision = 0
    /// Monotonic tag for history writes: a slower, earlier GET must not overwrite a newer reload's snapshot.
    @ObservationIgnored private var historyGeneration = 0

    init(deps: HubUpdateDeps = .live) { self.deps = deps }

    /// Said when the version could not be read for a timeout or no network: `shown` is nil for those, and the page
    /// had nothing else to show in their place, spinning for good (#3484).
    static var unreachable: String { String(localized: "Can't reach the hub to read its version") }
    static var noHub: String { String(localized: "Not connected to a hub yet") }

    func load() async {
        guard let api = deps.api() else {
            if status == nil { error = Self.noHub }
            loaded = true
            return
        }
        // Claim this load's write generation before the requests fly; a finished status below makes reloadHistory
        // claim a newer one, so a delayed inline snapshot is dropped instead of covering the fresher reload.
        let gen = historyGeneration + 1
        historyGeneration = gen
        let revision = statusRevision
        // Status and history are independent GETs: issue both at once instead of making history wait for status.
        async let respStatus = api.hubUpdate()
        // try? here (not on respStatus): only the status request's 404 may mark the hub unsupported, never history's.
        async let respHistory = (try? api.hubUpdateHistory()) ?? []
        do {
            // apply before assigning history, as before: it may spawn reloadHistory, which claims the last word.
            let fetched = try await respStatus
            if revision == statusRevision { apply(fetched) }
            let h = await respHistory
            if gen == historyGeneration { history = h }
            error = nil
        } catch let e as APIError where e.status == 404 {
            if revision == statusRevision { unsupported = true }
        } catch {
            if revision == statusRevision && !error.isCancellation {
                self.error = error.shown ?? (status == nil ? Self.unreachable : self.error)
            }
        }
        loaded = true
    }

    /// A newer status (from a request here, or the `hub_update` event).
    func apply(_ s: HubUpdateStatus) {
        let finished = status?.state != s.state && (["updated", "rolled_back", "failed"].contains(s.state) ||
            (s.state == "idle" && status?.working == true))
        statusRevision += 1
        status = s
        deps.publish(s)
        if finished { Task { await reloadHistory() } }
    }

    private func reloadHistory() async {
        guard let api = deps.api() else { return }
        let gen = historyGeneration + 1
        historyGeneration = gen
        if let h = try? await api.hubUpdateHistory(), gen == historyGeneration { history = h }
    }

    func check(preview: Bool = false, expectedSource: String? = nil) async {
        guard !savingSource, let api = deps.api() else { return }
        let expectedSource = expectedSource ?? status.map { $0.source ?? "release" }
        checkSeq += 1
        let seq = checkSeq
        checking = true
        defer { if checkSeq == seq { checking = false } }
        do {
            let next = try await api.checkHubUpdate(preview: preview)
            guard checkSeq == seq else { return }
            if let expectedSource, (status?.source ?? "release") != expectedSource || (next.source ?? "release") != expectedSource { return }
            if status?.working == true && !next.working { return }
            apply(next)
        } catch {
            if checkSeq == seq && (expectedSource == nil || expectedSource == (status?.source ?? "release")) { deps.report(error) }
        }
    }

    private func supersedeCheck() {
        checkSeq += 1
        checking = false
    }

    /// Starts the update; `now` is the second confirmation's Update Now (it does not wait for idle).
    func update(now: Bool) async {
        guard !savingSource, let api = deps.api() else { return }
        supersedeCheck()
        let revision = statusRevision
        let target = !now && status?.isWebDevSource == true && status?.supportsPreview == true ? "latest" : nil
        do {
            let next = try await api.startHubUpdate(now: now, target: target)
            if revision == statusRevision { apply(next) }
        } catch { deps.report(error) }
    }

    func cancel() async {
        guard !cancelling, let api = deps.api() else { return }
        cancelInFlight = true
        defer { cancelInFlight = false }
        let revision = statusRevision
        do {
            let next = try await api.cancelHubUpdate()
            if revision == statusRevision { apply(next) }
        } catch {
            deps.report(error)
            await load()
        }
    }

    func setAuto(_ on: Bool) async {
        guard let api = deps.api() else { return }
        do { apply(try await api.setHubUpdate(auto: on)) } catch { deps.report(error) }
    }

    func setSource(_ next: HubUpdateSource) async {
        guard !savingSource, let api = deps.api() else { return }
        supersedeCheck()
        savingSource = true
        let updated: HubUpdateStatus
        do {
            defer { savingSource = false }
            updated = try await api.setHubUpdate(source: next)
            apply(updated)
        } catch {
            deps.report(error)
            return
        }
        if updated.shouldAutoCheckAfterSourceSwitch {
            await check(preview: true, expectedSource: updated.source ?? "release")
        }
    }

    func setBeta(_ on: Bool) async {
        await setSource(on ? .beta : .release)
    }

    /// 「自动更新已开启」 seen: not shown again.
    func noticeSeen() async {
        guard let api = deps.api() else { return }
        do { apply(try await api.setHubUpdate(noticeSeen: true)) } catch { deps.report(error) }
    }
}

/// Pure presentation helpers for `HubSettingsPage` (source picker options/disablement, web-dev metadata,
/// structured `development_progress` formatting, cancel state, and history badges).
enum HubUpdatePresentation {
    struct SourceOption: Equatable, Identifiable {
        var source: HubUpdateSource
        var title: String
        var isSelected: Bool
        var isEnabled: Bool
        var id: HubUpdateSource { source }
    }

    struct VersionMetadata: Equatable {
        var branch: String?
        var commit: String?
        var updatedText: String?
    }

    struct ProgressSummary: Equatable {
        var phaseTitle: String
        var stepTitle: String
        var stepCounter: String?
        var fraction: Double?
        var percentText: String?
        var detailLine: String?
        var elapsedText: String?
    }

    struct CancelAction: Equatable {
        var title: String
        var isDisabled: Bool
    }

    static func showsSourcePicker(_ status: HubUpdateStatus) -> Bool {
        status.source != nil && status.channel == "release"
    }

    static func sourceTitle(_ source: HubUpdateSource) -> String {
        switch source {
        case .release: String(localized: "Release")
        case .beta: String(localized: "Beta (prereleases)")
        case .webDev: String(localized: "Web development")
        }
    }

    static func sourceOptions(for status: HubUpdateStatus) -> [SourceOption] {
        var sources: [HubUpdateSource] = [.release, .beta]
        if status.development != nil { sources.append(.webDev) }
        let selected = status.updateSource
        return sources.map { source in
            let enabled = source == .webDev ? status.development?.configured == true : true
            return SourceOption(
                source: source,
                title: sourceTitle(source),
                isSelected: source == selected,
                isEnabled: enabled
            )
        }
    }

    static func isSourceSwitchDisabled(_ status: HubUpdateStatus, savingSource: Bool) -> Bool {
        status.working || savingSource
    }

    static func isCheckDisabled(_ status: HubUpdateStatus, checking: Bool, savingSource: Bool) -> Bool {
        checking || status.working || savingSource
    }

    static func isUpdateDisabled(_ status: HubUpdateStatus, savingSource: Bool) -> Bool {
        savingSource || status.working
    }

    static func developmentUnavailableReason(_ status: HubUpdateStatus) -> String? {
        guard showsSourcePicker(status), let dev = status.development, !dev.configured else { return nil }
        if let why = trimmedNonEmpty(dev.why) { return why }
        return String(localized: "Web development updates need a Linux or macOS hub that starts the built-in assistant.")
    }

    static func autoSectionFooter(_ status: HubUpdateStatus) -> String {
        guard showsSourcePicker(status) else {
            return String(localized: "When on, new versions install themselves once the assistant and all agents are idle, and you get a notification afterward.")
        }
        switch status.updateSource {
        case .release:
            return String(localized: "Tracks stable releases. When auto-update is on, new versions install once the assistant and all agents are idle. An update in progress must finish before switching sources.")
        case .beta:
            return String(localized: "Tracks prereleases from the beta channel. Choose Release to return to stable updates. An update in progress must finish before switching sources.")
        case .webDev:
            return String(localized: "Tracks Web development builds from the configured branch. Auto-update checks hourly, backs up before installing, and turns off if you switch sources. An update in progress must finish before switching sources.")
        }
    }

    static func shortCommit(_ commit: String?) -> String? {
        guard let trimmed = trimmedNonEmpty(commit) else { return nil }
        return String(trimmed.prefix(12))
    }

    static func versionMetadata(for status: HubUpdateStatus, now: Date = AppClock.now) -> VersionMetadata? {
        let isWebDevBuild = status.runningChannel == "web-dev"
        let commit = shortCommit(status.development?.currentCommit)
        guard isWebDevBuild || commit != nil else { return nil }
        let branch = trimmedNonEmpty(status.development?.branch)
        let updated = WhenText.text(of: status.development?.currentUpdatedAt, now: now)
        let updatedText = updated.isEmpty ? nil : updated
        if branch == nil && commit == nil && updatedText == nil { return nil }
        return VersionMetadata(branch: branch, commit: commit, updatedText: updatedText)
    }

    static func latestSubtitle(for latest: HubUpdateStatus.Latest, now: Date = AppClock.now) -> String? {
        var parts: [String] = []
        if let branch = trimmedNonEmpty(latest.branch) { parts.append(branch) }
        if let commit = shortCommit(latest.commit) { parts.append(commit) }
        let updated = WhenText.text(of: latest.updatedAt, now: now)
        if !updated.isEmpty { parts.append(updated) }
        return parts.isEmpty ? nil : parts.joined(separator: " · ")
    }

    static func workingTitle(for status: HubUpdateStatus, cancelling: Bool) -> String {
        let isCancelling = cancelling || status.cancelling
        guard isCancelling else { return status.stateTitle }
        if status.state == "backing_up", !isEarlyPreflight(status.developmentProgress) {
            return String(localized: "Will stop after backup finishes…")
        }
        return String(localized: "Cancelling…")
    }

    static func progressSummary(for status: HubUpdateStatus, cancelling: Bool = false) -> ProgressSummary? {
        guard let progress = status.developmentProgress, progress.phase == status.state else { return nil }
        let stepCounter = progress.stepIndex > 0 && progress.stepTotal > 0 ? "\(progress.stepIndex)/\(progress.stepTotal)" : nil
        let clampedPercent = progress.percent.map { min(100, max(0, $0)) }
        let fraction = clampedPercent.map { Double($0) / 100.0 }
        let percentText = clampedPercent.map { "\($0)%" }

        var details: [String] = []
        if let itemLabel = trimmedNonEmpty(progress.itemLabel) {
            details.append(itemLabel)
        }
        if let bytesDone = progress.bytesDone {
            let doneText = MetricFormat.bytes(max(0, bytesDone))
            if let bytesTotal = progress.bytesTotal, bytesTotal > 0 {
                details.append("\(doneText) / \(MetricFormat.bytes(bytesTotal))")
            } else {
                details.append(doneText)
            }
        }
        if let bytesPerSecond = progress.bytesPerSecond, bytesPerSecond > 0 {
            details.append(MetricFormat.rate(Double(bytesPerSecond)))
        }
        if let done = progress.itemDone, let total = progress.itemTotal, total > 0 {
            details.append(itemCountText(step: progress.step, done: done, total: total))
        }

        let elapsedText: String? = progress.elapsedSeconds >= 0
            ? String(localized: "Elapsed \(formatDuration(seconds: progress.elapsedSeconds))")
            : nil

        return ProgressSummary(
            phaseTitle: workingTitle(for: status, cancelling: cancelling),
            stepTitle: stepTitle(progress.step),
            stepCounter: stepCounter,
            fraction: fraction,
            percentText: percentText,
            detailLine: details.isEmpty ? nil : details.joined(separator: " · "),
            elapsedText: elapsedText
        )
    }

    static func cancelAction(for status: HubUpdateStatus, cancelling: Bool) -> CancelAction? {
        guard status.canCancel else { return nil }
        let isCancelling = cancelling || status.cancelling
        return CancelAction(
            title: isCancelling ? String(localized: "Cancelling…") : String(localized: "Cancel Update"),
            isDisabled: isCancelling
        )
    }

    static func historySourceBadge(for record: HubUpdateRecord) -> String? {
        guard let raw = trimmedNonEmpty(record.source) else { return nil }
        if let source = HubUpdateSource(rawValue: raw) {
            return source == .release ? nil : sourceTitle(source)
        }
        return raw
    }

    static func historyCommit(for record: HubUpdateRecord) -> String? {
        guard let short = shortCommit(record.commit) else { return nil }
        if record.toVersion.localizedCaseInsensitiveContains(short) { return nil }
        return short
    }

    static func stepTitle(_ step: String) -> String {
        switch step {
        case "preflight": String(localized: "Check backup settings")
        case "fetch": String(localized: "Fetch commit")
        case "npm_install": String(localized: "Install Web dependencies")
        case "web_build": String(localized: "Build Web app and public sharing")
        case "runtime_packages": String(localized: "Package runtime assets")
        case "go_build": String(localized: "Compile programs")
        case "manifest": String(localized: "Verify package checksums")
        case "quiesce": String(localized: "Pause writers")
        case "database_dump": String(localized: "Dump databases")
        case "archive_files": String(localized: "Archive history files")
        case "archive_programs": String(localized: "Archive programs and computer packages")
        case "resume_writers": String(localized: "Resume writers")
        case "verify_snapshot": String(localized: "Verify snapshot")
        case "prepare_artifacts": String(localized: "Stage programs and computer packages")
        default:
            trimmedNonEmpty(step.replacingOccurrences(of: "_", with: " ")) ?? String(localized: "Current step")
        }
    }

    static func formatDuration(seconds: Int) -> String {
        let s = max(0, seconds)
        if s < 60 { return String(localized: "\(s) s") }
        if s < 3600 {
            return s % 60 == 0
                ? String(localized: "\(s / 60) min [Chat View a38788]")
                : String(localized: "\(s / 60)m \(s % 60)s")
        }
        return String(localized: "\(s / 3600) hr \(s % 3600 / 60) min")
    }

    private static func itemCountText(step: String, done: Int, total: Int) -> String {
        switch step {
        case "archive_files": String(localized: "Files \(done)/\(total)")
        case "database_dump": String(localized: "Databases \(done)/\(total)")
        default: String(localized: "Items \(done)/\(total)")
        }
    }

    private static func isEarlyPreflight(_ progress: HubUpdateStatus.DevelopmentProgress?) -> Bool {
        progress?.phase == "backing_up" && progress?.step == "preflight" && progress?.stepTotal == 1
    }

    private static func trimmedNonEmpty(_ value: String?) -> String? {
        guard let trimmed = value?.trimmingCharacters(in: .whitespacesAndNewlines), !trimmed.isEmpty else { return nil }
        return trimmed
    }
}

/// The page.
struct HubSettingsPage: View {
    @Environment(AppModel.self) private var app
    @State private var model: HubUpdateModel
    @State private var confirmNow = false

    init(model: HubUpdateModel = HubUpdateModel()) { _model = State(initialValue: model) }

    var body: some View {
        SettingsForm {
            if model.unsupported {
                Section {
                    Text("This hub is too old to check or update its version from the app. Update it once with install.sh on the hub machine and it will work.")
                        .foregroundStyle(.secondary)
                }
            } else if let s = model.status {
                versionSection(s)
                updateSection(s)
                if s.canUpdate || HubUpdatePresentation.showsSourcePicker(s) { autoSection(s) }
                nodesSection
                if !model.history.isEmpty { historySection }
            } else if let e = model.error {
                Section { Text(e).foregroundStyle(.secondary) }
            } else {
                Section { ProgressView().frame(maxWidth: .infinity) }
            }
        }
        .accessibilityIdentifier("hub.page") // UI tests find the page by this, not by its title (#22907)
        .themedPage()
        .detailTitle("hub")
        .task { await model.load() }
        // Before the version was read, pulling down reads it again (a check needs a hub that answered).
        .refreshable { if model.status == nil { await model.load() } else { await model.check() } }
        .onChange(of: app.hubUpdate) { _, s in
            if let s, s != model.status { model.apply(s) }
        }
        .accessibleConfirmationDialog("Update Now?", isPresented: $confirmNow, titleVisibility: .visible) {
            Button("Update Now", role: .destructive) { Task { await model.update(now: true) } }
        } message: {
            Text("This won't wait for them to finish: anything waiting on the hub is interrupted (the assistant's current turn, uploads in progress, terminal connections). Agents in herdr aren't affected and reconnect once the hub is back.")
        }
    }

    // MARK: Sections

    private func versionSection(_ s: HubUpdateStatus) -> some View {
        let meta = HubUpdatePresentation.versionMetadata(for: s)
        return Section {
            Group {
                info(String(localized: "Version"), s.version, code: true)
                info(String(localized: "Channels"), s.channelTitle)
                if let branch = meta?.branch { info(String(localized: "Branch"), branch) }
                if let commit = meta?.commit { info(String(localized: "Commit"), commit, code: true) }
                if let updated = meta?.updatedText { info(String(localized: "Build Updated"), updated) }
                if let at = s.lastCheck { info(String(localized: "Last Checked"), WhenText.text(of: at)) }
                Button {
                    Task { await model.check() }
                } label: {
                    HStack {
                        Text(model.checking ? String(localized: "Checking…") : String(localized: "Check for Updates")).lineLimit(1)
                        if model.checking { Spacer(); ProgressView().controlSize(.small) }
                    }
                }
                .disabled(HubUpdatePresentation.isCheckDisabled(s, checking: model.checking, savingSource: model.savingSource))
                .accessibilityIdentifier("hub.check")
            }
            .bareListRow()
        }
    }

    @ViewBuilder private func updateSection(_ s: HubUpdateStatus) -> some View {
        Section {
            if s.channel == "docker" {
                dockerRows(s)
            } else if !s.canUpdate {
                Text(s.whyNot.map { String(localized: "This hub doesn't update itself: \($0).") } ?? String(localized: "This hub doesn't update itself.")).foregroundStyle(.secondary)
            } else if let l = s.latest, l.newer {
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    Text("New Version \(l.version) [Hub Update Views cf4c45]").font(Theme.Font.bodyStrong).lineLimit(1)
                    if let subtitle = HubUpdatePresentation.latestSubtitle(for: l) {
                        Text(subtitle)
                            .font(Theme.Font.code)
                            .foregroundStyle(.secondary)
                            .lineLimit(2)
                            .accessibilityIdentifier("hub.latestMeta")
                    }
                    if let notes = l.notes, !notes.isEmpty { Text(notes).font(Theme.Font.secondary).foregroundStyle(.secondary) }
                    if l.bad {
                        Label("This version failed to start last time and was rolled back; auto-update won't install it again.", systemImage: Theme.Icon.error)
                            .font(Theme.Font.secondary).foregroundStyle(Theme.caution)
                    } else if let why = l.held, s.auto {
                        Label("Auto-update won't install this version: \(why). If you're sure it's fine, update manually.", systemImage: Theme.Icon.error)
                            .font(Theme.Font.secondary).foregroundStyle(Theme.caution)
                            .accessibilityIdentifier("hub.held")
                    }
                }
                if s.working {
                    progressRows(s)
                } else {
                    Button {
                        Task { await model.update(now: false) }
                    } label: {
                        Text("Update Hub").lineLimit(1).frame(maxWidth: .infinity) // the version is right above
                    }
                    .themedButton(prominent: true)
                    .disabled(HubUpdatePresentation.isUpdateDisabled(s, savingSource: model.savingSource))
                    .listRowBackground(Color.clear)
                    .accessibilityIdentifier("hub.update")
                }
            } else if s.working {
                progressRows(s)
            } else {
                Label("Up to Date", systemImage: Theme.Icon.successFilled).foregroundStyle(Theme.positive)
            }
            if let e = s.error, !e.isEmpty, !s.working {
                Text(e).font(Theme.Font.secondary).foregroundStyle(s.state == "rolled_back" ? Theme.caution : Theme.danger)
            }
        } header: {
            SettingsHeading(String(localized: "Update [Hub Update Views 3055a0]"))
        } footer: {
            if s.canUpdate {
                Text("Updates wait until the assistant and all agents are idle before restarting the hub; if the new version doesn't start, it rolls back automatically. Connections drop briefly during the restart.")
            }
        }
    }

    @ViewBuilder private func progressRows(_ s: HubUpdateStatus) -> some View {
        if let progress = HubUpdatePresentation.progressSummary(for: s, cancelling: model.cancelling) {
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                HStack(spacing: Theme.Space.s) {
                    if progress.fraction == nil {
                        ProgressView().controlSize(.small)
                    }
                    Text(progress.phaseTitle)
                        .font(Theme.Font.bodyStrong)
                        .lineLimit(1)
                    Spacer(minLength: Theme.Space.s)
                    if let counter = progress.stepCounter {
                        Text(counter)
                            .font(Theme.Font.caption)
                            .monospacedDigit()
                            .foregroundStyle(.secondary)
                            .lineLimit(1)
                    }
                }
                HStack(spacing: Theme.Space.s) {
                    Text(progress.stepTitle)
                        .font(Theme.Font.secondary)
                        .foregroundStyle(.secondary)
                        .lineLimit(2)
                    Spacer(minLength: Theme.Space.s)
                    if let percentText = progress.percentText {
                        Text(percentText)
                            .font(Theme.Font.captionStrong)
                            .monospacedDigit()
                            .foregroundStyle(.secondary)
                            .lineLimit(1)
                    }
                }
                if let fraction = progress.fraction {
                    ProgressView(value: fraction)
                        .tint(Theme.accent)
                }
                if progress.detailLine != nil || progress.elapsedText != nil {
                    HStack(spacing: Theme.Space.s) {
                        if let detail = progress.detailLine {
                            Text(detail)
                                .font(Theme.Font.caption)
                                .monospacedDigit()
                                .foregroundStyle(.secondary)
                                .lineLimit(2)
                        }
                        Spacer(minLength: Theme.Space.s)
                        if let elapsed = progress.elapsedText {
                            Text(elapsed)
                                .font(Theme.Font.caption)
                                .monospacedDigit()
                                .foregroundStyle(.secondary)
                                .lineLimit(1)
                        }
                    }
                }
            }
            .padding(.vertical, Theme.Space.xxs)
            .accessibilityIdentifier("hub.progress")
        } else {
            HStack(spacing: Theme.Space.s) {
                ProgressView().controlSize(.small)
                Text(HubUpdatePresentation.workingTitle(for: s, cancelling: model.cancelling)).lineLimit(1)
                if let p = s.progress, s.state == "downloading" { Text(p).font(Theme.Font.code).foregroundStyle(.secondary).lineLimit(1) }
            }
            .accessibilityIdentifier("hub.progress")
        }
        if s.state == "waiting_idle", !s.busy.isEmpty {
            ForEach(s.busy) { b in
                Label {
                    Text(b.title).lineLimit(1)
                    Text(b.machine).font(Theme.Font.caption).foregroundStyle(.secondary).lineLimit(1)
                } icon: {
                    ThemedIcon(Theme.Icon.inProgress).foregroundStyle(Theme.busy)
                }
            }
            Button(role: .destructive) { confirmNow = true } label: { Text("Update Now…").lineLimit(1) }
                .disabled(model.cancelling)
                .accessibilityIdentifier("hub.updateNow")
        }
        if let cancel = HubUpdatePresentation.cancelAction(for: s, cancelling: model.cancelling) {
            Button(role: .destructive) {
                Task { await model.cancel() }
            } label: {
                HStack(spacing: Theme.Space.xs) {
                    if cancel.isDisabled { ProgressView().controlSize(.small) }
                    Text(cancel.title).lineLimit(1)
                }
                .frame(maxWidth: .infinity)
            }
            .themedButton()
            .disabled(cancel.isDisabled)
            .listRowBackground(Color.clear)
            .accessibilityIdentifier("hub.cancel")
        }
    }

    @ViewBuilder private func dockerRows(_ s: HubUpdateStatus) -> some View {
        if let l = s.latest, l.newer {
            Text("New Image \(l.version)").font(Theme.Font.bodyStrong).lineLimit(1)
            if let im = s.image, im.pinned {
                // `pull` alone keeps the version the tag names: the tag changes first.
                Text("On the hub machine (NAS), change PERSONA_IMAGE in the .env next to the compose file to:").foregroundStyle(.secondary)
                copyRow(im.name + ":" + l.version)
                Text("Then run this in that directory:").foregroundStyle(.secondary)
            } else {
                Text("On the hub machine (NAS), run this in the compose file's directory:").foregroundStyle(.secondary)
            }
        } else {
            Text("A Docker hub updates with a new image: when one is out, run this in the compose file's directory").foregroundStyle(.secondary)
        }
        copyRow(Self.dockerCommand)
    }

    private func copyRow(_ text: String) -> some View {
        HStack {
            Text(text).font(Theme.Font.code).lineLimit(1).minimumScaleFactor(0.7).textSelection(.enabled)
            Spacer(minLength: Theme.Space.s)
            Button { UIPasteboard.general.string = text; Haptics.success() } label: {
                ThemedIcon(Theme.Icon.copy)
            }
            .buttonStyle(.borderless)
            .accessibilityLabel("Copy [Message Menu 63d90d]")
        }
    }

    static let dockerCommand = "docker compose pull && docker compose up -d"

    private func autoSection(_ s: HubUpdateStatus) -> some View {
        Section {
            if s.canUpdate {
                Toggle(isOn: Binding(get: { s.auto }, set: { on in Task { await model.setAuto(on) } })) {
                    Text("Update Hub Automatically").lineLimit(1)
                }
                .disabled(model.savingSource)
                .accessibilityIdentifier("hub.auto")
            }
            if HubUpdatePresentation.showsSourcePicker(s) {
                sourcePickerRow(s)
                if let reason = HubUpdatePresentation.developmentUnavailableReason(s) {
                    Text(reason)
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .accessibilityIdentifier("hub.source.why")
                }
            }
        } footer: {
            Text(HubUpdatePresentation.autoSectionFooter(s))
        }
    }

    private func sourcePickerRow(_ s: HubUpdateStatus) -> some View {
        let options = HubUpdatePresentation.sourceOptions(for: s)
        let disabled = HubUpdatePresentation.isSourceSwitchDisabled(s, savingSource: model.savingSource)
        return LabeledContent {
            HStack(spacing: Theme.Space.xs) {
                if model.savingSource {
                    ProgressView().controlSize(.small)
                }
                Menu {
                    ForEach(options) { option in
                        Button {
                            guard option.source != s.updateSource else { return }
                            Task { await model.setSource(option.source) }
                        } label: {
                            if option.isSelected {
                                Label(option.title, systemImage: Theme.Icon.done)
                            } else {
                                Text(option.title)
                            }
                        }
                        .disabled(!option.isEnabled)
                        .accessibilityIdentifier("hub.source.\(option.source.rawValue)")
                    }
                } label: {
                    HStack(spacing: Theme.Space.xs) {
                        Text(HubUpdatePresentation.sourceTitle(s.updateSource))
                            .lineLimit(1)
                        ThemedIcon(Theme.Icon.choices)
                            .font(Theme.Font.caption)
                    }
                    .foregroundStyle(disabled ? .secondary : .primary)
                }
                .disabled(disabled)
                .accessibilityIdentifier("hub.source")
            }
        } label: {
            Text("Update Source").lineLimit(1)
        }
    }

    private var nodesSection: some View {
        Section {
            ForEach(app.machines) { m in
                NavigationLink(value: MachineDetailRoute(id: m.id)) {
                    HStack(spacing: Theme.Space.s) {
                        Text(m.name).lineLimit(1)
                        Spacer(minLength: Theme.Space.s)
                        if m.nodeMismatch == true { Chip(text: String(localized: "Mismatch"), look: .tone(StatusPalette.working)) }
                        Text(m.nodeVersion ?? (m.online ? String(localized: "Unknown [Session Modes 4d8c1c]") : String(localized: "Offline [Machine Entity be1b4f]")))
                            .font(Theme.Font.code).foregroundStyle(.secondary).lineLimit(1).truncationMode(.middle)
                    }
                }
            }
        } header: {
            SettingsHeading(String(localized: "personad on Your Computers"))
        } footer: {
            Text("After the hub updates, your computers keep their personad version unless auto_update_nodes is on in hub.json. To update one, tap it and choose Redeploy.")
        }
    }

    private var historySection: some View {
        Section {
            ForEach(model.history.prefix(10)) { r in
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    HStack(spacing: Theme.Space.s) {
                        Text(r.resultTitle).font(Theme.Font.bodyStrong)
                            .foregroundStyle(historyResultColor(r.result))
                            .lineLimit(1)
                        if r.auto { Chip(text: String(localized: "Auto"), look: .outline) }
                        if let sourceBadge = HubUpdatePresentation.historySourceBadge(for: r) {
                            Chip(text: sourceBadge, look: .neutral, shrinks: true)
                        }
                        Spacer(minLength: Theme.Space.s)
                        if let at = r.ended ?? r.started { Text(WhenText.text(of: at)).font(Theme.Font.caption).foregroundStyle(.secondary).lineLimit(1) }
                    }
                    Text("\(r.fromVersion) → \(r.toVersion)").font(Theme.Font.code).foregroundStyle(.secondary).lineLimit(1).truncationMode(.middle)
                    if let commit = HubUpdatePresentation.historyCommit(for: r) {
                        Text(commit).font(Theme.Font.code).foregroundStyle(.secondary).lineLimit(1)
                    }
                    if let why = r.reason, !why.isEmpty { Text(why).font(Theme.Font.caption).foregroundStyle(.secondary) }
                }
            }
        } header: {
            SettingsHeading(String(localized: "Update History"))
        }
    }

    private func historyResultColor(_ result: String) -> Color {
        switch result {
        case "updated": Theme.positive
        case "rolled_back", "held": Theme.caution
        case "cancelled": .secondary
        default: Theme.danger
        }
    }

    @ViewBuilder private func info(_ title: String, _ value: String, code: Bool = false) -> some View {
        if AppStyle.current.usesBeautifulUI {
            BUIListRow(title, value: value)
        } else {
            LabeledContent(title) {
                Text(value).font(code ? Theme.Font.code : Theme.Font.body).lineLimit(1).truncationMode(.middle)
            }
        }
    }
}

/// The one quiet line about the hub over the Agents list, like 「Mac 上的 Persona 已登录」 (docs/operations/hub-update.md「In the App」):
/// Auto-update is on (once), a newer version when auto-update is off, an update under way, one that went back, or that the
/// hub or the app is too old. No dialog; a tap opens the hub page.
struct HubNoticeRow: View {
    @Environment(AppModel.self) private var model
    @State private var page = false

    var body: some View {
        if let notice = model.hubNotice {
            HStack(spacing: Theme.Space.s) {
                Group {
                    if case .updating = notice { ProgressView().controlSize(.mini) } else { ThemedIcon(symbol(notice)) }
                }
                .foregroundStyle(tint(notice))
                .scaledFrame(width: Theme.Size.iconS)
                Text(text(notice)).foregroundStyle(.secondary).lineLimit(2)
                Spacer(minLength: Theme.Space.s)
                actions(notice).buttonStyle(.borderless) // in a list row: each button takes only its own taps
            }
            .font(Theme.Font.secondary)
            .contentShape(.rect)
            .onTapGesture { page = true }
            .accessibilityElement(children: .contain) // or the row's id hides its buttons' (docs/lessons/ios.md)
            .accessibilityIdentifier("agents.hubNotice")
            .sheet(isPresented: $page) { NavigationStack { HubSettingsPage().pageToolbar { closeButton } } }
        }
    }

    private var closeButton: some ToolbarContent {
        SheetClose { page = false }
    }

    private func text(_ n: HubNotice) -> String {
        switch n {
        case .appTooOld: String(localized: "This app is too old for this hub. Update it in TestFlight")
        case .hubTooOld: String(localized: "The hub is out of date; some features won't work")
        case .updating(let what): String(localized: "Hub updating: \(what)")
        case .rolledBack(let why, _): why
        case .autoOn: String(localized: "The hub updates itself when idle")
        case .available(let v, _): String(localized: "Hub update available: \(v)")
        case .newImage(let v): String(localized: "New hub image: \(v)")
        }
    }

    private func symbol(_ n: HubNotice) -> String {
        switch n {
        case .appTooOld, .hubTooOld, .rolledBack: Theme.Icon.error
        default: Theme.Icon.hubUpdate
        }
    }

    private func tint(_ n: HubNotice) -> Color {
        switch n {
        case .appTooOld, .hubTooOld, .rolledBack: Theme.caution
        default: Theme.accent
        }
    }

    @ViewBuilder private func actions(_ n: HubNotice) -> some View {
        switch n {
        case .autoOn:
            Button(String(localized: "action.turnOff", defaultValue: "Turn Off")) { Task { await HubUpdateModel().setAuto(false) } }.lineLimit(1).accessibilityIdentifier("hubNotice.autoOff")
            Button("OK [Recordings Section de32e2]") { Task { await HubUpdateModel().noticeSeen() } }.lineLimit(1).accessibilityIdentifier("hubNotice.seen")
        case .available:
            Button("Update [Hub Update Views 3055a0]") { Task { await HubUpdateModel().update(now: false) } }.lineLimit(1).accessibilityIdentifier("hubNotice.update")
            dismiss(n)
        case .rolledBack, .hubTooOld, .newImage: // a Docker hub's new image: the page has the command to run
            dismiss(n)
        case .appTooOld, .updating:
            EmptyView()
        }
    }

    @ViewBuilder private func dismiss(_ n: HubNotice) -> some View {
        if let key = n.dismissKey {
            Button { model.dismissHubNotice(key) } label: { ThemedIcon(Theme.Icon.close) }
                .accessibilityLabel("Don't Show Again")
                .accessibilityIdentifier("hubNotice.dismiss")
        }
    }
}

/// Settings › Assistant › Skills: the current assistant's skills on its machine (GET /api/v1/skills), read only for now.
/// The route isn't one of the assistant's own (`APIClient.assistantRoute`), so the page names the assistant it opened for
/// (`currentAssistantSettings`): none for the default's.
@Observable final class SkillsModel {
    private(set) var skills: [AgentSkill] = []
    private(set) var machine: String?
    private(set) var loaded = false
    private(set) var error: String?
    @ObservationIgnored private let api: () -> APIClient?
    /// The client of the assistant the page opened for, kept from its first read.
    @ObservationIgnored private var scoped: APIClient?

    init(api: @escaping () -> APIClient? = { AppModel.shared.api }) { self.api = api }

    static var noHub: String { String(localized: "Not connected to the hub yet") }
    static var unreachable: String { String(localized: "Can't reach the hub") }
    static var machineSlow: String { String(localized: "The computer that runs the assistant didn't respond in time") }

    /// What the page says for a failed load: the hub's own reason when it gave one (409: no machine set for the
    /// assistant, 502: that machine offline), else why nothing came back. A bare 「读不到」 said none of it (#4274).
    /// Nil for a cancelled load (the page went away).
    static func failure(_ error: Error) -> String? {
        if error.isCancellation { return nil }
        // The hub answered, but the assistant's machine did not in time (its skills.list ran past the deadline).
        if let e = error as? APIError, e.status == 502, APIError.isTimeoutText(e.message) { return machineSlow }
        return error.shown ?? unreachable
    }

    func load() async {
        if scoped == nil { scoped = api()?.currentAssistantSettings() }
        guard let api = scoped else {
            error = Self.noHub
            loaded = true
            return
        }
        do {
            let r = try await api.skills()
            (skills, machine, error) = (r.skills, r.machine, nil)
        } catch {
            guard let shown = Self.failure(error) else { return }
            self.error = shown
        }
        loaded = true
    }
}

struct SkillsPage: View {
    @State private var model: SkillsModel

    init(model: SkillsModel = SkillsModel()) { _model = State(initialValue: model) }

    var body: some View {
        SettingsForm {
            if model.loaded && model.skills.isEmpty {
                Section {
                    EmptyStateView(symbol: Theme.Icon.skills, title: model.error == nil ? String(localized: "No Skills Yet") : String(localized: "Couldn't Load Skills"),
                                   message: model.error ?? String(localized: "Put skills in ~/.persona/skills/ on the computer that runs the assistant, one directory each (with a SKILL.md inside)."))
                }
            } else {
                Section {
                    ForEach(model.skills) { s in
                        VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                            HStack(spacing: Theme.Space.s) {
                                Text(s.name).font(Theme.Font.bodyStrong).lineLimit(1)
                                Spacer(minLength: Theme.Space.s)
                                Chip(text: s.source == "builtin" ? String(localized: "Built-in") : String(localized: "Mine"), look: s.source == "builtin" ? .outline : .neutral)
                            }
                            if let d = s.description, !d.isEmpty {
                                Text(d).font(Theme.Font.secondary).foregroundStyle(.secondary).lineLimit(3)
                            }
                        }
                    }
                } footer: {
                    Text(model.machine.map { String(localized: "Stored in ~/.persona/skills/ on \($0), one directory each (with a SKILL.md inside). Updating personad leaves them alone; changes take effect from the next new chat.") }
                         ?? String(localized: "Stored in ~/.persona/skills/ on the computer that runs the assistant, one directory each (with a SKILL.md inside). Updating personad leaves them alone; changes take effect from the next new chat."))
                }
            }
        }
        .themedPage()
        .detailTitle("Skills")
        .task { await model.load() }
        .refreshable { await model.load() }
    }
}
