import BeautifulUI
import SwiftUI

/// Surface treatment for circular chrome icon controls across shell bars, Duo split headers,
/// conversation capsule top bars, compact floating chrome, and sidebar/search chrome.
nonisolated enum ChromeCircleStyle: Equatable, Sendable {
    /// Interactive floating glass circle (or BeautifulUI raised circle via `.chromeSurface(in: Circle())`).
    case glass
    /// Soft filled chip circle (`Theme.Fill.chip`), used inside floating capsule top bars.
    case chip
    /// Soft tinted circle (`tint.opacity(0.20)`), used for workspace shortcuts in compact floating chrome.
    case tinted
    /// Transparent borderless circle inside an enclosing glass capsule.
    case bare
    /// Composer-matched floating circle (`ComposerSurface`), used beside search and composer inputs.
    case composer

    /// Whether this surface routes through `.chromeSurface(in: Circle())` so BeautifulUI and Liquid Glass stay aligned.
    var usesChromeSurface: Bool {
        self == .glass
    }
}

/// Pure geometry and Dynamic Type bounds for a circular chrome icon control.
nonisolated struct ChromeCircleGeometry: Equatable, Sendable {
    var diameter: CGFloat
    /// Drawn diameter when smaller than the 44 pt HIG tap target (e.g., Duo's 38 pt glass circle).
    var tapTargetDrawn: CGFloat? = nil
    /// Uses fixed `.frame` instead of `.scaledFrame` when matching an already-scaled sibling height.
    var fixedFrame: Bool = false
    var maxTypeSize: DynamicTypeSize = .xxLarge

    /// Effective hit-target diameter guaranteed by HIG (`>= Theme.Size.tapTarget` when `tapTargetDrawn` is set).
    var effectiveTapTarget: CGFloat {
        if tapTargetDrawn != nil {
            return max(diameter, Theme.Size.tapTarget)
        }
        return diameter
    }
}

/// Sizing, typography, and Dynamic Type bounds for `ChromeCircleLabel`.
struct ChromeCircleMetrics {
    var geometry: ChromeCircleGeometry
    var font: Font
    var fontWeight: Font.Weight? = nil

    var diameter: CGFloat { geometry.diameter }
    var tapTargetDrawn: CGFloat? { geometry.tapTargetDrawn }
    var fixedFrame: Bool { geometry.fixedFrame }
    var maxTypeSize: DynamicTypeSize { geometry.maxTypeSize }

    /// Standard 44 pt floating shell glass control (`ShellCircleButton` / `ShellCircleLabel`).
    static let shell = ChromeCircleMetrics(
        geometry: ChromeCircleGeometry(diameter: Theme.Size.tapTarget, maxTypeSize: .xxxLarge),
        font: Theme.Font.heading,
        fontWeight: .medium
    )

    /// Standard 44 pt floating top-bar / sidebar header glass control (`AssistantTopBar.circle`, full-search close).
    static let topBar = ChromeCircleMetrics(
        geometry: ChromeCircleGeometry(diameter: Theme.Size.tapTarget, maxTypeSize: .xxLarge),
        font: Theme.Font.heading
    )

    /// 48 pt standalone floating circular glass control matching `ConversationCapsuleTopBar`'s height.
    static let conversationTopBar = ChromeCircleMetrics(
        geometry: ChromeCircleGeometry(diameter: Theme.Size.avatarXL, maxTypeSize: .xxLarge),
        font: Theme.Font.heading
    )

    /// Compact 38 pt Duo split glass circle inside a 44 pt HIG tap target (`DuoGlassCircleButton` / `DuoGlassCircleLabel`).
    static let duo = ChromeCircleMetrics(
        geometry: ChromeCircleGeometry(
            diameter: Theme.Size.wellXL,
            tapTargetDrawn: Theme.Size.wellXL,
            maxTypeSize: .xxLarge
        ),
        font: Theme.Font.secondaryStrong
    )

    /// Compact chip circle nested inside `ConversationCapsuleTopBar`.
    static func capsuleChip(
        size: CGFloat = Theme.Size.well,
        font: Font = Theme.Font.secondaryMedium
    ) -> ChromeCircleMetrics {
        ChromeCircleMetrics(
            geometry: ChromeCircleGeometry(diameter: size, maxTypeSize: .xxLarge),
            font: font
        )
    }

    /// Airy borderless circle inside `CompactFloatingTopCapsule`.
    static func compactFloating(font: Font = Theme.Font.secondaryMedium) -> ChromeCircleMetrics {
        ChromeCircleMetrics(
            geometry: ChromeCircleGeometry(diameter: Theme.Size.wellM, maxTypeSize: .xxLarge),
            font: font
        )
    }

    /// Soft-tinted workspace shortcut circle inside `CompactFloatingTopCapsule`.
    static let compactFloatingTinted = ChromeCircleMetrics(
        geometry: ChromeCircleGeometry(diameter: Theme.Size.wellM, maxTypeSize: .xxLarge),
        font: Theme.Font.secondaryStrong
    )

    /// Compact 36 pt circle inside `CompactFloatingBottomCluster`.
    static let compactBottom = ChromeCircleMetrics(
        geometry: ChromeCircleGeometry(diameter: Theme.Size.wellL, maxTypeSize: .xxLarge),
        font: Theme.Font.secondaryMedium
    )

    /// 44 pt standalone floating circular action control in `CompactFloatingBottomCluster`.
    static func compactFloatingAction(font: Font) -> ChromeCircleMetrics {
        ChromeCircleMetrics(
            geometry: ChromeCircleGeometry(diameter: Theme.Size.tapTarget, maxTypeSize: .xxLarge),
            font: font
        )
    }

    /// 40 pt circular glass control in `AssistantSidebar`.
    static let sidebarAvatar = ChromeCircleMetrics(
        geometry: ChromeCircleGeometry(diameter: Theme.Size.avatarL, maxTypeSize: .xxLarge),
        font: Theme.Font.heading
    )

    /// Fixed-diameter circle matching a sibling field height (e.g., `MoreTab` search close button).
    static func fixed(diameter: CGFloat, font: Font = Theme.Font.heading) -> ChromeCircleMetrics {
        ChromeCircleMetrics(
            geometry: ChromeCircleGeometry(diameter: diameter, fixedFrame: true, maxTypeSize: .xxxLarge),
            font: font
        )
    }
}

/// Unified circular icon label primitive for `Button` and `Menu` controls across floating chrome surfaces.
struct ChromeCircleLabel: View {
    let symbol: String
    var tint: Color? = nil
    var style: ChromeCircleStyle = .glass
    var metrics: ChromeCircleMetrics = .shell
    @Environment(\.buiTheme) private var theme

    private var foreground: Color {
        if let tint { return tint }
        if style == .glass && AppStyle.current.usesBeautifulUI {
            return theme.colors.ink
        }
        return Color.primary
    }

    var body: some View {
        let icon = ThemedIcon(symbol)
            .font(metrics.font)
            .fontWeight(metrics.fontWeight)
            .dynamicTypeSize(...metrics.maxTypeSize)
            .foregroundStyle(foreground)
        let sized = sizedView(icon)
        let surfaced = styledSurface(sized)
        if let drawn = metrics.tapTargetDrawn {
            surfaced
                .tapTargetFrame(drawn: drawn)
                .contentShape(.circle)
        } else {
            surfaced
                .contentShape(.circle)
        }
    }

    @ViewBuilder
    private func sizedView<V: View>(_ content: V) -> some View {
        if metrics.fixedFrame {
            content.frame(width: metrics.diameter, height: metrics.diameter)
        } else {
            content.scaledFrame(width: metrics.diameter, height: metrics.diameter)
        }
    }

    @ViewBuilder
    private func styledSurface<V: View>(_ content: V) -> some View {
        switch style {
        case .glass:
            content.contentShape(.circle).chromeSurface(in: Circle())
        case .chip:
            content.background(Theme.Fill.chip, in: .circle)
        case .tinted:
            content.background((tint ?? Theme.accent).opacity(0.20), in: .circle)
        case .bare:
            content
        case .composer:
            content.modifier(ComposerSurface())
        }
    }
}

extension View {
    /// Applies shared plain button styling, disabled dimming, and accessibility metadata to a circular chrome button.
    func chromeCircleControl(label: String, id: String? = nil, disabled: Bool = false) -> some View {
        buttonStyle(.plain)
            .disabled(disabled)
            .opacity(disabled ? 0.4 : 1)
            .accessibilityLabel(label)
            .accessibilityIdentifier(id ?? "")
    }
}
