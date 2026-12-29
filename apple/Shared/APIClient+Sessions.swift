import Foundation
import PersonaClientInfo
import PersonaWire

// MARK: Sessions, transcript items, messaging, rewind & modes

nonisolated extension APIClient {
    nonisolated struct SessionsResponse: Decodable, Sendable { var sessions: [Session] }
    struct SessionResponse: Decodable { var session: Session }
    struct ItemsResponse: Decodable, Sendable {
        var items: [Item]
        var hasMore: Bool
        var history: String?
        var toSeq: Int?
        var committedToSeq: Int?
        var clearFloorSeq: Int?
        var fromSeq: Int?
        var tailBranches: [BranchSummary]?
        /// Optional server display metadata returned when `timeline_meta=1` is negotiated.
        var timelineEntries: [TimelineEntryMeta]?
        /// True when the hub served a degraded fallback snapshot rather than the authoritative transcript tail.
        var fallback: Bool?
        /// A page counted back from the end (no from: it does not continue anything).
        var span: ItemSpan { ItemSpan(history: history, from: nil, to: toSeq, committedToSeq: committedToSeq, clearFloorSeq: clearFloorSeq) }
        enum CodingKeys: String, CodingKey {
            case items, history, fallback
            case fromSeq = "from_seq", clearFloorSeq = "clear_floor_seq"
            case hasMore = "has_more", toSeq = "to_seq", committedToSeq = "committed_to_seq", tailBranches = "tail_branches"
            case timelineEntries = "timeline_entries"
        }
    }
    struct ScreenResponse: Decodable { var text: String; var status: SessionStatus? }
    func sessions() async throws -> [Session] {
        stamp(try await getDecodedOffMain("/api/v1/sessions", as: SessionsResponse.self).sessions)
    }

    struct StartRequest: Encodable {
        var machineID: String
        var cwd: String
        var launcher: String
        /// The launcher's actual agent when a synchronous start needs it on the wire; nil preserves older starts.
        var agentType: String? = nil
        var prompt: String?
        var resumeSessionID: String?
        var workspaceID: String?
        /// The selected workspace's host; nil opens in the machine's default host.
        var host: String? = nil
        var permissionMode: String? = nil
        var effort: String? = nil
        /// The model picked in New Agent for this start (`LauncherModels`); nil: the launcher's, or Model Settings'.
        var model: String? = nil
        /// The herdr tab's name; nil: the hub makes one from the first message (else agent-<n>).
        var tabName: String? = nil
        /// Answer at once with the session it is going to be and start it in the background (docs/protocol/protocol.md「New session」).
        var async: Bool? = nil
        /// What the tab name is made from when the first message is sent as a message of its own (not `prompt`).
        var nameHint: String? = nil
        var todoID: String? = nil
        /// Claude Code's ultracode for this start (#3427): only `true` is ever sent (a new Claude is off anyway, and an
        /// older hub would ignore the field rather than refuse it); nil leaves it out.
        var ultracode: Bool? = nil
        var orchestrator: OrchestratorConfig? = nil
        enum CodingKeys: String, CodingKey {
            case cwd, launcher, prompt, host, effort, orchestrator, async, model, ultracode
            case machineID = "machine_id", agentType = "agent_type", resumeSessionID = "resume_session_id", workspaceID = "workspace_id",
                 permissionMode = "permission_mode", tabName = "tab_name", nameHint = "name_hint", todoID = "todo_id"
        }
    }

    func start(_ req: StartRequest) async throws -> Session {
        var body = req
        body.prompt = req.prompt
        return stamp(try await post("/api/v1/sessions", body: body, timeout: req.async == true ? 20 : 110, as: SessionResponse.self).session)
    }

    struct CodexTakeoverInfo: Decodable, Sendable {
        var running: Bool
        var canResume: Bool
        var reason: String?
        var token: String
        var cwd: String
        var transcriptPath: String
        var continuationPrompt: String
        enum CodingKeys: String, CodingKey {
            case running, reason, token, cwd
            case canResume = "can_resume", transcriptPath = "transcript_path", continuationPrompt = "continuation_prompt"
        }
    }

    private func codexTakeoverPath(machine: String, session: String) -> String {
        "/api/v1/machines/\(TodosLogic.pathComponent(machine))/codex/\(TodosLogic.pathComponent(session))/takeover"
    }

    func codexTakeoverInfo(machine: String, session: String) async throws -> CodexTakeoverInfo {
        try await get(codexTakeoverPath(machine: machine, session: session))
    }

    func codexTakeover(machine: String, session: String, token: String, confirmStop: Bool) async throws -> Session {
        struct Body: Encodable { var token: String; var confirmStop: Bool; enum CodingKeys: String, CodingKey { case token; case confirmStop = "confirm_stop" } }
        return stamp(try await post(codexTakeoverPath(machine: machine, session: session), body: Body(token: token, confirmStop: confirmStop),
                                   timeout: 110, as: SessionResponse.self).session)
    }

    struct ClaudeTakeoverInfo: Decodable, Sendable {
        var running: Bool
        var canResume: Bool
        var reason: String?
        var token: String?
        enum CodingKeys: String, CodingKey {
            case running, reason, token
            case canResume = "can_resume"
        }
    }

    private func claudeTakeoverPath(machine: String, session: String) -> String {
        "/api/v1/machines/\(TodosLogic.pathComponent(machine))/claude/\(TodosLogic.pathComponent(session))/takeover"
    }

    func claudeTakeoverInfo(machine: String, session: String) async throws -> ClaudeTakeoverInfo {
        try await get(claudeTakeoverPath(machine: machine, session: session))
    }

    func claudeTakeover(machine: String, session: String, token: String, confirmStop: Bool) async throws -> Session {
        struct Body: Encodable { var token: String; var confirmStop: Bool; enum CodingKeys: String, CodingKey { case token; case confirmStop = "confirm_stop" } }
        return stamp(try await post(claudeTakeoverPath(machine: machine, session: session), body: Body(token: token, confirmStop: confirmStop),
                                   timeout: 110, as: SessionResponse.self).session)
    }
    /// Answers the shell question a session's start stopped on. The hub keeps the same session and starts it in that tab.
    func continueStart(_ k: SessionKey, choice: String) async throws -> Session? {
        struct Body: Encodable { var choice: String }
        struct Response: Decodable { var session: Session? }
        let session = try await post(sp(k) + "/start/continue", body: Body(choice: choice), as: Response.self).session
        return session.map { stamp($0) }
    }

    /// Genuine user-input identities and full-history ordinals, without loading transcript bodies.
    func userInputIndex(_ k: SessionKey, includeBeforeClear: Bool = false) async throws -> ChatUserInputIndex {
        var query = ["user_inputs": "1", "meta_only": "1", "lazy_images": "1"]
        if includeBeforeClear { query["include_before_clear"] = "1" }
        let index = try await getDecodedOffMain(sp(k) + "/items", query: query, as: ChatUserInputIndex.self)
        guard index.isValid else { throw APIError(status: 0, message: "incomplete user input index") }
        return index
    }

    /// Tells the hub, on every read of items, what the iOS app draws in chats by itself: out-of-band `tool_views` and the
    /// HTML pages a reply shows. The socket's hello says it too, but a read may get there first, and what it brings is kept.
    private var itemHeaders: [String: String] {
        let iOSApp = RequestClientMetadata.Platform.iOS.rawValue + "-" + RequestClientMetadata.Surface.app.rawValue
        guard clientMetadata.platform == iOSApp else { return [:] }
        return ["X-Persona-Features": LiveConnection.toolViewsFeature + ", " + LiveConnection.replyPagesFeature]
    }

    private func itemsQuery(beforeSeq: Int?, turns: Int, includeBeforeClear: Bool,
                            foldBackground: Bool, timelineMeta: Bool, foldClasses: String?) -> [String: String] {
        var query = ["turns": String(turns), "limit": "80", "lazy_images": "1", "fold_work": "1"]
        UIPlacementTimelineHistoryQuery(timelineMeta: timelineMeta, foldClasses: foldClasses,
                                        foldBackground: foldBackground).applying(to: &query)
        if let beforeSeq { query["before_seq"] = String(beforeSeq) }
        if includeBeforeClear { query["include_before_clear"] = "1" }
        return query
    }

    /// A page of history going back `turns` whole exchanges (user prompt + answer) before beforeSeq (nil: the latest
    /// page, with no before_seq at all: an empty one reached runtimes as 0, which some refuse).
    /// `foldBackground` asks a newer hub for server-side cross-turn background folds (`fold_background=1`) on list
    /// reads in the default folded mode; older hubs ignore the parameter. When an adopted timeline policy is active
    /// (`foldClasses != nil`), `fold_classes` (or omission when empty) replaces `fold_background=1` and `timeline_meta=1`
    /// requests authoritative entry metadata. Incremental `after_seq`, range reads and export/full-log reads never set
    /// either parameter.
    func items(_ k: SessionKey, beforeSeq: Int?, turns: Int = 2, includeBeforeClear: Bool = false,
               foldBackground: Bool = false, timelineMeta: Bool = false,
               foldClasses: String? = nil) async throws -> ItemsResponse {
        let query = itemsQuery(beforeSeq: beforeSeq, turns: turns, includeBeforeClear: includeBeforeClear,
                               foldBackground: foldBackground, timelineMeta: timelineMeta, foldClasses: foldClasses)
        // Images come without their bytes (`image(ref:)` fetches one when it is shown); a page is still worth
        // decoding off the main thread, which called us.
        return try await getDecodedOffMain(sp(k) + "/items", query: query, extraHeaders: itemHeaders)
    }

    /// Conditional `GET /items` with `If-None-Match`: returns `response == nil` on `304 Not Modified` without decoding,
    /// and carries any response `ETag` back to the caller. Hubs that do not emit an `ETag` on `/items` answer `200` with
    /// `etag == nil`, behaving identically to `items(...)`.
    func itemsConditional(_ k: SessionKey, beforeSeq: Int?, turns: Int = 2, includeBeforeClear: Bool = false,
                          foldBackground: Bool = false, timelineMeta: Bool = false,
                          foldClasses: String? = nil, etag: String?) async throws -> (response: ItemsResponse?, etag: String?) {
        let query = itemsQuery(beforeSeq: beforeSeq, turns: turns, includeBeforeClear: includeBeforeClear,
                               foldBackground: foldBackground, timelineMeta: timelineMeta, foldClasses: foldClasses)
        let answer = try await conditionalGet(sp(k) + "/items", query: query, etag: etag, headers: [], extraHeaders: itemHeaders)
        guard let data = answer.data else { return (nil, answer.etag) }
        return (try await Self.decodeOffMain(ItemsResponse.self, from: data), answer.etag)
    }

    /// One lazily loaded range page of a server-side background fold (`fold.scope == "background"`), fetched with
    /// `from_seq..through_seq&fold_work=1&lazy_images=1` and never `fold_background=1`. Mirrors the Web
    /// `fetchBackgroundFoldPage` contract: nested background placeholders are filtered out, `more` continues from
    /// `lastSeq + 1`, and a page with no progress reports no more.
    func backgroundFoldPage(_ k: SessionKey, fold: Item, continueFrom: Int? = nil,
                            includeBeforeClear: Bool = false) async throws -> ExpandedBackgroundFold {
        guard let through = fold.fold?.throughSeq else { return ExpandedBackgroundFold(items: [], more: false, nextFrom: nil) }
        let from = continueFrom ?? fold.seq
        struct Range: Decodable, Sendable {
            var items: [Item]?
            var more: Bool?
            var hasMore: Bool?
            enum CodingKeys: String, CodingKey { case items, more; case hasMore = "has_more" }
        }
        var query = ["from_seq": String(from), "through_seq": String(through), "fold_work": "1", "lazy_images": "1"]
        if includeBeforeClear { query["include_before_clear"] = "1" }
        let page = try await getDecodedOffMain(sp(k) + "/items", query: query, extraHeaders: itemHeaders, as: Range.self)
        let batch = page.items ?? []
        let expanded = batch.filter { fold.folds($0) && !($0.kind == .fold && $0.fold?.isBackground == true) }
        let lastSeq = batch.last?.seq
        let reportedMore = page.more ?? page.hasMore ?? false
        var nextFrom: Int?
        if reportedMore, let lastSeq, lastSeq >= from { nextFrom = lastSeq + 1 }
        let more = nextFrom.map { $0 <= through } ?? false
        return ExpandedBackgroundFold(items: expanded, more: more, nextFrom: more ? nextFrom : nil)
    }

    /// A targeted link can resolve a retired segment without opening that segment in the default transcript.
    func linkedItems(_ k: SessionKey, itemID: String, history: String) async throws -> [Item] {
        let item = try await fullItem(k, id: itemID)
        let query = ["around_seq": String(item.seq), "history": history, "lazy_images": "1"]
        struct Window: Decodable, Sendable { let items: [Item] }
        let window = try await getDecodedOffMain(sp(k) + "/items", query: query, extraHeaders: itemHeaders, as: Window.self)
        guard window.items.contains(where: { $0.id == itemID }) else { return [item] }
        return window.items.map { $0.id == itemID ? item : $0 }
    }

    /// One range of a transcript (`from_seq` through `through_seq`), a single page. A child card reads the head for
    /// its prompt and a short fold tail for its last tool. It does not walk the whole transcript.
    func itemRange(_ k: SessionKey, from: Int, through: Int) async throws -> [Item] {
        struct Range: Decodable, Sendable { var items: [Item] }
        let page = try await getDecodedOffMain(sp(k) + "/items",
                                               query: ["from_seq": String(from), "through_seq": String(through), "lazy_images": "1"],
                                               extraHeaders: itemHeaders, as: Range.self)
        return page.items
    }

    /// The work a fold stands for (`Item.fold`): its lines, a page (about 1000 items) at a time.
    func foldedWork(_ k: SessionKey, _ fold: Item, includeBeforeClear: Bool = false) async throws -> [Item] {
        struct Range: Decodable, Sendable { var items: [Item]; var more: Bool? }
        guard let through = fold.fold?.throughSeq else { return [] }
        var out: [Item] = []
        var from = fold.foldStartSeq
        for _ in 0..<100 {
            var query = ["from_seq": String(from), "through_seq": String(through), "lazy_images": "1"]
            if includeBeforeClear { query["include_before_clear"] = "1" }
            let page = try await getDecodedOffMain(sp(k) + "/items", query: query, extraHeaders: itemHeaders, as: Range.self)
            out += page.items
            guard page.more == true, let last = page.items.last else { break }
            from = last.seq + 1
        }
        return out
    }

    /// Maximum long-edge pixels accepted by the hub's `/items/{iid}/image?preview=<px>` endpoint (`proto.ThumbMax`).
    nonisolated static let imagePreviewMaxPx = 1024

    /// Clamps a requested thumbnail preview edge to the hub's valid `1...imagePreviewMaxPx` range; nil or non-positive
    /// requests full resolution (no `?preview=` query item).
    nonisolated static func clampedImagePreview(_ preview: Int?) -> Int? {
        guard let preview, preview > 0 else { return nil }
        return min(preview, imagePreviewMaxPx)
    }

    /// The bytes of a lazy image on this hub: "<machine>/<session>/<item id>" (`ImageRef.split` of an `ImagePayload.ref`).
    /// Pass `preview` (clamped to `1...1024`) to request a hub-resized thumbnail for list/bubble preview surfaces; keep
    /// `preview: nil` for full-screen inspection, saving, and sharing. Older hubs that do not support `?preview=` respond
    /// with a same-origin `302` back to the full image URL, which `imageRedirects` follows while preserving `Authorization`.
    func image(ref: String, preview: Int? = nil, version: String? = nil) async throws -> Data {
        if requestRoute != nil {
            let routed = try await preparedForRequest()
            return try await routed.image(ref: ref, preview: preview, version: version)
        }
        let parts = ref.split(separator: "/", maxSplits: 2).map(String.init)
        guard parts.count == 3 else { throw APIError(status: 0, message: "bad image ref") }
        let previewPx = Self.clampedImagePreview(preview)
        let queryVersion = (previewPx != nil && version?.isEmpty == false) ? version : nil
        if transport != nil || config.isDemo {
            var query: [String: String] = [:]
            if let previewPx { query["preview"] = String(previewPx) }
            if let queryVersion { query["v"] = queryVersion }
            let segment = HubPath.segment(parts[2])
            return try await request("GET", "/api/v1/sessions/\(parts[0])/\(parts[1])/items/\(segment)/image", query: query)
        }
        var queryItems: [URLQueryItem] = []
        if let previewPx { queryItems.append(URLQueryItem(name: "preview", value: String(previewPx))) }
        if let queryVersion { queryItems.append(URLQueryItem(name: "v", value: queryVersion)) }
        var req = URLRequest(url: itemURL(machine: parts[0], session: parts[1], item: parts[2], "image", queryItems: queryItems), timeoutInterval: 60)
        config.authorize(&req)
        req.setValue(LanguageStore.shared.launched, forHTTPHeaderField: "Accept-Language")
        clientMetadata.apply(to: &req)
        let (data, resp) = try await config.session(for: req, otherwise: uncachedClientSession).data(for: req, delegate: imageRedirects) // ChatImageLoader keeps it on disk
        try CloudflareAccessError.check(resp, body: data, access: config.access)
        let status = (resp as? HTTPURLResponse)?.statusCode ?? 0
        guard (200..<300).contains(status) else {
            throw APIError(status: status, message: APIError.message(in: data) ?? HTTPURLResponse.localizedString(forStatusCode: status),
                           fields: APIError.fields(in: data),
                           requestID: (resp as? HTTPURLResponse)?.value(forHTTPHeaderField: "X-Request-Id"))
        }
        return data
    }

    /// An HTML page a reply shows (docs/protocol/protocol.md, `…/items/{item id}/visualization`), at most 1 MiB; `ref` as
    /// `image(ref:)` takes it.
    func replyPage(ref: String) async throws -> String {
        let parts = ref.split(separator: "/", maxSplits: 2).map(String.init)
        guard parts.count == 3 else { throw APIError(status: 0, message: "bad page ref") }
        let item = HubPath.segment(parts[2])
        let data = try await request("GET", "/api/v1/sessions/\(parts[0])/\(parts[1])/items/\(item)/visualization", timeout: 60)
        return await Task.detached(priority: .userInitiated) { String(decoding: data, as: UTF8.self) }.value
    }

    /// An item whole: the text a page cut (`Item.fullSize`).
    func fullItem(_ k: SessionKey, id: String) async throws -> Item {
        if requestRoute != nil {
            let routed = try await preparedForRequest()
            return try await routed.fullItem(k, id: id)
        }
        if config.isDemo || transport != nil {
            let segment = HubPath.segment(id)
            return try await get(sp(k) + "/items/\(segment)/full", extraHeaders: itemHeaders)
        }
        var req = URLRequest(url: itemURL(machine: k.machineID, session: k.sessionID, item: id, "full"), timeoutInterval: 60)
        config.authorize(&req)
        req.setValue(LanguageStore.shared.launched, forHTTPHeaderField: "Accept-Language")
        req.setValue("gzip", forHTTPHeaderField: "Accept-Encoding")
        clientMetadata.apply(to: &req)
        for (name, value) in itemHeaders { req.setValue(value, forHTTPHeaderField: name) }
        let (data, resp) = try await config.session(for: req, otherwise: uncachedClientSession).data(for: req, delegate: redirects)
        let status = (resp as? HTTPURLResponse)?.statusCode ?? 0
        guard (200..<300).contains(status) else {
            throw APIError(status: status, message: APIError.message(in: data) ?? HTTPURLResponse.localizedString(forStatusCode: status),
                           fields: APIError.fields(in: data),
                           requestID: (resp as? HTTPURLResponse)?.value(forHTTPHeaderField: "X-Request-Id"))
        }
        return try await Self.decodeOffMain(Item.self, from: data)
    }

    /// …/items/<item id>/<what>. Item ids carry '#' and ':'; appending(path:) would leave '#' to start a fragment.
    private func itemURL(machine: String, session: String, item: String, _ what: String, queryItems: [URLQueryItem] = []) -> URL {
        let id = HubPath.segment(item)
        var comps = URLComponents(url: config.url, resolvingAgainstBaseURL: false)!
        var base = comps.percentEncodedPath
        if base.hasSuffix("/") { base.removeLast() }
        comps.percentEncodedPath = base + "/api/v1/sessions/\(machine)/\(session)/items/\(id)/\(what)"
        if !queryItems.isEmpty { comps.queryItems = queryItems }
        return HubTransport.resolve(comps.url!, hub: config.url)
    }

    struct NewerResponse: Decodable, Sendable {
        var items: [Item]
        /// The hub stopped at its cap: more came after these (ask again after `toSeq`, or take the latest page).
        var moreAfter: Bool?
        var history: String?
        var fromSeq: Int?
        var toSeq: Int?
        var committedToSeq: Int?
        var tailBranches: [BranchSummary]?
        var clearFloorSeq: Int?
        var fallback: Bool?
        var span: ItemSpan { ItemSpan(history: history, from: fromSeq, to: toSeq, committedToSeq: committedToSeq, clearFloorSeq: clearFloorSeq) }
        enum CodingKeys: String, CodingKey {
            case items, history, fallback
            case clearFloorSeq = "clear_floor_seq"
            case moreAfter = "more_after", fromSeq = "from_seq", toSeq = "to_seq", committedToSeq = "committed_to_seq", tailBranches = "tail_branches"
        }
    }

    /// Everything after `afterSeq` (background sync of a session the app has not opened).
    func items(_ k: SessionKey, afterSeq: Int) async throws -> NewerResponse {
        try await getDecodedOffMain(sp(k) + "/items", query: ["after_seq": String(afterSeq), "lazy_images": "1"],
                                    extraHeaders: itemHeaders, priority: .utility)
    }

    /// Conditional `GET /items?after_seq=…` with `If-None-Match`: returns `response == nil` on `304 Not Modified` without
    /// decoding. Hubs that do not emit an `ETag` answer `200` with `etag == nil`, behaving identically to `items(_:afterSeq:)`.
    func itemsConditional(_ k: SessionKey, afterSeq: Int, etag: String?) async throws -> (response: NewerResponse?, etag: String?) {
        let query = ["after_seq": String(afterSeq), "lazy_images": "1"]
        let answer = try await conditionalGet(sp(k) + "/items", query: query, etag: etag, headers: [], extraHeaders: itemHeaders)
        guard let data = answer.data else { return (nil, answer.etag) }
        return (try await Self.decodeOffMain(NewerResponse.self, from: data, priority: .utility), answer.etag)
    }

    /// How the app sent a message when it was not typed in the app itself (docs/protocol/protocol.md, `via`): such a
    /// message never counts as the user's own words for a secret hand-off's Always rule.
    enum MessageVia: String, Codable, Sendable {
        /// Siri, Shortcuts or another App Intent ("Ask Persona", which runs on a locked phone too).
        case intent
        /// The share sheet.
        case share
        /// A card's button that writes the message for the user from what the app read (the Today card's Prep, with a
        /// calendar event's title in it).
        case card
    }

    struct SendBody: Encodable {
        var text: String
        var images: [ImagePayload]?
        var launcher: String?
        var model: String?
        var clientMsgID: String
        var clearDraft: String?
        var todoID: String?
        var via: MessageVia?
        var waitForEffort: Bool?
        var steer: Bool?
        var approvalReplyTo: String?
        var approvalReplyCreatedAt: String?
        var editGroupID: String?
        var reuseImagesFromItemID: String?
        enum CodingKeys: String, CodingKey {
            case text, images, launcher, model, via, clientMsgID = "client_msg_id", clearDraft = "clear_draft", todoID = "todo_id"
            case steer, waitForEffort = "wait_for_effort", approvalReplyTo = "approval_reply_to", approvalReplyCreatedAt = "approval_reply_created_at"
            case editGroupID = "edit_group_id", reuseImagesFromItemID = "reuse_images_from_item_id"
        }
    }
    /// launcher / model switch what a headless (assistant) conversation runs on from this message on. clientMsgID
    /// is required and stays the same on a retry (the node types it once; runtime sessions reject sends without one
    /// with `codex_send_guard`); clearDraft is the computer's draft the user agreed to clear first.
    /// opID: the message's op id (the outbox passes its id, the same as clientMsgID: docs/protocol/protocol.md「Operation receipts」).
    /// via: how the app sent it when not typed in the app itself (Siri, the share sheet).
    /// Returns whether the message waits behind a question on the computer (`waits_on_computer`, #5890): a Claude
    /// outside Persona's terminals took it while a dialog only the computer can answer holds it. Only `sendPending`
    /// (the composer and the outbox flush) tells the user; the other callers drop it.
    @discardableResult
    func send(_ k: SessionKey, text: String, images: [ImagePayload] = [], launcher: String? = nil, model: String? = nil,
              clientMsgID: String, clearDraft: String? = nil, todoID: String? = nil, via: MessageVia? = nil, opID: UUID? = nil,
              steer: Bool? = nil) async throws -> Bool {
        try await sendReply(k, text: text, images: images, launcher: launcher, model: model, clientMsgID: clientMsgID,
                            clearDraft: clearDraft, todoID: todoID, via: via, opID: opID, steer: steer).waitsOnComputer == true
    }

    /// The hub's answer to a message it took: whether it waits behind a question on the computer (#5890), or that it
    /// did not go in and the assistant keeps it to send by itself (`delivered` "later", `undelivered`: #10194).
    nonisolated struct SendReply: Decodable, Sendable {
        var waitsOnComputer: Bool?
        var delivered: String?
        var undelivered: UndeliveredMessage?
        var approvalReply: Bool?
        var interactionID: String?
        var kept: Bool { delivered == "later" }
        enum CodingKeys: String, CodingKey {
            case waitsOnComputer = "waits_on_computer", delivered, undelivered
            case approvalReply = "approval_reply", interactionID = "interaction_id"
        }
    }

    /// `send`, with the whole answer (`SendReply`).
    func sendReply(_ k: SessionKey, text: String, images: [ImagePayload] = [], launcher: String? = nil, model: String? = nil,
                   clientMsgID: String, clearDraft: String? = nil, todoID: String? = nil, via: MessageVia? = nil, opID: UUID? = nil,
                   holdsAgentMessages: Bool = false, waitForEffort: Bool = false, steer: Bool? = nil,
                   editGroupID: String? = nil, reuseImagesFromItemID: String? = nil) async throws -> SendReply {
        let normalizedClientMsgID = clientMsgID.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !normalizedClientMsgID.isEmpty else {
            throw APIError(status: 400, message: "client_msg_id is required", fields: ["code": "codex_send_guard", "delivered": "none"])
        }
        let data = try await post(sp(k) + "/messages", body: SendBody(text: text, images: images.isEmpty ? nil : images, launcher: launcher,
                                                                      model: model, clientMsgID: normalizedClientMsgID, clearDraft: clearDraft, todoID: todoID, via: via,
                                                                      waitForEffort: waitForEffort ? true : nil, steer: steer,
                                                                      editGroupID: editGroupID, reuseImagesFromItemID: reuseImagesFromItemID),
                                  timeout: 100, opID: opID, extraHeaders: holdsAgentMessages ? ["X-Persona-Features": UndeliveredMessage.agentHoldFeature] : [:])
        return (try? JSON.decoder.decode(SendReply.self, from: data)) ?? SendReply()
    }

    /// A proposal-only exact owner reply. The event id is the answer attempt's stable UUID; there is no composer/outbox
    /// fallback and no via, quote, image, launcher, model or draft metadata. The hub must confirm the same target.
    func replyOwnerApproval(_ ix: Interaction, phrase: String, opID: UUID) async throws {
        guard ix.ownerApprovalPhrase == phrase else {
            throw APIError(status: 400, message: String(localized: "This card did not advertise that exact reply."))
        }
        let eventID = opID.uuidString.lowercased()
        let reply: SendReply = try await post(
            sp(ix.sessionKey) + "/messages",
            body: SendBody(text: phrase, clientMsgID: eventID, approvalReplyTo: ix.id, approvalReplyCreatedAt: ix.createdAtWire),
            timeout: 100, opID: opID
        )
        guard reply.approvalReply == true, reply.interactionID == ix.id else {
            throw APIError(status: 502, message: String(localized: "The hub did not confirm this exact approval reply."))
        }
    }

    private nonisolated static func pathPart(_ s: String) -> String {
        HubPath.segment(s)
    }

    private func keptPath(_ key: SessionKey, _ message: UndeliveredMessage) -> String {
        let sid = Self.pathPart(key.sessionID), id = Self.pathPart(message.id)
        if message.heldForComputer { return "/api/v1/sessions/\(Self.pathPart(key.machineID))/\(sid)/held/\(id)" }
        return "/api/v1/assistant/conversations/\(sid)/undelivered/\(id)"
    }

    /// Retry on a kept message that gave up.
    func retryUndelivered(_ key: SessionKey, _ message: UndeliveredMessage) async throws {
        try await post(keptPath(key, message) + "/retry", body: [String: String]())
    }

    /// Removes the kept copy and stops any further attempt.
    func deleteUndelivered(_ key: SessionKey, _ message: UndeliveredMessage) async throws {
        try await delete(keptPath(key, message))
    }

    /// Stops running background tasks/monitors for an assistant conversation on explicit owner action and sends the kept message (#25101).
    func stopBackgroundTasksAndSend(_ key: SessionKey, _ message: UndeliveredMessage) async throws {
        let sid = Self.pathPart(key.sessionID), id = Self.pathPart(message.id)
        try await post("/api/v1/assistant/conversations/\(sid)/undelivered/\(id)/stop-background-and-send", body: [String: String]())
    }

    func interrupt(_ k: SessionKey) async throws { try await post(sp(k) + "/interrupt") }
    func attach(_ k: SessionKey) async throws { try await post(sp(k) + "/attach") }
    struct KeysBody: Encodable { var keys: [String]; var text: String }
    func keys(_ k: SessionKey, keys: [String], text: String = "") async throws {
        try await post(sp(k) + "/keys", body: KeysBody(keys: keys, text: text))
    }
    /// `recent` also reaches back into the pane's scrollback (page by asking for more lines); `ansi` keeps the colors
    /// (SGR escapes; an older node sends plain text either way).
    func screen(_ k: SessionKey, lines: Int = 60, recent: Bool = false, ansi: Bool = false) async throws -> ScreenResponse {
        var q = ["lines": String(lines), "source": recent ? "recent" : "visible"]
        if ansi { q["format"] = "ansi" }
        return try await get(sp(k) + "/screen", query: q)
    }
    /// `terminalToken`: the user confirmed closing what a refusal said the stopped Agent's terminal holds now (its
    /// `close_token`, #22965); the computer closes it only while it still holds the same.
    func close(_ k: SessionKey, terminalToken: String? = nil) async throws {
        if let terminalToken {
            try await post(sp(k) + "/close", body: ["terminal_token": terminalToken])
        } else {
            try await post(sp(k) + "/close")
        }
    }
    /// Closes a headless Persona conversation so its next start uses the configured model (#4489, docs/protocol/protocol.md
    /// 「Going back to the configured model」). Claims nothing: the session's `model_restore` says it is pending.
    func restoreModel(_ k: SessionKey) async throws { try await post(sp(k) + "/restore-model") }
    /// Continue in a New Chat (docs/protocol/protocol.md, `POST …/continue-in-new-chat`): a fresh Agent in the same
    /// computer, folder and launcher that carries this one's latest compact summary or its recent messages. `opID` makes a
    /// retry of a lost answer the same start (a repeat still running throws `OpReceipt.pendingCode`).
    func continueInNewChat(_ k: SessionKey, opID: UUID) async throws -> Session {
        stamp(try await post(sp(k) + "/continue-in-new-chat", timeout: 150, opID: opID, as: SessionResponse.self).session)
    }
    private struct ForkBody: Encodable { var at_item_id: String }
    private struct Forked: Decodable { var session_id: String }
    /// Branch to New Chat (#2137): a new session with the conversation up to the end of item's turn; its id.
    func fork(_ k: SessionKey, at itemID: String) async throws -> String {
        try await post(sp(k) + "/fork", body: ForkBody(at_item_id: itemID), timeout: 60, as: Forked.self).session_id
    }
    private struct RewindBody: Encodable {
        var prompt: String
        var occurrence: Int
        var prompts_after: Int
        var restore: String
        var target_item_id: String?
        var expected_history: String?
        var reason: String?
    }
    /// Rewind to Here (#2915, #18238): rewinds an assistant conversation or Agent session to before the target message.
    /// Optional `targetItemID`, `expectedHistory`, and `reason` ("rewind" | "edit") are omitted when nil so legacy
    /// callers keep the exact 4-field request payload.
    func rewind(_ k: SessionKey, prompt: String, occurrence: Int, promptsAfter: Int, restore: String,
                targetItemID: String? = nil, expectedHistory: String? = nil, reason: String? = nil) async throws -> Data {
        try await post(sp(k) + "/rewind",
                       body: RewindBody(prompt: prompt, occurrence: occurrence, prompts_after: promptsAfter, restore: restore,
                                        target_item_id: targetItemID, expected_history: expectedHistory, reason: reason),
                       timeout: 110)
    }

    /// A rewind to any point (docs/protocol/protocol.md "Rewinding to any point"). `expectedHistory` and `expectedBoundary`:
    /// what the preview was checked against and answered; the hub refuses once either says more.
    struct RewindPointBody: Encodable, Equatable, Sendable {
        var targetItemID: String
        var restore = "conversation"
        var reason: String? = "rewind"
        var stop: Bool? = nil
        var expectedHistory: String? = nil
        var expectedBoundary: String? = nil

        enum CodingKeys: String, CodingKey {
            case restore, reason, stop
            case targetItemID = "target_item_id", expectedHistory = "expected_history", expectedBoundary = "expected_boundary"
        }
    }
    func rewind(_ k: SessionKey, to point: RewindPointBody) async throws -> Data {
        try await post(sp(k) + "/rewind", body: point, timeout: 110)
    }
    /// `restore: "preview"` is a value an older hub refuses, so it never takes the question for a rewind.
    func previewRewind(_ k: SessionKey, at itemID: String) async throws -> RewindPreview {
        try await post(sp(k) + "/rewind", body: RewindPointBody(targetItemID: itemID, restore: "preview", reason: nil),
                       timeout: 30, as: RewindPreview.self)
    }
    /// One page of the conversation for the list of turns, the newest without `beforeSeq`. No background folding: the turns
    /// it folds are listed.
    func rewindItems(_ k: SessionKey, beforeSeq: Int?) async throws -> ItemsResponse {
        var query = ["turns": "20", "lazy_images": "1", "fold_work": "1"]
        if let beforeSeq { query["before_seq"] = String(beforeSeq) }
        return try await getDecodedOffMain(sp(k) + "/items", query: query)
    }

    /// Read-only historical branch payload (#18238): `GET /api/v1/assistant/conversations/{mid}/{sid}/branches/{bid}`.
    func conversationBranch(_ k: SessionKey, branchID: String) async throws -> ConversationBranch {
        let mid = HubPath.segment(k.machineID)
        let sid = HubPath.segment(k.sessionID)
        let bid = HubPath.segment(branchID)
        return try await getDecodedOffMain("/api/v1/assistant/conversations/\(mid)/\(sid)/branches/\(bid)",
                                           query: ["fold_work": "1", "lazy_images": "1"])
    }
    /// Delete Chat: the hub takes it out of every app's list; the transcript stays on its computer.
    func deleteSession(_ k: SessionKey) async throws { try await delete(sp(k)) }

    struct ScreenBefore: Decodable { var text: String; var hasMore: Bool; var atLimit: Bool
        enum CodingKeys: String, CodingKey { case text; case hasMore = "has_more", atLimit = "at_limit" } }
    private struct ScreenBeforeBody: Encodable { var anchor: [String]; var lines: Int; var loaded: Int; var format: String? }
    /// The pane's scrollback just before `anchor` (the first lines already shown, `loaded` lines in all), at most
    /// `lines` lines; `ansi`: with its colors.
    func screen(_ k: SessionKey, before anchor: [String], loaded: Int, lines: Int = 200, ansi: Bool = false) async throws -> ScreenBefore {
        try await post(sp(k) + "/screen/before", body: ScreenBeforeBody(anchor: anchor, lines: lines, loaded: loaded, format: ansi ? "ansi" : nil),
                       as: ScreenBefore.self)
    }

    struct SessionInfo: Decodable, Sendable {
        var sessionID: String
        var transcriptPath: String?
        var cwd: String?
        var model: String?
        var launcher: String?
        var gitBranch: String?
        var version: String?
        var permissionMode: String?
        var effort: String?
        var contextTokens: Int
        var outputTokens: Int
        var compactions: Int
        var turns: Int
        var startedAt: Date?
        var lastActivity: Date?
        /// Nobody gives this session's counts (#8261, `usage_unknown`: Paseo sends no usage for an agent that is not
        /// Claude Code's): Session Info leaves out the tokens, compactions and turns rather than showing zeros.
        var usageUnknown: Bool?
        enum CodingKeys: String, CodingKey {
            case cwd, model, launcher, version, compactions, turns, effort
            case sessionID = "session_id", transcriptPath = "transcript_path", gitBranch = "git_branch",
                 permissionMode = "permission_mode", contextTokens = "context_tokens", outputTokens = "output_tokens",
                 startedAt = "started_at", lastActivity = "last_activity", usageUnknown = "usage_unknown"
        }
    }
    private func infoPath(_ key: SessionKey) -> String {
        "/api/v1/sessions/\(Self.pathPart(key.machineID))/\(Self.pathPart(key.sessionID))/info"
    }

    func sessionInfo(_ k: SessionKey) async throws -> SessionInfo {
        let data = try await request("GET", infoPath(k))
        return try await Task.detached(priority: .userInitiated) {
            let body = try JSON.decoder.decode(JSONValue.self, from: data)
            guard SessionInfoResolution.matches(body, machine: k.machineID, session: k.sessionID),
                  body["deleted"] != .bool(true), body["status"] != .string("deleted") else {
                throw URLError(.cannotParseResponse)
            }
            return try JSON.decoder.decode(SessionInfo.self, from: data)
        }.value
    }

    /// This fallback belongs only to navigation. Delivery checks must use the list.
    func sessionInfoDetail(_ key: SessionKey) async throws -> SessionDetailAnswer {
        let data: Data
        do {
            data = try await request("GET", infoPath(key))
        } catch let error as APIError {
            switch error.sessionFailure(for: key) {
            case .notFound: return SessionDetailAnswer(confirmedMissing: true)
            case .nonDetail:
                return SessionDetailAnswer(hidden: error.status == 404 && error.code == "session_hidden",
                                           unsupported: error.status == 405 || error.status == 501)
            default: throw error
            }
        }
        let lookup = sessionLookup
        let row = try await Task.detached(priority: .userInitiated) { () -> Session? in
            let body = try JSON.decoder.decode(JSONValue.self, from: data)
            let result = SessionInfoResolution.detail(body, machine: key.machineID, session: key.sessionID, lookup: lookup)
            guard result == .archived || result == .unlisted else { return nil }
            var row = try JSON.decoder.decode(Session.self, from: data)
            row.machineID = key.machineID
            if result == .unlisted {
                row.unlisted = true
                row.canFork = false
                row.pendingSwitch = nil
                row.capabilities = .history
            }
            return row
        }.value
        return SessionDetailAnswer(row: row.map { stamp($0) })
    }

    func archivedAgents(machine: String? = nil) async throws -> [Session] {
        let page = try await getDecodedOffMain("/api/v1/sessions/archived", query: ["machine_id": machine ?? ""], as: SessionsResponse.self)
        return stamp(page.sessions)
    }

    func unarchiveAgent(_ key: SessionKey) async throws {
        try await post("/api/v1/sessions/\(Self.pathPart(key.machineID))/\(Self.pathPart(key.sessionID))/unarchive")
    }

    /// A session's permission mode changes the hub recorded, oldest first (#10297, docs/protocol/protocol.md「Session
    /// mode changes」): each change made through /modes, and what became of a queued restart into Allow Everything.
    nonisolated struct ModeChange: Decodable, Hashable, Sendable {
        /// "set", "restart_done", "restart_failed" or "restart_dropped".
        var kind: String
        var from: String?
        var to: String?
        /// For "set": "now", "restart" (waits for the turn to end), or "resume" (saved for next start); empty from an older node.
        var applied: String?
        /// Who asked: "device", "hub" (the hub's own token), "extension".
        var actorKind: String?
        var deviceName: String?
        /// What became of a restart, why: a code ("process_exited", "replaced"…).
        var reason: String?
        var at: Date
        enum CodingKeys: String, CodingKey {
            case kind, from, to, applied, reason, at
            case actorKind = "actor_kind", deviceName = "device_name"
        }
    }
    private struct ModeChanges: Decodable, Sendable { var changes: [ModeChange]? }
    /// Off the main actor (`docs/apple/performance.md` P1): a chat opening reads it.
    func modeChanges(_ k: SessionKey) async throws -> [ModeChange] {
        try await getDecodedOffMain(sp(k) + "/mode-changes", as: ModeChanges.self).changes ?? []
    }

    struct ModesBody: Encodable {
        var permissionMode: String?
        var effort: String?
        /// Claude Code's model (#3119, the web's #2434): the node types `/model <id>` through the guards of a message
        /// and reads the screen back (node/model_switch.go).
        var model: String? = nil
        /// Claude Code's session-only ultracode switch (#3427); never sent with the others (`setUltracode`).
        var ultracode: Bool? = nil
        /// Only takes the resume notice away (`ultracode_lost_at`), the switch untouched.
        var ultracodeDismissLost: Bool? = nil
        var queueEffort: Bool? = nil
        /// The model waits for the turn to end (`queue`, with `model`; `queueModel`).
        var queue: Bool? = nil
        /// Drops the model that waits (`cancel_queued_model`), always alone.
        var cancelQueuedModel: Bool? = nil
        enum CodingKeys: String, CodingKey {
            case effort, model, ultracode, queue
            case permissionMode = "permission_mode", ultracodeDismissLost = "ultracode_dismiss_lost"
            case queueEffort = "queue_effort", cancelQueuedModel = "cancel_queued_model"
        }
    }
    /// Decoded response from `POST …/modes` (`pending_effort` for queued live effort; `applied` such as `"resume"` or `"restart"`).
    nonisolated struct ModesAnswer: Decodable, Equatable, Sendable {
        var pendingEffort: String?
        var applied: String?

        init(pendingEffort: String? = nil, applied: String? = nil) {
            self.pendingEffort = Self.trimmed(pendingEffort)
            self.applied = Self.trimmed(applied)
        }

        private enum CodingKeys: String, CodingKey {
            case pendingEffort = "pending_effort"
            case applied
        }

        init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            pendingEffort = Self.trimmed((try? c.decodeIfPresent(String.self, forKey: .pendingEffort)).flatMap { $0 })
            applied = Self.trimmed((try? c.decodeIfPresent(String.self, forKey: .applied)).flatMap { $0 })
        }

        private static func trimmed(_ value: String?) -> String? {
            guard let trimmed = value?.trimmingCharacters(in: .whitespacesAndNewlines), !trimmed.isEmpty else {
                return nil
            }
            return trimmed
        }
    }

    /// Changes a session's permission mode, effort level and / or model (nil leaves it); a TUI agent takes a second or two.
    @discardableResult
    func setModes(_ k: SessionKey, permissionMode: String? = nil, effort: String? = nil, model: String? = nil, queueEffort: Bool = false) async throws -> ModesAnswer {
        let body = ModesBody(permissionMode: permissionMode, effort: effort, model: model, queueEffort: queueEffort ? true : nil)
        let data = try await post(sp(k) + "/modes", body: body, timeout: 30)
        return Self.modesAnswer(data)
    }

    nonisolated static func modesAnswer(_ data: Data) -> ModesAnswer {
        (try? JSON.decoder.decode(ModesAnswer.self, from: data)) ?? ModesAnswer()
    }

    /// What the node did with a queued model or its cancellation (docs/protocol/protocol.md "Queuing a model change").
    enum QueuedModelAnswer: Equatable {
        /// The model waits for the turn to end (`queued`), or the one that waited went (`cancelled`).
        case queued, cancelled
        /// The session was at rest: the model applied at once (`applied`, or a reply that names neither).
        case applied
    }

    /// POST …/modes {model, effort?, queue: true} (#38346): on a session with `capabilities.model_queue`, a model picked
    /// while it works waits for its turn to end; at rest it applies at once. A later pick replaces the waiting one.
    func queueModel(_ k: SessionKey, model: String, effort: String?) async throws -> QueuedModelAnswer {
        let data = try await post(sp(k) + "/modes", body: ModesBody(permissionMode: nil, effort: effort, model: model, queue: true), timeout: 30)
        return Self.queuedModelAnswer(data)
    }

    /// POST …/modes {cancel_queued_model: true}: drops the model that waits. `applied` when there was none left (it had
    /// applied already).
    func cancelQueuedModel(_ k: SessionKey) async throws -> QueuedModelAnswer {
        let data = try await post(sp(k) + "/modes", body: ModesBody(permissionMode: nil, effort: nil, cancelQueuedModel: true), timeout: 30)
        return Self.queuedModelAnswer(data)
    }

    nonisolated static func queuedModelAnswer(_ data: Data) -> QueuedModelAnswer {
        struct Answer: Decodable { var queued: Bool?; var cancelled: Bool? }
        let a = try? JSON.decoder.decode(Answer.self, from: data)
        if a?.queued == true { return .queued }
        return a?.cancelled == true ? .cancelled : .applied
    }

    private struct ServiceTierBody: Encodable {
        var tier: String
        enum CodingKeys: String, CodingKey { case tier = "service_tier" }
    }

    /// POST …/modes {"service_tier": tier}, always alone (docs/protocol/protocol.md "Codex speed settings"). The hub
    /// acknowledges the native value through the session; an HTTP success does not make `tier` the value to draw.
    func setServiceTier(_ k: SessionKey, tier: String) async throws {
        // The hub's native speed call may take 90 seconds; leave it five seconds to answer for itself, as the web does.
        try await post(sp(k) + "/modes", body: ServiceTierBody(tier: tier), timeout: 95)
    }

    /// POST …/modes {"ultracode": on} (docs/protocol/protocol.md "Claude Code ultracode"): its own request, never with
    /// the model or effort. Success says the node took it, maybe queued (`ultracode_pending`), not that it is on: the
    /// session's fields say that. 409 `node_outdated` (the computer's node predates it) or `ultracode_unsupported`.
    func setUltracode(_ k: SessionKey, on: Bool) async throws {
        // The node may wait for its session state after a restart (about 20 s) before it answers.
        try await post(sp(k) + "/modes", body: ModesBody(permissionMode: nil, effort: nil, ultracode: on), timeout: 60)
    }

    /// POST …/modes {"ultracode_dismiss_lost": true}: only takes the resume notice away.
    func dismissUltracodeLost(_ k: SessionKey) async throws {
        try await post(sp(k) + "/modes", body: ModesBody(permissionMode: nil, effort: nil, ultracodeDismissLost: true), timeout: 60)
    }

    struct QueueEdit: Encodable {
        var keep: [Int]
        var expected_queue: [String]? = nil
        var expected_unconfirmed: [Int]? = nil
    }
    struct QueueResponse: Decodable {
        var queue: [String]
        /// Photos for each returned queue item; a Persona chat includes them so take-back can restore the composer.
        /// An item without photos is `[]` (the node writes `null` for it, #5858).
        var images: [[ImagePayload]]?

        private enum CodingKeys: String, CodingKey { case queue, images }

        /// A Persona chat's queue with photos on some messages only: the node answers `null` for a message without any,
        /// and a strict `[[ImagePayload]]` turned the whole take-back into an error although the hub had done it.
        init(from decoder: any Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            queue = try c.decode([String].self, forKey: .queue)
            images = try c.decodeIfPresent([[ImagePayload]?].self, forKey: .images)?.map { $0 ?? [] }
        }
    }
    /// Pulls the queued input back out of claude and re-queues the indexes in `keep`; returns what was queued.
    /// When reviewing unconfirmed entries (#31848, #32222), passes `expectedQueue` and `expectedUnconfirmed` so the
    /// runtime rejects stale edits if a late receipt changed the queue in transit.
    func editQueue(_ k: SessionKey, keep: [Int], expectedQueue: [String]? = nil, expectedUnconfirmed: [Int]? = nil) async throws -> QueueResponse {
        try await post(
            sp(k) + "/queue",
            body: QueueEdit(keep: keep, expected_queue: expectedQueue, expected_unconfirmed: expectedUnconfirmed),
            as: QueueResponse.self
        )
    }

    /// Gives the agent what waits in its queue now (#6088, Claude Code's own send-now: a command it runs moves to the
    /// background, a reply it writes starts again with the messages). 409 `nothing_queued`, `send_now_unsupported`,
    /// `send_now_unrecognized` (#2467), `send_now_in_doubt`; an older node `node_outdated`. The hub's words for them are
    /// in the reader's language.
    func sendQueuedNow(_ k: SessionKey, stopBackground: Bool = false) async throws {
        if stopBackground {
            struct Body: Encodable, Sendable { let stop_background = true }
            try await post(sp(k) + "/queue/send-now", body: Body(), timeout: 30)
        } else {
            try await post(sp(k) + "/queue/send-now", timeout: 30)
        }
    }
    nonisolated struct RenameBody: Encodable, Sendable {
        var tabName: String?
        var title: String?
        enum CodingKeys: String, CodingKey { case title; case tabName = "tab_name" }
    }
    static let agentAutonameFeature = "agent_autoname"

    /// The manager publishes the new title before replying. Let the session feed apply it so
    /// a delayed HTTP response can never overwrite a more recent manual rename.
    func autoRenameSession(_ key: SessionKey) async throws {
        _ = try await request("POST", "/api/v1/sessions/\(Self.enc(key.machineID))/\(Self.enc(key.sessionID))/autoname", timeout: 60)
    }

    /// Renames the session's herdr tab and / or the Claude session (`/rename`).
    func renameSession(_ k: SessionKey, tabName: String?, title: String?) async throws {
        try await post("/api/v1/sessions/\(k.machineID)/\(k.sessionID)/rename", body: RenameBody(tabName: tabName, title: title))
    }
    /// Reads whether an explicit independent session review can start, plus available reviewers and defaults.
    func sessionReviewState(machine: String, session: String) async throws -> SessionReviewStateResponse {
        try await get("/api/v1/sessions/\(Self.enc(machine))/\(Self.enc(session))/review")
    }

    /// Starts an explicit independent session review for the given session (`POST /api/v1/sessions/{mid}/{sid}/review`).
    func startSessionReview(machine: String, session: String,
                            request body: SessionReviewRequest = SessionReviewRequest()) async throws -> SessionReviewStartResponse {
        try await post("/api/v1/sessions/\(Self.enc(machine))/\(Self.enc(session))/review", body: body, timeout: 60)
    }
}
