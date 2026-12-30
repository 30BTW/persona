package persona.core.domain.tasks

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.DecisionReview
import persona.core.contracts.Interaction
import persona.core.contracts.Session
import persona.core.contracts.Supervision
import persona.core.contracts.TaskReview
import persona.core.contracts.Todo
import persona.core.contracts.TodoAgent
import persona.core.contracts.TodoAsk
import persona.core.contracts.TodoDecisionLater
import persona.core.contracts.TodoDelivery
import persona.core.contracts.api.AcceptVerificationItem
import persona.core.contracts.generated.CoreTaskPhase
import persona.core.contracts.generated.TodoDecisionOption
import persona.core.contracts.generated.TodoListSection
import persona.core.contracts.generated.TodoPhase
import persona.core.contracts.generated.TodoReason
import persona.core.contracts.generated.TodoSummary
import java.time.Instant

/**
 * Verifies that calm optional owner verifications (`user_check` and cold `PendingReview` rows) route to
 * [AssistantEntries.verify] rather than inflating urgent [AssistantEntries.needsYou], while escalated decisions,
 * live Agent cards, and owner delivery holds stay in [AssistantEntries.needsYou] (#50389).
 */
class AssistantEntriesVerifySplitTest {
    private val roundA = "2026-12-20T09:00:00Z"
    private val roundB = "2026-12-20T09:05:00Z"
    private val now = Instant.parse("2026-12-20T09:10:00Z").toEpochMilli()

    private fun userCheckTodo(
        id: String,
        title: String = "Verify $id",
        ask: TodoAsk? = null,
        origin: String = "main",
        supervisor: String = "main",
        delivery: TodoDelivery? = null,
        decisionReview: DecisionReview? = null,
        decisionLater: TodoDecisionLater? = null,
        agents: List<TodoAgent> = emptyList(),
        createdAt: String = roundA,
    ): Todo = Todo(
        id = id,
        title = title,
        origin = origin,
        createdAt = createdAt,
        updatedAt = createdAt,
        agents = agents,
        ask = ask,
        delivery = delivery,
        decisionReview = decisionReview,
        decisionLater = decisionLater,
        supervision = Supervision(
            supervisor = supervisor,
            state = "user_check",
            reviews = listOf(TaskReview(at = createdAt, verdict = "accepted", note = "Ready to verify")),
        ),
    )

    @Test
    fun calmUserCheckAndColdPendingReviewRouteToVerifyOnly() {
        val noAsk = userCheckTodo("v-no-ask", createdAt = roundA)
        val doneAsk = userCheckTodo(
            "v-done-ask",
            ask = TodoAsk(outcome = "done", verdict = "Ready", askedAt = roundB),
            createdAt = roundB,
        )
        val emptyOutcomeAsk = userCheckTodo(
            "v-empty-outcome",
            ask = TodoAsk(outcome = "", verdict = "Please check", askedAt = roundA),
            createdAt = "2026-12-20T08:55:00Z",
        )
        val coldPendingReview = Todo(
            id = "v-cold-phase",
            title = "Cold pending review",
            origin = "main",
            createdAt = "2026-12-20T08:50:00Z",
            updatedAt = "2026-12-20T08:50:00Z",
            phase = CoreTaskPhase.PendingReview,
        )

        val todos = listOf(noAsk, doneAsk, emptyOutcomeAsk, coldPendingReview)
        val entries = assistantEntries("main", "main", todos, emptyList(), emptyList(), emptyList(), emptyList(), now)

        assertTrue(entries.needsYou.isEmpty())
        assertTrue(entries.running.isEmpty())
        assertTrue(entries.parked.isEmpty())
        assertTrue(entries.shelved.isEmpty())
        assertTrue(entries.finished.isEmpty())
        assertEquals(
            setOf("task:v-no-ask", "task:v-done-ask", "task:v-empty-outcome", "task:v-cold-phase"),
            entries.verify.map { it.key }.toSet(),
        )

        // TrayNeedsYou count excludes calm verifications so Needs you stays at zero.
        val needs = trayNeedsYou("main", entries, emptyList(), emptyList(), groupByOrigin = false)
        assertEquals(0, needs.count)
    }

    @Test
    fun escalatedUserCheckLiveAgentAskAndDeliveryHoldStayInNeedsYou() {
        val decide = userCheckTodo(
            "u-decide",
            ask = TodoAsk(outcome = "decide", verdict = "Pick one", askedAt = roundB),
        )
        val cannot = userCheckTodo(
            "u-cannot",
            ask = TodoAsk(outcome = "cannot", verdict = "Blocked", askedAt = roundB),
        )
        val question = userCheckTodo(
            "u-question",
            ask = TodoAsk(verdict = "Ready", askedAt = roundB, question = "Which environment?"),
        )
        val options = userCheckTodo(
            "u-options",
            ask = TodoAsk(verdict = "Ready", askedAt = roundB, options = listOf(TodoDecisionOption(label = "Prod"))),
        )
        val deliveryHold = userCheckTodo(
            "u-delivery",
            delivery = TodoDelivery(state = "pr", unblock = "user", at = roundB),
        )
        val liveAgent = TodoAgent("box", "agent-1", linkedAt = roundA)
        val liveAskTodo = userCheckTodo("u-live-ask", agents = listOf(liveAgent))
        val session = Session(
            machineId = "box",
            sessionId = "agent-1",
            title = "Worker",
            state = "needs_you",
            status = "blocked",
            updatedAt = roundB,
        )
        val interaction = Interaction(
            id = "ix-1",
            machineId = "box",
            sessionId = "agent-1",
            kind = "permission",
            createdAt = roundB,
        )
        val calm = userCheckTodo("v-calm", ask = TodoAsk(outcome = "done", verdict = "Done", askedAt = roundA))

        val todos = listOf(decide, cannot, question, options, deliveryHold, liveAskTodo, calm)
        val entries = assistantEntries("main", "main", todos, listOf(session), listOf(interaction), emptyList(), emptyList(), now)

        assertEquals(listOf("task:v-calm"), entries.verify.map { it.key })
        assertEquals(
            setOf("task:u-decide", "task:u-cannot", "task:u-question", "task:u-options", "task:u-delivery", "task:u-live-ask"),
            entries.needsYou.map { it.key }.toSet(),
        )
        assertNoBucketOverlap(entries)
    }

    @Test
    fun dismissedOrDeferredUserCheckIsHiddenAndFoldsActiveAgent() {
        val worker = TodoAgent("box", "worker-deferred", linkedAt = roundA)
        val dismissed = userCheckTodo(
            "v-dismissed",
            ask = TodoAsk(outcome = "done", verdict = "Done", askedAt = roundA),
            decisionReview = DecisionReview(reviewAt = roundA, dismissalId = "dismiss-1"),
            agents = listOf(worker),
        )
        val deferred = userCheckTodo(
            "v-deferred",
            ask = TodoAsk(outcome = "done", verdict = "Done", askedAt = roundB),
            decisionLater = TodoDecisionLater(roundAt = roundB, laterUntil = "2026-12-21T09:00:00Z"),
            createdAt = roundB,
        )
        val session = Session(
            machineId = "box",
            sessionId = "worker-deferred",
            title = "Worker",
            state = "working",
            status = "working",
            updatedAt = roundA,
        )

        val entries = assistantEntries("main", "main", listOf(dismissed, deferred), listOf(session), emptyList(), emptyList(), emptyList(), now)
        assertTrue(entries.verify.isEmpty())
        assertTrue(entries.needsYou.isEmpty())
        assertTrue(entries.running.isEmpty())
    }

    @Test
    fun calmUserCheckParentDoesNotHideUrgentChildDecision() {
        val parent = userCheckTodo("t-parent", ask = TodoAsk(outcome = "done", verdict = "Ready", askedAt = roundA))
        val child = Todo(
            id = "t-child",
            title = "Child needs decision",
            origin = "main",
            partOf = "t-parent",
            createdAt = roundB,
            updatedAt = roundB,
            supervision = Supervision(supervisor = "main", state = "needs_user"),
            ask = TodoAsk(outcome = "decide", verdict = "Confirm migration", askedAt = roundB),
        )

        assertFalse(parent.todoHasOpenDecision())
        val entries = assistantEntries("main", "main", listOf(parent, child), emptyList(), emptyList(), emptyList(), emptyList(), now)
        assertEquals(listOf("task:t-child"), entries.needsYou.map { it.key })
        assertEquals(listOf("task:t-parent"), entries.verify.map { it.key })
        assertNoBucketOverlap(entries)
    }

    @Test
    fun calmUserCheckParentWithLegacyNeedsYouProjectionDoesNotHideUrgentChild() {
        val legacyViewParent = userCheckTodo("t-parent-view", ask = TodoAsk(outcome = "done", verdict = "Ready", askedAt = roundA))
            .copy(
                view = TodoSummary(
                    phase = TodoPhase.NeedsYou,
                    section = TodoListSection.NeedsYou,
                    reason = TodoReason.Verify,
                ),
            )
        val viewChild = Todo(
            id = "t-child-view",
            title = "Child under legacy view parent",
            origin = "main",
            partOf = "t-parent-view",
            createdAt = roundB,
            updatedAt = roundB,
            supervision = Supervision(supervisor = "main", state = "needs_user"),
            ask = TodoAsk(outcome = "decide", verdict = "Approve deploy", askedAt = roundB),
        )
        val legacyPhaseParent = userCheckTodo("t-parent-phase", ask = TodoAsk(outcome = "done", verdict = "Ready", askedAt = roundA))
            .copy(phase = CoreTaskPhase.NeedsYou)
        val phaseChild = Todo(
            id = "t-child-phase",
            title = "Child under legacy phase parent",
            origin = "main",
            partOf = "t-parent-phase",
            createdAt = roundB,
            updatedAt = roundB,
            supervision = Supervision(supervisor = "main", state = "needs_user"),
            ask = TodoAsk(outcome = "decide", verdict = "Approve cutover", askedAt = roundB),
        )

        val entries = assistantEntries(
            conversation = "main",
            main = "main",
            todos = listOf(legacyViewParent, viewChild, legacyPhaseParent, phaseChild),
            sessions = emptyList(),
            interactions = emptyList(),
            plans = emptyList(),
            feed = emptyList(),
            now = now,
        )
        assertEquals(setOf("task:t-child-view", "task:t-child-phase"), entries.needsYou.map { it.key }.toSet())
        assertEquals(setOf("task:t-parent-view", "task:t-parent-phase"), entries.verify.map { it.key }.toSet())
        assertNoBucketOverlap(entries)
    }

    @Test
    fun acceptAllBatchBuildsFromVerifyEntriesOnlyInMain() {
        val v1 = userCheckTodo("v1", ask = TodoAsk(outcome = "done", verdict = "Ready", askedAt = roundA))
        val v2 = userCheckTodo("v2", ask = null, createdAt = roundB)
        val entries = assistantEntries("main", "main", listOf(v1, v2), emptyList(), emptyList(), emptyList(), emptyList(), now)

        assertNull(acceptAllVerificationsBatchForTasks("side", "main", entries.verify))
        assertNull(acceptAllVerificationsBatchForTasks("main", "main", entries.verify.take(1)))

        val batch = acceptAllVerificationsBatchForTasks("main", "main", entries.verify)
        assertNotNull(batch)
        assertEquals(2, batch!!.count)
        assertEquals(
            setOf(AcceptVerificationItem("v1", roundA), AcceptVerificationItem("v2", null)),
            batch.items.toSet(),
        )
    }

    private fun assertNoBucketOverlap(entries: AssistantEntries) {
        val keys = entries.needsYou.map { it.key } +
            entries.verify.map { it.key } +
            entries.running.map { it.key } +
            entries.parked.map { it.key } +
            entries.shelved.map { it.key } +
            entries.finished.map { it.key }
        assertEquals("Every task must appear in at most one tray bucket", keys.size, keys.toSet().size)
    }
}
