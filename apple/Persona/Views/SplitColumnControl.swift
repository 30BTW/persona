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
/// Pure geometry, clamping, threshold, and release rules for Moshi-style sidebar divider dragging:
/// - Dragging the divider right/left resizes the sidebar smoothly across `0...maxWidth`.
/// - Crossing below `collapseThreshold` arms collapse (dimmed scrim + centered white `×` + light haptic).
/// - Dragging back above `collapseThreshold` before release disarms collapse and restores normal sidebar appearance.
/// - Releasing while collapse-armed (or after a fast leftward fling) collapses smoothly; releasing above threshold
///   clamps and remembers the new width in `minWidth...maxWidth`.
nonisolated struct SidebarDragResizeModel: Equatable, Sendable {
    let minWidth: CGFloat
    let maxWidth: CGFloat
    let collapseThreshold: CGFloat
    let defaultWidth: CGFloat
    let railWidth: CGFloat

    enum Outcome: Equatable, Sendable {
        case collapse(landingLine: CGFloat)
        case resize(width: CGFloat)
    }

    struct DragSample: Equatable, Sendable {
        let line: CGFloat
        let collapseArmed: Bool
        let scrimAlpha: CGFloat
    }

    /// Evaluates one frame during a divider drag (`startWidth + dx`), clamped to `[0, maxWidth]`.
    func sample(startWidth: CGFloat, dx: CGFloat, opening: Bool) -> DragSample {
        let raw = (opening ? railWidth : startWidth) + dx
        let line = min(maxWidth, max(railWidth, raw))
        let armed = !opening && line < collapseThreshold
        return DragSample(
            line: line,
            collapseArmed: armed,
            scrimAlpha: armed ? Theme.Split.collapseScrim : 0
        )
    }

    /// Resolves the final settled outcome when the finger lifts at `line` and horizontal `velocity`.
    func outcome(line: CGFloat, velocity: CGFloat, opening: Bool, beside: Bool) -> Outcome {
        if opening {
            let opens = abs(velocity) > Theme.Split.fling
                ? velocity > 0
                : line > (railWidth + defaultWidth) / 2
            return opens ? .resize(width: clamped(defaultWidth)) : .collapse(landingLine: railWidth)
        }
        if !beside {
            let shows = abs(velocity) > Theme.Split.fling ? velocity > 0 : line >= collapseThreshold
            return shows ? .resize(width: clamped(line)) : .collapse(landingLine: railWidth)
        }
        if velocity < -Theme.Split.fling || line < collapseThreshold {
            return .collapse(landingLine: railWidth)
        }
        return .resize(width: clamped(line))
    }

    func clamped(_ width: CGFloat) -> CGFloat {
        min(maxWidth, max(minWidth, width.rounded()))
    }

    @MainActor static func current(containerWidth: CGFloat, hasLeadingRail: Bool = false, railWidth: CGFloat = 0) -> Self {
        let isPad = UIDevice.current.userInterfaceIdiom == .pad
        let minW = isPad ? Theme.Split.padWidthMin : Theme.Split.phoneWidthMin
        let rawMax = isPad ? Theme.Split.padWidthMax : Theme.Split.phoneWidthMax
        let pageMin = SplitColumns.pageMinWidth
        let maxW = containerWidth > 0 ? max(minW, min(rawMax, containerWidth - pageMin)) : rawMax
        let threshold = isPad ? Theme.Split.padCollapseThreshold : Theme.Split.phoneCollapseThreshold
        let defW = isPad ? Theme.Size.sidebar : Theme.Size.sidebarPhone
        return Self(
            minWidth: minW,
            maxWidth: maxW,
            collapseThreshold: threshold,
            defaultWidth: defW,
            railWidth: hasLeadingRail ? railWidth : 0
        )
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
    /// Called once when a drag resizes the sidebar and settles open at a new preferred width.
    var onWidthChange: ((CGFloat) -> Void)? = nil
    /// Where a drag left the column, shown or not, for the split's visibility (it is there already: no animation).
    var settle: (Bool) -> Void

    func makeUIViewController(context: Context) -> Control { Control() }

    func updateUIViewController(_ control: Control, context: Context) {
        control.drags = drags
        control.hasLeadingRail = hasLeadingRail
        control.railWidth = railWidth
        control.state = state
        control.onWidthChange = onWidthChange
        control.settle = settle
        control.apply()
    }

    final class Control: UIViewController, UIGestureRecognizerDelegate {
        var drags = false
        var hasLeadingRail = false
        var railWidth: CGFloat = 0
        var state = SplitColumnState()
        var onWidthChange: ((CGFloat) -> Void)?
        var settle: (Bool) -> Void = { _ in }
        private weak var split: UISplitViewController?
        private var open: UIPanGestureRecognizer?
        private var close: UIPanGestureRecognizer?
        private var drag: Drag?

        /// A drag under way: where the line between the column and the page is, over pictures of the screen.
        private struct Drag {
            let opening: Bool
            /// The column settles beside the page; else over it, the page staying where it is.
            let beside: Bool
            /// The column's width when the drag began.
            let width: CGFloat
            let resizeModel: SidebarDragResizeModel
            /// Over the window, the pictures and the blur over them.
            let overlay: UIView
            let column: Picture
            let page: Picture
            /// Over the page where the column lies over it: the system's dimming, as far as the column is out.
            let dim: UIView?
            /// Dark translucent scrim + centered white `×` shown over the sidebar strip when dragged below threshold.
            let collapseScrim: UIView
            let collapseMark: UIImageView
            /// On the line, over the divider, subtle pill handle / hairline.
            let guide: UIView
            let haptic: UIImpactFeedbackGenerator
            var collapseArmed: Bool
            var line: CGFloat
        }

        /// A part of a picture of the screen (`from`, window points), drawn into a strip of the window.
        private struct Picture {
            let strip: UIView
            var image: UIView
            let from: ClosedRange<CGFloat>
        }

        override func loadView() {
            view = UIView()
            view.isUserInteractionEnabled = false
        }

        override func didMove(toParent parent: UIViewController?) {
            super.didMove(toParent: parent)
            if parent == nil { uninstall() } else { apply() }
        }

        override func viewWillLayoutSubviews() {
            super.viewWillLayoutSubviews()
            apply()
        }

        func apply() {
            guard let split = splitViewController else { return }
            install(on: split)
            state.split = split
            // The split's own edge swipe laid the column over the page and left its state unkept: ours replaces it.
            if split.presentsWithGesture == drags { split.presentsWithGesture = !drags }
        }

        // MARK: Gestures

        private func install(on split: UISplitViewController) {
            guard self.split !== split else { return }
            uninstall()
            self.split = split
            let open = UIPanGestureRecognizer(target: self, action: #selector(moved(_:)))
            open.maximumNumberOfTouches = 1
            open.delegate = self
            let close = UIPanGestureRecognizer(target: self, action: #selector(moved(_:)))
            close.maximumNumberOfTouches = 1
            close.delegate = self
            split.view.addGestureRecognizer(open)
            split.view.addGestureRecognizer(close)
            self.open = open
            self.close = close
        }

        private func uninstall() {
            if let open { open.view?.removeGestureRecognizer(open) }
            if let close { close.view?.removeGestureRecognizer(close) }
            open = nil
            close = nil
            split = nil
        }

        private func shown(_ split: UISplitViewController) -> Bool { split.displayMode != .secondaryOnly }

        func gestureRecognizerShouldBegin(_ recognizer: UIGestureRecognizer) -> Bool {
            guard drags, drag == nil, let split, split.view.window != nil, let pan = recognizer as? UIPanGestureRecognizer else { return false }
            if recognizer === open {
                // A page that can go back keeps its edge (SwipeBack); the column comes from its button there.
                // From the window's leading edge (or right edge of DuoLeadingIconRail), to the right.
                let v = pan.velocity(in: split.view)
                let x = pan.location(in: split.view).x - pan.translation(in: split.view).x
                let openEdge = hasLeadingRail ? Theme.Size.tapTarget : Theme.Size.tapTarget / 2
                return !shown(split) && x <= openEdge && v.x > 0 && abs(v.x) > abs(v.y) * 1.5 && !canGoBack(split)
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
            guard let split, recognizer === close || recognizer === open, other !== open, other !== close,
                  other is UIPanGestureRecognizer, let view = other.view else { return false }
            // The page's own swipe back is not made to wait: where it can go back, ours does not begin at all.
            if recognizer === open, other is UIScreenEdgePanGestureRecognizer { return false }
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

        @objc private func moved(_ pan: UIPanGestureRecognizer) {
            guard let split else { return }
            switch pan.state {
            case .began: begin(split, opening: pan === open)
            case .changed: follow(pan.translation(in: split.view).x)
            case .ended: end(split, velocity: pan.velocity(in: split.view).x)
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
            let width = split.primaryColumnWidth > 0 ? split.primaryColumnWidth : SplitColumns.listWidth
            let full = 0...window.bounds.width
            // Beside the page where it keeps its least width (`SplitPageMin`); elsewhere the column lies over the page.
            let beside = state.fitsBeside ?? Self.beside(split)
            let resizeModel = SidebarDragResizeModel.current(
                containerWidth: window.bounds.width,
                hasLeadingRail: hasLeadingRail,
                railWidth: railWidth
            )
            state.dragging = true
            let overlay = UIView(frame: window.bounds)
            overlay.isUserInteractionEnabled = false
            overlay.clipsToBounds = true
            window.addSubview(overlay)
            // The screen as it is, first, over whatever changes under it.
            var page = Self.picture(screen, from: opening || !beside ? full : width...full.upperBound, in: overlay)
            var dim: UIView?
            if !beside {
                let shade = UIView(frame: overlay.bounds)
                shade.backgroundColor = .black
                shade.alpha = 0
                shade.isUserInteractionEnabled = false
                overlay.addSubview(shade)
                dim = shade
            }
            var column = Self.picture(screenAgain, from: 0...width, in: overlay)
            if opening {
                // Out under the pictures now: the column's picture is then of the column as it is.
                UIView.performWithoutAnimation {
                    split.show(.primary)
                    split.view.layoutIfNeeded()
                }
                settle(true)
                if let now = root.snapshotView(afterScreenUpdates: true) { Self.swap(&column, to: now) }
            } else if !beside {
                // Over the page: the page's picture without the column over it.
                UIView.performWithoutAnimation {
                    split.hide(.primary)
                    split.view.layoutIfNeeded()
                }
                if let now = root.snapshotView(afterScreenUpdates: true) { Self.swap(&page, to: now) }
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
            let initialLine = opening ? resizeModel.railWidth : width
            let d = Drag(
                opening: opening,
                beside: beside,
                width: width,
                resizeModel: resizeModel,
                overlay: overlay,
                column: column,
                page: page,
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
            let sample = d.resizeModel.sample(startWidth: d.width, dx: dx, opening: d.opening)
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
            case .resize(let settledWidth):
                shows = true
                targetLine = settledWidth
            }
            // Commit SwiftUI & UIKit layout ONCE under the snapshot overlay.
            if shows {
                onWidthChange?(targetLine)
            }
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

        /// The pictures where the line is: the column's from the window's leading edge to the line; the page's from the
        /// line to the trailing edge beside the column, the whole window under it.
        private func place(_ d: Drag) {
            let width = d.overlay.bounds.width
            let height = d.overlay.bounds.height
            Self.draw(d.page, into: d.beside ? d.line...max(d.line, width) : 0...width)
            d.dim?.alpha = d.width > 0 ? Theme.Split.overDim * min(1, d.line / d.width) : 0
            Self.draw(d.column, into: 0...d.line)
            d.collapseScrim.frame = CGRect(x: 0, y: 0, width: max(d.line, 0), height: height)
            d.collapseMark.center = CGPoint(x: max(d.line, 0) / 2, y: height / 2)
            let handleW = Theme.Split.handleWidth
            let handleH = Theme.Split.handleHeight
            d.guide.frame = CGRect(
                x: min(max(d.line + Theme.Space.xs, 0), width - handleW),
                y: (height - handleH) / 2,
                width: handleW,
                height: handleH
            )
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

        /// The same part of a newer picture of the screen.
        private static func swap(_ p: inout Picture, to image: UIView) {
            image.transform = p.image.transform
            image.bounds = p.image.bounds
            image.center = p.image.center
            p.strip.addSubview(image)
            p.image.removeFromSuperview()
            p.image = image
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
        let railAlpha: CGFloat = openFraction >= Self.crossfadeBand ? 0 : (1 - openFraction / Self.crossfadeBand)
        let sidebarAlpha: CGFloat = openFraction >= Self.crossfadeBand ? 1 : (openFraction / Self.crossfadeBand)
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
    /// Quantized, echo-guarded, and transition-latched top safe-area padding state (`SplitNavigation`, #12777).
    /// Lazy so constructing `SplitColumnState` as a `@State` initial value stays trivial (P3).
    lazy var topPad = SplitTopPadState()
    private weak var observedTransition: AnyObject?
    private var toggleOverlay: UIView?
    private var toggleGeneration = 0
    private var toggleRevealingBanner = false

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
