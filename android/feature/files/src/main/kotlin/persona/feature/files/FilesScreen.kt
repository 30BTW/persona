package persona.feature.files

import androidx.activity.compose.BackHandler
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.foundation.lazy.LazyRow
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.material3.Text
import androidx.compose.runtime.*
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.launch
import persona.core.moduleapi.SecondaryAction.*
import persona.core.moduleapi.SecondaryAction.FileDownload as DownloadPlacement
import persona.core.moduleapi.SecondaryAction.FileMove as MovePlacement
import persona.core.moduleapi.SecondaryPlacement
import persona.core.moduleapi.SecondaryPlacementRegion
import persona.core.moduleapi.rememberSecondaryPlacement
import persona.core.contracts.api.*
import persona.core.designsystem.*
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.icons.PhIcon
import persona.core.designsystem.icons.PhIcons
import persona.core.navigation.ChatRoute
import java.time.Instant

/**
 * Embedded in the chat destination; Files/Git are panes, not navigation entries.
 *
 * [initialPath] opens a path the conversation mentioned (a file label, a tool's path, a diff's file header): relative
 * paths are in [cwd], "~…" goes to the hub as it is. A file opens straight in its preview and back returns to the
 * conversation; a folder (a trailing slash, or the hub answering `is_dir`) opens in the browser as its top.
 * [initialLine] (a message's `path:12`) opens the file's text at that line, marked.
 */
@Composable
fun SessionFilesScreen(
    session: ChatRoute,
    cwd: String,
    api: SessionFiles,
    onBackToChat: () -> Unit,
    onInsertPath: (String) -> Unit,
    initialPane: FilesPane = FilesPane.Files,
    modifier: Modifier = Modifier,
    initialPath: String? = null,
    initialLine: Int? = null,
    /** The hub connection: the pane reads again what failed once it is back online. */
    connection: StateFlow<ConnectionState>? = null,
    /** Optional machine home directory used to detect read-only folders outside home. */
    home: String? = null,
) {
    val asked = initialPath?.trim()?.takeIf { it.isNotEmpty() }
    // A path from the conversation that names its machine fully can open before the session's folder is known.
    val base = cwd.ifBlank { asked?.takeIf { it.startsWith("/") || FilesPaths.isHome(it) }?.let { start ->
        if (FilesPaths.namesDirectory(start)) FilesPaths.resolve(start, "/") else FilesPaths.parent(FilesPaths.resolve(start, "/")) ?: "/"
    }.orEmpty() }
    key(session, base, api, asked, initialLine, connection) {
        if (base.isBlank()) {
            JListPage(stringResource(R.string.files_title), modifier, onBack = onBackToChat) {
                item { JEmptyState(stringResource(R.string.files_no_folder_title), stringResource(R.string.files_no_folder_message),
                    action = { JButton(stringResource(R.string.files_back_to_chat), onBackToChat) }) }
            }
        } else {
            val scope = rememberCoroutineScope()
            val context = LocalContext.current
            val resources = LocalResources.current
            val controller = remember { FilesController(api, session.machineId, base, scope, { filesLoadError(resources, it) },
                { resources.getString(if (it) R.string.files_git_pulled else R.string.files_git_pull_current) }, connection) }
            val images = remember { MarkdownImages(api, session.machineId, base) }
            val downloads = rememberFileDownloadHandle(controller)
            val state by controller.state.collectAsStateWithLifecycle()
            var pane by rememberSaveable { mutableStateOf(if (asked != null) FilesPane.Files else initialPane) }
            LaunchedEffect(controller) { controller.start(asked, initialLine) }
            DisposableEffect(context) {
                val appCacheDir = context.cacheDir
                onDispose {
                    kotlinx.coroutines.CoroutineScope(Dispatchers.IO).launch {
                        ArchiveEntryCache.clear(appCacheDir)
                    }
                }
            }
            val back: () -> Unit = { if (!controller.back(pane)) onBackToChat() }
            BackHandler(onBack = back)
            Box(modifier.fillMaxSize()) {
                when (val top = state.selection) {
                    null -> FilesBrowser(state, controller, downloads, home, pane, { pane = it }, onBackToChat, onInsertPath)
                    is FileSelection.Commit -> CommitPage(top.hash, state, controller, back)
                    is FileSelection.CommitFile -> CommitFilePage(top, state, controller, back)
                    is FileSelection.Compare -> ComparePage(top, state, controller, back)
                    is FileSelection.ArchiveEntry -> ArchiveEntryPage(top, controller, images, back, downloads)
                    is FileSelection.File -> {
                        val openArchive = state.archive
                        if (openArchive != null) ArchiveBrowserPage(openArchive, controller, downloads, back)
                        else FilePreview(state, controller, images, onInsertPath, back, downloads)
                    }
                    else -> FilePreview(state, controller, images, onInsertPath, back, downloads)
                }
            }
        }
    }
}

@Composable
private fun FilesBrowser(
    state: FilesState,
    controller: FilesController,
    downloads: FileDownloadHandle,
    home: String?,
    pane: FilesPane,
    onPane: (FilesPane) -> Unit,
    onBackToChat: () -> Unit,
    onInsertPath: (String) -> Unit,
) {
    val copy = rememberCopy()
    val pathCopied = stringResource(R.string.files_path_copied)
    var hidden by rememberShowHidden()
    var menu by remember { mutableStateOf(false) }
    var createMenu by remember { mutableStateOf(false) }
    var creating by rememberSaveable { mutableStateOf<NewItemKind?>(null) }
    var renaming by rememberSaveable { mutableStateOf<String?>(null) }
    var trashing by remember { mutableStateOf<List<String>?>(null) }
    var moveOrCopy by remember { mutableStateOf<MoveOrCopyRequest?>(null) }
    var compressing by remember { mutableStateOf<Pair<List<String>, String>?>(null) }
    val here = state.here
    var selecting by rememberSaveable(here) { mutableStateOf(false) }
    var selectedPaths by rememberSaveable(here) { mutableStateOf<List<String>>(emptyList()) }
    val moveStatus by controller.moveStatus.collectAsStateWithLifecycle()
    val remoteOperation by controller.remoteOperation.collectAsStateWithLifecycle()
    val copyConflict by controller.copyConflict.collectAsStateWithLifecycle()
    val downloadProgress by downloads.coordinator.progress.collectAsStateWithLifecycle()
    val activeDownload = downloadProgress
    val report = rememberFileEditReport(controller)
    val feedback = LocalAppFeedback.current
    val resources = LocalResources.current
    val writable = FilesPaths.isWritable(here, home)
    val opBusy = moveStatus != null || remoteOperation != null
    val canEdit = controller.editsFiles && writable && !opBusy
    val canCopy = controller.copiesFiles && writable && !opBusy
    val canZipWrite = controller.zipsFiles && writable && !opBusy
    val canZipDownload = controller.zipsFiles
    val canCreateFolder = controller.createsFolders && writable && !opBusy
    val canCreateText = controller.writesTextFiles && writable && !opBusy
    val placement = rememberSecondaryPlacement(SecondaryPlacementRegion.FileBrowser)
    val workspace = rememberSecondaryPlacement(SecondaryPlacementRegion.FileWorkspace)
    val canShowGit = state.git?.isRepo != false
    val showingGit = pane == FilesPane.Git && canShowGit
    val filesLabel = stringResource(R.string.files_pane_files)
    val gitLabel = "Git"
    val refreshLabel = stringResource(R.string.files_refresh)
    val historyLabel = stringResource(R.string.files_git_history)
    val refreshEnabled = !state.directoryLoading && !state.gitLoading
    val refresh = { controller.directory(); controller.refreshGit(); Unit }
    var showHistory by remember { mutableStateOf(false) }
    var workspaceMenu by remember { mutableStateOf(false) }
    val visibleEntries = remember(state.directory, hidden) {
        state.directory?.entries.orEmpty()
            .filter { hidden || !it.name.startsWith('.') }
            .sortedWith(compareByDescending<SessionFileEntry> { it.dir }.thenBy { it.name.lowercase() })
    }
    val baseDir = state.directory?.path?.ifEmpty { here } ?: here
    val entryByPath = remember(visibleEntries, baseDir) {
        visibleEntries.associateBy { joinRemotePath(baseDir, it.name) }
    }
    val selectedSet = remember(selectedPaths, entryByPath) {
        selectedPaths.filterTo(LinkedHashSet()) { it in entryByPath }
    }
    val selectedEntries = remember(selectedSet, entryByPath) {
        selectedSet.mapNotNull { path -> entryByPath[path]?.let { path to it } }
    }
    val exitSelection = {
        selecting = false
        selectedPaths = emptyList()
    }
    BackHandler(enabled = selecting) { exitSelection() }

    val archiveDefaultName = stringResource(R.string.files_archive_default_name)
    val startCompressSheet: (List<Pair<String, SessionFileEntry>>) -> Unit = { items ->
        if (items.isNotEmpty()) {
            val single = items.singleOrNull()
            val suggested = FilesPaths.defaultArchiveName(
                names = items.map { it.second.name },
                fallback = archiveDefaultName,
                isDir = single?.second?.dir == true,
            )
            compressing = items.map { it.first } to suggested
        }
    }
    val startDuplicate: (List<String>) -> Unit = { paths ->
        if (paths.isNotEmpty()) {
            val label = resources.getString(R.string.files_op_duplicating_label, FilesPaths.name(paths.first()))
            controller.duplicate(paths, label, report)
        }
    }
    val copyLabelFor: (List<MoveSource>) -> String = { sources ->
        if (sources.size == 1) {
            resources.getString(R.string.files_op_copying_label, FilesPaths.name(sources.first().path))
        } else {
            resources.getQuantityString(R.plurals.files_op_copying_many_label, sources.size, sources.size)
        }
    }

    val workspaceActions = workspace.order(listOf(WorkspaceBrowser, WorkspaceGit, GitRefresh, GitHistory))
    val overflow = workspaceActions.filter(workspace::more).mapNotNull { action ->
        when (action) {
            WorkspaceBrowser -> JAction(filesLabel, PersonaIcons.folder, checked = !showingGit) { onPane(FilesPane.Files) }
            WorkspaceGit -> if (canShowGit) JAction(gitLabel, PersonaIcons.gitBranch, checked = showingGit) { onPane(FilesPane.Git) } else null
            GitRefresh -> if (showingGit) JAction(refreshLabel, PersonaIcons.retry, enabled = refreshEnabled, onClick = refresh) else null
            GitHistory -> if (showingGit && state.git?.isRepo == true) JAction(historyLabel, PersonaIcons.time, checked = showHistory) {
                showHistory = !showHistory
            } else null
            else -> null
        }
    }
    val folderActions = placement.menu(buildList {
        if (canCreateFolder) add(null to JAction(stringResource(R.string.files_new_folder), PersonaIcons.folder) { creating = NewItemKind.Folder })
        if (canCreateText) add(null to JAction(stringResource(R.string.files_new_text), PersonaIcons.fileText) { creating = NewItemKind.TextFile })
        if (visibleEntries.isNotEmpty()) {
            add(null to JAction(stringResource(R.string.files_select), PersonaIcons.todo, separatorBefore = canCreateFolder || canCreateText) {
                selecting = true
                selectedPaths = emptyList()
            })
        }
        if (canZipDownload) {
            add(
                null to JAction(
                    stringResource(R.string.files_download_folder_zip),
                    PersonaIcons.down,
                    enabled = activeDownload == null,
                ) {
                    val zipName = FilesPaths.ensureZipExtension(FilesPaths.name(here).takeIf { it != "/" } ?: archiveDefaultName)
                    downloads.saveDefault(FileDownloadTarget.forZip(listOf(here), zipName))
                },
            )
        }
        add(FileHidden to JAction(stringResource(R.string.files_show_hidden), PhIcons.Eye, checked = hidden, separatorBefore = true) { hidden = !hidden })
        state.parent?.let { add(null to JAction(stringResource(R.string.files_parent_folder), PhIcons.ArrowUp) { controller.up() }) }
        add(FileCopyPath to JAction(stringResource(R.string.files_copy_folder), PhIcons.Copy) { copy(here, pathCopied) })
        add(null to JAction(stringResource(R.string.files_insert_folder), PhIcons.CursorText) { onInsertPath(here) })
    })
    val createActions = buildList {
        if (canCreateFolder) add(JAction(stringResource(R.string.files_new_folder), PersonaIcons.folder) { creating = NewItemKind.Folder })
        if (canCreateText) add(JAction(stringResource(R.string.files_new_text), PersonaIcons.fileText) { creating = NewItemKind.TextFile })
    }
    val selectionDownloadAsZip = selectedEntries.size > 1 || selectedEntries.singleOrNull()?.second?.dir == true
    val selectionCanDownload = activeDownload == null && when {
        selectedEntries.isEmpty() -> false
        selectionDownloadAsZip -> canZipDownload
        else -> true
    }
    val hasBottomBar = activeDownload != null || remoteOperation != null || moveStatus == FileMove.Pending || (selecting && !showingGit)
    JListPage(
        title = FilesPaths.name(here), subtitle = here, onBack = { if (selecting) exitSelection() else onBackToChat() }, largeTitle = true,
        actions = {
            if (!showingGit || workspace.pinned(GitRefresh)) JIconButton(PersonaIcons.retry, refreshLabel, refresh, enabled = refreshEnabled)
            if (overflow.isNotEmpty()) Box {
                JIconButton(PersonaIcons.moreMenu, stringResource(R.string.files_options), { workspaceMenu = true })
                JMenu(workspaceMenu, { workspaceMenu = false }, overflow)
            }
        },
        bottomBar = if (hasBottomBar) ({
            Column(Modifier.fillMaxWidth()) {
                activeDownload?.let { FileDownloadBar(it, downloads.coordinator::cancel) }
                remoteOperation?.let { FileOperationBar(it, onCancel = { controller.cancelRemoteOperation(report) }) }
                if (moveStatus == FileMove.Pending) {
                    Box(Modifier.semantics { liveRegion = LiveRegionMode.Polite }) { Notice(stringResource(R.string.files_moving)) }
                }
                if (selecting && !showingGit) {
                    FileSelectionBar(
                        hasSelection = selectedEntries.isNotEmpty(),
                        downloadAsZip = selectionDownloadAsZip,
                        canDownload = selectionCanDownload,
                        canCopy = controller.copiesFiles && writable,
                        canMove = controller.editsFiles && writable,
                        canCompress = controller.zipsFiles && writable,
                        canTrash = controller.editsFiles && writable,
                        busy = opBusy,
                        onDownload = {
                            val singleFile = selectedEntries.singleOrNull()?.takeIf { !it.second.dir }
                            if (singleFile != null) {
                                downloads.saveDefault(FileDownloadTarget.from(singleFile.first, singleFile.second, controller.cachedContent(singleFile.first)))
                            } else if (selectedEntries.isNotEmpty()) {
                                val singleDir = selectedEntries.singleOrNull()?.second?.takeIf { it.dir }
                                val zipName = FilesPaths.defaultArchiveName(
                                    names = selectedEntries.map { it.second.name },
                                    fallback = archiveDefaultName,
                                    isDir = singleDir != null,
                                )
                                downloads.saveDefault(FileDownloadTarget.forZip(selectedEntries.map { it.first }, zipName))
                            }
                            exitSelection()
                        },
                        onCopy = {
                            moveOrCopy = MoveOrCopyRequest(selectedEntries.map { MoveSource(it.first, it.second.dir) }, copying = true)
                            exitSelection()
                        },
                        onMove = {
                            moveOrCopy = MoveOrCopyRequest(selectedEntries.map { MoveSource(it.first, it.second.dir) }, copying = false)
                            exitSelection()
                        },
                        onCompress = {
                            startCompressSheet(selectedEntries)
                            exitSelection()
                        },
                        onTrash = {
                            trashing = selectedEntries.map { it.first }
                            exitSelection()
                        },
                    )
                }
            }
        }) else null,
    ) {
        item("panes") {
            val changes = state.git?.files?.size?.takeIf { it > 0 }
            val tabs = workspaceActions.filter(workspace::pinned).mapNotNull {
                when (it) {
                    WorkspaceBrowser -> FilesPane.Files to JSegment(filesLabel)
                    WorkspaceGit -> if (canShowGit) FilesPane.Git to JSegment(gitLabel, count = changes) else null
                    else -> null
                }
            }
            val chat = JSegment(stringResource(R.string.files_pane_chat))
            val active = if (showingGit) FilesPane.Git else FilesPane.Files
            JSegmented(listOf(chat) + tabs.map { it.second }, tabs.indexOfFirst { it.first == active }.let { if (it < 0) -1 else it + 1 },
                {
                    exitSelection()
                    if (it == 0) onBackToChat() else onPane(tabs[it - 1].first)
                },
                Modifier.padding(vertical = Tokens.Space.s))
        }
        if (!showingGit) {
            item("crumbs") {
                if (selecting) {
                    val allPaths = visibleEntries.map { joinRemotePath(baseDir, it.name) }
                    val allSelected = allPaths.isNotEmpty() && selectedSet.size >= allPaths.size
                    FileSelectionHeader(
                        selectedCount = selectedSet.size,
                        allSelected = allSelected,
                        onCancel = exitSelection,
                        onToggleAll = { selectedPaths = if (allSelected) emptyList() else allPaths },
                    )
                } else {
                    Row(verticalAlignment = Alignment.CenterVertically) {
                        if (state.belowRoot) JIconButton(PhIcons.ArrowUp, stringResource(R.string.files_up), controller::up)
                        Crumbs(state.crumbs, onPick = { controller.directory(it) }, modifier = Modifier.weight(1f))
                        if (createActions.isNotEmpty()) Box {
                            JIconButton(
                                icon = PersonaIcons.add,
                                contentDescription = stringResource(R.string.files_new),
                                onClick = {
                                    if (createActions.size == 1) {
                                        creating = if (canCreateFolder) NewItemKind.Folder else NewItemKind.TextFile
                                    } else {
                                        createMenu = true
                                    }
                                },
                                modifier = Modifier.testTag("files-new-action"),
                            )
                            JMenu(createMenu, { createMenu = false }, createActions)
                        }
                        if (folderActions.isNotEmpty()) JIconButton(PhIcons.DotsThree, stringResource(R.string.files_options), { menu = true })
                    }
                }
            }
            filesBrowser(
                state = state,
                controller = controller,
                hidden = hidden,
                insert = onInsertPath,
                placement = placement,
                downloads = downloads,
                downloadBusy = activeDownload != null,
                canZipDownload = canZipDownload,
                selecting = selecting,
                selectedPaths = selectedSet,
                onToggleSelect = { path ->
                    selectedPaths = if (path in selectedSet) selectedPaths.filterNot { it == path } else selectedPaths + path
                },
                onStartSelect = { path ->
                    selecting = true
                    selectedPaths = listOf(path)
                },
                rename = if (canEdit) ({ renaming = it }) else null,
                duplicate = if (canCopy) ({ path -> startDuplicate(listOf(path)) }) else null,
                copyTo = if (canCopy) ({ src -> moveOrCopy = MoveOrCopyRequest(listOf(src), copying = true) }) else null,
                move = if (canEdit) ({ src -> moveOrCopy = MoveOrCopyRequest(listOf(src), copying = false) }) else null,
                compress = if (canZipWrite) ({ path, entry -> startCompressSheet(listOf(path to entry)) }) else null,
                trash = if (canEdit) ({ trashing = listOf(it) }) else null,
            )
        } else gitBrowser(state, controller, includeHistory = workspace.pinned(GitHistory) || workspace.more(GitHistory) && showHistory)
    }
    if (menu && folderActions.isNotEmpty()) JActionSheet(folderActions, { menu = false }, title = stringResource(R.string.files_folder_actions))
    creating?.let { kind ->
        var createdFile by remember(kind, here) { mutableStateOf<SessionWrittenFile?>(null) }
        NewFileSheet(
            kind = kind,
            folderName = FilesPaths.name(here),
            onCreate = { name ->
                if (kind == NewItemKind.Folder) {
                    controller.createFolder(here, name)
                } else {
                    val written = controller.createTextFile(here, name)
                    createdFile = written
                    written.path
                }
            },
            onCreated = { path, name ->
                if (kind == NewItemKind.Folder) {
                    feedback?.notice(resources.getString(R.string.files_new_created_folder, name), FeedbackStyle.Success)
                } else {
                    val written = createdFile
                    if (written != null) controller.openCreatedTextFile(written)
                    else controller.push(FileSelection.File(path, startEditing = true))
                }
            },
            onDismiss = { creating = null },
        )
    }
    compressing?.let { (paths, initialName) ->
        CompressArchiveSheet(
            folderName = FilesPaths.name(here),
            initialName = initialName,
            onCompress = { archiveName ->
                val label = resources.getString(R.string.files_op_compressing_label, archiveName)
                controller.compress(paths, here, archiveName, label, report)
            },
            onDismiss = { compressing = null },
        )
    }
    renaming?.let { path -> RenameFileDialog(FilesPaths.name(path), { controller.rename(path, it, report) }, { renaming = null }) }
    trashing?.let { paths -> TrashFileDialog(paths, { controller.trash(paths, report) }, { trashing = null }) }
    moveOrCopy?.let { request ->
        MoveDestinationSheet(request, controller, hidden, onDismiss = { moveOrCopy = null }) { destination ->
            moveOrCopy = null
            if (request.copying) {
                controller.copy(request.sources, destination, copyLabelFor(request.sources), report)
            } else {
                controller.move(request.sources, destination, report)
            }
        }
    }
    (moveStatus as? FileMove.Conflict)?.let { conflict ->
        MoveConflictDialog(conflict) { policy -> controller.answerMove(conflict, policy, report) }
    }
    copyConflict?.let { conflict ->
        CopyConflictDialog(conflict) { choice ->
            controller.answerCopyConflict(conflict, choice, copyLabelFor(conflict.sources), report)
        }
    }
}

/** The folders from the breadcrumb's top down to the one shown, as chips; it follows you to the end as you go in. */
@Composable
private fun Crumbs(levels: List<Pair<String, String>>, onPick: (String) -> Unit, modifier: Modifier) {
    val list = rememberLazyListState()
    LaunchedEffect(levels.size, levels.lastOrNull()) { if (levels.isNotEmpty()) list.animateScrollToItem(levels.lastIndex) }
    LazyRow(modifier, list, verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
        itemsIndexed(levels, key = { _, (_, path) -> path }) { index, (name, path) ->
            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                if (index > 0) JIcon(PhIcons.CaretRight, null, size = Tokens.Space.m, tint = PersonaTheme.palette.ink3)
                val current = index == levels.lastIndex
                JChip(name, selected = current, onClick = { if (!current) onPick(path) })
            }
        }
    }
}

/** File changes and single-file or folder ZIP downloads are offered through each row's menu. */
private fun LazyListScope.filesBrowser(
    state: FilesState,
    controller: FilesController,
    hidden: Boolean,
    insert: (String) -> Unit,
    placement: SecondaryPlacement,
    downloads: FileDownloadHandle? = null,
    downloadBusy: Boolean = false,
    canZipDownload: Boolean = false,
    selecting: Boolean = false,
    selectedPaths: Set<String> = emptySet(),
    onToggleSelect: (String) -> Unit = {},
    onStartSelect: ((String) -> Unit)? = null,
    rename: ((String) -> Unit)? = null,
    duplicate: ((String) -> Unit)? = null,
    copyTo: ((MoveSource) -> Unit)? = null,
    move: ((MoveSource) -> Unit)? = null,
    compress: ((String, SessionFileEntry) -> Unit)? = null,
    trash: ((String) -> Unit)? = null,
) {
    val listing = state.directory
    when {
        listing == null && state.directoryError != null -> item { RetryState(stringResource(R.string.files_folder_failed), state.directoryError) { controller.directory() } }
        listing == null -> item { Loading() }
        else -> {
            if (state.directoryError != null) item("stale") { Notice(stringResource(R.string.files_refresh_failed, state.directoryError), padded = false) }
            val entries = listing.entries.filter { hidden || !it.name.startsWith('.') }
                .sortedWith(compareByDescending<SessionFileEntry> { it.dir }.thenBy { it.name.lowercase() })
            if (entries.isEmpty()) item {
                if (listing.entries.isEmpty()) JEmptyState(stringResource(R.string.files_empty_folder), stringResource(R.string.files_empty_folder_message))
                else JEmptyState(stringResource(R.string.files_only_hidden), stringResource(R.string.files_only_hidden_message))
            }
            val now = Instant.now()
            itemsIndexed(entries, key = { _, it -> "entry:${it.name}" }, contentType = { _, _ -> "entry" }) { index, entry ->
                val copyText = rememberCopy()
                val pathCopied = stringResource(R.string.files_path_copied)
                val path = joinRemotePath(listing.path.ifEmpty { state.here }, entry.name)
                JGroupItem(GroupPosition.of(index, entries.size)) {
                    // Pictures, documents and videos show the machine's thumbnail in place of the icon (iOS FilesPane, #1370).
                    val thumbnail = if (!entry.dir && FileThumbnails.wanted(entry.name, entry.size)) controller.thumbnail(path, entry.size, entry.mtime) else null
                    val target: (() -> FileDownloadTarget)? = when {
                        downloads == null -> null
                        !entry.dir -> ({ FileDownloadTarget.from(path, entry, controller.cachedContent(path)) })
                        canZipDownload -> ({ FileDownloadTarget.forZip(listOf(path), FilesPaths.ensureZipExtension(entry.name)) })
                        else -> null
                    }
                    FileRow(
                        entry = entry,
                        change = gitChange(state.git, path, entry.dir),
                        now = now,
                        placement = placement,
                        thumbnail = thumbnail,
                        selecting = selecting,
                        selected = path in selectedPaths,
                        open = {
                            if (selecting) onToggleSelect(path)
                            else if (entry.dir) controller.directory(path)
                            else controller.push(FileSelection.File(path))
                        },
                        copy = { copyText(path, pathCopied) },
                        insert = { insert(path) },
                        select = onStartSelect?.let { { it(path) } },
                        download = target?.let { t -> { downloads!!.saveDefault(t()) } },
                        saveAs = target?.let { t -> { downloads!!.saveAs(t()) } },
                        share = target?.let { t -> { downloads!!.share(t()) } },
                        downloadBusy = downloadBusy,
                        rename = rename?.let { { it(path) } },
                        duplicate = duplicate?.let { { it(path) } },
                        copyTo = copyTo?.let { { it(MoveSource(path, entry.dir)) } },
                        move = move?.let { { it(MoveSource(path, entry.dir)) } },
                        compress = compress?.let { { it(path, entry) } },
                        trash = trash?.let { { it(path) } },
                    )
                }
            }
            if (listing.truncated) item { Notice(stringResource(R.string.files_too_many, LocalizedFormats.number(MAX_LISTED, currentLocale)), padded = false) }
        }
    }
}

/**
 * One entry: its kind, the name (a hidden one quieter), size and when it changed, the Git change, ⋯. Its menu (⋯ or a long
 * press) inserts or copies the path, downloads or shares a file (or folder as ZIP), and offers the available file changes.
 */
@Composable
private fun FileRow(
    entry: SessionFileEntry,
    change: SessionGitFile?,
    now: Instant,
    placement: SecondaryPlacement,
    open: () -> Unit,
    copy: () -> Unit,
    insert: () -> Unit,
    thumbnail: Pair<String, suspend (Int) -> ByteArray?>? = null,
    selecting: Boolean = false,
    selected: Boolean = false,
    select: (() -> Unit)? = null,
    download: (() -> Unit)? = null,
    saveAs: (() -> Unit)? = null,
    share: (() -> Unit)? = null,
    downloadBusy: Boolean = false,
    rename: (() -> Unit)? = null,
    duplicate: (() -> Unit)? = null,
    copyTo: (() -> Unit)? = null,
    move: (() -> Unit)? = null,
    compress: (() -> Unit)? = null,
    trash: (() -> Unit)? = null,
) {
    var menu by remember { mutableStateOf(false) }
    val palette = PersonaTheme.palette
    val resources = LocalResources.current
    val meta = listOfNotNull(if (entry.dir) stringResource(R.string.files_folder) else fileSize(entry.size, currentLocale),
        fileDate(resources, entry.mtime, now), if (entry.symlink) stringResource(R.string.files_symlink) else null)
    val actions = placement.menu(buildList {
        add(null to JAction(stringResource(R.string.files_insert_path), PhIcons.CursorText, onClick = insert))
        add(FileCopyPath to JAction(stringResource(R.string.files_copy_path), PhIcons.Copy, onClick = copy))
        select?.let { add(null to JAction(stringResource(R.string.files_select), PersonaIcons.todo, onClick = it)) }
        download?.let {
            val label = stringResource(if (entry.dir) R.string.files_download_zip else R.string.files_download)
            add(DownloadPlacement to JAction(label, PersonaIcons.down, enabled = !downloadBusy, separatorBefore = true, onClick = it))
        }
        saveAs?.let { add(null to JAction(stringResource(R.string.files_save_as), PersonaIcons.folder, enabled = !downloadBusy, separatorBefore = download == null, onClick = it)) }
        share?.let { add(null to JAction(stringResource(R.string.files_share), PersonaIcons.share, enabled = !downloadBusy, separatorBefore = download == null && saveAs == null, onClick = it)) }
        var editSeparated = false
        rename?.let {
            add(FileRename to JAction(stringResource(R.string.files_rename), PersonaIcons.edit, separatorBefore = !editSeparated, onClick = it))
            editSeparated = true
        }
        duplicate?.let {
            add(null to JAction(stringResource(R.string.files_duplicate), PersonaIcons.copy, separatorBefore = !editSeparated, onClick = it))
            editSeparated = true
        }
        copyTo?.let {
            add(null to JAction(stringResource(R.string.files_copy_to), PersonaIcons.copy, separatorBefore = !editSeparated, onClick = it))
            editSeparated = true
        }
        move?.let {
            add(MovePlacement to JAction(stringResource(R.string.files_move), PersonaIcons.folder, separatorBefore = !editSeparated, onClick = it))
            editSeparated = true
        }
        compress?.let {
            add(null to JAction(stringResource(R.string.files_compress), PersonaIcons.archive, separatorBefore = !editSeparated, onClick = it))
            editSeparated = true
        }
        trash?.let {
            add(FileDelete to JAction(stringResource(R.string.files_trash), PersonaIcons.delete, destructive = true, separatorBefore = !editSeparated, onClick = it))
        }
    })
    JRow(
        onClick = open,
        onLongClick = if (selecting || actions.isEmpty()) null else ({ menu = true }),
        trailing = {
            Row(verticalAlignment = Alignment.CenterVertically) {
                if (change != null) {
                    if (entry.dir) JTag(stringResource(R.string.files_changed), status = if (change.conflicted) Status.NeedsYou else Status.Unknown) else GitLetter(change)
                }
                if (!selecting && actions.isNotEmpty()) {
                    JIconButton(PhIcons.DotsThree, stringResource(R.string.files_entry_actions, entry.name), { menu = true })
                }
            }
        },
    ) {
        if (selecting) {
            FileSelectionMark(selected)
            Spacer(Modifier.width(Tokens.Space.m))
        }
        if (thumbnail != null) FileThumbnailIcon(thumbnail.first, fileIcon(entry.name), thumbnail.second)
        else JIcon(if (entry.dir) PhIcons.FolderSimple else fileIcon(entry.name), null, tint = palette.ink2, decorative = true)
        Spacer(Modifier.width(Tokens.Space.l))
        Column(Modifier.weight(1f)) {
            Text(entry.name, style = PersonaTheme.type.body, color = if (entry.name.startsWith('.')) palette.ink2 else palette.ink,
                maxLines = 1, overflow = TextOverflow.Ellipsis)
            Text(meta.joinToString("  "), style = PersonaTheme.type.caption.copy(fontWeight = FontWeight.Normal), color = palette.ink2,
                maxLines = 1, overflow = TextOverflow.Ellipsis)
        }
    }
    if (menu && actions.isNotEmpty()) JActionSheet(actions, { menu = false }, entry.name)
}

/** The icon of a file by its kind: archives, documents, images, code and config, anything else. */
internal fun fileIcon(name: String): PhIcon = when {
    ArchiveFileType.matches(name) -> PersonaIcons.archive
    FilesPaths.extension(name) in setOf("md", "markdown", "mdx", "txt", "rtf", "pdf") -> PhIcons.FileText
    FilesPaths.extension(name) in setOf("png", "jpg", "jpeg", "gif", "webp", "heic", "bmp", "svg") -> PhIcons.Image
    FilesPaths.extension(name) in setOf(
        "kt", "kts", "java", "go", "rs", "swift", "ts", "tsx", "js", "jsx", "py", "rb", "c", "h", "cpp", "m", "sh", "zsh",
        "json", "yaml", "yml", "toml", "xml", "html", "css", "sql", "gradle", "plist",
    ) -> PhIcons.Code
    else -> PhIcons.File
}

@Composable internal fun OneLine(text: String) { Text(text, style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink2, maxLines = 1, softWrap = false, overflow = TextOverflow.Ellipsis) }

/** A line of explanation. [padded]: on its own the page's side margin; inside a list page that already has it, none. */
@Composable internal fun Notice(text: String, padded: Boolean = true) {
    Text(text, Modifier.padding(horizontal = if (padded) pagePadding else Tokens.Space.xs, vertical = Tokens.Space.s),
        style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink2)
}

@Composable internal fun Loading() { JLoading() }

@Composable internal fun RetryState(title: String, message: String, retry: () -> Unit) {
    JEmptyState(title, message, action = { JButton(stringResource(R.string.files_retry), retry, kind = JButtonKind.Secondary) })
}

/** The most entries a folder listing brings (the node cuts it there and says it's truncated). */
internal const val MAX_LISTED = 2000
