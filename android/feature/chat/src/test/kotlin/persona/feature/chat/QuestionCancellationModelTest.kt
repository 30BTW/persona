package persona.feature.chat

import android.view.accessibility.AccessibilityManager
import android.view.accessibility.AccessibilityNodeInfo
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.platform.ViewRootForTest
import androidx.compose.ui.test.SemanticsNodeInteraction
import androidx.compose.ui.test.click
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performTouchInput
import androidx.compose.ui.unit.dp
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleOwner
import androidx.lifecycle.LifecycleRegistry
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import persona.core.contracts.Interaction
import persona.core.contracts.Question
import persona.core.contracts.QuestionOption
import persona.core.contracts.Resolution
import persona.core.designsystem.PersonaTheme
import kotlin.random.Random

/** As an accessibility service presses a control: through the window's own node provider, with no touch. */
internal fun SemanticsNodeInteraction.pressByService() {
    val node = fetchSemanticsNode()
    (node.root as ViewRootForTest).view.run {
        post { accessibilityNodeProvider.performAction(node.id, AccessibilityNodeInfo.ACTION_CLICK, null) }
    }
}

/** What a screen reader's user has on; [AccessibilityManager] tells the guard. */
internal fun exploreByTouch(on: Boolean) = shadowOf(ApplicationProvider.getApplicationContext<android.app.Application>()
    .getSystemService(AccessibilityManager::class.java)).setTouchExplorationEnabled(on)

/**
 * Bounded, seeded interleavings of what reaches a pending question's Skip while its chat is left, entered again, refreshed
 * and resumed, and while Skip is disabled and enabled (#50669). A cancellation is sent only for the owner's own press: a
 * settled touch, a screen reader's double tap, or the confirmation. Every branch of the model has to be taken for the run to
 * count.
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h800dp-xhdpi", application = QuestionTestApplication::class)
class QuestionCancellationModelTest {
    @get:Rule val rule = createComposeRule()

    /** [weight]: a settled card and its confirmation are the rarer states, so the steps that lead there come up more often. */
    private enum class Step(val weight: Int = 1) {
        ServicePress(4), ReaderPress, Touch(2), Settle(4), Leave, Enter(4), Refresh, Resume, Confirm(2), Keep(2), Disable(2), Enable(4)
    }

    private val owner = object : LifecycleOwner {
        val registry = LifecycleRegistry.createUnsafe(this).apply { currentState = Lifecycle.State.RESUMED }
        override val lifecycle: Lifecycle get() = registry
    }
    private var card by mutableStateOf(card(0))
    private var onMain by mutableStateOf(false)
    private var busy by mutableStateOf(false)
    private val sent = mutableListOf<String>()

    private fun card(number: Int) = Interaction("q$number", kind = "question", canCancel = true,
        questions = listOf(Question("Publish draft $number?", options = listOf(QuestionOption("Publish"), QuestionOption("Wait")))))

    @Test fun onlyTheOwnersOwnPressEverCancels() {
        rule.setContent {
            CompositionLocalProvider(LocalLifecycleOwner provides owner) {
                PersonaTheme(reduceMotion = true) {
                    if (onMain) ToDecidePanel(ToDecideCard(card, false), listOf(card.id), 0, ToDecideState(card.id), 600.dp, null,
                        busy = busy, uncertain = false, linkVisible = false, blocked = null, onViewSource = null, onAnswer = {
                            assertEquals(Resolution(cancel = true), it)
                            sent += card.id
                        })
                }
            }
        }
        val covered = mutableMapOf<String, Int>()
        for (seed in 1..SEEDS) run(Random(seed), "seed $seed", covered)
        assertEquals(BRANCHES, covered.keys)
        assertTrue("$covered", covered.values.all { it >= 3 })
        println("QuestionCancellationModelTest $SEEDS seeds x $STEPS steps, ${sent.size} cancelled: $covered")
    }

    private fun run(random: Random, seed: String, covered: MutableMap<String, Int>) {
        val expected = sent.toMutableList()
        var asking = false
        // The guard's window opened somewhere between these two readings of the test clock.
        var shownFrom = 0L
        var shownBy = 0L
        val trace = mutableListOf<Step>()
        fun took(branch: String) = covered.merge(branch, 1, Int::plus)
        fun shows(change: () -> Unit) {
            shownFrom = rule.mainClock.currentTime
            rule.runOnIdle(change)
            rule.waitForIdle()
            shownBy = rule.mainClock.currentTime
        }
        fun settle() { rule.mainClock.advanceTimeBy(500); rule.waitForIdle() }
        fun cancelled() {
            expected += card.id
            asking = false
        }
        rule.runOnIdle { onMain = false; busy = false; card = card(card.id.drop(1).toInt() + 1) }
        repeat(STEPS) {
            val step = Step.entries.filter {
                when (it) {
                    Step.Enter -> !onMain
                    // The question covers the page: a touch or a screen reader reaches only its own buttons.
                    Step.Confirm, Step.Keep -> onMain && asking
                    Step.Touch, Step.ReaderPress -> onMain && !asking
                    Step.Leave, Step.ServicePress, Step.Refresh, Step.Resume -> onMain
                    Step.Disable -> onMain && !busy
                    Step.Enable -> busy
                    Step.Settle -> true
                }
            }.flatMap { step -> List(step.weight) { step } }.random(random)
            trace += step
            val skip = rule.onNodeWithText("Skip")
            // Too close to the edge of the window to say which side it is on: wait until it is settled.
            val now = rule.mainClock.currentTime
            if (onMain && now - shownFrom >= 440 && now - shownBy <= 500) settle()
            val settled = rule.mainClock.currentTime - shownBy > 500
            when (step) {
                Step.ServicePress -> {
                    skip.pressByService()
                    if (settled && !busy) asking = true
                    took(if (busy) "service press ignored while disabled" else if (settled) "service press asks"
                        else "service press ignored while settling")
                }
                Step.ReaderPress -> {
                    exploreByTouch(true)
                    skip.pressByService()
                    rule.waitForIdle()
                    exploreByTouch(false)
                    took(if (busy) "screen reader ignored while disabled" else "screen reader cancels")
                    if (!busy) cancelled()
                }
                Step.Touch -> {
                    skip.performTouchInput { click() }
                    took(if (busy) "touch ignored while disabled" else if (settled) "settled touch cancels" else "early touch ignored")
                    if (settled && !busy) cancelled()
                }
                Step.Settle -> settle()
                Step.Leave -> {
                    rule.runOnIdle { onMain = false }
                    took(if (asking) "leaving drops the question asked" else "leaving sends nothing")
                    asking = false
                }
                Step.Enter -> { shows { onMain = true }; took("entering sends nothing") }
                Step.Refresh -> { rule.runOnIdle { card = card.copy(summary = "Refreshed at $now") }; took("refresh sends nothing") }
                Step.Resume -> {
                    rule.runOnIdle { owner.registry.currentState = Lifecycle.State.STARTED }
                    shows { owner.registry.currentState = Lifecycle.State.RESUMED }
                    took("resuming sends nothing")
                }
                Step.Confirm -> { rule.onNodeWithText(CONFIRM).performClick(); cancelled(); took("confirming cancels") }
                Step.Disable -> {
                    rule.runOnIdle { busy = true }
                    took(if (asking) "disabling drops the question asked" else "disabling sends nothing")
                    asking = false
                }
                Step.Enable -> { rule.runOnIdle { busy = false }; took("enabling sends nothing") }
                Step.Keep -> { rule.onNodeWithText("Cancel").performClick(); asking = false; took("keeping sends nothing") }
            }
            rule.waitForIdle()
            assertEquals("$seed $trace", expected, sent)
            assertEquals("$seed $trace", if (asking) 1 else 0, rule.onAllNodesWithText(CONFIRM).fetchSemanticsNodes().size)
            // A cancelled card leaves; another question takes its place in the same panel.
            if (sent.lastOrNull() == card.id) shows { card = card(card.id.drop(1).toInt() + 1) }
        }
    }

    private companion object {
        const val SEEDS = 24
        const val STEPS = 40
        const val CONFIRM = "Close question without answering"
        val BRANCHES = setOf("service press asks", "service press ignored while settling", "screen reader cancels",
            "settled touch cancels", "early touch ignored", "leaving drops the question asked", "leaving sends nothing",
            "entering sends nothing", "refresh sends nothing", "resuming sends nothing", "confirming cancels", "keeping sends nothing",
            "service press ignored while disabled", "screen reader ignored while disabled", "touch ignored while disabled",
            "disabling drops the question asked", "disabling sends nothing", "enabling sends nothing")
    }
}
