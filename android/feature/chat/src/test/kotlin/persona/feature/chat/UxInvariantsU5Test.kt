package persona.feature.chat

import com.mikepenz.markdown.model.parseMarkdown
import com.mikepenz.markdown.model.State as MarkdownResult
import java.io.File
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.JsonCodec
import persona.core.designsystem.PersonaGfmFlavourDescriptor
import persona.core.domain.views.AssistantCards
import persona.core.domain.views.AssistantFences
import persona.core.domain.views.ViewExpr

/**
 * Wave 1 B4c (#40625) Android U5 coverage: "Streaming Markdown and cards."
 *
 * Replays every input in spec/fixtures/stream-chunks/split.json through Android's real streaming Markdown
 * (ChatMarkdownStream + PersonaGfmFlavourDescriptor), proving incomplete prefixes, unclosed code fences and CRLF /
 * indentation inputs parse without crashing and without swallowing the reply. Card fences, fallback extraction and
 * ViewExpr evaluation are bounded and always degrade to the fallback on malformed or oversized input.
 *
 * Single-tilde Markdown is already replayed from spec/fixtures/markdown/strikethrough.json by
 * PersonaMarkdownFlavourTest in :core:designsystem.
 */
class UxInvariantsU5Test {
    private fun repoRoot(): File {
        val configured = System.getProperty("persona.repo.root")?.takeIf(String::isNotBlank)?.let(::File)
        if (configured != null && configured.isDirectory) return configured
        return generateSequence(File("").absoluteFile) { it.parentFile }
            .firstOrNull { File(it, ".git").exists() && File(it, "android").isDirectory }
            ?: error("Cannot locate the repository root; set persona.repo.root")
    }

    private fun parseWhole(text: String) = parseMarkdown(text, flavour = PersonaGfmFlavourDescriptor())

    private fun compileWhole(source: String, streaming: Boolean = false): List<ChatMarkdownBlock> {
        val result = parseWhole(source) as? MarkdownResult.Success ?: return emptyList()
        return compileChatMarkdownBlocks(result.node.children, source, result.referenceLinkHandler, streaming = streaming)
    }

    private fun renderedSource(block: ChatMarkdownBlock): String = when (val content = block.content) {
        is ChatMarkdownBlockContent.Formatted -> content.source
        is ChatMarkdownBlockContent.Fenced -> content.fence.code
        is ChatMarkdownBlockContent.Indented -> content.code
        is ChatMarkdownBlockContent.Card -> content.fence.raw
    }

    private fun streamFixtureCases(): List<JsonObject> {
        val file = File(repoRoot(), "spec/fixtures/stream-chunks/split.json")
        assertTrue("the checked-in stream fixture is required", file.isFile)
        val document = JsonCodec.parseToJsonElement(file.readText()).jsonObject
        assertEquals(1, document.getValue("schema_version").jsonPrimitive.content.toInt())
        assertEquals("stream_chunks_split", document.getValue("operation").jsonPrimitive.content)
        val cases = document.getValue("cases") as JsonArray
        assertTrue("the stream fixture has cases", cases.isNotEmpty())
        return cases.map { it.jsonObject }
    }

    @Test fun everyStreamFixtureInputParsesAtIncompletePrefixesAndUnclosedFencesDegradeSafely() {
        val cases = streamFixtureCases()
        for (case in cases) {
            val name = case.getValue("name").jsonPrimitive.content
            val text = case.getValue("input").jsonObject.getValue("text").jsonPrimitive.content
            val whole = compileWhole(text, streaming = true)
            val stream = ChatMarkdownStream(::parseWhole)
            var previous: ChatMarkdownStep? = null
            // Walk the text in deterministic increments; every prefix must compile and the full text must equal a
            // whole parse, so an incomplete fence or partial token never drops earlier or later reply content.
            val cuts = buildSet {
                add(0); add(text.length)
                var at = 0
                while (at < text.length) { at = (at + 7).coerceAtMost(text.length); add(at) }
                text.forEachIndexed { index, ch -> if (ch == '\n') add(index + 1) }
            }.sorted()
            for (cut in cuts) {
                val prefix = text.substring(0, cut)
                val step = stream.parse(prefix, streaming = true, previous = previous)
                assertEquals("$name prefix $cut blocks", compileWhole(prefix, streaming = true), step.render.blocks)
                previous = step
            }
            assertEquals("$name full text blocks", whole, stream.parse(text, streaming = true, previous = previous).render.blocks)

            if (name == "unclosed_fence_keeps_remainder_in_tail") {
                val fenced = whole.mapNotNull { (it.content as? ChatMarkdownBlockContent.Fenced)?.fence?.code }
                assertTrue("$name: the unterminated fence keeps the remainder: $fenced", fenced.any { "x" in it && "B" in it })
                assertTrue("$name: the text before the fence is preserved", whole.any { block ->
                    (block.content as? ChatMarkdownBlockContent.Formatted)?.source?.contains("A") == true
                })
            }
            if (name == "never_cuts_inside_code_fence") {
                val fenced = whole.mapNotNull { (it.content as? ChatMarkdownBlockContent.Fenced)?.fence?.code }
                assertTrue("$name: code content is preserved: $fenced", fenced.any { "let a = 1" in it && "let b = 2" in it })
            }
        }
    }

    @Test fun cardFencesFallbackAndExprEvaluationAreBoundedAndFailSafe() {
        val valid = """{"fallback":"Example","sections":[]}"""
        val many = (0..5).joinToString("\n") { i -> "```persona-view\n" + valid.replace("Example", "Card $i") + "\n```" }
        val fences = AssistantFences.blocks(many)
        assertEquals(6, fences.size)
        assertEquals(listOf(0, 1, 2, 3, 4, 5), fences.map { it.index })
        assertEquals("the UI parses at most this many cards per text", 3, AssistantFences.MostPerText)

        // Incomplete or malformed card JSON never parses as a card and always yields its fallback words when present.
        val incomplete = """{"fallback":"Partial fallback","sections":[{"items":[{"type":"te"""
        assertNull("incomplete JSON is not a card", AssistantCards.parse(incomplete))
        assertEquals("Partial fallback", AssistantFences.fallback(incomplete))
        assertNull("malformed non-JSON is not a card", AssistantCards.parse("<script>alert(1)</script>"))
        assertNull("malformed fallback is null", AssistantFences.fallback("<script>alert(1)</script>"))
        assertNull("blank fallback is rejected", AssistantFences.fallback("""{"fallback":"   ","sections":[]}"""))
        assertNull("card without fallback is rejected", AssistantCards.parse("""{"sections":[]}"""))

        // Oversized inputs are bounded: fallback <= 2000 code points, cards <= MostBytes, data model <= 32 KiB.
        val hugeFallback = "x".repeat(5000)
        assertEquals(2000, AssistantFences.fallback("""{"fallback":"$hugeFallback","sections":[]}""")!!.length)
        assertNull("oversized card is refused", AssistantCards.parse("""{"fallback":"${"x".repeat(AssistantCards.MostBytes)}","sections":[]}"""))
        val giantModel = JsonCodec.parseToJsonElement("""{"k":"${"y".repeat(ViewExpr.DataModelBytesMost + 1)}"}""") as JsonObject
        assertFalse("oversized data model is refused", ViewExpr.validateDataModel(giantModel))

        // Deep/wide expressions are refused by validation and evaluate to the supplied fallback without throwing.
        var deep = "1"
        repeat(20) { deep = """["add",1,$deep]""" }
        assertFalse(ViewExpr.validateExprCall(JsonCodec.parseToJsonElement("""{"${'$'}expr":$deep}""")))
        assertEquals("fallback", ViewExpr.evalString(JsonCodec.parseToJsonElement("""{"${'$'}expr":$deep}"""), emptyMap(), "fallback"))
        val wide = (1..500).joinToString(",") { "1" }
        assertFalse(ViewExpr.validateExprCall(JsonCodec.parseToJsonElement("""{"${'$'}expr":["add",$wide]}""")))
        assertEquals("fallback", ViewExpr.evalString(JsonCodec.parseToJsonElement("""{"${'$'}expr":["add",$wide]}"""), emptyMap(), "fallback"))

        // A large streaming reply with an unclosed persona-view fence parses only its tail while streaming and ends
        // at the same blocks as a whole parse; it never crashes or swallows the trailing words.
        var wholeParses = 0
        val counting = ChatMarkdownStream { text ->
            wholeParses++
            parseWhole(text)
        }
        val body = "## Section\n\nSome **bold** words and `code` here.\n\n".repeat(1200)
        val large = body + "```persona-view\n" + valid + "\n```\n\nTrailing words stay visible."
        var previous: ChatMarkdownStep? = null
        var parsedChars = 0L
        var end = 64
        while (end <= large.length) {
            val prefix = large.substring(0, end.coerceAtMost(large.length))
            val step = counting.parse(prefix, streaming = true, previous = previous)
            parsedChars += end.coerceAtMost(large.length) - if (step.render.whole) 0 else previous!!.continuation!!.boundary
            previous = step
            end += 64
        }
        val final = counting.parse(large, streaming = true, previous = previous)
        assertEquals(compileWhole(large), final.render.blocks)
        assertEquals("the streaming tail parse parses the whole text once", 1, wholeParses)
        assertTrue("incremental streaming work stays bounded: $parsedChars of ${large.length}", parsedChars < large.length * 2L)
        val rendered = final.render.blocks.map(::renderedSource)
        assertTrue(
            "the trailing reply is rendered from final blocks",
            rendered.any { it.contains("Trailing words stay visible.") },
        )
        assertNotNull(AssistantFences.blocks(large).singleOrNull { it.index == 0 })
    }

    @Test fun supervisionFallbackStripsInternalMarkersAndKeepsOwnerVisibleText() {
        val raw = "Supervision from an older hub\n<persona-supervision level=\"triage\" />\n" +
            "<persona-supervision-round />\nCheck the fictional task."
        val fallback = messageModel(raw).plain
        assertFalse("raw supervision marker never leaks in fallback rendering: $fallback", "persona-supervision" in fallback)
        assertTrue("owner-visible words before the markers stay", "Supervision from an older hub" in fallback)
        assertTrue("owner-visible words after the markers stay", "Check the fictional task." in fallback)

        val paired = "Before paired\n<persona-supervision level=\"triage\">internal frame</persona-supervision>\nAfter paired"
        val pairedFallback = messageModel(paired).plain
        assertFalse("paired supervision block never leaks: $pairedFallback", "persona-supervision" in pairedFallback)
        assertFalse("paired internal body never leaks: $pairedFallback", "internal frame" in pairedFallback)
        assertTrue("owner words around the paired block stay", "Before paired" in pairedFallback && "After paired" in pairedFallback)
    }
}
