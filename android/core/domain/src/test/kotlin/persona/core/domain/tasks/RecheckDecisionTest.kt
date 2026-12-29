package persona.core.domain.tasks

import java.time.Instant
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Supervision
import persona.core.contracts.Todo
import persona.core.contracts.TodoAsk
import persona.core.contracts.generated.CoreTaskNeeds
import persona.core.contracts.generated.CoreTaskNeedsKind
import persona.core.contracts.generated.CoreTaskPhase
import persona.core.contracts.generated.OwnerAsk
import persona.core.contracts.generated.TodoListSection
import persona.core.contracts.generated.TodoPhase
import persona.core.contracts.generated.TodoReason
import persona.core.contracts.generated.TodoSummary

class RecheckDecisionTest {
    private val at = "2026-12-26T07:35:22Z"
    private val now = Instant.parse("2026-12-26T08:00:00Z").toEpochMilli()

    private fun decisionTodo(
        id: String = "t1",
        freshness: String? = "recheck",
        view: TodoSummary? = TodoSummary(
            phase = TodoPhase.NeedsYou,
            section = TodoListSection.NeedsYou,
            reason = TodoReason.OwnerDecides,
            since = at,
            rank = 0,
            asks = listOf(OwnerAsk(id = "ask-1", kind = "decision", home = "todo")),
        ),
        askPending: Boolean? = true,
        needs: CoreTaskNeeds? = CoreTaskNeeds(CoreTaskNeedsKind.Decision, at),
        ask: TodoAsk? = TodoAsk(outcome = "decide", verdict = "Choose", askedAt = at, question = "Continue?"),
        supervision: Supervision? = Supervision(supervisor = "main", state = "needs_user"),
    ): Todo = Todo(
        id = id,
        title = "Decision",
        origin = "main",
        directionId = "main",
        effectiveDirectionId = "main",
        createdAt = at,
        updatedAt = at,
        phase = CoreTaskPhase.NeedsYou,
        freshness = freshness,
        askPending = askPending,
        needs = needs,
        ask = ask,
        supervision = supervision,
        view = view,
    )

    private fun count(todo: Todo): Int {
        val entries = assistantEntries(
            "main", "main", listOf(todo), emptyList(), emptyList(), emptyList(), emptyList(), now,
        )
        return trayNeedsYou("main", entries, emptyList(), emptyList(), groupByOrigin = false).count
    }

    @Test fun syntheticNarrowViewUsesNeedsDecisionFallback() {
        val synthetic = decisionTodo(
            id = "t_synthetic",
            view = TodoSummary(phase = TodoPhase.NeedsYou, section = TodoListSection.NeedsYou),
            askPending = true,
            needs = CoreTaskNeeds(CoreTaskNeedsKind.Decision, at),
            ask = null,
            supervision = null,
        )
        assertFalse(isKnownTodoView(synthetic.view))
        assertTrue(synthetic.recheckDecision())
        assertEquals(0, count(synthetic))

        val nonDecision = synthetic.copy(
            id = "t_non_decision",
            askPending = false,
            needs = CoreTaskNeeds(CoreTaskNeedsKind.Unknown("failed_start"), at),
        )
        assertFalse(nonDecision.recheckDecision())
    }

    @Test fun knownServerViewRejectsNonDecisionReasonAndAsks() {
        val base = decisionTodo(id = "t_known")
        assertTrue(base.recheckDecision())

        assertFalse(base.copy(view = base.view!!.copy(reason = TodoReason.FailedStart)).recheckDecision())
        assertFalse(base.copy(view = base.view!!.copy(reason = TodoReason.Verify)).recheckDecision())
        assertFalse(
            base.copy(
                view = base.view!!.copy(asks = listOf(OwnerAsk(id = "ask-q", kind = "question", home = "todo"))),
            ).recheckDecision(),
        )
        assertFalse(
            base.copy(
                view = base.view!!.copy(asks = listOf(OwnerAsk(id = "ask-s", kind = "decision", home = "session"))),
            ).recheckDecision(),
        )
        assertTrue(base.copy(view = base.view!!.copy(reason = TodoReason.CanWait)).recheckDecision())
    }

    @Test fun recheckRecoveryRestoresCounting() {
        val recheck = decisionTodo(id = "t_recover", freshness = "recheck")
        assertTrue(recheck.recheckDecision())
        assertEquals(0, count(recheck))

        val current = recheck.copy(freshness = "current")
        assertFalse(current.recheckDecision())
        assertEquals(1, count(current))
    }
}
