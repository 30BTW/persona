package persona.feature.chat

import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.test.hasSetTextAction
import androidx.compose.ui.test.assertTextContains
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performTextInput
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Interaction
import persona.core.contracts.Question
import persona.core.contracts.QuestionOption
import persona.core.contracts.SessionBot
import persona.core.designsystem.PersonaTheme
import persona.core.domain.answer.AnswerAction

/** A bot's waiting card comes again with its chat's new name (#50482): what is being written in it stays, also on a page that keeps no drafts. */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp", application = QuestionTestApplication::class)
class RequestRenameUiTest {
    @get:Rule val rule = createComposeRule()

    @Test fun anAnswerBeingWrittenOutlivesTheNewNameOfItsChatButNotANewQuestion() {
        val asked = Interaction("q1", machineId = "studio", sessionId = "home1", sessionTitle = "Helper", kind = "question", createdAt = "2026-12-30T09:00:00Z",
            questions = listOf(Question("Which color?", options = listOf(QuestionOption("Red")))), bot = SessionBot("b-1", "Helper", home = true))
        var card by mutableStateOf(asked)
        val answered = mutableListOf<AnswerAction>()
        rule.setContent { PersonaTheme(reduceMotion = true) { RequestEditor(card, onAnswer = { action, _, _ -> answered += action }) } }
        rule.onNodeWithText("Other answer…").performClick()
        rule.onNode(hasSetTextAction()).performTextInput("Something in between")
        for (again in listOf(asked.copy(sessionTitle = null, bot = SessionBot("b-1", "Helper", untitled = true)), asked.copy(sessionTitle = "Colors", bot = SessionBot("b-1", "Helper")))) {
            rule.runOnIdle { card = again }
            rule.waitForIdle()
            rule.onNode(hasSetTextAction()).assertTextContains("Something in between")
        }
        assertEquals("nothing is answered by itself", emptyList<AnswerAction>(), answered)
        rule.runOnIdle { card = asked.copy(questions = listOf(Question("Which size?", options = listOf(QuestionOption("Small"))))) }
        rule.waitForIdle()
        rule.onNodeWithText("Something in between").assertDoesNotExist()
    }
}
