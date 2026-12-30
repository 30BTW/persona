import Foundation
import Testing
import BeautifulUI
@testable import Persona
import PersonaWire

/// A question card stays where it is, waiting, while its answer is on its way, and keeps its picks and an error with Retry
/// when the answer fails (#6279).
@MainActor
struct QuestionSendingTests {
    private let folder = FileManager.default.temporaryDirectory.appending(path: "question-sending-\(UUID().uuidString)")
    private let path = "/api/v1/interactions/ix_1/resolve"
    private let answer = Resolution(answers: ["用哪个库？": "pgx"])

    private func card(kind: InteractionKind = .question) -> Interaction {
        let questions = kind == .question ? [Question(question: "用哪个库？", header: nil, multiSelect: false, options: [QuestionOption(label: "pgx")])] : nil
        return Interaction(id: "ix_1", machineID: "m", sessionID: "", kind: kind, toolName: kind == .permission ? "Bash" : nil, questions: questions)
    }

    private func model(_ hub: FakeHub, _ ix: Interaction) -> AppModel {
        let model = AppModel(stateFolder: folder)
        model.forgetRestoredForTests()
        model.apiForTests = hub.client
        model.replaceInteractions("", [ix])
        return model
    }

    private final class Flag: @unchecked Sendable { var on = true }

    // MARK: The attempts

    @Test func aSecondAnswerWhileOneIsOnItsWayIsNotSent() {
        var a = AnswerAttempts()
        #expect(a.begin("ix", answer) != nil)
        #expect(a.progress("ix") == .sending)
        #expect(a.begin("ix", answer) == nil)
        #expect(a.begin("ix", .cancelled) == nil)
        #expect(a.begin("ix", Resolution(answers: ["用哪个库？": "sqlc"])) == nil)
    }

    @Test func aSecondSkipWhileOneIsOnItsWayIsNotSent() {
        var a = AnswerAttempts()
        #expect(a.begin("ix", .cancelled) != nil)
        #expect(a.begin("ix", .cancelled) == nil)
    }

    @Test func canCancelDecodesTrueFalseAndAbsent() throws {
        for (field, expected) in [(#""can_cancel":true"#, true), (#""can_cancel":false"#, false), ("", nil)] as [(String, Bool?)] {
            let json = #"{"id":"ix_1","machine_id":"m","session_id":"","kind":"question""# + (field.isEmpty ? "" : "," + field) + "}"
            let ix = try JSON.decoder.decode(Interaction.self, from: Data(json.utf8))
            #expect(ix.canCancel == expected)
        }
    }

    @Test func theSameAnswerAgainKeepsItsOpAndAnotherOneIsNew() {
        var a = AnswerAttempts()
        let op = a.begin("ix", answer)
        a.fail("ix", "offline")
        #expect(a.progress("ix") == .failed("offline") && a.retryable("ix") == answer)
        #expect(a.begin("ix", answer) == op && a.progress("ix") == .sending)
        a.fail("ix", "offline")
        let other = a.begin("ix", Resolution(answers: ["用哪个库？": "sqlc"]))
        #expect(other != nil && other != op)
    }

    @Test func aFinishedCardLeavesNothing() throws {
        var a = AnswerAttempts()
        let started = a.begin("ix", answer)
        let op = try #require(started)
        let finished = a.finish("ix", op: op)
        #expect(finished)
        #expect(a.progress("ix") == nil && a.retryable("ix") == nil)
    }

    @Test func anOldNilOccurrenceCompletionDoesNotFinishAReplacement() throws {
        var a = AnswerAttempts()
        let started = a.begin("ix", answer)
        let old = try #require(started)
        _ = a.begin("ix", answer, occurrence: "2026-11-21T12:00:01Z")
        let finished = a.finish("ix", op: old)
        #expect(!finished)
        #expect(a.progress("ix") == .sending)
    }

    @Test func aReplacementCompletionRetiresTheOldOperation() throws {
        var a = AnswerAttempts()
        let started = a.begin("ix", answer)
        let old = try #require(started)
        let replaced = a.begin("ix", answer, occurrence: "2026-11-21T12:00:01Z")
        let replacement = try #require(replaced)
        let finished = a.finish("ix", op: replacement)
        #expect(finished)
        let oldFinished = !a.owns("ix", op: old) && !a.finish("ix", op: old)
        #expect(oldFinished)
    }

    @Test func anOldNilOccurrenceFailureDoesNotFailAReplacement() {
        var a = AnswerAttempts()
        _ = a.begin("ix", answer)
        _ = a.begin("ix", answer, occurrence: "2026-11-21T12:00:01Z")
        a.fail("ix", "old request failed")
        #expect(a.progress("ix") == .sending)
    }

    @Test func equivalentOccurrenceTextStillIdentifiesTheSameAttempt() throws {
        var a = AnswerAttempts()
        let started = a.begin("ix", answer, occurrence: "2026-11-21T20:00:00.123456789+08:00")
        let op = try #require(started)
        a.fail("ix", "offline", occurrence: "2026-11-21T12:00:00.123456789Z")
        let repeated = a.begin("ix", answer, occurrence: "2026-11-21T12:00:00.123456789Z")
        #expect(repeated == op)
    }

    // MARK: The model

    @Test func aSkipSendsOnlyCancelAndShowsTheClosedReceipt() async throws {
        let hub = FakeHub()
        hub.on("POST", path, json: #"{"ok":true}"#)
        let ix = card()
        let model = model(hub, ix)
        await model.resolve(ix, .cancelled)
        let requests = hub.sent("POST", path)
        #expect(requests.count == 1)
        let request = try #require(requests.first)
        let body = try #require(request.body)
        #expect(String(data: body, encoding: .utf8) == #"{"cancel":true}"#)
        #expect(model.pendingInteractions.isEmpty)
        #expect(model.toast?.message == "已关闭提问，未回复")
    }

    @Test func aSkipThatFindsAnotherAnswerKeepsItsAlreadyReceipt() async {
        let hub = FakeHub()
        hub.on("POST", path, json: #"{"ok":true,"already":true,"status":"resolved","resolution":{"answers":{"用哪个库？":"pgx"}}}"#)
        let ix = card()
        let model = model(hub, ix)
        await model.resolve(ix, .cancelled)
        #expect(model.toast?.message.contains("pgx") == true)
        #expect(model.toast?.message != "已关闭提问，未回复")
    }

    @Test func aFailedSkipKeepsTheCardWithItsPicks() async {
        let hub = FakeHub()
        let ix = card()
        let model = model(hub, ix)
        // BeautifulUI holds the current answers here before cancelling; a failure rebuilds its card from this value.
        let kept = ApprovalAnswers(picks: [0: [0]], custom: [:])
        let shown = BUIQuestionForm.shown(kept, ix.questions ?? [])
        hub.on("POST", path) { _ in throw APIError(status: 400, message: "bad request") }
        await model.resolve(ix, .cancelled)
        #expect(model.pendingInteractions.count == 1)
        #expect(model.answerFailure(ix.uid) != nil)
        #expect(BUIQuestionForm.shown(kept, ix.questions ?? []) == shown)
        #expect(BUIQuestionForm.answers(kept, ix.questions ?? []) == ["用哪个库？": "pgx"])
    }

    @Test func theCardStaysSendingUntilTheHubHasTheAnswer() async {
        let hub = FakeHub()
        let ix = card()
        let model = model(hub, ix)
        var during: (card: Bool, progress: AnswerAttempts.Progress?)?
        hub.on("POST", path) { _ in
            during = (model.pendingInteractions.count == 1, model.answerProgress(ix.uid))
            return Data(#"{"ok":true}"#.utf8)
        }
        await model.resolve(ix, answer)
        #expect(during?.card == true && during?.progress == .sending)
        #expect(model.pendingInteractions.isEmpty && model.answerProgress(ix.uid) == nil)
    }

    @Test func interactionDeliveryFieldsRoundTrip() throws {
        let json = #"{"id":"ix_1","machine_id":"m","session_id":"","kind":"question","can_queue_answer":true,"answer_delivery":"queued"}"#
        let ix = try JSON.decoder.decode(Interaction.self, from: Data(json.utf8))
        #expect(ix.canQueueAnswer == true && ix.answerDelivery == "queued")
        let encoded = try JSON.encoder.encode(ix)
        let object = try #require(try JSONSerialization.jsonObject(with: encoded) as? [String: Any])
        #expect(object["can_queue_answer"] as? Bool == true && object["answer_delivery"] as? String == "queued")
        #expect(try JSON.decoder.decode(Interaction.self, from: encoded) == ix)

        let legacy = try JSON.decoder.decode(Interaction.self, from: Data(#"{"id":"ix_1","machine_id":"m","session_id":"","kind":"question"}"#.utf8))
        #expect(legacy.canQueueAnswer == nil && legacy.answerDelivery == nil)
        let legacyEncoded = try #require(try JSONSerialization.jsonObject(with: JSON.encoder.encode(legacy)) as? [String: Any])
        #expect(legacyEncoded["can_queue_answer"] == nil && legacyEncoded["answer_delivery"] == nil)
    }

    @Test(arguments: [false, true])
    func queuedReceiptKeepsTheCardAndBlocksAnotherAnswer(_ legacy: Bool) async {
        let hub = FakeHub()
        var ix = card()
        ix.canQueueAnswer = legacy ? nil : true
        let model = model(hub, ix)
        hub.on("POST", path) { _ in
            if legacy { throw APIError(status: 409, message: "queued", fields: ["code": "answer_queued"]) }
            return Data(#"{"ok":true,"status":"queued"}"#.utf8)
        }

        await model.resolve(ix, answer)
        #expect(model.interactions[ix.uid]?.answerDeliveryState == .queued)
        #expect(model.answerProgress(ix.uid) == nil && model.answerFailure(ix.uid) == nil && model.toast == nil)
        await model.retryAnswer(ix)
        await model.resolve(ix, .cancelled) // The stale card still has no delivery status.
        #expect(hub.sent("POST", path).map { $0.headers["Prefer"] } == [legacy ? nil : "respond-async"])

        model.handle(.interactionResolved(ix.id, assistant: nil), group: "")
        #expect(model.pendingInteractions.isEmpty)
    }

    @Test(arguments: ["input_draft", "dialog_open"])
    func lateQueuedReceiptLeavesNewerTerminalStateAnswerable(_ status: String) async {
        let hub = FakeHub()
        let ix = card()
        let model = model(hub, ix)
        var updated = ix
        updated.answerDelivery = status
        hub.on("POST", path) { _ in
            model.handle(.interaction(updated), group: "")
            return Data(#"{"ok":true,"status":"queued"}"#.utf8)
        }

        await model.resolve(ix, answer)
        #expect(model.interactions[ix.uid]?.answerDelivery == status)
        #expect(model.interactions[ix.uid]?.answerDeliveryState?.blocksAnswer == false)
        #expect(model.answerFailure(ix.uid) == nil)

        hub.on("POST", path, json: #"{"ok":true,"status":"queued"}"#)
        await model.resolve(updated, answer)
        #expect(model.interactions[ix.uid]?.answerDeliveryState == .queued)
        let ops = hub.sent("POST", path).compactMap { $0.headers[OpRetry.header] }
        #expect(ops.count == 2 && Set(ops).count == 2)
    }

    @Test func reconnectSnapshotsReconcileDeliveryWithoutUndoingANewerReceipt() async {
        let hub = FakeHub()
        let ix = card()
        let model = model(hub, ix)
        hub.on("POST", path, json: #"{"ok":true,"status":"queued"}"#)
        await model.resolve(ix, answer)

        model.replaceInteractions("", [ix], askedAt: .distantPast)
        #expect(model.interactions[ix.uid]?.answerDeliveryState == .queued)
        var updated = ix
        updated.answerDelivery = "unconfirmed"
        model.replaceInteractions("", [updated], askedAt: .distantFuture)
        #expect(model.interactions[ix.uid]?.answerDeliveryState == .unconfirmed)
        await model.resolve(ix, answer)
        #expect(hub.sent("POST", path).count == 1)
        model.replaceInteractions("", [ix], askedAt: .distantFuture)
        #expect(model.interactions[ix.uid]?.answerDeliveryState == nil)
    }

    @Test func lateQueuedReceiptDoesNotRestoreAClosedCard() async {
        let hub = FakeHub()
        let ix = card()
        let model = model(hub, ix)
        hub.on("POST", path) { _ in
            model.handle(.interactionResolved(ix.id, assistant: nil), group: "")
            return Data(#"{"ok":true,"status":"queued"}"#.utf8)
        }
        await model.resolve(ix, answer)
        #expect(model.pendingInteractions.isEmpty && model.answerProgress(ix.uid) == nil)
    }

    @Test(arguments: ["unconfirmed", "answer_unconfirmed"])
    func unconfirmedConflictKeepsTheCardLockedAndReportsAnError(_ code: String) async {
        let hub = FakeHub()
        let ix = card()
        let model = model(hub, ix)
        hub.on("POST", path) { _ in
            throw APIError(status: 409, message: "receipt unconfirmed", fields: ["code": code])
        }
        await model.resolve(ix, answer)
        #expect(model.interactions[ix.uid]?.answerDeliveryState == .unconfirmed)
        #expect(model.answerFailure(ix.uid) == nil && model.toast?.message == "receipt unconfirmed")
        #expect(model.toast?.style == .error)
        await model.retryAnswer(ix)
        await model.resolve(ix, answer)
        #expect(hub.sent("POST", path).count == 1)
    }

    @Test func goneAnswerClosesTheCardWithTheDeliveryError() async {
        let hub = FakeHub()
        let ix = card()
        let model = model(hub, ix)
        hub.on("POST", path) { _ in
            throw APIError(status: 410, message: "gone", fields: ["code": "codex_answer_gone"])
        }
        await model.resolve(ix, answer)
        #expect(model.pendingInteractions.isEmpty && model.answerFailure(ix.uid) == nil)
        #expect(model.toast?.message == "Agent 已结束或问题已关闭，回答未能送达。")
        #expect(model.toast?.style == .error)
    }

    @Test func aFailedAnswerKeepsTheCardWithItsErrorAndRetrySendsTheSameOp() async {
        let hub = FakeHub()
        let ix = card()
        let model = model(hub, ix)
        let failing = Flag()
        hub.on("POST", path) { _ in
            if failing.on { throw APIError(status: 400, message: "bad request") }
            return Data(#"{"ok":true}"#.utf8)
        }
        await model.resolve(ix, answer)
        #expect(model.pendingInteractions.count == 1)
        #expect(model.answerFailure(ix.uid) != nil && model.answerProgress(ix.uid) != .sending)
        #expect(model.toast == nil, "the card says it, not a toast")
        failing.on = false
        await model.retryAnswer(ix)
        #expect(model.pendingInteractions.isEmpty && model.answerProgress(ix.uid) == nil)
        let ops = hub.sent("POST", path).map { $0.headers[OpRetry.header] }
        #expect(ops.count == 2 && ops[0] != nil && ops[0] == ops[1])
    }

    @Test func aSecondTapWhileSendingSendsNothing() async {
        let hub = FakeHub()
        hub.on("POST", path, json: #"{"ok":true}"#)
        let ix = card()
        let model = model(hub, ix)
        // A hub that takes its time, so that the second tap comes while the first answer is on its way.
        var slow = hub.client
        let inner = slow.transport!
        slow.transport = { req in
            try await Task.sleep(for: .milliseconds(200))
            return try await inner(req)
        }
        model.apiForTests = slow
        async let first: Void = model.resolve(ix, answer)
        try? await Task.sleep(for: .milliseconds(50))
        #expect(model.answerProgress(ix.uid) == .sending && model.pendingInteractions.count == 1)
        await model.resolve(ix, answer)
        await first
        #expect(hub.sent("POST", path).count == 1)
        #expect(model.pendingInteractions.isEmpty)
    }

    @Test func theHubEndingTheCardWhileSendingTakesItAway() async {
        let hub = FakeHub()
        let ix = card()
        let model = model(hub, ix)
        hub.on("POST", path) { _ in
            model.handle(.interactionResolved("ix_1", assistant: nil), group: "")
            throw APIError(status: 409, message: "prompt_changed")
        }
        await model.resolve(ix, answer)
        #expect(model.pendingInteractions.isEmpty && model.answerProgress(ix.uid) == nil)
    }

    @Test func aLateQuestionAnswerResponseKeepsASameIDReplacement() async {
        let hub = FakeHub()
        var first = card()
        first.createdAt = Date(timeIntervalSince1970: 1_000)
        var replacement = first
        replacement.createdAt = first.createdAt!.addingTimeInterval(1)
        replacement.summary = "replacement"
        let model = model(hub, first)
        hub.on("POST", path) { _ in
            model.handle(.interaction(replacement), group: "")
            return Data(#"{"ok":true}"#.utf8)
        }
        await model.resolve(first, answer)
        #expect(model.interactions[first.uid]?.createdAt == replacement.createdAt)
        model.replaceInteractions("", [replacement])
        #expect(model.interactions[first.uid]?.createdAt == replacement.createdAt)
    }

    @Test func aLateAlreadyResponseDoesNotPublishForAReplacement() async {
        let hub = FakeHub()
        var first = card()
        first.createdAt = Date(timeIntervalSince1970: 1_000)
        var replacement = first
        replacement.createdAt = first.createdAt!.addingTimeInterval(1)
        replacement.summary = "replacement"
        let model = model(hub, first)
        hub.on("POST", path) { _ in
            model.handle(.interaction(replacement), group: "")
            return Data(#"{"ok":true,"already":true,"status":"resolved","resolution":{"answered_by":"assistant","answers":{"用哪个库？":"pgx"}}}"#.utf8)
        }
        await model.resolve(first, answer)
        #expect(model.interactions[first.uid]?.summary == "replacement")
        #expect(model.delegatedAnswers.isEmpty && model.toast == nil)
    }

    @Test func aReplacementArrivingDuringAPermissionAnswerStaysPending() async {
        let hub = FakeHub()
        var first = card(kind: .permission)
        first.createdAt = Date(timeIntervalSince1970: 1_000)
        var replacement = first
        replacement.createdAt = first.createdAt!.addingTimeInterval(1)
        replacement.summary = "replacement"
        let model = model(hub, first)
        hub.on("POST", path) { _ in
            model.handle(.interaction(replacement), group: "")
            return Data(#"{"ok":true}"#.utf8)
        }
        await model.resolve(first, Resolution(allow: true))
        #expect(model.interactions[first.uid]?.createdAt == replacement.createdAt)
        model.replaceInteractions("", [replacement])
        #expect(model.interactions[first.uid]?.createdAt == replacement.createdAt)
    }

    @Test func catchUpInstallsANanosecondReplacementWithoutRevertingToAnOlderSnapshot() throws {
        let first = try JSON.decoder.decode(Interaction.self, from: Data(#"{"id":"ix_1","machine_id":"m","session_id":"","kind":"permission","created_at":"2026-11-21T01:02:03.000000001Z"}"#.utf8))
        let replacement = try JSON.decoder.decode(Interaction.self, from: Data(#"{"id":"ix_1","machine_id":"m","session_id":"","kind":"permission","created_at":"2026-11-21T01:02:03.000000002Z","summary":"replacement"}"#.utf8))
        let model = model(FakeHub(), first)
        model.replaceInteractions("", [replacement])
        #expect(model.interactions[first.uid]?.createdAtWire == replacement.createdAtWire)
        model.replaceInteractions("", [first])
        #expect(model.interactions[first.uid]?.createdAtWire == replacement.createdAtWire)
        model.handle(.interaction(first), group: "")
        #expect(model.interactions[first.uid]?.createdAtWire == replacement.createdAtWire)
    }

    @Test func catchUpInstallsANanosecondOnlyReplacement() throws {
        let first = try JSON.decoder.decode(Interaction.self, from: Data(#"{"id":"ix_1","machine_id":"m","session_id":"","kind":"permission","created_at":"2026-11-21T01:02:03.000000001Z"}"#.utf8))
        let replacement = try JSON.decoder.decode(Interaction.self, from: Data(#"{"id":"ix_1","machine_id":"m","session_id":"","kind":"permission","created_at":"2026-11-21T01:02:03.000000002Z"}"#.utf8))
        #expect(first == replacement) // Compatibility Date equality is why this exercises the store's occurrence fence.
        let model = model(FakeHub(), first)
        model.replaceInteractions("", [replacement])
        #expect(model.interactions[first.uid]?.createdAtWire == replacement.createdAtWire)
    }

    @Test func watchAnswerCompletionRemovesOnlyItsDisplayedOccurrence() throws {
        let first = try JSON.decoder.decode(Interaction.self, from: Data(#"{"id":"ix_1","machine_id":"m","session_id":"","kind":"permission","created_at":"2026-11-21T01:02:03.000000001Z"}"#.utf8))
        let replacement = try JSON.decoder.decode(Interaction.self, from: Data(#"{"id":"ix_1","machine_id":"m","session_id":"","kind":"permission","created_at":"2026-11-21T01:02:03.000000002Z"}"#.utf8))
        #expect(interactionRemovalMatches(first, resolved: first))
        #expect(!interactionRemovalMatches(replacement, resolved: first))
        var legacy = first
        legacy.createdAt = nil
        #expect(interactionRemovalMatches(replacement, resolved: legacy))
    }

    @Test func aSameIDReplacementIsANewArrivalButItsReplayIsNot() throws {
        let first = try JSON.decoder.decode(Interaction.self, from: Data(#"{"id":"ix_1","machine_id":"m","session_id":"","kind":"permission","created_at":"2026-11-21T01:02:03.000000001Z"}"#.utf8))
        let replacement = try JSON.decoder.decode(Interaction.self, from: Data(#"{"id":"ix_1","machine_id":"m","session_id":"","kind":"permission","created_at":"2026-11-21T01:02:03.000000002Z"}"#.utf8))
        #expect(AppModel.announcesInteraction(replacement, replacing: first))
        #expect(!AppModel.announcesInteraction(replacement, replacing: replacement))
    }

    @Test func aNanosecondReplacementSurvivesAnEarlierResolvedEvent() throws {
        let first = try JSON.decoder.decode(Interaction.self, from: Data(#"{"id":"ix_1","machine_id":"m","session_id":"","kind":"permission","created_at":"2026-11-21T01:02:03.000000001Z"}"#.utf8))
        let replacement = try JSON.decoder.decode(Interaction.self, from: Data(#"{"id":"ix_1","machine_id":"m","session_id":"","kind":"permission","created_at":"2026-11-21T01:02:03.000000002Z","summary":"replacement"}"#.utf8))
        let hub = FakeHub()
        let model = model(hub, first)
        model.handle(.interaction(replacement), group: "")
        let resolved = try #require(ServerEvent.decode(Data(#"{"type":"interaction_resolved","id":"ix_1","created_at":"2026-11-21T01:02:03.000000001Z"}"#.utf8)))
        model.handle(resolved, group: "")
        #expect(model.interactions[first.uid]?.createdAtWire == "2026-11-21T01:02:03.000000002Z")
        model.replaceInteractions("", [replacement])
        #expect(model.interactions[first.uid]?.createdAtWire == replacement.createdAtWire)
    }

    @Test func anEarlierResolvedEventDoesNotBlockANewerPermissionRetry() async throws {
        let first = try JSON.decoder.decode(Interaction.self, from: Data(#"{"id":"ix_1","machine_id":"m","session_id":"","kind":"permission","created_at":"2026-11-21T01:02:03.000000001Z"}"#.utf8))
        let replacement = try JSON.decoder.decode(Interaction.self, from: Data(#"{"id":"ix_1","machine_id":"m","session_id":"","kind":"permission","created_at":"2026-11-21T01:02:03.000000002Z","summary":"replacement"}"#.utf8))
        let resolved = try #require(ServerEvent.decode(Data(#"{"type":"interaction_resolved","id":"ix_1","created_at":"2026-11-21T01:02:03.000000001Z"}"#.utf8)))
        let hub = FakeHub()
        let model = model(hub, replacement)
        hub.on("POST", path) { _ in
            // The permission card is optimistically hidden while B is in flight.
            // A's delayed withdrawal must not poison B's put-back state.
            model.handle(resolved, group: "")
            throw APIError(status: 400, message: "try again")
        }
        await model.resolve(replacement, Resolution(allow: true))
        #expect(model.interactions[first.uid]?.createdAtWire == replacement.createdAtWire)
        model.replaceInteractions("", [replacement])
        #expect(model.interactions[first.uid]?.createdAtWire == replacement.createdAtWire)
    }

    @Test func aDatedAnswerCannotRemoveAnArrivedLegacyReplacement() async throws {
        var dated = card()
        dated.createdAt = Date(timeIntervalSince1970: 1_000)
        let first = try JSON.decoder.decode(Interaction.self, from: JSONEncoder().encode(dated))
        var replacement = first
        replacement.createdAt = nil
        replacement.summary = "legacy replacement"
        let hub = FakeHub()
        let model = model(hub, first)
        hub.on("POST", path) { _ in
            model.handle(.interaction(replacement), group: "")
            return Data(#"{"ok":true}"#.utf8)
        }
        await model.resolve(first, answer)
        #expect(model.interactions[first.uid]?.summary == "legacy replacement")
        model.replaceInteractions("", [replacement])
        #expect(model.interactions[first.uid]?.summary == "legacy replacement")
    }

    @Test func anOrdinaryDatedAnswerCannotRestoreItsHubEndedOccurrence() async throws {
        let ix = try JSON.decoder.decode(Interaction.self, from: Data(#"{"id":"ix_1","machine_id":"m","session_id":"","kind":"permission","created_at":"2026-11-21T01:02:03.000000001Z"}"#.utf8))
        let resolved = try #require(ServerEvent.decode(Data(#"{"type":"interaction_resolved","id":"ix_1","created_at":"2026-11-21T01:02:03.000000001Z"}"#.utf8)))
        let hub = FakeHub()
        let model = model(hub, ix)
        hub.on("POST", path) { _ in
            model.handle(resolved, group: "")
            throw APIError(status: 400, message: "request failed after withdrawal")
        }
        await model.resolve(ix, Resolution(allow: true))
        #expect(model.interactions[ix.uid] == nil && model.answerProgress(ix.uid) == nil)
        model.replaceInteractions("", [])
        #expect(model.interactions[ix.uid] == nil)
    }

    @Test func otherCardsStillGoAtOnce() async {
        let hub = FakeHub()
        let ix = card(kind: .permission)
        let model = model(hub, ix)
        var during: Int?
        hub.on("POST", path) { _ in
            during = model.pendingInteractions.count
            return Data(#"{"ok":true}"#.utf8)
        }
        await model.resolve(ix, Resolution(allow: true))
        #expect(during == 0)
    }

    @Test func queuedAnswerWaitFieldsDecodeAndRoundTrip() throws {
        let json = #"""
        {"id":"ix_1","machine_id":"m","session_id":"","kind":"question",
         "can_queue_answer":true,"answer_delivery":"queued",
         "answer_queued_at":"2026-12-21T14:00:00+08:00",
         "answer_wait_reason":"claude_hook_unavailable","can_interrupt_answer":true}
        """#
        let ix = try JSON.decoder.decode(Interaction.self, from: Data(json.utf8))
        let expectedAt = try #require(JSON.parseDate("2026-12-21T06:00:00Z"))
        #expect(ix.answerQueuedAt == expectedAt)
        #expect(ix.answerWaitReason == "claude_hook_unavailable")
        #expect(ix.canInterruptAnswer == true)
        #expect(ix.canInterruptQueuedAnswer)

        let encoded = try JSON.encoder.encode(ix)
        let object = try #require(try JSONSerialization.jsonObject(with: encoded) as? [String: Any])
        #expect(object["answer_queued_at"] as? String == "2026-12-21T06:00:00Z")
        #expect(object["answer_wait_reason"] as? String == "claude_hook_unavailable")
        #expect(object["can_interrupt_answer"] as? Bool == true)
        #expect(try JSON.decoder.decode(Interaction.self, from: encoded) == ix)

        // Missing, null, empty, malformed, and Go zero-time timestamps never fail decode or invent an elapsed clock.
        for field in ["", #","answer_queued_at":null"#, #","answer_queued_at":"""#,
                      #","answer_queued_at":"not-a-date""#, #","answer_queued_at":"0001-01-01T00:00:00Z""#] {
            let raw = #"{"id":"ix_1","machine_id":"m","session_id":"","kind":"question","answer_delivery":"queued""# + field + "}"
            let decoded = try JSON.decoder.decode(Interaction.self, from: Data(raw.utf8))
            #expect(decoded.answerQueuedAt == nil)
            #expect(decoded.answerWaitReason == nil)
            #expect(decoded.canInterruptAnswer == nil)
            #expect(!decoded.canInterruptQueuedAnswer)
        }

        // Resolution.interruptAndDeliver serializes strictly as {"action":"interrupt_and_deliver"}.
        let body = try JSON.encoder.encode(Resolution.interruptAndDeliver)
        let bodyObj = try #require(try JSONSerialization.jsonObject(with: body) as? [String: Any])
        #expect(bodyObj.count == 1 && bodyObj["action"] as? String == "interrupt_and_deliver")
    }

    @Test func queuedWaitReasonCopyAndElapsedFormatting() throws {
        let genericWorking = String(localized: "The current turn is running and safe in-turn delivery is unavailable.")
        let cases: [(String?, String)] = [
            ("checking", String(localized: "Checking how to deliver the answer.")),
            ("working", genericWorking),
            ("busy", genericWorking),
            ("delivery_busy", String(localized: "Another message is being delivered to this Agent.")),
            ("transcript_unavailable", String(localized: "The conversation record cannot be read right now.")),
            ("native_layout", String(localized: "The native question screen could not be identified safely.")),
            ("native_unavailable", String(localized: "The native question screen could not be identified safely.")),
            ("native_changed", String(localized: "The native question changed before submission.")),
            ("draft", String(localized: "The native answer editor contains a local draft.")),
            ("protocol_unsupported", String(localized: "This Codex version does not support in-turn answers.")),
            ("older_peer", String(localized: "Persona on the Agent's computer needs an update for safe in-turn answers.")),
            ("compacting", String(localized: "The Agent is compacting its conversation.")),
            ("multiple_questions", String(localized: "Several questions are open; the native target cannot be identified safely.")),
            ("protocol_unavailable", String(localized: "The Codex connection is not ready to accept an in-turn answer.")),
            ("claude_hook_unavailable", String(localized: "This question has no confirmed in-turn reply channel. Sending through the available channel would interrupt the turn.")),
            ("future_unknown_code", genericWorking),
            ("", genericWorking),
            (nil, genericWorking),
        ]
        for (code, expected) in cases {
            #expect(AnswerDelivery.waitReasonText(code) == expected)
        }

        let queuedAt = try #require(JSON.parseDate("2026-12-21T06:00:00Z"))
        var ix = card()
        ix.answerDelivery = AnswerDelivery.queued.rawValue
        #expect(AnswerDelivery.statusLine(for: ix, now: queuedAt.addingTimeInterval(15))
            == String(localized: "The answer is queued. It will be delivered when the Agent is idle."))

        ix.answerWaitReason = "claude_hook_unavailable"
        #expect(AnswerDelivery.statusLine(for: ix, now: queuedAt.addingTimeInterval(15))
            == AnswerDelivery.waitReasonText("claude_hook_unavailable"))

        ix.answerQueuedAt = queuedAt
        #expect(AnswerDelivery.statusLine(for: ix, now: queuedAt.addingTimeInterval(12))
            == "\(AnswerDelivery.waitReasonText("claude_hook_unavailable")) \(AnswerDelivery.waitElapsedText(seconds: 12))")
        // Clock skew in the past clamps to 0s rather than rendering a negative duration.
        #expect(AnswerDelivery.elapsedSeconds(since: queuedAt, now: queuedAt.addingTimeInterval(-5)) == 0)
        #expect(AnswerDelivery.statusLine(for: ix, now: queuedAt.addingTimeInterval(-5))
            == "\(AnswerDelivery.waitReasonText("claude_hook_unavailable")) \(AnswerDelivery.waitElapsedText(seconds: 0))")
    }

    @Test func answerLockedBypassAllowsInterruptOnlyForInterruptibleQueuedCards() throws {
        var ix = card()
        #expect(ix.allowsResolutionWhileLocked(answer))
        #expect(!ix.allowsResolutionWhileLocked(.interruptAndDeliver))

        ix.answerDelivery = AnswerDelivery.queued.rawValue
        ix.canInterruptAnswer = false
        #expect(ix.answerLocked)
        #expect(!ix.allowsResolutionWhileLocked(answer))
        #expect(!ix.allowsResolutionWhileLocked(.interruptAndDeliver))

        ix.canInterruptAnswer = true
        #expect(ix.answerLocked)
        #expect(!ix.allowsResolutionWhileLocked(answer))
        #expect(ix.allowsResolutionWhileLocked(.interruptAndDeliver))

        ix.answerDelivery = AnswerDelivery.unconfirmed.rawValue
        #expect(ix.answerLocked)
        #expect(!ix.allowsResolutionWhileLocked(answer))
        #expect(!ix.allowsResolutionWhileLocked(.interruptAndDeliver))

        let first = try JSON.decoder.decode(Interaction.self, from: Data(
            #"{"id":"ix_1","machine_id":"m","session_id":"","kind":"question","created_at":"2026-12-21T06:00:00Z","answer_delivery":"queued","can_interrupt_answer":true}"#.utf8))
        let replacement = try JSON.decoder.decode(Interaction.self, from: Data(
            #"{"id":"ix_1","machine_id":"m","session_id":"","kind":"question","created_at":"2026-12-21T06:00:01Z","answer_delivery":"queued","can_interrupt_answer":true}"#.utf8))
        let updated = markInteractionInterruptRequested([first, replacement], interrupted: first)
        #expect(updated[0].canInterruptAnswer == false)
        #expect(updated[1].canInterruptAnswer == true)
    }

    @Test func interruptAndDeliverBypassesAnswerLockedPreventsReentryAndReconcilesSnapshots() async throws {
        let hub = FakeHub()
        let queuedAt = try #require(JSON.parseDate("2026-12-21T06:00:00Z"))
        var draft = card()
        draft.canQueueAnswer = true
        draft.answerDelivery = AnswerDelivery.queued.rawValue
        draft.answerQueuedAt = queuedAt
        draft.answerWaitReason = "claude_hook_unavailable"
        draft.canInterruptAnswer = true
        let ix = draft
        let model = model(hub, ix)

        // Ordinary answer stays blocked by answerLocked even when can_interrupt_answer is true.
        await model.resolve(ix, answer)
        #expect(hub.sent("POST", path).isEmpty)

        // Network/server failure on interrupt_and_deliver surfaces an error toast and keeps the button retryable.
        hub.on("POST", path) { _ in throw APIError(status: 500, message: "delivery worker failed") }
        await model.interruptQueuedAnswer(ix)
        #expect(hub.sent("POST", path).count == 1)
        #expect(!model.isInterruptingAnswer(ix.uid))
        #expect(model.interactions[ix.uid]?.canInterruptAnswer == true)
        #expect(model.toast?.style == .error && model.toast?.message == "delivery worker failed")
        model.toast = nil

        // In-flight interrupt blocks concurrent double-taps and sends {"action":"interrupt_and_deliver"} with an op ID.
        hub.on("POST", path, json: #"{"ok":true,"status":"queued"}"#)
        var slow = hub.client
        let inner = slow.transport!
        slow.transport = { req in
            try await Task.sleep(for: .milliseconds(150))
            return try await inner(req)
        }
        model.apiForTests = slow

        let first = Task { @MainActor in await model.interruptQueuedAnswer(ix) }
        try? await Task.sleep(for: .milliseconds(40))
        #expect(model.isInterruptingAnswer(ix.uid))
        await model.interruptQueuedAnswer(ix)
        await first.value

        let sent = hub.sent("POST", path)
        #expect(sent.count == 2)
        let lastReq = try #require(sent.last)
        #expect(lastReq.headers[OpRetry.header] != nil)
        let body = try #require(lastReq.body)
        let decodedBody = try JSON.decoder.decode(Resolution.self, from: body)
        #expect(decodedBody == .interruptAndDeliver)
        #expect(!model.isInterruptingAnswer(ix.uid))
        #expect(model.interactions[ix.uid]?.canInterruptAnswer == false)

        // A stale snapshot from before the interrupt cannot restore canInterruptAnswer; a second tap sends nothing.
        model.replaceInteractions("", [ix], askedAt: .distantPast)
        #expect(model.interactions[ix.uid]?.canInterruptAnswer == false)
        await model.interruptQueuedAnswer(ix)
        #expect(hub.sent("POST", path).count == 2)

        // A newer snapshot updates wait reason, queued timestamp, and interrupt availability on the same occurrence.
        var refreshed = ix
        refreshed.answerWaitReason = "delivery_busy"
        refreshed.answerQueuedAt = queuedAt.addingTimeInterval(30)
        refreshed.canInterruptAnswer = true
        model.replaceInteractions("", [refreshed], askedAt: .distantFuture)
        #expect(model.interactions[ix.uid]?.answerWaitReason == "delivery_busy")
        #expect(model.interactions[ix.uid]?.answerQueuedAt == queuedAt.addingTimeInterval(30))
        #expect(model.interactions[ix.uid]?.canInterruptAnswer == true)
    }
}
