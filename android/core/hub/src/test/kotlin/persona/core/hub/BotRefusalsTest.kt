package persona.core.hub

import okhttp3.HttpUrl.Companion.toHttpUrl
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.Protocol
import okhttp3.Request
import okhttp3.Response
import okhttp3.ResponseBody.Companion.toResponseBody
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test
import persona.core.contracts.SessionKey

/** Whose chat a hub refused because its bot is handled in Orca only (#51008): the refusal names nobody, the request does. */
class BotRefusalsTest {
    private val blocked = """{"error":"This Bot is handled in Orca only.","code":"bot_blocked","retryable":false,"delivered":"none"}"""
    private fun refused(url: String, status: Int = 403, body: String = blocked): SessionKey? {
        val asked = url.toHttpUrl()
        val response = Response.Builder().request(Request.Builder().url(asked).build()).protocol(Protocol.HTTP_1_1).code(status).message("")
            .body(body.toResponseBody("application/json".toMediaType())).build()
        return refusedBotChat(asked, response).also { assertEquals("the caller still reads it", body, response.body!!.string()) }
    }

    @Test fun everyRequestForAChatNamesIt() {
        val chat = SessionKey("studio", "side/1")
        for (tail in listOf("/items?limit=50", "/messages", "/queue/send-now", "", "/files?name=a.png"))
            assertEquals(tail, chat, refused("https://hub.example/api/v1/sessions/studio/side%2F1$tail"))
        assertEquals("a hub under a path", chat, refused("https://hub.example/persona/api/v1/sessions/studio/side%2F1/items"))
    }

    @Test fun noOtherAnswerMeansIt() {
        val url = "https://hub.example/api/v1/sessions/studio/side/items"
        assertNull(refused(url, body = """{"error":"No","code":"forbidden"}"""))
        assertNull(refused(url, body = """{"error":"bot_blocked"}"""))
        assertNull(refused(url, body = "bot_blocked"))
        assertNull(refused(url, status = 404))
        assertNull(refused(url, status = 200))
        assertNull(refused("https://hub.example/api/v1/interactions/ix-1/resolve"))
        assertNull(refused("https://hub.example/api/v1/agents/sessions/bot_a:endpoint/chats"))
        assertNull(refused("https://hub.example/api/v1/sessions"))
    }
}
