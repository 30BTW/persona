package persona.core.domain.tasks

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Test
import persona.core.contracts.DecisionReview
import persona.core.contracts.JsonCodec
import persona.core.contracts.Todo
import persona.core.contracts.TodoAsk
import persona.core.contracts.TodoDecisionLater

/**
 * The hub's deferred decision matches its round by instant across timestamp offsets (U8-SUPPRESSED-ZERO): a
 * `decision_later.round_at` with an offset still suppresses the same round encoded in UTC and vice versa.
 */
class AssistantEntriesDecisionLaterTest {
    private fun todo(
        ask: TodoAsk? = null,
        review: DecisionReview? = null,
        later: TodoDecisionLater? = null,
    ) = Todo(id = "task", title = "Deferred", ask = ask, decisionReview = review, decisionLater = later)

    @Test fun decodedOffsetRoundAtNormalizesAndMatchesZuluAsk() {
        val decoded = JsonCodec.decodeFromString(
            Todo.serializer(),
            """{
              "id":"task","title":"Deferred",
              "ask":{"outcome":"decide","asked_at":"2026-12-21T02:00:00Z","verdict":"Choose"},
              "decision_later":{"round_at":"2026-12-21T10:00:00+08:00","later_until":"2026-12-21T20:00:00+08:00","receipt":"r1"}
            }""".trimIndent(),
        )
        assertEquals("2026-12-21T02:00:00Z", decoded.decisionLater?.roundAt)
        assertEquals("2026-12-21T12:00:00Z", decoded.decisionLater?.laterUntil)
        assertEquals("r1", decoded.activeDecisionLater()?.receipt)
    }

    @Test fun decodedZuluRoundAtMatchesOffsetAskAndReview() {
        val offsetAsk = JsonCodec.decodeFromString(
            Todo.serializer(),
            """{"id":"task","title":"Deferred","ask":{"outcome":"decide","asked_at":"2026-12-21T10:00:00+08:00","verdict":"Choose"},"decision_later":{"round_at":"2026-12-21T02:00:00Z","receipt":"r1"}}""",
        )
        assertEquals("2026-12-21T02:00:00Z", offsetAsk.ask?.askedAt)
        assertEquals("r1", offsetAsk.activeDecisionLater()?.receipt)

        val reviewOnly = JsonCodec.decodeFromString(
            Todo.serializer(),
            """{"id":"task","title":"Deferred","decision_review":{"review_at":"2026-12-21T10:00:00+08:00"},"decision_later":{"round_at":"2026-12-21T02:00:00Z","receipt":"r2"}}""",
        )
        assertEquals("2026-12-21T02:00:00Z", reviewOnly.decisionReview?.reviewAt)
        assertEquals("r2", reviewOnly.activeDecisionLater()?.receipt)
    }

    @Test fun inMemoryRoundsCompareAsInstantsAcrossOffsets() {
        // Ask at 10:00+08:00 (02:00Z) with a UTC round, and the reverse: both are the same instant.
        val offsetAsk = todo(
            ask = TodoAsk(outcome = "decide", verdict = "Choose", askedAt = "2026-12-21T10:00:00+08:00"),
            later = TodoDecisionLater(roundAt = "2026-12-21T02:00:00Z", receipt = "r1"),
        )
        assertEquals("r1", offsetAsk.activeDecisionLater()?.receipt)

        val offsetRound = todo(
            ask = TodoAsk(outcome = "decide", verdict = "Choose", askedAt = "2026-12-21T02:00:00Z"),
            later = TodoDecisionLater(roundAt = "2026-12-21T10:00:00+08:00", receipt = "r2"),
        )
        assertEquals("r2", offsetRound.activeDecisionLater()?.receipt)

        val offsetReview = todo(
            review = DecisionReview(reviewAt = "2026-12-21T10:00:00+08:00"),
            later = TodoDecisionLater(roundAt = "2026-12-21T02:00:00Z", receipt = "r3"),
        )
        assertEquals("r3", offsetReview.activeDecisionLater()?.receipt)
    }

    @Test fun aDifferentRoundIsNotSuppressed() {
        val laterSubsecond = todo(
            ask = TodoAsk(outcome = "decide", verdict = "Choose", askedAt = "2026-12-21T02:00:00.000000002Z"),
            later = TodoDecisionLater(roundAt = "2026-12-21T02:00:00.000000001Z", receipt = "old"),
        )
        assertNull(laterSubsecond.activeDecisionLater())

        val previousDay = todo(
            review = DecisionReview(reviewAt = "2026-12-21T02:00:00Z"),
            later = TodoDecisionLater(roundAt = "2026-12-20T02:00:00Z", receipt = "old"),
        )
        assertNull(previousDay.activeDecisionLater())
    }

    @Test fun dismissalTakesPriorityAndUnparseableRoundsFallBackToRawEquality() {
        val dismissed = todo(
            ask = TodoAsk(outcome = "decide", verdict = "Choose", askedAt = "2026-12-21T02:00:00Z"),
            review = DecisionReview(reviewAt = "2026-12-21T02:00:00Z", dismissalId = "d1"),
            later = TodoDecisionLater(roundAt = "2026-12-21T02:00:00Z", receipt = "r1"),
        )
        assertNull(dismissed.activeDecisionLater())

        val legacyMatch = todo(
            ask = TodoAsk(outcome = "decide", verdict = "Choose", askedAt = "legacy-round"),
            later = TodoDecisionLater(roundAt = "legacy-round", receipt = "legacy"),
        )
        assertNotNull(legacyMatch.activeDecisionLater())

        val legacyMismatch = todo(
            ask = TodoAsk(outcome = "decide", verdict = "Choose", askedAt = "legacy-round"),
            later = TodoDecisionLater(roundAt = "legacy-other", receipt = "legacy"),
        )
        assertNull(legacyMismatch.activeDecisionLater())
    }
}
