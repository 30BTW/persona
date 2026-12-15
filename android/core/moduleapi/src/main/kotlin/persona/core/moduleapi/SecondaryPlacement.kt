package persona.core.moduleapi

import androidx.compose.runtime.Composable
import androidx.compose.runtime.key
import androidx.compose.runtime.remember
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import persona.core.contracts.UIPlacementAccess
import persona.core.contracts.UIPlacementEditorState
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.generated.UIPlacementID
import persona.core.contracts.generated.UIPlacementRegionID
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.contracts.generated.UIPlacementVisibility.Hidden
import persona.core.contracts.generated.UIPlacementVisibility.More
import persona.core.contracts.generated.UIPlacementVisibility.Pinned
import persona.core.designsystem.LocalWindowLayout

enum class SecondaryPlacementRegion(private val surface: String) {
    InboxList("inbox.list-toolbar"),
    InboxDetail("inbox.detail-toolbar"),
    Messages("messages.workspace-toolbar"),
    TasksBoard("tasks.board-toolbar"),
    TaskDetail("tasks.detail-toolbar"),
    AgentsDirectory("agents.directory-actions"),
    AgentRow("agents.row-menu"),
    AgentWorktree("agents.worktree-actions"),
    AgentHistory("agents.history-actions"),
    AgentsBoard("agents.workspace-board-toolbar"),
    Terminal("terminal.history-and-pane-actions"),
    FilePreview("files.preview-toolbar"),
    FileBrowser("files.browser-toolbar"),
    FileWorkspace("files.workspace-tabs"),
    LinkPreview("web-and-document-preview.toolbar"),
    MessageFooter("message.footer"),
    TodoCalendar("todos.calendar-options"),
    PublishedCard("published.card-actions"),
    Delivery("conversation.delivery-actions");

    val namespace = surface.substringBefore('.')
    val actions by lazy { SecondaryAction.entries.filter { it.surface == this } }
    val region by lazy { UIPlacementRegion(UIPlacementRegionID("core/$surface"), actions.mapTo(linkedSetOf()) { it.id }) }
}

/** A native action and its visibility before the Hub accepts a layout. */
interface PlacementAction {
    val name: String
    val id: UIPlacementID
    val defaultVisibility: UIPlacementVisibility
}

/** Native fallback buckets apply until the current Hub accepts the Android entry. */
enum class SecondaryAction(
    val surface: SecondaryPlacementRegion,
    name: String,
    override val defaultVisibility: UIPlacementVisibility = More,
) : PlacementAction {
    InboxFilters(SecondaryPlacementRegion.InboxList, "filters", Pinned),
    InboxSearch(SecondaryPlacementRegion.InboxList, "search", Pinned),
    InboxSources(SecondaryPlacementRegion.InboxList, "source-scopes", Pinned),
    InboxSelection(SecondaryPlacementRegion.InboxList, "selection-actions", Pinned),
    InboxCollaboration(SecondaryPlacementRegion.InboxList, "collaboration-groups", Hidden),
    InboxHandOff(SecondaryPlacementRegion.InboxDetail, "hand-off", Pinned),
    InboxStatus(SecondaryPlacementRegion.InboxDetail, "detail-status", Pinned),
    InboxReplyQuote(SecondaryPlacementRegion.InboxDetail, "reply-quote", Pinned),
    NewCollaboration(SecondaryPlacementRegion.Messages, "new-collaboration", Hidden),
    CollaborationMentions(SecondaryPlacementRegion.Messages, "collaboration-mentions", Hidden),
    TaskFind(SecondaryPlacementRegion.TasksBoard, "board-find", Pinned),
    TaskOpen(SecondaryPlacementRegion.TasksBoard, "open-detail", Pinned),
    TaskDoneCheck(SecondaryPlacementRegion.TaskDetail, "done-check", Pinned),
    TaskQuiet(SecondaryPlacementRegion.TaskDetail, "quiet"),
    TaskDelete(SecondaryPlacementRegion.TaskDetail, "delete"),
    DirectorySearch(SecondaryPlacementRegion.AgentsDirectory, "directory-search"),
    DirectoryFilters(SecondaryPlacementRegion.AgentsDirectory, "directory-filters", Pinned),
    DirectoryGrouping(SecondaryPlacementRegion.AgentsDirectory, "directory-grouping", Pinned),
    DirectorySort(SecondaryPlacementRegion.AgentsDirectory, "directory-sort"),
    DirectoryStyle(SecondaryPlacementRegion.AgentsDirectory, "directory-style"),
    DirectoryNew(SecondaryPlacementRegion.AgentsDirectory, "directory-new-agent", Pinned),
    DirectoryTerminalHistory(SecondaryPlacementRegion.AgentsDirectory, "directory-terminal-history"),
    DirectoryNewInGroup(SecondaryPlacementRegion.AgentsDirectory, "directory-new-in-group", Pinned),
    DirectoryGroupActions(SecondaryPlacementRegion.AgentsDirectory, "directory-group-actions"),
    AgentPin(SecondaryPlacementRegion.AgentRow, "row-pin"),
    AgentMute(SecondaryPlacementRegion.AgentRow, "row-mute"),
    AgentLinkTodo(SecondaryPlacementRegion.AgentRow, "row-link-todo"),
    AgentUnlinkTodo(SecondaryPlacementRegion.AgentRow, "row-unlink-todo"),
    AgentAttach(SecondaryPlacementRegion.AgentRow, "row-attach"),
    AgentRename(SecondaryPlacementRegion.AgentRow, "row-rename"),
    AgentHandOff(SecondaryPlacementRegion.AgentRow, "row-hand-off"),
    AgentSeen(SecondaryPlacementRegion.AgentRow, "row-seen"),
    AgentCopyResume(SecondaryPlacementRegion.AgentRow, "row-copy-resume"),
    AgentCopyFolder(SecondaryPlacementRegion.AgentRow, "row-copy-folder"),
    AgentClose(SecondaryPlacementRegion.AgentRow, "row-close"),
    AgentDelete(SecondaryPlacementRegion.AgentRow, "row-delete"),
    AgentArchive(SecondaryPlacementRegion.AgentRow, "row-archive"),
    WorktreeNewChild(SecondaryPlacementRegion.AgentWorktree, "worktree-new-child"),
    WorktreeRename(SecondaryPlacementRegion.AgentWorktree, "worktree-rename"),
    WorktreeCopyName(SecondaryPlacementRegion.AgentWorktree, "worktree-copy-name"),
    WorktreeCopyPath(SecondaryPlacementRegion.AgentWorktree, "worktree-copy-path"),
    WorktreeDelete(SecondaryPlacementRegion.AgentWorktree, "worktree-delete"),
    HistoryFilter(SecondaryPlacementRegion.AgentHistory, "history-filter", Pinned),
    HistoryResume(SecondaryPlacementRegion.AgentHistory, "history-resume", Pinned),
    HistoryRefresh(SecondaryPlacementRegion.AgentHistory, "history-refresh", Pinned),
    HistoryRestore(SecondaryPlacementRegion.AgentHistory, "history-restore", Pinned),
    HistoryCompare(SecondaryPlacementRegion.AgentHistory, "history-compare-runs"),
    BoardSelect(SecondaryPlacementRegion.AgentsBoard, "board-select", Pinned),
    BoardRename(SecondaryPlacementRegion.AgentsBoard, "board-rename"),
    BoardPin(SecondaryPlacementRegion.AgentsBoard, "board-pin"),
    BoardReorder(SecondaryPlacementRegion.AgentsBoard, "board-reorder"),
    BoardMove(SecondaryPlacementRegion.AgentsBoard, "board-move"),
    TerminalNew(SecondaryPlacementRegion.Terminal, "new", Pinned),
    TerminalSettings(SecondaryPlacementRegion.Terminal, "settings", Pinned),
    TerminalWrap(SecondaryPlacementRegion.Terminal, "wrap"),
    TerminalFind(SecondaryPlacementRegion.Terminal, "find", Hidden),
    TerminalLineInput(SecondaryPlacementRegion.Terminal, "line-input", Hidden),
    TerminalShortcuts(SecondaryPlacementRegion.Terminal, "shortcuts", Hidden),
    FileViewMode(SecondaryPlacementRegion.FilePreview, "view-mode"),
    FileReload(SecondaryPlacementRegion.FilePreview, "preview-reload"),
    FileHidden(SecondaryPlacementRegion.FileBrowser, "hidden-files"),
    FileCopyPath(SecondaryPlacementRegion.FileBrowser, "copy-path"),
    FileDownload(SecondaryPlacementRegion.FileBrowser, "download"),
    FileRename(SecondaryPlacementRegion.FileBrowser, "rename"),
    FileMove(SecondaryPlacementRegion.FileBrowser, "move"),
    FileDelete(SecondaryPlacementRegion.FileBrowser, "delete"),
    WorkspaceBrowser(SecondaryPlacementRegion.FileWorkspace, "workspace-browser", Pinned),
    WorkspaceGit(SecondaryPlacementRegion.FileWorkspace, "workspace-git", Pinned),
    GitRefresh(SecondaryPlacementRegion.FileWorkspace, "git-refresh", Pinned),
    GitHistory(SecondaryPlacementRegion.FileWorkspace, "git-history", Pinned),
    WorkspaceReview(SecondaryPlacementRegion.FileWorkspace, "workspace-review", Hidden),
    GitBranches(SecondaryPlacementRegion.FileWorkspace, "git-branches", Hidden),
    GitStashes(SecondaryPlacementRegion.FileWorkspace, "git-stashes", Hidden),
    GitPush(SecondaryPlacementRegion.FileWorkspace, "git-push", Hidden),
    GitStageAll(SecondaryPlacementRegion.FileWorkspace, "git-stage-all", Hidden),
    LinkCopy(SecondaryPlacementRegion.LinkPreview, "copy-link"),
    LinkOpen(SecondaryPlacementRegion.LinkPreview, "open-tab"),
    SelectMessages(SecondaryPlacementRegion.MessageFooter, "select-messages", Hidden),
    ExportImage(SecondaryPlacementRegion.MessageFooter, "export-image", Hidden),
    TaskWorkspace(SecondaryPlacementRegion.TasksBoard, "open-workspace", Hidden),
    DirectoryIncludeHidden(SecondaryPlacementRegion.AgentsDirectory, "directory-include-hidden", Hidden),
    CalendarDeviceEvents(SecondaryPlacementRegion.TodoCalendar, "device-events", Hidden),
    PageData(SecondaryPlacementRegion.PublishedCard, "manage-data", Hidden),
    PageDelete(SecondaryPlacementRegion.PublishedCard, "permanent-delete", Hidden),
    StopBackgroundAndSend(SecondaryPlacementRegion.Delivery, "stop-background-and-send", Hidden);

    override val id = UIPlacementID("core/${surface.namespace}.$name")
}

class SecondaryPlacement(snapshot: UIPlacementSnapshot?, form: UIPlacementFormFactor, surface: SecondaryPlacementRegion) {
    private val projection = snapshot?.project(surface.region, form)
    private val choices = projection?.entries.orEmpty().associate { it.id to it.visibility }

    fun choice(action: SecondaryAction): UIPlacementVisibility = choices[action.id] ?: action.defaultVisibility
    fun pinned(action: SecondaryAction) = choice(action) == Pinned
    fun more(action: SecondaryAction) = choice(action) == More
    fun shown(action: SecondaryAction) = choice(action) != Hidden

    fun order(actions: List<SecondaryAction>) = projection?.order(actions) { it.id } ?: actions

    /** A native contextual menu has one surface for both visible buckets. A null key is owned by the host. */
    fun <T> menu(actions: List<Pair<SecondaryAction?, T>>): List<T> =
        (projection?.order(actions) { it.first?.id } ?: actions)
            .filter { (action, _) -> action == null || shown(action) }
            .map { it.second }
}

fun UIPlacementEditorState.secondaryPlacementSnapshot(): UIPlacementSnapshot? =
    snapshot.takeIf { access == UIPlacementAccess.Ready || access == UIPlacementAccess.Saving }

@Composable
fun secondaryPlacementForm() =
    if (LocalWindowLayout.current.regular) UIPlacementFormFactor.Regular else UIPlacementFormFactor.Compact

@Composable
fun rememberSecondaryPlacement(surface: SecondaryPlacementRegion): SecondaryPlacement {
    val source = LocalUIPlacementState.current
    val state = key(source) { source?.collectAsStateWithLifecycle()?.value }
    val snapshot = state?.secondaryPlacementSnapshot()
    val form = secondaryPlacementForm()
    return remember(snapshot, form, surface) { SecondaryPlacement(snapshot, form, surface) }
}
