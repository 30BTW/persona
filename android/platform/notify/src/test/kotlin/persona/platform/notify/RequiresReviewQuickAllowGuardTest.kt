package persona.platform.notify

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.FleetItem
import persona.core.contracts.FleetState
import persona.core.contracts.Interaction
import persona.core.contracts.JsonCodec
import persona.core.contracts.api.ConnectionState

/**
 * #28614: a `requires_review` tone proposal must not expose a one-tap Allow on the notification action or the
 * ongoing lock-screen status; Deny stays. The same card without the flag keeps its quick Allow.
 */
class RequiresReviewQuickAllowGuardTest {
    private val toneCard: Interaction = JsonCodec.decodeFromString(
        """{"id":"ix_tone_proposal_1","machine_id":"m1","session_id":"s1","kind":"permission",
           "tool_name":"persona_settings","summary":"Tone proposal: warmer greeting",
           "requires_review":true}""",
    )

    private val ordinaryCard: Interaction = JsonCodec.decodeFromString(
        """{"id":"ix_perm_1","machine_id":"m1","session_id":"s1","kind":"permission",
           "tool_name":"Bash","summary":"Run tests"}""",
    )

    private fun fleetFor(card: Interaction) = FleetState(
        phase = "needsYou",
        needsYou = 1,
        items = listOf(
            FleetItem(id = "m1/s1", title = "Session", kind = "permission", interaction = card.id),
        ),
    )

    @Test
    fun notificationHidesAllowForRequiresReviewCardButKeepsDeny() {
        assertEquals(listOf("deny"), NotificationPolicy.actions(toneCard).map { it.key })
        assertNull(NotificationPolicy.resolution(toneCard, "allow", null))
        assertEquals(false, NotificationPolicy.resolution(toneCard, "deny", null)?.allow)
    }

    @Test
    fun ongoingStatusOmitsQuickAllowForRequiresReviewCard() {
        val status = OngoingStatus.from(
            state = ConnectionState.Online,
            fleet = fleetFor(toneCard),
            pending = listOf(toneCard),
        )
        val keys = status.action?.buttons?.mapNotNull { it.key }.orEmpty()
        assertEquals(listOf("deny"), keys)
        assertTrue("allow" !in keys)
    }

    @Test
    fun ordinaryCardKeepsNotificationAndOngoingAllow() {
        assertEquals(listOf("deny", "allow"), NotificationPolicy.actions(ordinaryCard).map { it.key })
        assertEquals(true, NotificationPolicy.resolution(ordinaryCard, "allow", null)?.allow)

        val status = OngoingStatus.from(
            state = ConnectionState.Online,
            fleet = fleetFor(ordinaryCard),
            pending = listOf(ordinaryCard),
        )
        val keys = status.action?.buttons?.mapNotNull { it.key }.orEmpty()
        assertTrue(keys.contains("allow"))
    }
}
