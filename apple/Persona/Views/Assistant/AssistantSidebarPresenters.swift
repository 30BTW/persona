import BeautifulUI
import PersonaKit
import SwiftUI
import UIKit
import PersonaWire

#if os(iOS)
/// The box of a Sidebar layout section heading's name (#6332, #10551): Pages, Persona Chats and Agents all take it, so the
/// three are as tall and as far apart whatever a heading carries beside its name (Agents' ⋯, Bots and +, in
/// a box of their own that never sets the row's height). A sidebar row's height and padding, and `above` over it.
struct SidebarHeadingBox: ViewModifier {
    /// The room over each heading, inside its row.
    static let above = Theme.Space.s

    func body(content: Content) -> some View {
        content
            .padding(.vertical, Theme.Sidebar.rowPadding)
            .scaledFrame(minHeight: Theme.Sidebar.row)
    }
}
#endif

/// Which part of the sidebar an `AssistantSidebar` draws (#6332).
enum AssistantSidebarPart {
    /// The whole sidebar: the drawer, the iPad's and iPhone Duo's column, the Mac's list.
    case whole
    /// The Sidebar layout's pieces (`UnifiedSidebarColumn`): its head, the main conversation held over the list, the
    /// rows inside the Agents list, and the foot (New Chat, Settings).
    case header, main, rows, footer

    func usesDrawerFooter(onPhone: Bool, hasDrawer: Bool) -> Bool {
        onPhone && hasDrawer && (self == .whole || self == .footer)
    }
}

/// What an `AssistantSidebar`'s parts share: the search's words, and what its rows opened (End…, Rename…, Pin, All Chats,
/// Archived), presented by `AssistantSidebarPresenters` around them. The whole sidebar keeps its own; the Sidebar
/// layout's column one for its pieces, whose rows sit inside another list (a sheet on a list's row went with the row
/// as it scrolled away).
@MainActor @Observable final class AssistantSidebarUI {
    var query = ""
    var searchOpen = false

    func resetSearch() {
        query = ""
        searchOpen = false
    }
    #if os(iOS)
    /// The search over the whole window: the Sidebar layout's one search from its foot (#4206).
    var fullSearch = false
    /// What it starts looking through: the Agents where an Agent's chat is in front (#4206).
    var searchScope = AssistantFullSearch.Scope.chats
    /// The Agent picked in it: its chat opens once the search has gone.
    var pickedAgent: SessionKey?
    /// A place/page picked from Quick Switcher (`AssistantFullSearch`), routed once the cover dismisses.
    var pickedPlace: ShellPage?
    /// Settings picked from Quick Switcher (`AssistantFullSearch`), opened once the cover dismisses.
    var pickedSettings = false
    /// Whether the inline folded More pages section is expanded in the sidebar.
    var morePagesOpen = false
    /// Where the Sidebar layout's list rows start in its column (the list's own margin and the rows' inset), measured on
    /// the Pages heading: its head and the main conversation start there too, so the marks of the head, the main row and
    /// the places stand on one line (#4206). nil until the list is laid out. Written only through `placeRows(at:)`.
    private(set) var rowsLeading: CGFloat?
    /// Lazy: made by the first row-layout measurement, not when the view creates its `@State` model (P3).
    @ObservationIgnored private lazy var rowsLeadingEchoes = LayoutEchoGuard()

    /// Upper bound for a `.plain` `List` row's leading inset inside `UnifiedSidebar.columnSpace`.
    /// SwiftUI `List` cells can fall back to window-global coordinates during page switches or column transitions
    /// (reporting 60–80+ pt past a landscape safe area or side rail); rejecting spikes before `LayoutEchoGuard`
    /// prevents both an erroneous rightward header jump and echo-locking out the real inset.
    nonisolated static let maxRowsLeading: CGFloat = Theme.Space.xxl

    /// A new measure of where the rows start. It is read back by the head and the main row, so a measure that only swings
    /// back to the one before (the list moved by the write it caused) is not written again: the iPhone Duo grown from split
    /// screen to full screen while an Agent's reply streamed swung the column between two widths 9 pt apart for ever,
    /// inside one layout pass, until the watchdog ended the app (#12318).
    func placeRows(at x: CGFloat) {
        guard x.isFinite, x >= 0, x <= Self.maxRowsLeading,
              rowsLeadingEchoes.accepts(x, now: ProcessInfo.processInfo.systemUptime) else { return }
        rowsLeading = x
    }
    #endif
    var ending: Session?
    var renaming: Session?
    var creatingGroupFor: ConversationGroupRequest?
    /// Conversation tag groups collapsed by the user in the sidebar (shared across iOS and visionOS).
    var foldedTagGroups: Set<ExactText> = []
    var showArchived = false
    /// The conversation picked in Archived, Auto conversations or Search: opened when its sheet has gone.
    var picked: SessionKey?
    var autoList: AutoConversationsRoute?
    /// Lazy: made when the sidebar first lists, not as a view's state is set up (docs/apple/performance.md, P3).
    @ObservationIgnored lazy var feed = SidebarFeed()
    /// What was said in the chats, found by the manager (#6284), merged into the title / last-message matches. Lazy (P3):
    /// made by the first search; it is observable itself, so the results redraw when its answer comes.
    @ObservationIgnored lazy var chatSearch = AssistantChatSearch()
    /// Permanent deletion confirmation state for assistant conversations (`assistant_conversation_delete`). Lazy (P3).
    @ObservationIgnored lazy var deleting = ConversationDeleteController()
}

/// A value measured from layout and written back to state that the same layout reads (docs/apple/performance.md, P7): a
/// measure equal to the one written before the current, within `window` of the current write, is the layout answering
/// its own write (A → B → A), and is refused, so the layout settles on what it has. A real change, a new value or the old
/// one again a while later (a turn there and back), is written (#12318).
nonisolated struct LayoutEchoGuard: Sendable {
    /// How long after a write a return to the value before it counts as the layout's echo.
    static let window: TimeInterval = 0.5
    /// Measures this close are the same.
    static let tolerance: CGFloat = 0.5

    private var current: (value: CGFloat, at: TimeInterval)?
    private var previous: CGFloat?

    /// Whether `value`, measured at `now` (seconds, monotonic), is to be written.
    mutating func accepts(_ value: CGFloat, now: TimeInterval) -> Bool {
        if let current {
            if abs(current.value - value) < Self.tolerance { return false }
            if let previous, abs(previous - value) < Self.tolerance, now - current.at < Self.window { return false }
        }
        previous = current?.value
        current = (value, now)
        return true
    }
}

/// Asks the manager for what was said in the chats as the search's words change (#6284): on the part that holds the
/// search field (the whole sidebar, or the Sidebar layout's head), so one query asks once.
struct AskChatSearch: ViewModifier {
    @Environment(AppModel.self) private var model
    let ui: AssistantSidebarUI

    func body(content: Content) -> some View {
        content.onChange(of: ui.query) { _, q in
            ui.chatSearch.search(q, api: model.api, on: model.features(model.hub?.group ?? "").contains(AssistantChatSearch.feature))
        }
    }
}

/// The sheets and dialogs an `AssistantSidebar`'s rows open, around the sidebar (or the Sidebar layout's column).
struct AssistantSidebarPresenters: ViewModifier {
    @Environment(AppModel.self) private var model
    #if os(iOS)
    @Environment(\.padRouter) private var router
    #endif
    let ui: AssistantSidebarUI
    let open: (SessionKey) -> Void

    func body(content: Content) -> some View {
        content
        .confirmClose(Bindable(ui).ending)
        .confirmPermanentDelete(ui.deleting)
        .renameSessionAlert(Bindable(ui).renaming)
        .newConversationGroupAlert(Bindable(ui).creatingGroupFor)
        // Tasks over the drawer: a conversation picked in one opens once its sheet is gone, so the sheet's dismissal and
        // the drawer's closing never run together (docs/design/sidebar-navigation.md).
        .sheet(item: Bindable(ui).autoList, onDismiss: openPicked) { route in
            AutoConversationsView(source: route.source) { key in
                ui.picked = key
                ui.autoList = nil
            }
        }
        .sheet(isPresented: Bindable(ui).showArchived, onDismiss: openPicked) {
            ArchivedConversationsView { key in
                ui.picked = key
                ui.showArchived = false
            }
        }
        #if os(iOS)
        .fullScreenCover(isPresented: Bindable(ui).fullSearch, onDismiss: openPicked) {
            AssistantFullSearch(scope: ui.searchScope) { key in
                ui.picked = key
                ui.fullSearch = false
            } onOpenAgent: { key in
                ui.pickedAgent = key
                ui.fullSearch = false
            } onOpenPlace: { page in
                ui.pickedPlace = page
                ui.fullSearch = false
            } onOpenSettings: {
                ui.pickedSettings = true
                ui.fullSearch = false
            }
        }
        #endif
        #if DEBUG && os(iOS)
        .task { // `-openFullSearch YES`: Search over the window on any phone; only an open iPhone Duo has it otherwise (#6577)
            guard UserDefaults.standard.bool(forKey: "openFullSearch") else { return }
            try? await Task.sleep(for: .seconds(2))
            ui.fullSearch = true
        }
        #endif
    }

    private func openPicked() {
        #if os(iOS)
        if ui.pickedSettings {
            ui.pickedSettings = false
            model.selectedTab = .settings
            return
        }
        if let place = ui.pickedPlace {
            ui.pickedPlace = nil
            if let router {
                router.show(place)
            } else if place == .inbox {
                model.selectedTab = .mail
            }
            return
        }
        if let agent = ui.pickedAgent {
            ui.pickedAgent = nil
            model.open(agent) // the Agents' chat, beside the sidebar as a notification's would (#4206)
            return
        }
        #endif
        guard let key = ui.picked else { return }
        ui.picked = nil
        #if DEBUG
        ShellTrace.shared.note("task dismissed, open")
        #endif
        open(key)
    }
}

/// A conversation's round mark in the sidebar: a chat bubble in a soft color picked by its id, so neighbours differ.
struct ConversationMark: View {
    var id: String

    private static let hues = [Theme.Hue.orange, Theme.Hue.purple, Theme.Hue.blue, Theme.Hue.green]

    var body: some View {
        let hue = Self.hues[Int(id.unicodeScalars.reduce(0) { ($0 &* 31 &+ Int($1.value)) & 0xFFFF }) % Self.hues.count]
        Circle()
            .fill(hue.opacity(0.14))
            .overlay(Circle().stroke(hue.opacity(0.25), lineWidth: Theme.Size.hairline))
            .scaledFrame(width: Theme.Sidebar.mark, height: Theme.Sidebar.mark)
            .overlay(ThemedIcon(Theme.Icon.conversation).font(Theme.Font.label).foregroundStyle(hue))
            .accessibilityHidden(true)
    }
}

/// The conversations the sidebar showed last (not observed: keeping them changes nothing on screen).
final class SidebarFeed {
    private var last: [Session] = []

    /// `live` when the sidebar can be seen; nil while it is closed, for the list it had.
    func conversations(_ live: [Session]?) -> [Session] {
        if let live { last = live }
        return last
    }

    /// The chats the directions list (`DirectionFilings.filedChats`) and the ones on their way to or from one.
    struct Filings {
        var chats: [String: Set<FiledChat>] = [:]
        var moving: Set<SessionKey> = []
    }
    private var lastFilings = Filings()

    func filings(_ live: Filings?) -> Filings {
        if let live { lastFilings = live }
        return lastFilings
    }

    private var archivedCount = 0

    /// Archived's count the same way.
    func archived(_ live: Int?) -> Int {
        if let live { archivedCount = live }
        return archivedCount
    }

    private struct ChatsCacheKey: Equatable {
        var sessions: [Session]
        var facts: AssistantSidebarGroups.Facts
    }

    private var lastChatsKey: ChatsCacheKey?
    private var lastChats: AssistantSidebarGroups.Chats?

    private struct HistoryCacheKey: Equatable {
        var sessions: [Session]
        /// Byte-exact session tags alongside `sessions`, because `Session`'s synthesized `==` compares
        /// `tags: [String]?` with Swift's canonical Unicode equality whereas `ConversationGroups` matches
        /// group tags byte-for-byte via `ExactText`.
        var exactTags: [[ExactText]?]
        var main: SessionKey?
        var pins: [String]
        var background: String?
        var order: [String]
        var tasks: AssistantTaskChats
        var includeTasks: Bool
        var groups: [ConversationGroup]
    }

    private var lastHistoryKey: HistoryCacheKey?
    private var lastHistory: (pinned: [Session], groups: [ConversationGroups.Section], recent: [Session])?

    #if DEBUG
    /// Number of times `arrange` ran on a cache miss (tests).
    private(set) var chatsComputeCount = 0
    /// Number of times `history` ran on a cache miss (tests).
    private(set) var historyComputeCount = 0
    #endif

    /// Cached expanded-drawer conversation grouping and sorting projection: skips ~15 filter passes and
    /// `O(C log C)` sorts when the sidebar redraws for unrelated state (fold toggles, search UI, badges, layout).
    @MainActor func chats(_ all: [Session], model: AppModel, tasks: AssistantTaskChats, open: Bool,
                          filedChats: [String: Set<FiledChat>] = [:], keeps: Set<SessionKey> = [],
                          includeGroups: Bool = false) -> AssistantSidebarGroups.Chats {
        let facts = AssistantSidebarGroups.makeFacts(model: model, tasks: tasks, open: open,
                                                     filedChats: filedChats, keeps: keeps,
                                                     includeGroups: includeGroups)
        return chats(all, facts: facts)
    }

    func chats(_ all: [Session], facts: AssistantSidebarGroups.Facts) -> AssistantSidebarGroups.Chats {
        let key = ChatsCacheKey(sessions: all, facts: facts)
        if let lastChats, lastChatsKey == key {
            return lastChats
        }
        let computed = AssistantSidebarGroups.arrange(all, facts)
        lastChatsKey = key
        lastChats = computed
        #if DEBUG
        chatsComputeCount += 1
        #endif
        return computed
    }

    /// Cached phone-history `(pinned, groups, recent)` projection, skipping filter/sort passes on unchanged redraws.
    func history(_ all: [Session], main: SessionKey?, pins: [String], background: String?, order: [String],
                 tasks: AssistantTaskChats, includeTasks: Bool,
                 groups: [ConversationGroup] = []) -> (pinned: [Session], groups: [ConversationGroups.Section], recent: [Session]) {
        let exactTags = groups.isEmpty ? [] : all.map { $0.tags?.map(ExactText.init) }
        let key = HistoryCacheKey(sessions: all, exactTags: exactTags, main: main, pins: pins, background: background,
                                  order: order, tasks: tasks, includeTasks: includeTasks, groups: groups)
        if let lastHistory, lastHistoryKey == key {
            return lastHistory
        }
        let computed = AssistantSidebarGroups.history(all, main: main, pins: pins, background: background,
                                                      order: order, tasks: tasks, includeTasks: includeTasks,
                                                      groups: groups)
        lastHistoryKey = key
        lastHistory = computed
        #if DEBUG
        historyComputeCount += 1
        #endif
        return computed
    }
}

/// A sidebar heading's ⋯ menu (#778: Pin with only the main conversation pinned drew a ⋯ that opened nothing).
nonisolated enum HeadingMenu {
    /// Whether the menu has nothing in it now, so the heading draws no ⋯: no items, or items behind one `if` that is
    /// false, which a view builder makes a nil `Optional` rather than an `EmptyView`. Only those two shapes are looked
    /// into: several `if`s, an `if` / `else`, a `ForEach` or a `Group` count as items even when they draw nothing.
    static func isEmpty(_ items: some View) -> Bool {
        if items is EmptyView { return true }
        let mirror = Mirror(reflecting: items)
        return mirror.displayStyle == .optional && mirror.children.isEmpty
    }

    /// The heading's least height: one whose menu can empty keeps the ⋯'s height without it, so what is below does
    /// not jump; one that never has a menu (the search's 「N 个对话」) keeps its own.
    static func minHeight<Items: View>(_: Items.Type) -> CGFloat? {
        Items.self == EmptyView.self ? nil : Theme.Size.wellXS
    }
}
