package persona.spacepro

import java.io.File
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.ImagePayload
import persona.core.contracts.Injected
import persona.core.contracts.Item
import persona.core.contracts.JsonCodec
import persona.spacepro.state.OptimisticMessage
import persona.spacepro.state.OptimisticStatus
import persona.spacepro.state.SpatialParityCodecs
import persona.spacepro.state.SpatialTranscriptActionsModel.searchableSlicesForRows
import persona.spacepro.state.TranscriptRow
import persona.spacepro.state.projectTranscriptRows
import persona.spacepro.ui.TimelineListItem
import persona.spacepro.ui.TranscriptRowTextStabilizer
import persona.spacepro.ui.flattenTimelineItems

class SpaceProSupervisionTest {
    private val supervision = run {
        val fixture = generateSequence(File("").absoluteFile) { it.parentFile }
            .map { File(it, "spec/fixtures/chat-search/cases.json") }.first { it.isFile }
        val cases = JsonCodec.parseToJsonElement(fixture.readText()).jsonObject.getValue("cases").jsonArray
        val case = cases.single { it.jsonObject.getValue("name").jsonPrimitive.content == "injected_supervision" }
        JsonCodec.decodeFromJsonElement(Item.serializer(), case.jsonObject.getValue("item"))
    }

    @Test fun injectedSupervisionShowsOnlyTheEventLineBetweenOwnerAndReply() {
        val owner = Item("owner", 8, role = "user", kind = "text", text = "Check the agenda")
        val reply = Item("reply", 10, role = "assistant", kind = "text", text = "No events")
        val rows = projectTranscriptRows(listOf(owner, supervision, reply), emptyList())
        assertEquals(listOf(owner.id, supervision.id, reply.id), rows.map { it.stableId })
        assertEquals(listOf(owner.text, supervision.injected!!.line, reply.text),
            searchableSlicesForRows(rows).map { it.searchableText })
        val messages = rows.filterIsInstance<TranscriptRow.MessageRow>()
        assertEquals(listOf(owner.id, reply.id), messages.map { it.stableId })
        assertTrue(messages.first().isUser)
        assertFalse(messages.last().isUser)
        val timeline = flattenTimelineItems(rows).items
        assertEquals(rows.map { it.stableId }, timeline.map { it.key })
        assertFalse(timeline[1] is TimelineListItem.MessageSlice)
    }

    @Test fun missingLineNeverExposesThePromptOrMergesWorkAcrossTheEvent() {
        val call = Item("before", 8, role = "assistant", kind = "tool_use", toolName = "Calendar")
        val after = call.copy(id = "after", seq = 10)
        val event = supervision.copy(injected = Injected("system", "supervise", level = "user"))
        val rows = projectTranscriptRows(listOf(call, event, after), emptyList())
        assertEquals(listOf("tools-before", event.id, "tools-after"), rows.map { it.stableId })
        assertEquals(listOf(1, 1), rows.filterIsInstance<TranscriptRow.ToolGroupRow>().map { it.stepCount })
        assertTrue(rows.none { it is TranscriptRow.MessageRow })
        assertTrue(searchableSlicesForRows(rows).none { it.stableId == event.id })
    }

    @Test fun legacySupervisionAndAnOwnerPastingTheSameWordsStayDistinct() {
        val raw = "📋 督办：你派出去的任务有 2 个要你处理\n（这是 Persona 的督办消息）\n<persona-supervision level=\"triage\" />" // i18n-ignore: legacy hub template
        val legacy = Item("event", 1, role = "user", kind = "text", text = raw)
        val owner = legacy.copy(id = "owner", seq = 2, clientMsgId = "local")
        val history = SpatialParityCodecs.mergeSessionItems(emptyList(), listOf(legacy))
        val items = SpatialParityCodecs.mergeSessionItems(history, listOf(owner))
        val rows = projectTranscriptRows(items, emptyList())
        val message = rows.filterIsInstance<TranscriptRow.MessageRow>().single()
        assertTrue(message.isUser)
        assertEquals(owner.id, message.stableId)
        assertEquals(raw, message.text)
        assertEquals("督办：2 个派出去的任务要处理", searchableSlicesForRows(rows).first().searchableText) // i18n-ignore: legacy hub line

        // The hub can identify the same expanded item as our own send on a later summary page.
        val echo = legacy.copy(text = raw.take(10), fullSize = raw.length, clientMsgId = "mine")
        val replay = SpatialParityCodecs.mergeSessionItems(history, listOf(echo))
        val pending = OptimisticMessage("mine", raw, OptimisticStatus.Sending)
        val restored = projectTranscriptRows(replay, listOf(pending)).single() as TranscriptRow.MessageRow
        assertEquals(legacy.id, restored.stableId)
        assertTrue(restored.isUser)
        assertEquals(raw, restored.text)
    }

    @Test fun supervisionMarkersInTheDisplayLineAreRemovedWithoutDroppingTheWordsAroundThem() {
        val line = "Before<persona-supervision-round /> and <persona-supervision level=\"triage\">inner</persona-supervision>after"
        val event = supervision.copy(injected = supervision.injected!!.copy(line = line))
        val rows = projectTranscriptRows(listOf(event), emptyList())
        assertEquals("Before and after", searchableSlicesForRows(rows).single().searchableText)
    }

    @Test fun aScheduledFollowupKeepsItsOwnContent() {
        val followup = Injected("followup", "daily", line = "Morning check", detail = "Read the agenda")
        val item = Item("scheduled", 1, role = "user", kind = "text", text = followup.detail, injected = followup)
        val row = projectTranscriptRows(listOf(item), emptyList()).single() as TranscriptRow.MessageRow
        assertEquals(item.id, row.stableId)
        assertEquals(followup.detail, row.text)
        assertFalse(row.starEligible)
    }

    @Test fun aCorrectedEventCannotAbsorbAnOwnerPhotoOrReuseOldText() {
        val image = Item("photo", 10, role = "user", kind = "image", image = ImagePayload(mime = "image/png", lazy = true))
        val event = supervision.copy(text = "Private instructions\n<attached_images>\n/tmp/photo.png\n</attached_images>")
        val stabilizer = TranscriptRowTextStabilizer()
        stabilizer.stabilize(projectTranscriptRows(listOf(event.copy(injected = null)), emptyList()))
        val rows = stabilizer.stabilize(projectTranscriptRows(listOf(event, image), emptyList()))
        assertEquals(listOf(event.id, image.id), rows.map { it.stableId })
        assertEquals(listOf(image.id), (rows.last() as TranscriptRow.MessageRow).imageItemIds)
        assertEquals(event.injected!!.line, searchableSlicesForRows(rows).single().searchableText)
    }
}
