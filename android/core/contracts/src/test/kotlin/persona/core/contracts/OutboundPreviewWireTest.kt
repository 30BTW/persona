package persona.core.contracts

import kotlinx.serialization.encodeToString
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/** P0-01: Android decodes the canonical additive `message_preview` and ignores unknown/legacy payload shapes. */
class OutboundPreviewWireTest {
    @Test
    fun interactionDecodesFullMessagePreviewAdditively() {
        val raw = """
            {
              "id": "ix-preview",
              "machine_id": "m1",
              "session_id": "s1",
              "kind": "permission",
              "tool_name": "lark_send",
              "outward_write": true,
              "requires_review": false,
              "message_preview": {
                "target_name": "Ops room",
                "target_id": "oc_ops",
                "target_kind": "group",
                "mentions": ["Alice", "Bob"],
                "body": "Ship the release on Friday.\nThanks!",
                "truncated": true,
                "channel": "message_send",
                "operation": "send",
                "subject": "Release",
                "reply_to": "om_1",
                "reply_preview": {"sender": "Ops", "text": "Quoted original"},
                "body_format": "markdown",
                "body_sha256": "a7173d6f2f27a86bc92ace6e12ededf9407587403158f09a72c81ddfb7aa0c5d",
                "sender_key": "larkcli:bot",
                "sender_label": "Persona Bot",
                "sender_identity": "bot",
                "attachments": ["report.pdf", "budget.xlsx"],
                "editable": true,
                "original_runes": 8001,
                "truncation_reason": "preview_cap",
                "future_server_field": {"ignored": true}
              }
            }
        """.trimIndent()
        val ix = JsonCodec.decodeFromString<Interaction>(raw)
        val preview = ix.messagePreview!!
        assertEquals("Ops room", preview.targetName)
        assertEquals("oc_ops", preview.targetId)
        assertEquals("group", preview.targetKind)
        assertEquals(listOf("Alice", "Bob"), preview.mentions)
        assertEquals("Ship the release on Friday.\nThanks!", preview.body)
        assertEquals(true, preview.truncated)
        assertEquals("message_send", preview.channel)
        assertEquals("send", preview.operation)
        assertEquals("Release", preview.subject)
        assertEquals("om_1", preview.replyTo)
        assertEquals("Ops", preview.replyPreview?.sender)
        assertEquals("Quoted original", preview.replyPreview?.text)
        assertEquals("markdown", preview.bodyFormat)
        assertEquals("a7173d6f2f27a86bc92ace6e12ededf9407587403158f09a72c81ddfb7aa0c5d", preview.bodySha256)
        assertEquals("larkcli:bot", preview.senderKey)
        assertEquals("Persona Bot", preview.senderLabel)
        assertEquals("bot", preview.senderIdentity)
        assertEquals(listOf("report.pdf", "budget.xlsx"), preview.attachments)
        assertEquals(true, preview.editable)
        assertEquals(8001, preview.originalRunes)
        assertEquals("preview_cap", preview.truncationReason)

        val wire = JsonCodec.encodeToString(ix)
        assertTrue(wire, wire.contains(""""message_preview":"""))
        assertEquals(ix, JsonCodec.decodeFromString<Interaction>(wire))
    }

    @Test
    fun minimalMessagePreviewDecodesWithNullDefaultsAndUnknownKeysIgnored() {
        val raw = """
            {"id":"ix-min","kind":"permission",
             "message_preview":{"body":"Hello","unknown_reason":"x","future_list":[1,2]}}
        """.trimIndent()
        val ix = JsonCodec.decodeFromString<Interaction>(raw)
        val preview = ix.messagePreview!!
        assertEquals("Hello", preview.body)
        assertNull(preview.targetName)
        assertNull(preview.mentions)
        assertNull(preview.truncated)
        assertNull(preview.replyPreview)
        assertNull(preview.attachments)
        assertNull(preview.originalRunes)
        assertNull(preview.truncationReason)
    }

    @Test
    fun legacyHubPayloadWithoutMessagePreviewDecodesUnchanged() {
        val old = JsonCodec.decodeFromString<Interaction>(
            """{"id":"ix-old","machine_id":"m1","session_id":"s1","kind":"permission","tool_name":"Bash","summary":"Run tests"}""",
        )
        assertNull(old.messagePreview)
        assertFalse(JsonCodec.encodeToString(old).contains("message_preview"))
    }

    @Test
    fun malformedMessagePreviewDoesNotDiscardInteraction() {
        val malformed = """{"id":"ix-bad","kind":"permission","message_preview":"invalid"}"""
        val ix = JsonCodec.decodeFromString<Interaction>(malformed)
        assertEquals("ix-bad", ix.id)
        assertNull(ix.messagePreview)
    }

    @Test
    fun degradedPreviewChannelIsClientOnlyAndNeverSerialized() {
        val ix = Interaction(
            id = "ix-transient",
            kind = "permission",
            degradedPreviewChannel = "message_send",
        )
        val wire = JsonCodec.encodeToString(ix)
        assertFalse(wire, wire.contains("degraded"))
        assertFalse(wire, wire.contains("message_send"))
        val decoded = JsonCodec.decodeFromString<Interaction>(wire)
        assertEquals("ix-transient", decoded.id)
        assertNull(decoded.degradedPreviewChannel)
        assertEquals("message_send", ix.degradedPreviewChannel)
    }
}
