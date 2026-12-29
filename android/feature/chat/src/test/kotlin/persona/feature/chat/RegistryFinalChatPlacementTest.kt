package persona.feature.chat

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.generated.UIPlacementBinding
import persona.core.contracts.generated.UIPlacementBucket
import persona.core.contracts.generated.UIPlacementEntry
import persona.core.contracts.generated.UIPlacementID
import persona.core.contracts.generated.UIPlacementLayout
import persona.core.contracts.generated.UIPlacementRecommendation
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.moduleapi.SecondaryAction
import persona.core.moduleapi.SecondaryPlacementRegion
import persona.core.moduleapi.SecondaryPlacement
import persona.core.moduleapi.UIPlacementFormFactor

/**
 * Four-state coverage for the fixed composer slots and the header context-details leaf read by the status sheet
 * and the session overview (#45619): no data, an old hub that does not know the id, an explicit hidden override,
 * and restoration to the native fallback.
 */
class RegistryFinalChatPlacementTest {
    private val form = UIPlacementFormFactor.Compact
    private val android = UIPlacementBinding(hosts = listOf("android"))

    private fun snapshot(regionId: String, entryId: String, visibility: UIPlacementVisibility): UIPlacementSnapshot {
        val region = persona.core.contracts.generated.UIPlacementRegionID(regionId)
        val bucket = UIPlacementBucket(
            UIPlacementScope("android:compact"), region,
            entries = listOf(UIPlacementEntry(UIPlacementID(entryId), android, visibility)),
        )
        return UIPlacementSnapshot(
            UIPlacementLayout(baseline = listOf(bucket)),
            UIPlacementRecommendation("r", listOf(bucket)),
        )
    }

    private val oldHub = UIPlacementSnapshot(UIPlacementLayout(), UIPlacementRecommendation("old", emptyList()))
    private val restored = UIPlacementSnapshot(UIPlacementLayout(), UIPlacementRecommendation("r", emptyList()))

    @Test fun fixedComposerSlotsFollowNullOldHubHiddenAndRestoredStates() {
        for (slot in ComposerFixedSlot.entries) {
            for (input in listOf<UIPlacementSnapshot?>(null, oldHub)) {
                val placement = ChatActionPlacement(input, form, ComposerTool.region)
                assertEquals(slot.id.raw, UIPlacementVisibility.Pinned, placement.choice(slot))
                assertTrue(placement.shown(slot))
            }

            val hidden = ChatActionPlacement(
                snapshot(ComposerTool.region.id.raw, slot.id.raw, UIPlacementVisibility.Hidden),
                form, ComposerTool.region,
            )
            assertFalse(hidden.shown(slot))

            val afterRestore = ChatActionPlacement(restored, form, ComposerTool.region)
            assertTrue(afterRestore.shown(slot))
            assertEquals(UIPlacementVisibility.Pinned, afterRestore.choice(slot))
        }
    }

    @Test fun contextDetailsReadFromTheStatusSheetFollowsTheSameStates() {
        val action = ConversationHeaderAction.ContextDetails
        for (input in listOf<UIPlacementSnapshot?>(null, oldHub)) {
            val header = ConversationHeaderPlacement(input, form)
            assertEquals(UIPlacementVisibility.More, header.choice(action))
            assertTrue(header.shown(action))
        }

        val hidden = ConversationHeaderPlacement(
            snapshot("core/conversation.header", action.id.raw, UIPlacementVisibility.Hidden), form,
        )
        assertFalse(hidden.shown(action))

        val afterRestore = ConversationHeaderPlacement(restored, form)
        assertTrue(afterRestore.shown(action))
        assertEquals(UIPlacementVisibility.More, afterRestore.choice(action))
    }

    private fun foreignHostSnapshot(regionId: String, entryId: String): UIPlacementSnapshot {
        val bucket = UIPlacementBucket(
            UIPlacementScope("global"),
            persona.core.contracts.generated.UIPlacementRegionID(regionId),
            listOf(UIPlacementEntry(
                UIPlacementID(entryId),
                UIPlacementBinding(hosts = listOf("web")),
                UIPlacementVisibility.Hidden,
            )),
        )
        return UIPlacementSnapshot(
            UIPlacementLayout(baseline = listOf(bucket)),
            UIPlacementRecommendation("r", listOf(bucket)),
        )
    }

    @Test fun webOnlyHiddenSameIdDoesNotHideAndroidControls() {
        val cases = listOf(
            Triple(SecondaryAction.SidebarSearch, SecondaryPlacementRegion.SidebarHeader, UIPlacementVisibility.More),
            Triple(SecondaryAction.MainEditTags, SecondaryPlacementRegion.SidebarConversationMenu, UIPlacementVisibility.More),
        )
        for ((action, region, native) in cases) {
            val placement = SecondaryPlacement(foreignHostSnapshot(region.region.id.raw, action.id.raw), form, region)
            assertEquals(action.id.raw, native, placement.choice(action))
            assertTrue(placement.shown(action))
        }
        for (slot in ComposerFixedSlot.entries) {
            val placement = ChatActionPlacement(
                foreignHostSnapshot(ComposerTool.region.id.raw, slot.id.raw), form, ComposerTool.region,
            )
            assertEquals(UIPlacementVisibility.Pinned, placement.choice(slot))
            assertTrue(placement.shown(slot))
        }
        val header = ConversationHeaderPlacement(
            foreignHostSnapshot("core/conversation.header", ConversationHeaderAction.ContextDetails.id.raw), form,
        )
        assertEquals(UIPlacementVisibility.More, header.choice(ConversationHeaderAction.ContextDetails))
        assertTrue(header.shown(ConversationHeaderAction.ContextDetails))
    }

    @Test fun adoptingOrHidingOneSiblingDoesNotAffectAnother() {
        // Composer: hide dictation; the fixed-slot controls keep their shipped position.
        val composer = ChatActionPlacement(
            snapshot(ComposerTool.region.id.raw, ComposerTool.Dictation.id.raw, UIPlacementVisibility.Hidden),
            form, ComposerTool.region,
        )
        assertEquals(UIPlacementVisibility.Pinned, composer.choice(ComposerFixedSlot.VoiceCall))
        assertEquals(UIPlacementVisibility.Pinned, composer.choice(ComposerFixedSlot.PermissionMode))
        assertTrue(composer.shown(ComposerFixedSlot.VoiceCall))
        assertTrue(composer.shown(ComposerFixedSlot.PermissionMode))

        // Header: hide Git; the context-details leaf stays visible.
        val header = ConversationHeaderPlacement(
            snapshot("core/conversation.header", ConversationHeaderAction.Git.id.raw, UIPlacementVisibility.Hidden), form,
        )
        assertEquals(UIPlacementVisibility.More, header.choice(ConversationHeaderAction.ContextDetails))
        assertTrue(header.shown(ConversationHeaderAction.ContextDetails))
    }
}
