import Foundation
import SwiftUI
import Testing
@testable import Persona
import PersonaWire

/// Regression and structural tests for modularized `InteractionViews` and shared `InteractionAnswerState`.
@MainActor
struct InteractionViewsModularizationTests {
    private static let repoRoot = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent()
        .deletingLastPathComponent()
        .deletingLastPathComponent()

    private func makeModel(_ name: String, hub: FakeHub? = nil) -> (AppModel, URL) {
        let dir = FileManager.default.temporaryDirectory.appending(path: "interaction-mod-\(name)-\(UUID().uuidString)")
        let model = AppModel(stateFolder: dir, readHubRegistry: { .registry(HubRegistry()) })
        model.forgetRestoredForTests()
        if let hub { model.apiForTests = hub.client }
        return (model, dir)
    }

    private func decodeInteraction(_ json: String) throws -> Interaction {
        try JSON.decoder.decode(Interaction.self, from: Data(json.utf8))
    }

    @Test func answerStateDerivesSendingLockedFailureAndSkipCapabilities() throws {
        let (model, dir) = makeModel("context")
        defer { try? FileManager.default.removeItem(at: dir) }

        let ix = try decodeInteraction("""
        {"id":"ix_ctx","machine_id":"m1","session_id":"s1","kind":"question","can_cancel":true,
         "questions":[{"question":"Pick one","multi_select":false,"options":[{"label":"A"}]}]}
        """)
        model.replaceInteractions("", [ix])

        var state = InteractionAnswerState()
        let idle = state.context(for: ix, in: model, localOnly: false, cardLocked: false)
        #expect(!idle.answerLocked)
        #expect(!idle.isSending)
        #expect(idle.failure == nil)
        #expect(idle.canSkip)
        #expect(idle.canSend)
        #expect(!idle.showsDelegateNotes)

        // Local-only mode disables Skip on stopped Agent cards; cardLocked disables both skip and send.
        #expect(!state.context(for: ix, in: model, localOnly: true, cardLocked: false).canSkip)
        let locked = state.context(for: ix, in: model, localOnly: false, cardLocked: true)
        #expect(!locked.canSkip)
        #expect(!locked.canSend)

        // Setting a local sendingKey marks isSending and blocks re-entry.
        state.sendingKey = "submit"
        let sending = state.context(for: ix, in: model, localOnly: false, cardLocked: false)
        #expect(sending.isSending)
        #expect(!sending.canSend)

        // Queued answer delivery locks the card and suppresses isSending / failure.
        let queued = try decodeInteraction("""
        {"id":"ix_q","machine_id":"m1","session_id":"s1","kind":"question","can_cancel":true,
         "answer_delivery":"queued",
         "questions":[{"question":"Pick one","multi_select":false,"options":[{"label":"A"}]}]}
        """)
        let queuedCtx = state.context(for: queued, in: model, localOnly: false, cardLocked: false)
        #expect(queuedCtx.answerLocked)
        #expect(!queuedCtx.isSending)
        #expect(queuedCtx.failure == nil)
        #expect(!queuedCtx.canSend)
    }

    @Test func answerStateResolveSkipAndRetryEnforceGuardsAndLifecycle() async throws {
        let hub = FakeHub()
        let (model, dir) = makeModel("lifecycle", hub: hub)
        defer { try? FileManager.default.removeItem(at: dir) }

        let ix = try decodeInteraction("""
        {"id":"ix_life","machine_id":"m1","session_id":"","kind":"question","can_cancel":true,
         "questions":[{"question":"Continue?","multi_select":false,"options":[{"label":"Yes"}]}]}
        """)
        model.replaceInteractions("", [ix])

        var state = InteractionAnswerState()
        let binding = Binding(get: { state }, set: { state = $0 })

        // Locked card rejects resolve and skip immediately without network calls.
        let blockedResolve = InteractionAnswerState.resolve(
            binding, interaction: ix, resolution: Resolution(answers: ["Continue?": "Yes"]),
            in: model, cardLocked: true
        )
        #expect(blockedResolve == nil)
        let blockedSkip = InteractionAnswerState.skip(
            binding, interaction: ix, in: model, localOnly: false, cardLocked: true
        )
        #expect(blockedSkip == nil)
        #expect(hub.sent("POST", "/api/v1/interactions/ix_life/resolve").isEmpty)

        // Failing resolve records failure and clears local sendingKey; retry succeeds and clears failure.
        hub.on("POST", "/api/v1/interactions/ix_life/resolve") { _ in throw APIError(status: 503, message: "hub offline") }
        let failTask = try #require(InteractionAnswerState.resolve(
            binding, interaction: ix, resolution: Resolution(answers: ["Continue?": "Yes"]),
            in: model, cardLocked: false
        ))
        #expect(state.sendingKey == "submit")
        // Second call while sending is suppressed.
        #expect(InteractionAnswerState.resolve(
            binding, interaction: ix, resolution: Resolution(answers: ["Continue?": "Yes"]),
            in: model, cardLocked: false
        ) == nil)
        await failTask.value
        #expect(state.sendingKey == nil)
        let failedCtx = state.context(for: ix, in: model)
        #expect(failedCtx.failure != nil)
        #expect(failedCtx.showsFailure)

        // Retry resolves once hub recovers.
        hub.on("POST", "/api/v1/interactions/ix_life/resolve", json: #"{"ok":true}"#)
        let retryTask = try #require(InteractionAnswerState.retry(binding, interaction: ix, in: model, cardLocked: false))
        #expect(state.sendingKey == "retry")
        await retryTask.value
        #expect(state.sendingKey == nil)
        #expect(state.context(for: ix, in: model).failure == nil)
        #expect(model.pendingInteractions.isEmpty)
    }

    @Test func answerStateSkipSetsSkippingFlagAndResetsAfterCompletion() async throws {
        let hub = FakeHub()
        hub.on("POST", "/api/v1/interactions/ix_skip/resolve", json: #"{"ok":true}"#)
        let (model, dir) = makeModel("skip", hub: hub)
        defer { try? FileManager.default.removeItem(at: dir) }

        let ix = try decodeInteraction("""
        {"id":"ix_skip","machine_id":"m1","session_id":"","kind":"question","can_cancel":true,
         "questions":[{"question":"Skip me?","multi_select":false,"options":[{"label":"No"}]}]}
        """)
        model.replaceInteractions("", [ix])

        var state = InteractionAnswerState()
        let binding = Binding(get: { state }, set: { state = $0 })
        var cleanedUp = false
        let task = try #require(InteractionAnswerState.skip(
            binding, interaction: ix, in: model, localOnly: false, cardLocked: false
        ) {
            cleanedUp = true
        })
        #expect(cleanedUp)
        #expect(state.isSkipping)
        #expect(state.sendingKey == "skip")
        await task.value
        #expect(!state.isSkipping)
        #expect(state.sendingKey == nil)
        #expect(model.pendingInteractions.isEmpty)
    }

    @Test func interactionViewsSplitIntoFourCohesiveFilesAndShareAnswerState() throws {
        let dir = Self.repoRoot.appending(path: "apple/Persona/Views/Interactions")
        let core = try String(contentsOf: dir.appending(path: "InteractionViews.swift"), encoding: .utf8)
        let preview = try String(contentsOf: dir.appending(path: "InteractionPreviewAndPanel.swift"), encoding: .utf8)
        let question = try String(contentsOf: dir.appending(path: "QuestionFormViews.swift"), encoding: .utf8)
        let planPerm = try String(contentsOf: dir.appending(path: "PlanAndPermissionForms.swift"), encoding: .utf8)
        let screen = try String(contentsOf: dir.appending(path: "ScreenFormViews.swift"), encoding: .utf8)

        #expect(core.components(separatedBy: .newlines).count < 1300)
        #expect(preview.contains("struct InteractionAnswerState"))
        #expect(preview.contains("struct InteractionFailureSection"))
        #expect(preview.contains("extension InteractionPreviewCard"))
        #expect(preview.contains("extension InteractionPanel"))
        #expect(preview.contains("struct SessionlessCardSheet"))

        #expect(question.contains("extension QuestionForm"))
        #expect(question.contains("struct BUIQuestionForm"))
        #expect(question.contains("InteractionAnswerState"))

        #expect(planPerm.contains("extension PlanForm"))
        #expect(planPerm.contains("struct BUIPlanForm"))
        #expect(planPerm.contains("extension PermissionForm"))
        #expect(planPerm.contains("extension AgentPermissionForm"))
        #expect(planPerm.contains("struct BUIPermissionForm"))
        #expect(planPerm.contains("InteractionAnswerState"))

        #expect(screen.contains("extension ScreenForm"))
        #expect(screen.contains("extension BUIScreenForm"))
        #expect(screen.contains("InteractionAnswerState"))
    }
}
