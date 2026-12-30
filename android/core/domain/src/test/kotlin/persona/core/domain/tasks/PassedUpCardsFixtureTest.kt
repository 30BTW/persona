package persona.core.domain.tasks

import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.decodeFromJsonElement
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Test
import org.junit.runner.RunWith
import org.junit.runners.Parameterized
import persona.core.contracts.Interaction
import persona.core.contracts.JsonCodec
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.domain.FixtureReader
import persona.core.domain.sort.AgentPreferences

/** Where a card passed up to the owner is listed, against spec/fixtures/passed-up-cards, which the web app reads too. */
@RunWith(Parameterized::class)
class PassedUpCardsFixtureTest(private val name: String, private val fixture: FixtureReader.Case) {
    @Test fun lists() {
        val input = fixture.value.getValue("input").jsonObject
        val expected = fixture.value.getValue("expected").jsonObject
        val main = input.text("main")
        val manager = input.text("manager")
        val sessions = input.getValue("sessions").jsonArray.map { JsonCodec.decodeFromJsonElement<Session>(it) }
        val mutes = input["mutes"]?.jsonObject.let { AgentPreferences(it.list("spaces"), it.list("sessions"), it.list("allowed").toSet()) }
        val cards = input.getValue("interactions").jsonArray.map { JsonCodec.decodeFromJsonElement<Interaction>(it) }

        fun own(conversation: String): List<String> {
            val isMain = conversation == main
            val passedUpFrom = if (!isMain) PassedUpFrom() else passedUpFrom(otherConversations(sessions, main, manager, manager), sessions, SessionKey("hub", main), mutes)
            val requests = trayRequests(SessionKey("hub", conversation), cards, sessions, emptySet(), manager, manager,
                includeSessionlessOwnerCards = isMain, passedUpFrom = passedUpFrom)
            val entries = assistantEntries(conversation, main, emptyList(), sessions, requests, emptyList(), emptyList(), now = 0L)
            val needs = trayNeedsYou(conversation, entries, requests, emptyList(), groupByOrigin = isMain,
                includeSessionlessOwnerCards = isMain, passedUpFrom = passedUpFrom)
            assertEquals(name, needs.own.size, needs.count)
            return needs.own.map { it.id }
        }
        assertEquals(name, expected.ids("main"), own(main))
        assertEquals(name, expected.ids("lead"), own(input.text("lead")))
    }

    private fun JsonObject.text(key: String) = getValue(key).jsonPrimitive.content
    private fun JsonObject?.list(key: String) = this?.get(key)?.jsonArray.orEmpty().map { it.jsonPrimitive.content }
    private fun JsonObject.ids(key: String) = getValue(key).jsonArray.map { it.jsonPrimitive.content }

    companion object {
        @JvmStatic @Parameterized.Parameters(name = "{0}")
        fun cases(): List<Array<Any>> = FixtureReader.read("passed-up-cards").map {
            arrayOf(it.value.getValue("name").jsonPrimitive.content, it)
        }
    }
}
