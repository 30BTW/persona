package persona.feature.chat

import android.content.Context
import androidx.test.core.app.ApplicationProvider
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config
import persona.core.contracts.SessionKey

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35])
class DecisionCardShownStoreTest {
    private lateinit var context: Context

    @Before fun setUp() {
        context = ApplicationProvider.getApplicationContext()
        context.getSharedPreferences(DECISION_SHOWN_PREFS, Context.MODE_PRIVATE).edit().clear().commit()
    }

    @After fun tearDown() {
        context.getSharedPreferences(DECISION_SHOWN_PREFS, Context.MODE_PRIVATE).edit().clear().commit()
    }

    @Test fun shownCardsArePerSessionAndPersistAcrossInstances() {
        val first = SessionKey("box", "one")
        val second = SessionKey("box", "two")
        val store = DecisionCardShownStore(context)
        assertEquals(listOf("a", "b"), store.unshown(first, listOf("a", "b")))

        store.markShown(first, listOf("a"))

        val reloaded = DecisionCardShownStore(context)
        assertEquals(listOf("b"), reloaded.unshown(first, listOf("a", "b")))
        assertEquals(listOf("a"), reloaded.unshown(second, listOf("a")))
    }

    @Test fun cardHistoryKeepsTheNewestIdsPastItsLimit() {
        val session = SessionKey("box", "one")
        val ids = (1..(DECISION_SHOWN_CARD_LIMIT + 5)).map { "card-$it" }
        val store = DecisionCardShownStore(context)

        store.markShown(session, ids)

        assertEquals(ids.take(5), store.unshown(session, ids))
        assertTrue(store.unshown(session, ids.drop(5)).isEmpty())
        // The trimmed history is what a new store instance reads after recreation.
        assertEquals(ids.take(5), DecisionCardShownStore(context).unshown(session, ids))
    }

    @Test fun leastRecentlyShownSessionsAreEvictedPastTheSessionLimit() {
        val sessions = (1..(DECISION_SHOWN_SESSION_LIMIT + 5)).map { SessionKey("box", "session-$it") }
        val store = DecisionCardShownStore(context)

        sessions.forEach { store.markShown(it, listOf("card")) }

        sessions.take(5).forEach { session ->
            assertEquals(listOf("card"), store.unshown(session, listOf("card")))
        }
        sessions.drop(5).forEach { session ->
            assertTrue(store.unshown(session, listOf("card")).isEmpty())
        }
    }
}
