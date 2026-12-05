import SwiftUI

/// One way to fold and unfold on the iPhone, as on the web (`docs/design/DESIGN_SYSTEM.md` 3.10.1, `web/src/ui/Disclosure.tsx`;
/// #23900): a chevron that points right while folded and turns down once open, and four kinds of words, no others. The
/// owner chose this for the iPhone on 2026-12-06. A fold whose header names what it holds keeps its own row and uses
/// `DisclosureChevron` at its end; a fold of a text, a list, facts or raw text is a `DisclosureButton`.
enum DisclosureKind: Equatable {
    /// A long text past its first lines: "Show Full Text" / "Show Less".
    case full
    /// A list showing its first rows, with how many there are in all: "Show All N" / "Show Less".
    case all(Int)
    /// Facts only someone digging needs: "Details" / "Hide".
    case details
    /// Raw text (an error, a command, the original words) under the details: "Original" either way.
    case raw

    /// The button's words, folded or open.
    func words(open: Bool) -> String {
        switch self {
        case .raw: String(localized: "Original [Disclosure]")
        case .details: open ? String(localized: "Hide [Disclosure]") : String(localized: "Details [Disclosure]")
        case .full: open ? String(localized: "Show Less [Disclosure]") : String(localized: "Show Full Text [Disclosure]")
        case .all(let count): open ? String(localized: "Show Less [Disclosure]") : String(localized: "Show All \(count) [Disclosure]")
        }
    }
}

/// The fold's chevron: pointing right while folded, turning down once open, with the state spring.
struct DisclosureChevron: View {
    var open: Bool

    var body: some View {
        ThemedIcon(Theme.Icon.disclosure)
            .rotationEffect(.degrees(open ? 90 : 0))
            .animation(Theme.Motion.standard, value: open)
            .accessibilityHidden(true)
    }
}

/// The fold's button: the chevron, then its kind's words, in the caption's strong weight. `identifier` names it for UI
/// tests; `tint` is the words' color (the accent unless the place says otherwise). Taps land a space around it, as a
/// 44 pt target would, without laying out more room.
struct DisclosureButton: View {
    var kind: DisclosureKind = .details
    var open: Bool
    var identifier: String
    var tint: Color? = nil
    var action: () -> Void

    var body: some View {
        Button(action: action) {
            HStack(spacing: Theme.Space.xs) {
                DisclosureChevron(open: open)
                Text(kind.words(open: open)).lineLimit(1)
            }
            .font(Theme.Font.captionStrong)
            .foregroundStyle(tint ?? Theme.accent)
            .contentShape(Rectangle().inset(by: -Theme.Space.m))
        }
        .buttonStyle(.plain)
        .accessibilityValue(open ? String(localized: "Expanded") : String(localized: "Collapsed [Readiness Card ee6046]"))
        .accessibilityIdentifier(identifier)
    }
}
