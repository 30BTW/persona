import PersonaKit
import PersonaWire
import SwiftUI
#if os(iOS)
import UIKit
#endif

/// Deep-link routing, transcript jump/quote/call navigation, handler wiring, review presentation,
/// and session/pane switching helpers for `ChatView`.
extension ChatView {
    /// Links on the wide Assistant stack are values so a sidebar pick can clear their details.
    func openLinkedDetail(_ page: HubLinkSheet) {
        if taskDetailByValue, let splitPush {
            splitPush.push(page)
        } else {
            hubSheet = page
        }
    }

    /// Opens a port of this conversation's machine: the phone listens for it and the sheet loads it from there; a
    /// port nothing listens on any more says so (its badge turns gray).
    /// A link to a page of a paired hub the app has itself (HubPageLink, #2696: the assistant's links to an agent, a
    /// conversation, a task, maybe one of its messages) opens that page here, not the web page. False: not one, or
    /// one the app cannot place (a conversation of a group whose assistant it does not know, another hub's task);
    /// the link opens as before.
    func openHubPage(_ url: URL) -> Bool {
        guard let (group, page) = model.hubPage(url, preferring: key.group) else { return false }
        let target: SessionKey
        let item: String?
        switch page {
        case .todo(let id):
            guard TodosLogic.isOnTodosHub(sessionGroup: group, hubGroup: model.hub?.group) else { return false }
            #if os(iOS)
            if model.returnToStartIfHidden(.todos) { return true }
            Haptics.tap()
            // To-dos split (#24893): on its own side of the To-dos place
            if TodosSplit.openTodo(id, model: model) { return true }
            #else
            Haptics.tap()
            #endif
            openLinkedDetail(.todo(id))
            return true
        case .agent(let machine, let session, let at):
            target = model.linkedSession(group, machine: machine, session: session)
            item = at
        case .conversation(let id, let at):
            guard let k = model.linkedConversation(group, id: id) else { return false }
            target = k
            item = at
        default:
            // Any other page of the route table (#9926): where the app has it, a detail over this chat.
            guard let opened = model.openHubPage(page, group: group) else { return false }
            Haptics.tap()
            if case .sheet(let page) = opened { openLinkedDetail(page) }
            return true
        }
        Haptics.tap()
        if target == key || target == shownKey { // this chat: only to the message
            if let item {
                entry = .message(item)
                scratch.entryPages = 0
                landEntry(currentLines())
            }
            return true
        }
        if case .agent = page {
            model.openLinkedAgent(target, item: item)
        } else {
            model.openLinked(target, item: item)
        }
        return true
    }

    /// The session's dev servers to preview (#150): an Agent chat on a computer whose hub has previews (the iPhone; the
    /// iPad keeps the card too, the Mac app is frozen).
    var canPreview: Bool {
        #if os(iOS)
        guard style == .dev, let s = session, s.assistant != true, !s.cwd.isEmpty,
              model.api(key.group)?.config.isDemo == false else { return false }
        return model.features(key.group).contains(PreviewLogic.feature)
        #else
        false
        #endif
    }

    /// Opens a port of the session's computer in the link card; `name`: the dev server it is (the card's subtitle).
    func openPort(_ l: PortLink, name server: String? = nil) {
        let machine = key.machineRef
        Task {
            do {
                let url = try await model.forwardedURL(l, machine: machine)
                let name = model.machine(machine)?.title ?? machine.id
                let named = server.flatMap { $0 == ":\(l.port)" ? nil : $0 }
                link = LinkTarget(url: url, forwarded: "\(name) :\(l.port)" + (named.map { " · \($0)" } ?? ""))
            } catch {
                model.toast = Toast(error.localizedDescription, style: .error)
            }
        }
    }

    /// What this render's actions do (`ChatActions`).
    /// The chat's actions for its rows (`ChatActions`). Built in a few functions of their own (#24562): unoptimized,
    /// making each closure holds a copy of this view on the stack, and all of them in one function reserved 250 KB on
    /// entry, which took the session page's first render past its budget (`MainPagesStackTests`).
    var handlers: ChatActions.Handlers {
        var h = ChatActions.Handlers()
        fileAndLinkHandlers(&h)
        imageHandlers(&h)
        jumpHandlers(&h)
        reviewHandlers(&h)
        return h
    }

    @inline(never) func fileAndLinkHandlers(_ h: inout ChatActions.Handlers) {
        h.openFile = { [model, key] path in file = FileRef(group: key.group, machineID: key.machineID, path: path, cwd: model.latest(key)?.cwd) }
        h.openFileAt = { [model, key] path, line in
            file = FileRef(group: key.group, machineID: key.machineID, path: path, cwd: model.latest(key)?.cwd, line: line)
        }
        // A link to this machine's localhost is one of its ports, opened through the hub (docs/operations/ports.md).
        // The hub's own pages first: a hub on the agent's machine (or the phone's localhost, a mock) would read as a port.
        h.openLink = { [model, key] url in
            if openHubPage(url) { return }
            if let l = PortLinks.link(url, hostnames: model.hostnames(of: key.machineRef)) { openPort(l) } else { link = LinkTarget(url: url, manager: linkManagerNow) }
        }
        h.openPort = { openPort($0) }
        h.openAppLink = { openHubPage($0) }
    }

    @inline(never) func imageHandlers(_ h: inout ChatActions.Handlers) {
        h.viewImages = { if viewingImages == nil { viewingImages = $0 } }
        h.attachImage = { [model, key] img in model.composerInbox[key, default: []].append(img) }
        h.loadImage = { [model, key] path in
            guard let f = try? await model.api(key.group)?.file(machine: key.machineID, path: path, cwd: nil), let data = f.data else { return nil }
            return ImagePayload(mime: f.mime ?? "image/jpeg", data: data)
        }
        // The session on screen: a subagent's items live in its own transcript.
        h.loadFullText = { [model, shownKey] id in
            guard let api = model.api(shownKey.group) else { throw CancellationError() }
            return try await api.fullItem(shownKey, id: id).text ?? ""
        }
    }

    @inline(never) func jumpHandlers(_ h: inout ChatActions.Handlers) {
        h.openSubagent = { toolUseID in
            if let a = model.latest(key)?.subagents?.first(where: { $0.toolUseID == toolUseID }) {
                if host == nil {
                    overviewUI.openDetail(.embedded(parent: key, agent: a), fromOverview: false)
                } else {
                    view(a)
                }
            }
        }
        h.openWorkflowAgent = { openWorkflowAgent($0) }
        h.openPlan = { plan in
            historicalPlan = plan.callID == latestPlan?.callID ? nil : plan
            planOpen = true
        }
        h.openFold = openFold
        h.jumpToCall = { jumpToCall($0) }
        h.jumpToCardLine = { jumpToLine($0) }
        h.openQuote = { jumpToQuoted($0) }
    }

    @inline(never) func reviewHandlers(_ h: inout ChatActions.Handlers) {
        h.openTurnBranchReview = {
            #if os(iOS)
            if TurnReviewRouting.route(targetFile: nil, canReview: canReviewTurnChangesNow, cwd: model.latest(key)?.cwd) == .review(targetFile: nil) {
                actions.pendingReviewFallback = nil
                reviewRequest = ReviewRequest(scope: .branch)
            }
            #endif
        }
        h.openTurnChangedFile = { [model, key] changed in
            switch TurnReviewRouting.route(targetFile: changed.path, canReview: canReviewTurnChangesNow, cwd: model.latest(key)?.cwd) {
            case .review(let target):
                #if os(iOS)
                actions.pendingReviewFallback = nil
                reviewRequest = ReviewRequest(scope: .branch, targetFile: target)
                #else
                file = FileRef(group: key.group, machineID: key.machineID, path: target ?? changed.path, cwd: model.latest(key)?.cwd)
                #endif
            case .file(let path):
                file = FileRef(group: key.group, machineID: key.machineID, path: path, cwd: model.latest(key)?.cwd)
            case .none:
                break
            }
        }
    }

    #if os(iOS)
    func loadEarlierDirectionFeed() async {
        guard let api = model.api(key.group)?.manager(feedManager) else { return }
        if let current = TasksStore.shared.load(key.sessionID, refreshTodos: false, api: api) { await current.value }
        guard !Task.isCancelled else { return }
        do {
            try await TasksStore.shared.loadEarlierFeed(key.sessionID, api: api)
            if !Task.isCancelled { earlierFeedFailed = false }
        } catch {
            if !Task.isCancelled { earlierFeedFailed = true }
        }
    }

    func openDirectionMessageLink(_ item: String) async {
        let key = shownKey
        defer {
            if directionLinkRequest == item { directionLinkRequest = nil; entry = nil }
        }
        guard let history = store.history, let api = model.api(key.group) else { return }
        do {
            let items = try await api.linkedItems(key, itemID: item, history: history)
            let rows = await Task.detached(priority: .userInitiated) {
                ChatStore.buildRows(ChatStore.withImageRefs(items, key))
            }.value
            guard !Task.isCancelled, shownKey == key, store.history == history,
                  directionLinkRequest == item, api.sameSettingsScope(as: model.api(key.group)) else { return }
            directionLink = DirectionMessageLink(id: item, rows: rows)
        } catch {
            if !Task.isCancelled { model.show(error) }
        }
    }
    #endif

    /// Both the request and every wait are bounded and fenced against leaving the page or rewriting its history.
    func jumpToInput(_ mark: EdgeMark) async {
        invalidateScrollWork()
        let generation = jumpRun.generation
        let key = shownKey, store = store, history = store.history
        guard let api = model.api(key.group) else { return }
        let opening = questionReadOpening
        defer { if navigationJump == mark { navigationJump = nil } }
        let deadline = ContinuousClock.now + .seconds(60)
        // An older page came in for this pick: the line is far from anything laid out (#25685).
        var loadedOlder = false
        for _ in 0...Self.entryPageLimit {
            guard jumpRun.generation == generation, !Task.isCancelled, shownKey == key, store.history == history,
                  model.api(key.group)?.config == api.config, ContinuousClock.now < deadline else { return }
            while (store.isRebuilding || store.isLoadingOlder), !Task.isCancelled, ContinuousClock.now < deadline {
                try? await Task.sleep(for: .milliseconds(20))
            }
            guard jumpRun.generation == generation, !Task.isCancelled, shownKey == key, store.history == history, ContinuousClock.now < deadline else { return }
            if let line = ChatUserNavigation.line(for: mark, lines: currentLines()) {
                #if os(iOS)
                if let receipt = line.questionRead, let (hub, conversation) = opening { hub.jump(receipt, in: conversation) }
                #endif
                if loadedOlder { landOnLoadedLine(line.id) } else { jumpToLine(line.id) }
                return
            }
            #if os(iOS)
            if store.showingEarlierHistory, let seq = mark.seq, seq <= (store.clearFloorSeq ?? -1) {
                directionLinkRequest = mark.id
                return
            }
            #endif
            guard store.hasMore, let first = store.items.first(where: { $0.seq > (store.clearFloorSeq ?? -1) }) else { break }
            store.isLoadingOlder = true
            do {
                let foldQuery = model.historyFoldQuery(for: key)
                let page = try await api.items(key, beforeSeq: first.seq, turns: ChatUserNavigation.initialCount,
                                               foldBackground: foldQuery.foldBackground,
                                               timelineMeta: foldQuery.timelineMeta, foldClasses: foldQuery.foldClasses)
                store.isLoadingOlder = false
                guard jumpRun.generation == generation, !Task.isCancelled, shownKey == key, store.history == history,
                      model.api(key.group)?.config == api.config,
                      page.history == nil || page.history == history else { return }
                guard let earlier = page.items.first, earlier.seq < first.seq else { break }
                store.prepend(page.items, hasMore: page.hasMore)
                store.recordTimelineEntries(page.timelineEntries)
                loadedOlder = true
            } catch {
                store.isLoadingOlder = false
                if error.isHistoryNotFound, !Task.isCancelled, shownKey == key, store.history == history,
                   model.api(key.group)?.config == api.config { store.prepend([], hasMore: false) }
                if !Task.isCancelled { model.show(error) }
                return
            }
        }
        if !Task.isCancelled { model.show(APIError(status: 0, message: String(localized: "Couldn't load this message. Try again."))) }
    }

    /// Brings a line of the loaded chat to the middle of the list and lights it up, as a quote's does; the list stops
    /// following the newest.
    func jumpToLine(_ id: String) {
        userScrolled = true
        entry = nil
        setFollow { $0.read() }
        land {
            withAnimation(Theme.Motion.reduced ? nil : Theme.Motion.standard) { position.scrollTo(id: id, anchor: .center) }
            try await Task.sleep(for: .milliseconds(250))
            quoteFlash = QuoteFlashMark(line: id)
        }
    }

    /// A line that came in with an older page just now (the navigator's pick, #25685): neither it nor the rows between
    /// it and the screen have been laid out, so an animated scroll aimed by their estimated heights and came to rest a
    /// message or two off it, either way. It is put there at once, looked for again once the rows around it are laid
    /// out, as a chat opening on its saved place lands (`landEntry`), and then lit up.
    func landOnLoadedLine(_ id: String) {
        userScrolled = true
        entry = nil
        setFollow { $0.read() }
        let key = shownKey
        land {
            guard shownKey == key else { return }
            position.scrollTo(id: id, anchor: .center)
            try await Task.sleep(for: .milliseconds(300))
            // A finger that took the list meanwhile has decided where it reads.
            guard shownKey == key, pin.list?.isTracking != true else { return }
            position.scrollTo(id: id, anchor: .center)
            try await Task.sleep(for: .milliseconds(100))
            guard shownKey == key else { return }
            quoteFlash = QuoteFlashMark(line: id)
        }
    }

    /// A note's or a to-do's block from Add as Context (#3721) leads back to it, as a card's link does
    /// (`persona://kb/<kind>/<id>`, `persona://task/<id>`); false for any other block.
    func openContextLink(_ ref: ContextRef) -> Bool {
        guard ref.kind == "context", let c = URLComponents(string: ref.url), c.scheme == "persona" else { return false }
        let parts = c.percentEncodedPath.split(separator: "/").compactMap { String($0).removingPercentEncoding }
        switch c.host {
        case "task" where parts.count == 1:
            TasksStore.shared.detailTask = parts[0]
            return true
        case "kb" where parts.count >= 2 && KBKind(rawValue: parts[0]) != nil:
            let id = parts.dropFirst().joined(separator: "/")
            openedKnowledge = KBEntry(kind: parts[0], id: id, name: id, relevance: 0)
            return true
        default:
            return false
        }
    }

    /// From a quote in a sent bubble to the message it quotes (#986): brought to the middle of the list and lit up
    /// for a moment. False when it is not in the loaded chat (an older page, another conversation): the block shows
    /// its whole text instead.
    /// `hold`: how long the message stays lit (`Theme.Quote.landingHold` where the chat opened at it).
    func jumpToQuoted(_ ref: ContextRef, hold: Duration = Theme.Quote.flashHold) -> Bool {
        if ref.isForward { return openForwarded(ref) }
        if openContextLink(ref) { return true }
        guard ref.kind == "quote", !ref.msg.isEmpty else { return false }
        let opening = questionReadOpening
        if jumpToMessage(ref.msg, hold: hold, opening: opening) { return true }
        #if os(iOS)
        if store.clearFloorSeq != nil {
            directionLinkRequest = ref.msg
            return true
        }
        #endif
        let msgID = ref.msg
        land {
            if await editBranches.openArchivedItemIfFound(key: shownKey, itemID: msgID, model: model) {
                try await Task.sleep(for: .milliseconds(120))
                _ = jumpToMessage(msgID, hold: hold, opening: opening)
            }
        }
        return false
    }

    /// Finds the pending cards' messages in the loaded chat (`CardSource`) and how View in Chat goes to one (#9392).
    func findCardSources() {
        let items = store.items
        var found: [String: String] = [:]
        for card in pendingCards where card.interaction.sessionKey == shownKey {
            found[card.id] = CardSource.item(for: card.interaction, in: items)
        }
        if cardSources.items != found { cardSources.items = found }
        // After the card has folded (`InteractionPanel`): the list's new height first, then the jump, which lands where
        // the list measured it.
        cardSources.open = { id in
            let opening = questionReadOpening
            land {
                try await Task.sleep(for: .milliseconds(400))
                _ = jumpToMessage(id, opening: opening)
            }
        }
    }

    /// Brings message `msg` (an item's id) of the loaded chat to the middle of the list and lights it up for `hold`, opening
    /// the work line it is folded in; the list stops following the newest. False when it is not in the loaded chat.
    func jumpToMessage(_ msg: String, hold: Duration = Theme.Quote.flashHold,
                       opening: ChatQuestionReadDisplay.Opening?, stillMatches: (() -> Bool)? = nil) -> Bool {
        var target: String?
        var lines = currentLines()
        if let record = ChatLines.processRecord(holding: msg, in: lines), stillMatches?() != false {
            var t = Transaction()
            t.disablesAnimations = true
            withTransaction(t) {
                if case .feed = record.content {
                    if let owner = ChatLines.processOwner(of: record.id, in: lines), !isOpen(owner) { flipWork(owner) }
                } else {
                    revealRecord(record.id)
                }
            }
            lines = currentLines()
            if record.id == msg || record.id == "feed-" + msg { target = record.id }
        }
        for line in lines {
            switch line.content {
            case .supervisionInput(let item) where item.id == msg && line.processParentID != nil:
                target = line.id
            case .row, .recaps, .answerPart:
                if line.holds(msg) {
                    target = line.id
                    #if os(iOS)
                    if let receipt = line.questionReadPart?.target, let (hub, conversation) = opening, stillMatches?() != false {
                        hub.jump(receipt, in: conversation)
                    }
                    #endif
                }
            case .work(let wid, let items, let live, _, _):
                // The agent's words before its last ones are in the work line: open it, go to that step.
                if let item = items.first(where: { if case .text(let i) = $0 { i.id == msg } else { false } }) {
                    if !isOpen(wid, live: live) {
                        var t = Transaction()
                        t.disablesAnimations = true
                        withTransaction(t) { flipWork(wid) }
                    }
                    target = wid + "/" + item.id
                }
            case .workStep(let group, let item, _):
                if case .text(let i) = item, i.id == msg { target = group + "/" + item.id }
            default: break
            }
            if target != nil { break }
        }
        guard let target else { return false }
        userScrolled = true
        setFollow { $0.read() }
        land {
            try await Task.sleep(for: .milliseconds(120)) // an opened work line's steps are laid out first
            guard stillMatches?() != false else { return }
            withAnimation(Theme.Motion.standard) { position.scrollTo(id: target, anchor: .center) }
            try await Task.sleep(for: .milliseconds(250))
            guard stillMatches?() != false else { return }
            quoteFlash = QuoteFlashMark(line: target, hold: hold)
        }
        return true
    }

    /// A forward's card (#3807): its original chat, at the message, when this app has that chat; else the card opens to
    /// the whole text.
    func openForwarded(_ ref: ContextRef) -> Bool {
        guard let o = ForwardMessage.origin(ref) else { return false }
        let origin = SessionKey(group: key.group, machineID: o.machine, sessionID: o.session)
        guard model.session(origin) != nil else { return false }
        model.openLinked(origin, item: o.item)
        return true
    }

    /// Finds the rendered line id for `toolUseID` after its enclosing supervision/work/run lines have been opened.
    func renderedLineID(forCall id: String, in lines: [ChatLine]) -> String? {
        for line in lines {
            switch line.content {
            case .workStep(_, .step(.call(let c)), _) where c.use.toolUseID == id:
                return line.id
            case .agentOut(_, let c) where c.use.toolUseID == id:
                return line.id
            case .collaboration(let activity) where activity.call.use.toolUseID == id:
                return line.id
            case .agents(_, let calls, _, _) where calls.contains(where: { $0.use.toolUseID == id }):
                return line.id
            case .row(.tools(let steps)) where steps.contains(where: { if case .call(let c) = $0 { c.use.toolUseID == id } else { false } }):
                return line.id
            default:
                break
            }
        }
        return nil
    }

    /// From a background task's notice to the call that started it: opens the work line it is folded in and brings
    /// the step into view (rows of the newest end hold still; the list stops following it).
    func jumpToCall(_ id: String) {
        func holds(_ steps: [ToolStep]) -> String? {
            for case .call(let c) in steps where c.use.toolUseID == id { return c.id }
            return nil
        }
        func locate(in lines: [ChatLine], supervisionID: String? = nil) -> (supervisionID: String?, target: String)? {
            for line in lines {
                switch line.content {
                case .work(let wid, let items, let live, _, _):
                    let steps = items.compactMap { if case .step(let s) = $0 { s } else { nil } }
                    if let step = holds(steps) {
                        var t = Transaction()
                        t.disablesAnimations = true
                        if let sid = supervisionID { withTransaction(t) { revealRecord(sid) } }
                        if !isOpen(wid, live: live) {
                            withTransaction(t) { flipWork(wid) }
                        }
                        if StyleSpec.current.components == .beautiful, let run = runID(holding: step, group: wid, items: items), !isRunOpen(run) {
                            withTransaction(t) { _ = openRuns.insert(run) }
                        }
                        let resolved = renderedLineID(forCall: id, in: currentLines()) ?? (wid + "/" + step)
                        return (supervisionID, resolved)
                    }
                case .row(.tools(let steps)):
                    if holds(steps) != nil {
                        if let sid = supervisionID {
                            var t = Transaction()
                            t.disablesAnimations = true
                            withTransaction(t) { revealRecord(sid) }
                        }
                        return (supervisionID, line.id)
                    }
                case .collaboration(let activity) where activity.call.use.toolUseID == id:
                    if let sid = supervisionID {
                        var t = Transaction()
                        t.disablesAnimations = true
                        withTransaction(t) { revealRecord(sid) }
                    }
                    return (supervisionID, line.id)
                case .supervision(let sid, let inner, _, _):
                    if let found = locate(in: inner, supervisionID: supervisionID ?? sid) { return found }
                case .backgroundGroup(let gid, let members, _, _):
                    for member in members {
                        guard case .round(let round) = member else { continue }
                        if let found = locate(in: [round], supervisionID: gid) { return found }
                    }
                default: break
                }
            }
            return nil
        }
        guard let found = locate(in: ChatLines.navigationLines(currentLines())) else {
            Haptics.attention()
            return
        }
        let target = found.target
        userScrolled = true
        setFollow { $0.read() }
        Haptics.tap()
        land {
            try await Task.sleep(for: .milliseconds(160)) // the opened work line's steps are laid out first
            withAnimation(Theme.Motion.standard) { position.scrollTo(id: target, anchor: .center) }
        }
    }

    /// Opening a work line the page folded fetches its steps (docs/protocol/protocol.md「Folded work」).
    /// The pin holds the work line's header until they are in (`ChatPin.awaiting`, #3757).
    var openFold: (Item) async throws -> Void {
        #if canImport(PersonaAgentSwitch)
        { [model, shownKey, pin, engineHistory] fold in
            try await pin.awaiting {
                if let legSessionID = engineHistory.sourceSessionID(forFold: fold) {
                    try await engineHistory.expandFold(
                        sessionID: legSessionID,
                        fold: fold,
                        machineRef: shownKey.machineRef,
                        api: model.api(shownKey.group)
                    )
                    return
                }
                try await model.unfold(shownKey, fold)
            }
        }
        #else
        { [model, shownKey, pin] fold in try await pin.awaiting { try await model.unfold(shownKey, fold) } }
        #endif
    }

    /// The "…" menu, in the custom header (Agents) or the system bar (assistant).
    /// Opens the review of this session's changes, when the hub reviews (`git_review`) and the session has a folder; nil
    /// on the Mac (frozen) and elsewhere. `nil` scope: the one the session last used.
    var openReview: ((GitReviewScope?) -> Void)? {
        #if os(iOS)
        guard style == .dev, model.features(key.group).contains("git_review"), let cwd = session?.cwd, !cwd.isEmpty else { return nil }
        return { scope in
            actions.pendingReviewFallback = nil
            reviewRequest = ReviewRequest(scope: scope)
        }
        #else
        return nil
        #endif
    }

    #if os(iOS)
    func reviewPage(_ r: ReviewRequest) -> some View {
        let sessionKey = key
        let cwd = session?.cwd ?? ""
        return ReviewPage(key: sessionKey, cwd: cwd, scope: r.scope, targetFile: r.targetFile,
                          onFallbackFile: { path in
                              actions.pendingReviewFallback = (
                                  sessionKey: sessionKey,
                                  ref: FileRef(group: sessionKey.group, machineID: sessionKey.machineID, path: path, cwd: cwd)
                              )
                          },
                          api: { [model, sessionKey] in model.api(sessionKey.group) })
            .environment(model)
            .presentationSizing(.page) // the iPad's too: room for the diffs, not the small form
    }

    func handleReviewDismiss() {
        guard let pending = actions.pendingReviewFallback else { return }
        actions.pendingReviewFallback = nil
        guard pending.sessionKey == key else { return }
        file = pending.ref
    }

    var agentMenuHandlers: AgentMenuHandlers {
        let handlers = AgentMenuHandlers()
        handlers.navigate = { _, destination in
            switch destination {
            case .terminal(let resume):
                if resume { resumeInTerminal() } else { openTerminal() }
            case .pane(let target):
                withAnimation(Theme.Motion.standard) { pane = target }
            case .review:
                openReview?(nil)
            case .preview:
                previewing = true
            case .subagents:
                overviewUI.openOverview(focus: .subagents)
            case .sideSessions:
                sideUI.showList = true
            case .space:
                if let space = session?.spaceKey { openSpace?(space) }
            case .share:
                if session?.assistant != true, session?.unlisted != true { sharingAgentSession = true }
            }
        }
        handlers.rename = { renaming = $0 }
        handlers.close = { closing = $0 }
        handlers.delete = { deleting = $0 }
        handlers.linkTodo = { AgentMenuRouting.shared.linkingSession = $0 }
        handlers.openTodo = { _ in showTodoDetail = true }
        handlers.takeover = { session in
            Task {
                if let adopted = await takeoverCoordinator.takeOver(session, model: model) {
                    model.adopt(adopted)
                    switchTo(adopted.key)
                }
            }
        }
        handlers.continueInNewSession = { session in
            Task {
                if let adopted = await takeoverCoordinator.continueInNewSession(session, model: model) {
                    model.adopt(adopted)
                    switchTo(adopted.key)
                }
            }
        }
        return handlers
    }

    func takeAgentMenuDestination() {
        guard let session, let destination = AgentMenuRouting.shared.take(key) else { return }
        agentMenuHandlers.navigate(session, destination)
    }
    #endif

    /// Whether `target` has a real launch call or folded child card anchor in the parent chat's loaded transcript.
    /// Drives whether "Show in chat" is offered on `SubagentDetailPage`.
    func canShowSubagentInChat(_ target: SubagentOverview.Target) -> Bool {
        let lines = currentLines()
        switch target {
        case .embedded(_, let agent):
            guard let callID = agent.toolUseID, !callID.isEmpty else { return false }
            return ChatLines.hasCallTarget(callID, in: lines)
        case .session(let childKey):
            return ChildSessionLines.target(of: childKey, in: ChatLines.navigationLines(lines)) != nil
        }
    }

    /// Scrolls the parent chat to the launch call or folded child card for `target` ("Show in chat").
    func showSubagentInChat(_ target: SubagentOverview.Target) {
        switch target {
        case .embedded(_, let agent):
            if let callID = agent.toolUseID {
                jumpToCall(callID)
            }
        case .session(let childKey):
            jumpToChildSession(childKey)
        }
    }

    /// Expands the enclosing supervision/work group and `ChildSessionCard` for `childKey`, then scrolls the transcript
    /// directly to that real child card anchor.
    func jumpToChildSession(_ childKey: SessionKey) {
        guard let target = ChildSessionLines.target(of: childKey, in: ChatLines.navigationLines(currentLines())) else {
            Haptics.attention()
            return
        }
        var t = Transaction()
        t.disablesAnimations = true
        withTransaction(t) {
            if let sid = target.supervisionID { revealRecord(sid) }
            if !isOpen(target.groupID) {
                flipWork(target.groupID)
            }
        }
        model.requestRevealChild(childKey)
        userScrolled = true
        setFollow { $0.read() }
        Haptics.tap()
        let lineID = target.lineID
        land {
            try await Task.sleep(for: .milliseconds(160)) // allow popped detail transition + opened work steps to lay out
            withAnimation(Theme.Motion.standard) { position.scrollTo(id: lineID, anchor: .center) }
            try await Task.sleep(for: .milliseconds(250))
            quoteFlash = QuoteFlashMark(line: lineID)
        }
    }

    func back() {
        if pane != .chat { withAnimation(Theme.Motion.standard) { pane = .chat } } else if let host { host.leave() }
        else if backShowsList, let showList { showList.show() } else { dismissChat.action?() }
    }

    /// Resume in Terminal (#5521): the terminal comes up over the page and resumes the stopped Agent there (TerminalPanel's
    /// Resume Session, `session.start` with its id), so its progress, an error and then the Agent itself show in one place.
    func resumeInTerminal() {
        resumeOnOpen = true
        openTerminal()
    }

    /// The stopped line's Resume: as Resume in Terminal.
    var resumeHere: (() -> Void)? {
        resumeInTerminal
    }

    /// Terminal: it comes up from the bottom over the page.
    func openTerminal() {
        showTerminal = true
    }

    /// A swipe to the right goes back toward the chat (from Git to files, from files to the chat).
    func swipePane(forward: Bool) {
        guard style == .dev else { return }
        let order = panes.filter { $0 != .terminal }
        guard let i = order.firstIndex(of: pane) else { return }
        let j = forward ? i + 1 : i - 1
        guard order.indices.contains(j) else { return }
        Haptics.tap()
        withAnimation(Theme.Motion.standard) { pane = order[j] }
    }

    /// A hub link asked for one of this chat's messages (AppModel.messageJump): the entry target from now; taken once.
    func takeMessageJump() -> Bool {
        guard let j = model.messageJump, j.key == key else { return false }
        if j.item == nil, style != .assistant || backgroundActivity { return false }
        model.messageJump = nil
        #if os(iOS)
        directionLinkRequest = nil
        #endif
        scratch.entryPages = 0
        #if os(iOS)
        if let source = j.starred {
            guard let api = model.api(key.group) else {
                model.toast = Toast(String(localized: "Couldn't check the original message. Try again."))
                return false
            }
            if viewing != nil { view(nil) }
            entry = .starred(j)
            checkedStar = nil
            Task {
                let result = await StarredStore.readOriginal(source, key: key, api: api)
                guard entry == .starred(j), shownKey == j.key, api.sameSettingsScope(as: model.api(key.group)) else { return }
                if result == .verified {
                    checkedStar = j.id
                    landEntry(currentLines())
                } else {
                    entry = nil
                    model.toast = Toast(result == .unavailable ? String(localized: "The original message is unavailable.") :
                        String(localized: "Couldn't check the original message. Try again."))
                }
            }
            return true
        }
        #endif
        if let card = j.card {
            entry = .card(card)
            return true
        }
        if let item = j.item {
            entry = .message(item)
        } else {
            jumpToEnd()
        }
        return true
    }

    /// A "Done" notification for this chat asked for its latest answer (AppModel.latestAnswerFor); taken once.
    func takeLatestAnswer() -> Bool {
        guard model.latestAnswerFor == key else { return false }
        model.latestAnswerFor = nil
        return true
    }
}
