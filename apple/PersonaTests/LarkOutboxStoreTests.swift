import Foundation
import Testing
@testable import Persona
import PersonaWire

@MainActor struct LarkOutboxStoreTests {
    private func folder() throws -> URL {
        let url = URL.temporaryDirectory.appending(path: UUID().uuidString)
        try FileManager.default.createDirectory(at: url, withIntermediateDirectories: true)
        return url
    }

    private func identity(_ account: String = "fixture-account", group: String = "") -> LarkOutboxIdentity {
        LarkOutboxIdentity(group: group, account: account)
    }

    private func hub() -> FakeHub {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/lark/raw/accounts", json: #"{"activeId":"1","accounts":[{"id":"1","userId":"fixture-account","signedIn":true}]}"#)
        return hub
    }

    private func attachment(in root: URL) async throws -> LarkAttachment {
        let file = root.appending(path: "notes.txt")
        try Data("draft file".utf8).write(to: file)
        return try await .stageFile(file)
    }

    @Test func restartKeepsDraftBytesAndQuoteWithoutSourceAccess() async throws {
        let root = try folder()
        defer { try? FileManager.default.removeItem(at: root) }
        let store = LarkOutboxStore(identity: identity(), feed: "123", base: root)
        let queue = LarkChatOutbox(store: store)
        try await queue.prepare()
        var file: LarkAttachment? = try await attachment(in: root)
        let staged = file!.file
        let quote = LarkReplyTo(id: "source", senderName: "Sender", text: "Question")
        try await queue.saveDraft(LarkDraft(text: "Answer", replyTo: quote), attachments: [file!])
        file = nil
        #expect(!FileManager.default.fileExists(atPath: staged.path))
        try FileManager.default.removeItem(at: root.appending(path: "notes.txt"))
        let restarted = LarkChatOutbox(store: LarkOutboxStore(identity: identity(), feed: "123", base: root))
        try await restarted.prepare()
        #expect(restarted.snapshot.draft == LarkDraft(text: "Answer", replyTo: quote))
        let restored = try #require(restarted.snapshot.attachments.first)
        #expect(try String(contentsOf: restored.file, encoding: .utf8) == "draft file")
        #expect(restored.file.pathExtension == "txt")
        #expect(restarted.items.isEmpty)
        let bytes = try String(contentsOf: await store.directory.appending(path: "state.json"), encoding: .utf8)
        #expect(!bytes.contains("fixture-credential") && !bytes.contains(root.path))
    }

    @Test func restartPreservesMentionRecipientsInDraftAndOutgoing() async throws {
        let root = try folder()
        defer { try? FileManager.default.removeItem(at: root) }
        let store = LarkOutboxStore(identity: identity(), feed: "123", base: root)
        let recipient = LarkMention(userID: "user-example", name: "同事")
        let draft = LarkDraft(text: "@同事 请确认", mentions: [recipient])
        let outgoing = LarkOutgoing(text: "@同事 已更新", mentions: [recipient])
        _ = try await store.save(.init(draft: draft, items: [outgoing]))
        let loaded = try #require(try await store.load())
        #expect(loaded.draft.mentions == [recipient])
        #expect(loaded.items.first?.mentions == [recipient])
        let record = await store.directory.appending(path: "state.json")
        var json = try #require(JSONSerialization.jsonObject(with: Data(contentsOf: record)) as? [String: Any])
        var rows = try #require(json["items"] as? [[String: Any]])
        rows[0].removeValue(forKey: "mentions")
        json["items"] = rows
        try JSONSerialization.data(withJSONObject: json).write(to: record)
        #expect(try await store.load()?.items.first?.mentions == [])
    }

    /// Where a retried message stands among the chat's messages (LarkChatRows, #921) survives a restart; files saved
    /// before it was kept read as never retried.
    @Test func restartKeepsWhenARetriedMessageWasWritten() async throws {
        let root = try folder()
        defer { try? FileManager.default.removeItem(at: root) }
        let store = LarkOutboxStore(identity: identity(), feed: "123", base: root)
        let written = Date(timeIntervalSince1970: 1_800_000_000)
        var outgoing = LarkOutgoing(text: "重发的", at: written)
        outgoing.retry(at: written.addingTimeInterval(60))
        _ = try await store.save(.init(items: [outgoing]))
        #expect(try await store.load()?.items.first?.written == written)
        let record = await store.directory.appending(path: "state.json")
        var json = try #require(JSONSerialization.jsonObject(with: Data(contentsOf: record)) as? [String: Any])
        var rows = try #require(json["items"] as? [[String: Any]])
        rows[0].removeValue(forKey: "firstAt")
        json["items"] = rows
        try JSONSerialization.data(withJSONObject: json).write(to: record)
        #expect(try await store.load()?.items.first?.written == written.addingTimeInterval(60))
    }

    @Test func interruptedSendRestoresOnceWithSameIDAndNeverResendsByItself() async throws {
        let root = try folder()
        defer { try? FileManager.default.removeItem(at: root) }
        let queue = LarkChatOutbox(store: LarkOutboxStore(identity: identity(), feed: "123", base: root))
        try await queue.prepare()
        let file = try await attachment(in: root)
        try await queue.saveDraft(LarkDraft(text: "Caption"), attachments: [file])
        let batch = [LarkOutgoing(text: "Caption", attempted: true), LarkOutgoing(text: "", attachment: file, attempted: true)]
        try await queue.enqueue(batch)
        let restarted = LarkChatOutbox(store: LarkOutboxStore(identity: identity(), feed: "123", base: root))
        try await restarted.prepare()
        #expect(restarted.snapshot.draft.isEmpty && restarted.snapshot.attachments.isEmpty)
        #expect(restarted.items.map(\.id) == batch.map(\.id))
        #expect(restarted.items.allSatisfy { $0.state == .unconfirmed })
        let hub = hub()
        restarted.deliver(batch[0].id, using: hub.client, feed: "123") {}
        await Task.yield()
        #expect(hub.sent("POST", "/api/v1/lark/conversations/123/messages").isEmpty)
        var copy = LarkMessage(id: "local:" + batch[1].clientID, position: "3", senderName: "我", isMine: true,
                               type: "FILE", text: "", recalled: false, replyCount: 0,
                               clientID: batch[1].clientID, localState: "pending")
        try await restarted.settle([copy])
        #expect(restarted.items.count == 2)
        copy.id = "confirmed-copy"; copy.localState = "synced"
        let media = try #require(restarted.items.last?.attachment?.file)
        try await restarted.settle([copy])
        #expect(restarted.items.map(\.id) == [batch[0].id])
        #expect(!FileManager.default.fileExists(atPath: media.path))
        let saved = try await LarkOutboxStore(identity: identity(), feed: "123", base: root).load()
        #expect(saved?.items.map(\.id) == [batch[0].id])
    }

    @Test func queuedFilesStayRetryableButAttemptedAndLegacyFilesStayUnconfirmed() async throws {
        let root = try folder()
        defer { try? FileManager.default.removeItem(at: root) }
        let store = LarkOutboxStore(identity: identity(), feed: "123", base: root)
        let file = try await attachment(in: root)
        let attempted = LarkOutgoing(text: "", attachment: file, attempted: true)
        let queued = LarkOutgoing(text: "", attachment: file)
        _ = try await store.save(.init(items: [attempted, queued]))
        let loaded = try #require(try await store.load())
        #expect(loaded.items[0].state == .unconfirmed && !loaded.items[0].canRetry)
        #expect(loaded.items[1].state == .failed("尚未发送，点按重试") && loaded.items[1].canRetry)
        #expect(loaded.items[1].id == queued.id)
        let url = await store.directory.appending(path: "state.json")
        var record = try #require(JSONSerialization.jsonObject(with: Data(contentsOf: url)) as? [String: Any])
        var rows = try #require(record["items"] as? [[String: Any]])
        rows[1].removeValue(forKey: "attempted")
        record["items"] = rows
        try JSONSerialization.data(withJSONObject: record).write(to: url)
        #expect(try await store.load()?.items[1].state == .unconfirmed)
    }

    @Test func attemptedMarkerIsDurableBeforeNetworkSubmission() async throws {
        let root = try folder()
        defer { try? FileManager.default.removeItem(at: root) }
        let store = LarkOutboxStore(identity: identity(), feed: "123", base: root)
        let queue = LarkChatOutbox(store: store)
        try await queue.prepare()
        let item = LarkOutgoing(text: "check ordering")
        try await queue.enqueue([item])
        var api = hub().client
        api.transport = { request in
            if request.path == "/api/v1/lark/raw/accounts" {
                return Data(#"{"activeId":"1","accounts":[{"id":"1","userId":"fixture-account","signedIn":true}]}"#.utf8)
            }
            let saved = try await store.load()
            #expect(saved?.items.first?.attempted == true)
            #expect(saved?.items.first?.state == .unconfirmed)
            return Data(#"{"message_id":"receipt"}"#.utf8)
        }
        queue.deliver(item.id, using: api, feed: "123") {}
        for _ in 0..<200 where queue.items.first?.state == .sending { try await Task.sleep(for: .milliseconds(10)) }
        #expect(queue.items.first?.state == .sent)
    }

    @Test func attemptMarkerWriteFailureNeverStartsNetworkRequest() async throws {
        let root = try folder()
        defer { try? FileManager.default.removeItem(at: root) }
        let store = LarkOutboxStore(identity: identity(), feed: "123", base: root)
        let queue = LarkChatOutbox(store: store)
        try await queue.prepare()
        let item = LarkOutgoing(text: "must stay local")
        try await queue.enqueue([item])
        let directory = await store.directory
        try FileManager.default.moveItem(at: directory, to: directory.appendingPathExtension("backup"))
        try Data().write(to: directory)
        let hub = hub(), path = "/api/v1/lark/conversations/123/messages"
        hub.on("POST", path, json: #"{"message_id":"unexpected"}"#)
        queue.deliver(item.id, using: hub.client, feed: "123") {}
        for _ in 0..<200 where queue.items.first?.state == .sending { try await Task.sleep(for: .milliseconds(10)) }
        guard case .failed = queue.items.first?.state else { Issue.record("Expected a recoverable local failure"); return }
        #expect(hub.sent("POST", path).isEmpty && queue.items.first?.attempted == false)
    }

    @Test func explicitRecoveryDiscardsCorruptRecordMediaAndOldBackups() async throws {
        let root = try folder()
        defer { try? FileManager.default.removeItem(at: root) }
        let store = LarkOutboxStore(identity: identity(), feed: "123", base: root)
        _ = try await store.save(.init(attachments: [try await attachment(in: root)]))
        let directory = await store.directory
        let record = directory.appending(path: "state.json"), bytes = Data("broken".utf8)
        try bytes.write(to: record)
        let backup = directory.deletingLastPathComponent().appending(path: directory.lastPathComponent + ".recovery-old")
        try FileManager.default.copyItem(at: directory, to: backup)
        let queue = LarkChatOutbox(store: store)
        await #expect(throws: (any Error).self) { try await queue.prepare() }
        #expect(!queue.ready && queue.canRecover)
        try await queue.recover()
        #expect(queue.ready && !queue.canRecover && queue.preparationProblem == nil)
        #expect(!FileManager.default.fileExists(atPath: backup.path))
        #expect(try FileManager.default.contentsOfDirectory(at: directory.appending(path: "files"), includingPropertiesForKeys: nil).isEmpty)
        try await queue.saveDraft(.init(text: "new draft"), attachments: [])
        #expect(try await store.load()?.draft.text == "new draft")
    }

    @Test func newerVersionOffersRecoveryWithoutMisreportingStorageFailure() async throws {
        let root = try folder()
        defer { try? FileManager.default.removeItem(at: root) }
        let store = LarkOutboxStore(identity: identity(), feed: "123", base: root)
        _ = try await store.save(.init())
        try Data(#"{"version":99}"#.utf8).write(to: await store.directory.appending(path: "state.json"))
        let queue = LarkChatOutbox(store: store)
        await #expect(throws: LarkOutboxStore.Failure.version) { try await queue.prepare() }
        #expect(queue.canRecover && queue.preparationProblem == LarkOutboxStore.Failure.version.localizedDescription)
    }

    @Test func failureSurvivesRestartAndExplicitRetryUsesOriginalClientID() async throws {
        let root = try folder()
        defer { try? FileManager.default.removeItem(at: root) }
        let queue = LarkChatOutbox(store: LarkOutboxStore(identity: identity(), feed: "123", base: root))
        try await queue.prepare()
        let file = try await attachment(in: root)
        let item = LarkOutgoing(text: "", state: .failed("离线"), attachment: file)
        try await queue.enqueue([item])
        let restarted = LarkChatOutbox(store: LarkOutboxStore(identity: identity(), feed: "123", base: root))
        try await restarted.prepare()
        #expect(restarted.items.first?.state == .failed("离线"))
        let hub = hub(), path = "/api/v1/lark/conversations/123/files"
        hub.on("POST", path, json: #"{"message_id":"copy"}"#)
        try await restarted.retry(item.id)
        restarted.deliver(item.id, using: hub.client, feed: "123") {}
        for _ in 0..<200 where restarted.items.first?.state == .sending { try await Task.sleep(for: .milliseconds(10)) }
        #expect(restarted.items.first?.state == .sent)
        #expect(hub.sent("POST", path).map { $0.query["client_id"] } == [item.clientID])
        let saved = try await LarkOutboxStore(identity: identity(), feed: "123", base: root).load()
        #expect(saved?.items.first?.messageID == "copy")
        #expect(saved?.items.first?.state == .sent)
    }

    @Test func restoreMovesFileBackToDraftAtomicallyAndKeepsOtherDraftText() async throws {
        let root = try folder()
        defer { try? FileManager.default.removeItem(at: root) }
        let store = LarkOutboxStore(identity: identity(), feed: "123", base: root)
        let queue = LarkChatOutbox(store: store)
        try await queue.prepare()
        let item = LarkOutgoing(text: "", state: .failed("离线"), attachment: try await attachment(in: root))
        try await queue.enqueue([item])
        let file = try #require(queue.items.first?.attachment)
        try await queue.restore(item.id, draft: LarkDraft(text: "Keep this"), attachments: [file])
        let saved = try #require(try await store.load())
        #expect(saved.items.isEmpty && saved.draft.text == "Keep this")
        #expect(saved.attachments.map(\.id) == [file.id])
        #expect(FileManager.default.fileExists(atPath: file.file.path))
        try await queue.saveDraft(LarkDraft(), attachments: [])
        #expect(!FileManager.default.fileExists(atPath: file.file.path))
    }

    @Test func isolatesAccountsGroupsAndChat() async throws {
        let root = try folder()
        defer { try? FileManager.default.removeItem(at: root) }
        let store = LarkOutboxStore(identity: identity(), feed: "123", base: root)
        _ = try await store.save(LarkOutboxSnapshot(draft: LarkDraft(text: "private")))
        #expect(try await LarkOutboxStore(identity: identity("different"), feed: "123", base: root).load() == nil)
        #expect(try await LarkOutboxStore(identity: identity(), feed: "456", base: root).load() == nil)
        #expect(try await LarkOutboxStore(identity: identity(group: "another-group"), feed: "123", base: root).load() == nil)
    }

    @Test func anAcknowledgedFileOutsideTheTailWindowRequiresItsExactOwnedCopy() async throws {
        let queue = LarkChatOutbox(), hub = hub()
        let item = LarkOutgoing(text: "", state: .sent, messageID: "999")
        try await queue.enqueue([item])
        let path = "/api/v1/lark/raw/messages/999"
        hub.on("GET", path, json: #"{"item":{"id":"999","feedId":"other","isMine":true}}"#)
        await queue.verifyAcknowledged(using: hub.client, feed: "123")
        #expect(queue.items.count == 1)
        hub.on("GET", path, json: #"{"item":{"id":"999","feedId":"123","isMine":false}}"#)
        await queue.verifyAcknowledged(using: hub.client, feed: "123")
        #expect(queue.items.count == 1)
        hub.on("GET", path, json: #"{"item":{"id":"999","feedId":"123","isMine":true,"localState":"pending"}}"#)
        await queue.verifyAcknowledged(using: hub.client, feed: "123")
        #expect(queue.items.count == 1)
        hub.on("GET", path, json: #"{"item":{"id":"999","feedId":"123","isMine":true,"localState":"synced"}}"#)
        await queue.verifyAcknowledged(using: hub.client, feed: "123")
        #expect(queue.items.isEmpty)
    }

    @Test func diskFailurePreservesPreviousDraftAndNeverEnqueues() async throws {
        let root = try folder()
        defer { try? FileManager.default.removeItem(at: root) }
        let store = LarkOutboxStore(identity: identity(), feed: "123", base: root)
        let queue = LarkChatOutbox(store: store)
        try await queue.prepare()
        let file = try await attachment(in: root)
        try await queue.saveDraft(LarkDraft(text: "keep"), attachments: [file])
        let dir = await store.directory
        // Rename the original directory aside, then put a file in its place to force writes to fail.
        let backup = dir.deletingLastPathComponent().appending(path: "backup")
        try FileManager.default.moveItem(at: dir, to: backup)
        try Data().write(to: dir)
        await #expect(throws: (any Error).self) { try await queue.enqueue([LarkOutgoing(text: "keep", attachment: file)]) }
        #expect(queue.items.isEmpty && queue.snapshot.draft.text == "keep")
        try FileManager.default.removeItem(at: dir)
        try FileManager.default.moveItem(at: backup, to: dir)
        #expect(try await store.load()?.draft.text == "keep")
    }

    @Test func corruptRecordIsNotOverwrittenAndMissingMediaRemainsRemovable() async throws {
        let root = try folder()
        defer { try? FileManager.default.removeItem(at: root) }
        let store = LarkOutboxStore(identity: identity(), feed: "123", base: root)
        let file = try await attachment(in: root)
        let saved = try await store.save(LarkOutboxSnapshot(attachments: [file]))
        try FileManager.default.removeItem(at: saved.attachments[0].file)
        let queue = LarkChatOutbox(store: store)
        try await queue.prepare()
        #expect(queue.snapshot.attachments.count == 1)
        let missing = try #require(queue.snapshot.attachments.first)
        await #expect(throws: (any Error).self) { try await queue.enqueue([LarkOutgoing(text: "", attachment: missing)]) }
        #expect(queue.items.isEmpty && queue.snapshot.attachments.count == 1)
        try await queue.saveDraft(LarkDraft(), attachments: [])
        let url = await store.directory.appending(path: "state.json")
        let invalid = Data("invalid record".utf8)
        try invalid.write(to: url)
        let broken = LarkChatOutbox(store: store)
        await #expect(throws: (any Error).self) { try await broken.prepare() }
        await #expect(throws: (any Error).self) { try await broken.enqueue([LarkOutgoing(text: "never send")]) }
        #expect(!broken.ready && broken.items.isEmpty)
        #expect(try Data(contentsOf: url) == invalid)
    }

    @Test func selectedAccountWinsOverPrimaryAndLoggedOutIsNeverGuessed() async throws {
        let hub = FakeHub(), path = "/api/v1/lark/raw/accounts"
        hub.on("GET", path, json: #"{"activeId":"2","accounts":[{"id":"1","userId":"primary","signedIn":true,"active":false},{"id":"2","userId":"selected","signedIn":true,"active":true}]}"#)
        #expect(try await hub.client.larkAccountID() == "selected")
        hub.on("GET", path, json: #"{"activeId":"2","accounts":[{"id":"1","userId":"primary","signedIn":true,"active":true},{"id":"2","userId":"selected","signedIn":false}]}"#)
        await #expect(throws: LarkOutboxIdentity.Failure.unavailable) { try await hub.client.larkAccountID() }
    }

    @Test func changingAccountBeforeDeliveryDoesNotAttemptWrite() async throws {
        let root = try folder()
        defer { try? FileManager.default.removeItem(at: root) }
        let store = LarkOutboxStore(identity: identity(), feed: "123", base: root)
        let queue = LarkChatOutbox(store: store), hub = FakeHub()
        hub.on("GET", "/api/v1/lark/raw/accounts", json: #"{"activeId":"2","accounts":[{"id":"2","userId":"other-account","signedIn":true}]}"#)
        let item = LarkOutgoing(text: "stay with original account")
        try await queue.prepare()
        try await queue.enqueue([item])
        queue.deliver(item.id, using: hub.client, feed: "123") {}
        for _ in 0..<200 where queue.items.first?.state == .sending { try await Task.sleep(for: .milliseconds(10)) }
        #expect(queue.items.first?.attempted == false)
        #expect(queue.items.first?.state == .failed(LarkOutboxIdentity.Failure.changed.localizedDescription))
        #expect(hub.sent("POST", "/api/v1/lark/conversations/123/messages").isEmpty)
        #expect(try await store.load()?.items.first?.attempted == false)
    }

    @Test func typingCoalescesAndSendingCannotRestoreStaleDraft() async throws {
        let root = try folder()
        defer { try? FileManager.default.removeItem(at: root) }
        let store = LarkOutboxStore(identity: identity(), feed: "123", base: root)
        let queue = LarkChatOutbox(store: store)
        try await queue.prepare()
        for value in ["a", "ab", "abc"] { queue.scheduleDraft(.init(text: value), attachments: []) }
        #expect(try await store.load()?.draft.isEmpty == true)
        await queue.flushDraft()
        #expect(try await store.load()?.draft.text == "abc")
        queue.scheduleDraft(.init(text: "sent text"), attachments: [])
        try await queue.enqueue([LarkOutgoing(text: "sent text")])
        await queue.flushDraft()
        #expect(try await store.load()?.draft.isEmpty == true)
        queue.scheduleDraft(.init(text: "next draft"), attachments: [])
        await queue.flushDraft()
        #expect(try await store.load()?.draft.text == "next draft")
        #expect(try await store.load()?.items.count == 1)
    }

    @Test func forgottenGroupCancelsLateWritesAndPreservesOtherGroups() async throws {
        let root = try folder()
        defer { try? FileManager.default.removeItem(at: root) }
        let scope = identity()
        let queue = LarkChatOutbox.shared(identity: scope, feed: "123", base: root)
        let other = LarkChatOutbox.shared(identity: identity(group: "other"), feed: "123", base: root)
        try await queue.prepare(); try await other.prepare()
        try await other.saveDraft(.init(text: "keep other group"), attachments: [])
        try await LarkOutboxAccounts.shared.remember(scope.account, group: scope.group, base: root)
        let item = LarkOutgoing(text: "do not recreate removed data")
        try await queue.enqueue([item])
        let transport = hub(), path = "/api/v1/lark/conversations/123/messages"
        transport.on("POST", path, json: #"{"message_id":"late"}"#)
        var client = transport.client
        let answer = try #require(client.transport)
        client.transport = { request in
            let data = try await answer(request)
            // Deliberately ignore cancellation to model a late HTTP completion.
            if request.method == "POST" { try? await Task.sleep(for: .milliseconds(100)) }
            return data
        }
        queue.deliver(item.id, using: client, feed: "123") {}
        queue.scheduleDraft(.init(text: "pending keystroke"), attachments: [])
        for _ in 0..<200 where transport.sent("POST", path).isEmpty { try await Task.sleep(for: .milliseconds(1)) }
        #expect(transport.sent("POST", path).count == 1)
        await LarkChatOutbox.forget(groups: [scope.group], base: root).value
        try await Task.sleep(for: .milliseconds(150))
        await #expect(throws: LarkOutboxIdentity.Failure.removed) { try await queue.saveDraft(.init(text: "late"), attachments: []) }
        #expect(queue.items.isEmpty && queue.invalidated)
        #expect(!FileManager.default.fileExists(atPath: LarkOutboxIdentity.groupDirectory(scope.group, base: root).path))
        #expect(other.snapshot.draft.text == "keep other group")
        let pairedAgain = LarkChatOutbox.shared(identity: scope, feed: "123", base: root)
        try await pairedAgain.prepare()
        #expect(pairedAgain !== queue && pairedAgain.snapshot.draft.isEmpty && pairedAgain.items.isEmpty)
        await LarkChatOutbox.forget(base: root).value
        #expect(!FileManager.default.fileExists(atPath: root.appending(path: "lark-outbox-v2").path))
    }

    @Test func acceptedIdlessFileCanBeRemovedWithoutRetryOrNetworkWrite() async throws {
        let root = try folder()
        defer { try? FileManager.default.removeItem(at: root) }
        let store = LarkOutboxStore(identity: identity(), feed: "123", base: root)
        let queue = LarkChatOutbox(store: store)
        try await queue.prepare()
        let item = LarkOutgoing(text: "", state: .sent, attachment: try await attachment(in: root))
        try await queue.enqueue([item])
        #expect(queue.items.first?.canRetry == false)
        let file = try #require(queue.items.first?.attachment?.file)
        try await queue.discard(item.id)
        #expect(try await store.load()?.items.isEmpty == true)
        #expect(!FileManager.default.fileExists(atPath: file.path))
    }

    @Test func legacyImportRequiresExplicitActionAndRetainsBytesAfterSourceRemoval() async throws {
        let root = try folder()
        defer { try? FileManager.default.removeItem(at: root) }
        let config = ServerConfig(url: URL(string: "https://example.invalid")!, token: "old-credential")
        let legacy = LarkOutboxStore(identity: identity(), feed: "123", base: root, legacyConfig: config)
        _ = try await legacy.save(.init(draft: .init(text: "old draft"), attachments: [try await attachment(in: root)]))
        let queue = LarkChatOutbox(store: LarkOutboxStore(identity: identity(), feed: "123", base: root))
        try await queue.prepare()
        #expect(queue.snapshot.isEmpty)
        let saved = try #require(try await legacy.load())
        try await queue.importLegacy(saved)
        try await legacy.removeImportedLegacy()
        let restored = try #require(queue.snapshot.attachments.first)
        #expect(try String(contentsOf: restored.file, encoding: .utf8) == "draft file")
        #expect(queue.snapshot.draft.text == "old draft" && queue.items.isEmpty)
        await #expect(throws: LarkOutboxStore.Failure.notReady) { try await queue.importLegacy(saved) }
    }

    @Test func lateIdentityResponseCannotRecreateForgottenAccountBinding() async throws {
        let root = try folder()
        defer { try? FileManager.default.removeItem(at: root) }
        let accounts = LarkOutboxAccounts()
        let revision = await accounts.revision
        try await accounts.remove(groups: [""], base: root)
        await #expect(throws: LarkOutboxIdentity.Failure.removed) {
            try await accounts.remember("old", group: "", base: root, expectedRevision: revision)
        }
        #expect(await accounts.cached(group: "", base: root) == nil)
    }

    /// A named manager's chat may be signed in as another Lark user: the user it last verified never becomes the one the
    /// default's chat opens its draft under. The default's account stays in the file it was always kept in.
    @Test func aNamedManagersAccountIsKeptApartFromTheDefaults() async throws {
        let root = try folder()
        defer { try? FileManager.default.removeItem(at: root) }
        let accounts = LarkOutboxAccounts()
        let group = LarkOutboxIdentity.groupDirectory("", base: root)
        try FileManager.default.createDirectory(at: group, withIntermediateDirectories: true)
        try JSON.encoder.encode("home-user").write(to: group.appending(path: "account.json")) // kept before managers
        #expect(await accounts.cached(group: "", base: root) == "home-user", "the default's is read where it always was")

        try await accounts.remember("work-user", group: "", manager: "m-2", base: root)
        #expect(await accounts.cached(group: "", base: root) == "home-user", "a named manager's chat doesn't replace it")
        #expect(await accounts.cached(group: "", manager: "m-2", base: root) == "work-user")
        #expect(await accounts.cached(group: "", manager: "m-3", base: root) == nil)

        try await accounts.remember("home-user-2", group: "", base: root)
        let kept = try JSON.decoder.decode(String.self, from: Data(contentsOf: group.appending(path: "account.json")))
        #expect(kept == "home-user-2", "the default's still writes its own file")
        try await accounts.remove(groups: [""], base: root)
        #expect(await accounts.cached(group: "", manager: "m-2", base: root) == nil, "forgotten with its group")
    }

    @Test func queuedSendUsesCurrentRouteAndCredentialWithinOriginalGroup() async throws {
        let root = try folder()
        defer { try? FileManager.default.removeItem(at: root) }
        let old = hub(), next = hub(), path = "/api/v1/lark/conversations/123/messages"
        next.on("POST", path, json: #"{"message_id":"new-route-receipt"}"#)
        let queue = LarkChatOutbox.shared(identity: identity(), feed: "123", base: root)
        try await queue.prepare()
        let item = LarkOutgoing(text: "route changed")
        try await queue.enqueue([item])
        var current = old.client
        queue.deliver(item.id, client: { current }, feed: "123") {}
        current = next.client
        current.config = ServerConfig(url: URL(string: "https://new-route.invalid")!, token: "rotated-device-credential")
        for _ in 0..<200 where queue.items.first?.state == .sending { try await Task.sleep(for: .milliseconds(10)) }
        #expect(queue.items.first?.state == .sent && queue.items.first?.messageID == "new-route-receipt")
        #expect(old.sent("POST", path).isEmpty && next.sent("POST", path).count == 1)
        await LarkChatOutbox.forget(base: root).value
    }

    private func fileAttachment(in root: URL, name: String, contents: String) async throws -> LarkAttachment {
        let file = root.appending(path: name)
        try Data(contents.utf8).write(to: file)
        return try await .stageFile(file)
    }

    private func photoAttachment() async throws -> LarkAttachment {
        let gif = Data(base64Encoded: "R0lGODlhAQABAIAAAAAAAP///ywAAAAAAQABAAACAUwAOw==")!
        return try await .stagePhoto(gif)
    }

    @Test func threadImageEnqueuePreservesParentDraftAndAttachmentsAcrossRestart() async throws {
        let root = try folder()
        defer { try? FileManager.default.removeItem(at: root) }
        let store = LarkOutboxStore(identity: identity(), feed: "123", base: root)
        let queue = LarkChatOutbox(store: store)
        try await queue.prepare()

        let parentFile = try await fileAttachment(in: root, name: "parent-draft.txt", contents: "parent bytes")
        let parentQuote = LarkReplyTo(id: "m-parent", senderName: "Sender", text: "Parent question")
        let parentMention = LarkMention(userID: "user-1", name: "Alex")
        let parentDraft = LarkDraft(text: "@Alex unsent parent text", replyTo: parentQuote, mentions: [parentMention])
        try await queue.saveDraft(parentDraft, attachments: [parentFile])

        let threadPhoto = try await photoAttachment()
        let threadQuote = LarkReplyTo(id: "root-1", senderName: "Host", text: "Topic root")
        let threadItem = LarkOutgoing(text: "", replyTo: threadQuote, thread: true, threadRoot: "root-1", attachment: threadPhoto)
        try await queue.enqueue([threadItem])

        #expect(queue.snapshot.draft == parentDraft)
        #expect(queue.composer.draft == parentDraft)
        #expect(queue.snapshot.attachments.map(\.id) == [parentFile.id])
        #expect(queue.composer.attachments.map(\.id) == [parentFile.id])
        #expect(queue.items.map(\.id) == [threadItem.id])
        #expect(queue.items.first?.thread == true && queue.items.first?.threadRoot == "root-1")

        let restarted = LarkChatOutbox(store: LarkOutboxStore(identity: identity(), feed: "123", base: root))
        try await restarted.prepare()
        #expect(restarted.snapshot.draft == parentDraft)
        let restoredParentFile = try #require(restarted.snapshot.attachments.first)
        #expect(restoredParentFile.id == parentFile.id)
        #expect(try String(contentsOf: restoredParentFile.file, encoding: .utf8) == "parent bytes")
        let restoredThreadItem = try #require(restarted.items.first)
        #expect(restoredThreadItem.id == threadItem.id && restoredThreadItem.thread && restoredThreadItem.threadRoot == "root-1")
        let restoredThreadPhoto = try #require(restoredThreadItem.attachment)
        #expect(FileManager.default.fileExists(atPath: restoredThreadPhoto.file.path))
    }

    @Test func threadFileEnqueuePreservesUnflushedDebouncedParentDraftAcrossRestart() async throws {
        let root = try folder()
        defer { try? FileManager.default.removeItem(at: root) }
        let store = LarkOutboxStore(identity: identity(), feed: "123", base: root)
        let queue = LarkChatOutbox(store: store)
        try await queue.prepare()

        let parentFile = try await fileAttachment(in: root, name: "debounced-parent.txt", contents: "pending draft bytes")
        let parentDraft = LarkDraft(text: "Typing in main chat before opening thread")
        queue.scheduleDraft(parentDraft, attachments: [parentFile])
        #expect(try await store.load()?.draft.isEmpty == true)

        let threadFile = try await fileAttachment(in: root, name: "thread-doc.txt", contents: "thread doc bytes")
        let threadQuote = LarkReplyTo(id: "root-2", senderName: "Host", text: "Topic two")
        let threadItem = LarkOutgoing(text: "", replyTo: threadQuote, thread: true, threadRoot: "root-2", attachment: threadFile)
        try await queue.enqueue([threadItem])

        #expect(queue.composer.draft == parentDraft)
        #expect(queue.composer.attachments.map(\.id) == [parentFile.id])
        #expect(queue.snapshot.draft == parentDraft)
        #expect(queue.snapshot.attachments.map(\.id) == [parentFile.id])
        #expect(queue.items.map(\.id) == [threadItem.id])

        let restarted = LarkChatOutbox(store: LarkOutboxStore(identity: identity(), feed: "123", base: root))
        try await restarted.prepare()
        #expect(restarted.snapshot.draft == parentDraft)
        let restoredParent = try #require(restarted.snapshot.attachments.first)
        #expect(try String(contentsOf: restoredParent.file, encoding: .utf8) == "pending draft bytes")
        let restoredThread = try #require(restarted.items.first?.attachment)
        #expect(try String(contentsOf: restoredThread.file, encoding: .utf8) == "thread doc bytes")
    }

    @Test func threadTextRootScopedAndEmptyEnqueuesPreserveParentDraft() async throws {
        let root = try folder()
        defer { try? FileManager.default.removeItem(at: root) }
        let store = LarkOutboxStore(identity: identity(), feed: "123", base: root)
        let queue = LarkChatOutbox(store: store)
        try await queue.prepare()

        let parentFile = try await fileAttachment(in: root, name: "keep-parent.txt", contents: "keep me")
        let parentDraft = LarkDraft(text: "Keep parent draft")
        try await queue.saveDraft(parentDraft, attachments: [parentFile])

        let threadText = LarkOutgoing(text: "Thread text reply", replyTo: LarkReplyTo(id: "root-3", senderName: "Host", text: "Root"), thread: true)
        try await queue.enqueue([threadText])
        #expect(queue.snapshot.draft == parentDraft)
        #expect(queue.snapshot.attachments.map(\.id) == [parentFile.id])

        let rootOnlyFile = try await fileAttachment(in: root, name: "root-only.txt", contents: "root only")
        let rootOnlyItem = LarkOutgoing(text: "", thread: false, threadRoot: "root-3", attachment: rootOnlyFile)
        try await queue.enqueue([rootOnlyItem])
        #expect(queue.snapshot.draft == parentDraft)
        #expect(queue.snapshot.attachments.map(\.id) == [parentFile.id])

        try await queue.enqueue([])
        #expect(queue.snapshot.draft == parentDraft)
        #expect(queue.snapshot.attachments.map(\.id) == [parentFile.id])
        #expect(queue.items.map(\.id) == [threadText.id, rootOnlyItem.id])
    }

    @Test func mainChatSendClearsParentDraftWhileKeepingQueuedThreadAttachments() async throws {
        let root = try folder()
        defer { try? FileManager.default.removeItem(at: root) }
        let store = LarkOutboxStore(identity: identity(), feed: "123", base: root)
        let queue = LarkChatOutbox(store: store)
        try await queue.prepare()

        let parentFile = try await fileAttachment(in: root, name: "main-photo.txt", contents: "main attachment")
        let mainQuote = LarkReplyTo(id: "m-quote", senderName: "Peer", text: "Quote in main")
        try await queue.saveDraft(LarkDraft(text: "Main reply", replyTo: mainQuote), attachments: [parentFile])

        let threadFile = try await fileAttachment(in: root, name: "thread-keep.txt", contents: "thread attachment")
        let threadItem = LarkOutgoing(text: "", replyTo: LarkReplyTo(id: "root-4", senderName: "Host", text: "Root"), thread: true, threadRoot: "root-4", attachment: threadFile)
        try await queue.enqueue([threadItem])
        #expect(queue.snapshot.draft.text == "Main reply")

        queue.scheduleDraft(LarkDraft(text: "Main reply edited", replyTo: mainQuote), attachments: [parentFile])
        let mainText = LarkOutgoing(text: "Main reply edited", replyTo: mainQuote)
        let mainAttach = LarkOutgoing(text: "", replyTo: mainQuote, attachment: parentFile)
        try await queue.enqueue([mainText, mainAttach])
        await queue.flushDraft()

        #expect(queue.snapshot.draft.isEmpty)
        #expect(queue.snapshot.attachments.isEmpty)
        #expect(queue.composer.draft.isEmpty && queue.composer.attachments.isEmpty)
        #expect(queue.items.map(\.id) == [threadItem.id, mainText.id, mainAttach.id])

        let restarted = LarkChatOutbox(store: LarkOutboxStore(identity: identity(), feed: "123", base: root))
        try await restarted.prepare()
        #expect(restarted.snapshot.draft.isEmpty && restarted.snapshot.attachments.isEmpty)
        #expect(restarted.items.map(\.id) == [threadItem.id, mainText.id, mainAttach.id])
    }

    @Test func multipleThreadsRetryAndSettleDoNotPolluteParentDraftOrOtherThreads() async throws {
        let root = try folder()
        defer { try? FileManager.default.removeItem(at: root) }
        let store = LarkOutboxStore(identity: identity(), feed: "123", base: root)
        let queue = LarkChatOutbox(store: store)
        try await queue.prepare()

        let parentFile = try await fileAttachment(in: root, name: "parent-safe.txt", contents: "parent intact")
        let parentDraft = LarkDraft(text: "Main chat draft stays safe")
        try await queue.saveDraft(parentDraft, attachments: [parentFile])

        let fileA = try await fileAttachment(in: root, name: "thread-a.txt", contents: "alpha")
        let itemA = LarkOutgoing(text: "", state: .failed("offline"),
                                 replyTo: LarkReplyTo(id: "root-a", senderName: "Host", text: "Topic A"),
                                 thread: true, threadRoot: "root-a", attachment: fileA)
        try await queue.enqueue([itemA])

        let photoB = try await photoAttachment()
        let itemB = LarkOutgoing(text: "", replyTo: LarkReplyTo(id: "root-b", senderName: "Host", text: "Topic B"),
                                 thread: true, threadRoot: "root-b", attachment: photoB)
        try await queue.enqueue([itemB])

        let hub = hub(), path = "/api/v1/lark/conversations/123/files"
        hub.on("POST", path, json: #"{"message_id":"thread-a-sent"}"#)
        try await queue.retry(itemA.id)
        queue.deliver(itemA.id, using: hub.client, feed: "123") {}
        for _ in 0..<200 where queue.items.first(where: { $0.id == itemA.id })?.state == .sending {
            try await Task.sleep(for: .milliseconds(10))
        }
        #expect(queue.items.first(where: { $0.id == itemA.id })?.state == .sent)
        let echoA = LarkMessage(id: "thread-a-sent", position: "10", senderName: "Me", isMine: true,
                                type: "FILE", text: "", recalled: false, replyCount: 0,
                                clientID: itemA.clientID, localState: "synced")
        try await queue.settle([echoA])

        #expect(queue.items.map(\.id) == [itemB.id])
        #expect(queue.snapshot.draft == parentDraft)
        let retainedParent = try #require(queue.snapshot.attachments.first)
        #expect(retainedParent.id == parentFile.id)
        #expect(try String(contentsOf: retainedParent.file, encoding: .utf8) == "parent intact")

        var threadStore: [String: LarkDraft] = [:]
        let threadDrafts = LarkDrafts(load: { threadStore }, store: { threadStore = $0 }, delay: .seconds(60))
        threadDrafts.set(LarkDraft(text: "Draft in topic A"), for: .thread("root-a"))
        threadDrafts.set(LarkDraft(text: "Draft in topic B"), for: .thread("root-b"))
        threadDrafts.set(LarkDraft(), for: .thread("root-a"))
        threadDrafts.flush()
        #expect(threadDrafts[.thread("root-a")].isEmpty)
        #expect(threadDrafts[.thread("root-b")].text == "Draft in topic B")

        let restarted = LarkChatOutbox(store: LarkOutboxStore(identity: identity(), feed: "123", base: root))
        try await restarted.prepare()
        #expect(restarted.snapshot.draft == parentDraft)
        let restartedParent = try #require(restarted.snapshot.attachments.first)
        #expect(try String(contentsOf: restartedParent.file, encoding: .utf8) == "parent intact")
        #expect(restarted.items.map(\.id) == [itemB.id])
        #expect(restarted.items.first?.threadRoot == "root-b")
    }

    @Test func explicitClearsDraftOverrideWhitespaceRootAndFailureBoundaries() async throws {
        let root = try folder()
        defer { try? FileManager.default.removeItem(at: root) }
        let store = LarkOutboxStore(identity: identity(), feed: "123", base: root)
        let queue = LarkChatOutbox(store: store)
        try await queue.prepare()

        // Explicit clearsDraft: false keeps parent draft even for non-thread items.
        try await queue.saveDraft(LarkDraft(text: "Keep via override"), attachments: [])
        let mainItem = LarkOutgoing(text: "Independent send")
        try await queue.enqueue([mainItem], clearsDraft: false)
        #expect(queue.snapshot.draft.text == "Keep via override")

        // Explicit clearsDraft: true clears parent draft even for thread items.
        let threadItem = LarkOutgoing(text: "Thread forced clear", thread: true, threadRoot: "root-override")
        try await queue.enqueue([threadItem], clearsDraft: true)
        #expect(queue.snapshot.draft.isEmpty)

        // Whitespace-only threadRoot with thread == false is treated as main-chat scoped.
        try await queue.saveDraft(LarkDraft(text: "Should clear on whitespace root"), attachments: [])
        let whitespaceRootItem = LarkOutgoing(text: "Main item", thread: false, threadRoot: "   ")
        try await queue.enqueue([whitespaceRootItem])
        #expect(queue.snapshot.draft.isEmpty)

        // Disk failure during thread enqueue preserves pending debounced parent draft in memory.
        queue.scheduleDraft(LarkDraft(text: "Unsaved pending text"), attachments: [])
        let dir = await store.directory
        let backup = dir.deletingLastPathComponent().appending(path: "backup-thread-fail")
        try FileManager.default.moveItem(at: dir, to: backup)
        try Data().write(to: dir)
        let failingThread = LarkOutgoing(text: "Thread while disk fails", thread: true, threadRoot: "root-fail")
        await #expect(throws: (any Error).self) { try await queue.enqueue([failingThread], clearsDraft: false) }
        #expect(queue.composer.draft.text == "Unsaved pending text")
        try FileManager.default.removeItem(at: dir)
        try FileManager.default.moveItem(at: backup, to: dir)

        // Unprepared queue rejects thread enqueue without mutating storageProblem.
        let unprepared = LarkChatOutbox(store: LarkOutboxStore(identity: identity(), feed: "999", base: root))
        unprepared.scheduleDraft(LarkDraft(text: "Not ready yet"), attachments: [])
        await #expect(throws: LarkOutboxStore.Failure.notReady) {
            try await unprepared.enqueue([LarkOutgoing(text: "Blocked", thread: true, threadRoot: "root-nr")], clearsDraft: false)
        }
        #expect(unprepared.composer.draft.text == "Not ready yet")
        #expect(unprepared.storageProblem == nil)
    }

    @Test func threadEnqueueDoesNotHideFailedPendingDraftFlushOrDropParentDraft() async throws {
        let root = try folder()
        defer { try? FileManager.default.removeItem(at: root) }
        let store = LarkOutboxStore(identity: identity(), feed: "123", base: root)
        let queue = LarkChatOutbox(store: store)
        try await queue.prepare()

        let parentFile = try await fileAttachment(in: root, name: "unsaved-parent.txt", contents: "unsaved parent bytes")
        let parentQuote = LarkReplyTo(id: "m-parent-fail", senderName: "Sender", text: "Parent quote")
        let parentMention = LarkMention(userID: "user-9", name: "Pat")
        let parentDraft = LarkDraft(text: "@Pat latest unsaved parent text", replyTo: parentQuote, mentions: [parentMention])
        queue.scheduleDraft(parentDraft, attachments: [parentFile])

        // Make saving the pending parent draft fail while saving a standalone thread item would succeed.
        let parentFileBackup = root.appending(path: "missing-parent-staged.tmp")
        try FileManager.default.moveItem(at: parentFile.file, to: parentFileBackup)

        let threadFile = try await fileAttachment(in: root, name: "thread-valid.txt", contents: "thread bytes")
        let threadItem = LarkOutgoing(text: "", replyTo: LarkReplyTo(id: "root-fail-flush", senderName: "Host", text: "Topic"),
                                      thread: true, threadRoot: "root-fail-flush", attachment: threadFile)

        await #expect(throws: (any Error).self) {
            try await queue.enqueue([threadItem], clearsDraft: false)
        }
        #expect(queue.storageProblem != nil)
        #expect(queue.items.isEmpty)
        #expect(queue.composer.draft == parentDraft)
        #expect(queue.composer.attachments.map(\.id) == [parentFile.id])

        // Once the pending parent draft file is readable again, retrying thread enqueue commits both atomically.
        try FileManager.default.moveItem(at: parentFileBackup, to: parentFile.file)
        try await queue.enqueue([threadItem], clearsDraft: false)

        #expect(queue.storageProblem == nil)
        #expect(queue.snapshot.draft == parentDraft)
        #expect(queue.snapshot.attachments.map(\.id) == [parentFile.id])
        #expect(queue.items.map(\.id) == [threadItem.id])

        let restarted = LarkChatOutbox(store: LarkOutboxStore(identity: identity(), feed: "123", base: root))
        try await restarted.prepare()
        #expect(restarted.snapshot.draft == parentDraft)
        let restoredParent = try #require(restarted.snapshot.attachments.first)
        #expect(restoredParent.id == parentFile.id)
        #expect(try String(contentsOf: restoredParent.file, encoding: .utf8) == "unsaved parent bytes")
        #expect(restarted.items.map(\.id) == [threadItem.id])
    }

    private actor PersistenceGate {
        private let failCalls: Set<Int>
        private let pauseCalls: Set<Int>
        private(set) var startedCalls = 0
        private(set) var failedCalls = 0
        private(set) var succeededCalls = 0
        private var pausedCalls: Set<Int> = []
        private var releasedCalls: Set<Int> = []
        private var completedCalls: Set<Int> = []
        private var pauseContinuations: [Int: CheckedContinuation<Void, Never>] = [:]

        init(failCalls: Set<Int> = [], pauseCalls: Set<Int> = []) {
            self.failCalls = failCalls
            self.pauseCalls = pauseCalls
        }

        func persist(_ target: LarkOutboxStore, _ candidate: LarkOutboxSnapshot) async throws -> LarkOutboxSnapshot {
            startedCalls += 1
            let call = startedCalls
            if pauseCalls.contains(call) {
                pausedCalls.insert(call)
                if !releasedCalls.contains(call) {
                    await withCheckedContinuation { continuation in
                        pauseContinuations[call] = continuation
                    }
                }
            }
            defer {
                completedCalls.insert(call)
            }
            if failCalls.contains(call) {
                failedCalls += 1
                throw CocoaError(.fileWriteOutOfSpace)
            }
            let saved = try await target.save(candidate)
            succeededCalls += 1
            return saved
        }

        func waitUntilPaused(call: Int, timeout: Duration = .seconds(5)) async -> Bool {
            if pausedCalls.contains(call) { return true }
            let deadline = ContinuousClock.now + timeout
            while !pausedCalls.contains(call) {
                if ContinuousClock.now >= deadline { return false }
                try? await Task.sleep(for: .milliseconds(10))
            }
            return true
        }

        func release(call: Int) {
            releasedCalls.insert(call)
            pauseContinuations.removeValue(forKey: call)?.resume()
        }

        func waitUntilCompleted(call: Int, timeout: Duration = .seconds(5)) async -> Bool {
            if completedCalls.contains(call) { return true }
            let deadline = ContinuousClock.now + timeout
            while !completedCalls.contains(call) {
                if ContinuousClock.now >= deadline { return false }
                try? await Task.sleep(for: .milliseconds(10))
            }
            return true
        }
    }

    @Test func failedFirstPendingDraftSaveThenSuccessfulThreadEnqueuePersistsParentDraftAtomically() async throws {
        let root = try folder()
        defer { try? FileManager.default.removeItem(at: root) }
        let store = LarkOutboxStore(identity: identity(), feed: "123", base: root)
        let gate = PersistenceGate(failCalls: [1])
        let queue = LarkChatOutbox(store: store, draftDelay: .seconds(60)) { target, candidate in
            try await gate.persist(target, candidate)
        }
        try await queue.prepare()

        let parentFile = try await fileAttachment(in: root, name: "transient-parent.txt", contents: "durable parent bytes")
        let parentQuote = LarkReplyTo(id: "m-quote-1", senderName: "Sender", text: "Original message")
        let parentDraft = LarkDraft(text: "Latest parent text after transient failure", replyTo: parentQuote)
        queue.scheduleDraft(parentDraft, attachments: [parentFile])

        // 1st persistence attempt (flushDraft) fails transiently; draft stays in memory with visible error.
        await queue.flushDraft()
        #expect(await gate.startedCalls == 1)
        #expect(queue.storageProblem != nil)
        #expect(queue.composer.draft == parentDraft)
        #expect(queue.composer.attachments.map(\.id) == [parentFile.id])

        // 2nd persistence attempt (thread enqueue) succeeds and commits BOTH the pending parent draft and thread item in one transaction.
        let threadFile = try await fileAttachment(in: root, name: "thread-after-fail.txt", contents: "thread payload")
        let threadItem = LarkOutgoing(text: "", replyTo: LarkReplyTo(id: "root-t1", senderName: "Host", text: "Topic"),
                                      thread: true, threadRoot: "root-t1", attachment: threadFile)
        try await queue.enqueue([threadItem], clearsDraft: false)

        #expect(await gate.startedCalls == 2)
        #expect(queue.storageProblem == nil)
        #expect(queue.snapshot.draft == parentDraft)
        #expect(queue.snapshot.attachments.map(\.id) == [parentFile.id])
        #expect(queue.items.map(\.id) == [threadItem.id])

        let restarted = LarkChatOutbox(store: LarkOutboxStore(identity: identity(), feed: "123", base: root))
        try await restarted.prepare()
        #expect(restarted.snapshot.draft == parentDraft)
        let restoredParent = try #require(restarted.snapshot.attachments.first)
        #expect(restoredParent.id == parentFile.id)
        #expect(try String(contentsOf: restoredParent.file, encoding: .utf8) == "durable parent bytes")
        let restoredThread = try #require(restarted.items.first?.attachment)
        #expect(try String(contentsOf: restoredThread.file, encoding: .utf8) == "thread payload")
    }

    @Test func failedThreadEnqueueWithPendingDraftReportsFailureAndSchedulesRetry() async throws {
        let root = try folder()
        defer { try? FileManager.default.removeItem(at: root) }
        let store = LarkOutboxStore(identity: identity(), feed: "123", base: root)
        let gate = PersistenceGate(failCalls: [1], pauseCalls: [2])
        let queue = LarkChatOutbox(store: store, draftDelay: .milliseconds(50)) { target, candidate in
            try await gate.persist(target, candidate)
        }
        try await queue.prepare()

        let parentFile = try await fileAttachment(in: root, name: "retry-parent.txt", contents: "retry parent bytes")
        let parentDraft = LarkDraft(text: "Parent draft awaiting retry")
        queue.scheduleDraft(parentDraft, attachments: [parentFile])

        // Single atomic save inside enqueue fails -> throws, keeps storageProblem visible, and arms retry.
        // Call #2 (the debounced retry) is paused at the gate so failure-state assertions never race the timer.
        let threadItem = LarkOutgoing(text: "Thread text", thread: true, threadRoot: "root-retry")
        await #expect(throws: (any Error).self) {
            try await queue.enqueue([threadItem], clearsDraft: false)
        }
        #expect(await gate.failedCalls == 1)
        #expect(await gate.succeededCalls == 0)
        #expect(queue.storageProblem != nil)
        #expect(queue.items.isEmpty)
        #expect(queue.snapshot.draft.isEmpty)
        #expect(queue.composer.draft == parentDraft)
        #expect(queue.composer.attachments.map(\.id) == [parentFile.id])

        // Verify the scheduled retry timer fires automatically, then release it to persist the pending draft.
        let retryStarted = await gate.waitUntilPaused(call: 2, timeout: .seconds(5))
        try #require(retryStarted)
        await gate.release(call: 2)
        try #require(await gate.waitUntilCompleted(call: 2, timeout: .seconds(5)))
        for _ in 0..<100 where queue.snapshot.draft != parentDraft || queue.storageProblem != nil {
            try await Task.sleep(for: .milliseconds(10))
        }
        #expect(await gate.succeededCalls == 1)
        #expect(queue.storageProblem == nil)
        #expect(queue.snapshot.draft == parentDraft)
        #expect(queue.snapshot.attachments.map(\.id) == [parentFile.id])

        let restarted = LarkChatOutbox(store: LarkOutboxStore(identity: identity(), feed: "123", base: root))
        try await restarted.prepare()
        #expect(restarted.snapshot.draft == parentDraft)
        let restoredParent = try #require(restarted.snapshot.attachments.first)
        #expect(try String(contentsOf: restoredParent.file, encoding: .utf8) == "retry parent bytes")
    }

    @Test func consecutiveDraftAndThreadEnqueueFailuresPreserveDraftAndRescheduleRetry() async throws {
        let root = try folder()
        defer { try? FileManager.default.removeItem(at: root) }
        let store = LarkOutboxStore(identity: identity(), feed: "123", base: root)
        let gate = PersistenceGate(failCalls: [1, 2], pauseCalls: [3])
        let queue = LarkChatOutbox(store: store, draftDelay: .milliseconds(50)) { target, candidate in
            try await gate.persist(target, candidate)
        }
        try await queue.prepare()

        let parentFile = try await fileAttachment(in: root, name: "double-fail-parent.txt", contents: "still intact")
        let parentDraft = LarkDraft(text: "Survives two consecutive disk failures")
        queue.scheduleDraft(parentDraft, attachments: [parentFile])

        // Failure #1: flushDraft fails and cancels the initial debounce timer without auto-spinning.
        await queue.flushDraft()
        #expect(await gate.failedCalls == 1)
        #expect(await gate.succeededCalls == 0)
        #expect(queue.storageProblem != nil)

        // Failure #2: thread enqueue also fails -> preserves draft & attachment, keeps error visible, and arms retry.
        // Call #3 (the rescheduled retry) is paused at the gate so failure-state assertions never race the timer.
        await #expect(throws: (any Error).self) {
            try await queue.enqueue([LarkOutgoing(text: "Thread blocked", thread: true, threadRoot: "root-2")], clearsDraft: false)
        }
        #expect(await gate.failedCalls == 2)
        #expect(await gate.succeededCalls == 0)
        #expect(queue.storageProblem != nil)
        #expect(queue.items.isEmpty)
        #expect(queue.snapshot.draft.isEmpty)
        #expect(queue.composer.draft == parentDraft)
        #expect(queue.composer.attachments.map(\.id) == [parentFile.id])

        // Recovery #3: verify the rescheduled retry timer fires automatically, then release it to commit cleanly.
        let retryStarted = await gate.waitUntilPaused(call: 3, timeout: .seconds(5))
        try #require(retryStarted)
        await gate.release(call: 3)
        try #require(await gate.waitUntilCompleted(call: 3, timeout: .seconds(5)))
        for _ in 0..<100 where queue.snapshot.draft != parentDraft || queue.storageProblem != nil {
            try await Task.sleep(for: .milliseconds(10))
        }
        #expect(await gate.startedCalls == 3)
        #expect(await gate.succeededCalls == 1)
        #expect(queue.storageProblem == nil)

        let restarted = LarkChatOutbox(store: LarkOutboxStore(identity: identity(), feed: "123", base: root))
        try await restarted.prepare()
        #expect(restarted.snapshot.draft == parentDraft)
        let restoredParent = try #require(restarted.snapshot.attachments.first)
        #expect(try String(contentsOf: restoredParent.file, encoding: .utf8) == "still intact")
    }

    @Test func concurrentDraftEditDuringSuspendedThreadEnqueueWriteIsPreserved() async throws {
        let root = try folder()
        defer { try? FileManager.default.removeItem(at: root) }
        let store = LarkOutboxStore(identity: identity(), feed: "123", base: root)
        let gate = PersistenceGate(pauseCalls: [1])
        let queue = LarkChatOutbox(store: store, draftDelay: .seconds(60)) { target, candidate in
            try await gate.persist(target, candidate)
        }
        try await queue.prepare()

        let fileV1 = try await fileAttachment(in: root, name: "parent-v1.txt", contents: "v1 bytes")
        let draftV1 = LarkDraft(text: "Parent v1 before concurrent edit")
        queue.scheduleDraft(draftV1, attachments: [fileV1])

        let threadFile = try await fileAttachment(in: root, name: "thread-batch.txt", contents: "thread batch bytes")
        let threadItem = LarkOutgoing(text: "", replyTo: LarkReplyTo(id: "root-ce", senderName: "Host", text: "Topic"),
                                      thread: true, threadRoot: "root-ce", attachment: threadFile)

        let enqueueTask = Task {
            try await queue.enqueue([threadItem], clearsDraft: false)
        }
        try #require(await gate.waitUntilPaused(call: 1, timeout: .seconds(5)))

        // While the merged enqueue write is suspended, the user edits the parent draft and attachment.
        let fileV2 = try await fileAttachment(in: root, name: "parent-v2.txt", contents: "v2 bytes")
        let draftV2 = LarkDraft(text: "Parent v2 edited during enqueue",
                                replyTo: LarkReplyTo(id: "m-v2", senderName: "Sender", text: "Updated quote"))
        queue.scheduleDraft(draftV2, attachments: [fileV2])

        await gate.release(call: 1)
        try await enqueueTask.value

        // Completing the older write must not clear the newer pending draft from memory or composer.
        #expect(await gate.succeededCalls == 1)
        #expect(queue.snapshot.draft == draftV1)
        #expect(queue.items.map(\.id) == [threadItem.id])
        #expect(queue.composer.draft == draftV2)
        #expect(queue.composer.attachments.map(\.id) == [fileV2.id])

        // Flushing again persists the newer parent draft alongside the already-enqueued thread batch.
        await queue.flushDraft()
        #expect(await gate.succeededCalls == 2)
        #expect(queue.storageProblem == nil)
        #expect(queue.snapshot.draft == draftV2)
        #expect(queue.snapshot.attachments.map(\.id) == [fileV2.id])
        #expect(queue.items.map(\.id) == [threadItem.id])

        let restarted = LarkChatOutbox(store: LarkOutboxStore(identity: identity(), feed: "123", base: root))
        try await restarted.prepare()
        #expect(restarted.snapshot.draft == draftV2)
        let restoredParent = try #require(restarted.snapshot.attachments.first)
        #expect(restoredParent.id == fileV2.id)
        #expect(try String(contentsOf: restoredParent.file, encoding: .utf8) == "v2 bytes")
        #expect(restarted.items.map(\.id) == [threadItem.id])
        let restoredThread = try #require(restarted.items.first?.attachment)
        #expect(try String(contentsOf: restoredThread.file, encoding: .utf8) == "thread batch bytes")
    }

    @Test func concurrentDraftEditDuringSuspendedFlushDraftWriteIsPreserved() async throws {
        let root = try folder()
        defer { try? FileManager.default.removeItem(at: root) }
        let store = LarkOutboxStore(identity: identity(), feed: "123", base: root)
        let gate = PersistenceGate(pauseCalls: [2])
        let queue = LarkChatOutbox(store: store, draftDelay: .seconds(60)) { target, candidate in
            try await gate.persist(target, candidate)
        }
        try await queue.prepare()

        // Seed an already-enqueued thread batch (call #1).
        let threadFile = try await fileAttachment(in: root, name: "thread-seeded.txt", contents: "seeded thread bytes")
        let threadItem = LarkOutgoing(text: "", replyTo: LarkReplyTo(id: "root-cf", senderName: "Host", text: "Topic"),
                                      thread: true, threadRoot: "root-cf", attachment: threadFile)
        try await queue.enqueue([threadItem], clearsDraft: false)
        #expect(await gate.succeededCalls == 1)

        let fileV1 = try await fileAttachment(in: root, name: "flush-v1.txt", contents: "flush v1 bytes")
        let draftV1 = LarkDraft(text: "Draft v1 flushing")
        queue.scheduleDraft(draftV1, attachments: [fileV1])

        let flushTask = Task {
            await queue.flushDraft()
        }
        try #require(await gate.waitUntilPaused(call: 2, timeout: .seconds(5)))

        // While flushDraft is suspended on disk I/O, the user edits the draft and attachment.
        let fileV2 = try await fileAttachment(in: root, name: "flush-v2.txt", contents: "flush v2 bytes")
        let draftV2 = LarkDraft(text: "Draft v2 edited during flush",
                                replyTo: LarkReplyTo(id: "m-f2", senderName: "Sender", text: "Flush quote"))
        queue.scheduleDraft(draftV2, attachments: [fileV2])

        await gate.release(call: 2)
        await flushTask.value

        // Completing the older flush must not clear the newer pending draft from memory or composer.
        #expect(await gate.succeededCalls == 2)
        #expect(queue.snapshot.draft == draftV1)
        #expect(queue.composer.draft == draftV2)
        #expect(queue.composer.attachments.map(\.id) == [fileV2.id])

        // Flushing again persists the latest draft while preserving the enqueued batch on disk.
        await queue.flushDraft()
        #expect(await gate.succeededCalls == 3)
        #expect(queue.storageProblem == nil)
        #expect(queue.snapshot.draft == draftV2)
        #expect(queue.snapshot.attachments.map(\.id) == [fileV2.id])
        #expect(queue.items.map(\.id) == [threadItem.id])

        let restarted = LarkChatOutbox(store: LarkOutboxStore(identity: identity(), feed: "123", base: root))
        try await restarted.prepare()
        #expect(restarted.snapshot.draft == draftV2)
        let restoredParent = try #require(restarted.snapshot.attachments.first)
        #expect(restoredParent.id == fileV2.id)
        #expect(try String(contentsOf: restoredParent.file, encoding: .utf8) == "flush v2 bytes")
        #expect(restarted.items.map(\.id) == [threadItem.id])
        let restoredThread = try #require(restarted.items.first?.attachment)
        #expect(try String(contentsOf: restoredThread.file, encoding: .utf8) == "seeded thread bytes")
    }

    @Test func failedFlushDraftPreservesPendingDraftWithoutSpinRetryingUntilNextTrigger() async throws {
        let root = try folder()
        defer { try? FileManager.default.removeItem(at: root) }
        let store = LarkOutboxStore(identity: identity(), feed: "123", base: root)
        let gate = PersistenceGate(failCalls: [1])
        let queue = LarkChatOutbox(store: store, draftDelay: .milliseconds(40)) { target, candidate in
            try await gate.persist(target, candidate)
        }
        try await queue.prepare()

        let parentFile = try await fileAttachment(in: root, name: "no-spin-parent.txt", contents: "no spin bytes")
        let parentDraft = LarkDraft(text: "Retained without unbounded retry")
        queue.scheduleDraft(parentDraft, attachments: [parentFile])

        // Failing flushDraft preserves pendingDraft and shows storageProblem without scheduling an automatic spin loop.
        await queue.flushDraft()
        #expect(await gate.startedCalls == 1)
        #expect(await gate.failedCalls == 1)
        #expect(queue.storageProblem != nil)
        #expect(queue.composer.draft == parentDraft)
        #expect(queue.composer.attachments.map(\.id) == [parentFile.id])

        // Waiting well past draftDelay confirms flushDraft did not arm an unbounded background retry timer.
        try await Task.sleep(for: .milliseconds(160))
        #expect(await gate.startedCalls == 1)
        #expect(queue.storageProblem != nil)
        #expect(queue.composer.draft == parentDraft)

        // The next explicit flush retries once, succeeds, clears storageProblem, and persists the draft to disk.
        await queue.flushDraft()
        #expect(await gate.startedCalls == 2)
        #expect(await gate.succeededCalls == 1)
        #expect(queue.storageProblem == nil)
        #expect(queue.snapshot.draft == parentDraft)

        let restarted = LarkChatOutbox(store: LarkOutboxStore(identity: identity(), feed: "123", base: root))
        try await restarted.prepare()
        #expect(restarted.snapshot.draft == parentDraft)
        let restoredParent = try #require(restarted.snapshot.attachments.first)
        #expect(try String(contentsOf: restoredParent.file, encoding: .utf8) == "no spin bytes")
    }

    @Test func mainChatEnqueueAfterFailedPendingDraftClearsDraftWithoutWritingItBack() async throws {
        let root = try folder()
        defer { try? FileManager.default.removeItem(at: root) }
        let store = LarkOutboxStore(identity: identity(), feed: "123", base: root)
        let gate = PersistenceGate(failCalls: [1])
        let queue = LarkChatOutbox(store: store, draftDelay: .milliseconds(40)) { target, candidate in
            try await gate.persist(target, candidate)
        }
        try await queue.prepare()

        let draftFile = try await fileAttachment(in: root, name: "main-send.txt", contents: "sent from main")
        queue.scheduleDraft(LarkDraft(text: "Main chat message"), attachments: [draftFile])
        await queue.flushDraft()
        #expect(queue.storageProblem != nil)
        #expect(queue.composer.draft.text == "Main chat message")

        // Sending from main chat clears pending draft and never writes it back to disk.
        let mainItem = LarkOutgoing(text: "Main chat message", attachment: draftFile)
        try await queue.enqueue([mainItem])
        await queue.flushDraft()
        try await Task.sleep(for: .milliseconds(80))

        #expect(queue.storageProblem == nil)
        #expect(queue.snapshot.draft.isEmpty && queue.snapshot.attachments.isEmpty)
        #expect(queue.composer.draft.isEmpty && queue.composer.attachments.isEmpty)
        #expect(queue.items.map(\.id) == [mainItem.id])

        let restarted = LarkChatOutbox(store: LarkOutboxStore(identity: identity(), feed: "123", base: root))
        try await restarted.prepare()
        #expect(restarted.snapshot.draft.isEmpty && restarted.snapshot.attachments.isEmpty)
        #expect(restarted.items.map(\.id) == [mainItem.id])
    }

    @Test func unrelatedOutboxChangeDoesNotClearStorageProblemWhilePendingDraftUnsaved() async throws {
        let root = try folder()
        defer { try? FileManager.default.removeItem(at: root) }
        let store = LarkOutboxStore(identity: identity(), feed: "123", base: root)
        let gate = PersistenceGate(failCalls: [2])
        let queue = LarkChatOutbox(store: store, draftDelay: .seconds(60)) { target, candidate in
            try await gate.persist(target, candidate)
        }
        try await queue.prepare()

        let existing = LarkOutgoing(text: "Existing item", state: .failed("offline"))
        try await queue.enqueue([existing])

        queue.scheduleDraft(LarkDraft(text: "Unsaved pending draft"), attachments: [])
        await queue.flushDraft()
        #expect(queue.storageProblem != nil)
        #expect(queue.composer.draft.text == "Unsaved pending draft")

        // Discarding an unrelated queue item succeeds on disk but must keep storageProblem visible while draft is unsaved.
        try await queue.discard(existing.id)
        #expect(queue.items.isEmpty)
        #expect(queue.storageProblem != nil)
        #expect(queue.composer.draft.text == "Unsaved pending draft")

        // Once the pending draft actually flushes, storageProblem clears and disk holds the draft.
        await queue.flushDraft()
        #expect(queue.storageProblem == nil)
        #expect(try await store.load()?.draft.text == "Unsaved pending draft")
    }
}
