import SwiftUI

/// Pure vertical-bars resolution helper shared across `WithVerticalBars`, `readsVerticalBars`, and `SettingsSearchable`.
enum VerticalBars {
    #if DEBUG
    /// `-sideBars YES` (screenshots, tests), read once.
    nonisolated static let forced: Bool = UserDefaults.standard.bool(forKey: "sideBars")
    #else
    nonisolated static let forced: Bool = false
    #endif

    /// Resolves whether vertical side bars are active from the system `toolbarVerticalEdge` presence and DEBUG override.
    nonisolated static func isActive(edgePresent: Bool, forced: Bool = VerticalBars.forced) -> Bool {
        edgePresent || forced
    }
}

extension View {
    /// Where the system presents bars vertically (`toolbarVerticalEdge`, iOS 27.1), nil when it does not: always nil
    /// before iOS 27.1 and when built with Xcode 26 (Swift <= 6.3 has no such key path).
    func readsVerticalBarEdge(_ edge: Binding<HorizontalEdge?>) -> some View {
        modifier(VerticalBarEdgeReader(edge: edge))
    }

    /// Whether the system presents this page's bars down the side of the screen (iPhone Duo); always false before iOS 27.1.
    /// The Agents chat and the pages that host it read the same, so their Back stays in the same place (#9971).
    /// DEBUG `-sideBars YES` forces vertical bars on any simulator (screenshots, tests).
    func readsVerticalBars(_ vertical: Binding<Bool>) -> some View {
        modifier(VerticalBarsReader(vertical: vertical))
    }
}

/// Whether bars are down the side, known on the page's first drawing (`readsVerticalBars` learns it a moment later): a
/// page whose system Back or searchable placement depends on it reads the state from the start (#9971, #12777).
struct WithVerticalBars<Content: View>: View {
    @ViewBuilder var content: (Bool) -> Content

    /// `-sideBars YES` (screenshots, tests), read once.
    nonisolated static var forced: Bool { VerticalBars.forced }

    var body: some View {
        #if compiler(>=6.4) && os(iOS) // `toolbarVerticalEdge` is in the iOS 27.1 SDK; Xcode 26 (Swift <= 6.3) has no such key path
        if #available(iOS 27.1, *) {
            VerticalBarsEnvironment(content: content)
        } else {
            content(VerticalBars.forced)
        }
        #else
        content(VerticalBars.forced)
        #endif
    }
}

private struct VerticalBarEdgeReader: ViewModifier {
    @Binding var edge: HorizontalEdge?

    func body(content: Content) -> some View {
        #if compiler(>=6.4) && os(iOS)
        if #available(iOS 27.1, *) {
            content.modifier(SystemVerticalBarEdge(edge: $edge))
        } else {
            content
        }
        #else
        content
        #endif
    }
}

private struct VerticalBarsReader: ViewModifier {
    @Binding var vertical: Bool

    func body(content: Content) -> some View {
        Group {
            #if compiler(>=6.4) && os(iOS) // `toolbarVerticalEdge` is in the iOS 27.1 SDK
            if #available(iOS 27.1, *) {
                content.modifier(VerticalBarsEdgeReader(vertical: $vertical))
            } else {
                content
            }
            #else
            content
            #endif
        }
        #if DEBUG
        .onAppear { if VerticalBars.forced && !vertical { vertical = true } }
        #endif
    }
}

#if compiler(>=6.4) && os(iOS)
@available(iOS 27.1, *)
private struct SystemVerticalBarEdge: ViewModifier {
    @Environment(\.toolbarVerticalEdge) private var system
    @Binding var edge: HorizontalEdge?

    func body(content: Content) -> some View {
        content.onChange(of: system, initial: true) { _, e in edge = e }
    }
}

@available(iOS 27.1, *)
private struct VerticalBarsEnvironment<Content: View>: View {
    @Environment(\.toolbarVerticalEdge) private var edge
    var content: (Bool) -> Content

    var body: some View {
        content(VerticalBars.isActive(edgePresent: edge != nil))
    }
}

@available(iOS 27.1, *)
private struct VerticalBarsEdgeReader: ViewModifier {
    @Environment(\.toolbarVerticalEdge) private var edge
    @Binding var vertical: Bool

    func body(content: Content) -> some View {
        content.onChange(of: VerticalBars.isActive(edgePresent: edge != nil), initial: true) { _, v in
            if vertical != v { vertical = v }
        }
    }
}
#endif
