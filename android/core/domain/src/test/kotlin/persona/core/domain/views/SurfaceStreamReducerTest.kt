package persona.core.domain.views

import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import persona.core.contracts.generated.ExtensionGraphComponent
import persona.core.contracts.generated.ExtensionGraphEdge
import persona.core.contracts.generated.ExtensionGraphNode
import persona.core.contracts.generated.ExtensionGraphStep
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.AssistantSurfaceStreamEvent
import persona.core.contracts.ServerEvent
import persona.core.contracts.generated.ExtensionAction
import persona.core.contracts.generated.ExtensionButtonComponent
import persona.core.contracts.generated.ExtensionDataModel
import persona.core.contracts.generated.ExtensionSetActionTarget
import persona.core.contracts.generated.ExtensionSurfaceAbortFrame
import persona.core.contracts.generated.ExtensionSurfaceBeginFrame
import persona.core.contracts.generated.ExtensionSurfaceCommitFrame
import persona.core.contracts.generated.ExtensionSurfaceID
import persona.core.contracts.generated.ExtensionSurfacePatchItemFrame
import persona.core.contracts.generated.ExtensionSurfacePatchModelFrame
import persona.core.contracts.generated.ExtensionSurfacePatchSectionFrame
import persona.core.contracts.generated.ExtensionTextComponent

class SurfaceStreamReducerTest {
    @Test fun enforcesMonotonicSeqMergePatchAndReadOnlyLockUntilHubVerifiedCommit() {
        val store = AssistantViewStore()
        val conv = "conv-1"
        val sid = "surf-1"

        // 1. surface_begin
        store.surfaceStream(
            AssistantSurfaceStreamEvent(
                conversation = conv,
                surfaceId = sid,
                readonly = true,
                frame = ExtensionSurfaceBeginFrame(
                    protocol = 2,
                    surfaceId = ExtensionSurfaceID(sid),
                    seq = 1,
                    uiVersion = 14,
                    title = "Decode",
                    fallback = "Streaming fallback",
                    model = ExtensionDataModel(mapOf("batch" to JsonPrimitive(1), "obsolete" to JsonPrimitive("drop"))),
                ),
            ),
        )
        val afterBegin = store.of(conv).surfaces[sid]!!
        assertEquals(SurfaceStreamState.Streaming, afterBegin.state)
        assertTrue(afterBegin.readOnly)
        assertFalse(afterBegin.registered)

        // 2. patch_model (RFC 7396 merge patch: update batch, delete obsolete)
        store.surfaceStream(
            AssistantSurfaceStreamEvent(
                conversation = conv,
                surfaceId = sid,
                readonly = true,
                frame = ExtensionSurfacePatchModelFrame(
                    protocol = 2,
                    surfaceId = ExtensionSurfaceID(sid),
                    seq = 2,
                    patch = ExtensionDataModel(mapOf("batch" to JsonPrimitive(32), "obsolete" to kotlinx.serialization.json.JsonNull)),
                ),
            ),
        )
        // Out-of-order seq must be ignored
        store.surfaceStream(
            AssistantSurfaceStreamEvent(
                conversation = conv,
                surfaceId = sid,
                readonly = true,
                frame = ExtensionSurfacePatchModelFrame(
                    protocol = 2,
                    surfaceId = ExtensionSurfaceID(sid),
                    seq = 2,
                    patch = ExtensionDataModel(mapOf("batch" to JsonPrimitive(999))),
                ),
            ),
        )

        // 3. patch_section + patch_item (local set action + persistent reply action)
        store.surfaceStream(
            AssistantSurfaceStreamEvent(
                conversation = conv,
                surfaceId = sid,
                readonly = true,
                frame = ExtensionSurfacePatchSectionFrame(
                    protocol = 2,
                    surfaceId = ExtensionSurfaceID(sid),
                    seq = 3,
                    sectionKey = "main",
                    title = "Metrics",
                ),
            ),
        )
        store.surfaceStream(
            AssistantSurfaceStreamEvent(
                conversation = conv,
                surfaceId = sid,
                readonly = true,
                frame = ExtensionSurfacePatchItemFrame(
                    protocol = 2,
                    surfaceId = ExtensionSurfaceID(sid),
                    seq = 4,
                    sectionKey = "main",
                    itemKey = "btn-set",
                    item = ExtensionButtonComponent(
                        key = "btn-set",
                        title = "Bump",
                        action = ExtensionAction(id = "bump", set = ExtensionSetActionTarget(mapOf("batch" to JsonPrimitive(256)))),
                    ),
                ),
            ),
        )
        store.surfaceStream(
            AssistantSurfaceStreamEvent(
                conversation = conv,
                surfaceId = sid,
                readonly = true,
                frame = ExtensionSurfacePatchItemFrame(
                    protocol = 2,
                    surfaceId = ExtensionSurfaceID(sid),
                    seq = 5,
                    sectionKey = "main",
                    itemKey = "btn-reply",
                    item = ExtensionButtonComponent(
                        key = "btn-reply",
                        title = "Send",
                        action = ExtensionAction(id = "send", reply = "Continue"),
                    ),
                ),
            ),
        )

        val streaming = store.of(conv).surfaces[sid]!!
        assertEquals(JsonPrimitive(32), streaming.card?.model?.get("batch"))
        assertFalse(streaming.card?.model?.containsKey("obsolete") == true)
        assertTrue("Local set permitted while streaming", streaming.canExecute(streaming.card!!.actions["bump"]!!))
        assertFalse("Persistent reply locked before commit", streaming.canExecute(streaming.card!!.actions["send"]!!))

        // 4. Hub-verified commit unlocks persistent actions and promotes card into views
        store.surfaceStream(
            AssistantSurfaceStreamEvent(
                conversation = conv,
                surfaceId = sid,
                readonly = false,
                frame = ExtensionSurfaceCommitFrame(
                    protocol = 2,
                    surfaceId = ExtensionSurfaceID(sid),
                    seq = 6,
                    registered = true,
                    viewKey = "view_live_1",
                    version = 2,
                ),
            ),
        )
        val committed = store.of(conv).surfaces[sid]!!
        assertEquals(SurfaceStreamState.Committed, committed.state)
        assertFalse(committed.readOnly)
        assertTrue(committed.registered)
        assertTrue(committed.canExecute(committed.card!!.actions["send"]!!))
        assertNotNull(store.of(conv).views["view_live_1"])
        assertEquals(2L, store.of(conv).views["view_live_1"]!!.version)
    }

    @Test fun protocolTwoPreservesV15ComponentFieldsAcrossModelPatches() {
        val surface = ExtensionSurfaceID("surface")
        val reducer = SurfaceStreamReducer()
        assertTrue(reducer.apply(ExtensionSurfaceBeginFrame(
            protocol = 2, surfaceId = surface, seq = 1, uiVersion = 14, fallback = "Two stages",
            model = ExtensionDataModel(mapOf("show" to JsonPrimitive(false))),
        )))
        val edge = ExtensionGraphEdge(from = "begin", to = "finish", label = "Review", tone = "positive")
        val step = ExtensionGraphStep(title = "Finish", nodes = listOf("finish"))
        val visible = buildJsonObject { put("\$expr", kotlinx.serialization.json.JsonArray(listOf(JsonPrimitive("get"), JsonPrimitive("show")))) }
        assertTrue(reducer.apply(ExtensionSurfacePatchItemFrame(
            protocol = 2, surfaceId = surface, seq = 2, sectionKey = "main", itemKey = "graph",
            item = ExtensionGraphComponent(
                key = "graph", visible = visible, edges = listOf(edge), steps = listOf(step),
                nodes = listOf(ExtensionGraphNode(id = "begin", title = "Begin"), ExtensionGraphNode(id = "finish", title = "Finish")),
            ),
        )))
        val before = requireNotNull(reducer.snapshot().card)
        val graph = before.root.sections.single().items.single()
        assertEquals(visible, graph.visible)
        assertEquals(edge, graph.edges?.single())
        assertEquals(step, graph.steps?.single())
        assertFalse(ViewExpr.evalBoolean(graph.visible, before.model))
        assertTrue(reducer.apply(ExtensionSurfacePatchModelFrame(
            protocol = 2, surfaceId = surface, seq = 3, patch = ExtensionDataModel(mapOf("show" to JsonPrimitive(true))),
        )))
        val after = requireNotNull(reducer.snapshot().card)
        assertTrue(ViewExpr.evalBoolean(after.root.sections.single().items.single().visible, after.model))
    }

    @Test fun abortFallsBackSafelyAndDecodesServerEventWireEnvelope() {
        val rawEvent = """
            {
              "type": "assistant_surface_stream",
              "conversation": "c2",
              "surface_id": "s2",
              "readonly": true,
              "frame": {
                "op": "surface_begin",
                "protocol": 2,
                "surface_id": "s2",
                "seq": 1,
                "ui_version": 14,
                "fallback": "Plain summary"
              }
            }
        """.trimIndent()
        val decoded = ServerEvent.decode(rawEvent) as? AssistantSurfaceStreamEvent
        assertNotNull(decoded)
        assertEquals("c2", decoded!!.conversation)
        assertEquals("s2", decoded.surfaceId)
        assertTrue(decoded.readonly)

        val reducer = SurfaceStreamReducer("s2")
        assertTrue(reducer.applyEnvelope(decoded))
        assertTrue(
            reducer.apply(
                ExtensionSurfacePatchItemFrame(
                    protocol = 2,
                    surfaceId = ExtensionSurfaceID("s2"),
                    seq = 2,
                    sectionKey = "s",
                    itemKey = "t1",
                    item = ExtensionTextComponent(key = "t1", text = "Hello"),
                ),
                hubReadonly = true,
            ),
        )
        assertTrue(
            reducer.apply(
                ExtensionSurfaceAbortFrame(
                    protocol = 2,
                    surfaceId = ExtensionSurfaceID("s2"),
                    seq = 3,
                    reason = "stream interrupted",
                    fallback = "Safe fallback after abort",
                ),
                hubReadonly = true,
            ),
        )
        val aborted = reducer.snapshot()
        assertEquals(SurfaceStreamState.Aborted, aborted.state)
        assertTrue(aborted.readOnly)
        assertEquals("Safe fallback after abort", aborted.fallback)
    }

    @Test fun ignoresAbortAfterCommitAndAfterAbort() {
        val committedId = ExtensionSurfaceID("surf-committed")
        val committedReducer = SurfaceStreamReducer("surf-committed")
        assertTrue(
            committedReducer.apply(
                ExtensionSurfaceBeginFrame(
                    protocol = 2,
                    surfaceId = committedId,
                    seq = 1,
                    uiVersion = 14,
                    fallback = "Initial fallback",
                ),
            ),
        )
        assertTrue(
            committedReducer.apply(
                ExtensionSurfacePatchItemFrame(
                    protocol = 2,
                    surfaceId = committedId,
                    seq = 2,
                    sectionKey = "main",
                    itemKey = "t1",
                    item = ExtensionTextComponent(key = "t1", text = "Committed text"),
                ),
            ),
        )
        assertTrue(
            committedReducer.apply(
                ExtensionSurfaceCommitFrame(
                    protocol = 2,
                    surfaceId = committedId,
                    seq = 3,
                    registered = true,
                    viewKey = "view_committed",
                    version = 3,
                ),
                hubReadonly = false,
            ),
        )
        assertFalse(
            committedReducer.apply(
                ExtensionSurfaceAbortFrame(
                    protocol = 2,
                    surfaceId = committedId,
                    seq = 4,
                    reason = "late abort",
                    fallback = "Should not overwrite",
                ),
            ),
        )
        val committed = committedReducer.snapshot()
        assertEquals(SurfaceStreamState.Committed, committed.state)
        assertEquals(3L, committed.lastSeq)
        assertTrue(committed.registered)
        assertFalse(committed.readOnly)
        assertEquals("view_committed", committed.viewKey)
        assertEquals(3L, committed.version)
        assertEquals("Initial fallback", committed.fallback)
        assertNull(committed.abortReason)
        assertNotNull(committed.card)
        assertEquals(
            "Committed text",
            committed.card!!.root.sections.single().items.single().text,
        )

        val abortedId = ExtensionSurfaceID("surf-aborted")
        val abortedReducer = SurfaceStreamReducer("surf-aborted")
        assertTrue(
            abortedReducer.apply(
                ExtensionSurfaceBeginFrame(
                    protocol = 2,
                    surfaceId = abortedId,
                    seq = 1,
                    uiVersion = 14,
                    fallback = "Initial fallback",
                ),
            ),
        )
        assertTrue(
            abortedReducer.apply(
                ExtensionSurfaceAbortFrame(
                    protocol = 2,
                    surfaceId = abortedId,
                    seq = 2,
                    reason = "first abort",
                    fallback = "First fallback",
                ),
            ),
        )
        assertFalse(
            abortedReducer.apply(
                ExtensionSurfaceAbortFrame(
                    protocol = 2,
                    surfaceId = abortedId,
                    seq = 3,
                    reason = "second abort",
                    fallback = "Second fallback",
                ),
            ),
        )
        val aborted = abortedReducer.snapshot()
        assertEquals(SurfaceStreamState.Aborted, aborted.state)
        assertEquals(2L, aborted.lastSeq)
        assertEquals("first abort", aborted.abortReason)
        assertEquals("First fallback", aborted.fallback)
    }

    @Test fun patchSectionPreservesOmittedFieldsAndReordersBeforeSection() {
        val sid = ExtensionSurfaceID("surf-sections")
        val reducer = SurfaceStreamReducer("surf-sections")
        assertTrue(
            reducer.apply(
                ExtensionSurfaceBeginFrame(
                    protocol = 2,
                    surfaceId = sid,
                    seq = 1,
                    uiVersion = 14,
                    fallback = "Section order test",
                ),
            ),
        )
        assertTrue(
            reducer.apply(
                ExtensionSurfacePatchSectionFrame(
                    protocol = 2,
                    surfaceId = sid,
                    seq = 2,
                    sectionKey = "a",
                    title = "Alpha",
                    footer = "Foot A",
                ),
            ),
        )
        assertTrue(
            reducer.apply(
                ExtensionSurfacePatchSectionFrame(
                    protocol = 2,
                    surfaceId = sid,
                    seq = 3,
                    sectionKey = "b",
                    title = "Beta",
                    footer = "Foot B",
                ),
            ),
        )
        assertTrue(
            reducer.apply(
                ExtensionSurfacePatchSectionFrame(
                    protocol = 2,
                    surfaceId = sid,
                    seq = 4,
                    sectionKey = "c",
                    title = "Gamma",
                    footer = "Foot C",
                ),
            ),
        )
        // Reorder-only patch on existing section c (omitting title/footer) moves c before a and preserves fields.
        assertTrue(
            reducer.apply(
                ExtensionSurfacePatchSectionFrame(
                    protocol = 2,
                    surfaceId = sid,
                    seq = 5,
                    sectionKey = "c",
                    beforeSection = "a",
                ),
            ),
        )
        // Self-reference beforeSection and empty strings must be safe no-ops and preserve title/footer.
        assertTrue(
            reducer.apply(
                ExtensionSurfacePatchSectionFrame(
                    protocol = 2,
                    surfaceId = sid,
                    seq = 6,
                    sectionKey = "c",
                    title = "",
                    footer = "",
                    beforeSection = "c",
                ),
            ),
        )
        // Nonexistent beforeSection must be a safe no-op and preserve title/footer.
        assertTrue(
            reducer.apply(
                ExtensionSurfacePatchSectionFrame(
                    protocol = 2,
                    surfaceId = sid,
                    seq = 7,
                    sectionKey = "a",
                    beforeSection = "nonexistent",
                ),
            ),
        )
        // Forward reorder: move c (index 0) before b (index 2) while updating only footer.
        assertTrue(
            reducer.apply(
                ExtensionSurfacePatchSectionFrame(
                    protocol = 2,
                    surfaceId = sid,
                    seq = 8,
                    sectionKey = "c",
                    footer = "Foot C2",
                    beforeSection = "b",
                ),
            ),
        )

        val sections = requireNotNull(reducer.snapshot().card).root.sections
        assertEquals(listOf("a", "c", "b"), sections.map { it.key })
        assertEquals("Alpha", sections[0].title)
        assertEquals("Foot A", sections[0].footer)
        assertEquals("Gamma", sections[1].title)
        assertEquals("Foot C2", sections[1].footer)
        assertEquals("Beta", sections[2].title)
        assertEquals("Foot B", sections[2].footer)
    }

    @Test fun patchExistingItemUpdatesAndReordersBeforeItem() {
        val sid = ExtensionSurfaceID("surf-items")
        val reducer = SurfaceStreamReducer("surf-items")
        assertTrue(
            reducer.apply(
                ExtensionSurfaceBeginFrame(
                    protocol = 2,
                    surfaceId = sid,
                    seq = 1,
                    uiVersion = 14,
                    fallback = "Item order test",
                ),
            ),
        )
        assertTrue(
            reducer.apply(
                ExtensionSurfacePatchItemFrame(
                    protocol = 2,
                    surfaceId = sid,
                    seq = 2,
                    sectionKey = "main",
                    itemKey = "i1",
                    item = ExtensionTextComponent(key = "i1", text = "one"),
                ),
            ),
        )
        assertTrue(
            reducer.apply(
                ExtensionSurfacePatchItemFrame(
                    protocol = 2,
                    surfaceId = sid,
                    seq = 3,
                    sectionKey = "main",
                    itemKey = "i2",
                    item = ExtensionTextComponent(key = "i2", text = "two"),
                ),
            ),
        )
        assertTrue(
            reducer.apply(
                ExtensionSurfacePatchItemFrame(
                    protocol = 2,
                    surfaceId = sid,
                    seq = 4,
                    sectionKey = "main",
                    itemKey = "i3",
                    item = ExtensionTextComponent(key = "i3", text = "three"),
                ),
            ),
        )
        // Backward reorder: move existing i3 before i1 while updating its content.
        assertTrue(
            reducer.apply(
                ExtensionSurfacePatchItemFrame(
                    protocol = 2,
                    surfaceId = sid,
                    seq = 5,
                    sectionKey = "main",
                    itemKey = "i3",
                    beforeItem = "i1",
                    item = ExtensionTextComponent(key = "i3", text = "three-moved"),
                ),
            ),
        )
        // Self-reference beforeItem updates in place without changing order.
        assertTrue(
            reducer.apply(
                ExtensionSurfacePatchItemFrame(
                    protocol = 2,
                    surfaceId = sid,
                    seq = 6,
                    sectionKey = "main",
                    itemKey = "i3",
                    beforeItem = "i3",
                    item = ExtensionTextComponent(key = "i3", text = "three-self"),
                ),
            ),
        )
        // Missing beforeItem updates in place without changing order.
        assertTrue(
            reducer.apply(
                ExtensionSurfacePatchItemFrame(
                    protocol = 2,
                    surfaceId = sid,
                    seq = 7,
                    sectionKey = "main",
                    itemKey = "i1",
                    beforeItem = "missing",
                    item = ExtensionTextComponent(key = "i1", text = "one-updated"),
                ),
            ),
        )
        // Forward reorder: move existing i3 (index 0) before i2 (index 2).
        assertTrue(
            reducer.apply(
                ExtensionSurfacePatchItemFrame(
                    protocol = 2,
                    surfaceId = sid,
                    seq = 8,
                    sectionKey = "main",
                    itemKey = "i3",
                    beforeItem = "i2",
                    item = ExtensionTextComponent(key = "i3", text = "three-forward"),
                ),
            ),
        )

        val items = requireNotNull(reducer.snapshot().card).root.sections.single().items
        assertEquals(listOf("i1", "i3", "i2"), items.map { it.key })
        assertEquals(listOf("one-updated", "three-forward", "two"), items.map { it.text })
    }
}
