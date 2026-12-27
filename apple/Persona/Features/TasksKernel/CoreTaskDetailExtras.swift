#if os(iOS)
import ImageIO
import PersonaWire
import SwiftUI
import TasksKernel
import UIKit

/// Pure parsed handoff record matching the Hub's `TodoContextHandoff` wire contract
/// (`server/internal/assistantwire/todo_handoff.go:94-121`, P0-6 #2).
nonisolated struct CoreTaskHandoffItem: Identifiable, Hashable, Sendable {
    enum DeliveryStatus: String, Hashable, Sendable {
        case pending, accepted, rejected, unknown

        init(raw: String?) {
            self = raw.flatMap(Self.init(rawValue:)) ?? .unknown
        }

        var isBlocking: Bool { self == .pending || self == .rejected || self == .unknown }
    }

    let id: String
    let summary: String
    let deliveryStatus: DeliveryStatus
    let deliveryError: String?
    let sourceAgent: String?
    let targetAgent: String?
    let sourceLauncher: String?
    let targetLauncher: String?
    let strategy: String?

    var routeLabel: String? {
        let source = nonEmpty(sourceAgent) ?? nonEmpty(sourceLauncher)
        let target = nonEmpty(targetAgent) ?? nonEmpty(targetLauncher)
        switch (source, target) {
        case (let s?, let t?): return "\(s) → \(t)"
        case (let s?, nil): return s
        case (nil, let t?): return t
        case (nil, nil): return nil
        }
    }

    var blocking: Bool { deliveryStatus.isBlocking }

    private func nonEmpty(_ value: String?) -> String? {
        guard let trimmed = value?.trimmingCharacters(in: .whitespacesAndNewlines), !trimmed.isEmpty else { return nil }
        return trimmed
    }

    static func parse(_ raw: [JSONValue]) -> [CoreTaskHandoffItem] {
        raw.enumerated().compactMap { idx, value -> CoreTaskHandoffItem? in
            guard case .object(let obj) = value else { return nil }
            let id = obj["id"]?.string.flatMap { $0.isEmpty ? nil : $0 } ?? "handoff-\(idx)"
            let summary = (obj["summary"]?.string ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
            let deliveryStatus = DeliveryStatus(raw: obj["delivery_status"]?.string)
            let deliveryError = obj["delivery_error"]?.string.flatMap { $0.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty ? nil : $0 }
            let sourceAgent = obj["source_agent"]?.string.flatMap { $0.isEmpty ? nil : $0 }
            let targetAgent = obj["target_agent"]?.string.flatMap { $0.isEmpty ? nil : $0 }
            let sourceLauncher = obj["source_launcher"]?.string.flatMap { $0.isEmpty ? nil : $0 }
            let targetLauncher = obj["target_launcher"]?.string.flatMap { $0.isEmpty ? nil : $0 }
            let strategy = obj["strategy"]?.string.flatMap { $0.isEmpty ? nil : $0 }
            // Never drop pending handoffs that do not have a summary yet: require at least a real id, status, route,
            // summary, or delivery error from the TodoContextHandoff object.
            let hasSignal = obj["id"]?.string != nil || obj["delivery_status"]?.string != nil
                || !summary.isEmpty || deliveryError != nil || sourceAgent != nil || targetAgent != nil
                || sourceLauncher != nil || targetLauncher != nil
            guard hasSignal else { return nil }
            return CoreTaskHandoffItem(
                id: id,
                summary: summary,
                deliveryStatus: deliveryStatus,
                deliveryError: deliveryError,
                sourceAgent: sourceAgent,
                targetAgent: targetAgent,
                sourceLauncher: sourceLauncher,
                targetLauncher: targetLauncher,
                strategy: strategy
            )
        }
    }
}

/// Renders `CoreTaskDetail.Row.Context.startError` with a 1-tap Retry action (aligned with Web `TaskDetailView`).
struct CoreTaskStartErrorSection: View {
    let errorText: String
    let canRetry: Bool
    let onRetry: () -> Void

    var body: some View {
        Section {
            VStack(alignment: .leading, spacing: Theme.Space.s) {
                Label(String(localized: "Couldn't Start Task"), systemImage: Theme.Icon.error)
                    .font(Theme.Font.heading)
                    .foregroundStyle(Theme.danger)
                Text(errorText)
                    .font(Theme.Font.secondary)
                    .foregroundStyle(.primary)
                    .fixedSize(horizontal: false, vertical: true)
                if canRetry {
                    Button(action: onRetry) {
                        Label(String(localized: "Retry Start"), systemImage: Theme.Icon.retry)
                            .font(Theme.Font.secondaryStrong)
                    }
                    .themedButton()
                    .accessibilityIdentifier("tasksKernel.core.detail.retryStart")
                }
            }
            .padding(.vertical, Theme.Space.xs)
            .themedRow()
        }
    }
}

/// Renders `CoreTaskDetail.rounds` (execution & review rounds history, aligned with Web `TaskDetailView`).
struct CoreTaskRoundsSection: View {
    let rounds: [TodoRound]
    @State private var expanded = false

    private static let initialLimit = 3

    var body: some View {
        if !rounds.isEmpty {
            let visible = expanded ? rounds : Array(rounds.suffix(Self.initialLimit))
            Section {
                ForEach(Array(visible.enumerated()), id: \.element.id) { idx, round in
                    VStack(alignment: .leading, spacing: Theme.Space.xs) {
                        HStack(spacing: Theme.Space.s) {
                            Chip(text: Self.kindTitle(round.kind, index: idx + 1), look: .neutral, compact: true)
                            Spacer(minLength: Theme.Space.xs)
                            if !round.at.isEmpty {
                                Text(round.at)
                                    .font(Theme.Font.caption)
                                    .foregroundStyle(.tertiary)
                                    .lineLimit(1)
                            }
                        }
                        if let headerText = round.header?.text, !headerText.isEmpty {
                            Text(headerText)
                                .font(Theme.Font.secondaryStrong)
                                .foregroundStyle(.primary)
                                .fixedSize(horizontal: false, vertical: true)
                        }
                        ForEach(round.entries.prefix(4), id: \.id) { entry in
                            if let line = Self.entryLine(entry), !line.isEmpty {
                                HStack(alignment: .top, spacing: Theme.Space.xs) {
                                    Text("·")
                                        .font(Theme.Font.secondaryStrong)
                                        .foregroundStyle(.tertiary)
                                    Text(line)
                                        .font(Theme.Font.secondary)
                                        .foregroundStyle(.secondary)
                                        .fixedSize(horizontal: false, vertical: true)
                                }
                            }
                        }
                    }
                    .padding(.vertical, Theme.Space.xxs)
                    .themedRow()
                }
                if rounds.count > Self.initialLimit {
                    Button {
                        withAnimation(Theme.Motion.standard) { expanded.toggle() }
                    } label: {
                        DisclosureLabel(kind: .all(rounds.count), open: expanded)
                    }
                    .themedRow()
                }
            } header: {
                HStack(spacing: Theme.Space.sm) {
                    Text(String(localized: "Rounds"))
                    Text("\(rounds.count)")
                        .foregroundStyle(.tertiary)
                        .monospacedDigit()
                }
            }
            .accessibilityIdentifier("tasksKernel.core.detail.rounds")
        }
    }

    nonisolated static func kindTitle(_ kind: String, index: Int) -> String {
        switch kind {
        case "start": String(localized: "Start")
        case "review": String(localized: "Review")
        case "rework": String(localized: "Rework")
        case "followup", "follow_up": String(localized: "Follow-up")
        case "background": String(localized: "Background")
        default: kind.isEmpty ? String(localized: "Round \(index)") : kind.replacingOccurrences(of: "_", with: " ").capitalized
        }
    }

    nonisolated static func entryLine(_ entry: TodoTimelineEntry) -> String? {
        if let text = entry.text, !text.isEmpty { return text }
        if let choice = entry.choice, !choice.isEmpty {
            if let q = entry.question, !q.isEmpty { return "\(q) → \(choice)" }
            return choice
        }
        if let reason = entry.reason, !reason.isEmpty { return reason }
        return nil
    }
}

/// Renders `CoreTaskDetail.handoffs` (`TodoContextHandoff` records, aligned with Web `TaskDetailView`).
struct CoreTaskHandoffsSection: View {
    let items: [CoreTaskHandoffItem]

    var body: some View {
        if !items.isEmpty {
            Section(String(localized: "Handoffs")) {
                ForEach(items) { item in
                    VStack(alignment: .leading, spacing: Theme.Space.xs) {
                        HStack(spacing: Theme.Space.s) {
                            ThemedIcon(statusIcon(item.deliveryStatus))
                                .foregroundStyle(statusTint(item.deliveryStatus))
                            Text(item.routeLabel ?? String(localized: "Context Handoff"))
                                .font(Theme.Font.bodyStrong)
                                .foregroundStyle(.primary)
                                .lineLimit(1)
                            Spacer(minLength: Theme.Space.xs)
                            Chip(
                                text: statusLabel(item.deliveryStatus),
                                look: statusChipLook(item.deliveryStatus),
                                compact: true
                            )
                        }
                        if !item.summary.isEmpty {
                            Text(item.summary)
                                .font(Theme.Font.secondary)
                                .foregroundStyle(.secondary)
                                .fixedSize(horizontal: false, vertical: true)
                        } else if item.deliveryStatus == .pending {
                            Text(String(localized: "Waiting for target agent to accept handoff…"))
                                .font(Theme.Font.secondary)
                                .foregroundStyle(.secondary)
                        }
                        if let error = item.deliveryError, !error.isEmpty {
                            Label(error, systemImage: Theme.Icon.error)
                                .font(Theme.Font.caption)
                                .foregroundStyle(Theme.danger)
                                .fixedSize(horizontal: false, vertical: true)
                        }
                    }
                    .padding(.vertical, Theme.Space.xxs)
                    .themedRow()
                }
            }
            .accessibilityIdentifier("tasksKernel.core.detail.handoffs")
        }
    }

    private func statusLabel(_ status: CoreTaskHandoffItem.DeliveryStatus) -> String {
        switch status {
        case .pending: String(localized: "Pending [Handoff]")
        case .accepted: String(localized: "Accepted [Handoff]")
        case .rejected: String(localized: "Rejected [Handoff]")
        case .unknown: String(localized: "Unknown [Handoff]")
        }
    }

    private func statusIcon(_ status: CoreTaskHandoffItem.DeliveryStatus) -> String {
        switch status {
        case .pending: Theme.Icon.waitsForYou
        case .accepted: Theme.Icon.done
        case .rejected: Theme.Icon.error
        case .unknown: Theme.Icon.handToAI
        }
    }

    private func statusTint(_ status: CoreTaskHandoffItem.DeliveryStatus) -> Color {
        switch status {
        case .pending: Theme.needsYou
        case .accepted: Theme.positive
        case .rejected: Theme.danger
        case .unknown: Theme.accent
        }
    }

    private func statusChipLook(_ status: CoreTaskHandoffItem.DeliveryStatus) -> Chip.Look {
        switch status {
        case .pending: .tone(StatusPalette.needsYou)
        case .accepted: .tint(Theme.positive)
        case .rejected: .tint(Theme.danger)
        case .unknown: .neutral
        }
    }
}

/// Renders `CoreTaskDetail.Row.images` thumbnails fetched privately through `CoreTasksClient.image(_:in:)`.
struct CoreTaskImagesSection: View {
    let address: TaskAddress
    let images: [CoreTaskDetail.Image]
    @Environment(AppModel.self) private var model
    @State private var loaded: [String: UIImage] = [:]
    @State private var previewing: UIImage?

    var body: some View {
        if !images.isEmpty {
            Section(String(localized: "Attachments")) {
                ScrollView(.horizontal, showsIndicators: false) {
                    HStack(spacing: Theme.Space.s) {
                        ForEach(images) { img in
                            thumbnailButton(img)
                        }
                    }
                    .padding(.vertical, Theme.Space.xs)
                }
                .themedRow()
            }
            .task(id: "\(address.id.rawValue)|\(images.map(\.id).joined(separator: ","))") {
                await loadThumbnails()
            }
            .sheet(isPresented: Binding(get: { previewing != nil }, set: { if !$0 { previewing = nil } })) {
                if let ui = previewing {
                    NavigationStack {
                        Image(uiImage: ui)
                            .resizable()
                            .scaledToFit()
                            .padding()
                            .navigationTitle(String(localized: "Attachment"))
                            .navigationBarTitleDisplayMode(.inline)
                            .toolbar {
                                SheetClose { previewing = nil }
                            }
                    }
                }
            }
            .accessibilityIdentifier("tasksKernel.core.detail.images")
        }
    }

    private func thumbnailButton(_ img: CoreTaskDetail.Image) -> some View {
        Button {
            if let ui = loaded[img.id] { previewing = ui }
        } label: {
            Group {
                if let ui = loaded[img.id] {
                    Image(uiImage: ui)
                        .resizable()
                        .scaledToFill()
                } else {
                    ZStack {
                        Theme.Fill.well
                        ProgressView().controlSize(.small)
                    }
                }
            }
            .frame(width: Theme.Size.box76, height: Theme.Size.box76)
            .clipShape(RoundedRectangle(cornerRadius: Theme.Radius.control, style: .continuous))
            .overlay(
                RoundedRectangle(cornerRadius: Theme.Radius.control, style: .continuous)
                    .strokeBorder(Theme.cardStroke, lineWidth: Theme.Size.hairline)
            )
        }
        .buttonStyle(.plain)
        .accessibilityLabel(img.name ?? String(localized: "Attachment"))
    }

    private func loadThumbnails() async {
        guard let api = model.api else { return }
        let client = CoreTasksClient(transport: TasksKernelTransportAdapter.make(api: api))
        for img in images where loaded[img.id] == nil {
            guard !Task.isCancelled else { return }
            if let data = try? await client.image(img.id, in: address),
               let ui = await Self.decodeDownsampled(data, maxPixel: 1600) {
                loaded[img.id] = ui
            }
        }
    }

    private nonisolated static func decodeDownsampled(_ data: Data, maxPixel: Int) async -> UIImage? {
        await Task.detached(priority: .userInitiated) {
            guard let source = CGImageSourceCreateWithData(data as CFData, nil) else { return nil }
            let options: [CFString: Any] = [
                kCGImageSourceCreateThumbnailFromImageAlways: true,
                kCGImageSourceShouldCacheImmediately: true,
                kCGImageSourceCreateThumbnailWithTransform: true,
                kCGImageSourceThumbnailMaxPixelSize: maxPixel,
            ]
            guard let cg = CGImageSourceCreateThumbnailAtIndex(source, 0, options as CFDictionary)
                    ?? CGImageSourceCreateImageAtIndex(source, 0, nil) else { return nil }
            return UIImage(cgImage: cg)
        }.value
    }
}

/// Sheet to link an existing live Agent session to a Core Task (`PUT /api/v1/tasks/{id}/agents/{machine}/{session}`).
struct CoreTaskLinkAgentSheet: View {
    let address: TaskAddress
    let existingSessionIDs: Set<String>
    let onLinked: () -> Void

    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    @State private var query = ""
    @State private var savingID: String?
    @State private var error: String?

    private var candidates: [Session] {
        let q = query.trimmingCharacters(in: .whitespacesAndNewlines)
        return model.sessionsNow.filter { s in
            guard !s.assistant, !existingSessionIDs.contains(s.sessionID) else { return false }
            if q.isEmpty { return true }
            return s.displayTitle.localizedCaseInsensitiveContains(q)
                || s.machineID.localizedCaseInsensitiveContains(q)
        }
    }

    var body: some View {
        NavigationStack {
            List {
                if let error {
                    Section {
                        Label(error, systemImage: Theme.Icon.error)
                            .font(Theme.Font.caption)
                            .foregroundStyle(Theme.danger)
                    }
                }
                if candidates.isEmpty {
                    Section {
                        Text(String(localized: "No available Agent sessions to link."))
                            .font(Theme.Font.secondary)
                            .foregroundStyle(.secondary)
                    }
                } else {
                    Section(String(localized: "Available Agents")) {
                        ForEach(candidates) { s in
                            Button {
                                Task { await link(s) }
                            } label: {
                                HStack(spacing: Theme.Space.s) {
                                    Circle()
                                        .fill(s.countedState.tone.dot)
                                        .frame(width: Theme.Size.dot, height: Theme.Size.dot)
                                    VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                                        Text(s.displayTitle)
                                            .font(Theme.Font.body)
                                            .foregroundStyle(.primary)
                                            .lineLimit(1)
                                        Text("\(s.countedState.label) · \(model.machine(s.machineRef)?.title ?? s.machineID)")
                                            .font(Theme.Font.caption)
                                            .foregroundStyle(.secondary)
                                            .lineLimit(1)
                                    }
                                    Spacer(minLength: Theme.Space.xs)
                                    if savingID == s.sessionID {
                                        ProgressView().controlSize(.small)
                                    }
                                }
                                .contentShape(.rect)
                            }
                            .buttonStyle(.plain)
                            .disabled(savingID != nil)
                        }
                    }
                }
            }
            .searchable(text: $query, prompt: Text(String(localized: "Search Agents")))
            .navigationTitle(String(localized: "Link Existing Agent"))
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                SheetClose { dismiss() }
            }
        }
        .accessibilityIdentifier("tasksKernel.core.linkAgentSheet")
    }

    private func link(_ s: Session) async {
        guard savingID == nil, let api = model.api?.manager(address.manager.rawValue) else { return }
        savingID = s.sessionID
        error = nil
        defer { savingID = nil }
        do {
            try await api.linkTodoAgent(todoID: address.id.rawValue, machineID: s.machineID, sessionID: s.sessionID)
            Haptics.success()
            model.toast = Toast(String(localized: "Linked Agent “\(s.displayTitle)”"), style: .success)
            onLinked()
            dismiss()
        } catch {
            Haptics.error()
            self.error = error.shown ?? error.localizedDescription
        }
    }
}
#endif
