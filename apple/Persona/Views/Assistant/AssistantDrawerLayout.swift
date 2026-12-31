import BeautifulUI
import PersonaKit
import SwiftUI
import UIKit
import PersonaWire
#if os(iOS) && canImport(PersonaNavigationSchedules)
import PersonaNavigationSchedules
#endif

/// How far the Persona tab's sidebar is out (0 closed … 1 open). Its own object so following the finger only redraws
/// the page's motion modifier (offset, scale, opacities) and moves two UIKit views, never the conversation or the sidebar.
@Observable final class AssistantDrawer {
    var progress: CGFloat = 0 {
        didSet {
            let nowOut = progress > 0
            if nowOut != isOut {
                isOut = nowOut
                if nowOut { onWillRevealSidebar?() }
            }
            applyToUIKit()
        }
    }
    /// Out at all: changes only when the sidebar starts to come out or is fully back, so views that only care
    /// whether it is out (the sidebar clearing its search) do not redraw on every frame of a drag.
    private(set) var isOut = false
    /// Invoked synchronously when `isOut` flips from `false` to `true` so `DrawerSidebarHost` can flush any pending
    /// closed-state `rootView` update right before the sidebar becomes visible (#48751).
    @ObservationIgnored var onWillRevealSidebar: (() -> Void)?
    /// The sidebar's width, measured by `AssistantDrawerLayout`.
    @ObservationIgnored var width: CGFloat = 300 {
        didSet { if inPlace, width != oldValue { applyToUIKit() } }
    }
    /// Under iPhone Duo's side bars (`shellRailEdge`) the page stays where it is and the sidebar comes in over it from
    /// the leading edge (#3755): the shell's pages hold navigation controllers, and moved sideways under those bars they
    /// lay their pages out again on every frame. Set by `AssistantDrawerLayout`.
    @ObservationIgnored var inPlace = false {
        didSet { if inPlace != oldValue { applyToUIKit() } }
    }
    @ObservationIgnored var history = false
    @ObservationIgnored var reduceMotion = false
    @ObservationIgnored var dragStart: CGFloat = 0
    /// The tab bar fades out as the sidebar comes out (it would sit over the sidebar's bottom row and repeat its Settings).
    /// Faded, not hidden: hiding it changes the page's safe area, and the whole conversation was laid out again on the
    /// first frame of every drag and the last of every close (20–40 ms each, sampled). Set by `DrawerTabBarProbe`.
    @ObservationIgnored weak var tabBar: UITabBar? {
        didSet { applyToUIKit() }
    }
    /// The sidebar's own hosting view (`DrawerSidebarHost`): lifted vertically here, hidden while closed.
    @ObservationIgnored weak var sidebarView: UIView? {
        didSet { applyToUIKit() }
    }
    /// The screen's own bottom inset (the home indicator) without the tab bar: the sidebar reaches down to it.
    var screenBottom: CGFloat = 0
    /// A settle's animation is running: the sidebar is hidden when it ends, not when it starts.
    @ObservationIgnored private var settling = false

    var isOpen: Bool { isOut }

    /// The UIKit side of the progress: the tab bar fades and the stationary sidebar lifts slightly. Inside `settle`
    /// they animate with UIKit, on the same spring as the page.
    func applyToUIKit() {
        if let tabBar {
            // The bar's own container, when it holds only the bar: the tab bar controller sets the bar's alpha back to
            // 1 whenever SwiftUI refreshes the tab bar's visibility (a launch with the sidebar out showed it again).
            let fading = tabBar.superview.flatMap { $0.subviews == [tabBar] ? $0 : nil } ?? tabBar
            let alpha = 1 - progress
            if fading.alpha != alpha { fading.alpha = alpha }
            tabBar.isUserInteractionEnabled = progress == 0
            tabBar.accessibilityElementsHidden = progress > 0
        }
        if let sidebarView {
            if history {
                // Only the glass and its contents move. The transcript and its content offset remain stationary.
                let distance = reduceMotion ? 0 : (1 - progress) * Theme.PhoneChats.historyLead
                sidebarView.transform = CGAffineTransform(translationX: -distance, y: 0)
                sidebarView.alpha = progress
                sidebarView.accessibilityViewIsModal = progress > 0
            } else if inPlace {
                // Over the page, which stays (iPhone Duo's side bars): in from the leading edge, under the finger.
                sidebarView.transform = CGAffineTransform(translationX: -(1 - progress) * width, y: 0)
            } else {
                // The page is the upper sheet: sliding it away uncovers a sidebar that is already underneath.
                // Keep every horizontal position and the text size fixed; only a subtle vertical lift adds depth.
                sidebarView.transform = CGAffineTransform(translationX: 0, y: (1 - progress) * Theme.Motion.drawerLift)
            }
            let hidden = progress == 0 && !settling
            if !history {
                if inPlace {
                    // Opaque throughout the slide. The history layer, in contrast, fades over a fixed page.
                    UIView.performWithoutAnimation { sidebarView.alpha = hidden ? 0 : 1 }
                } else {
                    sidebarView.alpha = hidden ? 0 : 1
                }
            }
            sidebarView.isHidden = hidden
            sidebarView.accessibilityElementsHidden = hidden || progress == 0
        }
    }

    /// `velocity`: the finger's, in points per second, when a drag lets go (the spring carries on at that speed).
    func open(velocity: CGFloat = 0) {
        UIApplication.shared.sendAction(#selector(UIResponder.resignFirstResponder), to: nil, from: nil, for: nil)
        settle(at: 1, velocity: velocity)
    }

    func close(velocity: CGFloat = 0) { settle(at: 0, velocity: velocity) }

    /// A drag took hold: the finger takes over where the page is (even mid-animation).
    func dragBegan() {
        dragStart = progress
        if progress == 0 {
            UIApplication.shared.sendAction(#selector(UIResponder.resignFirstResponder), to: nil, from: nil, for: nil)
        }
    }

    /// The finger is `x` points to the right of where the drag took hold. Straight to the value: no animation.
    func drag(_ x: CGFloat) {
        var t = Transaction()
        t.disablesAnimations = true
        withTransaction(t) { progress = min(1, max(0, dragStart + x / max(width, 1))) }
    }

    /// The finger let go at `velocity` points per second; returns whether it settles open.
    @discardableResult func letGo(velocity: CGFloat) -> Bool {
        let opens = Self.settlesOpen(progress: progress, velocity: velocity, width: max(width, 1))
        if opens {
            if dragStart == 0 { Haptics.tap() }
            open(velocity: velocity)
        } else {
            close(velocity: velocity)
        }
        return opens
    }

    private func settle(at target: CGFloat, velocity: CGFloat) {
        let way = (target - progress) * max(width, 1)
        let share = abs(way) > 1 ? max(0, Double(velocity / way)) : 0
        let motion = Theme.Motion.drawer(velocity: share)
        #if DEBUG && os(iOS)
        DrawerProbe.note("settle", ["from": Double(progress), "to": Double(target), "share": share])
        #endif
        #if DEBUG
        ShellTrace.shared.note("drawer \(target == 0 ? "close" : "open")")
        #endif
        if history && reduceMotion {
            settling = false
            UIView.performWithoutAnimation { progress = target }
            return
        }
        // The same spring for the tab bar and the sidebar (UIKit) as for the page (SwiftUI).
        settling = true
        UIView.animate(motion) {
            withAnimation(motion) { progress = target }
        } completion: { [weak self] in
            guard let self else { return }
            settling = false
            applyToUIKit()
        }
    }

    /// Where a drag lets go, like the system's back swipe: a flick goes its way, otherwise past half way (counting a
    /// little of where it is heading) opens. `velocity` in points per second.
    nonisolated static func settlesOpen(progress: CGFloat, velocity: CGFloat, width: CGFloat) -> Bool {
        SwipeRelease.goes(progress: progress, velocity: velocity, width: width)
    }

    /// Whether a touch that has moved `dx`, `dy` from where it went down is the drawer's: within 45° of horizontal
    /// (a thumb's slant; vertical scrolls are steeper), and while closed only to the right.
    nonisolated static func takes(dx: CGFloat, dy: CGFloat, isOpen: Bool) -> Bool {
        abs(dx) > abs(dy) && (isOpen || dx > 0)
    }
}

/// The sidebar under the page: the foreground page slides to the right, uncovering the stationary sidebar with a slight
/// vertical lift. The page stays as a rounded card at the edge (a tap on it, or a drag back, closes). Dragging to the right
/// anywhere on the page opens it (`DrawerPan`). Under iPhone Duo's side bars the page stays where it is, dimmed, and the
/// sidebar slides in over it instead (`AssistantDrawer.inPlace`, #3755).
///
/// The sidebar stays built while closed (hidden): building it on the first frame of a drag was most of that frame.
/// While the finger moves only `DrawerPageMotion` reads the progress (the sidebar and the tab bar are moved by UIKit,
/// `AssistantDrawer.applyToUIKit`), and it changes nothing but transforms and opacities: the corners, shadow and edge
/// line are fixed shapes faded in, not redrawn per frame. docs/operations/testing.md「Sidebar dragging」has the numbers.
struct AssistantDrawerLayout<Sidebar: View, Page: View>: View {
    let drawer: AssistantDrawer
    /// The page is at its root (nothing pushed): only then does a drag open the sidebar.
    var enabled: Bool
    /// Behind the sidebar: the system's grouped gray, or the shell's near-white (docs/apple/ios.md「New shell」).
    var backdrop: Color = Color(.secondarySystemBackground)
    /// The shell's Assistant | Agents strip: a drag sideways may page between them instead (`DrawerPan`).
    var pager: ShellPager? = nil
    /// The Tab Bar layout (#24480): the drawer opens from the screen's left edge only (`DrawerPan.edgeOpens`).
    var edgeOpens = false
    /// The Sidebar layout on a phone (#6332): what the sidebar opens is the page stack's first page, with no back, and a
    /// drag on it opens the drawer as on the root (`DrawerPan.firstPages`).
    var firstPages = false
    var sideBars = false
    var history = false
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @ViewBuilder var sidebar: Sidebar
    var page: Page
    /// iPhone Duo's bars down the side (the shell's `shellRailEdge`): the page stays and the sidebar comes over it.
    @Environment(\.shellRailEdge) private var railEdge

    var body: some View {
        GeometryReader { geo in
            let width = history ? geo.size.width : min(geo.size.width * 0.82, 380)
            let inPlace = railEdge != nil || history
            let top = SplitTopPadState.pad(sideBars: !history && (sideBars || railEdge != nil), listSafeTop: 0,
                                           own: geo.safeAreaInsets.top, minimum: SplitTopPadState.minimum)
            let travel = history ? width * Theme.PhoneChats.historyTravel : width
            ZStack(alignment: .leading) {
                DrawerSidebarHost(drawer: drawer, content: sidebar.padding(.top, top).padding(.bottom, drawer.screenBottom)
                    .background { if inPlace && !history { DrawerSidebarGround(backdrop: backdrop) } })
                    .frame(width: width)
                    // Down under the faded tab bar, to the screen's own edge.
                    .ignoresSafeArea(.container, edges: .bottom)
                    .zIndex(inPlace ? 1 : 0)
                if history {
                    page
                        .allowsHitTesting(!drawer.isOut)
                        .accessibilityHidden(drawer.isOut)
                        .overlay { HistoryVeil(drawer: drawer) }
                } else {
                    page.padding(.top, top)
                        .modifier(DrawerPageMotion(drawer: drawer, width: width, inPlace: inPlace))
                }
            }
            .frame(width: geo.size.width, height: geo.size.height, alignment: .leading)
            .background { backdrop.ignoresSafeArea() }
            #if os(iOS)
            .gesture(DrawerPan(drawer: drawer, enabled: enabled, pager: pager, edgeOpens: edgeOpens, firstPages: firstPages))
            #endif
            .background { DrawerTabBarProbe(drawer: drawer) }
            .onAppear {
                drawer.width = travel
                drawer.inPlace = inPlace
                drawer.history = history
                drawer.reduceMotion = reduceMotion
            }
            .onChange(of: travel) { drawer.width = travel }
            .onChange(of: history) { drawer.history = history }
            .onChange(of: reduceMotion) { drawer.reduceMotion = reduceMotion }
            .onChange(of: inPlace) { drawer.inPlace = inPlace }
        }
    }
}

/// Only the material follows every drag update, never the transcript or the list of conversations.
private struct HistoryVeil: View {
    let drawer: AssistantDrawer

    var body: some View {
        PhoneHistoryGlass()
            .ignoresSafeArea()
            .opacity(drawer.progress)
            .allowsHitTesting(false)
            .accessibilityHidden(true)
    }
}

/// The sidebar's own ground while it lies over the page (iPhone Duo's side bars, `AssistantDrawer.inPlace`): the
/// backdrop it otherwise lies on, with the page card's shadow and edge line along its trailing side.
private struct DrawerSidebarGround: View {
    let backdrop: Color

    var body: some View {
        Rectangle()
            .fill(backdrop)
            .shadow(color: DrawerEdge.shadow, radius: DrawerEdge.shadowRadius)
            .overlay(alignment: .trailing) {
                Rectangle().fill(DrawerEdge.line).frame(width: Theme.Size.line)
            }
            .ignoresSafeArea()
    }
}

/// Where the page card (or, over the page, the sidebar) meets the other: a soft shadow, and in dark mode, where the
/// shadow is invisible, a hairline.
private enum DrawerEdge {
    static let shadow = Color.black.opacity(0.18)
    static let shadowRadius: CGFloat = 24
    static let line = Color.primary.opacity(0.12)
}

/// Finds the tab bar and the screen's bottom inset for `AssistantDrawer`.
private struct DrawerTabBarProbe: UIViewRepresentable {
    let drawer: AssistantDrawer

    func makeUIView(context: Context) -> Probe {
        let v = Probe()
        v.drawer = drawer
        v.isUserInteractionEnabled = false
        return v
    }

    func updateUIView(_ v: Probe, context: Context) {}

    final class Probe: UIView {
        weak var drawer: AssistantDrawer?

        override func didMoveToWindow() {
            super.didMoveToWindow()
            guard let drawer else { return }
            guard let window else {
                // Another tab (a notification can switch while the sidebar is out): the bar is that tab's again.
                // Without animation: the bar shows on the other tab, and the sidebar is in when the user comes back.
                drawer.progress = 0
                drawer.tabBar = nil
                return
            }
            var r: UIResponder? = self
            while let next = r?.next, !(next is UIViewController) { r = next }
            drawer.tabBar = (r?.next as? UIViewController)?.tabBarController?.tabBar
            drawer.screenBottom = window.safeAreaInsets.bottom
        }

        override func safeAreaInsetsDidChange() {
            super.safeAreaInsetsDidChange()
            if let window, let drawer, drawer.screenBottom != window.safeAreaInsets.bottom { drawer.screenBottom = window.safeAreaInsets.bottom }
        }
    }
}

/// The sidebar in a hosting controller of its own, with the page's whole environment. It stays built while closed
/// (building it on a drag's first frame cost that frame 15–20 ms on the simulator), and closed it has to be gone from
/// VoiceOver too: SwiftUI's `accessibilityHidden` left its search field, scroll view and rows in the tree. A UIKit view
/// can be hidden for real (`AssistantDrawer.sidebarView`), and moved and faded without SwiftUI updating anything.
///
/// The look (light or dark) is the one thing not taken from the page: it is the window's. The copied environment is only
/// as new as the last update SwiftUI sent here (and SwiftUI hands the same value down as the hosted controllers' traits),
/// while iOS draws the app-switcher snapshots in the other look as the app goes to the background: the sidebar was then
/// left with the other look's `Color.primary`, white text on the light backdrop, until the next update that did not
/// always come (#4496). The window is where Settings › Appearance › Light & Dark and the system set the look (`ColorSchemeChoice`).
private struct DrawerSidebarHost<Content: View>: UIViewControllerRepresentable {
    let drawer: AssistantDrawer
    let content: Content

    func makeUIViewController(context: Context) -> DrawerSidebarHostContainer {
        let c = DrawerSidebarHostContainer(root, context.environment, isOut: drawer.isOut)
        c.loadViewIfNeeded()
        drawer.sidebarView = c.host.view
        drawer.onWillRevealSidebar = { [weak c] in c?.syncIfDirty() }
        return c
    }

    func updateUIViewController(_ c: DrawerSidebarHostContainer, context: Context) {
        c.set(root, context.environment, isOut: drawer.isOut)
        if drawer.sidebarView !== c.host.view { drawer.sidebarView = c.host.view }
        drawer.onWillRevealSidebar = { [weak c] in c?.syncIfDirty() }
    }

    private var root: AnyView {
        AnyView(content.accessibilityElement(children: .contain).accessibilityIdentifier("assistant-sidebar"))
    }
}

/// SwiftUI sets the frame, transform, alpha and hidden flag of the view it is given (every update put the
/// sidebar back in place, shown): the hosting view inside it is the drawer's own. While `drawer.isOut == false`,
/// parent updates stash the latest content/environment and mark `isDirty` without reassigning `host.rootView`,
/// blocking closed-drawer redraw bleed; revealing the drawer flushes `syncIfDirty()` synchronously (#48751).
final class DrawerSidebarHostContainer: UIViewController {
    let host: UIHostingController<AnyView>
    /// The page's content and environment, as last handed in (`set`): the look goes on top of it.
    private var content: AnyView
    private var environment: EnvironmentValues
    private var isOut: Bool
    private(set) var isDirty = false
    private(set) var renderCount = 0

    init(_ content: AnyView, _ environment: EnvironmentValues, isOut: Bool = false) {
        self.content = content
        self.environment = environment
        self.isOut = isOut
        host = UIHostingController(rootView: AnyView(content.environment(\.self, environment)))
        super.init(nibName: nil, bundle: nil)
    }

    required init?(coder: NSCoder) { fatalError("init(coder:) has not been implemented") }

    /// Touches only for the sidebar itself: closed (hidden), the container is clear room over the page's top bar and
    /// conversation, and took the Chat History button's tap on a 6.3" phone.
    final class PassThrough: UIView {
        var movedToWindow: () -> Void = {}

        override func hitTest(_ point: CGPoint, with event: UIEvent?) -> UIView? {
            let hit = super.hitTest(point, with: event)
            return hit === self ? nil : hit
        }

        override func didMoveToWindow() {
            super.didMoveToWindow()
            movedToWindow()
        }
    }

    /// The window whose look changes are followed, and the registration for them.
    private weak var watched: UIWindow?
    private var watching: UITraitChangeRegistration?

    /// In a window (or another one): follow its look.
    private func watchWindow() {
        let window = view.window
        if window !== watched {
            if let watching, let watched { watched.unregisterForTraitChanges(watching) }
            watched = window
            watching = window?.registerForTraitChanges([UITraitUserInterfaceStyle.self]) { [weak self] (_: UIWindow, _) in
                self?.handleWindowAppearanceChange()
            }
        }
        handleWindowAppearanceChange()
    }

    /// Applies the window's appearance immediately when visible, or marks dirty so it syncs when the drawer opens.
    func handleWindowAppearanceChange() {
        guard isOut else {
            isDirty = true
            return
        }
        if isViewLoaded {
            isDirty = false
            render()
        } else {
            isDirty = true
        }
    }

    override func loadView() {
        let v = PassThrough()
        v.movedToWindow = { [weak self] in self?.watchWindow() }
        view = v
    }

    override func viewDidLoad() {
        super.viewDidLoad()
        view.backgroundColor = .clear
        // The frame given here is the sidebar's whole room; only the keyboard still insets it.
        host.safeAreaRegions = .keyboard
        host.sizingOptions = []
        host.view.backgroundColor = .clear
        addChild(host)
        view.addSubview(host.view)
        host.didMove(toParent: self)
    }

    override func viewDidLayoutSubviews() {
        super.viewDidLayoutSubviews()
        // Bounds and center, not frame: the drawer keeps a transform on it.
        host.view.bounds = view.bounds
        host.view.center = CGPoint(x: view.bounds.midX, y: view.bounds.midY)
    }

    func set(_ content: AnyView, _ environment: EnvironmentValues, isOut: Bool) {
        self.content = content
        self.environment = environment
        self.isOut = isOut
        guard isOut else {
            isDirty = true
            return
        }
        if isViewLoaded {
            isDirty = false
            render()
        } else {
            isDirty = true
        }
    }

    /// Flushes any deferred closed-state update right as the drawer begins opening.
    func syncIfDirty() {
        isOut = true
        guard isDirty else { return }
        guard isViewLoaded else { return }
        isDirty = false
        render()
    }

    /// The page's environment with the window's look in it; the hosting controller's traits on the same look, for
    /// what UIKit and the glass draw in the sidebar. Not in a window yet: the page's.
    private func render() {
        var look = environment
        let style = view.window?.traitCollection.userInterfaceStyle ?? .unspecified
        if style == .dark { look.colorScheme = .dark } else if style == .light { look.colorScheme = .light }
        if host.overrideUserInterfaceStyle != style { host.overrideUserInterfaceStyle = style }
        renderCount += 1
        host.rootView = AnyView(content.environment(\.self, look))
    }
}

/// The page pushed aside: a card with rounded corners, a shadow and (dark mode) an edge line, dimmed; a tap on
/// it closes the sidebar.
private struct DrawerPageMotion: ViewModifier {
    let drawer: AssistantDrawer
    let width: CGFloat
    /// iPhone Duo's side bars: the page stays where it is, only dimmed, and the sidebar comes over it
    /// (`AssistantDrawer.inPlace`).
    var inPlace = false

    func body(content: Content) -> some View {
        let p = drawer.progress
        let out = p > 0
        // The corners only change when the page leaves or comes back to full screen (where the screen's own, rounder
        // corners hide them), so the mask and the shadow are not redrawn on every frame. A page that stays is no card.
        let card = RoundedRectangle(cornerRadius: out && !inPlace ? Theme.Radius.page : 0, style: .continuous)
        let edge = inPlace ? 0 : p
        content
            // While the sidebar is out the page is only a card to tap back to (the overlay below says so).
            .accessibilityHidden(out)
            .mask { card.ignoresSafeArea() }
            .background {
                ZStack {
                    card.fill(Color.black).shadow(color: DrawerEdge.shadow, radius: DrawerEdge.shadowRadius).opacity(edge)
                    card.fill(Theme.pageBackground)
                }
                .ignoresSafeArea()
            }
            .overlay {
                if out {
                    // In dark mode the shadow is invisible: a hairline keeps the card apart from the sidebar.
                    card.strokeBorder(DrawerEdge.line, lineWidth: Theme.Size.line)
                        .opacity(edge)
                        .ignoresSafeArea()
                        .allowsHitTesting(false)
                    // The page at the edge: dimmed as the sidebar comes out (#334). The dimming is the card's shape: the
                    // overlay is not under the mask, and a plain rectangle grayed the sidebar's color outside the card's
                    // rounded corners (#1247).
                    card.fill(Theme.Fill.scrim)
                        .opacity(p)
                        .ignoresSafeArea()
                        .allowsHitTesting(false)
                    // A tap on it closes the sidebar: the whole card, or the part beside the sidebar where the page stays.
                    Color.clear
                        .contentShape(.rect)
                        .onTapGesture { drawer.close() }
                        .accessibilityElement()
                        .accessibilityLabel("Close Sidebar")
                        .accessibilityAddTraits(.isButton)
                        .accessibilityAction { drawer.close() }
                        .accessibilityIdentifier("assistant-drawer-close")
                        .padding(.leading, inPlace ? width : 0)
                        .ignoresSafeArea()
                }
            }
            // Slid aside whole, like ChatGPT (2026-11-01 user request): it used to shrink 6% too, which left gaps above
            // and below the card and dropped its top bar below the sidebar's, and moved every point of it each frame.
            .offset(x: inPlace ? 0 : p * width)
    }
}

#if os(iOS)
/// The drag that opens and closes the sidebar. A UIKit pan so it can decide when the finger has moved a little: it takes
/// the touch when that move is within 45° of horizontal (steeper drags stay the list's), only to the right while closed,
/// and never on something that scrolls sideways itself (a wide code block or table that is not at its left edge, the open
/// sidebar's Agents filters) — those scroll first. The direction comes from where the touch went down (`Recognizer.start`): the pan's own
/// translation is still zero when it asks, and its velocity then is a guess from the last two samples (a 30° drag
/// read as almost straight down, so a slanted swipe did nothing).
struct DrawerPan: UIGestureRecognizerRepresentable {
    let drawer: AssistantDrawer
    var enabled: Bool
    /// In the shell: the Assistant | Agents strip. On Assistant a drag to the left pages to Agents (to the right is still the
    /// drawer); on Agents a drag to the right pages back to Assistant (the drawer opens from ☰ there).
    var pager: ShellPager? = nil
    /// The Tab Bar layout opens the closed drawer with a rightward drag from the screen's left edge (`band`).
    /// A page pushed over a place keeps the system's back swipe.
    var edgeOpens = false
    /// The Sidebar layout on a phone (#6332): a stack's first page is the sidebar's pick, not a page to go back from, so
    /// only a second page under the finger keeps the drag for its back swipe.
    var firstPages = false

    /// A drag to the left that starts on a row that swipes left (a drawer conversation's Archive, `SwipeRowMark`) is the
    /// row's, unless it starts this close to the screen's right edge, where the strip still pages (#2822). Agents' rows
    /// do not swipe (#1244).
    static let edge: CGFloat = Theme.Space.xxl

    /// How far in from the screen's left edge a drag still opens the drawer in Tab Bar layout (#26355).
    static let band: CGFloat = Theme.Size.tapTarget

    static func opensFromEdge(x: CGFloat, dx: CGFloat) -> Bool {
        dx > 0 && x < band
    }

    /// What a drag moves, decided when it starts.
    enum Mode { case drawer, pager }

    final class Coordinator: NSObject, UIGestureRecognizerDelegate {
        var drawer: AssistantDrawer
        var enabled = true
        var pager: ShellPager?
        var edgeOpens = false
        var firstPages = false
        var mode: Mode = .drawer
        init(drawer: AssistantDrawer) { self.drawer = drawer }

        func gestureRecognizerShouldBegin(_ g: UIGestureRecognizer) -> Bool {
            guard enabled, let pan = g as? Recognizer, let view = pan.view, let start = pan.start else { return false }
            let now = pan.location(in: view)
            let dx = now.x - start.x, dy = now.y - start.y
            #if DEBUG
            pan.asked = true
            func refused(_ why: String) -> Bool {
                DrawerProbe.note("refused", ["why": why, "dx": Int(dx), "dy": Int(dy)])
                return false
            }
            #else
            func refused(_ why: String) -> Bool { false }
            #endif
            if drawer.isOpen {
                mode = .drawer
                if let why = openRefusal(from: start, dx: dx, dy: dy, in: view) { return refused(why) }
                return true
            }
            // Within 45° of horizontal: steeper is the page's own scrolling.
            guard abs(dx) > abs(dy) else { return refused("direction") }
            // The To Decide pager's card pages sideways itself (#12831, `SwipePageMark`): a drag on it is the pager's.
            if SwipePageMark.covers(start, in: view) { return refused("a pager's swipe") }
            if Self.pushed(at: start, in: view, beyond: firstPages ? 2 : 1) {
                #if DEBUG
                ShellTrace.shared.note("pan refused: pushed")
                #endif
                return refused("pushed")
            }
            if edgeOpens, DrawerPan.opensFromEdge(x: start.x, dx: dx) {
                mode = .drawer
                return Self.sidewaysScroller(at: start, in: view, towardsRight: false) ? refused("sideways scroller") : true
            }
            if let pager, Self.pages(pager: pager, dx: dx) {
                if Self.sidewaysScroller(at: start, in: view, towardsRight: dx < 0) { return refused("sideways scroller") }
                if Self.typing(at: start, in: view) { return refused("typing") }
                // Agents' rows do not swipe (#1244: on the way to a chat the drag opened a row's buttons): along them a
                // drag pages, to Assistant or on to Messages (#392). A row that does swipe left (a conversation's Archive
                // in the drawer, `SwipeRowMark`) keeps that drag, except from the band at the right edge (#2822).
                if dx < 0, start.x < view.bounds.width - DrawerPan.edge, Self.onSwipeRow(at: start, in: view) {
                    return refused("a row's swipe")
                }
                mode = .pager
                return true
            }
            // In Tab Bar layout, the middle keeps its own gestures.
            guard !edgeOpens else { return refused("the drawer is the screen's edge here") }
            // The drawer: only to the right while closed, and not where the strip has a page to the left.
            guard dx > 0, pager.map({ $0.page == 0 }) ?? true else { return refused("direction") }
            mode = .drawer
            return Self.sidewaysScroller(at: start, in: view, towardsRight: false) ? refused("sideways scroller") : true
        }

        /// Why the open drawer leaves a drag of `dx`, `dy` from `start` alone; nil where the drag is the drawer's.
        func openRefusal(from start: CGPoint, dx: CGFloat, dy: CGFloat, in view: UIView) -> String? {
            guard AssistantDrawer.takes(dx: dx, dy: dy, isOpen: true) else { return "direction" }
            // A full-screen history row owns both revealing and closing its native swipe action.
            // Other drawers only yield the leftward reveal, as before.
            if dx < 0 || drawer.history, Self.onSwipeRow(at: start, in: view) { return "a row's swipe" }
            // What scrolls sideways in the sidebar (the Agents filters) goes first while it has room that way (#50349).
            // Only in the sidebar: the page beside it is a card to tap or drag back, whatever it shows.
            if let sidebar = drawer.sidebarView, view.hitTest(start, with: nil)?.isDescendant(of: sidebar) == true,
               Self.sidewaysScroller(at: start, in: view, towardsRight: dx < 0) {
                return "sideways scroller"
            }
            return nil
        }

        /// Whether a drag `dx` points toward an existing neighbor on the page strip.
        static func pages(pager: ShellPager, dx: CGFloat) -> Bool {
            (dx < 0 && pager.page < pager.pageCount - 1) || (dx > 0 && pager.page > 0)
        }

        /// Scroll views under the page wait for the drawer to decide, which it does within the same few points they
        /// would start in (so scrolling starts no later). Without this the conversation's pan won the race on a
        /// thumb's 40° swipe (its vertical part passed the list's threshold first) and the drawer was never asked:
        /// the swipe did nothing. A code block at its left edge likewise took a drag to the right to bounce.
        /// In the shell a list's own swipe (a drawer conversation's Archive) waits too: refused at once on a row that
        /// swipes, the row's swipe goes ahead.
        func gestureRecognizer(_ g: UIGestureRecognizer, shouldBeRequiredToFailBy other: UIGestureRecognizer) -> Bool {
            guard let s = other.view as? UIScrollView else { return false }
            if other === s.panGestureRecognizer { return true }
            // The open drawer's own list (a conversation's Archive) waits too.
            return (pager != nil || drawer.isOpen) && other is UIPanGestureRecognizer && (s is UICollectionView || s is UITableView)
        }

        /// Something under the finger scrolls sideways and has room to go the way the finger pulls it: back towards its
        /// left edge for a drag to the right, on towards its right edge (`towardsRight`) for a drag to the left.
        /// Against the width it shows content in: on an iPad a scroll view in the chat runs on under the sidebar,
        /// with that much inset on its left (#5737: a wide table 751 wide in bounds 788, inset 372, scrolls).
        static func sidewaysScroller(at point: CGPoint, in view: UIView, towardsRight: Bool) -> Bool {
            var hit = view.hitTest(point, with: nil)
            while let v = hit, v !== view {
                if let s = v as? UIScrollView, s.isScrollEnabled,
                   s.contentSize.width > s.bounds.width - s.adjustedContentInset.left - s.adjustedContentInset.right + 1 {
                    let room = towardsRight
                        ? s.contentOffset.x < s.contentSize.width - s.bounds.width + s.adjustedContentInset.right - 1
                        : s.contentOffset.x > -s.adjustedContentInset.left + 1
                    if room { return true }
                }
                hit = v.superview
            }
            return false
        }

        /// A navigation stack under the finger has a page pushed: a drag from there is that stack's back swipe, whatever
        /// the page last said about being at its root (`enabled`). That word comes through SwiftUI state and was stale
        /// now and then: on a chat opened on Agents the strip took the edge swipe and slid to Assistant, the chat still pushed
        /// (`ShellPagerTests.testPushedPagesSwipeBack`, 3 in 24 runs). UIKit's stack is what the swipe acts on.
        /// `beyond`: how many pages a stack has before one counts as pushed (2 in the Sidebar layout, its first page).
        static func pushed(at point: CGPoint, in view: UIView, beyond: Int = 1) -> Bool {
            var r: UIResponder? = view.hitTest(point, with: nil)
            while let x = r, x !== view {
                if let vc = x as? UIViewController, let nav = (vc as? UINavigationController) ?? vc.navigationController,
                   nav.viewControllers.count > beyond {
                    return true
                }
                r = x.next
            }
            return false
        }

        /// The finger is on the text being typed (moving the cursor, selecting): not a page turn.
        static func typing(at point: CGPoint, in view: UIView) -> Bool {
            var hit = view.hitTest(point, with: nil)
            while let v = hit, v !== view {
                if v.isFirstResponder, v is UITextInput { return true }
                hit = v.superview
            }
            return false
        }

        /// The finger is on a row that swipes to the left (`SwipeRowMark`): the sidebar's conversations (Archive).
        static func onSwipeRow(at point: CGPoint, in view: UIView) -> Bool {
            var hit = view.hitTest(point, with: nil)
            while let v = hit, v !== view {
                if v is UICollectionViewCell || v is UITableViewCell { return SwipeRowMark.marks(v) }
                hit = v.superview
            }
            return false
        }
    }

    /// The pan, remembering where the touch went down.
    final class Recognizer: UIPanGestureRecognizer {
        private(set) var start: CGPoint?
        #if DEBUG
        var asked = false
        private var moved: CGPoint = .zero
        #endif

        override func touchesBegan(_ touches: Set<UITouch>, with event: UIEvent) {
            if start == nil { start = touches.first?.location(in: view) }
            #if DEBUG
            asked = false
            moved = .zero
            #endif
            super.touchesBegan(touches, with: event)
        }

        #if DEBUG
        override func touchesMoved(_ touches: Set<UITouch>, with event: UIEvent) {
            super.touchesMoved(touches, with: event)
            if let s = start, let p = touches.first?.location(in: view) { moved = CGPoint(x: p.x - s.x, y: p.y - s.y) }
        }
        #endif

        override func reset() {
            #if DEBUG
            // Another gesture took the touch before this one was asked (`DrawerProbe`).
            if !asked, hypot(moved.x, moved.y) > 10 { DrawerProbe.note("lost", ["dx": Int(moved.x), "dy": Int(moved.y)]) }
            #endif
            start = nil
            super.reset()
        }
    }

    func makeCoordinator(converter: CoordinateSpaceConverter) -> Coordinator { Coordinator(drawer: drawer) }

    func makeUIGestureRecognizer(context: Context) -> Recognizer {
        let g = Recognizer()
        g.delegate = context.coordinator
        g.maximumNumberOfTouches = 1
        return g
    }

    func updateUIGestureRecognizer(_ recognizer: Recognizer, context: Context) {
        context.coordinator.enabled = enabled
        context.coordinator.pager = pager
        context.coordinator.edgeOpens = edgeOpens
        context.coordinator.firstPages = firstPages
    }

    func handleUIGestureRecognizerAction(_ recognizer: Recognizer, context: Context) {
        if context.coordinator.mode == .pager, let pager = context.coordinator.pager {
            page(recognizer, pager)
            return
        }
        switch recognizer.state {
        case .began:
            #if DEBUG
            DrawerProbe.note("began", ["from": Double(drawer.progress)])
            DrawerProbe.shared.dragBegan()
            #endif
            drawer.dragBegan()
            drawer.drag(recognizer.translation(in: recognizer.view).x)
        case .changed:
            drawer.drag(recognizer.translation(in: recognizer.view).x)
        case .ended:
            let v = recognizer.velocity(in: recognizer.view).x
            let at = drawer.progress
            let opens = drawer.letGo(velocity: v)
            #if DEBUG
            DrawerProbe.note("ended", ["at": Double(at), "velocity": Int(v), "open": opens])
            DrawerProbe.shared.dragEnded(opens ? "open" : "closed")
            #endif
        case .cancelled, .failed:
            drawer.close()
            #if DEBUG
            DrawerProbe.shared.dragEnded("cancelled")
            #endif
        default: break
        }
    }

    /// A drag along the strip: the pages follow the finger, and settle on one of them when it lets go.
    private func page(_ recognizer: Recognizer, _ pager: ShellPager) {
        switch recognizer.state {
        case .began:
            UIApplication.shared.sendAction(#selector(UIResponder.resignFirstResponder), to: nil, from: nil, for: nil)
            #if DEBUG
            DrawerProbe.note("page began", ["from": Double(pager.position)])
            #endif
            pager.dragBegan()
            pager.drag(recognizer.translation(in: recognizer.view).x)
        case .changed:
            pager.drag(recognizer.translation(in: recognizer.view).x)
        case .ended:
            let v = recognizer.velocity(in: recognizer.view).x
            #if DEBUG
            DrawerProbe.note("page ended", ["at": Double(pager.position), "velocity": Int(v)])
            #endif
            pager.letGo(velocity: v)
        case .cancelled, .failed:
            pager.cancel()
        default: break
        }
    }
}
#else
/// visionOS: a pinch-and-drag scrolls, and the sidebar opens from its ☰ button; nothing takes a sideways drag.
struct DrawerPan {}
#endif


/// Marks a view whose sideways drags the drawer and the strip leave alone, either way (the To Decide pager's card, #12831):
/// a drag that starts inside a mounted mark is the view's own.
struct SwipePageMark: UIViewRepresentable {
    final class Marker: UIView {}
    /// The marks on screen, held weakly: the drawer asks only when a drag begins.
    @MainActor private static let marks = NSHashTable<Marker>.weakObjects()

    func makeUIView(context: Context) -> Marker {
        let v = Marker()
        v.isUserInteractionEnabled = false
        Self.marks.add(v)
        return v
    }

    func updateUIView(_ uiView: Marker, context: Context) {}

    /// Whether `point` (in `view`) is inside a mark shown in the same window.
    @MainActor static func covers(_ point: CGPoint, in view: UIView) -> Bool {
        marks.allObjects.contains { m in
            m.window != nil && m.window === view.window && !m.isHidden && m.convert(m.bounds, to: view).contains(point)
        }
    }
}

/// Marks a list row whose swipe to the left the drawer and the strip leave alone (a sidebar conversation's Archive):
/// they look for it in the cell under the finger.
struct SwipeRowMark: UIViewRepresentable {
    final class Marker: UIView {}

    func makeUIView(context: Context) -> Marker {
        let v = Marker()
        v.isUserInteractionEnabled = false
        return v
    }

    func updateUIView(_ uiView: Marker, context: Context) {}

    /// Whether a cell has the mark somewhere inside.
    static func marks(_ cell: UIView) -> Bool {
        var stack = [cell]
        while let v = stack.popLast() {
            if v is Marker { return true }
            stack.append(contentsOf: v.subviews)
        }
        return false
    }
}

/// Calls `closed` when the drawer is back in: only this empty view reads whether it is out, so the sidebar itself is
/// not redrawn when it comes out.
struct SidebarClosed: View {
    let drawer: AssistantDrawer
    var closed: () -> Void

    var body: some View {
        Color.clear.onChange(of: drawer.isOut) { _, out in if !out { closed() } }
    }
}
