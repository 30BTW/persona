import Foundation
import PersonaWire
import SwiftUI

/// Persistent preference for compact-screen floating corner capsules (folded iPhone Duo / compact iPhone).
/// Strictly gated to `horizontalSizeClass == .compact`; regular-width screens (unfolded Duo / iPad) are unaffected.
nonisolated enum CompactFloatingChromePrefs {
    static let enabledKey = "chat.compactFloatingChrome"
    /// Enabled by default on compact screens so chats open directly into the minimalist floating corner chrome
    /// while remaining one tap away from reverting in Settings › Appearance.
    static let enabledByDefault = true
}

/// Pure token-backed layout metrics for compact floating capsules and full-bleed scroll margins.
nonisolated enum CompactFloatingChromeMetrics {
    /// Clearance above the oldest message when scrolled to the very top of the transcript, keeping the first
    /// line readable below the top-left capsule while letting messages scroll edge-to-edge past it.
    static let topScrollRoom: CGFloat = Theme.Size.avatarXL

    /// Clearance below the newest message when scrolled to the bottom of the transcript in collapsed floating mode,
    /// so the latest reply rests cleanly above the bottom-right floating capsule and home indicator.
    static func bottomScrollClearance(safeBottom: CGFloat) -> CGFloat {
        max(0, safeBottom) + Theme.Size.tapTarget + Theme.Space.m
    }
}

/// Semantic tone for the compact top-left context ring indicator.
nonisolated enum CompactContextRingTone: Equatable, Sendable {
    case normal
    case warning
    case critical

    static let criticalUsed = 90

    static func resolve(usedPercent: Int) -> Self {
        if usedPercent >= criticalUsed { return .critical }
        if usedPercent >= ContextUsage.warnUsed { return .warning }
        return .normal
    }

    /// Clamped 0…1 sweep for the circular progress arc; any positive usage shows a visible minimal arc.
    static func progress(usedPercent: Int) -> Double {
        let clamped = min(100, max(0, usedPercent))
        guard clamped > 0 else { return 0 }
        return max(0.04, Double(clamped) / 100.0)
    }

    var strokeColor: Color {
        switch self {
        case .normal: Theme.accent
        case .warning: Theme.caution
        case .critical: Theme.danger
        }
    }

    var textColor: Color {
        switch self {
        case .normal: .primary
        case .warning: Theme.cautionText
        case .critical: Theme.danger
        }
    }
}

/// Snapshot of inputs governing whether compact floating chrome is eligible and whether the composer must stay expanded.
nonisolated struct CompactFloatingChromeInputs: Equatable, Sendable {
    var preferenceEnabled: Bool
    var isCompactWidth: Bool
    var isBackgroundActivity: Bool = false
    var isViewingSubagent: Bool = false
    var isInVoiceCall: Bool = false
    var isHostedSheet: Bool = false
    var isChatPane: Bool = true
    var isPickMode: Bool = false
    var isSideBars: Bool = false

    var isFocused: Bool = false
    var hasDraft: Bool = false
    var hasAttachments: Bool = false
    var isDictating: Bool = false
    var hasMentionMenu: Bool = false
    var hasBlockingFooterContent: Bool = false
    var attachPresented: Bool = false

    /// Compact floating chrome is strictly limited to compact single-screen chat sessions.
    var isEligible: Bool {
        preferenceEnabled
            && isCompactWidth
            && !isBackgroundActivity
            && !isViewingSubagent
            && !isInVoiceCall
            && !isHostedSheet
            && isChatPane
            && !isPickMode
            && !isSideBars
    }

    var canCollapse: Bool { isEligible && !mustStayExpanded }

    /// Any active composition, draft, attachment, dictation, mention menu, or critical card keeps the full composer open.
    var mustStayExpanded: Bool {
        isFocused
            || hasDraft
            || hasAttachments
            || isDictating
            || hasMentionMenu
            || hasBlockingFooterContent
            || attachPresented
    }
}

/// Pure, unit-testable state machine for compact floating chrome collapse/expand transitions and scroll anti-flicker.
nonisolated struct CompactFloatingChromeState: Equatable, Sendable {
    enum ComposerMode: Equatable, Sendable {
        case floatingPill
        case expanded
    }

    /// Cumulative user drag distance (pt) required to auto-collapse an empty expanded composer.
    static let collapseDragThreshold: CGFloat = 24
    /// Grace period (seconds) after an explicit expand tap so keyboard-animation scroll shifts never snap back.
    static let expandGraceInterval: TimeInterval = 0.35
    static let initial = CompactFloatingChromeState()

    var manuallyExpanded: Bool = false
    var dragAccumulated: CGFloat = 0
    var lastExpandedAt: Date = .distantPast

    func mode(for inputs: CompactFloatingChromeInputs) -> ComposerMode {
        !manuallyExpanded && inputs.canCollapse ? .floatingPill : .expanded
    }

    func isCollapsed(for inputs: CompactFloatingChromeInputs) -> Bool {
        mode(for: inputs) == .floatingPill
    }

    mutating func expandManually(now: Date = .now) {
        manuallyExpanded = true
        dragAccumulated = 0
        lastExpandedAt = now
    }

    mutating func collapseImmediately() {
        manuallyExpanded = false
        dragAccumulated = 0
    }

    mutating func beginDrag() {
        dragAccumulated = 0
    }

    mutating func endDrag() {
        dragAccumulated = 0
    }

    /// Records user-driven vertical scroll delta during an interactive drag.
    /// Returns `true` when the threshold is crossed and the composer transitions from expanded to collapsed.
    @discardableResult
    mutating func recordDrag(
        delta: CGFloat,
        userDragging: Bool,
        inputs: CompactFloatingChromeInputs,
        now: Date = .now
    ) -> Bool {
        guard userDragging, manuallyExpanded, inputs.canCollapse else { return false }
        guard now.timeIntervalSince(lastExpandedAt) >= Self.expandGraceInterval else { return false }
        dragAccumulated += abs(delta)
        if dragAccumulated >= Self.collapseDragThreshold {
            manuallyExpanded = false
            dragAccumulated = 0
            return true
        }
        return false
    }

    /// Called when keyboard focus ends or an empty draft finishes sending.
    /// Returns `true` when the composer collapses back to the floating pill.
    @discardableResult
    mutating func handleFocusOrDraftSettled(
        inputs: CompactFloatingChromeInputs,
        now: Date = .now
    ) -> Bool {
        guard manuallyExpanded, inputs.canCollapse else { return false }
        guard now.timeIntervalSince(lastExpandedAt) >= Self.expandGraceInterval else { return false }
        manuallyExpanded = false
        dragAccumulated = 0
        return true
    }

    /// Pure gating helper for top-left compact floating chrome in Persona `AssistantTopBar`.
    static func showsAssistantCompactFloatingTopBar(
        preferenceEnabled: Bool,
        isCompactWidth: Bool,
        sidebarIsColumn: Bool,
        hasConversationKey: Bool
    ) -> Bool {
        preferenceEnabled && isCompactWidth && !sidebarIsColumn && hasConversationKey
    }
}

#if os(iOS)
/// The display link retains its target until the first tick returns false.
@MainActor private func nextComposerFrame() async {
    await withCheckedContinuation { continuation in
        _ = FrameTicker { _ in
            continuation.resume()
            return false
        }
    }
}

/// Leave the first chat frame free to draw the transcript. An early tap bypasses the
/// warm-up delay. Once mounted, the editor never leaves this slot on a scroll collapse.
struct CompactFloatingFooter: ViewModifier {
    let isCollapsed: () -> Bool
    let usesZeroHeight: () -> Bool
    @State private var mounted = false

    func body(content: Content) -> some View {
        let collapsed = isCollapsed()
        if !mounted && collapsed {
            Color.clear.frame(height: .zero)
                .allowsHitTesting(false)
                .accessibilityHidden(true)
                .task {
                    await nextComposerFrame()
                    if !Task.isCancelled { mounted = true }
                }
        } else {
            // Keep the natural measurement through width changes. Bottom alignment lets
            // the shell appear in place before the next tick updates scroll clearance.
            let zeroHeight = usesZeroHeight()
            content
                .fixedSize(horizontal: false, vertical: zeroHeight)
                .frame(height: zeroHeight ? 0 : nil, alignment: .bottom)
                .opacity(collapsed ? 0 : 1)
                .allowsHitTesting(!collapsed)
                .accessibilityHidden(collapsed)
                .onAppear { mounted = true }
        }
    }
}

/// Observe the request here so submitting and consuming it do not rebuild the composer.
struct CompactFloatingFocus: ViewModifier {
    let controller: CompactFloatingController?
    let focus: () -> Void

    func body(content: Content) -> some View {
        let request = controller?.pendingFocusRequest
        content.task(id: request) {
            guard let controller, let request, await controller.focusAfterExpansion(request) else { return }
            focus()
        }
    }
}

/// Per-chat coordinator for compact floating chrome; cheap, side-effect-free `init()` (P3).
@MainActor @Observable final class CompactFloatingController {
    // A drag updates the accumulator on every scroll sample. Only publish mode changes.
    @ObservationIgnored var state: CompactFloatingChromeState = .initial {
        didSet {
            guard oldValue.manuallyExpanded != state.manuallyExpanded else { return }
            if state.manuallyExpanded {
                if pendingFocusRequest == nil { reservesFooterSpace = true }
            } else {
                reservesFooterSpace = false
                pendingFocusRequest = nil
                pendingAttachRequest = nil
                pendingDictationRequest = nil
            }
        }
    }
    // A Compose tap only swaps the visible controls in its first frame. Reflow the
    // viewport with the keyboard request, or immediately for attach and dictation.
    private(set) var reservesFooterSpace = false
    var manuallyExpanded: Bool { reservesFooterSpace || pendingFocusRequest != nil }
    var hasDraft = false
    var hasAttachments = false
    var isDictating = false
    var isAttachPresented = false
    private(set) var pendingFocusRequest: UUID? {
        didSet {
            if pendingFocusRequest == nil && state.manuallyExpanded { reservesFooterSpace = true }
        }
    }
    var pendingAttachRequest: UUID?
    var pendingDictationRequest: DictationRequest?

    init() {}

    func expandAndFocus(now: Date = .now) {
        pendingFocusRequest = UUID()
        state.expandManually(now: now)
        pendingAttachRequest = nil
        pendingDictationRequest = nil
    }

    func expandAndAttach(now: Date = .now) {
        state.expandManually(now: now)
        pendingFocusRequest = nil
        pendingDictationRequest = nil
        pendingAttachRequest = UUID()
    }

    func expandAndDictate(now: Date = .now) {
        state.expandManually(now: now)
        pendingFocusRequest = nil
        pendingAttachRequest = nil
        pendingDictationRequest = DictationRequest()
    }

    /// SwiftUI can start a task before committing the shell. Wait for the next display
    /// tick before asking UIKit for the keyboard. FrameTicker stops on the first tick.
    func focusAfterExpansion(_ id: UUID) async -> Bool {
        guard pendingFocusRequest == id else { return false }
        await nextComposerFrame()
        return !Task.isCancelled && takeFocus(id)
    }

    func takeFocus(_ id: UUID) -> Bool {
        guard pendingFocusRequest == id else { return false }
        pendingFocusRequest = nil
        return true
    }

    func takeAttach(_ id: UUID) -> Bool {
        guard pendingAttachRequest == id else { return false }
        pendingAttachRequest = nil
        return true
    }

    func takeDictation(_ request: DictationRequest) -> Bool {
        guard pendingDictationRequest == request else { return false }
        pendingDictationRequest = nil
        return true
    }

    func resetForConversationSwitch() {
        state.collapseImmediately()
        hasDraft = false
        hasAttachments = false
        isDictating = false
        isAttachPresented = false
        pendingFocusRequest = nil
        pendingAttachRequest = nil
        pendingDictationRequest = nil
    }
}

// MARK: - Top-Left Minimalist Floating Capsule

/// Compact top-left Liquid Glass capsule holding 3–4 circular icon controls.
/// Sized strictly to its intrinsic width so trailing empty space never intercepts touches or scrolling.
struct CompactFloatingTopCapsule<Content: View>: View {
    @ViewBuilder var content: () -> Content

    var body: some View {
        HStack(spacing: Theme.Space.sm) {
            content()
        }
        .padding(.horizontal, Theme.Space.sm)
        .padding(.vertical, Theme.Space.xs)
        .scaledFrame(minHeight: Theme.Size.tapTarget)
        .surface(interactive: false, in: .capsule)
        .overlay(Capsule().strokeBorder(Color.primary.opacity(0.10), lineWidth: Theme.Size.hairline))
        .accessibilityIdentifier("compact-floating-top-capsule")
    }
}

/// Minimalist circular icon label for `CompactFloatingTopCapsule` (no heavy inner disc so top-left and bottom-right
/// Liquid Glass capsules share one cohesive airy aesthetic).
struct CompactFloatingTopIconLabel: View {
    let symbol: String
    var tint: Color = .primary
    var font: Font = Theme.Font.secondaryMedium

    var body: some View {
        ChromeCircleLabel(symbol: symbol, tint: tint, style: .bare, metrics: .compactFloating(font: font))
    }
}

/// Compact red attention dot tucked neatly inside the top-left sidebar button when Agents or Inbox need the user;
/// delegates to `SidebarWaitingBadge(style: .dot)`.
struct CompactFloatingWaitingDot: View {
    var body: some View {
        SidebarWaitingBadge.dot()
    }
}

/// Circular context-usage ring button for the top-left floating capsule.
/// Draws a thin progress arc with centered monospaced used percentage (`35`, `57`), shifting amber/red near limit.
/// Falls back to a clean info/status button when context usage is unavailable.
struct CompactContextRingButton: View {
    let usage: ContextUsage?
    var connection: ConnectionStatus.Phase = .online
    var hubRestarting: Bool = false
    var isWorking: Bool = false
    var id: String = "compact-floating-context"
    let action: () -> Void

    var body: some View {
        Button {
            Haptics.tap()
            action()
        } label: {
            ZStack {
                if connection != .online {
                    ThemedIcon(Theme.Icon.offline)
                        .font(Theme.Font.captionStrong)
                        .foregroundStyle(Theme.caution)
                } else if let usage {
                    let tone = CompactContextRingTone.resolve(usedPercent: usage.used)
                    let progress = CompactContextRingTone.progress(usedPercent: usage.used)
                    Circle()
                        .stroke(Color.primary.opacity(0.16), lineWidth: Theme.Size.rule)
                        .padding(Theme.Space.xxs)
                    Circle()
                        .trim(from: 0, to: progress)
                        .stroke(tone.strokeColor, style: StrokeStyle(lineWidth: Theme.Size.rule, lineCap: .round))
                        .rotationEffect(.degrees(-90))
                        .padding(Theme.Space.xxs)
                    Text("\(usage.used)")
                        .font(Theme.Font.labelStrong)
                        .monospacedDigit()
                        .foregroundStyle(tone.textColor)
                        .lineLimit(1)
                        .minimumScaleFactor(0.7)
                        .padding(.horizontal, Theme.Space.xs)
                } else {
                    if isWorking {
                        Circle()
                            .stroke(StatusPalette.working.dot.opacity(0.55), lineWidth: Theme.Size.lineMedium)
                            .padding(Theme.Space.xxs)
                    }
                    ThemedIcon(Theme.Icon.info)
                        .font(Theme.Font.secondaryMedium)
                        .foregroundStyle(isWorking ? StatusPalette.working.text : Color.primary)
                }
            }
            .dynamicTypeSize(...DynamicTypeSize.xxLarge)
            .scaledFrame(width: Theme.Size.wellM, height: Theme.Size.wellM)
            .contentShape(.circle)
        }
        .buttonStyle(.plain)
        .accessibilityLabel(accessibilityText)
        .accessibilityIdentifier(id)
    }

    private var accessibilityText: String {
        if connection != .online {
            return ConnectionLabel.text(connection, hubRestarting: hubRestarting)
        }
        if let usage {
            return String(localized: "Context \(usage.used)% used, \(usage.left)% left [Compact Floating]")
        }
        return String(localized: "Session Info")
    }
}

/// Scoped reader for session context usage and working state inside the top-left capsule (P5).
struct CompactFloatingSessionContextRing: View {
    @Environment(AppModel.self) private var model
    let key: SessionKey?
    let connection: ConnectionStatus.Phase
    var id: String = "compact-floating-context"
    let action: () -> Void

    var body: some View {
        let session = key.flatMap { model.session($0) }
        CompactContextRingButton(
            usage: ContextUsage(session),
            connection: connection,
            hubRestarting: model.hubUpdate?.restarting == true,
            isWorking: session?.state == .working,
            id: id,
            action: action
        )
    }
}

/// Soft-tinted circular workspace shortcut button (e.g. Files on Agent chats) for the top-left capsule.
struct CompactFloatingTintedCircleButton: View {
    let symbol: String
    let label: String
    var id: String
    var tint: Color = Theme.accent
    let action: () -> Void

    var body: some View {
        Button {
            Haptics.tap()
            action()
        } label: {
            ChromeCircleLabel(symbol: symbol, tint: tint, style: .tinted, metrics: .compactFloatingTinted)
        }
        .chromeCircleControl(label: label, id: id)
    }
}

// MARK: - Bottom-Right Minimalist Floating Action Capsule + Independent Scroll-to-Bottom Button

/// Compact bottom-right floating action capsule + optional working Stop button + independent circular ↓ button.
/// Placed in `.overlay(alignment: .bottomTrailing)` with intrinsic width so the leading side stays 100% pass-through.
struct CompactFloatingBottomCluster: View {
    let isWorking: Bool
    let canInterrupt: Bool
    let showTerminal: Bool
    let queuedCount: Int
    let showScrollToBottom: Bool
    let onStop: () -> Void
    let onAttach: () -> Void
    let onTerminal: () -> Void
    let onDictate: () -> Void
    let onExpand: () -> Void
    let onScrollToBottom: () -> Void

    var body: some View {
        HStack(alignment: .center, spacing: Theme.Space.s) {
            if isWorking && canInterrupt {
                Button(action: onStop) {
                    ChromeCircleLabel(
                        symbol: Theme.Icon.interrupt,
                        tint: Theme.danger,
                        style: .glass,
                        metrics: .compactFloatingAction(font: Theme.Font.captionStrong)
                    )
                }
                .chromeCircleControl(label: String(localized: "Stop [Compact Floating]"), id: "compact-floating-stop")
                .overlay(Circle().strokeBorder(Theme.danger.opacity(0.28), lineWidth: Theme.Size.hairline))
                .transition(.scale.combined(with: .opacity))
            }

            HStack(spacing: Theme.Space.xs) {
                capsuleButton(
                    symbol: Theme.Icon.add,
                    label: String(localized: "Attach [Compact Floating]"),
                    id: "compact-floating-attach",
                    action: onAttach
                )
                if showTerminal {
                    capsuleButton(
                        symbol: Theme.Icon.terminal,
                        label: String(localized: "Terminal"),
                        id: "compact-floating-terminal",
                        action: onTerminal
                    )
                }
                capsuleButton(
                    symbol: Theme.Icon.dictate,
                    label: String(localized: "Dictate [Compact Floating]"),
                    id: "compact-floating-dictate",
                    action: onDictate
                )
                composeButton
            }
            .padding(.horizontal, Theme.Space.sm)
            .padding(.vertical, Theme.Space.xs)
            .scaledFrame(minHeight: Theme.Size.tapTarget)
            .surface(interactive: false, in: .capsule)
            .overlay(Capsule().strokeBorder(Color.primary.opacity(0.10), lineWidth: Theme.Size.hairline))
            .accessibilityIdentifier("compact-floating-composer-capsule")

            if showScrollToBottom {
                Button(action: onScrollToBottom) {
                    ChromeCircleLabel(
                        symbol: Theme.Icon.down,
                        style: .glass,
                        metrics: .compactFloatingAction(font: Theme.Font.bodyStrong)
                    )
                }
                .chromeCircleControl(label: String(localized: "Jump to Latest"), id: "compact-floating-scroll-bottom")
                .overlay(Circle().strokeBorder(Color.primary.opacity(0.10), lineWidth: Theme.Size.hairline))
                .overlay { JumpArrowTouch(action: onScrollToBottom) }
                .transition(.scale.combined(with: .opacity))
            }
        }
        .animation(Theme.Motion.state, value: showScrollToBottom)
        .animation(Theme.Motion.state, value: isWorking && canInterrupt)
    }

    private func capsuleButton(symbol: String, label: String, id: String, action: @escaping () -> Void) -> some View {
        Button {
            Haptics.tap()
            action()
        } label: {
            ChromeCircleLabel(symbol: symbol, style: .bare, metrics: .compactBottom)
        }
        .chromeCircleControl(label: label, id: id)
    }

    private var composeButton: some View {
        Button(action: onExpand) {
            ZStack(alignment: .topTrailing) {
                ThemedIcon(Theme.Icon.conversation)
                    .font(Theme.Font.secondaryMedium)
                    .foregroundStyle(isWorking ? Theme.accent : Color.primary)
                    .dynamicTypeSize(...DynamicTypeSize.xxLarge)
                    .scaledFrame(width: Theme.Size.wellL, height: Theme.Size.wellL)
                    .background(isWorking ? Theme.accentTint : Color.clear, in: .circle)
                    .contentShape(.circle)
                if queuedCount > 0 {
                    Text("\(queuedCount)")
                        .font(Theme.Font.labelHeavy)
                        .foregroundStyle(Theme.onSolid)
                        .padding(.horizontal, Theme.Space.xs)
                        .scaledFrame(minWidth: Theme.Size.markM, minHeight: Theme.Size.markM)
                        .background(Theme.accent, in: .capsule)
                        .allowsHitTesting(false)
                }
            }
        }
        .buttonStyle(.plain)
        .accessibilityLabel(
            isWorking
                ? String(localized: "Interject or Message [Compact Floating]")
                : String(localized: "Write Message [Compact Floating]")
        )
        .accessibilityIdentifier("compact-floating-compose")
    }
}

/// Scoped background observer that keeps `CompactFloatingController` synchronized with draft & attachment presence
/// without subscribing outer `ChatView.body` to per-keystroke edits (P5).
struct CompactFloatingDraftObserver: View {
    @Environment(AppModel.self) private var model
    let key: SessionKey
    let controller: CompactFloatingController
    let onDraftOrAttachmentSettled: () -> Void

    var body: some View {
        let draftEmpty = model.draftState(key).isEmpty
        let held = model.composerAttachments(key)
        let hasAttachments = !held.images.isEmpty
            || !held.files.items.isEmpty
            || !held.videos.items.isEmpty
            || !(model.composerContexts[key]?.isEmpty ?? true)
            || !(model.composerComments[key]?.isEmpty ?? true)
        Color.clear
            .onChange(of: !draftEmpty, initial: true) { _, hasDraft in
                if controller.hasDraft != hasDraft {
                    controller.hasDraft = hasDraft
                    if !hasDraft { onDraftOrAttachmentSettled() }
                }
            }
            .onChange(of: hasAttachments, initial: true) { _, attached in
                if controller.hasAttachments != attached {
                    controller.hasAttachments = attached
                    if !attached { onDraftOrAttachmentSettled() }
                }
            }
    }
}
#endif
