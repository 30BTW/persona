package persona.core.domain.lines

import kotlinx.serialization.json.buildJsonArray
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Item
import persona.core.domain.parseContexts

class CollaborationCallsTest {
    @Test fun aRoleTakesItsOwnTopLevelRowOnlyWhenEnabled() {
        val items = listOf(
            Item("question", 1, kind = "text", role = "user", text = "Check the notes"),
            Item("before", 2, kind = "tool_use", role = "assistant", toolUseId = "before", toolName = "Read"),
            Item("result-before", 3, kind = "tool_result", role = "user", toolUseId = "before", text = "Notes found"),
            Item("review", 4, kind = "tool_use", role = "assistant", toolUseId = "review", toolName = "mcp__persona__task_spawn",
                toolInput = buildJsonObject { put("tier", "@review") }),
            Item("review-result", 5, kind = "tool_result", role = "user", toolUseId = "review", text = "Checked"),
            Item("answer", 6, kind = "text", role = "assistant", text = "Ready"),
        ).map(::LineItem)
        val memo = ChatLinesMemo()
        val off = memo.lines(items).lines
        assertTrue(off.none { it is ChatLine.Collaboration })
        assertEquals(listOf("before", "review"), off.filterIsInstance<ChatLine.Work>().single().steps.map { it.id })
        val on = memo.lines(items, LineOptions(collaborationRoles = true)).lines
        val summary = on.filterIsInstance<ChatLine.Work>().single()
        val role = on.filterIsInstance<ChatLine.Collaboration>().single()
        assertEquals(listOf("before"), summary.steps.map { it.id })
        assertEquals("review", role.role)
        assertEquals("review-result", role.call.result?.id)
        assertTrue(on.indexOf(summary) < on.indexOf(role))
        assertEquals(off, memo.lines(items).lines)
    }

    @Test fun anUnrelatedToolAndMultiTaskPlanStayOrdinary() {
        val one = buildJsonObject { put("tier", "review") }
        val tasks = buildJsonObject { put("tasks", buildJsonArray { add(one); add(one) }) }
        fun call(name: String, input: kotlinx.serialization.json.JsonObject) = ToolCall(
            LineItem(Item("call", role = "assistant", kind = "tool_use", toolName = name, toolInput = input)), null, emptyList(),
        )
        assertNull(CollaborationCalls.role(call("mcp__other__agent_start", one)))
        assertNull(CollaborationCalls.role(call("task_plan", tasks)))
        assertEquals("review", CollaborationCalls.role(call("agent_start", one)))
        val single = buildJsonObject { put("tasks", buildJsonArray { add(one) }) }
        assertEquals("review", CollaborationCalls.role(call("task_plan", single)))
    }

    @Test fun aSameEngineCompactHandoffRequiresOptIn() {
        val context = parseContexts("""
            <persona-context kind="engine-switch" from="runtime" to="runtime" handoff_id="artifact" todo_id="task" from_tier="collect" to_tier="review">Summary</persona-context>
        """.trimIndent()).first.single()
        assertNull(EngineChanges.fromContext(context))
        val change = EngineChanges.fromContext(context, collaborationRoles = true)
        assertEquals("Summary", change?.handoff)
        assertEquals(CompactHandoffReference("artifact", "task", "collect", "review"), change?.compact)
    }
}
