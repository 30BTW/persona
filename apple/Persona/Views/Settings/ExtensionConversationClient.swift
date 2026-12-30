import Foundation
import PersonaExtensionWire
import PersonaWire

extension ExtensionConversationActions {
    static var live: Self {
        .init(resolve: { try await $0.resumeBinding() },
              sendDraft: { try await $1.start($0, replacing: false) },
              startNew: { try await $1.start($0, replacing: true) },
              reconnect: { _, visit in try await visit.resumeBinding() },
              retry: { try await $0.resumeBinding() })
    }
}

extension ExtensionConversation {
    /// Only a receipt may survive dismissing and reopening the same object on this page.
    struct Pending {
        let origin: ExtensionConversationOrigin
        let scope: ExtensionConversationScopeID
        let object: ExtensionWorkspaceObjectRef
        let operation: UUID
        var admission: ExtensionConversationReply?

        func matches(_ owner: ExtensionConversationOrigin, _ intent: ExtensionConversationIntent) -> Bool {
            owner == origin && intent.scope == scope && intent.objectRef == object
        }
    }

    private func checkVisit() throws {
        try Task.checkCancellation()
        guard isCurrent else { throw CancellationError() }
    }

    func revokeIfDenied(_ error: Error) {
        guard !Task.isCancelled, isCurrent, let failure = error as? APIError,
              [401, 403, 404].contains(failure.status) else { return }
        page?.revokeConversationAccess()
    }

    private func request<T: Decodable & Sendable>(_ path: String, body: ExtensionConversationRequest? = nil) async throws -> T {
        try checkVisit()
        guard let api = originalAPI else { throw CancellationError() }
        do {
            let data = try await api.manager(origin.owner.manager).request(
                body == nil ? "GET" : "POST", path, body: body, followRedirects: false)
            try checkVisit()
            return try JSON.decoder.decode(T.self, from: data)
        } catch {
            try checkVisit()
            revokeIfDenied(error)
            throw error
        }
    }

    func post(_ body: ExtensionConversationRequest) async throws -> ExtensionConversationReply {
        let path = "/api/v1/extensions/\(origin.plugin)/-/ui/\(origin.ui)/conversation/\(body.action)"
        return try await request(path, body: body)
    }

    private var uncertain: ExtensionConversationBinding {
        .unsupported(reason: String(localized: "Not sure whether the last request went through"))
    }

    private var unavailable: ExtensionConversationBinding {
        .unsupported(reason: String(localized: "This discussion is temporarily unavailable. Try again later. [Extension Collaboration]"))
    }

    private func accept(_ reply: ExtensionConversationReply, space: String? = nil) -> ExtensionConversationBinding {
        resolved = reply
        receiptSpace = space
        switch reply.status {
        case .unbound:
            return reply.startAvailable ? .unbound() : unavailable
        case .invalidated:
            return reply.startAvailable ? .invalidated() : unavailable
        case .active, .archived:
            guard let ref = reply.conversation else { return unavailable }
            return reply.status == .active ? .active(machine: ref.mid, session: ref.sid)
                : .archived(machine: ref.mid, session: ref.sid)
        }
    }

    fileprivate func resumeBinding() async throws -> ExtensionConversationBinding {
        try checkVisit()
        if let pending = page?.pendingConversation {
            return try await receipt(pending)
        }
        do {
            let reply = try await post(.resolve(intent))
            try checkVisit()
            // Same page, same object, same revision. A dismissed panel retains no
            // draft or space authority. Read the manager's receipt again before routing.
            if let completed = page?.completedConversation {
                if reply.spaceID == nil, let target = reply.conversation,
                   completed.matches(origin, intent), let previous = completed.admission,
                   previous.revision == reply.revision, previous.conversation == target {
                    let id = completed.operation.uuidString.lowercased()
                    let turn: ExtensionConversationReceipt = try await request("/api/v1/assistant/turns/" + id)
                    try checkVisit()
                    guard turn.operationID == id, turn.state == .done, let session = turn.session,
                          session.machineID == target.mid, session.sessionID == target.sid,
                          let space = session.space, !space.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else {
                        return unavailable
                    }
                    return accept(reply, space: space)
                }
                page?.completedConversation = nil
            }
            return accept(reply)
        } catch let error as APIError where error.status == 503 {
            return unavailable
        }
    }

    fileprivate func start(_ text: String, replacing: Bool) async throws -> ExtensionConversationBinding {
        try checkVisit()
        let message = text.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !message.isEmpty, let page, page.pendingConversation == nil, let binding = resolved,
              binding.startAvailable, binding.status == (replacing ? .invalidated : .unbound) else {
            return unavailable
        }
        conflict = false
        let id = UUID()
        let body: ExtensionConversationRequest = replacing
            ? .replace(intent, operation: id, text: message, revision: binding.revision)
            : .send(intent, operation: id, text: message)
        var pending = Pending(origin: origin, scope: intent.scope, object: intent.objectRef, operation: id)
        page.pendingConversation = pending
        submittedDraft = draft
        resolved = nil
        do {
            let reply = try await post(body)
            try checkVisit()
            guard reply.status == .active, reply.turnID == id.uuidString.lowercased() else { return uncertain }
            pending.admission = reply
            page.pendingConversation = pending
            processing = true
        } catch let error as APIError where (400..<500).contains(error.status) || error.status == 503 {
            try checkVisit()
            page.pendingConversation = nil
            submittedDraft = nil
            if error.status == 409 {
                if error.code == "operation_reused" {
                    return .unsupported(reason: String(localized: "This request was already used. Check the discussion before sending again. [Extension Collaboration]"))
                }
                let next = try await resumeBinding()
                try checkVisit()
                conflict = true
                return next
            }
            if error.status == 503 { return unavailable }
            throw error
        } catch {
            // A network failure may follow admission. Never repeat this write.
            try checkVisit()
        }
        return try await receipt(pending)
    }

    private func receipt(_ pending: Pending) async throws -> ExtensionConversationBinding {
        guard pending.matches(origin, intent) else { throw CancellationError() }
        let id = pending.operation.uuidString.lowercased()
        let deadline = ContinuousClock.now + .seconds(240)
        defer { processing = false }
        do {
            while ContinuousClock.now < deadline {
                let turn: ExtensionConversationReceipt = try await request("/api/v1/assistant/turns/" + id)
                try checkVisit()
                guard turn.operationID == id else { return uncertain }
                switch turn.state {
                case .pending, .queued, .running, .recording:
                    processing = true
                    try await Task.sleep(for: .milliseconds(600))
                case .unknown:
                    return uncertain
                case .failed:
                    page?.pendingConversation = nil
                    submittedDraft = nil
                    return .unsupported(reason: String(localized: "Couldn't send the message"))
                case .done:
                    guard let session = turn.session else { return uncertain }
                    let current = try await post(.resolve(intent))
                    try checkVisit()
                    guard let ref = current.conversation, session.machineID == ref.mid, session.sessionID == ref.sid,
                          session.space?.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty != true,
                          current.spaceID == nil || current.spaceID == session.space else { return uncertain }
                    if let admitted = pending.admission {
                        guard admitted.conversation == ref, admitted.revision == current.revision,
                              admitted.spaceID == current.spaceID else { return uncertain }
                    }
                    page?.pendingConversation = nil
                    if session.space != nil && current.spaceID == nil {
                        var completed = pending
                        completed.admission = current
                        page?.completedConversation = completed
                    }
                    if draft == submittedDraft { draft = "" }
                    submittedDraft = nil
                    return accept(current, space: session.space)
                }
            }
        } catch {
            try checkVisit()
        }
        return uncertain
    }
}
