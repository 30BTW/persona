import SwiftUI

/// Opaque up to `start`, then out to clear over `length` (unit points of the gradient) along a smoothstep curve: no kink
/// where the fade begins or ends for the eye to read as an edge (#2909). The fogs at both ends of a page or column use it.
enum EasedFade {
    nonisolated static func stops(_ color: Color, from start: CGFloat, over length: CGFloat) -> [Gradient.Stop] {
        let steps = 8
        let fade = (0...steps).map { i -> Gradient.Stop in
            let t = CGFloat(i) / CGFloat(steps)
            let eased = t * t * (3 - 2 * t)
            return .init(color: color.opacity(1 - eased), location: min(1, start + length * t))
        }
        return [.init(color: color, location: 0)] + fade
    }
}

/// Unified edge-fade fog primitive for top floating headers, column-scoped Duo chrome, chat footers, and list edges.
///
/// When `usesMaterial` is `false`, renders a single eased `LinearGradient` with no offscreen mask pass (zero redraw cost
/// during scrolling or streaming). When `usesMaterial` is `true`, pairs `.regularMaterial` fading over the first half of
/// `fadeHeight` with `color.opacity(0.82)` fading over the full `fadeHeight` so text scrolling underneath dims smoothly
/// without leaving a smeared copy (#2909).
struct EdgeFog: View {
    var edge: VerticalEdge = .top
    var color: Color = Theme.pageBackground
    var solidHeight: CGFloat
    var fadeHeight: CGFloat
    var usesMaterial: Bool = false

    nonisolated struct Metrics: Equatable, Sendable {
        let solidHeight: CGFloat
        let totalHeight: CGFloat
        let solidStop: CGFloat
        let fadeStop: CGFloat
    }

    nonisolated static func metrics(solidHeight: CGFloat, fadeHeight: CGFloat) -> Metrics {
        let clampedSolid = max(solidHeight, 0)
        let clampedFade = max(fadeHeight, 0)
        let totalHeight = max(clampedSolid + clampedFade, 1)
        return Metrics(
            solidHeight: clampedSolid,
            totalHeight: totalHeight,
            solidStop: min(1, clampedSolid / totalHeight),
            fadeStop: min(1, clampedFade / totalHeight)
        )
    }

    nonisolated static func metrics(
        safeTop: CGFloat,
        viewHeight: CGFloat,
        explicitSolid: CGFloat?,
        fade: CGFloat
    ) -> Metrics {
        let clampedTop = max(safeTop, 0)
        let bodySolid = max(explicitSolid ?? viewHeight, 0)
        return metrics(solidHeight: clampedTop + bodySolid, fadeHeight: fade)
    }

    private var startPoint: UnitPoint { edge == .top ? .top : .bottom }
    private var endPoint: UnitPoint { edge == .top ? .bottom : .top }

    var body: some View {
        let m = Self.metrics(solidHeight: solidHeight, fadeHeight: fadeHeight)
        Group {
            if usesMaterial {
                ZStack {
                    Rectangle().fill(.regularMaterial)
                        .mask(LinearGradient(stops: EasedFade.stops(.black, from: m.solidStop, over: m.fadeStop / 2),
                                             startPoint: startPoint, endPoint: endPoint))
                    color.opacity(0.82)
                        .mask(LinearGradient(stops: EasedFade.stops(.black, from: m.solidStop, over: m.fadeStop),
                                             startPoint: startPoint, endPoint: endPoint))
                }
            } else {
                LinearGradient(stops: EasedFade.stops(color, from: m.solidStop, over: m.fadeStop),
                               startPoint: startPoint, endPoint: endPoint)
            }
        }
        .allowsHitTesting(false)
        .accessibilityHidden(true)
    }
}

/// Safe-area-aware top `EdgeFog` backdrop extending under the top safe area, either across horizontal safe-area insets
/// (`extendsHorizontally: true`, full-bleed bar) or strictly within its owning column (`extendsHorizontally: false`).
struct EdgeFogBackdrop: View {
    var color: Color = Theme.pageBackground
    /// Solid height below the top safe area; `nil` covers the full height of the header it backs.
    var solid: CGFloat? = nil
    var fade: CGFloat = Theme.Space.xl
    var opaqueSolid: Bool = false
    var extendsHorizontally: Bool = false

    var body: some View {
        GeometryReader { g in
            let inset = g.safeAreaInsets
            let m = EdgeFog.metrics(safeTop: inset.top, viewHeight: g.size.height, explicitSolid: solid, fade: fade)
            let width = extendsHorizontally ? g.size.width + inset.leading + inset.trailing : g.size.width
            EdgeFog(
                edge: .top,
                color: color,
                solidHeight: m.solidHeight,
                fadeHeight: max(fade, 0),
                usesMaterial: !opaqueSolid
            )
            .frame(width: width, height: m.totalHeight)
            .offset(x: extendsHorizontally ? -inset.leading : 0, y: -inset.top)
        }
        .allowsHitTesting(false)
        .accessibilityHidden(true)
    }
}

/// Full-bleed `EdgeFogBackdrop` behind a floating top bar, extending under the status bar and horizontal safe areas.
struct BarFog: View {
    /// Solid height below the top safe area; `nil` covers the full height of the header it backs.
    var solid: CGFloat?
    var fade: CGFloat
    var opaqueSolid: Bool = false

    var body: some View {
        EdgeFogBackdrop(
            color: Theme.pageBackground,
            solid: solid,
            fade: fade,
            opaqueSolid: opaqueSolid,
            extendsHorizontally: true
        )
    }
}

/// The fog under a floating bar at a known `solidHeight` and `fadeHeight`.
struct TopFog: View {
    var solidHeight: CGFloat
    var fadeHeight: CGFloat
    var opaqueSolid: Bool = false

    var body: some View {
        EdgeFog(
            edge: .top,
            color: Theme.pageBackground,
            solidHeight: solidHeight,
            fadeHeight: fadeHeight,
            usesMaterial: !opaqueSolid
        )
    }
}

/// Surface-matched `EdgeFogBackdrop` extending under the top safe area strictly within its owning column.
struct DuoColumnTopFog: View {
    typealias Metrics = EdgeFog.Metrics

    var surfaceColor: Color = Theme.pageBackground
    var solid: CGFloat? = nil
    var fade: CGFloat = Theme.Space.xl
    var opaqueSolid: Bool = false

    nonisolated static func metrics(
        safeTop: CGFloat,
        viewHeight: CGFloat,
        explicitSolid: CGFloat?,
        fade: CGFloat
    ) -> Metrics {
        EdgeFog.metrics(safeTop: safeTop, viewHeight: viewHeight, explicitSolid: explicitSolid, fade: fade)
    }

    var body: some View {
        EdgeFogBackdrop(
            color: surfaceColor,
            solid: solid,
            fade: fade,
            opaqueSolid: opaqueSolid,
            extendsHorizontally: false
        )
    }
}

/// The end of a chat with a nonfloating composer (#3696): the page's own color laid over it, clear at the top and solid
/// by the bottom of the footer's controls, along `EasedFade`.
struct FooterFog: View {
    /// How tall it is.
    var height: CGFloat
    /// How much of it at the bottom is solid page.
    var solid: CGFloat = 0

    var body: some View {
        let clampedSolid = min(max(solid, 0), max(height, 0))
        EdgeFog(
            edge: .bottom,
            color: Theme.pageBackground,
            solidHeight: clampedSolid,
            fadeHeight: max(height - clampedSolid, 0),
            usesMaterial: false
        )
        .frame(height: height)
    }
}

/// A list's edge where it runs on under something held beside it in the list's own color (#18438).
struct ListEdgeFog: View {
    /// How tall it is, and the room a list keeps at an end it lies over.
    static let height = Theme.Space.l
    /// The edge it lies along, solid there.
    var edge: VerticalEdge
    /// What is behind the list: the fog then shows what a mask on the list would, without an offscreen pass.
    var color: Color

    var body: some View {
        EdgeFog(
            edge: edge,
            color: color,
            solidHeight: 0,
            fadeHeight: Self.height,
            usesMaterial: false
        )
        .frame(height: Self.height)
    }
}
