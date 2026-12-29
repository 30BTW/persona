package persona.core.moduleapi

import java.io.File
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.int
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.JsonCodec
import persona.core.contracts.generated.UIPlacementVisibility

/**
 * Wave 1 B4c (#40625) Android U6 coverage: "Core UI governance."
 *
 * Aligns Android's declared default-visible actions (SecondaryAction.nativeVisibility in SecondaryPlacement.kt) with
 * the objective pinned budget in spec/ui-governance/region-budgets.json for both Android form factors:
 * - every Android region is declared in the manifest;
 * - Android's default pinned count per region never exceeds the trusted android:compact/android:regular budget;
 * - optional/new actions stay hidden by default, with only the documented pre-existing shipped menus retaining their
 *   legacy More position until the Hub accepts their bindings.
 *
 * Existing UIPlacementProjectionTest covers spec/fixtures/ui-placements/upgrades.json and SecondaryPlacementTest
 * covers recommendation/binding adoption and legacy menu order.
 */
class UxInvariantsU6GovernanceTest {
    private fun repoRoot(): File {
        val configured = System.getProperty("persona.repo.root")?.takeIf(String::isNotBlank)?.let(::File)
        if (configured != null && configured.isDirectory) return configured
        return generateSequence(File("").absoluteFile) { it.parentFile }
            .firstOrNull { File(it, ".git").exists() && File(it, "android").isDirectory }
            ?: error("Cannot locate the repository root; set persona.repo.root")
    }

    private fun budgets(): Map<String, Map<String, Int>> {
        val file = File(repoRoot(), "spec/ui-governance/region-budgets.json")
        assertTrue("the checked-in region budget manifest is required", file.isFile)
        val regions = JsonCodec.parseToJsonElement(file.readText()).jsonObject.getValue("regions") as kotlinx.serialization.json.JsonArray
        assertTrue("the region budget manifest has regions", regions.isNotEmpty())
        return regions.associate { element ->
            val region = element.jsonObject
            val id = region.getValue("region").jsonPrimitive.content
            val pinned = region.getValue("pinned_budget").jsonObject.entries.associate { (scope, value) ->
                scope to value.jsonPrimitive.int
            }
            id to pinned
        }
    }

    private fun nativeVisibility(action: SecondaryAction): UIPlacementVisibility =
        SecondaryPlacement(null, UIPlacementFormFactor.Compact, action.surface).choice(action)

    private val legacyShippedMenus = setOf(
        SecondaryAction.AgentShare,
        SecondaryAction.AgentFork,
        SecondaryAction.FileTerminalHere,
        SecondaryAction.FileFolderZip,
        SecondaryAction.FileCompress,
        SecondaryAction.FileBrowserShare,
        SecondaryAction.FilePreviewShare,
        SecondaryAction.LinkOpenApp,
        SecondaryAction.LinkShare,
        SecondaryAction.OverflowTodo,
        SecondaryAction.TakeOver,
        SecondaryAction.ContinueTakeover,
        SecondaryAction.ReviewSession,
        SecondaryAction.ReviewSessionWith,
        SecondaryAction.AttachLive,
        SecondaryAction.SideSessionsMenu,
        SecondaryAction.ResumeTerminal,
        SecondaryAction.Peers,
        SecondaryAction.ForkSession,
        SecondaryAction.SpaceEditReadme,
        SecondaryAction.SpaceArchive,
        SecondaryAction.MainEditTags,
        SecondaryAction.SidebarSearch,
    )

    private val nonLegacyDefaultVisible = setOf(
        SecondaryAction.InboxFilters, SecondaryAction.InboxSearch, SecondaryAction.InboxSources,
        SecondaryAction.InboxSelection, SecondaryAction.InboxHandOff, SecondaryAction.InboxStatus,
        SecondaryAction.InboxReplyQuote, SecondaryAction.TaskFind, SecondaryAction.TaskOpen,
        SecondaryAction.TaskDoneCheck, SecondaryAction.TaskQuiet, SecondaryAction.TaskDelete,
        SecondaryAction.DirectorySearch, SecondaryAction.DirectoryFilters, SecondaryAction.DirectoryGrouping,
        SecondaryAction.DirectorySort, SecondaryAction.DirectoryStyle, SecondaryAction.DirectoryNew,
        SecondaryAction.DirectoryTerminalHistory, SecondaryAction.DirectoryNewInGroup,
        SecondaryAction.DirectoryGroupActions, SecondaryAction.AgentPin, SecondaryAction.AgentMute,
        SecondaryAction.AgentLinkTodo, SecondaryAction.AgentUnlinkTodo, SecondaryAction.AgentAttach,
        SecondaryAction.AgentRename, SecondaryAction.AgentHandOff, SecondaryAction.AgentSeen,
        SecondaryAction.AgentCopyResume, SecondaryAction.AgentCopyFolder, SecondaryAction.AgentClose,
        SecondaryAction.AgentDelete, SecondaryAction.AgentArchive, SecondaryAction.WorktreeNewChild,
        SecondaryAction.WorktreeRename, SecondaryAction.WorktreeCopyName, SecondaryAction.WorktreeCopyPath,
        SecondaryAction.WorktreeDelete, SecondaryAction.HistoryFilter, SecondaryAction.HistoryResume,
        SecondaryAction.HistoryRefresh, SecondaryAction.HistoryRestore, SecondaryAction.HistoryCompare,
        SecondaryAction.BoardSelect, SecondaryAction.BoardRename, SecondaryAction.BoardPin,
        SecondaryAction.BoardReorder, SecondaryAction.BoardMove, SecondaryAction.TerminalNew,
        SecondaryAction.TerminalSettings, SecondaryAction.TerminalWrap, SecondaryAction.FileViewMode,
        SecondaryAction.FileReload, SecondaryAction.FileHidden, SecondaryAction.FileCopyPath,
        SecondaryAction.FileDownload, SecondaryAction.FileRename, SecondaryAction.FileMove,
        SecondaryAction.FileDelete, SecondaryAction.WorkspaceBrowser, SecondaryAction.WorkspaceGit,
        SecondaryAction.GitRefresh, SecondaryAction.GitHistory, SecondaryAction.LinkCopy,
        SecondaryAction.LinkOpen,
    )

    @Test fun androidDefaultPinnedActionsNeverExceedTheTrustedRegionBudgets() {
        val manifest = budgets()
        val checkedScopes = mutableSetOf<String>()
        for (region in SecondaryPlacementRegion.entries) {
            val id = region.region.id.raw
            val pinnedBudget = manifest[id]
            assertTrue("$id must be declared in spec/ui-governance/region-budgets.json", pinnedBudget != null)
            val pinnedCount = region.actions.count { nativeVisibility(it) == UIPlacementVisibility.Pinned }
            for (scope in listOf("android:compact", "android:regular")) {
                val budget = pinnedBudget!![scope]
                assertTrue("$id has an $scope pinned budget", budget != null)
                checkedScopes += scope
                assertTrue(
                    "$id default pinned count $pinnedCount exceeds the trusted $scope budget $budget",
                    pinnedCount <= budget!!,
                )
            }
        }
        assertEquals(setOf("android:compact", "android:regular"), checkedScopes)
    }

    @Test fun optionalAndroidActionsStayHiddenByDefaultAndOnlyLegacyMenusKeepMore() {
        for (action in SecondaryAction.entries) {
            when {
                action in legacyShippedMenus -> {
                    assertEquals("${action.name}: legacy shipped menu keeps its pre-binding More position", UIPlacementVisibility.More, nativeVisibility(action))
                    assertEquals("${action.name}: legacy menu declares Hidden for new binding adoption", UIPlacementVisibility.Hidden, action.defaultVisibility)
                }
                action in nonLegacyDefaultVisible -> {
                    assertTrue(
                        "${action.name}: allowlisted non-legacy action must declare a visible default",
                        action.defaultVisibility != UIPlacementVisibility.Hidden,
                    )
                    assertEquals(
                        "${action.name}: allowlisted non-legacy action keeps its declared default",
                        action.defaultVisibility,
                        nativeVisibility(action),
                    )
                }
                else -> {
                    assertEquals(
                        "${action.name}: non-legacy action must stay Hidden by default; add it to nonLegacyDefaultVisible only deliberately",
                        UIPlacementVisibility.Hidden,
                        action.defaultVisibility,
                    )
                    assertEquals(
                        "${action.name}: non-legacy Hidden action must stay hidden before binding adoption",
                        UIPlacementVisibility.Hidden,
                        nativeVisibility(action),
                    )
                }
            }
        }
        // The most recent optional Core entries must remain opt-in.
        val optIn = listOf(
            SecondaryAction.InboxCollaboration,
            SecondaryAction.NewCollaboration,
            SecondaryAction.CollaborationMentions,
            SecondaryAction.WorkspaceReview,
            SecondaryAction.SelectMessages,
            SecondaryAction.ExportImage,
            SecondaryAction.TaskWorkspace,
            SecondaryAction.DirectoryIncludeHidden,
            SecondaryAction.CalendarDeviceEvents,
            SecondaryAction.PageData,
            SecondaryAction.PageDelete,
            SecondaryAction.StopBackgroundAndSend,
        )
        for (action in optIn) {
            assertEquals("${action.name}: optional Core entry must default hidden", UIPlacementVisibility.Hidden, action.defaultVisibility)
            assertEquals("${action.name}: optional Core entry must stay hidden before binding adoption", UIPlacementVisibility.Hidden, nativeVisibility(action))
        }
    }
}
