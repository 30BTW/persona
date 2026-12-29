package persona.feature.inbox

import android.content.Context
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertTextEquals
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.isDialog
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.delay
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.InboxSuggestion
import persona.core.designsystem.PersonaTheme
import persona.core.domain.inbox.InboxItem
import persona.core.inbox.InboxAgent
import persona.core.inbox.InboxRecord
import persona.core.inbox.ReplyDelivery
import persona.core.inbox.ReplyTarget
import persona.core.navigation.AppTab
import persona.core.navigation.Navigator
import androidx.navigation3.runtime.NavKey

/** P0-04: AI drafts keep the full-body SendAsYouDialog confirmation even when a prior result is unclear (checksResult). */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h1400dp-xhdpi")
class OutboundInboxSendConfirmTest {
    @get:Rule val rule = createComposeRule()
    private val res get() = ApplicationProvider.getApplicationContext<Context>().resources
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
    @After fun close() = scope.cancel()
    private val navigator = object : Navigator {
        override fun navigate(key: NavKey) = Unit
        override fun back() = Unit
        override fun selectTab(tab: AppTab) = Unit
    }
    private val draftText = "AI draft body\nSecond line of the full reply"

    private inner class RecordingInbox(base: FakeInboxRepository) : InboxRepository by base {
        var verified = 0
        override suspend fun verifyReply(target: ReplyTarget, clientId: String): ReplyDelivery {
            verified++
            return ReplyDelivery.Ready
        }
    }

    private fun await(precondition: String, condition: () -> Boolean) = runBlocking {
        withTimeout(5_000) { while (!condition()) delay(5) }
        assertTrue(precondition, condition())
    }

    private fun prepareComposerWithUnclearResult(composer: ReplyComposer) {
        await("composer loaded") { !composer.state.value.loading }
        assertTrue("draft is AI-written", composer.state.value.draft.ai)
        composer.send()
        await("first send result is unclear") { composer.state.value.delivery == ReplyDelivery.Unknown }
        assertTrue("checksResult prerequisite", composer.state.value.checksResult)
        assertTrue("draft kept", composer.state.value.draft.text == draftText)
    }

    private fun clickDialogConfirm() {
        val confirm = res.getString(R.string.inbox_send)
        rule.onNode(hasText(confirm) and hasAnyAncestor(isDialog())).performClick()
        rule.waitForIdle()
    }

    @Test
    fun agentDraftCardChecksResultStillRequiresFullBodyDialogConfirmation() {
        val base = FakeInboxRepository()
        val repo = RecordingInbox(base)
        val composers = ReplyComposers(repo, scope)
        val composer = composers.get(ReplyTarget.Inbox("item"), draftText)
        prepareComposerWithUnclearResult(composer)
        assertEquals(1, base.requests.size)
        val record = InboxRecord(
            InboxItem("item", title = "Team chat"),
            source = "lark",
            feedId = "f1",
            agent = InboxAgent("drafted", draft = draftText),
        )
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                AgentDraftCard(record, composers, navigator, repository = repo)
            }
        }
        rule.waitForIdle()
        rule.onNodeWithText(res.getString(R.string.inbox_check_result)).assertIsDisplayed().performClick()
        rule.waitForIdle()
        // P0-04 / M5: no direct composer.send() bypass on an unclear prior result.
        assertEquals("no verification before confirmation", 0, repo.verified)
        assertEquals("no new request before confirmation", 1, base.requests.size)
        rule.onNodeWithTag("send-as-you-dialog").assertExists()
        rule.onNodeWithTag("send-as-you-text").assertTextEquals(draftText)

        clickDialogConfirm()
        await("confirming runs the check") { repo.verified == 1 }
        rule.onNodeWithTag("send-as-you-dialog").assertDoesNotExist()
    }

    @Test
    fun inboxDraftSheetAiDraftChecksResultStillRequiresFullBodyDialogConfirmation() {
        val base = FakeInboxRepository()
        val repo = RecordingInbox(base)
        val composer = ReplyComposer(repo, ReplyTarget.Inbox("item"), scope, draftText)
        prepareComposerWithUnclearResult(composer)
        assertEquals(1, base.requests.size)
        val record = InboxRecord(InboxItem("item", title = "Team chat"), source = "lark", feedId = "f1")
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                InboxDraftSheet(repo, record, composer, navigator = null, onDismiss = {})
            }
        }
        rule.waitForIdle()
        rule.onNodeWithText(res.getString(R.string.inbox_reply_check)).assertIsDisplayed().performClick()
        rule.waitForIdle()
        // P0-04: an AI draft with an unclear result still asks for full-body confirmation first.
        assertEquals("no verification before confirmation", 0, repo.verified)
        assertEquals("no new request before confirmation", 1, base.requests.size)
        rule.onNodeWithTag("send-as-you-dialog").assertExists()
        rule.onNodeWithTag("send-as-you-text").assertTextEquals(draftText)

        clickDialogConfirm()
        await("confirming runs the check") { repo.verified == 1 }
    }
}
