import SwiftUI

/// One way to fold and unfold on the iPhone, as on the web (`docs/design/DESIGN_SYSTEM.md` 3.10.1, `web/src/ui/Disclosure.tsx`;
/// #23900): a chevron that points right while folded and turns down once open, and four kinds of words, no others. The
/// owner chose this for the iPhone on 2026-12-06. A fold whose header names what it holds keeps its own row and uses
/// `DisclosureChevron` at its end; a fold of a text, a list, facts or raw text is a `DisclosureButton`.
enum DisclosureKind: Equatable {
    /// A long text past its first lines: "Show Full Text" / "Show Less".
    case full
    /// A list showing its first rows, with how many there are in all: "Show All N" / "Show Less". `unit` names what is
    /// counted when it is not rows: lines of code or output ("Show All N Lines"), files ("Show All N Files").
    case all(Int, unit: DisclosureUnit = .items)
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
        case .all(let count, let unit):
            if open {
                String(localized: "Show Less [Disclosure]")
            } else {
                switch unit {
                case .items: String(localized: "Show All \(count) [Disclosure]")
                case .lines: String(localized: "Show All \(count) Lines [Disclosure]")
                case .files: String(localized: "Show All \(count) Files [Disclosure]")
                }
            }
        }
    }
}

/// What "Show All N" counts (3.10.1): a list's rows, or the lines of code or output, or files.
enum DisclosureUnit: Equatable {
    case items
    case lines
    case files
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

/// The fold's look: the chevron, then its kind's words, in the caption's strong weight; `tint` is their color (the accent
/// unless the place says otherwise). `DisclosureButton`'s label, and the words of a row that is a button of its own (a
/// folded report's line, a bubble's or a card's fold row in `FoldToggle`).
struct DisclosureLabel: View {
    var kind: DisclosureKind
    var open: Bool
    var tint: Color? = nil

    var body: some View {
        HStack(spacing: Theme.Space.xs) {
            DisclosureChevron(open: open)
            Text(kind.words(open: open)).lineLimit(1)
        }
        .font(Theme.Font.captionStrong)
        .foregroundStyle(tint ?? Theme.accent)
    }
}

/// The fold's button: `DisclosureLabel`. `identifier` names it for UI tests. Taps land a space around it, as a 44 pt
/// target would, without laying out more room.
struct DisclosureButton: View {
    var kind: DisclosureKind = .details
    var open: Bool
    var identifier: String
    var tint: Color? = nil
    var action: () -> Void

    var body: some View {
        Button(action: action) {
            DisclosureLabel(kind: kind, open: open, tint: tint)
                .contentShape(Rectangle().inset(by: -Theme.Space.m))
        }
        .buttonStyle(.plain)
        .accessibilityValue(open ? String(localized: "Expanded") : String(localized: "Collapsed [Readiness Card ee6046]"))
        .accessibilityIdentifier(identifier)
    }
}
