import Foundation
import PersonaWire

/// Rendered rows omit pinned Agents; worktree navigation and actions still address the complete direct inventory.
@MainActor enum WorkspaceNavigation {
    static func directSessions(_ workspace: HostWorkspace, inventory: [Session], catalog: [HostWorkspace]) -> [Session] {
        inventory.filter { !$0.assistant && workspace.contains($0, catalog: catalog) }
    }

    static func firstAgent(rendered: [Session], workspace: HostWorkspace?, inventory: [Session], catalog: [HostWorkspace],
                           ordered: ([Session]) -> [Session]) -> SessionKey? {
        let direct = rendered.isEmpty ? workspace.map { directSessions($0, inventory: inventory, catalog: catalog) } ?? [] : rendered
        return ordered(direct).first?.key
    }
}

/// Caches the parsed set of folded section IDs from the newline-delimited `dev.folded` string so repeated `isFolded(_:)`
/// lookups during a single `AgentsList` render (and across renders where `foldedList` did not change) avoid re-splitting
/// and allocating a new `Set<String>` on every call.
nonisolated struct AgentsFoldedCache: Sendable {
    private var cachedRaw: String? = nil
    private var cachedSet: Set<String> = []
    private(set) var parseCount: Int = 0

    mutating func foldedSet(for raw: String) -> Set<String> {
        if cachedRaw == raw {
            return cachedSet
        }
        let parsed = Set(raw.split(separator: "\n").map(String.init))
        cachedRaw = raw
        cachedSet = parsed
        parseCount += 1
        return parsed
    }

    /// Evaluates whether section `id` is folded against a pre-parsed `folded` set.
    static func isFolded(
        _ id: String,
        in folded: Set<String>,
        queryEmpty: Bool,
        otherwise fallback: Bool = false,
        foldedByChoice: Set<String>,
        foldsByDefault: (String) -> Bool
    ) -> Bool {
        guard queryEmpty else { return false }
        if foldedByChoice.contains(id) {
            return folded.contains(id) || (fallback && !folded.contains("!" + id))
        }
        return foldsByDefault(id) ? !folded.contains("!" + id) : folded.contains(id)
    }
}

/// Agents that share a space (a herdr workspace, or whatever groups agents in another host) on one machine.
nonisolated struct SpaceGroup: Identifiable, Sendable {
    var id: String // machineID/spaceID, "group|machineID/spaceID" for another group of hubs
    var machineID: String
    var spaceID: String
    /// By Project can use a workspace ID when the session has no terminal space ID.
    var workspaceGroupID: String? = nil
    /// The group of hubs its machine is in (docs/protocol/multi-hub.md); "" = the default group.
    var group: String = ""
    var machineRef: MachineRef { MachineRef(group: group, id: machineID) }
    var name: String
    var projectFolder: AgentProjectFolder? = nil
    var index: Int
    var sessions: [Session] // in tab order
    /// By Project: the folder of agents in no space or workspace, gathered by it (`build`); nil for a space.
    var looseFolder: String? = nil
    /// The hub project key for whole-space todo links; nil outside a herdr workspace.
    var todoSpace: String? = nil
    var aggregate: SessionListCounts? = nil
    var bounded = false

    var headingLabel: String { [name, projectFolder?.qualifier].compactMap { $0 }.joined(separator: " · ") }
    /// Whether this group holds Agents running in the computer's home space (My terminals).
    var isHomeSpace: Bool { sessions.contains(where: \.isHomeSpace) }
    /// A terminal space its page lists (`SpaceView` finds agents by their space): not By Project's workspace or folder
    /// groups, nor the agents in no space.
    var opensAsSpace: Bool { workspaceGroupID == nil && looseFolder == nil && spaceID != "-" && !spaceID.isEmpty }
    /// The space the hub's space order names this group by (`SpaceOrder`, #19150): the rows' group attribute
    /// (`space_id`, else `workspace_id`); "" for the computer's agents in no space, By Project's folder groups too.
    var orderID: String { workspaceGroupID ?? (looseFolder == nil && spaceID != "-" ? spaceID : "") }

    static func withProjectFolders(_ groups: [Self], machines: [MachineRef: Machine]) -> [Self] {
        let sharedNames = Dictionary(grouping: groups, by: \.machineRef).mapValues { sameComputer in
            Dictionary(grouping: sameComputer) { $0.name.lowercased() }.filter { $0.value.count > 1 }
        }
        return groups.map { group in
            guard group.workspaceGroupID != nil || group.looseFolder != nil || (group.spaceID != "-" && !group.spaceID.isEmpty),
                  let folder = group.looseFolder ?? mainFolder(group.sessions) else { return group }
            let qualifier = sharedNames[group.machineRef]?[group.name.lowercased()] == nil ? nil
                : AgentProjectFolder.parentLabel(folder, home: machines[group.machineRef]?.home)
            var withFolder = group
            withFolder.projectFolder = AgentProjectFolder(machine: group.machineRef, cwd: folder, qualifier: qualifier)
            return withFolder
        }
    }

    var state: AgentState { sessions.map(\.countedState).min { $0.priority < $1.priority } ?? .idle }
    var updatedAt: Date { sessions.compactMap(\.updatedAt).max() ?? .distantPast }
    /// The same from the rows' times while the Agents list follows them (`AgentsFeed.time`): the list's structure
    /// does not change for time passing, so its agents' `updatedAt` may be older (docs/apple/ios-state.md「Step 3」).
    @MainActor func updatedAt(_ feed: AgentsFeed?) -> Date {
        sessions.compactMap { feed?.time($0.id) ?? $0.updatedAt }.max() ?? .distantPast
    }
    /// Where it sorts among spaces in the same state: its agents' `sortDate`, so a working agent's every line does not
    /// move the space (a busy hub pushes every two seconds: the spaces changed places under the finger, 2026-11-01).
    var sortDate: Date { sessions.map(\.sortDate).max() ?? .distantPast }
    /// Nothing going on: every agent quiet and none waiting on a /loop or background work.
    var isQuiet: Bool { sessions.allSatisfy { $0.isQuiet && !$0.isWaiting } }

    /// Its agents in a state as counted (`Session.countedState`: Waiting in the Background is not Working). A subtask that
    /// is a row only because its parent is not drawn is not counted, as on Android and the hub (`Session.isNestedSubtask`).
    func count(_ s: AgentState) -> Int {
        bounded ? aggregate?.state[s.rawValue] ?? 0 : sessions.filter { $0.countedState == s && !$0.isNestedSubtask }.count
    }
    /// Its agents that only wait in the background (#6045): counted apart, with a clock (`StateCounts`).
    var waitingInBackground: Int { sessions.filter { $0.waitsInBackground && !$0.isNestedSubtask }.count }

    /// The folder an agent works in: its workspace's, else its own; nil when it says neither.
    static func folder(_ s: Session) -> String? {
        let path = s.workspaceCWD.flatMap { $0.isEmpty ? nil : $0 } ?? s.cwd
        return path.isEmpty ? nil : path
    }

    /// The folder most of a space's agents work in (ties: the first by name).
    static func mainFolder(_ sessions: [Session]) -> String? {
        var counts: [String: Int] = [:]
        for row in sessions { if let path = folder(row) { counts[path, default: 0] += 1 } }
        return counts.min { left, right in left.value == right.value ? left.key < right.key : left.value > right.value }?.key
    }

    /// The directory most of a space's agents run in (ties: the first by name), by their own `cwd` as the shared core
    /// reads them (it has no `workspace_cwd`): what an agent in no space is matched to (`looseKey`).
    static func mainCwd(_ sessions: [Session]) -> String? {
        var counts: [String: Int] = [:]
        for row in sessions where !row.cwd.isEmpty { counts[row.cwd, default: 0] += 1 }
        return counts.min { left, right in left.value == right.value ? left.key < right.key : left.value > right.value }?.key
    }

    /// By Project (#19119): an agent in no space and no workspace (one outside any terminal) belongs to its directory's
    /// project. It joins the one space on its computer whose main directory that is; otherwise the agents of that
    /// directory are a group of their own, named after it. They were one group per computer, named after whichever came
    /// first: the same folder showed twice, and different folders under one name. The shared core groups the same way
    /// (native/app-core `space_groups`, spec/fixtures/sort `active_space_uses_rank_not_slots`).
    private static func looseKey(_ s: Session, spaces: [String: String]) -> (key: String, folder: String?) {
        guard !s.cwd.isEmpty else { return ("\(s.machineRef.path)/-", nil) }
        if let space = spaces["\(s.machineRef.path)\u{0}\(s.cwd)"] { return (space, nil) }
        return ("\(s.machineRef.path)/-/\(s.cwd)", s.cwd)
    }

    static func build(_ sessions: [Session], byProject: Bool = false) -> [SpaceGroup] {
        var groups: [String: SpaceGroup] = [:]
        var loose: [Session] = []
        for s in sessions where s.state.isLive {
            let spaceID = s.spaceID ?? "-"
            let workspace = byProject && (s.spaceID ?? "").isEmpty ? s.workspaceID.flatMap { $0.isEmpty ? nil : $0 } : nil
            if byProject && (s.spaceID ?? "").isEmpty && workspace == nil {
                loose.append(s)
                continue
            }
            add(s, key: "\(s.machineRef.path)/\(workspace ?? spaceID)", spaceID: spaceID, workspace: workspace, to: &groups)
        }
        if !loose.isEmpty {
            // A folder two spaces of one computer share is neither's: its agents stay a group of their own.
            var spaces: [String: String] = [:], shared: Set<String> = []
            for g in groups.values {
                guard let path = mainCwd(g.sessions) else { continue }
                let key = "\(g.machineRef.path)\u{0}\(path)"
                if spaces[key] != nil { shared.insert(key) } else { spaces[key] = g.id }
            }
            for key in shared { spaces[key] = nil }
            for s in loose {
                let (key, path) = looseKey(s, spaces: spaces)
                add(s, key: key, spaceID: "-", workspace: nil, to: &groups)
                if let path { groups[key]?.looseFolder = path }
            }
        }
        return groups.values.map { g -> (group: SpaceGroup, priority: Int, sortDate: Date) in
            var g = g
            // Tab order, as in herdr: an agent keeps its place whatever its state (the state shows on the row).
            // The agents of one tab together, in the order of their panes (#2320).
            g.sessions.sort(by: TabPanes.inTabOrder)
            return (group: g, priority: g.state.priority, sortDate: g.sortDate)
        }
        .sorted { a, b in
            if a.priority != b.priority { return a.priority < b.priority }
            return a.sortDate != b.sortDate ? a.sortDate > b.sortDate : a.group.id < b.group.id // one order on every render
        }
        .map(\.group)
    }

    private static func add(_ s: Session, key: String, spaceID: String, workspace: String?, to groups: inout [String: SpaceGroup]) {
        if groups[key] == nil {
            let todoSpace: String?
            if let id = s.spaceID, !id.isEmpty {
                todoSpace = s.spaceName.flatMap { $0.isEmpty ? nil : $0 } ?? id
            } else {
                todoSpace = nil
            }
            groups[key] = SpaceGroup(id: key, machineID: s.machineID, spaceID: spaceID, workspaceGroupID: workspace, group: s.group,
                                     name: s.displaySpaceName ?? s.folderName, index: s.spaceIndex ?? 0, sessions: [], todoSpace: todoSpace)
        }
        groups[key]!.sessions.append(s)
    }
}

extension DevGrouping {
    /// The groupings offered: 「按待办」 needs the hub's todos (an old hub answers 404 and has none), By Pinned the hub's
    /// direction tree (#4352).
    static func offered(supportsTodos: Bool, supportsDirections: Bool = false) -> [DevGrouping] {
        allCases.filter { (supportsTodos || $0 != .todo) && (supportsDirections || $0 != .direction) }
    }

    /// The grouping in use: a stored 「按待办」 falls back to 「按项目」 on a hub without todos; a stored By Pinned to By
    /// To-do (or By Project) on a hub without the direction tree, or before it is read.
    static func resolved(_ stored: DevGrouping, supportsTodos: Bool, supportsDirections: Bool = false) -> DevGrouping {
        if stored == .direction && !supportsDirections { return resolved(.todo, supportsTodos: supportsTodos) }
        return stored == .todo && !supportsTodos ? .space : stored
    }

    /// Whether the hub has the direction tree By Pinned is built from.
    @MainActor static var supportsDirections: Bool { AppModel.shared.directionTree != nil }

    /// `offered` and `resolved` for what the hub has now: its todos, its direction tree.
    @MainActor static var offeredNow: [DevGrouping] {
        offered(supportsTodos: TodoStore.shared.isSupported, supportsDirections: supportsDirections)
    }
    @MainActor static func resolvedNow(_ stored: DevGrouping) -> DevGrouping {
        resolved(stored, supportsTodos: TodoStore.shared.isSupported, supportsDirections: supportsDirections)
    }
}

/// How Develop groups its agents (the menu at the top left; remembered).
enum DevGrouping: String, CaseIterable, Identifiable {
    case repo, space, todo, state, machine, app, recent
    /// By Pinned direction (#4352): the hub's direction tree, direction → to-do → Agent → sub-Agent. Not the default.
    case direction
    /// What an app that never chose a grouping shows (#2108): machines → repositories → working trees, after Orca.
    static let standard = DevGrouping.repo
    var id: String { rawValue }
    var title: String {
        switch self {
        case .repo: String(localized: "By Repository")
        case .space: String(localized: "By Project")
        case .todo: String(localized: "By To-do")
        case .state: String(localized: "By Status [Chats View 5aa882]")
        case .machine: String(localized: "By Machine")
        case .app: String(localized: "By App")
        case .recent: String(localized: "Recently Used")
        case .direction: String(localized: "By Pinned")
        }
    }
    var symbol: String {
        switch self {
        case .repo: Theme.Icon.folder
        case .space: Theme.Icon.space
        case .todo: Theme.Icon.todo
        case .state: Theme.Icon.byState
        case .machine: Theme.Icon.machine
        case .app: Theme.Icon.byApp
        case .recent: Theme.Icon.recent
        case .direction: Theme.Icon.pin
        }
    }
}

/// How the Agents list orders its agents (the same menu): the state first (default), the latest update only, or the
/// fixed layout of computers, spaces, tabs and panes (#21953, the web's and Android's Fixed Order). Under By Status the
/// sections are the states, so only the rows' order inside them is the time either way. The hub keeps one choice every
/// device follows (`AgentsDisplayStore.sort`, #18750); this device's own (`dev.sort`) is for a hub that keeps none.
enum AgentSort: String, CaseIterable, Identifiable {
    case state, updated, structural
    var id: String { rawValue }
    var title: String {
        switch self {
        case .state: String(localized: "Priority [Agents Sort]")
        case .updated: String(localized: "Recently Updated")
        case .structural: String(localized: "Fixed Order")
        }
    }
    var symbol: String {
        switch self {
        case .state: Theme.Icon.byState
        case .updated: Theme.Icon.time
        case .structural: Theme.Icon.fixedOrder
        }
    }

    /// The hub's word for it (`sort` of `/api/v1/agents/display-settings`): Priority is the hub's `priority`.
    var hubWord: String {
        switch self {
        case .state: "priority"
        case .updated: "updated"
        case .structural: "structural"
        }
    }

    /// The order a hub's word names; nil for "" (nobody chose one) and a word this app does not know.
    init?(hubWord: String?) {
        guard let match = Self.allCases.first(where: { $0.hubWord == hubWord }) else { return nil }
        self = match
    }
}

/// The quick filters over the Agents list (the bar under the search field): one tap, stacked on the machine menu.
nonisolated enum AgentFilter: String, CaseIterable, Identifiable, Sendable {
    case all, needsYou, unread, working
    /// Working, but only waiting on background commands (#6045): its own chip, as on the web.
    case backgroundWaiting
    /// Where the agent was opened (#2526): a botmux session (Lark Group) or a herdr pane (Terminal).
    case feishu, terminal
    var id: String { rawValue }
    var title: String {
        switch self {
        case .all: String(localized: "All")
        case .needsYou: StateName.needsYou.text
        case .unread: StateName.unread.text
        case .working: StateName.working.text
        case .backgroundWaiting: String(localized: "Waiting in the background")
        case .feishu: SessionSource.feishu.label
        case .terminal: SessionSource.terminal.label
        }
    }
    var state: AgentState? {
        switch self {
        case .all, .feishu, .terminal, .backgroundWaiting: nil
        case .needsYou: .needsYou
        case .unread: .unread
        case .working: .working
        }
    }
    /// The chip's colors: the state's, or Waiting in the Background's lighter amber.
    @MainActor var tone: StatusTone? { self == .backgroundWaiting ? StatusPalette.backgroundWaiting : state?.tone }
    /// A mark in place of the chip's dot: Waiting in the Background's clock.
    var symbol: String? { self == .backgroundWaiting ? Theme.Icon.backgroundWaiting : nil }
    var source: SessionSource? {
        switch self {
        case .feishu: .feishu
        case .terminal: .terminal
        default: nil
        }
    }
    /// A muted agent that is working or finished unread is not counted or listed under Unread / Working (it sits under
    /// Muted); one that needs you still is, the same as the list's order (`AgentListOrder.rank`).
    func matches(_ s: Session, muted: Bool = false, hideAgentIntroducedUnread: Bool = false) -> Bool {
        if let source { return s.source == source }
        if self == .backgroundWaiting { return s.waitsInBackground && !muted }
        guard let state else { return true }
        if self == .unread && hideAgentIntroducedUnread && s.isAgentIntroduced { return false }
        // One that only waits in the background is not Working (#6045).
        return s.countedState == state && (state == .needsYou || !muted)
    }
}

/// What an Agents row is drawn from apart from what its body watches (`slotRow`): the values it is handed and the
/// list's own state. When the list's structure changes (a new order, on about half of a busy hub's pushes) each row
/// compares this key and skips its body when unchanged.
nonisolated struct SlotRowKey: Equatable, Sendable {
    var session: Session
    var context: Bool
    var inStateSection: Bool
    var cardLast: Bool?
    var showHost: Bool
    var depth: Int
    var pane: TabPanes.Role?
    var branch: Bool
    var searching: Bool
    /// While searching: a result's tap keeps the text searched for.
    var query: String
    var compact: Bool
    var floating: Bool
    var grouping: String
    var allMachines: Bool
    var machine: String?
    /// The row style (#2530) and its density: a style picked with the list open draws its rows again.
    var rowStyle: String?
    var dense: Bool
    var pinned: Bool
    var muted: Bool
    /// The Mac: the row of the agent open beside the list.
    var open: Bool
    /// Optional server-ranked Highlights reason, pin indicator, and duplicate-tag guard (#18803, #18885).
    var highlightReason: String? = nil
    var highlightPinned: Bool = false
    var hideTodoTag: Bool = false
    var forHighlights: Bool = false
    var pinnedOrder: [SessionKey]? = nil
}
