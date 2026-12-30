package persona.feature.inbox

import persona.core.contracts.api.LarkMention
import persona.core.domain.inbox.InboxItem
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.Job
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import org.junit.Assert.*
import org.junit.Test
import org.junit.runner.RunWith
import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.core.app.ApplicationProvider
import persona.core.inbox.*

/** "AI draft" / "AI edit" and the confirmation an AI draft needs before it goes out in the user's name. */
@OptIn(ExperimentalCoroutinesApi::class)
@RunWith(AndroidJUnit4::class)
@org.robolectric.annotation.Config(sdk = [35])
class InboxDraftTest {
    private val res = ApplicationProvider.getApplicationContext<android.content.Context>().resources

    @Test fun instructionIsTheRequestThenTheDraftToRevise() {
        assertEquals("", draftInstruction("  ", ""))
        assertEquals("语气轻松一点", draftInstruction(" 语气轻松一点 ", ""))
        assertEquals("在这版上改：能赶上", draftInstruction("", "能赶上\n"))
        assertEquals("短一点\n在这版上改：能赶上，周五前给你。", draftInstruction("短一点", "能赶上，周五前给你。"))
    }

    @Test fun anAiDraftIsMarkedAndKeepsItsMarkWhileEdited() = runTest {
        val repository = FakeInboxRepository()
        val composer = ReplyComposer(repository, ReplyTarget.Inbox("item"), backgroundScope)
        runCurrent()
        composer.update("我自己写的")
        runCurrent()
        assertFalse(composer.state.value.draft.ai)
        val typed = composer.state.value.draft.clientId
        assertTrue(composer.replaceWithAi("AI 写的回复"))
        runCurrent()
        val ai = composer.state.value.draft
        assertTrue(ai.ai)
        assertEquals("AI 写的回复", ai.text)
        assertNotEquals(typed, ai.clientId)
        assertTrue(repository.draft!!.ai)
        composer.update("AI 写的回复，改了两个字")
        assertTrue(composer.state.value.draft.ai)
        // Clearing it all makes the reply the user's own again.
        composer.update("")
        assertFalse(composer.state.value.draft.ai)
        composer.update("重新写")
        assertFalse(composer.state.value.draft.ai)
    }

    @Test fun aSendOnItsWayKeepsItsTextAndId() = runTest {
        val repository = FakeInboxRepository()
        val composer = ReplyComposer(repository, ReplyTarget.Inbox("item"), backgroundScope)
        runCurrent()
        composer.replaceWithAi("第一版")
        runCurrent()
        composer.send() // the fake's first reply fails, so its result is unclear
        runCurrent()
        assertEquals(ReplyDelivery.Unknown, composer.state.value.delivery)
        assertFalse(composer.replaceWithAi("第二版"))
        assertEquals("第一版", composer.state.value.draft.text)
        assertEquals(repository.requests.single().clientId, composer.state.value.draft.clientId)
    }

    @Test fun theAgentsDraftFillsOnlyAnUntouchedReply() = runTest {
        val repository = FakeInboxRepository()
        val target = ReplyTarget.Inbox("item")
        // A page opened before the list: the reply starts empty, then the AI twin's draft comes.
        val late = ReplyComposer(repository, target, backgroundScope)
        late.offerAiDraft("AI 分身的草稿") // while the saved draft is still being read
        runCurrent()
        assertEquals("AI 分身的草稿", late.state.value.draft.text)
        assertTrue(late.state.value.draft.ai)

        // The user's own text is never replaced.
        val typed = ReplyComposer(FakeInboxRepository(), target, backgroundScope)
        runCurrent()
        typed.update("我先写了")
        typed.offerAiDraft("AI 分身的草稿")
        assertEquals("我先写了", typed.state.value.draft.text)

        // Nor is a saved draft, even an empty one the user cleared.
        val saved = FakeInboxRepository().apply { draft = ReplyDraft("") }
        val cleared = ReplyComposer(saved, target, backgroundScope)
        runCurrent()
        cleared.offerAiDraft("AI 分身的草稿")
        assertEquals("", cleared.state.value.draft.text)

        // An AI twin draft given up front is an AI draft from the start.
        val upFront = ReplyComposer(FakeInboxRepository(), target, backgroundScope, "AI 分身的草稿")
        runCurrent()
        assertTrue(upFront.state.value.draft.ai)
        val restored = FakeInboxRepository().apply { draft = ReplyDraft("存过的 AI 草稿", ai = true) }
        val reopened = ReplyComposer(restored, target, backgroundScope)
        runCurrent()
        assertTrue(reopened.state.value.draft.ai)
    }

    @Test fun confirmationSaysWhereAndEveryWord() {
        val lark = InboxRecord(InboxItem("l", title = "设计评审"), feedId = "f2", source = "lark")
        val confirmation = sendConfirmation(res, lark, "  好的，下午看。\n")
        assertEquals("以你的身份发送？", res.getString(R.string.inbox_reply_confirm_title))
        assertEquals("发到飞书「设计评审」：", res.getString(R.string.inbox_reply_destination, confirmation.destination))
        assertEquals("好的，下午看。", confirmation.text)
        val mail = InboxRecord(InboxItem("m", kind = "mail", title = "周报"), source = "mail")
        assertEquals("回复邮件「周报」", sendConfirmation(res, mail, "收到").destination)
        val reply = mailSendConfirmation(res, "", "示例联系人 <contact@example.com>", "收到", targetChanged = true)
        assertEquals("回复邮件「无主题」，发给 示例联系人 <contact@example.com>", reply.destination)
        assertNotNull(reply.warning)
        assertNull(mailSendConfirmation(res, "周报", "", "收到", targetChanged = false).warning)
    }

    private class FaultyDraftRepository(
        val base: FakeInboxRepository = FakeInboxRepository(),
        var onReadDraft: (suspend (ReplyTarget) -> ReplyDraft?)? = null,
        var onSaveDraft: (suspend (ReplyTarget, ReplyDraft) -> Unit)? = null,
        var onReplyStatus: (suspend (ReplyTarget, String) -> ReplyDelivery)? = null,
        var onReply: (suspend (ReplyTarget, ReplyRequest) -> Unit)? = null,
    ) : InboxRepository by base {
        val updates = MutableSharedFlow<Unit>(extraBufferCapacity = 4)
        val sentRequests = mutableListOf<ReplyRequest>()

        override fun replyUpdates(target: ReplyTarget): Flow<Unit> = updates

        override suspend fun readDraft(target: ReplyTarget): ReplyDraft? =
            onReadDraft?.invoke(target) ?: base.readDraft(target)

        override suspend fun saveDraft(target: ReplyTarget, draft: ReplyDraft) {
            onSaveDraft?.let { it(target, draft); return }
            base.saveDraft(target, draft)
        }

        override suspend fun replyStatus(target: ReplyTarget, clientId: String): ReplyDelivery =
            onReplyStatus?.invoke(target, clientId) ?: base.replyStatus(target, clientId)

        override suspend fun reply(target: ReplyTarget, request: ReplyRequest) {
            onReply?.let { it(target, request); return }
            sentRequests += request
            if (base.draft?.clientId == request.clientId) base.draft = null
        }
    }

    @Test fun draftReadFailureClearsLoadingAndAllowsTypingAndSending() = runTest {
        val repository = FaultyDraftRepository(
            onReadDraft = { throw IllegalStateException("disk read failed") },
        )
        val composer = ReplyComposer(repository, ReplyTarget.Inbox("item-read-fail"), backgroundScope)
        runCurrent()

        assertFalse(composer.state.value.loading)
        assertTrue(composer.state.value.canEdit)
        assertEquals(ReplyError.DraftRead, composer.state.value.error)
        assertEquals(ReplyDelivery.Ready, composer.state.value.delivery)

        // Late AI offer must not clobber the failed draft load or erase the DraftRead notice.
        composer.offerAiDraft("late ai draft")
        assertEquals("", composer.state.value.draft.text)
        assertEquals(ReplyError.DraftRead, composer.state.value.error)

        // Typing clears DraftRead and persists the new draft, and send succeeds normally.
        composer.update("fresh reply")
        runCurrent()
        assertEquals("fresh reply", composer.state.value.draft.text)
        assertNull(composer.state.value.error)
        assertEquals("fresh reply", repository.base.draft?.text)

        composer.send()
        runCurrent()
        assertTrue(composer.state.value.sent)
        assertFalse(composer.state.value.loading)
        assertFalse(composer.state.value.sending)
        assertNull(composer.state.value.error)
        assertEquals("", composer.state.value.draft.text)
        assertEquals("fresh reply", repository.sentRequests.single().text)
    }

    @Test fun replyStatusFailureClearsLoadingAndPreservesCachedReopen() = runTest {
        val repository = FaultyDraftRepository(
            onReplyStatus = { _, _ -> throw IllegalStateException("status query failed") },
        )
        val composers = ReplyComposers(repository, backgroundScope)
        val target = ReplyTarget.Inbox("item-status-fail")

        val first = composers.get(target)
        runCurrent()
        assertFalse(first.state.value.loading)
        assertTrue(first.state.value.canEdit)
        assertEquals(ReplyError.CheckFailed, first.state.value.error)

        // Closing and reopening returns the cached composer instance, which must stay usable.
        val reopened = composers.get(target)
        assertSame(first, reopened)
        assertFalse(reopened.state.value.loading)
        assertTrue(reopened.state.value.canEdit)
        assertEquals(ReplyError.CheckFailed, reopened.state.value.error)

        reopened.update("retry after reopen")
        runCurrent()
        assertNull(reopened.state.value.error)
        reopened.send()
        runCurrent()
        assertTrue(reopened.state.value.sent)
        assertFalse(reopened.state.value.loading)
        assertFalse(reopened.state.value.sending)
        assertEquals("retry after reopen", repository.sentRequests.single().text)
    }

    @Test fun replyStatusFailurePreservesLoadedDraftAndSubsequentEditDoesNotOverwriteFromEmpty() = runTest {
        val mention = LarkMention(userId = "ou_1", name = "Alice")
        val persisted = ReplyDraft(
            text = "@Alice Saved reply",
            clientId = "saved-client-id",
            ai = true,
            mentions = listOf(mention),
        )
        val base = FakeInboxRepository().apply { draft = persisted }
        val savedDrafts = mutableListOf<ReplyDraft>()
        val repository = FaultyDraftRepository(
            base = base,
            onSaveDraft = { target, draft ->
                savedDrafts += draft
                base.saveDraft(target, draft)
            },
            onReplyStatus = { _, _ -> throw IllegalStateException("status query failed") },
        )

        val composer = ReplyComposer(repository, ReplyTarget.Lark("feed-saved-status-fail"), backgroundScope)
        runCurrent()

        assertFalse(composer.state.value.loading)
        assertTrue(composer.state.value.canEdit)
        assertEquals(ReplyDelivery.Ready, composer.state.value.delivery)
        assertEquals(ReplyError.CheckFailed, composer.state.value.error)
        assertEquals(persisted, composer.state.value.draft)
        assertTrue(savedDrafts.isEmpty())

        // Late AI offer must not overwrite the loaded draft or dismiss the status error notice.
        composer.offerAiDraft("late ai draft")
        assertEquals(persisted, composer.state.value.draft)
        assertEquals(ReplyError.CheckFailed, composer.state.value.error)

        // First edit builds on the preserved loaded draft instead of overwriting persisted storage from empty text.
        composer.update("${composer.state.value.draft.text} + follow-up")
        runCurrent()
        assertEquals("@Alice Saved reply + follow-up", composer.state.value.draft.text)
        assertTrue(composer.state.value.draft.ai)
        assertEquals(listOf(mention), composer.state.value.draft.mentions)
        assertNull(composer.state.value.error)
        assertEquals(1, savedDrafts.size)
        assertEquals("@Alice Saved reply + follow-up", savedDrafts.single().text)
        assertEquals("@Alice Saved reply + follow-up", base.draft?.text)
        assertTrue(base.draft!!.ai)
        assertEquals(listOf(mention), base.draft?.mentions)

        composer.send()
        runCurrent()
        assertTrue(composer.state.value.sent)
        assertEquals("@Alice Saved reply + follow-up", repository.sentRequests.single().text)
        assertEquals(listOf(mention), repository.sentRequests.single().mentions)
    }

    @Test fun replyStatusFailurePreservesInitialDraftAndSuccessRestoresPersistedDraft() = runTest {
        val statusFailRepo = FaultyDraftRepository(
            onReplyStatus = { _, _ -> throw IllegalStateException("status query failed") },
        )
        val initialComposer = ReplyComposer(
            statusFailRepo,
            ReplyTarget.Inbox("item-initial-status-fail"),
            backgroundScope,
            initialText = "AI initial draft",
            initialAi = true,
        )
        runCurrent()
        assertFalse(initialComposer.state.value.loading)
        assertTrue(initialComposer.state.value.canEdit)
        assertEquals(ReplyError.CheckFailed, initialComposer.state.value.error)
        assertEquals("AI initial draft", initialComposer.state.value.draft.text)
        assertTrue(initialComposer.state.value.draft.ai)

        val persisted = ReplyDraft(text = "Persisted draft", clientId = "persisted-id")
        val okBase = FakeInboxRepository().apply { draft = persisted }
        val okRepo = FaultyDraftRepository(
            base = okBase,
            onReplyStatus = { _, clientId ->
                assertEquals("persisted-id", clientId)
                ReplyDelivery.Ready
            },
        )
        val okComposer = ReplyComposer(okRepo, ReplyTarget.Inbox("item-both-ok"), backgroundScope)
        runCurrent()
        assertFalse(okComposer.state.value.loading)
        assertTrue(okComposer.state.value.canEdit)
        assertNull(okComposer.state.value.error)
        assertEquals(ReplyDelivery.Ready, okComposer.state.value.delivery)
        assertEquals(persisted, okComposer.state.value.draft)
    }

    @Test fun initialLoadRethrowsCancellationWithoutPollutingState() = runTest {
        var readJob: Job? = null
        val readCancelRepo = FaultyDraftRepository(
            onReadDraft = {
                readJob = currentCoroutineContext()[Job]
                throw CancellationException("read cancelled")
            },
        )
        val readCancelled = ReplyComposer(readCancelRepo, ReplyTarget.Inbox("item-cancel-read"), backgroundScope)
        runCurrent()
        assertNotNull(readJob)
        assertTrue(readJob!!.isCancelled)
        assertTrue(readCancelled.state.value.loading)
        assertNull(readCancelled.state.value.error)

        var statusJob: Job? = null
        val statusCancelBase = FakeInboxRepository().apply { draft = ReplyDraft("Saved before cancel", clientId = "cancel-id") }
        val statusCancelRepo = FaultyDraftRepository(
            base = statusCancelBase,
            onReplyStatus = { _, _ ->
                statusJob = currentCoroutineContext()[Job]
                throw CancellationException("status cancelled")
            },
        )
        val statusCancelled = ReplyComposer(statusCancelRepo, ReplyTarget.Inbox("item-cancel-status"), backgroundScope)
        runCurrent()
        assertNotNull(statusJob)
        assertTrue(statusJob!!.isCancelled)
        assertTrue(statusCancelled.state.value.loading)
        assertNull(statusCancelled.state.value.error)
    }

    @Test fun sendRecoveryCancellationClearsSendingState() = runTest {
        var statusCancelJob: Job? = null
        var statusCalls = 0
        val statusCancelRepo = FaultyDraftRepository(
            onReply = { _, _ -> throw IllegalStateException("transport timeout") },
            onReplyStatus = { _, _ ->
                statusCalls += 1
                if (statusCalls == 1) {
                    ReplyDelivery.Ready
                } else {
                    statusCancelJob = currentCoroutineContext()[Job]
                    throw CancellationException("recovery status cancelled")
                }
            },
        )
        val composer = ReplyComposer(statusCancelRepo, ReplyTarget.Inbox("item-send-status-cancel"), backgroundScope)
        runCurrent()
        composer.update("message one")
        runCurrent()
        composer.send()
        runCurrent()
        assertNotNull(statusCancelJob)
        assertTrue(statusCancelJob!!.isCancelled)
        assertFalse(composer.state.value.sending)
        assertEquals(ReplyDelivery.Unknown, composer.state.value.delivery)
        assertEquals(ReplyError.UnconfirmedShort, composer.state.value.error)

        var saveCancelJob: Job? = null
        var saveCalls = 0
        val senderBase = FakeInboxRepository()
        val senderCancelRepo = FaultyDraftRepository(
            base = senderBase,
            onSaveDraft = { target, draft ->
                saveCalls += 1
                if (saveCalls >= 3) {
                    saveCancelJob = currentCoroutineContext()[Job]
                    throw CancellationException("sender refresh draft save cancelled")
                }
                senderBase.saveDraft(target, draft)
            },
            onReply = { _, _ ->
                throw HubFailure(
                    HubError.Server,
                    "invalid sender",
                    status = 400,
                    code = "invalid_sender_selection",
                    delivered = "none",
                )
            },
        )
        val senderComposer = ReplyComposer(senderCancelRepo, ReplyTarget.Inbox("item-send-sender-cancel"), backgroundScope)
        runCurrent()
        senderComposer.update("message two")
        runCurrent()
        senderComposer.send(selectedSender = "bot:stale")
        runCurrent()
        assertNotNull(saveCancelJob)
        assertTrue(saveCancelJob!!.isCancelled)
        assertFalse(senderComposer.state.value.sending)
        assertEquals(ReplyDelivery.Ready, senderComposer.state.value.delivery)
        assertEquals(ReplyError.SenderChanged, senderComposer.state.value.error)
    }

    @Test fun replyUpdatesCollectorSurvivesTransientStatusFailureAndReconcilesLaterPush() = runTest {
        val mention = LarkMention(userId = "ou_1", name = "Alice")
        val persisted = ReplyDraft(
            text = "@Alice Working reply",
            clientId = "cid-live",
            ai = true,
            mentions = listOf(mention),
        )
        val base = FakeInboxRepository().apply { draft = persisted }
        var statusCalls = 0
        val observedClientIds = mutableListOf<String>()
        val repository = FaultyDraftRepository(
            base = base,
            onReplyStatus = { _, clientId ->
                observedClientIds += clientId
                when (++statusCalls) {
                    1 -> ReplyDelivery.Queued
                    2 -> throw IllegalStateException("transient status failure")
                    3 -> throw Error("non-exception status failure")
                    4 -> ReplyDelivery.WaitingForNetwork
                    5 -> ReplyDelivery.Sent
                    else -> throw IllegalStateException("post-sent transient failure")
                }
            },
        )
        val composer = ReplyComposer(repository, ReplyTarget.Lark("feed-updates-recover"), backgroundScope)
        runCurrent()
        assertEquals(1, statusCalls)
        assertEquals(ReplyDelivery.Queued, composer.state.value.delivery)
        assertEquals(persisted, composer.state.value.draft)
        assertFalse(composer.state.value.sent)
        assertNull(composer.state.value.error)

        // First push fails with an Exception: collector stays alive and existing state stays intact.
        assertTrue(repository.updates.tryEmit(Unit))
        runCurrent()
        assertEquals(2, statusCalls)
        assertEquals(ReplyDelivery.Queued, composer.state.value.delivery)
        assertEquals(persisted, composer.state.value.draft)
        assertFalse(composer.state.value.sent)
        assertNull(composer.state.value.error)

        // Second push fails with a non-Exception Throwable: collector still stays alive without corrupting state.
        assertTrue(repository.updates.tryEmit(Unit))
        runCurrent()
        assertEquals(3, statusCalls)
        assertEquals(ReplyDelivery.Queued, composer.state.value.delivery)
        assertEquals(persisted, composer.state.value.draft)
        assertFalse(composer.state.value.sent)
        assertNull(composer.state.value.error)

        // Subsequent pushes reconcile delivery status through WaitingForNetwork to Sent.
        assertTrue(repository.updates.tryEmit(Unit))
        runCurrent()
        assertEquals(4, statusCalls)
        assertEquals(ReplyDelivery.WaitingForNetwork, composer.state.value.delivery)
        assertEquals(persisted, composer.state.value.draft)
        assertFalse(composer.state.value.sent)
        assertNull(composer.state.value.error)

        assertTrue(repository.updates.tryEmit(Unit))
        runCurrent()
        assertEquals(5, statusCalls)
        assertTrue(composer.state.value.sent)
        assertEquals(ReplyDelivery.Ready, composer.state.value.delivery)
        assertEquals("", composer.state.value.draft.text)
        assertNull(composer.state.value.error)
        assertEquals(List(5) { "cid-live" }, observedClientIds)

        // A transient status error after Sent must not clobber the sent state or surface a false error.
        assertTrue(repository.updates.tryEmit(Unit))
        runCurrent()
        assertEquals(6, statusCalls)
        assertTrue(composer.state.value.sent)
        assertEquals(ReplyDelivery.Ready, composer.state.value.delivery)
        assertEquals("", composer.state.value.draft.text)
        assertNull(composer.state.value.error)
    }

    @Test fun replyUpdatesCollectorRethrowsCancellationWithoutSwallowing() = runTest {
        var statusCalls = 0
        var collectorJob: Job? = null
        val repository = FaultyDraftRepository(
            onReplyStatus = { _, _ ->
                when (++statusCalls) {
                    1 -> ReplyDelivery.Ready
                    2 -> {
                        collectorJob = currentCoroutineContext()[Job]
                        throw CancellationException("reply updates cancelled")
                    }
                    else -> ReplyDelivery.Sent
                }
            },
        )
        val composer = ReplyComposer(repository, ReplyTarget.Inbox("item-updates-cancel"), backgroundScope)
        runCurrent()
        composer.update("Keep my draft")
        runCurrent()
        val draftBeforeCancel = composer.state.value.draft

        assertTrue(repository.updates.tryEmit(Unit))
        runCurrent()
        assertEquals(2, statusCalls)
        assertNotNull(collectorJob)
        assertTrue(collectorJob!!.isCancelled)
        assertEquals(draftBeforeCancel, composer.state.value.draft)
        assertFalse(composer.state.value.sent)
        assertNull(composer.state.value.error)

        // Cancelled collector must not process further updates.
        assertTrue(repository.updates.tryEmit(Unit))
        runCurrent()
        assertEquals(2, statusCalls)
        assertEquals(draftBeforeCancel, composer.state.value.draft)
        assertFalse(composer.state.value.sent)
    }

    @Test fun replyUpdatesStatusFailurePreservesUserDraftAndErrorStateWithoutOverwriting() = runTest {
        val mention = LarkMention(userId = "ou_2", name = "Bob")
        val initialDraft = ReplyDraft(
            text = "@Bob In-progress draft",
            clientId = "cid-editing",
            ai = true,
            mentions = listOf(mention),
        )
        val base = FakeInboxRepository().apply { draft = initialDraft }
        var failSave = false
        var statusCalls = 0
        val repository = FaultyDraftRepository(
            base = base,
            onSaveDraft = { target, draft ->
                if (failSave) throw IllegalStateException("disk full")
                base.saveDraft(target, draft)
            },
            onReplyStatus = { _, _ ->
                when (++statusCalls) {
                    1 -> ReplyDelivery.Ready
                    2 -> throw RuntimeException("backend 503")
                    3 -> throw RuntimeException("network drop")
                    else -> ReplyDelivery.Refused
                }
            },
        )
        val composer = ReplyComposer(repository, ReplyTarget.Lark("feed-updates-draft"), backgroundScope)
        runCurrent()
        assertEquals(initialDraft, composer.state.value.draft)
        assertTrue(composer.state.value.canEdit)
        assertNull(composer.state.value.error)

        // Transient background failure must not clear/overwrite the user's draft or flash an error.
        assertTrue(repository.updates.tryEmit(Unit))
        runCurrent()
        assertEquals(2, statusCalls)
        assertEquals(initialDraft, composer.state.value.draft)
        assertTrue(composer.state.value.canEdit)
        assertEquals(ReplyDelivery.Ready, composer.state.value.delivery)
        assertFalse(composer.state.value.sent)
        assertNull(composer.state.value.error)

        // If a real DraftSave notice is already visible, a background status failure must not clobber it.
        failSave = true
        composer.update("@Bob In-progress draft edited")
        runCurrent()
        val editedDraft = composer.state.value.draft
        assertEquals("@Bob In-progress draft edited", editedDraft.text)
        assertTrue(editedDraft.ai)
        assertEquals(listOf(mention), editedDraft.mentions)
        assertEquals(ReplyError.DraftSave, composer.state.value.error)

        assertTrue(repository.updates.tryEmit(Unit))
        runCurrent()
        assertEquals(3, statusCalls)
        assertEquals(editedDraft, composer.state.value.draft)
        assertEquals(ReplyError.DraftSave, composer.state.value.error)
        assertEquals(ReplyDelivery.Ready, composer.state.value.delivery)
        assertTrue(composer.state.value.canEdit)

        // Collector stays alive and applies subsequent status updates without losing the edited draft.
        assertTrue(repository.updates.tryEmit(Unit))
        runCurrent()
        assertEquals(4, statusCalls)
        assertEquals(editedDraft, composer.state.value.draft)
        assertEquals(ReplyDelivery.Refused, composer.state.value.delivery)
        assertEquals(ReplyError.DraftSave, composer.state.value.error)
    }
}
