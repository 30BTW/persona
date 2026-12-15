package persona.feature.assistant.artifacts

import android.net.Uri
import android.provider.OpenableColumns
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.style.TextOverflow
import java.io.ByteArrayOutputStream
import java.io.InputStream
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import persona.core.contracts.ARTIFACT_EXPIRY_CHOICES
import persona.core.contracts.Artifact
import persona.core.contracts.ArtifactConfig
import persona.core.contracts.ArtifactDraftDetailResponse
import persona.core.contracts.ArtifactNetworkLevel
import persona.core.contracts.ArtifactSourceKind
import persona.core.contracts.ArtifactVersion
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
import persona.core.designsystem.JCard
import persona.core.designsystem.JChip
import persona.core.designsystem.JDialog
import persona.core.designsystem.JDivider
import persona.core.designsystem.JLoading
import persona.core.designsystem.JNotice
import persona.core.designsystem.JSheet
import persona.core.designsystem.JSwitchRow
import persona.core.designsystem.JTag
import persona.core.designsystem.JTextField
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.Tone
import persona.core.designsystem.icons.PersonaIcons
import persona.core.domain.artifacts.DraftPublishOutcome
import persona.core.domain.artifacts.defaultTitleFromFileName
import persona.core.domain.artifacts.formatArtifactBytes
import persona.core.domain.artifacts.inferUploadContentType
import persona.core.domain.artifacts.isOnline
import persona.core.domain.artifacts.normalizeDraftExpiryChoice
import persona.core.domain.artifacts.normalizeExpiryDays
import persona.core.domain.artifacts.normalizeNetworkLevel
import persona.feature.chat.ArtifactAutoUpdateOptInRow
import persona.feature.chat.ArtifactDraftMetadataRow
import persona.feature.chat.ArtifactExpirySelector
import persona.feature.chat.ArtifactOriginLine
import persona.feature.chat.ArtifactPreviewBar
import persona.feature.chat.ArtifactWarningsBox
import persona.feature.chat.artifactExpiryLabel
import persona.feature.chat.artifactNetworkHint
import persona.feature.chat.artifactNetworkLabel
import persona.feature.chat.formatArtifactTimestamp
import persona.core.designsystem.R as DesignR

internal const val DEFAULT_MAX_UPLOAD_BYTES = 20L * 1024L * 1024L
internal const val HARD_MAX_UPLOAD_BYTES = 50L * 1024L * 1024L

internal fun effectiveUploadLimitBytes(config: ArtifactConfig): Long {
    val serverLimit = config.limits.maxSiteBytes
    return if (serverLimit > 0L) minOf(serverLimit, HARD_MAX_UPLOAD_BYTES) else DEFAULT_MAX_UPLOAD_BYTES
}

internal fun readBoundedBytes(input: InputStream, maxBytes: Long): ByteArray? {
    if (maxBytes <= 0L) return null
    val output = ByteArrayOutputStream()
    val buffer = ByteArray(8 * 1024)
    var total = 0L
    while (true) {
        val read = input.read(buffer)
        if (read < 0) break
        if (read == 0) continue
        total += read
        if (total > maxBytes) return null
        output.write(buffer, 0, read)
    }
    return output.toByteArray()
}

private sealed interface PickedUploadOutcome {
    data class Ok(val file: PickedUploadFile) : PickedUploadOutcome
    data object InvalidType : PickedUploadOutcome
    data class TooLarge(val maxBytes: Long) : PickedUploadOutcome
}

private val UploadNetworkOptions = listOf(
    ArtifactNetworkLevel.Offline,
    ArtifactNetworkLevel.Standard,
    ArtifactNetworkLevel.Open,
)

private data class PickedUploadFile(
    val displayName: String,
    val contentType: String,
    val bytes: ByteArray,
)

@Composable
internal fun RevokeArtifactDialog(
    artifact: Artifact,
    busy: Boolean,
    onConfirm: () -> Unit,
    onDismiss: () -> Unit,
) {
    JDialog(
        onDismiss = onDismiss,
        title = stringResource(DesignR.string.designsystem_web_publishing_revoke_confirm_title),
        text = stringResource(DesignR.string.designsystem_web_publishing_revoke_confirm_body, artifact.title),
        confirm = stringResource(DesignR.string.designsystem_web_publishing_confirm_revoke) to onConfirm,
        dismiss = stringResource(DesignR.string.designsystem_web_publishing_cancel) to onDismiss,
        destructive = true,
        confirmLoading = busy,
    )
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun ArtifactExpirySheet(
    artifact: Artifact,
    busy: Boolean,
    onSelectDays: (Int) -> Unit,
    onDismiss: () -> Unit,
) {
    JSheet(
        onDismiss = onDismiss,
        title = stringResource(DesignR.string.designsystem_web_publishing_extend_title),
        dismissible = !busy,
    ) {
        Column(
            modifier = Modifier.fillMaxWidth(),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.m),
        ) {
            Text(
                text = artifact.title,
                style = PersonaTheme.type.headline,
                color = PersonaTheme.palette.ink,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
            FlowRow(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
                verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            ) {
                for (days in ARTIFACT_EXPIRY_CHOICES) {
                    JButton(
                        text = artifactExpiryLabel(days),
                        onClick = { onSelectDays(days) },
                        modifier = Modifier.testTag("artifact-extend-choice-$days"),
                        kind = JButtonKind.Secondary,
                        size = JButtonSize.Medium,
                        enabled = !busy,
                    )
                }
            }
        }
    }
}

@Composable
internal fun ArtifactVersionsSheet(
    artifact: Artifact,
    loadVersions: suspend (String) -> List<ArtifactVersion>,
    onRestore: suspend (Artifact, Int) -> Unit,
    onDismiss: () -> Unit,
) {
    val scope = rememberCoroutineScope()
    var versions by remember(artifact.artifactId) { mutableStateOf<List<ArtifactVersion>?>(null) }
    var loading by remember(artifact.artifactId) { mutableStateOf(true) }
    var error by remember(artifact.artifactId) { mutableStateOf<String?>(null) }
    var confirmingVersion by remember(artifact.artifactId) { mutableStateOf<ArtifactVersion?>(null) }
    var restoring by remember(artifact.artifactId) { mutableStateOf(false) }

    LaunchedEffect(artifact.artifactId, artifact.currentVersion) {
        loading = true
        error = null
        try {
            versions = loadVersions(artifact.artifactId)
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (failure: Exception) {
            error = failure.message ?: failure::class.simpleName
        } finally {
            loading = false
        }
    }

    JSheet(
        onDismiss = onDismiss,
        title = stringResource(DesignR.string.designsystem_web_publishing_versions_heading),
        scrollable = true,
        dismissible = !restoring,
    ) {
        Column(
            modifier = Modifier.fillMaxWidth().testTag("artifact-versions-sheet"),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        ) {
            Text(
                text = artifact.title,
                style = PersonaTheme.type.callout,
                color = PersonaTheme.palette.ink2,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
            when {
                loading -> JLoading()
                error != null -> JNotice(text = error!!, status = Status.Offline, icon = PersonaIcons.error)
                versions.isNullOrEmpty() -> Text(
                    text = stringResource(DesignR.string.designsystem_web_publishing_versions_empty),
                    style = PersonaTheme.type.callout,
                    color = PersonaTheme.palette.ink2,
                )
                else -> {
                    val list = versions.orEmpty()
                    val canRestore = artifact.isOnline()
                    list.forEachIndexed { index, version ->
                        if (index > 0) JDivider()
                        ArtifactVersionRow(
                            version = version,
                            isCurrent = version.version == artifact.currentVersion,
                            canRestore = canRestore && !restoring,
                            onRestoreClick = { confirmingVersion = version },
                        )
                    }
                }
            }
        }
    }

    confirmingVersion?.let { target ->
        JDialog(
            onDismiss = { if (!restoring) confirmingVersion = null },
            title = stringResource(DesignR.string.designsystem_web_publishing_restore_confirm_title, target.version),
            text = stringResource(
                DesignR.string.designsystem_web_publishing_restore_confirm_body,
                artifact.currentVersion + 1,
                target.version,
            ),
            confirm = stringResource(DesignR.string.designsystem_web_publishing_restore_confirm_action, target.version) to {
                restoring = true
                error = null
                scope.launch {
                    try {
                        onRestore(artifact, target.version)
                        confirmingVersion = null
                        onDismiss()
                    } catch (cancelled: CancellationException) {
                        throw cancelled
                    } catch (failure: Exception) {
                        error = failure.message ?: failure::class.simpleName
                        confirmingVersion = null
                    } finally {
                        restoring = false
                    }
                }
            },
            dismiss = stringResource(DesignR.string.designsystem_web_publishing_cancel) to {
                if (!restoring) confirmingVersion = null
            },
            confirmLoading = restoring,
        )
    }
}

@Composable
private fun ArtifactVersionRow(
    version: ArtifactVersion,
    isCurrent: Boolean,
    canRestore: Boolean,
    onRestoreClick: () -> Unit,
) {
    val palette = PersonaTheme.palette
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .padding(vertical = Tokens.Space.xs)
            .testTag("artifact-version-row-${version.version}"),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
    ) {
        Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs)) {
            Row(
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
            ) {
                Text(
                    text = stringResource(DesignR.string.designsystem_web_publishing_version_number, version.version),
                    style = PersonaTheme.type.bodyStrong,
                    color = palette.ink,
                )
                if (isCurrent) {
                    JTag(
                        text = stringResource(DesignR.string.designsystem_web_publishing_current_version),
                        tone = Tone.Positive,
                    )
                }
                Text(
                    text = versionKindLabel(version.byKind),
                    style = PersonaTheme.type.caption,
                    color = palette.ink2,
                )
            }
            val meta = buildList {
                add(
                    pluralStringResource(
                        DesignR.plurals.designsystem_web_publishing_files_and_size,
                        version.fileCount,
                        version.fileCount,
                        formatArtifactBytes(version.totalBytes),
                    ),
                )
                version.createdAt?.takeIf(String::isNotBlank)?.let { add(formatArtifactTimestamp(it)) }
            }.joinToString(" · ")
            Text(text = meta, style = PersonaTheme.type.caption, color = palette.ink3)
            version.note?.takeIf(String::isNotBlank)?.let { note ->
                Text(text = note, style = PersonaTheme.type.caption, color = palette.ink2, maxLines = 2, overflow = TextOverflow.Ellipsis)
            }
        }
        if (!isCurrent && canRestore) {
            JButton(
                text = stringResource(DesignR.string.designsystem_web_publishing_restore_action),
                onClick = onRestoreClick,
                modifier = Modifier.testTag("artifact-version-restore-${version.version}"),
                kind = JButtonKind.Secondary,
                size = JButtonSize.Small,
            )
        }
    }
}

@Composable
private fun versionKindLabel(kind: String): String = when (kind) {
    "auto_update", "assistant_auto" -> stringResource(DesignR.string.designsystem_web_publishing_version_by_auto_update)
    "agent_auto" -> stringResource(DesignR.string.designsystem_web_publishing_version_by_agent_auto)
    "agent_confirmed" -> stringResource(DesignR.string.designsystem_web_publishing_version_by_agent)
    "assistant_confirmed" -> stringResource(DesignR.string.designsystem_web_publishing_version_by_assistant)
    "rollback", "restore" -> stringResource(DesignR.string.designsystem_web_publishing_version_by_rollback)
    else -> stringResource(DesignR.string.designsystem_web_publishing_version_by_owner)
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun ArtifactUploadSheet(
    config: ArtifactConfig,
    onCreateDraft: suspend (
        bytes: ByteArray,
        contentType: String,
        title: String,
        summary: String?,
        networkLevel: ArtifactNetworkLevel,
        allowDownloads: Boolean,
        expiresInDays: Int,
    ) -> ArtifactDraftDetailResponse,
    onDraftCreated: (ArtifactDraftDetailResponse) -> Unit,
    onDismiss: () -> Unit,
) {
    val context = LocalContext.current
    val scope = rememberCoroutineScope()
    var picked by remember { mutableStateOf<PickedUploadFile?>(null) }
    var title by remember { mutableStateOf("") }
    var summary by remember { mutableStateOf("") }
    var network by remember(config) { mutableStateOf(normalizeNetworkLevel(config.defaultNetwork)) }
    var allowDownloads by remember(config) { mutableStateOf(config.defaultAllowDownloads) }
    var expiryDays by remember(config) { mutableIntStateOf(normalizeExpiryDays(config.defaultExpiryDays)) }
    var uploading by remember { mutableStateOf(false) }
    var error by remember { mutableStateOf<String?>(null) }

    val invalidTypeText = stringResource(DesignR.string.designsystem_web_publishing_invalid_file_type)
    val untitledFallback = stringResource(DesignR.string.designsystem_web_publishing_untitled_page)
    val maxUploadBytes = remember(config) { effectiveUploadLimitBytes(config) }

    val filePicker = rememberLauncherForActivityResult(ActivityResultContracts.OpenDocument()) { uri: Uri? ->
        if (uri == null) return@rememberLauncherForActivityResult
        scope.launch {
            error = null
            when (val outcome = withContext(Dispatchers.IO) { readPickedUploadFile(context, uri, maxUploadBytes) }) {
                is PickedUploadOutcome.Ok -> {
                    picked = outcome.file
                    if (title.isBlank()) title = defaultTitleFromFileName(outcome.file.displayName)
                }
                PickedUploadOutcome.InvalidType -> {
                    error = invalidTypeText
                }
                is PickedUploadOutcome.TooLarge -> {
                    error = context.getString(
                        DesignR.string.designsystem_web_publishing_file_too_large,
                        formatArtifactBytes(outcome.maxBytes),
                    )
                }
            }
        }
    }

    JSheet(
        onDismiss = onDismiss,
        title = stringResource(DesignR.string.designsystem_web_publishing_upload_title),
        scrollable = true,
        dismissible = !uploading,
    ) {
        Column(
            modifier = Modifier.fillMaxWidth().testTag("artifact-upload-sheet"),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.m),
        ) {
            JCard(padding = Tokens.Space.m) {
                Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                    picked?.let { file ->
                        Text(
                            text = "${file.displayName} (${formatArtifactBytes(file.bytes.size.toLong())})",
                            style = PersonaTheme.type.bodyStrong,
                            color = PersonaTheme.palette.ink,
                            maxLines = 2,
                            overflow = TextOverflow.Ellipsis,
                        )
                    }
                    JButton(
                        text = stringResource(
                            if (picked == null) DesignR.string.designsystem_web_publishing_pick_file
                            else DesignR.string.designsystem_web_publishing_replace_file,
                        ),
                        onClick = {
                            filePicker.launch(arrayOf("text/html", "application/zip", "application/x-zip-compressed", "*/*"))
                        },
                        modifier = Modifier.testTag("artifact-upload-pick"),
                        kind = JButtonKind.Secondary,
                        size = JButtonSize.Medium,
                        icon = PersonaIcons.file,
                        enabled = !uploading,
                    )
                }
            }

            JTextField(
                value = title,
                onValueChange = { title = it },
                label = stringResource(DesignR.string.designsystem_web_publishing_field_title),
                placeholder = stringResource(DesignR.string.designsystem_web_publishing_field_title_placeholder),
                singleLine = true,
                enabled = !uploading,
                modifier = Modifier.fillMaxWidth(),
            )

            JTextField(
                value = summary,
                onValueChange = { summary = it },
                label = stringResource(DesignR.string.designsystem_web_publishing_field_summary),
                placeholder = stringResource(DesignR.string.designsystem_web_publishing_field_summary_placeholder),
                singleLine = false,
                enabled = !uploading,
                modifier = Modifier.fillMaxWidth(),
            )

            Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                Text(
                    text = stringResource(DesignR.string.designsystem_web_publishing_network_label),
                    style = PersonaTheme.type.labelSmall,
                    color = PersonaTheme.palette.ink,
                )
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                    verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                ) {
                    for (option in UploadNetworkOptions) {
                        JChip(
                            text = artifactNetworkLabel(option),
                            selected = network == option,
                            onClick = if (!uploading) ({ network = option }) else null,
                        )
                    }
                }
                Text(
                    text = artifactNetworkHint(network),
                    style = PersonaTheme.type.caption,
                    color = PersonaTheme.palette.ink3,
                )
            }

            JSwitchRow(
                title = stringResource(DesignR.string.designsystem_web_publishing_allow_downloads_label),
                checked = allowDownloads,
                onCheckedChange = { allowDownloads = it },
                enabled = !uploading,
            )

            ArtifactExpirySelector(
                isUpdate = false,
                selected = expiryDays,
                currentExpiresAt = null,
                currentExpiryLongTerm = false,
                enabled = !uploading,
                onSelect = { expiryDays = normalizeExpiryDays(it) },
            )

            error?.let { err ->
                Text(text = err, style = PersonaTheme.type.caption, color = PersonaTheme.palette.danger.text)
            }

            FlowRow(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s, Alignment.End),
                verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            ) {
                JButton(
                    text = stringResource(DesignR.string.designsystem_web_publishing_cancel),
                    onClick = onDismiss,
                    kind = JButtonKind.Quiet,
                    size = JButtonSize.Medium,
                    enabled = !uploading,
                )
                JButton(
                    text = stringResource(DesignR.string.designsystem_web_publishing_create_draft_action),
                    onClick = {
                        val file = picked ?: return@JButton
                        uploading = true
                        error = null
                        scope.launch {
                            try {
                                val detail = onCreateDraft(
                                    file.bytes,
                                    file.contentType,
                                    title.trim().ifEmpty { defaultTitleFromFileName(file.displayName).ifEmpty { untitledFallback } },
                                    summary.trim().takeIf(String::isNotEmpty),
                                    network,
                                    allowDownloads,
                                    expiryDays,
                                )
                                onDraftCreated(detail)
                            } catch (cancelled: CancellationException) {
                                throw cancelled
                            } catch (failure: Exception) {
                                error = failure.message ?: failure::class.simpleName
                            } finally {
                                uploading = false
                            }
                        }
                    },
                    modifier = Modifier.testTag("artifact-upload-submit"),
                    kind = JButtonKind.Primary,
                    size = JButtonSize.Medium,
                    enabled = picked != null && !uploading,
                    loading = uploading,
                )
            }
        }
    }
}

private fun readPickedUploadFile(
    context: android.content.Context,
    uri: Uri,
    maxBytes: Long,
): PickedUploadOutcome {
    val resolver = context.contentResolver
    var displayName: String? = null
    var reportedSize: Long? = null
    try {
        resolver.query(uri, arrayOf(OpenableColumns.DISPLAY_NAME, OpenableColumns.SIZE), null, null, null)?.use { cursor ->
            if (cursor.moveToFirst()) {
                val nameIdx = cursor.getColumnIndex(OpenableColumns.DISPLAY_NAME)
                if (nameIdx >= 0 && !cursor.isNull(nameIdx)) displayName = cursor.getString(nameIdx)
                val sizeIdx = cursor.getColumnIndex(OpenableColumns.SIZE)
                if (sizeIdx >= 0 && !cursor.isNull(sizeIdx)) reportedSize = cursor.getLong(sizeIdx)
            }
        }
    } catch (_: Exception) {
        // File metadata columns are optional across document providers.
    }
    val mime = runCatching { resolver.getType(uri) }.getOrNull()
    val contentType = inferUploadContentType(displayName, mime) ?: return PickedUploadOutcome.InvalidType
    val knownSize = reportedSize
    if (knownSize != null && knownSize > maxBytes) {
        return PickedUploadOutcome.TooLarge(maxBytes)
    }
    val stream = runCatching { resolver.openInputStream(uri) }.getOrNull() ?: return PickedUploadOutcome.InvalidType
    val bytes = try {
        stream.use { readBoundedBytes(it, maxBytes) }
    } catch (_: Exception) {
        return PickedUploadOutcome.InvalidType
    } ?: return PickedUploadOutcome.TooLarge(maxBytes)
    if (bytes.isEmpty()) return PickedUploadOutcome.InvalidType
    val name = displayName?.takeIf(String::isNotBlank)
        ?: if (contentType == "application/zip") "site.zip" else "index.html"
    return PickedUploadOutcome.Ok(PickedUploadFile(displayName = name, contentType = contentType, bytes = bytes))
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun PendingDraftReviewSheet(
    initialDetail: ArtifactDraftDetailResponse,
    onOpenPreview: (String) -> Unit,
    onPublish: suspend (ArtifactDraftDetailResponse, Int?, Boolean) -> DraftPublishOutcome,
    onDecline: suspend (ArtifactDraftDetailResponse) -> Unit,
    onPublished: (Artifact) -> Unit,
    onDeclined: () -> Unit,
    onDismiss: () -> Unit,
) {
    val scope = rememberCoroutineScope()
    var detail by remember(initialDetail.draft.draftId) { mutableStateOf(initialDetail) }
    val isUpdate = !detail.draft.targetArtifactId.isNullOrBlank()
    var expiryChoice by remember(initialDetail.draft.draftId) {
        mutableStateOf(normalizeDraftExpiryChoice(initialDetail.draft.suggestedExpiryDays, isUpdate))
    }
    var autoUpdate by remember(initialDetail.draft.draftId) { mutableStateOf(false) }
    var busy by remember { mutableStateOf<String?>(null) }
    var draftChanged by remember { mutableStateOf(false) }
    var error by remember { mutableStateOf<String?>(null) }

    JSheet(
        onDismiss = onDismiss,
        title = stringResource(
            if (isUpdate) DesignR.string.designsystem_web_publishing_card_update_kicker
            else DesignR.string.designsystem_web_publishing_card_kicker,
        ),
        scrollable = true,
        dismissible = busy == null,
    ) {
        Column(
            modifier = Modifier.fillMaxWidth().testTag("pending-draft-review-sheet"),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        ) {
            Text(
                text = detail.draft.title,
                style = PersonaTheme.type.headline,
                color = PersonaTheme.palette.ink,
            )
            detail.draft.summary?.takeIf(String::isNotBlank)?.let { summary ->
                Text(text = summary, style = PersonaTheme.type.callout, color = PersonaTheme.palette.ink2)
            }
            ArtifactOriginLine(
                sourceKind = detail.draft.sourceKind,
                sessionTitle = detail.draft.sourceSessionTitle,
                machineName = detail.draft.sourceMachineName,
                todoTitle = detail.draft.sourceTodoTitle,
                isDraft = true,
            )
            ArtifactDraftMetadataRow(
                networkLevel = detail.draft.networkLevel,
                fileCount = detail.draft.fileCount,
                totalBytes = detail.draft.totalBytes,
                allowDownloads = detail.draft.allowDownloads,
            )
            if (draftChanged) {
                JNotice(
                    text = stringResource(DesignR.string.designsystem_web_publishing_draft_changed),
                    status = Status.NeedsYou,
                    icon = PersonaIcons.error,
                )
            }
            if (detail.draft.warnings.isNotEmpty()) {
                ArtifactWarningsBox(warnings = detail.draft.warnings)
            }
            ArtifactPreviewBar(
                previewUrl = detail.previewUrl,
                enabled = busy == null,
                onOpenPreview = { onOpenPreview(detail.previewUrl) },
            )
            ArtifactExpirySelector(
                isUpdate = isUpdate,
                selected = expiryChoice,
                currentExpiresAt = detail.draft.currentExpiresAt,
                currentExpiryLongTerm = detail.draft.currentExpiryLongTerm,
                enabled = busy == null,
                onSelect = { expiryChoice = it },
            )
            if (detail.draft.allowAutoUpdateOptIn) {
                ArtifactAutoUpdateOptInRow(
                    checked = autoUpdate,
                    isAgentSession = detail.draft.sourceKind == ArtifactSourceKind.AgentSession,
                    enabled = busy == null,
                    onCheckedChange = { autoUpdate = it },
                )
            }
            error?.let { err ->
                Text(text = err, style = PersonaTheme.type.caption, color = PersonaTheme.palette.danger.text)
            }
            FlowRow(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s, Alignment.End),
                verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            ) {
                JButton(
                    text = stringResource(DesignR.string.designsystem_web_publishing_decline_action),
                    onClick = {
                        busy = "decline"
                        error = null
                        scope.launch {
                            try {
                                onDecline(detail)
                                onDeclined()
                            } catch (cancelled: CancellationException) {
                                throw cancelled
                            } catch (failure: Exception) {
                                error = failure.message ?: failure::class.simpleName
                            } finally {
                                busy = null
                            }
                        }
                    },
                    kind = JButtonKind.Quiet,
                    size = JButtonSize.Medium,
                    enabled = busy == null,
                    loading = busy == "decline",
                )
                JButton(
                    text = stringResource(DesignR.string.designsystem_web_publishing_publish_action),
                    onClick = {
                        busy = "publish"
                        error = null
                        draftChanged = false
                        scope.launch {
                            try {
                                when (val outcome = onPublish(detail, expiryChoice, detail.draft.allowAutoUpdateOptIn && autoUpdate)) {
                                    is DraftPublishOutcome.Published -> onPublished(outcome.artifact)
                                    is DraftPublishOutcome.DraftChanged -> {
                                        draftChanged = true
                                        outcome.refreshed?.let {
                                            detail = it
                                            if (!it.draft.allowAutoUpdateOptIn) autoUpdate = false
                                        }
                                    }
                                    is DraftPublishOutcome.Failed -> {
                                        error = outcome.error.message ?: outcome.error::class.simpleName
                                    }
                                }
                            } finally {
                                busy = null
                            }
                        }
                    },
                    kind = JButtonKind.Primary,
                    size = JButtonSize.Medium,
                    icon = PersonaIcons.servedPage,
                    enabled = busy == null,
                    loading = busy == "publish",
                )
            }
        }
    }
}
