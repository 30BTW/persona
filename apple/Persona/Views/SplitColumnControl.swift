#if os(iOS)
import OSLog
import SwiftUI
import UIKit

/// The list column of a split, driven from UIKit (#4206; iPad and the open iPhone Duo).
///
/// - **Gestures and the drag only.** Whether the column lies beside the page or over it is SwiftUI's, by the page's least
///   width (`SplitPageMin`), never set here: SwiftUI sets the split's behavior and the page's least width back on every
///   update, and a value set here and taken back each time laid the split out again and again until the scene ran out of
///   its 10 seconds (0x8BADF00D, #4206).
/// - **Slid by a finger, as Feishu's** (`drags`), from the window's leading edge while the column is away, from the line
///   beside it while it shows. Drawn from pictures of the screen (`Drag`), the top and side bars in them: as the finger
///   lands, the column's (the window's leading edge to the line) and the page's (the line to the trailing edge; the whole
///   window where the column lies over the page, which stays where it is), each stretched or squeezed between the line
///   and its edge as the line follows the finger, both blurred more as it goes. Let go, it settles out or away by how far
///   it went and how fast, the line springs there, and the pictures fade. A guide line in the theme color marks the line
///   while it moves (as Feishu's). The split itself changes at most once, under
///   the pictures: coming out, as the finger lands (the column's picture is then of the column as it is); going away, as
///   the finger lets go (where the column lies over the page, as it lands, for the page's picture without it). Nothing is
///   laid out while the finger moves, and the split's behavior is never set: laid over the page for an earlier drag, the
///   Agents tab's split (Separate sidebars) took its column away and the column slid on as an empty space.
/// - **Gestures.** A page that can go back keeps the edge for its own swipe back (`SwipeBack`): the column comes from its
///   button there. The line's grab area is a tap target wide and away from the rows, whose swipes (close, delete) stay
///   theirs; a drag starts only sideways. Regular width has no other sideways gesture (the shell's pager is the phone's).
nonisolated struct SidebarDragResizeModel: Equatable, Sendable {
    let collapseThreshold: CGFloat
    let defaultWidth: CGFloat
    let railWidth: CGFloat

    enum Outcome: Equatable, Sendable {
        case collapse(landingLine: CGFloat)
        case expand
    }

    struct DragSample: Equatable, Sendable {
        let line: CGFloat
        let collapseArmed: Bool
        let scrimAlpha: CGFloat
    }

    func sample(startWidth: CGFloat, dx: CGFloat, opening: Bool) -> DragSample {
        let raw = (opening ? railWidth : startWidth) + dx
        let line = min(defaultWidth, max(railWidth, raw))
        let armed = !opening && line < collapseThreshold
        return DragSample(
            line: line,
            collapseArmed: armed,
            scrimAlpha: armed ? Theme.Split.collapseScrim : 0
        )
    }

    /// Resolves the final settled outcome when the finger lifts at `line` and horizontal `velocity`.
    func outcome(line: CGFloat, velocity: CGFloat, opening: Bool, beside: Bool) -> Outcome {
        let shows: Bool
        if opening {
            shows = abs(velocity) > Theme.Split.fling
                ? velocity > 0
                : line > (railWidth + defaultWidth) / 2
        } else if beside {
            shows = velocity >= -Theme.Split.fling && line >= collapseThreshold
        } else {
            shows = abs(velocity) > Theme.Split.fling ? velocity > 0 : line >= collapseThreshold
        }
        return shows ? .expand : .collapse(landingLine: railWidth)
    }

    @MainActor static func current(hasLeadingRail: Bool = false, railWidth: CGFloat = 0) -> Self {
        let isPad = UIDevice.current.userInterfaceIdiom == .pad
        let threshold = isPad ? Theme.Split.padCollapseThreshold : Theme.Split.phoneCollapseThreshold
        let defW = isPad ? Theme.Size.sidebar : Theme.Size.sidebarPhone
        return Self(
            collapseThreshold: threshold,
            defaultWidth: defW,
            railWidth: hasLeadingRail ? railWidth : 0
        )
    }
}

/// Pure geometric & eligibility policy for the left-edge swipe that expands a collapsed `SplitNavigation` sidebar.
/// Shared by `SplitColumnControl` and unit tests so edge hit-zones, rail coverage, velocity ratios, and back-swipe
/// yielding stay verified across iPhone Duo (overlay & side-by-side) and iPad regular widths.
nonisolated struct SplitOpenGesturePolicy: Equatable, Sendable {
    let hasLeadingRail: Bool
    let railWidth: CGFloat
    let edgeMargin: CGFloat
    let leadingInset: CGFloat

    init(
        hasLeadingRail: Bool,
        railWidth: CGFloat,
        edgeMargin: CGFloat = Theme.Size.tapTarget / 2,
        leadingInset: CGFloat = 0
    ) {
        self.hasLeadingRail = hasLeadingRail
        self.railWidth = hasLeadingRail ? max(0, railWidth) : 0
        self.edgeMargin = max(0, edgeMargin)
        self.leadingInset = max(0, leadingInset)
    }

    /// Leading open-swipe hit zone width from the gesture host's leading edge.
    /// Covers the physical screen edge, any leading inset (e.g. a leading vertical side bar in 180°-rotated Duo
    /// landscape) or collapsed rail, plus `edgeMargin` into the detail seam.
    func maxStartX(splitOriginX: CGFloat) -> CGFloat {
        let leadingExtent = hasLeadingRail
            ? max(max(0, splitOriginX), railWidth)
            : max(max(0, splitOriginX), leadingInset)
        return leadingExtent + edgeMargin
    }

    /// Whether a rightward pan starting at `start` (in the gesture host's coordinates) with `velocity` should begin
    /// expanding the collapsed sidebar.
    func shouldBegin(
        start: CGPoint,
        velocity: CGPoint,
        splitFrameInHost: CGRect,
        sidebarShown: Bool,
        canGoBack: Bool,
        sidewaysScrollerBlocks: Bool
    ) -> Bool {
        guard !sidebarShown, !canGoBack else { return false }
        guard start.y >= splitFrameInHost.minY, start.y <= splitFrameInHost.maxY else { return false }
        let splitOriginX = max(0, splitFrameInHost.minX)
        guard start.x >= 0, start.x <= maxStartX(splitOriginX: splitOriginX) else { return false }
        guard velocity.x > 0, abs(velocity.x) > abs(velocity.y) * 1.5 else { return false }
        // Touches starting inside the detail pane (past the collapsed rail) yield to a horizontal scroller that
        // still has room to scroll toward its leading edge; touches on the rail or screen edge always open.
        if start.x >= splitOriginX, sidewaysScrollerBlocks { return false }
        return true
    }

    /// Source x-range of the pre-drag detail page snapshot (`0...totalWidth`).
    /// In side-by-side mode with a collapsed leading rail, excludes the `0...collapsedEdge` rail strip so the detail
    /// snapshot never shows a duplicated copy of `DuoLeadingIconRail` while the sidebar slides open.
    static func openingPageSourceRange(
        totalWidth: CGFloat,
        beside: Bool,
        hasLeadingRail: Bool,
        collapsedEdge: CGFloat
    ) -> ClosedRange<CGFloat> {
        let upper = max(0, totalWidth)
        guard beside, hasLeadingRail else { return 0...upper }
        let lower = min(max(0, collapsedEdge), upper)
        return lower...upper
    }

    /// Normalized open progress in `0...1` across `collapsedEdge...sidebarWidth`.
    static func openFraction(line: CGFloat, collapsedEdge: CGFloat, sidebarWidth: CGFloat) -> CGFloat {
        let span = max(sidebarWidth - collapsedEdge, 1)
        return min(max((line - collapsedEdge) / span, 0), 1)
    }
}

/// Pure window-coordinate geometry for `SplitColumnControl`'s interactive drag overlay.
/// Anchors the sliding sidebar strip, collapsed rail crossfade, detail page, and dimming scrim at `sidebarOrigin`
/// so any leading chrome (`0..<sidebarOrigin`, e.g. a leading vertical side bar) stays intact throughout the drag.
nonisolated struct SplitDragOverlayGeometry: Equatable, Sendable {
    let totalWidth: CGFloat
    let sidebarOrigin: CGFloat
    let sidebarWidth: CGFloat
    let collapsedSpan: CGFloat
    let beside: Bool
    let opening: Bool
    let hasLeadingRail: Bool

    init(
        totalWidth: CGFloat,
        sidebarOrigin: CGFloat,
        sidebarWidth: CGFloat,
        collapsedSpan: CGFloat,
        beside: Bool,
        opening: Bool,
        hasLeadingRail: Bool
    ) {
        let clampedTotal = max(0, totalWidth)
        let clampedOrigin = min(max(0, sidebarOrigin), clampedTotal)
        let maxSidebarSpan = max(0, clampedTotal - clampedOrigin)
        let clampedSidebar = min(max(0, sidebarWidth), maxSidebarSpan)
        let clampedCollapsed = hasLeadingRail ? min(max(0, collapsedSpan), clampedSidebar) : 0
        self.totalWidth = clampedTotal
        self.sidebarOrigin = clampedOrigin
        self.sidebarWidth = clampedSidebar
        self.collapsedSpan = clampedCollapsed
        self.beside = beside
        self.opening = opening
        self.hasLeadingRail = hasLeadingRail
    }

    /// Leading chrome slice (`0...sidebarOrigin`) preserved untouched at alpha 1 when the split starts past x = 0.
    var leadingChromeRange: ClosedRange<CGFloat>? {
        sidebarOrigin > 0 ? 0...sidebarOrigin : nil
    }

    var collapsedEdge: CGFloat { sidebarOrigin + collapsedSpan }

    var expandedEdge: CGFloat { sidebarOrigin + sidebarWidth }

    /// Pre-drag collapsed rail strip strictly within `sidebarOrigin...collapsedEdge` (excluding leading chrome).
    var railRange: ClosedRange<CGFloat>? {
        guard opening, hasLeadingRail, collapsedSpan > 0 else { return nil }
        return sidebarOrigin...collapsedEdge
    }

    /// Source x-range for the detail page snapshot in window coordinates.
    var pageSourceRange: ClosedRange<CGFloat> {
        if opening {
            let start = (beside && hasLeadingRail) ? collapsedEdge : sidebarOrigin
            return start...max(start, totalWidth)
        }
        let start = beside ? expandedEdge : sidebarOrigin
        return start...max(start, totalWidth)
    }

    struct Frame: Equatable, Sendable {
        let dividerX: CGFloat
        let openFraction: CGFloat
        let leadingChromeTarget: ClosedRange<CGFloat>?
        let railTarget: ClosedRange<CGFloat>?
        let railAlpha: CGFloat
        let columnTarget: ClosedRange<CGFloat>
        let columnAlpha: CGFloat
        let pageTarget: ClosedRange<CGFloat>
        let dimX: CGFloat
        let dimWidth: CGFloat
        let dimAlpha: CGFloat
        let scrimX: CGFloat
        let scrimWidth: CGFloat
    }

    /// Evaluates window-coordinate frames for split-local sidebar width `localLine` (`collapsedSpan...sidebarWidth`).
    func frame(localLine: CGFloat) -> Frame {
        let clampedLocal = min(max(localLine, 0), sidebarWidth)
        let dividerX = sidebarOrigin + clampedLocal
        let openFraction = SplitOpenGesturePolicy.openFraction(
            line: clampedLocal,
            collapsedEdge: collapsedSpan,
            sidebarWidth: sidebarWidth
        )
        let band = SplitRailTransitionGeometry.crossfadeBand
        let railAlpha: CGFloat
        let columnAlpha: CGFloat
        if railRange != nil {
            railAlpha = openFraction >= band ? 0 : (1 - openFraction / band)
            columnAlpha = openFraction >= band ? 1 : (openFraction / band)
        } else {
            railAlpha = 0
            columnAlpha = 1
        }
        let pageTarget: ClosedRange<CGFloat> = beside
            ? dividerX...max(dividerX, totalWidth)
            : sidebarOrigin...max(sidebarOrigin, totalWidth)
        return Frame(
            dividerX: dividerX,
            openFraction: openFraction,
            leadingChromeTarget: leadingChromeRange,
            railTarget: railRange,
            railAlpha: railAlpha,
            columnTarget: sidebarOrigin...dividerX,
            columnAlpha: columnAlpha,
            pageTarget: pageTarget,
            dimX: sidebarOrigin,
            dimWidth: max(totalWidth - sidebarOrigin, 0),
            dimAlpha: beside ? 0 : Theme.Split.overDim * openFraction,
            scrimX: sidebarOrigin,
            scrimWidth: clampedLocal
        )
    }
}

/// Invisible zero-layout anchor placed on `SplitNavigation.regularSplitContent` so `SplitColumnControl` can locate
/// the exact UIKit ancestor view enclosing both `DuoLeadingIconRail` and `UISplitViewController.view` without ever
/// attaching gestures to `UIWindow` (which would intercept touches over presented sheets/modals).
struct SplitOpenContainerAnchor: UIViewRepresentable {
    let state: SplitColumnState

    func makeUIView(context: Context) -> AnchorView {
        let view = AnchorView()
        view.state = state
        return view
    }

    func updateUIView(_ uiView: AnchorView, context: Context) {
        uiView.state = state
        uiView.notifyAttached()
    }

    final class AnchorView: UIView {
        weak var state: SplitColumnState?

        override init(frame: CGRect) {
            super.init(frame: frame)
            isUserInteractionEnabled = false
            backgroundColor = .clear
        }

        @available(*, unavailable)
        required init?(coder: NSCoder) { nil }

        override func didMoveToWindow() {
            super.didMoveToWindow()
            notifyAttached()
        }

        func notifyAttached() {
            guard let state else { return }
            if window != nil {
                state.containerAnchor = self
            } else if state.containerAnchor === self {
                state.containerAnchor = nil
            }
            state.notifyContainerAnchorChanged()
        }
    }
}

struct SplitColumnControl: UIViewControllerRepresentable {
    /// The finger may slide the column.
    var drags: Bool
    /// True when the split collapses into `DuoLeadingIconRail` instead of 0 pt.
    var hasLeadingRail: Bool = false
    /// Width of `DuoLeadingIconRail` when collapsed.
    var railWidth: CGFloat = 0
    /// The column as UIKit has it, for the split's SwiftUI side: a finger moving it, the split itself.
    var state: SplitColumnState
    /// Where a drag left the column, shown or not, for the split's visibility (it is there already: no animation).
    var settle: (Bool) -> Void

    func makeUIViewController(context: Context) -> Control { Control() }

    func updateUIViewController(_ control: Control, context: Context) {
        control.drags = drags
        control.hasLeadingRail = hasLeadingRail
        control.railWidth = railWidth
        control.state = state
        control.settle = settle
        control.apply()
    }

    final class Control: UIViewController, UIGestureRecognizerDelegate {
        var drags = false
        var hasLeadingRail = false
        var railWidth: CGFloat = 0
        var state = SplitColumnState()
        var settle: (Bool) -> Void = { _ in }
        private weak var split: UISplitViewController?
        private weak var openHost: UIView?
        private var open: UIPanGestureRecognizer?
        private var close: UIPanGestureRecognizer?
        private var drag: Drag?

        /// A drag under way: where the line between the column and the page is, over pictures of the screen.
        private struct Drag {
            let opening: Bool
            /// The column settles beside the page; else over it, the page staying where it is.
            let beside: Bool
            /// Window-coordinate geometry anchoring rail, sidebar, detail, and leading chrome at `sidebarOrigin`.
            let geometry: SplitDragOverlayGeometry
            let resizeModel: SidebarDragResizeModel
            /// Over the window, the pictures and the blur over them.
            let overlay: UIView
            /// Optional leading chrome strip (`0..<sidebarOrigin`, e.g. vertical side bar) kept intact at alpha 1.
            let leadingChrome: Picture?
            let column: Picture
            let page: Picture
            /// Pre-drag collapsed rail snapshot (`sidebarOrigin...collapsedEdge`) crossfaded out as the sidebar opens.
            let rail: Picture?
            /// Over the page where the column lies over it: the system's dimming, as far as the column is out.
            let dim: UIView?
            /// Dark translucent scrim + centered white `×` shown over the sidebar strip when dragged below threshold.
            let collapseScrim: UIView
            let collapseMark: UIImageView
            /// On the line, over the divider, subtle pill handle / hairline.
            let guide: UIView
            let haptic: UIImpactFeedbackGenerator
            var collapseArmed: Bool
            /// Split-local sidebar width (`collapsedSpan...sidebarWidth`). Window divider x is `geometry.sidebarOrigin + line`.
            var line: CGFloat
        }

        /// A part of a picture of the screen (`from`, window points), drawn into a strip of the window.
        private struct Picture {
            let strip: UIView
            var image: UIView
            var from: ClosedRange<CGFloat>
        }

        override func loadView() {
            view = UIView()
            view.isUserInteractionEnabled = false
        }

        override func didMove(toParent parent: UIViewController?) {
            super.didMove(toParent: parent)
            if parent == nil {
                state.clearContainerAnchorObserver(owner: self)
                uninstall()
            } else {
                apply()
            }
        }

        override func viewWillLayoutSubviews() {
            super.viewWillLayoutSubviews()
            apply()
        }

        func apply() {
            guard let split = splitViewController else { return }
            state.split = split
            state.setContainerAnchorObserver(owner: self) { [weak self] in
                self?.apply()
            }
            install(on: split)
            // The split's own edge swipe laid the column over the page and left its state unkept: ours replaces it.
            if split.presentsWithGesture == drags { split.presentsWithGesture = !drags }
        }

        // MARK: Gestures

        static func lowestCommonAncestor(_ a: UIView, _ b: UIView) -> UIView? {
            var ancestors = Set<ObjectIdentifier>()
            var cursor: UIView? = a
            while let view = cursor {
                ancestors.insert(ObjectIdentifier(view))
                cursor = view.superview
            }
            cursor = b
            while let view = cursor {
                if ancestors.contains(ObjectIdentifier(view)) { return view }
                cursor = view.superview
            }
            return nil
        }

        /// Resolves the UIKit host view for the `open` pan recognizer. When paired with `DuoLeadingIconRail` (which
        /// sits outside `split.view`), installs on the lowest common ancestor of `SplitOpenContainerAnchor` and
        /// `split.view` so touches from the physical screen edge and across the collapsed rail reach the recognizer
        /// while remaining strictly inside the split container (never on `UIWindow` over presented modals).
        static func resolveOpenHost(
            for split: UISplitViewController,
            hasLeadingRail: Bool,
            containerAnchor: UIView?
        ) -> UIView {
            guard hasLeadingRail else { return split.view }
            if let anchor = containerAnchor,
               let lca = lowestCommonAncestor(anchor, split.view),
               !(lca is UIWindow) {
                return lca
            }
            if let parentView = split.parent?.view, !(parentView is UIWindow) {
                return parentView
            }
            if let superview = split.view.superview, !(superview is UIWindow) {
                return superview
            }
            return split.view
        }

        /// Exposes the installed open recognizer for unit tests inspecting gesture host wiring and delegate arbitration.
        var installedOpenRecognizer: UIPanGestureRecognizer? { open }

        private func install(on split: UISplitViewController) {
            // Never swap or detach recognizers mid-drag.
            guard drag == nil else { return }
            let targetOpenHost = Self.resolveOpenHost(
                for: split,
                hasLeadingRail: hasLeadingRail,
                containerAnchor: state.containerAnchor
            )
            if self.split === split, self.openHost === targetOpenHost, open != nil, close != nil {
                return
            }
            uninstall()
            self.split = split
            self.openHost = targetOpenHost
            let open = UIPanGestureRecognizer(target: self, action: #selector(moved(_:)))
            open.maximumNumberOfTouches = 1
            open.delegate = self
            let close = UIPanGestureRecognizer(target: self, action: #selector(moved(_:)))
            close.maximumNumberOfTouches = 1
            close.delegate = self
            targetOpenHost.addGestureRecognizer(open)
            split.view.addGestureRecognizer(close)
            self.open = open
            self.close = close
        }

        private func uninstall() {
            if let open { open.view?.removeGestureRecognizer(open) }
            if let close { close.view?.removeGestureRecognizer(close) }
            open = nil
            close = nil
            openHost = nil
            split = nil
        }

        private func shown(_ split: UISplitViewController) -> Bool { split.displayMode != .secondaryOnly }

        func gestureRecognizerShouldBegin(_ recognizer: UIGestureRecognizer) -> Bool {
            guard drags, drag == nil, !state.isAnimatingToggle,
                  let split, split.view.window != nil, split.presentedViewController == nil,
                  let pan = recognizer as? UIPanGestureRecognizer else { return false }
            if recognizer === open {
                // A page that can go back keeps its edge (SwipeBack); the column comes from its button there.
                // From the physical left edge across `DuoLeadingIconRail` and the leading seam of `split.view`.
                guard let splitView = split.view else { return false }
                let host = openHost ?? splitView
                let v = pan.velocity(in: host)
                let location = pan.location(in: host)
                let translation = pan.translation(in: host)
                let start = CGPoint(x: location.x - translation.x, y: location.y - translation.y)
                let splitFrame = splitView.convert(splitView.bounds, to: host)
                let startInSplit = host.convert(start, to: splitView)
                let sidewaysBlocks = start.x >= splitFrame.minX
                    && Self.sidewaysScrollerCanScrollLeft(at: startInSplit, in: splitView)
                let policy = SplitOpenGesturePolicy(
                    hasLeadingRail: hasLeadingRail,
                    railWidth: railWidth,
                    leadingInset: hasLeadingRail ? 0 : splitView.safeAreaInsets.left
                )
                return policy.shouldBegin(
                    start: start,
                    velocity: v,
                    splitFrameInHost: splitFrame,
                    sidebarShown: shown(split),
                    canGoBack: canGoBack(split),
                    sidewaysScrollerBlocks: sidewaysBlocks
                )
            }
            guard recognizer === close, shown(split) else { return false }
            let v = pan.velocity(in: split.view)
            // The divider handle band between sidebar and detail column: generous touch target centered on `line`.
            let line = split.primaryColumnWidth
            let x = pan.location(in: split.view).x - pan.translation(in: split.view).x
            let beside = state.fitsBeside ?? Self.beside(split)
            guard abs(v.x) > abs(v.y) * 1.5 else { return false }
            // In side-by-side mode, dragging either left (narrow/collapse) or right (widen) on the divider is allowed.
            if !beside, v.x >= 0 { return false }
            let grabHalf = max(Theme.Size.tapTarget / 2, Theme.Split.handleHitWidth / 2)
            return abs(x - line) <= grabHalf
        }

        /// The list's scroll, its rows' swipes and the page's own drags wait for ours to fail. The line's drag fails at the
        /// first move anywhere but on the line, or moving up and down; the edge's anywhere but at the screen's edge
        /// (`gestureRecognizerShouldBegin`). Without this the list's pan, or the page's, took the touch first.
        func gestureRecognizer(_ recognizer: UIGestureRecognizer, shouldBeRequiredToFailBy other: UIGestureRecognizer) -> Bool {
            guard drags, let split, recognizer === close || recognizer === open, other !== open, other !== close,
                  other is UIPanGestureRecognizer, let view = other.view else { return false }
            if recognizer === open {
                // Never delay other gestures when the sidebar is already open or when the detail stack can pop back.
                guard !shown(split), !canGoBack(split) else { return false }
                // The page's own swipe back (edge or iOS 26 full-content pop) is never made to wait.
                if other is UIScreenEdgePanGestureRecognizer || isInteractivePopGesture(other, in: split) {
                    return false
                }
                return view.isDescendant(of: split.view)
            }
            guard shown(split) else { return false }
            return view.isDescendant(of: split.view)
        }

        /// A page pushed in the detail column: its stack's swipe back owns the edge.
        private func canGoBack(_ split: UISplitViewController) -> Bool {
            guard let page = split.viewController(for: .secondary) else { return false }
            var queue: [UIViewController] = [page]
            while let next = queue.popLast() {
                if let nav = next as? UINavigationController, nav.viewControllers.count > 1, nav.view.window != nil { return true }
                queue.append(contentsOf: next.children)
            }
            return false
        }

        private func isInteractivePopGesture(_ recognizer: UIGestureRecognizer, in split: UISplitViewController) -> Bool {
            guard let page = split.viewController(for: .secondary) else { return false }
            var queue: [UIViewController] = [page]
            while let next = queue.popLast() {
                if let nav = next as? UINavigationController {
                    if recognizer === nav.interactivePopGestureRecognizer { return true }
                    if #available(iOS 26.0, *), recognizer === nav.interactiveContentPopGestureRecognizer { return true }
                }
                queue.append(contentsOf: next.children)
            }
            return false
        }

        private static func sidewaysScrollerCanScrollLeft(at point: CGPoint, in view: UIView) -> Bool {
            var hit = view.hitTest(point, with: nil)
            while let current = hit, current !== view {
                if let scroll = current as? UIScrollView, scroll.isScrollEnabled,
                   scroll.contentSize.width > scroll.bounds.width - scroll.adjustedContentInset.left - scroll.adjustedContentInset.right + 1,
                   scroll.contentOffset.x > -scroll.adjustedContentInset.left + 1 {
                    return true
                }
                hit = current.superview
            }
            return false
        }

        @objc private func moved(_ pan: UIPanGestureRecognizer) {
            guard let split else { return }
            let coordView = split.view.window ?? openHost ?? split.view
            switch pan.state {
            case .began: begin(split, opening: pan === open)
            case .changed: follow(pan.translation(in: coordView).x)
            case .ended: end(split, velocity: pan.velocity(in: coordView).x)
            case .cancelled, .failed: end(split, velocity: 0)
            default: break
            }
        }

        // MARK: The drag

        private func begin(_ split: UISplitViewController, opening: Bool) {
            guard let window = split.view.window, let root = window.rootViewController?.view else { return }
            // The pictures leave the capture layer out as a screenshot does: the bars in them, not the screenshot banner
            // (#9508), until the pictures are gone.
            ScreenshotBanner.beginReveal()
            // A picture of the frame already drawn still leaves them out: with bars in the layer, one after it updates.
            let fresh = ScreenshotBanner.hasLayers
            guard let screen = root.snapshotView(afterScreenUpdates: fresh),
                  let screenAgain = root.snapshotView(afterScreenUpdates: false) else {
                ScreenshotBanner.endReveal()
                return
            }
            let railSnapshot = opening && hasLeadingRail ? root.snapshotView(afterScreenUpdates: false) : nil
            let leadingSnapshot = root.snapshotView(afterScreenUpdates: false)
            let baseModel = SidebarDragResizeModel.current(
                hasLeadingRail: hasLeadingRail,
                railWidth: railWidth
            )
            let width = split.primaryColumnWidth > 0 ? split.primaryColumnWidth : baseModel.defaultWidth
            // Beside the page where it keeps its least width (`SplitPageMin`); elsewhere the column lies over the page.
            let beside = state.fitsBeside ?? Self.beside(split)
            let preDragSplitOrigin = max(0, split.view.convert(CGPoint.zero, to: window).x)
            let anchorOrigin = state.containerAnchor.map { max(0, $0.convert(CGPoint.zero, to: window).x) }

            state.dragging = true
            let overlay = UIView(frame: window.bounds)
            overlay.isUserInteractionEnabled = false
            overlay.clipsToBounds = true
            // Cover the window with the pre-drag snapshot while UIKit/SwiftUI perform their single layout transition.
            let cover = root.snapshotView(afterScreenUpdates: false)
            cover?.frame = overlay.bounds
            if let cover { overlay.addSubview(cover) }
            window.addSubview(overlay)

            let sidebarOrigin: CGFloat
            let collapsedSpan: CGFloat
            let columnSourceOrigin: CGFloat
            var afterColumnSnapshot: UIView?
            var afterPageSnapshot: UIView?

            if opening {
                // Out under the cover now: capture the expanded column as it is.
                UIView.performWithoutAnimation {
                    split.show(.primary)
                    split.view.layoutIfNeeded()
                }
                settle(true)
                window.layoutIfNeeded()
                let postOpenSplitOrigin = max(0, split.view.convert(CGPoint.zero, to: window).x)
                sidebarOrigin = anchorOrigin ?? (
                    hasLeadingRail
                        ? min(postOpenSplitOrigin, max(0, preDragSplitOrigin - railWidth))
                        : postOpenSplitOrigin
                )
                collapsedSpan = hasLeadingRail ? max(preDragSplitOrigin - sidebarOrigin, railWidth) : 0
                columnSourceOrigin = postOpenSplitOrigin
                afterColumnSnapshot = root.snapshotView(afterScreenUpdates: true)
            } else {
                sidebarOrigin = anchorOrigin ?? preDragSplitOrigin
                collapsedSpan = hasLeadingRail ? railWidth : 0
                columnSourceOrigin = preDragSplitOrigin
                if !beside {
                    // Over the page: capture the page without the column over it.
                    UIView.performWithoutAnimation {
                        split.hide(.primary)
                        split.view.layoutIfNeeded()
                    }
                    afterPageSnapshot = root.snapshotView(afterScreenUpdates: true)
                }
            }

            let geometry = SplitDragOverlayGeometry(
                totalWidth: window.bounds.width,
                sidebarOrigin: sidebarOrigin,
                sidebarWidth: width,
                collapsedSpan: collapsedSpan,
                beside: beside,
                opening: opening,
                hasLeadingRail: hasLeadingRail
            )
            let resizeModel = SidebarDragResizeModel(
                collapseThreshold: baseModel.collapseThreshold,
                defaultWidth: geometry.sidebarWidth,
                railWidth: geometry.collapsedSpan
            )

            cover?.removeFromSuperview()
            let page = Self.picture(afterPageSnapshot ?? screen, from: geometry.pageSourceRange, in: overlay)
            var dim: UIView?
            if !beside {
                let shade = UIView(frame: CGRect(
                    x: geometry.sidebarOrigin,
                    y: 0,
                    width: max(window.bounds.width - geometry.sidebarOrigin, 0),
                    height: window.bounds.height
                ))
                shade.backgroundColor = .black
                shade.alpha = 0
                shade.isUserInteractionEnabled = false
                overlay.addSubview(shade)
                dim = shade
            }
            var railPicture: Picture?
            if let railRange = geometry.railRange, let railSnapshot {
                railPicture = Self.picture(railSnapshot, from: railRange, in: overlay)
            }
            let columnSpan = min(geometry.sidebarWidth, max(0, window.bounds.width - columnSourceOrigin))
            let columnFrom = columnSourceOrigin...(columnSourceOrigin + max(columnSpan, 1))
            let column = Self.picture(afterColumnSnapshot ?? screenAgain, from: columnFrom, in: overlay)
            var leadingChrome: Picture?
            if let chromeRange = geometry.leadingChromeRange, let leadingSnapshot {
                leadingChrome = Self.picture(leadingSnapshot, from: chromeRange, in: overlay)
            }
            // Dark scrim + centered white `×` overlaid on the sidebar strip once dragged below `collapseThreshold`.
            let collapseScrim = UIView()
            collapseScrim.backgroundColor = UIColor.black.withAlphaComponent(Theme.Split.collapseScrim)
            collapseScrim.alpha = 0
            collapseScrim.isUserInteractionEnabled = false
            let xConfig = UIImage.SymbolConfiguration(pointSize: Theme.Split.collapseMarkSize, weight: .light)
            let collapseMark = UIImageView(image: UIImage(systemName: Theme.Icon.close, withConfiguration: xConfig))
            collapseMark.tintColor = .white
            collapseMark.contentMode = .center
            collapseMark.sizeToFit()
            collapseScrim.addSubview(collapseMark)
            overlay.addSubview(collapseScrim)

            let guide = UIView()
            guide.backgroundColor = UIColor.label.withAlphaComponent(0.28)
            guide.layer.cornerRadius = Theme.Split.handleCornerRadius
            guide.isUserInteractionEnabled = false
            overlay.addSubview(guide)

            let haptic = UIImpactFeedbackGenerator(style: .light)
            haptic.prepare()
            let initialLine = opening ? geometry.collapsedSpan : geometry.sidebarWidth
            let d = Drag(
                opening: opening,
                beside: beside,
                geometry: geometry,
                resizeModel: resizeModel,
                overlay: overlay,
                leadingChrome: leadingChrome,
                column: column,
                page: page,
                rail: railPicture,
                dim: dim,
                collapseScrim: collapseScrim,
                collapseMark: collapseMark,
                guide: guide,
                haptic: haptic,
                collapseArmed: false,
                line: initialLine
            )
            place(d)
            drag = d
        }

        private func follow(_ dx: CGFloat) {
            guard var d = drag else { return }
            let sample = d.resizeModel.sample(startWidth: d.geometry.sidebarWidth, dx: dx, opening: d.opening)
            d.line = sample.line
            if sample.collapseArmed != d.collapseArmed {
                d.collapseArmed = sample.collapseArmed
                d.haptic.impactOccurred()
                d.haptic.prepare()
                let targetAlpha: CGFloat = sample.collapseArmed ? 1 : 0
                let scale: CGFloat = sample.collapseArmed ? 1 : 0.82
                UIView.animate(withDuration: 0.16, delay: 0, options: [.beginFromCurrentState, .curveEaseOut]) {
                    d.collapseScrim.alpha = targetAlpha
                    d.collapseMark.transform = CGAffineTransform(scaleX: scale, y: scale)
                }
            }
            place(d)
            drag = d
        }

        private func end(_ split: UISplitViewController, velocity: CGFloat) {
            guard let d = drag else { return }
            let outcome = d.resizeModel.outcome(line: d.line, velocity: velocity, opening: d.opening, beside: d.beside)
            let shows: Bool
            let targetLine: CGFloat
            switch outcome {
            case .collapse(let landingLine):
                shows = false
                targetLine = landingLine
            case .expand:
                shows = true
                targetLine = d.resizeModel.defaultWidth
            }
            // Commit SwiftUI & UIKit layout ONCE under the snapshot overlay.
            if shows != (split.displayMode != .secondaryOnly) {
                UIView.performWithoutAnimation {
                    if shows { split.show(.primary) } else { split.hide(.primary) }
                    split.view.layoutIfNeeded()
                }
            } else {
                UIView.performWithoutAnimation {
                    split.view.layoutIfNeeded()
                }
            }
            state.dragging = false
            settle(shows)
            var settled = d
            settled.line = targetLine
            let distance = settled.line - d.line
            let fade = {
                UIView.animate(withDuration: Theme.Split.fade) {
                    d.overlay.alpha = 0
                } completion: { _ in
                    d.overlay.removeFromSuperview()
                    self.drag = nil
                    ScreenshotBanner.endReveal()
                }
            }
            // Reduce Motion: the line where it settles at once, no spring; the pictures only fade.
            guard !UIAccessibility.isReduceMotionEnabled else {
                place(settled)
                fade()
                return
            }
            UIView.animate(springDuration: Theme.Split.settle, bounce: 0, initialSpringVelocity: distance == 0 ? 0 : velocity / distance) {
                self.place(settled)
                if shows {
                    d.collapseScrim.alpha = 0
                }
            } completion: { _ in fade() }
        }

        /// Places every strip in window coordinates using `SplitDragOverlayGeometry`, keeping leading chrome
        /// (`0..<sidebarOrigin`) untouched while sliding the sidebar and crossfading the collapsed rail from `sidebarOrigin`.
        private func place(_ d: Drag) {
            let width = d.overlay.bounds.width
            let height = d.overlay.bounds.height
            let frame = d.geometry.frame(localLine: d.line)
            Self.draw(d.page, into: frame.pageTarget)
            if let dim = d.dim {
                dim.frame = CGRect(x: frame.dimX, y: 0, width: frame.dimWidth, height: height)
                dim.alpha = frame.dimAlpha
            }
            if let rail = d.rail, let railTarget = frame.railTarget {
                Self.draw(rail, into: railTarget)
                Self.slide(d.column, into: frame.columnTarget)
                rail.strip.alpha = frame.railAlpha
                d.column.strip.alpha = frame.columnAlpha
            } else if d.opening {
                Self.slide(d.column, into: frame.columnTarget)
                d.column.strip.alpha = frame.columnAlpha
            } else {
                Self.draw(d.column, into: frame.columnTarget)
                d.column.strip.alpha = frame.columnAlpha
            }
            if let leadingChrome = d.leadingChrome, let chromeTarget = frame.leadingChromeTarget {
                Self.draw(leadingChrome, into: chromeTarget)
            }
            d.collapseScrim.frame = CGRect(x: frame.scrimX, y: 0, width: frame.scrimWidth, height: height)
            d.collapseMark.center = CGPoint(x: frame.scrimX + frame.scrimWidth / 2, y: height / 2)
            let handleW = Theme.Split.handleWidth
            let handleH = Theme.Split.handleHeight
            d.guide.frame = CGRect(
                x: min(max(frame.dividerX + Theme.Space.xs, 0), width - handleW),
                y: (height - handleH) / 2,
                width: handleW,
                height: handleH
            )
        }

        /// Slides `p`'s slice into `into` at 1:1 scale with its trailing edge glued to `into.upperBound`
        /// so the sidebar never squishes horizontally while being dragged open from the collapsed rail.
        private static func slide(_ p: Picture, into: ClosedRange<CGFloat>) {
            let height = p.strip.superview?.bounds.height ?? 0
            let span = max(0, into.upperBound - into.lowerBound)
            p.strip.frame = CGRect(x: into.lowerBound, y: 0, width: span, height: height)
            p.image.transform = .identity
            let sourceWidth = max(p.from.upperBound - p.from.lowerBound, 1)
            let offsetX = span - sourceWidth - p.from.lowerBound
            p.image.frame = CGRect(x: offsetX, y: 0, width: p.image.bounds.width, height: height)
        }

        /// A strip of `overlay` showing `from` of the screen's picture, below the blur and the strips made before it.
        private static func picture(_ image: UIView, from: ClosedRange<CGFloat>, in overlay: UIView) -> Picture {
            let strip = UIView(frame: overlay.bounds)
            strip.clipsToBounds = true
            strip.isUserInteractionEnabled = false
            strip.addSubview(image)
            overlay.addSubview(strip)
            return Picture(strip: strip, image: image, from: from)
        }

        /// Draws `p`'s part of the screen into `into` (window points), stretched or squeezed across.
        private static func draw(_ p: Picture, into: ClosedRange<CGFloat>) {
            let height = p.strip.superview?.bounds.height ?? 0
            let span = into.upperBound - into.lowerBound
            p.strip.frame = CGRect(x: into.lowerBound, y: 0, width: span, height: height)
            let source = p.from.upperBound - p.from.lowerBound
            let scale = source > 0 ? max(span / source, 0.001) : 1
            p.image.transform = CGAffineTransform(scaleX: scale, y: 1)
            p.image.center = CGPoint(x: (p.image.bounds.width / 2 - p.from.lowerBound) * scale, y: height / 2)
        }

        /// The column beside the page, not over it.
        private static func beside(_ split: UISplitViewController) -> Bool {
            split.displayMode == .oneBesideSecondary || split.displayMode == .twoBesideSecondary
        }
    }
}

/// The list column's own Hide Sidebar, where the column is slid by a finger (`SplitColumnControl`): SwiftUI leaves out
/// the system's button with the split's own edge swipe, and the Separate layout's Agents list had no other way to fold
/// (#4206). Shown with it gone, the page's Show List and the chat's ‹ bring the list back. Nothing outside a split.
struct SplitHideListButton: View {
    @Environment(\.splitShowList) private var showList

    var body: some View {
        if let hide = showList?.hide {
            Button(action: hide) { Label("Hide Sidebar", systemImage: Theme.Icon.sidebar) }
                .accessibilityIdentifier("split-hide-list")
        }
    }
}

/// Pure geometry & opacity model for coordinated sidebar ↔ `DuoLeadingIconRail` transitions (`SplitColumnState.animateToggle`).
/// Drives one monotonic divider trajectory (`sidebarWidth` ↔ `railWidth`) so `NavigationSplitView` and `DuoLeadingIconRail`
/// never run competing animations, never display the icon rail beside a half-collapsed sidebar, and never double-reflow detail content.
nonisolated struct SplitRailTransitionGeometry: Equatable, Sendable {
    let totalWidth: CGFloat
    let sidebarWidth: CGFloat
    let railWidth: CGFloat
    let beside: Bool

    struct Frame: Equatable, Sendable {
        let dividerX: CGFloat
        let sidebarOffsetX: CGFloat
        let sidebarClipWidth: CGFloat
        let sidebarAlpha: CGFloat
        let railAlpha: CGFloat
        let detailLeadingX: CGFloat
        let beforeDetailAlpha: CGFloat
        let overlayDimAlpha: CGFloat
    }

    /// Fraction of divider travel closest to `railWidth` over which the full sidebar crossfades with `DuoLeadingIconRail`.
    static let crossfadeBand: CGFloat = 0.28

    /// Evaluates one frame at normalized progress `raw` in `0...1`.
    func frame(progress raw: CGFloat, expanding: Bool) -> Frame {
        let p = min(max(raw, 0), 1)
        let openFraction = expanding ? p : (1 - p)
        let effectiveRail = min(max(railWidth, 0), sidebarWidth)
        let span = max(sidebarWidth - effectiveRail, 1)
        let dividerX = effectiveRail + span * openFraction
        let sidebarOffsetX = dividerX - sidebarWidth
        let sidebarClipWidth = max(dividerX, 0)
        let railAlpha: CGFloat
        let sidebarAlpha: CGFloat
        if effectiveRail > 0 {
            railAlpha = openFraction >= Self.crossfadeBand ? 0 : (1 - openFraction / Self.crossfadeBand)
            sidebarAlpha = openFraction >= Self.crossfadeBand ? 1 : (openFraction / Self.crossfadeBand)
        } else {
            railAlpha = 0
            sidebarAlpha = 1
        }
        let detailLeadingX = beside ? dividerX : effectiveRail
        let beforeDetailAlpha: CGFloat = beside ? max(0, 1 - p * 2.5) : 0
        let overlayDimAlpha: CGFloat = beside ? 0 : Theme.Split.overDim * openFraction
        return Frame(
            dividerX: dividerX,
            sidebarOffsetX: sidebarOffsetX,
            sidebarClipWidth: sidebarClipWidth,
            sidebarAlpha: sidebarAlpha,
            railAlpha: railAlpha,
            detailLeadingX: detailLeadingX,
            beforeDetailAlpha: beforeDetailAlpha,
            overlayDimAlpha: overlayDimAlpha
        )
    }
}

/// A split's list column as UIKit has it (`SplitColumnControl`), read where it is needed, not observed: a drag redraws
/// nothing. `fitsBeside` reads the split's own size, as a turn lays it out: SwiftUI's geometry for the new size can come
/// after the split's own change of columns, and a list the turn put away was kept as closed (#4206).
final class SplitColumnState {
    /// A finger is moving the column: the split lays it over the page meanwhile, which is not its posture.
    var dragging = false
    weak var split: UISplitViewController?
    /// Anchor view mounted on `SplitNavigation.regularSplitContent` so `SplitColumnControl` can locate the common
    /// ancestor enclosing both `DuoLeadingIconRail` and `split.view`.
    weak var containerAnchor: UIView?
    private var containerAnchorObserverID: ObjectIdentifier?
    private var containerAnchorObserver: (() -> Void)?

    /// Registers an owner-tagged observer fired when `containerAnchor` attaches or detaches.
    func setContainerAnchorObserver(owner: AnyObject, _ handler: @escaping () -> Void) {
        containerAnchorObserverID = ObjectIdentifier(owner)
        containerAnchorObserver = handler
    }

    /// Clears the container-anchor observer only when `owner` is still the active registrant so an outgoing
    /// `SplitColumnControl.Control` cannot wipe out a replacement controller's callback during SwiftUI rebuilds.
    func clearContainerAnchorObserver(owner: AnyObject) {
        guard containerAnchorObserverID == ObjectIdentifier(owner) else { return }
        containerAnchorObserverID = nil
        containerAnchorObserver = nil
    }

    func notifyContainerAnchorChanged() {
        containerAnchorObserver?()
    }
    /// Quantized, echo-guarded, and transition-latched top safe-area padding state (`SplitNavigation`, #12777).
    /// Lazy so constructing `SplitColumnState` as a `@State` initial value stays trivial (P3).
    lazy var topPad = SplitTopPadState()
    private weak var observedTransition: AnyObject?
    private var toggleOverlay: UIView?
    private var toggleGeneration = 0
    private var toggleRevealingBanner = false

    /// True while `animateToggle` owns a full-window transition overlay.
    @MainActor var isAnimatingToggle: Bool { toggleOverlay != nil }

    /// Pure gate selecting the coordinated single-commit GPU transition when collapsing/expanding a split paired with `DuoLeadingIconRail`.
    nonisolated static func shouldUseCoordinatedToggle(
        hasLeadingRail: Bool,
        reduceMotion: Bool,
        hasSplit: Bool
    ) -> Bool {
        hasLeadingRail && !reduceMotion && hasSplit
    }

    /// Cancels any in-flight coordinated toggle overlay cleanly (e.g. rapid double-tap).
    @MainActor func cancelToggleAnimation() {
        toggleGeneration &+= 1
        toggleOverlay?.removeFromSuperview()
        toggleOverlay = nil
        if toggleRevealingBanner {
            toggleRevealingBanner = false
            ScreenshotBanner.endReveal()
        }
    }

    /// Coordinates a sidebar ↔ `DuoLeadingIconRail` toggle as ONE single non-animated SwiftUI/UIKit layout commit
    /// underneath a GPU-composited spring transition, eliminating competing `HStack`/`UISplitViewController` animations,
    /// mid-transition rail+sidebar overlap, and final-frame detail text reflow stutter.
    @MainActor func animateToggle(toShow: Bool, railWidth: CGFloat, commit: @escaping () -> Void) {
        cancelToggleAnimation()
        guard let split, let window = split.view.window, let root = window.rootViewController?.view else {
            var t = Transaction()
            t.disablesAnimations = true
            withTransaction(t) { commit() }
            return
        }

        let bounds = window.bounds
        let sidebarWidth = max(split.primaryColumnWidth > 0 ? split.primaryColumnWidth : SplitColumns.listWidth, railWidth)
        let beside = fitsBeside ?? (split.displayMode == .oneBesideSecondary || split.displayMode == .twoBesideSecondary)
        let geometry = SplitRailTransitionGeometry(
            totalWidth: bounds.width,
            sidebarWidth: sidebarWidth,
            railWidth: railWidth,
            beside: beside
        )

        ScreenshotBanner.beginReveal()
        toggleRevealingBanner = true
        let fresh = ScreenshotBanner.hasLayers
        guard let beforePrimary = root.snapshotView(afterScreenUpdates: fresh),
              let beforeSecondary = root.snapshotView(afterScreenUpdates: false) else {
            cancelToggleAnimation()
            var t = Transaction()
            t.disablesAnimations = true
            withTransaction(t) { commit() }
            return
        }

        // Cover the window with the exact pre-transition frame while SwiftUI + UIKit settle once underneath.
        let overlay = UIView(frame: bounds)
        overlay.isUserInteractionEnabled = false
        overlay.clipsToBounds = true
        beforePrimary.frame = bounds
        overlay.addSubview(beforePrimary)
        window.addSubview(overlay)
        toggleOverlay = overlay
        toggleGeneration &+= 1
        let generation = toggleGeneration

        // Single non-animated commit: `HStack` + `UISplitViewController` settle to their final frames in one pass.
        UIView.performWithoutAnimation {
            var t = Transaction()
            t.disablesAnimations = true
            withTransaction(t) { commit() }
            if toShow { split.show(.primary) } else { split.hide(.primary) }
            window.layoutIfNeeded()
        }

        // Capture post-commit SwiftUI + UIKit render on the next main-loop tick once `HStack` has laid out `DuoLeadingIconRail`.
        DispatchQueue.main.async { [weak self] in
            guard let self, self.toggleGeneration == generation, let overlay = self.toggleOverlay else { return }
            guard let afterPrimary = root.snapshotView(afterScreenUpdates: true),
                  let afterSecondary = root.snapshotView(afterScreenUpdates: false) else {
                self.cancelToggleAnimation()
                return
            }

            let start = geometry.frame(progress: 0, expanding: toShow)
            let end = geometry.frame(progress: 1, expanding: toShow)
            let height = bounds.height
            let width = bounds.width

            beforePrimary.removeFromSuperview()

            // 1. Post-commit detail region: anchored at its final screen coordinates while its leading clip sweeps
            // monotonically from `start.detailLeadingX` to `end.detailLeadingX` (never shrinking below initial width).
            let detailClip = UIView(frame: CGRect(x: start.detailLeadingX, y: 0, width: max(width - start.detailLeadingX, 0), height: height))
            detailClip.clipsToBounds = true
            let afterDetail = afterSecondary
            afterDetail.frame = CGRect(x: -start.detailLeadingX, y: 0, width: width, height: height)
            detailClip.addSubview(afterDetail)
            overlay.addSubview(detailClip)

            // 1b. Pre-commit detail snapshot strictly clipped to `start.detailLeadingX...width` so it never exposes
            // old sidebar pixels as `detailClip` sweeps left during collapse; fades out quickly over `afterDetail`.
            var beforeDetailClip: UIView?
            if beside {
                let clip = UIView(frame: CGRect(x: start.detailLeadingX, y: 0, width: max(width - start.detailLeadingX, 0), height: height))
                clip.clipsToBounds = true
                let oldDetail = beforeSecondary
                oldDetail.frame = CGRect(x: -start.detailLeadingX, y: 0, width: width, height: height)
                clip.addSubview(oldDetail)
                clip.alpha = start.beforeDetailAlpha
                overlay.addSubview(clip)
                beforeDetailClip = clip
            }

            // Optional overlay dimming scrim for portrait overlay mode (`!beside`).
            var dimView: UIView?
            if !beside {
                let dim = UIView(frame: bounds)
                dim.backgroundColor = .black
                dim.alpha = start.overlayDimAlpha
                overlay.addSubview(dim)
                dimView = dim
            }

            // 2. Collapsed rail slot (`0...railWidth`): pre-positioned pixel-exact over the final rail frame.
            let railClip = UIView(frame: CGRect(x: 0, y: 0, width: railWidth, height: height))
            railClip.clipsToBounds = true
            let railSnapshot = toShow ? beforePrimary : afterPrimary
            railSnapshot.frame = bounds
            railClip.addSubview(railSnapshot)
            railClip.alpha = start.railAlpha
            overlay.addSubview(railClip)

            // 3. Full sidebar slot (`0...dividerX`): slides left/right smoothly with its trailing edge glued to `dividerX`.
            let sidebarClip = UIView(frame: CGRect(x: 0, y: 0, width: start.sidebarClipWidth, height: height))
            sidebarClip.clipsToBounds = true
            let sidebarSnapshot = toShow ? afterPrimary : beforePrimary
            sidebarSnapshot.frame = CGRect(x: start.sidebarOffsetX, y: 0, width: width, height: height)
            sidebarClip.addSubview(sidebarSnapshot)
            sidebarClip.alpha = start.sidebarAlpha
            overlay.addSubview(sidebarClip)

            let duration = Theme.Split.settle
            // Primary monotonic spring for divider, sidebar slide, detail clip reveal, and overlay dim.
            UIView.animate(springDuration: duration, bounce: 0) {
                detailClip.frame = CGRect(x: end.detailLeadingX, y: 0, width: max(width - end.detailLeadingX, 0), height: height)
                afterDetail.frame = CGRect(x: -end.detailLeadingX, y: 0, width: width, height: height)
                sidebarClip.frame = CGRect(x: 0, y: 0, width: end.sidebarClipWidth, height: height)
                sidebarSnapshot.frame = CGRect(x: end.sidebarOffsetX, y: 0, width: width, height: height)
                dimView?.alpha = end.overlayDimAlpha
            } completion: { [weak self] _ in
                guard let self, self.toggleGeneration == generation else { return }
                self.cancelToggleAnimation()
            }

            // Crossfade old detail out quickly while the divider moves so text settles with zero end-of-animation snap.
            if let beforeDetailClip {
                UIView.animate(withDuration: duration * 0.42, delay: 0, options: [.curveEaseOut]) {
                    beforeDetailClip.alpha = end.beforeDetailAlpha
                }
            }

            // Crossfade rail ↔ sidebar strictly within the narrow band closest to `railWidth` so rail and half-sidebar never overlap.
            let fadeDuration = duration * 0.36
            let fadeDelay = toShow ? 0 : duration * 0.56
            UIView.animate(withDuration: fadeDuration, delay: fadeDelay, options: [.curveEaseInOut]) {
                railClip.alpha = end.railAlpha
                sidebarClip.alpha = end.sidebarAlpha
            }
        }
    }

    /// The page beside the column is at least its least width at the split's size now (`SplitColumns.fitsBeside`); nil
    /// before the split is laid out.
    @MainActor var fitsBeside: Bool? {
        guard let width = split?.view.bounds.width, width > 0 else { return nil }
        return SplitColumns.fitsBeside(width: width)
    }

    /// Active transition coordinator on any `UINavigationController` inside the detail column (including an interactive
    /// back-swipe under `_UINavigationParallaxTransition`). Nil when settled.
    @MainActor var detailTransitionCoordinator: (any UIViewControllerTransitionCoordinator)? {
        guard let split, let page = split.viewController(for: .secondary) else { return nil }
        var queue: [UIViewController] = [page]
        while let next = queue.popLast() {
            if let nav = next as? UINavigationController, let coordinator = nav.transitionCoordinator { return coordinator }
            queue.append(contentsOf: next.children)
        }
        return nil
    }

    /// True while a detail navigation transition (such as an interactive pop) is in progress.
    @MainActor var detailTransitioning: Bool { detailTransitionCoordinator != nil }

    /// Schedules `onSettled` once after the current detail navigation transition finishes or cancels.
    @MainActor func whenDetailSettled(_ onSettled: @escaping @MainActor () -> Void) {
        guard let coordinator = detailTransitionCoordinator else { return }
        let token = coordinator as AnyObject
        guard observedTransition !== token else { return }
        observedTransition = token
        coordinator.animate(alongsideTransition: nil) { [weak self] _ in
            DispatchQueue.main.async {
                guard let self else { return }
                self.observedTransition = nil
                onSettled()
            }
        }
    }
}
#endif
