import BeautifulUI
import SwiftUI

/// Surface treatment for `SearchCapsuleField`.
enum SearchCapsuleSurface: Equatable, Sendable {
    /// Standard chip capsule (`Theme.Fill.chip`, `Capsule`) that adapts to `BUISearchField` under BeautifulUI.
    case chip(height: CGFloat = Theme.Size.avatar)
    /// Elevated composer surface (`ComposerSurface`) used by full-screen search overlays.
    case composer(minHeight: CGFloat = Theme.Size.tapTarget)
    /// Chrome capsule (`chromeSurface(in: Capsule())`) used by tab search bars.
    case chrome(minHeight: CGFloat = Theme.Size.tapTarget)
    /// Unboxed input embedded inside a parent form row or pill container.
    case plain(adaptBeautifulUI: Bool = false)

    /// Whether this surface delegates to `BUISearchField` when BeautifulUI is active.
    nonisolated var usesBeautifulUIField: Bool {
        switch self {
        case .chip: return true
        case .composer, .chrome: return false
        case .plain(let adapt): return adapt
        }
    }
}

/// Clear button hit-target style inside `SearchCapsuleField`.
enum SearchCapsuleClearTarget: Equatable, Sendable {
    case compact
    case outset
    case tapTarget
}

/// Shared search capsule field across sidebars, Duo columns, full search, files, to-dos, saved places, and More.
///
/// Guarantees a localized accessibility label on the clear button (defaulting to `"Clear Search"`), consistent
/// `.submitLabel(.search)` and `.autocorrectionDisabled()`, and automatic `BUISearchField` adaptation under BeautifulUI.
struct SearchCapsuleField: View {
    let prompt: String
    @Binding var text: String
    var focused: FocusState<Bool>.Binding? = nil
    var surface: SearchCapsuleSurface = .chip()
    var spacing: CGFloat = Theme.Space.s
    var horizontalPadding: CGFloat = Theme.Space.m
    var font: Font? = nil
    var iconFont: Font? = nil
    var iconHiddenFromAccessibility: Bool = false
    var clearSymbol: String = Theme.Icon.clear
    var clearTint: SearchClearTint = .tertiary
    var clearTarget: SearchCapsuleClearTarget = .compact
    var clearLabel: String = String(localized: "Clear Search")
    var fieldID: String? = nil
    var clearID: String? = nil
    var autocapitalizationNever: Bool = false
    var plainTextFieldStyle: Bool = false
    var tapTargetInputHeight: Bool = false
    var onClear: (() -> Void)? = nil
    var onSubmit: (() -> Void)? = nil

    enum SearchClearTint: Equatable, Sendable {
        case secondary
        case tertiary
    }

    var body: some View {
        if surface.usesBeautifulUIField && AppStyle.current.usesBeautifulUI {
            beautifulField
        } else {
            standardField
        }
    }

    private var beautifulField: some View {
        let binding = Binding<String>(
            get: { text },
            set: { newValue in
                let cleared = !text.isEmpty && newValue.isEmpty
                text = newValue
                if cleared { onClear?() }
            }
        )
        return BUISearchField(prompt, text: binding, focused: focused, clearLabel: clearLabel)
            .autocorrectionDisabled()
            .modifier(OptionalAutocapModifier(never: autocapitalizationNever))
            .modifier(OptionalSubmitModifier(onSubmit: onSubmit))
            .modifier(OptionalAccessibilityIDModifier(id: fieldID))
    }

    private var standardField: some View {
        HStack(spacing: spacing) {
            searchIcon
            textField
            if !text.isEmpty {
                clearButton
            }
        }
        .modifier(SurfaceChromeModifier(surface: surface, horizontalPadding: horizontalPadding))
    }

    @ViewBuilder private var searchIcon: some View {
        let icon = ThemedIcon(Theme.Icon.search)
            .foregroundStyle(.secondary)
            .accessibilityHidden(iconHiddenFromAccessibility)
        if let iconFont {
            icon.font(iconFont)
        } else {
            icon
        }
    }

    private var textField: some View {
        baseTextField
            .modifier(OptionalFontModifier(font: font))
            .modifier(OptionalPlainTextFieldStyleModifier(enabled: plainTextFieldStyle))
            .modifier(OptionalAutocapModifier(never: autocapitalizationNever))
            .autocorrectionDisabled()
            .submitLabel(.search)
            .modifier(OptionalTapTargetHeightModifier(enabled: tapTargetInputHeight))
            .modifier(OptionalSubmitModifier(onSubmit: onSubmit))
            .modifier(OptionalAccessibilityIDModifier(id: fieldID))
    }

    @ViewBuilder private var baseTextField: some View {
        if let focused {
            TextField(prompt, text: $text).focused(focused)
        } else {
            TextField(prompt, text: $text)
        }
    }

    private var clearButton: some View {
        Button(action: cancel) {
            clearGlyph
        }
        .buttonStyle(.plain)
        .accessibilityLabel(clearLabel)
        .modifier(OptionalAccessibilityIDModifier(id: clearID))
    }

    private func cancel() {
        text = ""
        onClear?()
    }

    @ViewBuilder private var clearGlyph: some View {
        let glyph = ThemedIcon(clearSymbol)
            .modifier(OptionalFontModifier(font: iconFont))
            .modifier(ClearTintModifier(tint: clearTint))
        switch clearTarget {
        case .compact:
            glyph
        case .outset:
            glyph.tapTargetOutset(.all)
        case .tapTarget:
            glyph.tapTargetFrame().contentShape(.rect)
        }
    }

    private struct SurfaceChromeModifier: ViewModifier {
        let surface: SearchCapsuleSurface
        let horizontalPadding: CGFloat

        @ViewBuilder func body(content: Content) -> some View {
            switch surface {
            case .chip(let height):
                content
                    .padding(.horizontal, horizontalPadding)
                    .scaledFrame(height: height)
                    .background(Theme.Fill.chip, in: .capsule)
            case .composer(let minHeight):
                content
                    .padding(.horizontal, horizontalPadding)
                    .scaledFrame(minHeight: minHeight)
                    .modifier(ComposerSurface())
            case .chrome(let minHeight):
                content
                    .padding(.horizontal, horizontalPadding)
                    .frame(minHeight: minHeight)
                    .chromeSurface(in: Capsule())
            case .plain:
                content
            }
        }
    }

    private struct ClearTintModifier: ViewModifier {
        let tint: SearchClearTint

        @ViewBuilder func body(content: Content) -> some View {
            switch tint {
            case .secondary: content.foregroundStyle(.secondary)
            case .tertiary: content.foregroundStyle(.tertiary)
            }
        }
    }

    private struct OptionalFontModifier: ViewModifier {
        let font: Font?

        @ViewBuilder func body(content: Content) -> some View {
            if let font { content.font(font) } else { content }
        }
    }

    private struct OptionalPlainTextFieldStyleModifier: ViewModifier {
        let enabled: Bool

        @ViewBuilder func body(content: Content) -> some View {
            if enabled { content.textFieldStyle(.plain) } else { content }
        }
    }

    private struct OptionalAutocapModifier: ViewModifier {
        let never: Bool

        @ViewBuilder func body(content: Content) -> some View {
            if never { content.textInputAutocapitalization(.never) } else { content }
        }
    }

    private struct OptionalTapTargetHeightModifier: ViewModifier {
        let enabled: Bool

        @ViewBuilder func body(content: Content) -> some View {
            if enabled { content.tapTargetHeight() } else { content }
        }
    }

    private struct OptionalSubmitModifier: ViewModifier {
        let onSubmit: (() -> Void)?

        @ViewBuilder func body(content: Content) -> some View {
            if let onSubmit { content.onSubmit(onSubmit) } else { content }
        }
    }

    private struct OptionalAccessibilityIDModifier: ViewModifier {
        let id: String?

        @ViewBuilder func body(content: Content) -> some View {
            if let id { content.accessibilityIdentifier(id) } else { content }
        }
    }
}
