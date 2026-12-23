package persona.spacepro.state

import kotlin.coroutines.CoroutineContext
import kotlin.coroutines.EmptyCoroutineContext
import kotlin.math.abs
import kotlin.math.ceil
import kotlin.math.floor
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.Deferred
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.async
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.isActive
import kotlinx.coroutines.job
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.util.concurrent.atomic.AtomicBoolean
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.put
import okhttp3.Call
import okhttp3.Callback
import okhttp3.HttpUrl
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import java.io.IOException
import persona.core.contracts.JsonCodec
import persona.core.contracts.api.ExtensionChoice
import persona.core.contracts.api.ExtensionConfigRejected
import persona.core.contracts.api.ExtensionContribution
import persona.core.contracts.api.ExtensionDependency
import persona.core.contracts.api.ExtensionDependent
import persona.core.contracts.api.ExtensionDetail
import persona.core.contracts.api.ExtensionField
import persona.core.contracts.api.ExtensionHasDependents
import persona.core.contracts.api.ExtensionItems
import persona.core.contracts.api.ExtensionManagement
import persona.core.contracts.api.ExtensionNodeState
import persona.core.contracts.api.ExtensionPermission
import persona.core.contracts.api.ExtensionSecret
import persona.core.contracts.api.ExtensionSettingsMoved
import persona.core.contracts.api.HandoffRule
import persona.core.contracts.api.HubExtension
import persona.core.contracts.api.RequestManager
import persona.core.contracts.generated.ExtensionScheduleID
import persona.core.contracts.generated.ExtensionScheduleRule
import persona.core.contracts.generated.ExtensionScheduleRun
import persona.core.contracts.generated.ExtensionScheduleState
import persona.core.contracts.generated.ExtensionScheduleView
import persona.core.demo.DemoHub
import persona.core.domain.ShareRedact
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.core.hub.OkHttpHubConnection

/**
 * Pure Kotlin configuration, validation, conflict-rebase, redaction, and Demo parity helpers
 * for the Wave 33 Native Extensions Manager.
 */
object SpatialExtensionsModel {
    private val ARRAY_INDEX = Regex("0|[1-9]\\d*")

    /** Formats a nested path into the hub's dotted validation-error path (`proxy.host`). */
    fun fieldPath(path: List<String>): String = buildString {
        for (part in path) {
            when {
                ARRAY_INDEX.matches(part) -> append('[').append(part).append(']')
                isEmpty() -> append(part)
                else -> append('.').append(part)
            }
        }
    }

    /** Reads a nested JSON value at [path]; returns null for absent or JSON null. */
    fun valueAt(obj: JsonObject, path: List<String>): JsonElement? {
        var current: JsonElement = obj
        for (segment in path) {
            current = when (current) {
                is JsonArray -> {
                    val idx = segment.takeIf { ARRAY_INDEX.matches(it) }?.toIntOrNull() ?: return null
                    current.getOrNull(idx) ?: return null
                }
                is JsonObject -> current[segment] ?: return null
                else -> return null
            }
        }
        return current.takeIf { it != JsonNull }
    }

    /** Sets or removes a nested JSON value at [path], pruning emptied object groups. */
    fun setAt(obj: JsonObject, path: List<String>, value: JsonElement?): JsonObject =
        (setNested(obj, path, value) as? JsonObject) ?: JsonObject(emptyMap())

    private fun setNested(current: JsonElement?, path: List<String>, value: JsonElement?): JsonElement? {
        val key = path.firstOrNull() ?: return value
        val rest = path.drop(1)
        val out = (current as? JsonObject)?.toMutableMap() ?: mutableMapOf()
        if (rest.isEmpty()) {
            if (value == null) out.remove(key) else out[key] = value
            return JsonObject(out)
        }
        val next = setNested(out[key], rest, value)
        if (next == null || (next is JsonObject && next.isEmpty())) {
            out.remove(key)
        } else {
            out[key] = next
        }
        return JsonObject(out)
    }

    /** Top-level array fields whose explicit `[]` must survive compaction rather than restoring defaults. */
    fun keepEmptyArrayFields(form: List<ExtensionField>): Set<String> = form.filter { field ->
        (field.isEntryList && field.required == true) ||
            (field.isObjectList && (field.required == true || field.hasNonEmptyDefaultList))
    }.mapTo(mutableSetOf()) { it.name }

    /** Whether [form] includes host-managed entry lists or plain object lists that require `preserve_entries=1`. */
    fun hasComplexListFields(form: List<ExtensionField>): Boolean =
        form.any { it.isEntryList || it.isObjectList }

    /** Strips nulls, empty strings, and empty optional arrays/objects to match hub JSON Schema semantics. */
    fun compact(obj: JsonObject, keepEmptyArrays: Set<String> = emptySet()): JsonObject = JsonObject(
        obj.mapNotNull { (key, value) ->
            when {
                value == JsonNull -> null
                value is JsonPrimitive && value.isString && value.content.isEmpty() -> null
                value is JsonArray && value.isEmpty() && key !in keepEmptyArrays -> null
                value is JsonArray -> key to JsonArray(value.map { item -> if (item is JsonObject) compact(item) else item })
                value is JsonObject -> compact(value).takeIf { it.isNotEmpty() }?.let { key to it }
                else -> key to value
            }
        }.toMap(),
    )

    /**
     * 3-way rebase: applies every field edited between [base] and [draft] onto [fresh]
     * so unrelated settings updated on another device are preserved when resolving `409 settings_moved`.
     */
    fun rebase(
        base: JsonObject,
        draft: JsonObject,
        fresh: JsonObject,
        keepEmptyArrays: Set<String> = emptySet(),
    ): JsonObject {
        val baseCompact = compact(base, keepEmptyArrays)
        val draftCompact = compact(draft, keepEmptyArrays)
        if (baseCompact == draftCompact) return fresh
        val edits = mutableListOf<Pair<List<String>, JsonElement?>>()
        fun walk(a: JsonObject, b: JsonObject, at: List<String>) {
            for (k in (a.keys + b.keys)) {
                val x = a[k]
                val y = b[k]
                if ((x is JsonObject || x == null) && (y is JsonObject || y == null)) {
                    walk(x ?: JsonObject(emptyMap()), y ?: JsonObject(emptyMap()), at + k)
                } else if (x != y) {
                    edits += (at + k) to x
                }
            }
        }
        walk(draftCompact, baseCompact, emptyList())
        return edits.fold(fresh) { acc, (path, value) -> setAt(acc, path, value) }
    }

    /** Returns whether the current draft differs from [detail]'s saved config (or holds invalid number text). */
    fun isDirty(detail: ExtensionDetail?, draft: JsonObject, numberErrors: Map<String, String>): Boolean {
        if (detail == null) return false
        val keep = keepEmptyArrayFields(detail.form)
        return compact(draft, keep) != compact(detail.config, keep) || numberErrors.isNotEmpty()
    }

    /** Every dotted path rendered by the native spatial schema form (matching `ExtensionConfigRejected.field`). */
    fun drawnFieldPaths(form: List<ExtensionField>): Set<String> = buildSet {
        for (field in form) {
            when {
                field.type == "object" -> {
                    add(field.name)
                    field.fields.orEmpty().forEach { child -> add("${field.name}.${child.name}") }
                }
                else -> add(field.name)
            }
        }
    }

    /** Parses a numeric text input; returns `(JsonPrimitive?, errorKind?)` where `errorKind` is `"integer"` or `"number"`. */
    fun parseNumber(raw: String, integer: Boolean): Pair<JsonPrimitive?, String?> {
        val trimmed = raw.trim()
        if (trimmed.isEmpty()) return null to null
        val parsed = trimmed.toDoubleOrNull()?.takeIf { it.isFinite() }
            ?: return null to if (integer) "integer" else "number"
        val isWhole = parsed == floor(parsed) && abs(parsed) < 1e15
        if (integer && !isWhole) return null to "integer"
        return (if (isWhole) JsonPrimitive(parsed.toLong()) else JsonPrimitive(parsed)) to null
    }

    /** Steps an integer field value by [ExtensionField.step] (default 1), clamped to `[minimum, maximum]`. */
    fun stepInteger(field: ExtensionField, current: Long?, up: Boolean): Long {
        val start = current
            ?: (field.fallback as? JsonPrimitive)?.contentOrNull?.toDoubleOrNull()?.toLong()
            ?: field.minimum?.let { ceil(it).toLong() }
            ?: 0L
        val step = (field.step ?: 1L).coerceAtLeast(1L)
        var next = if (up) {
            if (start > Long.MAX_VALUE - step) Long.MAX_VALUE else start + step
        } else {
            if (start < Long.MIN_VALUE + step) Long.MIN_VALUE else start - step
        }
        field.minimum?.let { next = maxOf(next, ceil(it).toLong()) }
        field.maximum?.let { next = minOf(next, floor(it).toLong()) }
        return next
    }

    /** Toggles one machine ID inside a `format: machine` array field; returns null when emptied. */
    fun toggleMachineSelection(selected: List<String>, machineId: String, on: Boolean): JsonArray? {
        val next = selected.filterNot { it == machineId } + listOfNotNull(machineId.takeIf { on })
        return next.takeIf { it.isNotEmpty() }?.let { JsonArray(it.map(::JsonPrimitive)) }
    }

    /** Toggles one choice inside an enum string-array field; returns null when emptied. */
    fun toggleChoiceSelection(selected: List<String>, value: String, on: Boolean): JsonArray? {
        val next = selected.filterNot { it == value } + listOfNotNull(value.takeIf { on })
        return next.takeIf { it.isNotEmpty() }?.let { JsonArray(it.map(::JsonPrimitive)) }
    }

    /** Splits comma/newline-separated string-array text into a JSON array (null when empty). */
    fun parseStringArrayInput(raw: String, uniqueItems: Boolean = false): JsonArray? {
        val items = raw.split(',', '\n', '\r', '，')
            .map(String::trim)
            .filter(String::isNotEmpty)
        val deduped = if (uniqueItems) items.distinct() else items
        return deduped.takeIf { it.isNotEmpty() }?.let { JsonArray(it.map(::JsonPrimitive)) }
    }

    /** Credential-redacted, surrogate-safe user-facing error message. */
    fun redactError(err: Throwable, languageTag: String): String {
        val raw = SpatialErrorFormatting.formatUserFacingError(err, languageTag)
        val redacted = ShareRedact.stripHubCredentialsInText(raw).trim()
        return SpatialKnowledgeWriteModel.truncateSurrogateSafe(redacted, 320)
    }

    /** Builds rich Demo-mode [ExtensionDetail] fixtures aligned with [SpatialParityCodecs.demoExtensions]. */
    fun demoDetail(id: String, baseExt: HubExtension? = null): ExtensionDetail {
        val fallbackExt = baseExt ?: SpatialParityCodecs.demoExtensions().firstOrNull { it.id == id }
            ?: HubExtension(id = id, name = id, kind = "tools", status = "stopped", enabled = true)
        return when (id) {
            "voice-realtime" -> ExtensionDetail(
                extension = fallbackExt.copy(
                    nodes = listOf(
                        ExtensionNodeState(machineId = "mac-studio", version = "1.4.2", state = "running"),
                        ExtensionNodeState(machineId = "mbp-16", version = "1.4.2", state = "running"),
                    ),
                ),
                publisher = "Persona Core",
                origin = "builtin",
                readOnly = true,
                permissions = listOf(
                    ExtensionPermission("voice.stream", "Stream headset audio", "Forwards microphone PCM frames to the Persona server."),
                    ExtensionPermission("nodes.status", "Inspect connected computers", "Reads online voice worker status across paired nodes."),
                ),
                contributions = listOf(
                    ExtensionContribution(point = "voice", id = "stt", title = "Realtime Dictation", enabled = true, canDisable = false),
                    ExtensionContribution(point = "voice", id = "dictation", title = "Spatial Voice Orb", enabled = true, canDisable = false),
                ),
            )
            "feishu-connector" -> ExtensionDetail(
                extension = fallbackExt.copy(
                    autoUpgrade = true,
                    market = "official",
                ),
                publisher = "Persona Official",
                homepage = "https://persona.example.test/extensions/feishu",
                origin = "market:official/feishu-connector",
                readOnly = false,
                revision = "demo-rev-feishu-1",
                form = listOf(
                    ExtensionField(
                        name = "sync_interval_minutes",
                        type = "integer",
                        title = "Sync interval (minutes)",
                        description = "How often the Persona server polls team channels.",
                        default = JsonPrimitive(5),
                        minimum = 1.0,
                        maximum = 60.0,
                        step = 5L,
                    ),
                    ExtensionField(
                        name = "digest_mode",
                        type = "string",
                        title = "Digest mode",
                        default = JsonPrimitive("compact"),
                        enum = listOf(
                            ExtensionChoice(JsonPrimitive("compact"), "Compact"),
                            ExtensionChoice(JsonPrimitive("detailed"), "Detailed"),
                            ExtensionChoice(JsonPrimitive("mentions"), "Mentions only"),
                        ),
                    ),
                    ExtensionField(
                        name = "auto_reply_drafts",
                        type = "boolean",
                        title = "Auto-prepare reply drafts",
                        description = "Drafts suggested replies for high-priority inbox threads.",
                        default = JsonPrimitive(false),
                        confirm = "Allow this extension to prepare suggested reply drafts automatically?",
                    ),
                    ExtensionField(
                        name = "worker_machines",
                        type = "array",
                        title = "Sync computers",
                        description = "Computers allowed to run local calendar indexing.",
                        items = ExtensionItems(type = "string", format = "machine"),
                    ),
                    ExtensionField(
                        name = "proxy",
                        type = "object",
                        title = "Network proxy",
                        fields = listOf(
                            ExtensionField(name = "host", type = "string", title = "Proxy host", format = "hostname"),
                            ExtensionField(name = "port", type = "integer", title = "Port", minimum = 1.0, maximum = 65535.0),
                        ),
                    ),
                ),
                config = buildJsonObject {
                    put("sync_interval_minutes", 5)
                    put("digest_mode", "compact")
                    put("auto_reply_drafts", false)
                },
                secrets = listOf(
                    ExtensionSecret(
                        name = "app_secret",
                        title = "App Secret",
                        description = "Write-only credential used to sign tenant API requests.",
                        required = true,
                        set = true,
                        hint = "7f2a",
                    ),
                    ExtensionSecret(
                        name = "webhook_token",
                        title = "Webhook Verification Token",
                        description = "Optional token for inbound event signature verification.",
                        required = false,
                        set = false,
                    ),
                ),
                permissions = listOf(
                    ExtensionPermission("inbox.write", "Deliver inbox items", "Publishes incoming messages into your Persona Inbox."),
                    ExtensionPermission("network.egress", "Outbound HTTPS", "Connects to configured Feishu API endpoints."),
                ),
                contributions = listOf(
                    ExtensionContribution(point = "connectors", id = "inbox", title = "Team Inbox Sync", enabled = true, canDisable = true),
                    ExtensionContribution(point = "connectors", id = "calendar", title = "Calendar Summary", enabled = true, canDisable = true),
                    ExtensionContribution(point = "schedules", id = "morning-digest", title = "Morning Digest", enabled = true, canDisable = true),
                ),
                schedules = listOf(
                    ExtensionScheduleView(
                        id = ExtensionScheduleID("morning-digest"),
                        title = "Morning Digest",
                        rule = ExtensionScheduleRule(),
                        ruleText = "Every day at 08:30",
                        durable = true,
                        state = ExtensionScheduleState.On,
                        nextText = "Next: Mon, Dec 21, 08:30 GMT+8",
                        lastRun = ExtensionScheduleRun(statusText = "Succeeded · 2h ago"),
                    ),
                ),
                handoffRules = listOf(
                    HandoffRule(
                        id = "hr-demo-1",
                        reference = "feishu-tenant-token",
                        launcher = "claude",
                        machine = "mac-studio",
                        at = "2026-12-18T10:15:00Z",
                    ),
                ),
            )
            "github-connector" -> ExtensionDetail(
                extension = fallbackExt.copy(
                    autoUpgrade = false,
                    market = "official",
                ),
                publisher = "Persona Official",
                origin = "market:official/github-connector",
                readOnly = false,
                revision = "demo-rev-github-1",
                form = listOf(
                    ExtensionField(
                        name = "org_allowlist",
                        type = "array",
                        title = "Organizations",
                        description = "Comma-separated organizations to track.",
                        items = ExtensionItems(type = "string"),
                        uniqueItems = true,
                    ),
                    ExtensionField(
                        name = "poll_seconds",
                        type = "integer",
                        title = "Poll interval (seconds)",
                        default = JsonPrimitive(60),
                        minimum = 15.0,
                        maximum = 3600.0,
                        step = 15L,
                    ),
                ),
                config = buildJsonObject {
                    put("poll_seconds", 60)
                },
                secrets = listOf(
                    ExtensionSecret(
                        name = "github_token",
                        title = "Personal Access Token",
                        description = "Required read-only token for pull requests and check runs.",
                        required = true,
                        set = false,
                    ),
                ),
                permissions = listOf(
                    ExtensionPermission("github.read", "Read pull requests & checks", "Tracks CI status and review comments."),
                ),
                depends = listOf(
                    ExtensionDependency(id = "feishu-connector", name = "Feishu Connector", state = "ok", installed = "2.1.0"),
                ),
                contributions = listOf(
                    ExtensionContribution(point = "connectors", id = "github-pr", title = "PR Review Feed", enabled = true, canDisable = true),
                ),
            )
            else -> ExtensionDetail(
                extension = fallbackExt.copy(
                    autoUpgrade = false,
                    autoUpgradePaused = if (fallbackExt.enabled == false) "disabled" else null,
                    market = "community",
                ),
                publisher = "Community",
                origin = "market:community/$id",
                readOnly = false,
                revision = "demo-rev-$id-1",
                form = listOf(
                    ExtensionField(
                        name = "vault_path",
                        type = "string",
                        title = "Vault path",
                        description = "Relative or absolute directory to index into the Knowledge base.",
                    ),
                    ExtensionField(
                        name = "watch_changes",
                        type = "boolean",
                        title = "Watch filesystem changes",
                        default = JsonPrimitive(true),
                    ),
                ),
                config = buildJsonObject {
                    put("vault_path", "~/Notes")
                    put("watch_changes", true)
                },
                permissions = listOf(
                    ExtensionPermission("kb.write", "Write knowledge docs", "Indexes markdown notes into Docs entries."),
                ),
                contributions = listOf(
                    ExtensionContribution(point = "knowledge", id = "markdown-index", title = "Markdown Indexer", enabled = false, canDisable = true),
                ),
            )
        }
    }
}

/**
 * Coordinates Wave 33 Native Extensions Manager operations against [ExtensionManagement]
 * (`HttpExtensionManagement`) with strict `hubGen`/connection/seq fencing, split read/write lanes,
 * `finally` lock-release guarantees, `409 has_dependents` cascade confirmation, `409 settings_moved`
 * 3-way draft rebasing, write-only secret handling, and stateful Demo mode parity.
 */
internal class SpatialExtensionsCoordinator(
    private val hubStorageLock: Any,
    private val state: MutableStateFlow<SpatialUiState>,
    private val defaultScope: CoroutineScope,
    private val currentGenLocked: () -> Long,
    private val activeScopeLocked: () -> CoroutineScope?,
    private val activeLiveConnectionLocked: () -> OkHttpHubConnection?,
    private val activeDemoHubLocked: () -> DemoHub?,
    private val activeExtensionManagementLocked: () -> ExtensionManagement?,
    private val onRequestExtensionsListRefresh: (Long) -> Unit = {},
    private val apiProvider: ((Long) -> ExtensionManagement?)? = null,
    private val defaultManagerDiscovery: SpatialDefaultManagerDiscovery? = null,
    private val activeTokenLocked: () -> String? = { null },
    private val activeHubUrlLocked: () -> String? = { null },
    private val onExtensionRowMutatedLocked: (Long) -> Unit = {},
    private val onOwnerlessDetailInvalidatedLocked: (Long) -> Unit = {},
    private val onExtensionNotFoundForOwner: (Long, String, String?) -> Unit = { _, _, _ -> },
) {
    private data class PendingDetailReload(
        val hubGen: Long,
        val extensionId: String,
        val manager: String?,
        val preserveFieldErrors: Boolean = false,
        val expectedSavedConfig: JsonObject? = null,
        val expectedSavedImmediatePath: List<String>? = null,
        val expectedSavedImmediateValue: JsonElement? = null,
    )

    private data class PendingAbsenceVerify(
        val hubGen: Long,
        val extensionId: String,
        val manager: String?,
    )

    private data class SavedConfigComparison(
        val hubGen: Long,
        val extensionId: String,
        val manager: String?,
        val expectedSavedConfig: JsonObject? = null,
        val expectedSavedImmediateEdits: List<Pair<List<String>, JsonElement?>> = emptyList(),
        val expectedSavedRevision: String? = null,
    )

    @Volatile
    internal var discoverDefaultManagerOverrideForTest: (suspend (Long) -> String?)? = null
    @Volatile
    internal var onBeforeMutationFinallyForTest: (() -> Unit)? = null
    @Volatile
    internal var onBeforeLegacyGlobalAutoEnqueueForTest: (() -> Unit)? = null
    @Volatile
    internal var onBeforeDetailMutationEnqueueForTest: (() -> Unit)? = null
    @Volatile
    internal var ioDispatcherForTest: kotlinx.coroutines.CoroutineDispatcher = Dispatchers.IO
    private var detailJob: Job? = null
    private var detailSeq: Long = 0L
    private var absenceVerifyJob: Job? = null
    private var absenceVerifySeq: Long = 0L
    private var writeJob: Job? = null
    private var writeSeq: Long = 0L
    private var globalAutoReadJob: Job? = null
    private var globalAutoReadSeq: Long = 0L
    private var globalAutoReadRequireLegacy: Boolean = false
    private var globalAutoWriteJob: Job? = null
    private var globalAutoWriteSeq: Long = 0L
    private var globalAutoWriteRequireLegacy: Boolean = false
    // R51-P2-2: Remember when a legacy global auto-upgrade write or read was aborted/unresolved under ownership
    // invalidation (before any concrete signal arrived) so the preference reloads automatically once ownership returns!
    private var reloadGlobalAutoOnOwnershipObservedHubGen: Long? = null
    private enum class DetailDispatchGate {
        Allow,
        SilentAbort,
        RecoverableFailure,
    }

    private companion object {
        // R55-P2-6: Exact path-segment validation matching `HttpExtensionManagement.kt:796-801`.
        private val ExtensionIdRegex = Regex("[A-Za-z0-9_-]{1,64}")
        private val ContributionPointRegex = Regex("[a-z][a-z0-9_-]{0,63}|[a-z0-9][a-z0-9_-]{0,31}\\.[a-z][a-z0-9_]{0,31}")
        private val SecretNameRegex = Regex("[A-Za-z][A-Za-z0-9_]{0,63}")
    }

    // R52-P1-3: Monotonic reconnect epoch incremented on WebSocket reconnect so pre-reconnect mutation responses
    // can never overwrite post-reconnect parity, prune a newly reinstalled exact row, or recreate cleared aliases!
    private var reconnectEpoch: Long = 0L
    // R55-P1-1: Socket hello generation that has completed `onReady` reconnect/roster invalidation on the active
    // live connection; cleared immediately when `currentHello` drops or advances so writes cannot start in the
    // hello->onReady reconnect startup window!
    private var readySocketGen: Long? = null
    // R55-P2-1: Monotonic cascade consent epoch incremented on BOTH reconnect AND manager roster invalidation so
    // queued cascade confirmations and delayed `409 has_dependents` rejections cannot survive roster changes!
    private var cascadeConsentEpoch: Long = 0L
    // R54-P2-2: Monotonic token stamped on every `SpatialExtensionCascadePrompt` so captured pre-reconnect confirm
    // callbacks are rejected even if another prompt is later opened for the same extension!
    private var cascadePromptSeq: Long = 0L
    // R54-P2-6: Persist saved-config comparison metadata across repeated reconnects until a post-reconnect detail
    // load actually reconciles (or selection changes / closes / another config save commits)!
    private var pendingSavedConfigComparison: SavedConfigComparison? = null
    // R58-F7: Monotonic draft edit sequence so explicit conflict discard (`forceFollowServer`) always follows the
    // server unless the user starts a brand-new edit while the discard reload GET is in flight!
    private var draftEditSeq: Long = 0L
    // R52-P2-4: Remember an in-flight detail refresh (even when `selectedDetail != null`) canceled by reconnect so
    // the post-reconnect listing confirming the installation relaunches the refresh!
    private var reconnectCanceledDetailRefresh: Pair<String, String?>? = null
    // R52-P1-2 / R52-P2-1: Owner-scoped uninstall watermark so pre-uninstall detail/absence GETs resolving a renamed
    // `old-id -> new-id` cannot resurrect `new-id` after uninstall (local or remote, even across ManagersEvent!),
    // without ever speculatively closing an independently installed `old-id`!
    private var extensionUninstallEpochSeq: Long = 0L
    private val lastUninstalledSeqByExt = HashMap<Pair<String?, String>, Long>()
    // R60-P2-1: Retain in-flight confirmed cascade/pack consent snapshot until dispatch completes so synchronous
    // member install/upgrade notifications arriving after `pendingCascade` clears STILL bump `cascadeConsentEpoch`!
    private data class InFlightCascadeConsent(
        val hubGen: Long,
        val writeSeq: Long,
        val extensionId: String,
        val canonicalId: String,
        val owner: String?,
        val packScoped: Boolean,
        val declaredPackIds: Set<String>,
        val knownPackMemberIds: Set<String>,
        val baselineOwnerExtensionIds: Set<String>,
    )
    private var inFlightCascadeConsent: InFlightCascadeConsent? = null
    // R51-P2-9 / R52-P2-9: Track EVERY launched coroutine under a dedicated leaf monitor so child-job launch,
    // completion, and empty-set checks linearize with zero weakly-consistent iteration races!
    private val trackedJobsLock = Any()
    private val trackedJobsForTest = LinkedHashSet<Job>()

    private fun CoroutineScope.launchTracked(
        context: kotlin.coroutines.CoroutineContext = kotlin.coroutines.EmptyCoroutineContext,
        start: CoroutineStart = CoroutineStart.DEFAULT,
        block: suspend CoroutineScope.() -> Unit,
    ): Job {
        val job = synchronized(trackedJobsLock) {
            val created = launch(context, start = CoroutineStart.LAZY, block = block)
            trackedJobsForTest.add(created)
            created.invokeOnCompletion {
                synchronized(trackedJobsLock) { trackedJobsForTest.remove(created) }
            }
            created
        }
        if (start != CoroutineStart.LAZY) {
            job.start()
        }
        return job
    }

    private fun wasUninstalledSinceLocked(owner: String?, extensionId: String, sinceEpoch: Long): Boolean {
        val cleanId = extensionId.trim()
        if (cleanId.isEmpty()) return false
        val normOwner = SpatialAssistantGovernanceModel.normalizeManager(owner)
        val exact = lastUninstalledSeqByExt[normOwner to cleanId] ?: 0L
        if (exact > sinceEpoch) return true
        val ownerless = lastUninstalledSeqByExt[null to cleanId] ?: 0L
        if (ownerless > sinceEpoch) return true
        if (normOwner == null) {
            return lastUninstalledSeqByExt.any { (k, seq) -> k.second == cleanId && seq > sinceEpoch }
        }
        return false
    }

    /**
     * R54-P2-1: Returns true when ANY extension on [owner] (or ownerless) was uninstalled after [sinceEpoch].
     * Because typed server rejections (`409 has_dependents`, `409 settings_moved`, `400 invalid_config`) carry no
     * canonical extension ID when invoked via a renamed alias, treating any same-owner uninstall as stale context
     * ensures delayed alias rejections trigger a fresh reload instead of publishing obsolete cascade/conflict UI!
     */
    private fun anyExtensionUninstalledOnOwnerSinceLocked(owner: String?, sinceEpoch: Long): Boolean {
        val normOwner = SpatialAssistantGovernanceModel.normalizeManager(owner)
        return lastUninstalledSeqByExt.any { (k, seq) ->
            seq > sinceEpoch && (normOwner == null || k.first == null || k.first == normOwner)
        }
    }

    /**
     * R52-P1-2 / R52-P2-1: Records an owner-scoped uninstall watermark, closes the detail pane ONLY when the
     * selected or canonical extension ID matches, and schedules a non-destructive verification GET if an idle
     * selected detail declared `upgrade.renameTo/marketId == extensionId` — preventing both independent-package
     * draft loss AND delayed rename-GET resurrection!
     */
    fun onExtensionUninstalledForOwner(
        expectedHubGen: Long,
        extensionId: String,
        targetOwner: String?,
    ) {
        val cleanId = extensionId.trim()
        if (cleanId.isEmpty()) return
        val normTarget = SpatialAssistantGovernanceModel.normalizeManager(targetOwner)
        synchronized(hubStorageLock) {
            if (currentGenLocked() != expectedHubGen) return
            val isDemo = isDemoLocked()
            if (isDemo) {
                demoDetailsById.remove(cleanId)
            } else {
                val seq = ++extensionUninstallEpochSeq
                lastUninstalledSeqByExt[normTarget to cleanId] = seq
                if (normTarget == null) {
                    lastUninstalledSeqByExt[null to cleanId] = seq
                }
            }
            val ext = state.value.extensions
            val selId = ext.selectedExtensionId
            val selCanonical = ext.selectedDetail?.extension?.id?.trim()?.takeIf(String::isNotEmpty)
            val selOwner = SpatialAssistantGovernanceModel.normalizeManager(
                ext.selectedDetail?.extension?.manager ?: ext.selectedExtensionManager,
            )
            val ownerMatches = selOwner == null || normTarget == null || selOwner == normTarget
            // R53-P2-1 / R53-P2-10: Close exact/canonical matches synchronously inside `hubStorageLock` (including
            // in Demo mode!) so a newer selection can never race in after lock release and Demo uninstalls never
            // leave the removed extension's detail pane open!
            if (ownerMatches && (selId == cleanId || selCanonical == cleanId)) {
                closeExtensionLocked(expectedHubGen)
            } else if (!isDemo &&
                ownerMatches &&
                selId != null &&
                !ext.detailLoading &&
                detailJob?.isActive != true &&
                !hasActiveExtensionMutationLocked() &&
                ext.selectedDetail?.extension?.upgrade?.let { it.renameTo == cleanId || it.marketId == cleanId } == true
            ) {
                launchAbsenceVerificationLocked(expectedHubGen, selId, selOwner)
            }
        }
    }
    // R47-P2-9 / R49-P2-8: Defer remote-upgrade detail reloads that arrive during an active local detail mutation,
    // strictly scoped to `(hubGen, extensionId, manager)` so switching selections can NEVER trigger a wrong reload!
    private var pendingReloadAfterMutation: PendingDetailReload? = null
    // R48-P2-7 / R49-P2-8 / R49-P2-9: Track an in-flight detail reload interrupted by starting a local mutation;
    // cleared on successful mutation response (`applyMutatedDetailLocked` / `applyImmediateFieldSavedLocked`),
    // re-run only for the exact matching selection on failure while preserving `fieldErrors` on unchanged config!
    private var pendingInterruptedReload: PendingDetailReload? = null
    // R49-P1-2 / R49-P2-6: Defer owner-scoped absence verification when a listing omits the open detail while an
    // initial detail load or local mutation is in flight, then verify via owner-scoped GET before destructive cleanup!
    private var pendingAbsenceVerify: PendingAbsenceVerify? = null
    private var keyedOpSeq: Long = 0L
    private val contributionJobs = mutableMapOf<String, Job>()
    private val contributionSeqs = mutableMapOf<String, Long>()
    private val secretJobs = mutableMapOf<String, Job>()
    private val secretSeqs = mutableMapOf<String, Long>()
    private val handoffJobs = mutableMapOf<String, Job>()
    private val handoffSeqs = mutableMapOf<String, Long>()

    // Stateful in-memory overlay for Demo mode.
    private val demoDetailsById = mutableMapOf<String, ExtensionDetail>()
    private var demoGlobalAutoUpgrades: Boolean = true
    private var demoRevCounter: Int = 2

    private class LegacyGlobalAutoDispatchAbortedException : Exception()
    private class DetailMutationDispatchAbortedException : Exception()

    init {
        defaultManagerDiscovery?.addConcreteManagerObserver { observedGen, _ ->
            onConcreteManagerObservedLocked(observedGen)
        }
        defaultManagerDiscovery?.addOwnershipObservedObserver { observedGen, _ ->
            onOwnershipObservedForGlobalAutoLocked(observedGen)
        }
        defaultManagerDiscovery?.addNonUninstallExtensionMutationObserver { observedGen, owner, extId ->
            onRelatedExtensionMutatedLocked(observedGen, owner, extId)
        }
    }

    /**
     * R59-P2-1 / R60-P2-1 / R60-P2-2: Synchronously invalidates open OR in-flight pack/dependent cascade consent under
     * [hubStorageLock] whenever the target itself or an affected pack member is installed/upgraded!
     */
    private fun onRelatedExtensionMutatedLocked(
        observedGen: Long,
        owner: String?,
        extensionId: String,
    ) {
        if (currentGenLocked() != observedGen || isDemoLocked()) return
        val cleanMutatedId = extensionId.trim()
        if (cleanMutatedId.isEmpty()) return
        val ext = state.value.extensions
        val pending = ext.pendingCascade
        val inFlight = inFlightCascadeConsent?.takeIf { it.hubGen == observedGen }
        if (pending == null && inFlight == null) return
        val normOwner = SpatialAssistantGovernanceModel.normalizeManager(owner)
        var invalidatedPending = false
        var bumpedEpoch = false
        var reloadTarget: Pair<String, String?>? = null
        if (pending != null) {
            val detail = ext.selectedDetail
            val selId = ext.selectedExtensionId
            if (detail != null && selId != null) {
                val selOwner = SpatialAssistantGovernanceModel.normalizeManager(
                    detail.extension.manager ?: ext.selectedExtensionManager,
                )
                val ownerMatches = selOwner == null || normOwner == null || selOwner == normOwner
                if (ownerMatches) {
                    val isSelf = cleanMutatedId == selId || cleanMutatedId == detail.extension.id.trim()
                    val packScoped = pending.isPack || pending.packMembersFollow || detail.packMembersFollow
                    val declaredPackIds = detail.extensionPack.mapNotNull { it.id.trim().takeIf(String::isNotEmpty) }.toSet()
                    // R61-P2-2: Include confirmed `packMemberIds`, pack `dependents`, and live `packOn` alongside
                    // `extensionPack` so upgrades of already-installed members invalidate consent even when
                    // `extensionPack` declarations are omitted!
                    val knownPackIds = buildSet {
                        addAll(declaredPackIds)
                        addAll(pending.packMemberIds)
                        if (pending.isPack) {
                            pending.dependents.mapNotNullTo(this) { it.id.trim().takeIf(String::isNotEmpty) }
                        }
                        detail.packOn.mapNotNullTo(this) { it.id.trim().takeIf(String::isNotEmpty) }
                    }
                    val affectsPending = isSelf || (packScoped && when {
                        declaredPackIds.isNotEmpty() -> cleanMutatedId in knownPackIds
                        else -> cleanMutatedId in knownPackIds || cleanMutatedId !in pending.baselineOwnerExtensionIds
                    })
                    if (affectsPending) {
                        bumpedEpoch = true
                        invalidatedPending = true
                        reloadTarget = selId to selOwner
                    }
                }
            }
        }
        if (inFlight != null) {
            val ownerMatches = inFlight.owner == null || normOwner == null || inFlight.owner == normOwner
            if (ownerMatches) {
                val isSelf = cleanMutatedId == inFlight.extensionId || cleanMutatedId == inFlight.canonicalId
                val affectsInFlight = isSelf || (inFlight.packScoped && when {
                    inFlight.declaredPackIds.isNotEmpty() -> cleanMutatedId in inFlight.knownPackMemberIds
                    else -> cleanMutatedId in inFlight.knownPackMemberIds || cleanMutatedId !in inFlight.baselineOwnerExtensionIds
                })
                if (affectsInFlight) {
                    bumpedEpoch = true
                }
            }
        }
        if (!bumpedEpoch) return
        cascadeConsentEpoch += 1L
        if (invalidatedPending && pending != null) {
            state.update { cur ->
                if (cur.extensions.pendingCascade?.promptToken != pending.promptToken) {
                    cur
                } else {
                    cur.copy(extensions = cur.extensions.copy(pendingCascade = null))
                }
            }
            if (reloadTarget != null && !hasActiveExtensionMutationLocked() && detailJob?.isActive != true) {
                val (rId, rOwner) = reloadTarget
                (activeScopeLocked() ?: defaultScope).launchTracked {
                    openExtension(
                        id = rId,
                        expectedHubGen = observedGen,
                        manager = rOwner,
                        onlyIfSelectedMatch = true,
                        preserveFieldErrorsOnSameExt = true,
                    )
                }
            }
        }
    }

    private fun ownerInstalledExtensionIdsLocked(
        owner: String?,
        installedExtensions: List<HubExtension> = state.value.hubParity.extensions,
    ): Set<String> {
        val normOwner = SpatialAssistantGovernanceModel.normalizeManager(owner)
        val currentDefault = resolveConcreteDefaultOwnerLocked(currentGenLocked(), isDemo = isDemoLocked())
        return installedExtensions.mapNotNull { row ->
            val rowOwner = SpatialAssistantGovernanceModel.normalizeManager(row.manager)
            val matches = when {
                normOwner == null -> rowOwner == null || rowOwner == currentDefault || rowOwner == "assistant"
                rowOwner == null -> currentDefault == null || currentDefault == normOwner
                else -> rowOwner == normOwner
            }
            row.id.trim().takeIf { matches && it.isNotEmpty() }
        }.toSet()
    }

    private fun packCascadeMembersChangedAgainstListingLocked(
        prompt: SpatialExtensionCascadePrompt,
        detail: ExtensionDetail,
        owner: String?,
        installedExtensions: List<HubExtension> = state.value.hubParity.extensions,
    ): Boolean {
        // R60-P2-2: Only packs whose members follow disable (`packMembersFollow`) or pack-disable prompts inspect
        // pack member drift; non-following packs (`packMembersFollow == false`) do not disable members and must allow
        // confirming unchanged dependent cascades!
        val packScoped = prompt.isPack || prompt.packMembersFollow || detail.packMembersFollow
        if (!packScoped) return false
        val normOwner = SpatialAssistantGovernanceModel.normalizeManager(owner)
        val currentDefault = resolveConcreteDefaultOwnerLocked(currentGenLocked(), isDemo = isDemoLocked())
        val ownerRows = installedExtensions.filter { row ->
            val rowOwner = SpatialAssistantGovernanceModel.normalizeManager(row.manager)
            when {
                normOwner == null -> rowOwner == null || rowOwner == currentDefault || rowOwner == "assistant"
                rowOwner == null -> currentDefault == null || currentDefault == normOwner
                else -> rowOwner == normOwner
            }
        }
        if (ownerRows.isEmpty() && prompt.baselineOwnerExtensionIds.isEmpty()) return false
        val declaredPackIds = detail.extensionPack.mapNotNull { it.id.trim().takeIf(String::isNotEmpty) }.toSet()
        val expectedPackIds = if (prompt.isPack) {
            prompt.packMemberIds.ifEmpty { prompt.dependents.map { it.id }.toSet() }
        } else if (prompt.packMembersFollow) {
            prompt.packMemberIds
        } else {
            emptySet()
        }
        val detailPackOnIds = if (detail.packMembersFollow) {
            detail.packOn.mapNotNull { it.id.trim().takeIf(String::isNotEmpty) }.toSet()
        } else {
            emptySet()
        }
        if (detailPackOnIds.isNotEmpty() && expectedPackIds != detailPackOnIds) return true
        val selCanonical = detail.extension.id.trim()
        val enabledById = ownerRows.associate { it.id.trim() to (it.enabled != false && it.status != "disabled") }
        val newMemberAddedOrEnabled = if (declaredPackIds.isNotEmpty()) {
            ownerRows.any { row ->
                val rid = row.id.trim()
                val rowEnabled = row.enabled != false && row.status != "disabled"
                rid in declaredPackIds && rid !in expectedPackIds && (rowEnabled || rid !in prompt.baselineOwnerExtensionIds)
            }
        } else {
            ownerRows.any { row ->
                val rid = row.id.trim()
                val rowEnabled = row.enabled != false && row.status != "disabled"
                rid.isNotEmpty() &&
                    rid != prompt.extensionId &&
                    rid != selCanonical &&
                    rid !in prompt.baselineOwnerExtensionIds &&
                    rowEnabled
            }
        }
        if (newMemberAddedOrEnabled) return true
        return expectedPackIds.any { memberId ->
            memberId in prompt.baselineOwnerExtensionIds && enabledById[memberId] != true
        }
    }

    private fun onOwnershipObservedForGlobalAutoLocked(observedGen: Long) {
        if (currentGenLocked() != observedGen || isDemoLocked()) return
        if (reloadGlobalAutoOnOwnershipObservedHubGen != observedGen) return
        reloadGlobalAutoOnOwnershipObservedHubGen = null
        if (globalAutoReadJob?.isActive == true || globalAutoWriteJob?.isActive == true) return
        (activeScopeLocked() ?: defaultScope).launchTracked {
            refreshGlobalAutoUpgrades(expectedHubGen = observedGen)
        }
    }

    /**
     * R44-P1-2 / R45-P1-1 / R45-P2-3: Synchronously cancels any in-flight legacy global-auto-upgrades read/write,
     * invalidates cached legacy preference ownership AND any open ownerless legacy extension detail under
     * [hubStorageLock] the instant ANY coordinator observes a concrete manager, and schedules a replacement
     * global-auto-upgrades refresh under the concrete manager!
     */
    private fun onConcreteManagerObservedLocked(observedGen: Long) {
        if (currentGenLocked() != observedGen || isDemoLocked()) return
        val ext = state.value.extensions
        val cancelLegacyWrite = globalAutoWriteRequireLegacy &&
            (globalAutoWriteJob?.isActive == true || ext.togglingGlobalAutoUpgrades)
        // R52-P2-5: Cancel BOTH confirmed-legacy reads AND pre-concrete discovery reads (`globalAutoUpgradesOwner == null`)
        // when concrete manager B becomes observable so recovery can never lose a concurrent ownership update!
        val cancelLegacyRead = globalAutoReadJob?.isActive == true &&
            (globalAutoReadRequireLegacy || ext.globalAutoUpgradesOwner == null)
        val clearLegacyCache = ext.globalAutoUpgradesLegacyAllowed
        val detailOwnerless = ext.selectedExtensionId != null &&
            SpatialAssistantGovernanceModel.normalizeManager(ext.selectedExtensionManager) == null &&
            SpatialAssistantGovernanceModel.normalizeManager(ext.selectedDetail?.extension?.manager) == null
        if (!cancelLegacyWrite && !cancelLegacyRead && !clearLegacyCache && !detailOwnerless) return
        if (cancelLegacyWrite) {
            globalAutoWriteJob?.cancel()
            globalAutoWriteJob = null
            globalAutoWriteRequireLegacy = false
            globalAutoWriteSeq++
        }
        if (cancelLegacyRead) {
            globalAutoReadJob?.cancel()
            globalAutoReadJob = null
            globalAutoReadRequireLegacy = false
            globalAutoReadSeq++
        }
        val detailWasMutating = detailOwnerless && hasActiveExtensionMutationLocked()
        if (detailOwnerless) {
            cancelExtensionScopedJobsLocked()
        }
        state.update { current ->
            val curExt = current.extensions
            current.copy(
                extensions = curExt.copy(
                    selectedExtensionId = if (detailOwnerless) null else curExt.selectedExtensionId,
                    selectedExtensionManager = if (detailOwnerless) null else curExt.selectedExtensionManager,
                    selectedDetail = if (detailOwnerless) null else curExt.selectedDetail,
                    detailLoading = if (detailOwnerless) false else curExt.detailLoading,
                    detailError = if (detailOwnerless) null else curExt.detailError,
                    draftConfig = if (detailOwnerless) JsonObject(emptyMap()) else curExt.draftConfig,
                    numberInputs = if (detailOwnerless) emptyMap() else curExt.numberInputs,
                    numberErrors = if (detailOwnerless) emptyMap() else curExt.numberErrors,
                    fieldErrors = if (detailOwnerless) emptyMap() else curExt.fieldErrors,
                    configConflict = if (detailOwnerless) null else curExt.configConflict,
                    pendingCascade = if (detailOwnerless) null else curExt.pendingCascade,
                    mutatingExtension = if (detailOwnerless) false else curExt.mutatingExtension,
                    savingConfig = if (detailOwnerless) false else curExt.savingConfig,
                    mutatingContributionKeys = if (detailOwnerless) emptySet() else curExt.mutatingContributionKeys,
                    mutatingSecretNames = if (detailOwnerless) emptySet() else curExt.mutatingSecretNames,
                    removingHandoffIds = if (detailOwnerless) emptySet() else curExt.removingHandoffIds,
                    globalAutoUpgradesLoaded = if (clearLegacyCache || cancelLegacyWrite || cancelLegacyRead) false else curExt.globalAutoUpgradesLoaded,
                    globalAutoUpgrades = if (clearLegacyCache || cancelLegacyWrite || cancelLegacyRead) null else curExt.globalAutoUpgrades,
                    globalAutoUpgradesOwner = if (clearLegacyCache || cancelLegacyWrite || cancelLegacyRead) null else curExt.globalAutoUpgradesOwner,
                    globalAutoUpgradesOwnerEpoch = if (clearLegacyCache || cancelLegacyWrite || cancelLegacyRead) curExt.globalAutoUpgradesOwnerEpoch + 1L else curExt.globalAutoUpgradesOwnerEpoch,
                    globalAutoUpgradesLegacyAllowed = if (clearLegacyCache || cancelLegacyWrite || cancelLegacyRead) false else curExt.globalAutoUpgradesLegacyAllowed,
                    togglingGlobalAutoUpgrades = if (cancelLegacyWrite) false else curExt.togglingGlobalAutoUpgrades,
                    feedback = if (cancelLegacyWrite || detailWasMutating) {
                        SpatialExtensionFeedback(noticeKind = null, isError = true)
                    } else {
                        curExt.feedback
                    },
                ),
            )
        }
        // R53-P2-5: Schedule replacement read directly here even when `cancelLegacyWrite` canceled a queued write
        // BEFORE its coroutine body began executing (whose `finally` would never run!).
        val shouldScheduleAutoReplacement = (cancelLegacyRead || clearLegacyCache || cancelLegacyWrite) &&
            (globalAutoReadJob == null || globalAutoReadJob?.isActive != true)
        if (shouldScheduleAutoReplacement) {
            (activeScopeLocked() ?: defaultScope).launchTracked {
                refreshGlobalAutoUpgrades(expectedHubGen = observedGen)
            }
        }
    }

    /**
     * R45-P1-1 / R46-P2-1: Invalidates an open ownerless legacy extension detail before permitting any write or
     * detail-originated Market action once a concrete manager or multi-manager signal exists, preventing silent
     * redirection of legacy detail writes to manager B!
     */
    internal fun invalidateOwnerlessDetailIfConcreteManagerLocked(hubGen: Long): Boolean {
        if (isDemoLocked()) return false
        val ext = state.value.extensions
        if (ext.selectedExtensionId == null) return false
        val detailOwner = SpatialAssistantGovernanceModel.normalizeManager(ext.selectedExtensionManager)
            ?: SpatialAssistantGovernanceModel.normalizeManager(ext.selectedDetail?.extension?.manager)
        if (detailOwner != null) return false
        val ownershipInvalidated = defaultManagerDiscovery?.isOwnershipInvalidatedLocked(hubGen) == true
        if (resolveConcreteDefaultOwnerLocked(hubGen, isDemo = false) == null &&
            !hasMultiManagerSignalsLocked(hubGen) &&
            !ownershipInvalidated
        ) {
            return false
        }
        pendingReloadAfterMutation = null
        pendingInterruptedReload = null
        pendingAbsenceVerify = null
        pendingSavedConfigComparison = null
        cancelExtensionScopedJobsLocked()
        state.update { current ->
            current.copy(
                extensions = current.extensions.copy(
                    selectedExtensionId = null,
                    selectedExtensionManager = null,
                    selectedDetail = null,
                    detailLoading = false,
                    detailError = null,
                    draftConfig = JsonObject(emptyMap()),
                    acknowledgedSavedConfig = null,
                    numberInputs = emptyMap(),
                    numberErrors = emptyMap(),
                    fieldErrors = emptyMap(),
                    configConflict = null,
                    pendingCascade = null,
                    mutatingExtension = false,
                    savingConfig = false,
                    mutatingContributionKeys = emptySet(),
                    mutatingSecretNames = emptySet(),
                    removingHandoffIds = emptySet(),
                    feedback = SpatialExtensionFeedback(noticeKind = null, isError = true),
                ),
            )
        }
        // R49-P2-1: Notify Markets to bump `marketOwnerEpoch` even on parity-only invalidation so captured ownerless
        // Upgrade/Uninstall callbacks can NEVER redirect to a newly arrived concrete manager!
        onOwnerlessDetailInvalidatedLocked(hubGen)
        return true
    }

    /**
     * R55-P1-1 / R56-P2-4: Marks [socketGen] as ready for detail writes ONLY after `onReady` reconnect/roster
     * invalidation has finished on [connection] AND [socketGen] still matches live `connection.currentHello.value`.
     * Caller MUST hold [hubStorageLock].
     */
    fun markSocketReadyLocked(expectedHubGen: Long, connection: OkHttpHubConnection, socketGen: Long?) {
        if (currentGenLocked() != expectedHubGen || activeLiveConnectionLocked() !== connection) return
        if (socketGen != null && connection.currentHello.value?.generation != socketGen) return
        readySocketGen = socketGen
    }

    /**
     * R55-P1-1 / R56-P2-4: Clears [readySocketGen] immediately whenever `connection.currentHello` drops to null or
     * advances to a replacement socket generation before `onReady` finishes, while ignoring delayed/superseded
     * collector notifications that no longer match live `connection.currentHello.value`!
     * Caller MUST hold [hubStorageLock].
     */
    fun onSocketHelloChangedLocked(expectedHubGen: Long, connection: OkHttpHubConnection, socketGen: Long?) {
        if (currentGenLocked() != expectedHubGen || activeLiveConnectionLocked() !== connection) return
        val liveGen = connection.currentHello.value?.generation
        if (socketGen != liveGen) return
        if (liveGen == null || readySocketGen != liveGen) {
            readySocketGen = null
        }
    }

    /**
     * R46-P1-1 / R47-P1-2 / R53-P1-1 / R53-P1-2 / R54-P1-2 / R55-P2-1 / R55-P2-8: Revalidates generation, connection,
     * mutation sequence, pre-reconnect epoch, cascade consent epoch, uninstall watermark (for BOTH requested ID and
     * any recovered canonical ID!), and ownerless-legacy fencing under [hubStorageLock] immediately BEFORE dispatch.
     * Distinguishes [DetailDispatchGate.SilentAbort] (closed/uninstalled/superseded/ownerless-invalidated) from
     * [DetailDispatchGate.RecoverableFailure] (selection still current, but reconnect/roster invalidation prevented
     * dispatch — caller surfaces recoverable failure feedback and triggers queued reload!).
     */
    private fun evaluateDetailDispatchGateLocked(
        hubGen: Long,
        connection: OkHttpHubConnection?,
        targetOwner: String?,
        seqValid: Boolean,
        startReconnectEpoch: Long,
        cleanId: String,
        startUninstallEpoch: Long,
        extraCheckId: String? = null,
        extraCheckOwner: String? = targetOwner,
        requireCascadeConsent: Boolean = false,
        startCascadeConsentEpoch: Long = 0L,
        expectedPackMembersFollow: Boolean? = null,
        expectedPackMemberIds: Set<String>? = null,
        expectedBaselineOwnerExtIds: Set<String>? = null,
    ): DetailDispatchGate {
        if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || !seqValid) {
            return DetailDispatchGate.SilentAbort
        }
        if (wasUninstalledSinceLocked(targetOwner, cleanId, startUninstallEpoch)) {
            return DetailDispatchGate.SilentAbort
        }
        if (!extraCheckId.isNullOrBlank() &&
            wasUninstalledSinceLocked(extraCheckOwner ?: targetOwner, extraCheckId, startUninstallEpoch)
        ) {
            return DetailDispatchGate.SilentAbort
        }
        val ownershipInvalidated = defaultManagerDiscovery?.isOwnershipInvalidatedLocked(hubGen) == true
        if (targetOwner == null &&
            (resolveConcreteDefaultOwnerLocked(hubGen, isDemo = false) != null ||
                hasMultiManagerSignalsLocked(hubGen) ||
                ownershipInvalidated)
        ) {
            invalidateOwnerlessDetailIfConcreteManagerLocked(hubGen)
            return DetailDispatchGate.SilentAbort
        }
        if (reconnectEpoch != startReconnectEpoch) {
            queueReloadIfSelectedLocked(hubGen, cleanId, targetOwner)
            return if (state.value.extensions.selectedExtensionId == cleanId) {
                DetailDispatchGate.RecoverableFailure
            } else {
                DetailDispatchGate.SilentAbort
            }
        }
        if (requireCascadeConsent) {
            val curDetail = state.value.extensions.selectedDetail
            val curCanonicalId = curDetail?.extension?.id?.trim()?.ifBlank { cleanId }
            val canonicalChanged = curDetail == null || curCanonicalId != cleanId
            val packMembersChanged = expectedPackMembersFollow != null && run {
                if (curDetail == null) {
                    true
                } else {
                    val currentMemberIds = if (curDetail.packMembersFollow) curDetail.packOn.map { it.id }.toSet() else emptySet()
                    val detailChanged = if (expectedPackMembersFollow) {
                        !curDetail.packMembersFollow ||
                            currentMemberIds.isEmpty() ||
                            (expectedPackMemberIds != null && currentMemberIds != expectedPackMemberIds)
                    } else {
                        curDetail.packMembersFollow && currentMemberIds.isNotEmpty()
                    }
                    detailChanged || packCascadeMembersChangedAgainstListingLocked(
                        prompt = SpatialExtensionCascadePrompt(
                            extensionId = cleanId,
                            extensionName = cleanId,
                            dependents = emptyList(),
                            isPack = false,
                            packMembersFollow = expectedPackMembersFollow,
                            packMemberIds = expectedPackMemberIds.orEmpty(),
                            baselineOwnerExtensionIds = expectedBaselineOwnerExtIds.orEmpty(),
                        ),
                        detail = curDetail,
                        owner = targetOwner,
                    )
                }
            }
            if (cascadeConsentEpoch != startCascadeConsentEpoch || canonicalChanged || packMembersChanged) {
                queueReloadIfSelectedLocked(hubGen, cleanId, targetOwner)
                return if (state.value.extensions.selectedExtensionId == cleanId) {
                    DetailDispatchGate.RecoverableFailure
                } else {
                    DetailDispatchGate.SilentAbort
                }
            }
        }
        return DetailDispatchGate.Allow
    }

    private fun migratePendingAfterCanonicalizationLocked(
        oldId: String,
        canonicalId: String,
        owner: String?,
    ) {
        if (canonicalId == oldId) return
        val normOwner = SpatialAssistantGovernanceModel.normalizeManager(owner)
        pendingReloadAfterMutation?.let { cur ->
            if (cur.extensionId == oldId && cur.manager == normOwner) {
                pendingReloadAfterMutation = cur.copy(extensionId = canonicalId)
            }
        }
        pendingInterruptedReload?.let { cur ->
            if (cur.extensionId == oldId && cur.manager == normOwner) {
                pendingInterruptedReload = cur.copy(extensionId = canonicalId)
            }
        }
        pendingAbsenceVerify?.let { cur ->
            if (cur.extensionId == oldId && cur.manager == normOwner) {
                pendingAbsenceVerify = cur.copy(extensionId = canonicalId)
            }
        }
        pendingSavedConfigComparison?.let { cur ->
            if (cur.extensionId == oldId && cur.manager == normOwner) {
                pendingSavedConfigComparison = cur.copy(extensionId = canonicalId)
            }
        }
    }

    private fun consumePendingReloadAfterMutationLocked(
        hubGen: Long,
        expectedExtId: String,
        expectedOwner: String?,
    ): PendingDetailReload? {
        if (currentGenLocked() != hubGen || hasActiveExtensionMutationLocked()) return null
        val normExpectedOwner = SpatialAssistantGovernanceModel.normalizeManager(expectedOwner)
        val ext = state.value.extensions
        val selId = ext.selectedExtensionId ?: return null
        val selOwner = SpatialAssistantGovernanceModel.normalizeManager(
            ext.selectedDetail?.extension?.manager ?: ext.selectedExtensionManager,
        )
        // R50-P2-4: Follow canonicalization (`old-id` -> `new-id`) during the mutation!
        val effectiveId = when {
            selId == expectedExtId -> expectedExtId
            ext.renamedAliases[normExpectedOwner to expectedExtId] == selId -> selId
            else -> return null
        }
        if (selOwner != normExpectedOwner) {
            return null
        }
        val queued = pendingReloadAfterMutation?.takeIf {
            it.hubGen == hubGen &&
                (it.extensionId == effectiveId || it.extensionId == expectedExtId) &&
                it.manager == normExpectedOwner
        }?.copy(extensionId = effectiveId)
        val interrupted = pendingInterruptedReload?.takeIf {
            it.hubGen == hubGen &&
                (it.extensionId == effectiveId || it.extensionId == expectedExtId) &&
                it.manager == normExpectedOwner
        }?.copy(extensionId = effectiveId)
        if (queued == null && interrupted == null) return null
        if (queued != null) pendingReloadAfterMutation = null
        if (interrupted != null) pendingInterruptedReload = null
        return queued ?: interrupted
    }

    private fun consumePendingAbsenceVerifyLocked(
        hubGen: Long,
        expectedExtId: String,
        expectedOwner: String?,
    ): PendingAbsenceVerify? {
        if (currentGenLocked() != hubGen || hasActiveExtensionMutationLocked()) return null
        val pending = pendingAbsenceVerify ?: return null
        val normExpectedOwner = SpatialAssistantGovernanceModel.normalizeManager(expectedOwner)
        val ext = state.value.extensions
        val selId = ext.selectedExtensionId ?: return null
        val selOwner = SpatialAssistantGovernanceModel.normalizeManager(
            ext.selectedDetail?.extension?.manager ?: ext.selectedExtensionManager,
        )
        // R50-P2-4: Follow canonicalization (`old-id` -> `new-id`) during the mutation!
        val effectiveId = when {
            selId == expectedExtId -> expectedExtId
            ext.renamedAliases[normExpectedOwner to expectedExtId] == selId -> selId
            else -> return null
        }
        if (pending.hubGen != hubGen ||
            (pending.extensionId != effectiveId && pending.extensionId != expectedExtId) ||
            pending.manager != normExpectedOwner ||
            selOwner != normExpectedOwner
        ) {
            return null
        }
        pendingAbsenceVerify = null
        return pending.copy(extensionId = effectiveId)
    }

    /**
     * R50-P1-2 / R51-P1-4: Clears cached rename aliases AND cancels pre-reconnect detail/absence-verification jobs
     * on WebSocket reconnect because extension operation events are not replayed across disconnects and a delayed
     * pre-reconnect canonical response must never recreate an obsolete alias or prune an independently installed row.
     * Caller MUST hold [hubStorageLock].
     */
    fun clearRenamedAliasesOnReconnectLocked(expectedHubGen: Long) {
        if (currentGenLocked() != expectedHubGen) return
        reconnectEpoch += 1L
        cascadeConsentEpoch += 1L
        readySocketGen = null
        val ext = state.value.extensions
        val hadActiveDetail = detailJob?.isActive == true || ext.detailLoading
        val hadActiveDetailOrVerify = hadActiveDetail || absenceVerifyJob?.isActive == true
        val selId = ext.selectedExtensionId
        val selOwner = SpatialAssistantGovernanceModel.normalizeManager(
            ext.selectedDetail?.extension?.manager ?: ext.selectedExtensionManager,
        )
        // R52-P2-4: Remember an interrupted detail refresh (including populated v1 -> v2 refreshes!) so the
        // post-reconnect listing confirming the installation relaunches it!
        if (hadActiveDetail && selId != null && selOwner != null) {
            reconnectCanceledDetailRefresh = selId to selOwner
        }
        detailJob?.cancel(); detailJob = null; detailSeq++
        absenceVerifyJob?.cancel(); absenceVerifyJob = null; absenceVerifySeq++
        // R54-P2-2: Always invalidate outstanding cascade consent prompts on reconnect so a stale dependents list
        // can NEVER confirm `cascade=true` against modified post-disconnect dependents!
        if (ext.renamedAliases.isEmpty() && !hadActiveDetailOrVerify && ext.pendingCascade == null) return
        state.update { current ->
            val curExt = current.extensions
            if (curExt.renamedAliases.isEmpty() && !curExt.detailLoading && curExt.pendingCascade == null) {
                current
            } else {
                current.copy(
                    extensions = curExt.copy(
                        renamedAliases = emptyMap(),
                        detailLoading = false,
                        pendingCascade = null,
                    ),
                )
            }
        }
    }

    internal suspend fun awaitActiveJobsForTest() {
        while (true) {
            val snapshot = synchronized(trackedJobsLock) {
                trackedJobsForTest.toList()
            }
            if (snapshot.isEmpty()) break
            snapshot.forEach { it.join() }
        }
    }

    /**
     * R48-P2-6 / R49-P1-2 / R49-P2-6: Because merged multi-manager `/api/v1/extensions` responses silently omit
     * managers whose per-manager listing failed (`ownership_lists.go:193-198`), NEVER destructively close an open
     * detail directly from listing absence! Instead, schedule a non-destructive owner-scoped verification GET
     * (`GET /api/v1/extensions/{id}` pinned to the detail's owner) — immediately when idle, or deferred right after
     * an in-flight detail GET or active local mutation completes — and ONLY clear/close the detail when that
     * owner-scoped probe returns HTTP 404/410 (and NOT `404 no_manager`)! Caller MUST hold [hubStorageLock].
     */
    fun onAuthoritativeInstalledExtensionsSyncedLocked(
        expectedHubGen: Long,
        installedExtensions: List<HubExtension>,
        liveConfirmedManagers: Set<String>?,
    ) {
        if (currentGenLocked() != expectedHubGen || isDemoLocked()) return
        val currentDefault = resolveConcreteDefaultOwnerLocked(expectedHubGen, isDemo = false)
        // R50-P1-2: Prune any historical alias `(aliasOwner, aliasId) -> canonicalId` whenever `aliasId` is now
        // independently installed on a matching owner (`identity.go:26-37`: exact installed identity takes priority!).
        val existingAliases = state.value.extensions.renamedAliases
        if (existingAliases.isNotEmpty() && installedExtensions.isNotEmpty()) {
            val prunedAliases = existingAliases.filterNot { (key, _) ->
                val (aliasOwner, aliasId) = key
                val normAliasOwner = SpatialAssistantGovernanceModel.normalizeManager(aliasOwner)
                installedExtensions.any { row ->
                    if (row.id != aliasId) {
                        false
                    } else {
                        val rowOwner = SpatialAssistantGovernanceModel.normalizeManager(row.manager)
                        when {
                            normAliasOwner == null -> rowOwner == null || rowOwner == currentDefault || rowOwner == "assistant"
                            rowOwner == null -> currentDefault == null || currentDefault == normAliasOwner
                            else -> rowOwner == normAliasOwner
                        }
                    }
                }
            }
            if (prunedAliases.size != existingAliases.size) {
                state.update { cur ->
                    cur.copy(extensions = cur.extensions.copy(renamedAliases = prunedAliases))
                }
            }
        }
        val ext = state.value.extensions
        val selId = ext.selectedExtensionId ?: return
        val selCanonicalId = ext.selectedDetail?.extension?.id?.trim()?.takeIf(String::isNotEmpty)
        val selOwner = SpatialAssistantGovernanceModel.normalizeManager(
            ext.selectedDetail?.extension?.manager ?: ext.selectedExtensionManager,
        )
        // Only treat absence as worth probing when the selected detail's manager was live-confirmed in this listing!
        if (liveConfirmedManagers != null) {
            if (selOwner != null && selOwner !in liveConfirmedManagers) return
            if (selOwner == null && (liveConfirmedManagers.isEmpty() || (currentDefault != null && currentDefault !in liveConfirmedManagers))) return
        }
        // R51-P2-4: Do NOT treat a declared catalog `upgrade.renameTo` as proof that `selId` is still installed —
        // when `selId` is absent from the listing and `new-id` is present, running the non-destructive owner-scoped
        // verification GET returns HTTP 200 and seamlessly adopts canonical `new-id` (v2, schema) while preserving drafts!
        val stillInstalled = installedExtensions.any { row ->
            val idMatch = row.id == selId ||
                (selCanonicalId != null && row.id == selCanonicalId)
            if (!idMatch) {
                false
            } else {
                val rowOwner = SpatialAssistantGovernanceModel.normalizeManager(row.manager)
                when {
                    selOwner == null -> rowOwner == null || rowOwner == currentDefault || rowOwner == "assistant"
                    rowOwner == null -> currentDefault == null || currentDefault == selOwner
                    else -> rowOwner == selOwner
                }
            }
        }
        if (stillInstalled) {
            if (pendingAbsenceVerify?.extensionId == selId && pendingAbsenceVerify?.manager == selOwner) {
                pendingAbsenceVerify = null
            }
            absenceVerifyJob?.cancel(); absenceVerifyJob = null; absenceVerifySeq++
            // R59-P2-1: If a pack disable or dependent cascade confirmation is open and authoritative listing shows
            // new/changed pack members on this owner, invalidate consent immediately and trigger a fresh detail reload!
            val curPending = ext.pendingCascade
            val curDetail = ext.selectedDetail
            var packMembersInvalidated = false
            if (curPending != null && curDetail != null &&
                packCascadeMembersChangedAgainstListingLocked(curPending, curDetail, selOwner, installedExtensions)
            ) {
                packMembersInvalidated = true
                cascadeConsentEpoch += 1L
                state.update { cur ->
                    if (cur.extensions.pendingCascade?.promptToken != curPending.promptToken) {
                        cur
                    } else {
                        cur.copy(extensions = cur.extensions.copy(pendingCascade = null))
                    }
                }
            }
            // R51-P1-4 / R52-P2-4 / R53-P2-4: If a pre-reconnect detail load OR populated-detail refresh (e.g. v1 -> v2)
            // was canceled on reconnect, reload once the fresh post-reconnect listing confirms `selId` is installed;
            // if a local mutation is currently active, hand the marker off to `pendingInterruptedReload` so even a
            // failed mutation triggers recovery reload in its `finally` block!
            val interruptedByReconnect = reconnectCanceledDetailRefresh?.let { (rId, rOwner) ->
                rId == selId && rOwner == selOwner
            } == true
            val needsReconnectReload = interruptedByReconnect ||
                packMembersInvalidated ||
                (ext.selectedDetail == null && !ext.detailLoading && ext.detailError == null)
            if (needsReconnectReload) {
                if (hasActiveExtensionMutationLocked()) {
                    reconnectCanceledDetailRefresh = null
                    if (pendingInterruptedReload == null) {
                        pendingInterruptedReload = PendingDetailReload(
                            hubGen = expectedHubGen,
                            extensionId = selId,
                            manager = selOwner,
                            preserveFieldErrors = true,
                        )
                    }
                } else if (detailJob?.isActive != true) {
                    reconnectCanceledDetailRefresh = null
                    (activeScopeLocked() ?: defaultScope).launchTracked {
                        openExtension(
                            id = selId,
                            expectedHubGen = expectedHubGen,
                            manager = selOwner,
                            onlyIfSelectedMatch = true,
                            preserveFieldErrorsOnSameExt = true,
                        )
                    }
                }
            }
            return
        }
        // R49-P2-6: If an initial detail load OR local mutation is currently in flight, defer owner-scoped absence
        // verification so a stale pre-removal GET or completed mutation immediately verifies against the owner!
        if (hasActiveExtensionMutationLocked() || detailJob?.isActive == true || ext.detailLoading) {
            pendingAbsenceVerify = PendingAbsenceVerify(expectedHubGen, selId, selOwner)
            return
        }
        launchAbsenceVerificationLocked(expectedHubGen, selId, selOwner)
    }

    private fun launchAbsenceVerification(hubGen: Long, extensionId: String, owner: String?) {
        synchronized(hubStorageLock) {
            launchAbsenceVerificationLocked(hubGen, extensionId, owner)
        }
    }

    private fun launchAbsenceVerificationLocked(hubGen: Long, extensionId: String, owner: String?) {
        if (currentGenLocked() != hubGen || isDemoLocked()) return
        val ext = state.value.extensions
        if (ext.selectedExtensionId != extensionId) return
        if (hasActiveExtensionMutationLocked() || detailJob?.isActive == true || ext.detailLoading) {
            pendingAbsenceVerify = PendingAbsenceVerify(hubGen, extensionId, SpatialAssistantGovernanceModel.normalizeManager(owner))
            return
        }
        val normOwner = SpatialAssistantGovernanceModel.normalizeManager(
            owner ?: ext.selectedDetail?.extension?.manager ?: ext.selectedExtensionManager,
        )
        val connection = activeLiveConnectionLocked()
        val scope = activeScopeLocked() ?: defaultScope
        val api = activeApiLocked(hubGen) ?: return
        absenceVerifyJob?.cancel()
        val seq = ++absenceVerifySeq
        val fetchStartUninstallEpoch = extensionUninstallEpochSeq
        val fetchStartObsSeq = defaultManagerDiscovery?.nextLiveObservationSeqLocked(hubGen) ?: 0L
        val job = scope.launchTracked(Dispatchers.IO) {
            val result = runCatching {
                withContext(requestManagerContext(normOwner)) {
                    api.extension(extensionId)
                }
            }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            result.onSuccess { freshDetail ->
                // R49-P1-2 / R50-P2-5 / R52-P2-1 / R53-P2-1 / R60-P2-3: Extension still exists on its owner unless its
                // canonical ID was uninstalled AFTER this verification GET started — record pre-request positive
                // observation so older ambiguous-member Tier-2 404s cannot evict this fresh detail!
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || absenceVerifySeq != seq) {
                        return@launchTracked
                    }
                    absenceVerifyJob = null
                    if (hasActiveExtensionMutationLocked() || detailJob?.isActive == true) return@launchTracked
                    val curExt = state.value.extensions
                    val curOwner = SpatialAssistantGovernanceModel.normalizeManager(
                        curExt.selectedDetail?.extension?.manager ?: curExt.selectedExtensionManager,
                    )
                    if (curExt.selectedExtensionId != extensionId || curOwner != normOwner) return@launchTracked
                    val resolvedDetailOwner = SpatialAssistantGovernanceModel.normalizeManager(freshDetail.extension.manager) ?: normOwner
                    val canonicalId = freshDetail.extension.id.trim().ifBlank { extensionId }
                    if (wasUninstalledSinceLocked(resolvedDetailOwner, canonicalId, fetchStartUninstallEpoch)) {
                        closeExtensionLocked(hubGen)
                    } else if (resolvedDetailOwner == null && (resolveConcreteDefaultOwnerLocked(hubGen, isDemo = false) != null || hasMultiManagerSignalsLocked(hubGen))) {
                        invalidateOwnerlessDetailIfConcreteManagerLocked(hubGen)
                    } else {
                        applyLoadedDetailLocked(
                            id = extensionId,
                            rawDetail = freshDetail,
                            expectedManager = normOwner,
                            observedAtObsSeq = fetchStartObsSeq,
                        )
                    }
                }
                return@launchTracked
            }
            val extNotFound = (err as? HubFailure)?.let { hf ->
                (hf.status == 404 || hf.status == 410) &&
                    !(hf.status == 404 && hf.code.equals("no_manager", ignoreCase = true))
            } == true
            var confirmedRemovedIds: List<String> = emptyList()
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || absenceVerifySeq != seq) {
                    return@launchTracked
                }
                absenceVerifyJob = null
                if (!extNotFound) return@launchTracked
                val curExt = state.value.extensions
                val curOwner = SpatialAssistantGovernanceModel.normalizeManager(
                    curExt.selectedDetail?.extension?.manager ?: curExt.selectedExtensionManager,
                )
                if (curExt.selectedExtensionId != extensionId || curOwner != normOwner) return@launchTracked
                // R50-P2-3: If a local mutation started while this absence verification GET was in flight and returned
                // HTTP 404, defer absence verification until the mutation completes so the 404 is NEVER silently lost!
                if (hasActiveExtensionMutationLocked()) {
                    pendingAbsenceVerify = PendingAbsenceVerify(hubGen, extensionId, normOwner)
                    return@launchTracked
                }
                val wasOwnerlessDetail = normOwner == null &&
                    SpatialAssistantGovernanceModel.normalizeManager(curExt.selectedDetail?.extension?.manager) == null
                val canonicalId = curExt.selectedDetail?.extension?.id?.trim()?.takeIf(String::isNotEmpty)
                confirmedRemovedIds = listOfNotNull(extensionId, canonicalId).distinct()
                val removedSet = confirmedRemovedIds.toSet()
                pendingReloadAfterMutation = null
                pendingInterruptedReload = null
                pendingAbsenceVerify = null
                pendingSavedConfigComparison = null
                cancelExtensionScopedJobsLocked()
                state.update { current ->
                    current.copy(
                        extensions = current.extensions.copy(
                            selectedExtensionId = null,
                            selectedExtensionManager = null,
                            selectedDetail = null,
                            detailLoading = false,
                            detailError = null,
                            draftConfig = JsonObject(emptyMap()),
                            numberInputs = emptyMap(),
                            numberErrors = emptyMap(),
                            fieldErrors = emptyMap(),
                            configConflict = null,
                            pendingCascade = null,
                            mutatingExtension = false,
                            savingConfig = false,
                            mutatingContributionKeys = emptySet(),
                            mutatingSecretNames = emptySet(),
                            removingHandoffIds = emptySet(),
                            renamedAliases = pruneAliasesLocked(current.extensions.renamedAliases, removedSet, normOwner),
                        ),
                    )
                }
                // R53-P2-6: Advance `marketOwnerEpoch` when absence-verification 404/410 removes an ownerless detail!
                if (wasOwnerlessDetail) {
                    onOwnerlessDetailInvalidatedLocked(hubGen)
                }
            }
            confirmedRemovedIds.forEach { removedId ->
                onExtensionNotFoundForOwner(hubGen, removedId, normOwner)
            }
        }
        if (job.isActive) {
            absenceVerifyJob = job
        }
    }

    private fun pruneAliasesLocked(
        aliases: Map<Pair<String?, String>, String>,
        removedIds: Set<String>,
        targetOwner: String?,
    ): Map<Pair<String?, String>, String> {
        if (aliases.isEmpty() || removedIds.isEmpty()) return aliases
        val normTarget = SpatialAssistantGovernanceModel.normalizeManager(targetOwner)
        return aliases.filterNot { (key, canonicalId) ->
            val (aliasOwner, aliasId) = key
            val normAliasOwner = SpatialAssistantGovernanceModel.normalizeManager(aliasOwner)
            val ownerMatches = normTarget == null || normAliasOwner == null || normAliasOwner == normTarget
            ownerMatches && (aliasId in removedIds || canonicalId in removedIds)
        }
    }

    /** Cancels all in-flight jobs and clears Demo overlays on hub teardown; caller MUST hold [hubStorageLock]. */
    fun clearLocked() {
        cancelExtensionScopedJobsLocked()
        globalAutoReadJob?.cancel(); globalAutoReadJob = null; globalAutoReadSeq++
        globalAutoReadRequireLegacy = false
        globalAutoWriteJob?.cancel(); globalAutoWriteJob = null; globalAutoWriteSeq++
        globalAutoWriteRequireLegacy = false
        reloadGlobalAutoOnOwnershipObservedHubGen = null
        reconnectEpoch = 0L
        readySocketGen = null
        cascadeConsentEpoch = 0L
        cascadePromptSeq = 0L
        pendingSavedConfigComparison = null
        draftEditSeq = 0L
        reconnectCanceledDetailRefresh = null
        extensionUninstallEpochSeq = 0L
        lastUninstalledSeqByExt.clear()
        pendingReloadAfterMutation = null
        pendingInterruptedReload = null
        pendingAbsenceVerify = null
        demoDetailsById.clear()
        demoGlobalAutoUpgrades = true
        demoRevCounter = 2
    }

    private fun cancelExtensionScopedJobsLocked() {
        detailJob?.cancel(); detailJob = null; detailSeq++
        absenceVerifyJob?.cancel(); absenceVerifyJob = null; absenceVerifySeq++
        writeJob?.cancel(); writeJob = null; writeSeq++
        inFlightCascadeConsent = null
        keyedOpSeq++
        contributionJobs.values.forEach { it.cancel() }; contributionJobs.clear(); contributionSeqs.clear()
        secretJobs.values.forEach { it.cancel() }; secretJobs.clear(); secretSeqs.clear()
        handoffJobs.values.forEach { it.cancel() }; handoffJobs.clear(); handoffSeqs.clear()
    }

    private fun activeApiLocked(hubGen: Long): ExtensionManagement? {
        apiProvider?.let { return it(hubGen) }
        return activeExtensionManagementLocked()
    }

    private fun isDemoLocked(): Boolean =
        activeDemoHubLocked() != null && activeLiveConnectionLocked() == null && apiProvider == null

    private fun hasActiveExtensionMutationLocked(): Boolean {
        val ext = state.value.extensions
        return ext.mutatingExtension ||
            ext.savingConfig ||
            ext.mutatingContributionKeys.isNotEmpty() ||
            ext.mutatingSecretNames.isNotEmpty() ||
            ext.removingHandoffIds.isNotEmpty() ||
            writeJob?.isActive == true ||
            contributionJobs.values.any { it.isActive } ||
            secretJobs.values.any { it.isActive } ||
            handoffJobs.values.any { it.isActive }
    }

    fun dismissFeedback(expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            state.update { it.copy(extensions = it.extensions.copy(feedback = null)) }
        }
    }

    fun dismissCascadePrompt(expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            state.update { it.copy(extensions = it.extensions.copy(pendingCascade = null)) }
        }
    }

    /**
     * R42-P1-2: Invalidate global auto-upgrade ownership, cancel in-flight reads/writes, advance owner epoch,
     * and reload from the new default manager on roster change so writes can NEVER silently land on manager B!
     */
    fun onManagersRosterInvalidated(expectedHubGen: Long) {
        var shouldReload = false
        synchronized(hubStorageLock) {
            if (currentGenLocked() != expectedHubGen) return
            cascadeConsentEpoch += 1L
            if (defaultManagerDiscovery != null && !defaultManagerDiscovery.isOwnershipInvalidatedLocked(expectedHubGen)) {
                defaultManagerDiscovery.invalidateOwnershipLocked(expectedHubGen)
            }
            val ext = state.value.extensions
            val hadPrefOrJob = ext.globalAutoUpgradesLoaded ||
                ext.globalAutoUpgrades != null ||
                globalAutoReadJob?.isActive == true
            // R47-P1-2: Also close any open ownerless legacy detail on roster invalidation/reconnect so unpinned
            // detail writes can NEVER dispatch onto a newly established default manager B while discovery is pending!
            val detailOwnerless = !isDemoLocked() &&
                ext.selectedExtensionId != null &&
                SpatialAssistantGovernanceModel.normalizeManager(ext.selectedExtensionManager) == null &&
                SpatialAssistantGovernanceModel.normalizeManager(ext.selectedDetail?.extension?.manager) == null
            val detailWasMutating = detailOwnerless && hasActiveExtensionMutationLocked()
            if (detailOwnerless) {
                pendingReloadAfterMutation = null
                pendingInterruptedReload = null
                pendingAbsenceVerify = null
                pendingSavedConfigComparison = null
                cancelExtensionScopedJobsLocked()
                onOwnerlessDetailInvalidatedLocked(expectedHubGen)
            }
            globalAutoReadJob?.cancel(); globalAutoReadJob = null; globalAutoReadSeq++
            globalAutoWriteJob?.cancel(); globalAutoWriteJob = null; globalAutoWriteSeq++
            state.update { current ->
                val curExt = current.extensions
                current.copy(
                    extensions = curExt.copy(
                        selectedExtensionId = if (detailOwnerless) null else curExt.selectedExtensionId,
                        selectedExtensionManager = if (detailOwnerless) null else curExt.selectedExtensionManager,
                        selectedDetail = if (detailOwnerless) null else curExt.selectedDetail,
                        detailLoading = if (detailOwnerless) false else curExt.detailLoading,
                        detailError = if (detailOwnerless) null else curExt.detailError,
                        draftConfig = if (detailOwnerless) JsonObject(emptyMap()) else curExt.draftConfig,
                        numberInputs = if (detailOwnerless) emptyMap() else curExt.numberInputs,
                        numberErrors = if (detailOwnerless) emptyMap() else curExt.numberErrors,
                        fieldErrors = if (detailOwnerless) emptyMap() else curExt.fieldErrors,
                        configConflict = if (detailOwnerless) null else curExt.configConflict,
                        pendingCascade = null,
                        mutatingExtension = if (detailOwnerless) false else curExt.mutatingExtension,
                        savingConfig = if (detailOwnerless) false else curExt.savingConfig,
                        mutatingContributionKeys = if (detailOwnerless) emptySet() else curExt.mutatingContributionKeys,
                        mutatingSecretNames = if (detailOwnerless) emptySet() else curExt.mutatingSecretNames,
                        removingHandoffIds = if (detailOwnerless) emptySet() else curExt.removingHandoffIds,
                        globalAutoUpgradesLoaded = false,
                        globalAutoUpgrades = null,
                        globalAutoUpgradesOwner = null,
                        globalAutoUpgradesOwnerEpoch = curExt.globalAutoUpgradesOwnerEpoch + 1L,
                        globalAutoUpgradesLegacyAllowed = false,
                        togglingGlobalAutoUpgrades = false,
                        feedback = if (detailWasMutating) {
                            SpatialExtensionFeedback(noticeKind = null, isError = true)
                        } else {
                            curExt.feedback
                        },
                    ),
                )
            }
            shouldReload = hadPrefOrJob && !isDemoLocked()
        }
        if (shouldReload) {
            refreshGlobalAutoUpgrades(expectedHubGen = expectedHubGen)
        }
    }

    private sealed class GlobalAutoOwnerOutcome {
        data class Resolved(val owner: String) : GlobalAutoOwnerOutcome()
        data object LegacyUnsupported : GlobalAutoOwnerOutcome()
        data object Unresolved : GlobalAutoOwnerOutcome()
    }

    private fun hasMultiManagerSignalsLocked(hubGen: Long): Boolean {
        val cur = state.value
        return cur.hubParity.extensions.any { !it.manager.isNullOrBlank() } ||
            cur.sessions.any { !it.manager.isNullOrBlank() } ||
            cur.machines.any { !it.manager.isNullOrBlank() } ||
            defaultManagerDiscovery?.hasObservedConcreteManagerLocked(hubGen) == true
    }

    private fun resolveConcreteDefaultOwnerLocked(hubGen: Long, isDemo: Boolean): String? {
        if (isDemo) return null
        val cur = state.value
        if (cur.observedDefaultManagerGen == hubGen) {
            return SpatialAssistantGovernanceModel.normalizeManager(cur.observedDefaultManagerId)
        }
        return SpatialAssistantGovernanceModel.normalizeManager(
            cur.assistantGovernance.extensionTrustManagerId.takeIf { cur.assistantGovernance.extensionTrustOwnerChecked },
        )
    }

    private suspend fun discoverGlobalAutoOwnerOutcome(
        hubGen: Long,
        connection: OkHttpHubConnection?,
    ): GlobalAutoOwnerOutcome {
        val testOverride = discoverDefaultManagerOverrideForTest
        if (testOverride != null) {
            val discoverySeq = synchronized(hubStorageLock) { defaultManagerDiscovery?.nextSeqLocked() ?: 0L }
            val resolved = runCatching { testOverride(hubGen) }
                .onFailure { if (it is CancellationException) throw it }
                .getOrNull()
                ?.let(SpatialAssistantGovernanceModel::normalizeManager)
            if (resolved != null) {
                val accepted = if (defaultManagerDiscovery != null && discoverySeq > 0L) {
                    synchronized(hubStorageLock) {
                        currentGenLocked() == hubGen &&
                            activeLiveConnectionLocked() === connection &&
                            defaultManagerDiscovery.recordOrConfirmSameEpochLocked(hubGen, discoverySeq, resolved)
                    }
                } else {
                    synchronized(hubStorageLock) {
                        currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection
                    }
                }
                return if (accepted) GlobalAutoOwnerOutcome.Resolved(resolved) else GlobalAutoOwnerOutcome.Unresolved
            }
            val multiMgr = synchronized(hubStorageLock) { hasMultiManagerSignalsLocked(hubGen) }
            if (multiMgr) return GlobalAutoOwnerOutcome.Unresolved
            val legacyAccepted = if (defaultManagerDiscovery != null && discoverySeq > 0L) {
                // R48-P1-1 / R49-P1-1: Record a confirmed legacy-null observation AND require `recordLocked` to accept
                // this sequence so a superseded discovery never authorizes an unpinned write!
                synchronized(hubStorageLock) {
                    currentGenLocked() == hubGen &&
                        activeLiveConnectionLocked() === connection &&
                        defaultManagerDiscovery.recordOrConfirmSameEpochLocked(hubGen, discoverySeq, null)
                }
            } else {
                synchronized(hubStorageLock) {
                    currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection
                }
            }
            return if (legacyAccepted) GlobalAutoOwnerOutcome.LegacyUnsupported else GlobalAutoOwnerOutcome.Unresolved
        }
        var multiMgrAtStart = false
        val (baseUrl, token, discoverySeq) = synchronized(hubStorageLock) {
            multiMgrAtStart = hasMultiManagerSignalsLocked(hubGen)
            if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || connection == null) {
                return if (multiMgrAtStart) GlobalAutoOwnerOutcome.Unresolved else GlobalAutoOwnerOutcome.LegacyUnsupported
            }
            Triple(
                connection.route.value?.endpoint?.url ?: activeHubUrlLocked(),
                activeTokenLocked(),
                defaultManagerDiscovery?.nextSeqLocked() ?: 0L,
            )
        }
        val root = baseUrl?.trimEnd('/')?.toHttpUrlOrNull() ?: return GlobalAutoOwnerOutcome.Unresolved
        val bearer = token?.takeIf(String::isNotBlank) ?: return GlobalAutoOwnerOutcome.Unresolved
        val url = root.newBuilder().addPathSegment("api").addPathSegment("v1").addPathSegment("managers").build()
        val req = Request.Builder()
            .url(url)
            .header("Authorization", "Bearer $bearer")
            .header("Accept", "application/json")
            .get()
            .build()
        var routeUnsupported = false
        val resolvedId = try {
            connection!!.http.client.newCall(req).execute().use { res ->
                if (!res.isSuccessful) {
                    if (res.code == 404 || res.code == 405 || res.code == 501) routeUnsupported = true
                    return@use null
                }
                val obj = JsonCodec.parseToJsonElement(res.body?.string().orEmpty()) as? JsonObject ?: return@use null
                val topDefault = (obj["default"] as? JsonPrimitive)?.takeIf { it.isString }?.content?.trim()?.takeIf(String::isNotEmpty)
                if (topDefault != null) {
                    topDefault
                } else {
                    val arr = obj["managers"] as? JsonArray ?: return@use null
                    val flagged = arr.mapNotNull { el ->
                        val m = el as? JsonObject ?: return@mapNotNull null
                        val isDef = (m["default"] as? JsonPrimitive)?.takeIf { !it.isString }?.content == "true"
                        if (isDef) (m["id"] as? JsonPrimitive)?.takeIf { it.isString }?.content?.trim()?.takeIf(String::isNotEmpty) else null
                    }
                    if (flagged.size == 1) flagged.single() else null
                }
            }
        } catch (ce: CancellationException) {
            throw ce
        } catch (_: Throwable) {
            null
        }
        if (resolvedId == null) {
            val multiNow = multiMgrAtStart || synchronized(hubStorageLock) { hasMultiManagerSignalsLocked(hubGen) }
            if (routeUnsupported && !multiNow) {
                val legacyAccepted = if (defaultManagerDiscovery != null && discoverySeq > 0L) {
                    synchronized(hubStorageLock) {
                        currentGenLocked() == hubGen &&
                            activeLiveConnectionLocked() === connection &&
                            defaultManagerDiscovery.recordOrConfirmSameEpochLocked(hubGen, discoverySeq, null)
                    }
                } else {
                    synchronized(hubStorageLock) {
                        currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection
                    }
                }
                return if (legacyAccepted) GlobalAutoOwnerOutcome.LegacyUnsupported else GlobalAutoOwnerOutcome.Unresolved
            }
            return GlobalAutoOwnerOutcome.Unresolved
        }
        if (discoverySeq > 0L) {
            val accepted = synchronized(hubStorageLock) {
                currentGenLocked() == hubGen &&
                    activeLiveConnectionLocked() === connection &&
                    (defaultManagerDiscovery?.recordOrConfirmSameEpochLocked(hubGen, discoverySeq, resolvedId) ?: true)
            }
            if (!accepted) return GlobalAutoOwnerOutcome.Unresolved
        }
        return GlobalAutoOwnerOutcome.Resolved(resolvedId)
    }

    // ---- Hub-wide Auto-Upgrade Toggle (split read/write lanes) ----

    fun refreshGlobalAutoUpgrades(
        expectedHubGen: Long? = null,
        allowConcreteRetryOnUnresolved: Boolean = true,
    ) {
        val hubGen: Long
        val readSeq: Long
        val writeSeqSnap: Long
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val api: ExtensionManagement?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (state.value.extensions.togglingGlobalAutoUpgrades || globalAutoWriteJob?.isActive == true) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemo) null else activeApiLocked(hubGen)
            globalAutoReadJob?.cancel()
            readSeq = ++globalAutoReadSeq
            writeSeqSnap = globalAutoWriteSeq
            reloadGlobalAutoOnOwnershipObservedHubGen = null
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (
                    currentGenLocked() != hubGen ||
                    globalAutoReadSeq != readSeq ||
                    globalAutoWriteSeq != writeSeqSnap ||
                    state.value.extensions.togglingGlobalAutoUpgrades
                ) {
                    return
                }
                state.update {
                    it.copy(
                        extensions = it.extensions.copy(
                            globalAutoUpgradesSupported = true,
                            globalAutoUpgradesLoaded = true,
                            globalAutoUpgrades = demoGlobalAutoUpgrades,
                        ),
                    )
                }
            }
            return
        }

        if (api == null) return

        val job = scope.launchTracked(ioDispatcherForTest) {
            val cachedOwner = synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || globalAutoReadSeq != readSeq) {
                    return@launchTracked
                }
                resolveConcreteDefaultOwnerLocked(hubGen, isDemo = false)
            }
            val (pinnedOwner, legacyAllowed) = if (cachedOwner != null) {
                cachedOwner to false
            } else {
                when (val outcome = discoverGlobalAutoOwnerOutcome(hubGen, connection)) {
                    is GlobalAutoOwnerOutcome.Resolved -> outcome.owner to false
                    GlobalAutoOwnerOutcome.LegacyUnsupported -> null to true
                    GlobalAutoOwnerOutcome.Unresolved -> {
                        var retryUnderConcreteOwner = false
                        synchronized(hubStorageLock) {
                            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && globalAutoReadSeq == readSeq) {
                                globalAutoReadJob = null
                                if (allowConcreteRetryOnUnresolved && resolveConcreteDefaultOwnerLocked(hubGen, isDemo = false) != null) {
                                    // R52-P2-5: Another coordinator established a concrete manager while our discovery
                                    // was in flight; immediately retry once under the now-known concrete owner!
                                    retryUnderConcreteOwner = true
                                } else if (defaultManagerDiscovery?.isOwnershipInvalidatedLocked(hubGen) == true) {
                                    reloadGlobalAutoOnOwnershipObservedHubGen = hubGen
                                }
                                state.update {
                                    it.copy(
                                        extensions = it.extensions.copy(
                                            globalAutoUpgradesLoaded = false,
                                            globalAutoUpgrades = null,
                                            globalAutoUpgradesOwner = null,
                                            globalAutoUpgradesLegacyAllowed = false,
                                        ),
                                    )
                                }
                            }
                        }
                        if (retryUnderConcreteOwner) {
                            refreshGlobalAutoUpgrades(expectedHubGen = hubGen, allowConcreteRetryOnUnresolved = false)
                        }
                        return@launchTracked
                    }
                }
            }
            if (legacyAllowed) {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || globalAutoReadSeq != readSeq) {
                        return@launchTracked
                    }
                    globalAutoReadRequireLegacy = true
                }
            }
            // R43-P2-9: Use a status-aware direct request when backed by OkHttpHubConnection (so 404 `no_manager`
            // is distinguished from route-unsupported 404, which HttpExtensionManagement.autoUpgrades() flattens to
            // null!), AND revalidate ownership on an ambiguous pinned `null` from a custom/test adapter!
            val result: Result<Boolean?> = if (apiProvider == null && connection != null) {
                runCatching {
                    withContext(requestManagerContext(pinnedOwner)) {
                        connection.request("/api/v1/extensions/-/upgrades", method = "GET").use { response ->
                            val body = response.body?.string().orEmpty()
                            val parsed = (JsonCodec.parseToJsonElement(body) as? JsonObject)?.get("auto") as? JsonPrimitive
                            parsed?.booleanOrNull ?: throw HubFailure(HubError.Protocol)
                        }
                    }
                }
            } else {
                runCatching {
                    withContext(requestManagerContext(pinnedOwner)) {
                        api.autoUpgrades()
                    }
                }
            }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            // R43-P2-9: When a pinned non-legacy adapter returns `null`, confirm whether `pinnedOwner` still exists
            // before treating it as route-unsupported (it may have been a flattened `404 no_manager`!).
            val ambiguousPinnedNull = result.isSuccess && result.getOrNull() == null && pinnedOwner != null
            val pinnedOwnerStillConfirmed = if (ambiguousPinnedNull) {
                when (val recheck = discoverGlobalAutoOwnerOutcome(hubGen, connection)) {
                    is GlobalAutoOwnerOutcome.Resolved -> recheck.owner == pinnedOwner
                    else -> false
                }
            } else {
                true
            }
            var refetchUnderConcreteOwner = false
            synchronized(hubStorageLock) {
                if (
                    currentGenLocked() != hubGen ||
                    activeLiveConnectionLocked() !== connection ||
                    globalAutoReadSeq != readSeq ||
                    globalAutoWriteSeq != writeSeqSnap ||
                    state.value.extensions.togglingGlobalAutoUpgrades
                ) {
                    return@launchTracked
                }
                globalAutoReadJob = null
                globalAutoReadRequireLegacy = false
                val liveDefaultOwner = resolveConcreteDefaultOwnerLocked(hubGen, isDemo = false)
                val legacySuperseded = legacyAllowed && (liveDefaultOwner != null || hasMultiManagerSignalsLocked(hubGen))
                val concreteDefaultDrifted = pinnedOwner != null && liveDefaultOwner != null && liveDefaultOwner != pinnedOwner
                if (result.isSuccess && result.getOrNull() == null && !pinnedOwnerStillConfirmed) {
                    state.update {
                        it.copy(
                            extensions = it.extensions.copy(
                                globalAutoUpgradesLoaded = false,
                                globalAutoUpgrades = null,
                                globalAutoUpgradesOwner = null,
                                globalAutoUpgradesLegacyAllowed = false,
                            ),
                        )
                    }
                } else if (legacySuperseded || concreteDefaultDrifted) {
                    // R45-P2-3 / R46-P2-7 / R47-P2-5: Handle concrete-owner drift on BOTH successful AND failed reads
                    // so a failed mgr-a read never leaves mgr-a cached after shared discovery established mgr-b!
                    refetchUnderConcreteOwner = true
                    state.update { current ->
                        current.copy(
                            extensions = current.extensions.copy(
                                globalAutoUpgradesLoaded = false,
                                globalAutoUpgrades = null,
                                globalAutoUpgradesOwner = null,
                                globalAutoUpgradesOwnerEpoch = current.extensions.globalAutoUpgradesOwnerEpoch + 1L,
                                globalAutoUpgradesLegacyAllowed = false,
                            ),
                        )
                    }
                } else {
                    result.onSuccess { auto ->
                        state.update {
                            val prevExt = it.extensions
                            // R44-P1-4: Increment owner epoch whenever an ordinary refresh changes (owner, legacyAllowed)
                            // so stale callbacks from an earlier legacy/manager view cannot silently rebind!
                            val ownerChanged = prevExt.globalAutoUpgradesOwner != pinnedOwner ||
                                prevExt.globalAutoUpgradesLegacyAllowed != legacyAllowed
                            it.copy(
                                extensions = prevExt.copy(
                                    globalAutoUpgradesSupported = auto != null,
                                    globalAutoUpgradesLoaded = true,
                                    globalAutoUpgrades = auto,
                                    globalAutoUpgradesOwner = pinnedOwner,
                                    globalAutoUpgradesOwnerEpoch = if (ownerChanged) prevExt.globalAutoUpgradesOwnerEpoch + 1L else prevExt.globalAutoUpgradesOwnerEpoch,
                                    globalAutoUpgradesLegacyAllowed = legacyAllowed,
                                ),
                            )
                        }
                    }.onFailure { failure ->
                        if (isRouteUnsupported(failure)) {
                            state.update {
                                it.copy(
                                    extensions = it.extensions.copy(
                                        globalAutoUpgradesSupported = false,
                                        globalAutoUpgradesLoaded = true,
                                        globalAutoUpgrades = null,
                                        globalAutoUpgradesOwner = null,
                                        globalAutoUpgradesLegacyAllowed = false,
                                    ),
                                )
                            }
                        } else if ((failure as? HubFailure)?.let { it.status == 404 && it.code.equals("no_manager", ignoreCase = true) } == true) {
                            state.update {
                                it.copy(
                                    extensions = it.extensions.copy(
                                        globalAutoUpgradesLoaded = false,
                                        globalAutoUpgrades = null,
                                        globalAutoUpgradesOwner = null,
                                        globalAutoUpgradesLegacyAllowed = false,
                                    ),
                                )
                            }
                        }
                    }
                }
            }
            if (refetchUnderConcreteOwner) {
                refreshGlobalAutoUpgrades(expectedHubGen = hubGen)
            }
        }
        synchronized(hubStorageLock) {
            if (
                currentGenLocked() == hubGen &&
                activeLiveConnectionLocked() === connection &&
                globalAutoReadSeq == readSeq &&
                globalAutoWriteSeq == writeSeqSnap &&
                !state.value.extensions.togglingGlobalAutoUpgrades
            ) {
                if (job.isActive) globalAutoReadJob = job
            } else {
                job.cancel()
            }
        }
    }

    fun setGlobalAutoUpgrades(
        auto: Boolean,
        expectedHubGen: Long? = null,
        expectedOwner: String? = null,
        expectedOwnerEpoch: Long? = null,
    ) {
        val hubGen: Long
        val seq: Long
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val api: ExtensionManagement?
        val pinnedOwner: String?
        val requireLegacyAtDispatch: Boolean
        var shouldReloadStaleOwner = false
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (state.value.extensions.togglingGlobalAutoUpgrades || globalAutoWriteJob?.isActive == true) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemo) null else activeApiLocked(hubGen)
            val ext = state.value.extensions
            val normExpected = SpatialAssistantGovernanceModel.normalizeManager(expectedOwner)
            val cachedOwner = SpatialAssistantGovernanceModel.normalizeManager(ext.globalAutoUpgradesOwner)
            val currentDefault = resolveConcreteDefaultOwnerLocked(hubGen, isDemo = isDemo)
            // R43-P1-2: A legacy-originated preference toggle MUST remain legacy at dispatch and never silently
            // rebind to a newly discovered concrete default manager!
            val legacyOriginated = !isDemo && normExpected == null && cachedOwner == null && ext.globalAutoUpgradesLegacyAllowed
            val staleEpoch = !isDemo && expectedOwnerEpoch != null && expectedOwnerEpoch != ext.globalAutoUpgradesOwnerEpoch
            val ownerMismatch = !isDemo && (
                (legacyOriginated && (currentDefault != null || hasMultiManagerSignalsLocked(hubGen))) ||
                    (normExpected != null && ((cachedOwner != null && cachedOwner != normExpected) || (currentDefault != null && currentDefault != normExpected) || (cachedOwner == null && currentDefault == null))) ||
                    (cachedOwner != null && currentDefault != null && cachedOwner != currentDefault) ||
                    (normExpected == null && cachedOwner == null && !ext.globalAutoUpgradesLegacyAllowed && (expectedOwnerEpoch != null || hasMultiManagerSignalsLocked(hubGen)))
                )
            if (staleEpoch || ownerMismatch) {
                shouldReloadStaleOwner = true
                globalAutoReadJob?.cancel(); globalAutoReadJob = null; globalAutoReadSeq++
                globalAutoWriteJob?.cancel(); globalAutoWriteJob = null; globalAutoWriteSeq++
                state.update { current ->
                    current.copy(
                        extensions = current.extensions.copy(
                            globalAutoUpgradesLoaded = false,
                            globalAutoUpgrades = null,
                            globalAutoUpgradesOwner = null,
                            globalAutoUpgradesOwnerEpoch = current.extensions.globalAutoUpgradesOwnerEpoch + 1L,
                            globalAutoUpgradesLegacyAllowed = false,
                            feedback = SpatialExtensionFeedback(
                                noticeKind = null,
                                isError = true,
                            ),
                        ),
                    )
                }
                pinnedOwner = null
                requireLegacyAtDispatch = false
                seq = 0L
            } else {
                pinnedOwner = if (isDemo || legacyOriginated) null else (normExpected ?: cachedOwner ?: currentDefault)
                requireLegacyAtDispatch = legacyOriginated
                globalAutoReadJob?.cancel(); globalAutoReadJob = null; globalAutoReadSeq++
                globalAutoWriteJob?.cancel()
                seq = ++globalAutoWriteSeq
                globalAutoWriteRequireLegacy = requireLegacyAtDispatch
                state.update {
                    it.copy(
                        extensions = it.extensions.copy(
                            togglingGlobalAutoUpgrades = true,
                            feedback = null,
                        ),
                    )
                }
            }
        }
        if (shouldReloadStaleOwner) {
            refreshGlobalAutoUpgrades(expectedHubGen = expectedHubGen)
            return
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || globalAutoWriteSeq != seq) return
                demoGlobalAutoUpgrades = auto
                state.update {
                    it.copy(
                        extensions = it.extensions.copy(
                            globalAutoUpgradesSupported = true,
                            globalAutoUpgradesLoaded = true,
                            globalAutoUpgrades = auto,
                            togglingGlobalAutoUpgrades = false,
                            feedback = SpatialExtensionFeedback(noticeKind = SpatialExtensionNoticeKind.GlobalAutoUpgradeSaved),
                        ),
                    )
                }
            }
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && globalAutoWriteSeq == seq) {
                    globalAutoWriteRequireLegacy = false
                    state.update { it.copy(extensions = it.extensions.copy(togglingGlobalAutoUpgrades = false)) }
                }
            }
            return
        }

        val job = scope.launchTracked(ioDispatcherForTest) {
            try {
                // R42-P1-2 / R43-P1-2 / R44-P1-2: Pin PUT /api/v1/extensions/-/upgrades strictly to the manager owning
                // the displayed preference, reject legacy-originated writes if concrete manager discovery succeeds, and
                // atomically enqueue live legacy OkHttp writes inside `hubStorageLock`!
                var reloadOnConcreteOwner = false
                val effectiveOwner = if (pinnedOwner != null) {
                    pinnedOwner
                } else {
                    when (val outcome = discoverGlobalAutoOwnerOutcome(hubGen, connection)) {
                        is GlobalAutoOwnerOutcome.Resolved -> {
                            if (requireLegacyAtDispatch) {
                                synchronized(hubStorageLock) {
                                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && globalAutoWriteSeq == seq) {
                                        globalAutoWriteJob = null
                                        globalAutoWriteRequireLegacy = false
                                        reloadOnConcreteOwner = true
                                        state.update { current ->
                                            current.copy(
                                                extensions = current.extensions.copy(
                                                    globalAutoUpgradesLoaded = false,
                                                    globalAutoUpgrades = null,
                                                    globalAutoUpgradesOwner = null,
                                                    globalAutoUpgradesOwnerEpoch = current.extensions.globalAutoUpgradesOwnerEpoch + 1L,
                                                    globalAutoUpgradesLegacyAllowed = false,
                                                    togglingGlobalAutoUpgrades = false,
                                                    feedback = SpatialExtensionFeedback(noticeKind = null, isError = true),
                                                ),
                                            )
                                        }
                                    }
                                }
                                if (reloadOnConcreteOwner) {
                                    refreshGlobalAutoUpgrades(expectedHubGen = hubGen)
                                }
                                return@launchTracked
                            }
                            outcome.owner
                        }
                        GlobalAutoOwnerOutcome.LegacyUnsupported -> null
                        GlobalAutoOwnerOutcome.Unresolved -> {
                            synchronized(hubStorageLock) {
                                if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && globalAutoWriteSeq == seq) {
                                    globalAutoWriteJob = null
                                    globalAutoWriteRequireLegacy = false
                                    state.update { current ->
                                        current.copy(
                                            extensions = current.extensions.copy(
                                                togglingGlobalAutoUpgrades = false,
                                                feedback = SpatialExtensionFeedback(noticeKind = null, isError = true),
                                            ),
                                        )
                                    }
                                }
                            }
                            return@launchTracked
                        }
                    }
                }
                val beforeLegacyEnqueueLocked: () -> Boolean = {
                    val stillValid = currentGenLocked() == hubGen &&
                        activeLiveConnectionLocked() === connection &&
                        globalAutoWriteSeq == seq
                    if (!stillValid) {
                        false
                    } else if (requireLegacyAtDispatch && (resolveConcreteDefaultOwnerLocked(hubGen, isDemo = false) != null || hasMultiManagerSignalsLocked(hubGen) || defaultManagerDiscovery?.isOwnershipInvalidatedLocked(hubGen) == true)) {
                        globalAutoWriteJob = null
                        globalAutoWriteRequireLegacy = false
                        val hasConcreteSignal = resolveConcreteDefaultOwnerLocked(hubGen, isDemo = false) != null || hasMultiManagerSignalsLocked(hubGen)
                        reloadOnConcreteOwner = hasConcreteSignal
                        if (!hasConcreteSignal) {
                            // R51-P2-2: Arm automatic reload as soon as shared discovery re-establishes ownership!
                            reloadGlobalAutoOnOwnershipObservedHubGen = hubGen
                        }
                        state.update { current ->
                            current.copy(
                                extensions = current.extensions.copy(
                                    globalAutoUpgradesLoaded = false,
                                    globalAutoUpgrades = null,
                                    globalAutoUpgradesOwner = null,
                                    globalAutoUpgradesOwnerEpoch = current.extensions.globalAutoUpgradesOwnerEpoch + 1L,
                                    globalAutoUpgradesLegacyAllowed = false,
                                    togglingGlobalAutoUpgrades = false,
                                    feedback = SpatialExtensionFeedback(noticeKind = null, isError = true),
                                ),
                            )
                        }
                        false
                    } else {
                        true
                    }
                }
                val result = runCatching {
                    if (requireLegacyAtDispatch && apiProvider == null && connection != null) {
                        putAutoUpgradesAtomicLegacy(
                            hubGen = hubGen,
                            connection = connection,
                            auto = auto,
                            beforeEnqueueLocked = beforeLegacyEnqueueLocked,
                        )
                    } else {
                        if (requireLegacyAtDispatch) {
                            onBeforeLegacyGlobalAutoEnqueueForTest?.invoke()
                            val allowed = synchronized(hubStorageLock) { beforeLegacyEnqueueLocked() }
                            if (!allowed) throw LegacyGlobalAutoDispatchAbortedException()
                            currentCoroutineContext().ensureActive()
                        }
                        withContext(requestManagerContext(effectiveOwner)) {
                            api.setAutoUpgrades(auto)
                        }
                    }
                }
                val err = result.exceptionOrNull()
                if (err is CancellationException) throw err
                if (err is LegacyGlobalAutoDispatchAbortedException) {
                    if (reloadOnConcreteOwner) {
                        refreshGlobalAutoUpgrades(expectedHubGen = hubGen)
                    }
                    return@launchTracked
                }
                var refetchAfterWriteDrift = false
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || globalAutoWriteSeq != seq) {
                        return@launchTracked
                    }
                    globalAutoWriteJob = null
                    globalAutoWriteRequireLegacy = false
                    val liveDefaultOwner = resolveConcreteDefaultOwnerLocked(hubGen, isDemo = false)
                    val writeDrifted = (effectiveOwner == null && (liveDefaultOwner != null || hasMultiManagerSignalsLocked(hubGen))) ||
                        (effectiveOwner != null && liveDefaultOwner != null && liveDefaultOwner != effectiveOwner)
                    if (writeDrifted) {
                        // R47-P2-5: Never republish mgr-a's completed/failed preference PUT after shared discovery
                        // already established newer concrete default mgr-b; clear cache and refetch under mgr-b!
                        refetchAfterWriteDrift = true
                        state.update { current ->
                            current.copy(
                                extensions = current.extensions.copy(
                                    globalAutoUpgradesLoaded = false,
                                    globalAutoUpgrades = null,
                                    globalAutoUpgradesOwner = null,
                                    globalAutoUpgradesOwnerEpoch = current.extensions.globalAutoUpgradesOwnerEpoch + 1L,
                                    globalAutoUpgradesLegacyAllowed = false,
                                    togglingGlobalAutoUpgrades = false,
                                    feedback = null,
                                ),
                            )
                        }
                    } else {
                        result.onSuccess { confirmed ->
                            state.update {
                                val prevExt = it.extensions
                                val nextLegacy = effectiveOwner == null
                                val ownerChanged = prevExt.globalAutoUpgradesOwner != effectiveOwner ||
                                    prevExt.globalAutoUpgradesLegacyAllowed != nextLegacy
                                it.copy(
                                    extensions = prevExt.copy(
                                        globalAutoUpgradesSupported = true,
                                        globalAutoUpgradesLoaded = true,
                                        globalAutoUpgrades = confirmed,
                                        globalAutoUpgradesOwner = effectiveOwner,
                                        globalAutoUpgradesOwnerEpoch = if (ownerChanged) prevExt.globalAutoUpgradesOwnerEpoch + 1L else prevExt.globalAutoUpgradesOwnerEpoch,
                                        globalAutoUpgradesLegacyAllowed = nextLegacy,
                                        togglingGlobalAutoUpgrades = false,
                                        feedback = SpatialExtensionFeedback(noticeKind = SpatialExtensionNoticeKind.GlobalAutoUpgradeSaved),
                                    ),
                                )
                            }
                        }.onFailure { failure ->
                            val unsupported = isRouteUnsupported(failure)
                            state.update { current ->
                                current.copy(
                                    extensions = current.extensions.copy(
                                        globalAutoUpgradesSupported = current.extensions.globalAutoUpgradesSupported && !unsupported,
                                        globalAutoUpgrades = if (unsupported) null else current.extensions.globalAutoUpgrades,
                                        togglingGlobalAutoUpgrades = false,
                                        feedback = SpatialExtensionFeedback(
                                            noticeKind = if (unsupported) SpatialExtensionNoticeKind.Unsupported else null,
                                            detail = if (unsupported) null else SpatialExtensionsModel.redactError(failure, current.selectedLanguageTag),
                                            isError = true,
                                        ),
                                    ),
                                )
                            }
                        }
                    }
                }
                if (refetchAfterWriteDrift) {
                    refreshGlobalAutoUpgrades(expectedHubGen = hubGen)
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && globalAutoWriteSeq == seq) {
                        globalAutoWriteJob = null
                        globalAutoWriteRequireLegacy = false
                        if (state.value.extensions.togglingGlobalAutoUpgrades) {
                            state.update { it.copy(extensions = it.extensions.copy(togglingGlobalAutoUpgrades = false)) }
                        }
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && globalAutoWriteSeq == seq) {
                if (job.isActive) globalAutoWriteJob = job
            } else {
                job.cancel()
            }
        }
    }

    @OptIn(ExperimentalCoroutinesApi::class)
    private suspend fun putAutoUpgradesAtomicLegacy(
        hubGen: Long,
        connection: OkHttpHubConnection,
        auto: Boolean,
        beforeEnqueueLocked: () -> Boolean,
    ): Boolean {
        val (baseUrl, token) = synchronized(hubStorageLock) {
            if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection) {
                throw CancellationException("Hub connection superseded")
            }
            (connection.route.value?.endpoint?.url ?: activeHubUrlLocked()) to activeTokenLocked()?.takeIf(String::isNotBlank)
        }
        val root = baseUrl?.trimEnd('/')?.toHttpUrlOrNull() ?: throw HubFailure(HubError.NoNetwork)
        val bearer = token ?: throw HubFailure(HubError.NoNetwork)
        val url = root.newBuilder()
            .addPathSegment("api")
            .addPathSegment("v1")
            .addPathSegment("extensions")
            .addPathSegment("-")
            .addPathSegment("upgrades")
            .build()
        val payload = buildJsonObject { put("auto", auto) }
        val req = Request.Builder()
            .url(url)
            .header("Authorization", "Bearer $bearer")
            .header("Accept", "application/json")
            .put(payload.toString().toRequestBody("application/json; charset=utf-8".toMediaType()))
            .build()
        val call = connection.http.client.newCall(req)
        val responseDeferred = CompletableDeferred<Response>()
        val callback = object : Callback {
            override fun onFailure(call: Call, e: IOException) {
                responseDeferred.completeExceptionally(HubFailure.from(e))
            }

            override fun onResponse(call: Call, response: Response) {
                if (!responseDeferred.complete(response)) {
                    response.close()
                }
            }
        }
        val outcome = synchronized(hubStorageLock) {
            when {
                currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection -> -1
                !beforeEnqueueLocked() -> 0
                else -> {
                    call.enqueue(callback)
                    1
                }
            }
        }
        if (outcome < 0) throw CancellationException("Hub connection superseded")
        if (outcome == 0) throw LegacyGlobalAutoDispatchAbortedException()
        val response = try {
            responseDeferred.await()
        } catch (ce: CancellationException) {
            call.cancel()
            responseDeferred.cancel()
            if (responseDeferred.isCompleted &&
                !responseDeferred.isCancelled &&
                responseDeferred.getCompletionExceptionOrNull() == null
            ) {
                try {
                    responseDeferred.getCompleted().close()
                } catch (_: Throwable) {
                    // Best-effort close on cancellation race.
                }
            }
            throw ce
        }
        return response.use { res ->
            val currentOk = synchronized(hubStorageLock) {
                currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection
            }
            if (!currentOk) throw CancellationException("Hub connection superseded")
            if (!res.isSuccessful) {
                throw HubFailure.from(res)
            }
            val body = res.body?.string().orEmpty()
            val parsed = (JsonCodec.parseToJsonElement(body) as? JsonObject)?.get("auto") as? JsonPrimitive
            parsed?.booleanOrNull ?: throw HubFailure(HubError.Protocol)
        }
    }

    private fun validateDetailPathSegments(pathSegments: List<String>) {
        // Every detail mutation targets `api/v1/extensions/{id}/-/<subroute...>`.
        val extId = pathSegments.getOrNull(3).orEmpty()
        require(extId.matches(ExtensionIdRegex)) { "Invalid extension id" }
        when (pathSegments.getOrNull(5)) {
            "contributions" -> {
                val point = pathSegments.getOrNull(6).orEmpty()
                val contribId = pathSegments.getOrNull(7).orEmpty()
                require(point.matches(ContributionPointRegex)) { "Invalid contribution point" }
                require(contribId.matches(ExtensionIdRegex)) { "Invalid id" }
            }
            "secrets" -> {
                val secretName = pathSegments.getOrNull(6).orEmpty()
                require(secretName.matches(SecretNameRegex)) { "Invalid secret name" }
            }
            "handoff-rules" -> {
                val ruleId = pathSegments.getOrNull(6).orEmpty()
                require(ruleId.matches(ExtensionIdRegex)) { "Invalid id" }
            }
        }
    }

    /**
     * R54-P1-1 / R55-P1-1 / R55-P2-6 / R55-P2-7 / R55-P2-8: Validates all path components identically to
     * `HttpExtensionManagement`, binds live detail writes to the ready `(expectedRoute, expectedSocketGen)` via
     * `OkHttpHubConnection.request(..., expectedRoute = route)` (preserving `OkHttpHubConnection.lock` route identity
     * checks and `recordRequestFailure` for 401/Incompatible!), cancels immediately on socket drop/hello change, and
     * surfaces recoverable failure feedback whenever an abort leaves the originating selection open!
     */
    private suspend fun invokeDetailMutation(
        hubGen: Long,
        connection: OkHttpHubConnection?,
        expectedRoute: persona.core.hub.HubRoute?,
        expectedSocketGen: Long?,
        cleanId: String,
        targetOwner: String?,
        method: String,
        pathSegments: List<String>,
        queryParams: List<Pair<String, String>> = listOf("entry_lists" to "1", "object_lists" to "1"),
        body: JsonObject? = null,
        beforeEnqueueLocked: () -> DetailDispatchGate,
        fallbackApiCall: suspend () -> ExtensionDetail,
    ): ExtensionDetail {
        validateDetailPathSegments(pathSegments)
        if (apiProvider == null && connection != null) {
            return executeAtomicDetailMutation(
                hubGen = hubGen,
                connection = connection,
                expectedRoute = expectedRoute,
                expectedSocketGen = expectedSocketGen,
                cleanId = cleanId,
                targetOwner = targetOwner,
                method = method,
                pathSegments = pathSegments,
                queryParams = queryParams,
                body = body,
                beforeEnqueueLocked = beforeEnqueueLocked,
            )
        }
        return coroutineScope {
            val requestParent = SupervisorJob(coroutineContext.job)
            var deferred: Deferred<ExtensionDetail>? = null
            try {
                onBeforeDetailMutationEnqueueForTest?.invoke()
                val gate = synchronized(hubStorageLock) {
                    val g = beforeEnqueueLocked()
                    if (g == DetailDispatchGate.Allow) {
                        deferred = async(
                            context = requestParent + requestManagerContext(targetOwner),
                            start = CoroutineStart.UNDISPATCHED,
                        ) {
                            currentCoroutineContext().ensureActive()
                            fallbackApiCall()
                        }
                    }
                    g
                }
                when (gate) {
                    DetailDispatchGate.SilentAbort -> throw DetailMutationDispatchAbortedException()
                    DetailDispatchGate.RecoverableFailure -> throw HubFailure(HubError.NoNetwork)
                    DetailDispatchGate.Allow -> Unit
                }
                (deferred ?: throw DetailMutationDispatchAbortedException()).await()
            } finally {
                requestParent.cancel()
            }
        }
    }

    private suspend fun executeAtomicDetailMutation(
        hubGen: Long,
        connection: OkHttpHubConnection,
        expectedRoute: persona.core.hub.HubRoute?,
        expectedSocketGen: Long?,
        cleanId: String,
        targetOwner: String?,
        method: String,
        pathSegments: List<String>,
        queryParams: List<Pair<String, String>>,
        body: JsonObject?,
        beforeEnqueueLocked: () -> DetailDispatchGate,
    ): ExtensionDetail {
        val route = expectedRoute
        val socketGen = expectedSocketGen
        if (route == null || socketGen == null) {
            onBeforeDetailMutationEnqueueForTest?.invoke()
            val gate = synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection) {
                    throw CancellationException("Hub connection superseded")
                }
                val g = beforeEnqueueLocked()
                if (g == DetailDispatchGate.Allow) {
                    if (targetOwner != null && state.value.extensions.selectedExtensionId == cleanId) {
                        reconnectCanceledDetailRefresh = cleanId to targetOwner
                    }
                    queueReloadIfSelectedLocked(hubGen, cleanId, targetOwner)
                }
                g
            }
            if (gate == DetailDispatchGate.SilentAbort) throw DetailMutationDispatchAbortedException()
            throw HubFailure(HubError.NoNetwork)
        }
        val encodedUrl = HttpUrl.Builder()
            .scheme("https")
            .host("example.com")
            .apply {
                pathSegments.forEach(::addPathSegment)
                queryParams.forEach { (k, v) -> addQueryParameter(k, v) }
            }
            .build()
        val fullPath = encodedUrl.encodedPath + (encodedUrl.encodedQuery?.let { "?$it" } ?: "")
        val reqBody = body?.toString()?.toRequestBody("application/json; charset=utf-8".toMediaType())
        return coroutineScope {
            // R55-P1-1 / R56-P1-1: Allocate a cancellable `SupervisorJob` (`requestParent`) BEFORE starting the
            // UNDISPATCHED socket/route watcher so watcher retirement can NEVER race a null request job, AND start
            // `connection.request(..., expectedRoute = route)` UNDISPATCHED inside the final `hubStorageLock` critical
            // section so gate checks, retirement checks, and OkHttp `call.enqueue` execute atomically while preserving
            // Core's mesh `owner.token`, subpath `base.hubUrl`, `expectedRoute`, and 401/Incompatible handling!
            val requestParent = SupervisorJob(coroutineContext.job)
            val retiredBySocket = AtomicBoolean(false)
            val watchRoute = launch(Dispatchers.Unconfined, start = CoroutineStart.UNDISPATCHED) {
                connection.route.first { it !== route }
                retiredBySocket.set(true)
                requestParent.cancel(CancellationException("Originating socket retired"))
            }
            val watchHello = launch(Dispatchers.Unconfined, start = CoroutineStart.UNDISPATCHED) {
                connection.currentHello.first { it?.generation != socketGen }
                retiredBySocket.set(true)
                requestParent.cancel(CancellationException("Originating socket retired"))
            }
            val watchState = launch(Dispatchers.Unconfined, start = CoroutineStart.UNDISPATCHED) {
                connection.state.first { it != persona.core.contracts.api.ConnectionState.Online }
                retiredBySocket.set(true)
                requestParent.cancel(CancellationException("Originating socket retired"))
            }
            var deferred: Deferred<Response>? = null
            try {
                onBeforeDetailMutationEnqueueForTest?.invoke()
                val outcome = synchronized(hubStorageLock) {
                    when {
                        currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection -> -1
                        else -> when (beforeEnqueueLocked()) {
                            DetailDispatchGate.SilentAbort -> 0
                            DetailDispatchGate.RecoverableFailure -> -2
                            DetailDispatchGate.Allow -> {
                                if (retiredBySocket.get() ||
                                    !requestParent.isActive ||
                                    connection.route.value !== route ||
                                    connection.currentHello.value?.generation != socketGen ||
                                    readySocketGen != socketGen ||
                                    connection.state.value != persona.core.contracts.api.ConnectionState.Online
                                ) {
                                    if (targetOwner != null && state.value.extensions.selectedExtensionId == cleanId) {
                                        reconnectCanceledDetailRefresh = cleanId to targetOwner
                                    }
                                    queueReloadIfSelectedLocked(hubGen, cleanId, targetOwner)
                                    -2
                                } else {
                                    deferred = async(
                                        context = requestParent + requestManagerContext(targetOwner),
                                        start = CoroutineStart.UNDISPATCHED,
                                    ) {
                                        currentCoroutineContext().ensureActive()
                                        if (retiredBySocket.get()) {
                                            throw CancellationException("Originating socket retired")
                                        }
                                        try {
                                            connection.request(
                                                path = fullPath,
                                                method = method,
                                                body = reqBody,
                                                expectedRoute = route,
                                            )
                                        } catch (failure: HubFailure) {
                                            throw classifyDetailMutationFailure(failure) ?: failure
                                        }
                                    }
                                    1
                                }
                            }
                        }
                    }
                }
                when (outcome) {
                    -1 -> throw CancellationException("Hub connection superseded")
                    0 -> throw DetailMutationDispatchAbortedException()
                    -2 -> throw HubFailure(HubError.NoNetwork)
                }
                val activeDeferred = deferred ?: throw HubFailure(HubError.NoNetwork)
                val response = try {
                    activeDeferred.await()
                } catch (ce: CancellationException) {
                    if (retiredBySocket.get() && currentCoroutineContext().isActive) {
                        synchronized(hubStorageLock) {
                            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection) {
                                if (targetOwner != null && state.value.extensions.selectedExtensionId == cleanId) {
                                    reconnectCanceledDetailRefresh = cleanId to targetOwner
                                }
                                queueReloadIfSelectedLocked(hubGen, cleanId, targetOwner)
                            }
                        }
                        throw HubFailure(HubError.NoNetwork)
                    }
                    throw ce
                }
                response.use { res ->
                    val currentOk = synchronized(hubStorageLock) {
                        currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection
                    }
                    if (!currentOk) throw CancellationException("Hub connection superseded")
                    val rawBody = res.body?.string().orEmpty()
                    try {
                        ExtensionDetail.decode(JsonCodec.parseToJsonElement(rawBody))
                    } catch (error: Exception) {
                        throw HubFailure(HubError.Protocol, cause = error)
                    }
                }
            } finally {
                watchRoute.cancel()
                watchHello.cancel()
                watchState.cancel()
                requestParent.cancel()
            }
        }
    }

    private fun classifyDetailMutationFailure(failure: HubFailure): Exception? = when {
        failure.status == 400 && failure.code == "invalid_config" ->
            ExtensionConfigRejected(failure.field.orEmpty(), failure.detail?.takeIf { it.isNotBlank() } ?: failure.message)
        failure.status == 409 && (failure.code == "settings_moved" || failure.code == "configuration_conflict") -> {
            val current = runCatching {
                (JsonCodec.parseToJsonElement(failure.body.orEmpty()) as? JsonObject)?.get("current") as? JsonObject
            }.getOrNull()
            val revision = (current?.get("revision") as? JsonPrimitive)?.takeIf { it.isString }?.contentOrNull?.trim()?.takeIf { it.isNotEmpty() }
            val config = current?.get("config") as? JsonObject
            ExtensionSettingsMoved(failure.message, currentRevision = revision, currentConfig = config)
        }
        failure.status == 409 && failure.code == "has_dependents" -> {
            val list = runCatching {
                (JsonCodec.parseToJsonElement(failure.body.orEmpty()) as? JsonObject)?.get("dependents") as? JsonArray
            }.getOrNull()
            ExtensionHasDependents(
                list?.let {
                    runCatching {
                        JsonCodec.decodeFromJsonElement(kotlinx.serialization.builtins.ListSerializer(ExtensionDependent.serializer()), it)
                    }.getOrNull()
                }.orEmpty(),
                failure.message,
            )
        }
        else -> null
    }

    // ---- Open / Reload / Close Detail ----

    private fun requestManagerContext(owner: String?): CoroutineContext =
        owner?.takeIf(String::isNotBlank)?.let(::RequestManager) ?: EmptyCoroutineContext

    private fun resolveExtensionManagerLocked(
        id: String,
        explicitManager: String? = null,
        allowParityFallback: Boolean = false,
    ): String? {
        SpatialAssistantGovernanceModel.normalizeManager(explicitManager)?.let { return it }
        val cur = state.value
        if (cur.extensions.selectedExtensionId == id) {
            SpatialAssistantGovernanceModel.normalizeManager(cur.extensions.selectedExtensionManager)?.let { return it }
            SpatialAssistantGovernanceModel.normalizeManager(cur.extensions.selectedDetail?.extension?.manager)?.let { return it }
        }
        if (!allowParityFallback) return null
        val matches = cur.hubParity.extensions.filter { it.id == id }
        val distinctOwners = matches.mapNotNull { SpatialAssistantGovernanceModel.normalizeManager(it.manager) }.distinct()
        return if (matches.size == 1 && distinctOwners.size == 1) distinctOwners.single() else null
    }

    fun openExtension(
        id: String,
        expectedHubGen: Long? = null,
        manager: String? = null,
        onlyIfSelectedMatch: Boolean = false,
        preserveFieldErrorsOnSameExt: Boolean = false,
        expectedSavedConfig: JsonObject? = null,
        expectedSavedImmediatePath: List<String>? = null,
        expectedSavedImmediateValue: JsonElement? = null,
        forceFollowServer: Boolean = false,
    ) {
        val cleanId = id.trim()
        if (cleanId.isEmpty()) return
        val hubGen: Long
        val seq: Long
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val api: ExtensionManagement?
        val targetOwner: String?
        val fetchStartUninstallEpoch: Long
        val fetchStartObsSeq: Long
        val startDraftEditSeq: Long
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            targetOwner = resolveExtensionManagerLocked(cleanId, manager, allowParityFallback = true)
            val curSelOwner = SpatialAssistantGovernanceModel.normalizeManager(
                state.value.extensions.selectedDetail?.extension?.manager ?: state.value.extensions.selectedExtensionManager,
            )
            val sameExt = state.value.extensions.selectedExtensionId == cleanId && curSelOwner == targetOwner
            if (onlyIfSelectedMatch && !sameExt) return
            if (sameExt && hasActiveExtensionMutationLocked()) {
                // R54-P2-5: Never drop a scheduled reconnect/recovery reload that raced with a newly started mutation
                // before acquiring `hubStorageLock` — hand it off to `pendingInterruptedReload` so a failed mutation
                // still recovers fresh detail in its `finally` block!
                if (onlyIfSelectedMatch && pendingInterruptedReload == null && pendingReloadAfterMutation == null) {
                    pendingInterruptedReload = PendingDetailReload(
                        hubGen = hubGen,
                        extensionId = cleanId,
                        manager = targetOwner,
                        preserveFieldErrors = preserveFieldErrorsOnSameExt,
                        expectedSavedConfig = expectedSavedConfig,
                        expectedSavedImmediatePath = expectedSavedImmediatePath,
                        expectedSavedImmediateValue = expectedSavedImmediateValue,
                    )
                }
                return
            }
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemo) null else activeApiLocked(hubGen)
            fetchStartUninstallEpoch = extensionUninstallEpochSeq
            fetchStartObsSeq = defaultManagerDiscovery?.nextLiveObservationSeqLocked(hubGen) ?: 0L
            startDraftEditSeq = draftEditSeq
            reconnectCanceledDetailRefresh = null
            if (!sameExt) {
                pendingReloadAfterMutation = null
                pendingInterruptedReload = null
                pendingAbsenceVerify = null
                pendingSavedConfigComparison = null
                cancelExtensionScopedJobsLocked()
            } else {
                detailJob?.cancel(); detailJob = null
                absenceVerifyJob?.cancel(); absenceVerifyJob = null; absenceVerifySeq++
            }
            seq = ++detailSeq
            state.update { current ->
                current.copy(
                    extensions = current.extensions.copy(
                        selectedExtensionId = cleanId,
                        selectedExtensionManager = targetOwner,
                        selectedDetail = if (sameExt) current.extensions.selectedDetail else null,
                        detailLoading = true,
                        detailError = null,
                        draftConfig = if (sameExt) current.extensions.draftConfig else JsonObject(emptyMap()),
                        acknowledgedSavedConfig = if (sameExt) current.extensions.acknowledgedSavedConfig else null,
                        numberInputs = if (sameExt) current.extensions.numberInputs else emptyMap(),
                        numberErrors = if (sameExt) current.extensions.numberErrors else emptyMap(),
                        fieldErrors = if (sameExt && preserveFieldErrorsOnSameExt) current.extensions.fieldErrors else emptyMap(),
                        configConflict = if (sameExt) current.extensions.configConflict else null,
                        pendingCascade = if (sameExt) current.extensions.pendingCascade else null,
                        mutatingExtension = if (sameExt) current.extensions.mutatingExtension else false,
                        savingConfig = if (sameExt) current.extensions.savingConfig else false,
                        mutatingContributionKeys = if (sameExt) current.extensions.mutatingContributionKeys else emptySet(),
                        mutatingSecretNames = if (sameExt) current.extensions.mutatingSecretNames else emptySet(),
                        removingHandoffIds = if (sameExt) current.extensions.removingHandoffIds else emptySet(),
                        feedback = if (sameExt) current.extensions.feedback else null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (
                    currentGenLocked() != hubGen ||
                    detailSeq != seq ||
                    state.value.extensions.selectedExtensionId != cleanId ||
                    hasActiveExtensionMutationLocked()
                ) {
                    return
                }
                val detail = demoDetailForLocked(cleanId)
                applyLoadedDetailLocked(
                    id = cleanId,
                    rawDetail = detail,
                    expectedManager = targetOwner,
                    forceFollowServer = forceFollowServer && draftEditSeq == startDraftEditSeq,
                )
            }
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && detailSeq == seq) {
                    state.update { it.copy(extensions = it.extensions.copy(detailLoading = false)) }
                }
            }
            return
        }

        val job = scope.launchTracked(Dispatchers.IO) {
            try {
                // R38-P2-1: Pin detail fetch to the selected installation's owner and preserve its manager stamp!
                val result = runCatching {
                    withContext(requestManagerContext(targetOwner)) {
                        api.extension(cleanId)
                    }
                }
                val err = result.exceptionOrNull()
                if (err is CancellationException) throw err
                var notFoundNotifyIds: List<String> = emptyList()
                synchronized(hubStorageLock) {
                    if (
                        currentGenLocked() != hubGen ||
                        activeLiveConnectionLocked() !== connection ||
                        detailSeq != seq ||
                        state.value.extensions.selectedExtensionId != cleanId ||
                        hasActiveExtensionMutationLocked()
                    ) {
                        return@launchTracked
                    }
                    detailJob = null
                    result.onSuccess { detail ->
                        val resolvedDetailOwner = SpatialAssistantGovernanceModel.normalizeManager(detail.extension.manager) ?: targetOwner
                        val canonicalId = detail.extension.id.trim().ifBlank { cleanId }
                        if (wasUninstalledSinceLocked(resolvedDetailOwner, canonicalId, fetchStartUninstallEpoch)) {
                            // R52-P2-1 / R53-P2-1: Pre-uninstall canonical rename GET resolved to an extension that
                            // has since been uninstalled — close synchronously under `hubStorageLock` so a newer
                            // selection can never race in after lock release!
                            closeExtensionLocked(hubGen)
                        } else if (resolvedDetailOwner == null && (resolveConcreteDefaultOwnerLocked(hubGen, isDemo = false) != null || hasMultiManagerSignalsLocked(hubGen))) {
                            // R45-P1-1: Never publish an ownerless legacy detail once a concrete manager is established!
                            invalidateOwnerlessDetailIfConcreteManagerLocked(hubGen)
                        } else {
                            // R59-P2-2 / R60-P2-3: Pass pre-request `fetchStartObsSeq` into `applyLoadedDetailLocked`
                            // so positive observation & pack declaration notifications happen atomically on publish!
                            applyLoadedDetailLocked(
                                id = cleanId,
                                rawDetail = detail,
                                expectedManager = targetOwner,
                                expectedSavedConfig = expectedSavedConfig,
                                expectedSavedImmediatePath = expectedSavedImmediatePath,
                                expectedSavedImmediateValue = expectedSavedImmediateValue,
                                forceFollowServer = forceFollowServer && draftEditSeq == startDraftEditSeq,
                                observedAtObsSeq = fetchStartObsSeq,
                            )
                        }
                    }.onFailure { failure ->
                        // R48-P2-6 / R49-P2-7 / R52-P2-6: When the hub explicitly returns 404/410 (and NOT `404 no_manager`) on
                        // detail reload, clear stale `selectedDetail`, `pendingCascade`, `configConflict`, and any
                        // matching uninstall confirmation, AND bump `marketOwnerEpoch` if ownerless so stale captured
                        // Upgrade/Uninstall callbacks can never discover and adopt manager B!
                        val extNotFound = (failure as? HubFailure)?.let { hf ->
                            (hf.status == 404 || hf.status == 410) &&
                                !(hf.status == 404 && hf.code.equals("no_manager", ignoreCase = true))
                        } == true
                        val wasOwnerlessDetail = extNotFound &&
                            targetOwner == null &&
                            SpatialAssistantGovernanceModel.normalizeManager(state.value.extensions.selectedDetail?.extension?.manager) == null
                        if (extNotFound) {
                            val canonicalId = state.value.extensions.selectedDetail?.extension?.id?.trim()?.takeIf(String::isNotEmpty)
                            notFoundNotifyIds = listOfNotNull(cleanId, canonicalId).distinct()
                            pendingAbsenceVerify = null
                            pendingSavedConfigComparison = null
                        }
                        val removedSet = notFoundNotifyIds.toSet()
                        state.update { current ->
                            if (current.extensions.selectedExtensionId != cleanId) return@update current
                            current.copy(
                                extensions = current.extensions.copy(
                                    selectedDetail = if (extNotFound) null else current.extensions.selectedDetail,
                                    acknowledgedSavedConfig = if (extNotFound) null else current.extensions.acknowledgedSavedConfig,
                                    detailLoading = false,
                                    detailError = SpatialExtensionsModel.redactError(failure, current.selectedLanguageTag),
                                    pendingCascade = if (extNotFound) null else current.extensions.pendingCascade,
                                    configConflict = if (extNotFound) null else current.extensions.configConflict,
                                    fieldErrors = if (extNotFound) emptyMap() else current.extensions.fieldErrors,
                                    numberErrors = if (extNotFound) emptyMap() else current.extensions.numberErrors,
                                    renamedAliases = if (extNotFound) {
                                        pruneAliasesLocked(current.extensions.renamedAliases, removedSet, targetOwner)
                                    } else {
                                        current.extensions.renamedAliases
                                    },
                                ),
                            )
                        }
                        if (wasOwnerlessDetail) {
                            onOwnerlessDetailInvalidatedLocked(hubGen)
                        }
                    }
                }
                notFoundNotifyIds.forEach { missingId ->
                    onExtensionNotFoundForOwner(hubGen, missingId, targetOwner)
                }
            } finally {
                var pendingVerify: PendingAbsenceVerify? = null
                synchronized(hubStorageLock) {
                    if (
                        currentGenLocked() == hubGen &&
                        activeLiveConnectionLocked() === connection &&
                        detailSeq == seq
                    ) {
                        detailJob = null
                        if (state.value.extensions.detailLoading && state.value.extensions.selectedExtensionId == cleanId) {
                            state.update { it.copy(extensions = it.extensions.copy(detailLoading = false)) }
                        }
                        val curExtId = state.value.extensions.selectedExtensionId
                        if (curExtId != null) {
                            val curOwner = SpatialAssistantGovernanceModel.normalizeManager(
                                state.value.extensions.selectedDetail?.extension?.manager
                                    ?: state.value.extensions.selectedExtensionManager,
                            )
                            val p = pendingAbsenceVerify
                            if (p != null && p.hubGen == hubGen && p.extensionId == cleanId && p.manager == targetOwner && curExtId != cleanId) {
                                pendingAbsenceVerify = PendingAbsenceVerify(hubGen, curExtId, curOwner)
                            }
                            pendingVerify = consumePendingAbsenceVerifyLocked(hubGen, curExtId, curOwner)
                                ?: consumePendingAbsenceVerifyLocked(hubGen, cleanId, targetOwner)
                        }
                    }
                }
                pendingVerify?.let { v -> launchAbsenceVerification(v.hubGen, v.extensionId, v.manager) }
            }
        }
        synchronized(hubStorageLock) {
            if (
                currentGenLocked() == hubGen &&
                activeLiveConnectionLocked() === connection &&
                detailSeq == seq &&
                state.value.extensions.selectedExtensionId == cleanId &&
                !hasActiveExtensionMutationLocked()
            ) {
                if (job.isActive) detailJob = job
            } else {
                job.cancel()
            }
        }
    }

    fun reloadSelectedExtension(expectedHubGen: Long? = null) {
        val (selectedId, selectedMgr) = synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val ext = state.value.extensions
            val selId = ext.selectedExtensionId ?: return
            val selMgr = SpatialAssistantGovernanceModel.normalizeManager(
                ext.selectedDetail?.extension?.manager ?: ext.selectedExtensionManager,
            )
            // R47-P2-9 / R49-P2-8 / R50-P2-9: Queue reload scoped to `(hubGen, selId, selMgr)` if a local mutation
            // is active, preserving `fieldErrors` on unchanged config so `ExtensionConfigRejected` survives!
            if (hasActiveExtensionMutationLocked()) {
                pendingReloadAfterMutation = PendingDetailReload(hubGen, selId, selMgr, preserveFieldErrors = true)
                return
            }
            selId to selMgr
        }
        // R52-P2-7: Preserve inline `fieldErrors` on immediate same-extension reloads too so a revision-only reload
        // arriving right after a rejected save keeps validation errors until server config/form actually changes!
        openExtension(
            id = selectedId,
            expectedHubGen = expectedHubGen,
            manager = selectedMgr,
            onlyIfSelectedMatch = true,
            preserveFieldErrorsOnSameExt = true,
        )
    }

    fun closeExtension(expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            closeExtensionLocked(hubGen)
        }
    }

    /** Caller MUST hold [hubStorageLock]. */
    private fun closeExtensionLocked(hubGen: Long) {
        val prevExt = state.value.extensions
        val closingOwnerlessDetail = !isDemoLocked() &&
            prevExt.selectedExtensionId != null &&
            SpatialAssistantGovernanceModel.normalizeManager(prevExt.selectedExtensionManager) == null &&
            SpatialAssistantGovernanceModel.normalizeManager(prevExt.selectedDetail?.extension?.manager) == null
        pendingReloadAfterMutation = null
        pendingInterruptedReload = null
        pendingAbsenceVerify = null
        pendingSavedConfigComparison = null
        reconnectCanceledDetailRefresh = null
        cancelExtensionScopedJobsLocked()
        state.update { current ->
            current.copy(
                extensions = current.extensions.copy(
                    selectedExtensionId = null,
                    selectedExtensionManager = null,
                    selectedDetail = null,
                    detailLoading = false,
                    detailError = null,
                    draftConfig = JsonObject(emptyMap()),
                    acknowledgedSavedConfig = null,
                    numberInputs = emptyMap(),
                    numberErrors = emptyMap(),
                    fieldErrors = emptyMap(),
                    configConflict = null,
                    pendingCascade = null,
                    mutatingExtension = false,
                    savingConfig = false,
                    mutatingContributionKeys = emptySet(),
                    mutatingSecretNames = emptySet(),
                    removingHandoffIds = emptySet(),
                    feedback = null,
                ),
            )
        }
        // R51-P2-3: Bump `marketOwnerEpoch` on normal ownerless detail closure too so any captured ownerless
        // Upgrade/Uninstall callback can never acquire a newly discovered concrete manager after closure!
        if (closingOwnerlessDetail) {
            onOwnerlessDetailInvalidatedLocked(hubGen)
        }
    }

    // ---- Enable / Disable (with 409 has_dependents & pack member confirmation) ----

    fun requestSetEnabled(
        id: String,
        enabled: Boolean,
        cascade: Boolean = false,
        packConfirmed: Boolean = false,
        expectedHubGen: Long? = null,
        expectedCascadeToken: Long? = null,
    ) {
        val cleanId = id.trim()
        if (cleanId.isEmpty()) return
        val hubGen: Long
        val seq: Long
        val connection: OkHttpHubConnection?
        val startRoute: persona.core.hub.HubRoute?
        val startSocketGen: Long?
        val isDemo: Boolean
        val scope: CoroutineScope
        val api: ExtensionManagement?
        val targetOwner: String?
        val startReconnectEpoch: Long
        val startCascadeConsentEpoch: Long
        val startUninstallEpoch: Long
        val startPackMembersFollow: Boolean
        val startPackMemberIds: Set<String>
        val startBaselineOwnerExtIds: Set<String>
        var confirmedPackMembersFollow: Boolean? = null
        var confirmedPackMemberIds: Set<String>? = null
        var confirmedBaselineOwnerExtIds: Set<String>? = null
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val extState = state.value.extensions
            if (extState.selectedExtensionId != cleanId) return
            val detail = extState.selectedDetail ?: return
            if (detail.readOnly || hasActiveExtensionMutationLocked()) return
            if (invalidateOwnerlessDetailIfConcreteManagerLocked(hubGen)) return
            val liveCanonicalId = detail.extension.id.trim().ifBlank { cleanId }
            val currentOwnerForPack = resolveExtensionManagerLocked(cleanId)
            // R54-P2-2 / R55-P2-1 / R56-P2-1 / R57-P2-1 / R58-F2 / R58-F8 / R59-P2-1: Require a matching live prompt
            // token, matching canonical identity, matching pack vs dependent polarity, AND unchanged pack membership
            // (against BOTH loaded detail AND current authoritative parity listing!) for BOTH pack and dependent prompts!
            if (cascade || packConfirmed || expectedCascadeToken != null) {
                val curCascade = extState.pendingCascade
                if (expectedCascadeToken == null ||
                    curCascade == null ||
                    curCascade.extensionId != cleanId ||
                    curCascade.extensionId != liveCanonicalId ||
                    liveCanonicalId != cleanId ||
                    curCascade.promptToken != expectedCascadeToken ||
                    (cascade && curCascade.isPack) ||
                    (packConfirmed && !cascade && !curCascade.isPack)
                ) {
                    if (liveCanonicalId != cleanId && curCascade != null) {
                        cascadeConsentEpoch += 1L
                        state.update { it.copy(extensions = it.extensions.copy(pendingCascade = null)) }
                    }
                    return
                }
                val expectedPackFollow = curCascade.isPack || curCascade.packMembersFollow
                val expectedPackIds = if (curCascade.isPack) {
                    curCascade.packMemberIds.ifEmpty { curCascade.dependents.map { it.id }.toSet() }
                } else if (curCascade.packMembersFollow) {
                    curCascade.packMemberIds
                } else {
                    emptySet()
                }
                val currentMemberIds = if (detail.packMembersFollow) detail.packOn.map { it.id }.toSet() else emptySet()
                val packMismatch = if (expectedPackFollow) {
                    !detail.packMembersFollow || currentMemberIds.isEmpty() || currentMemberIds != expectedPackIds
                } else {
                    detail.packMembersFollow && currentMemberIds.isNotEmpty()
                } || packCascadeMembersChangedAgainstListingLocked(curCascade, detail, currentOwnerForPack)
                if (packMismatch) {
                    cascadeConsentEpoch += 1L
                    state.update { it.copy(extensions = it.extensions.copy(pendingCascade = null)) }
                    return
                }
                confirmedPackMembersFollow = expectedPackFollow
                confirmedPackMemberIds = expectedPackIds
                confirmedBaselineOwnerExtIds = curCascade.baselineOwnerExtensionIds
            }
            // Pack confirmation before hitting wire when turning off a pack whose members follow it.
            // Confirming the pack prompt sends packConfirmed=true with cascade=false so the hub can still
            // raise 409 has_dependents if unrelated extensions depend on the pack or its members.
            if (!enabled && !cascade && !packConfirmed && detail.packMembersFollow && detail.packOn.isNotEmpty()) {
                val promptTok = ++cascadePromptSeq
                val baselineOwnerIds = ownerInstalledExtensionIdsLocked(currentOwnerForPack)
                state.update {
                    it.copy(
                        extensions = it.extensions.copy(
                            pendingCascade = SpatialExtensionCascadePrompt(
                                extensionId = cleanId,
                                extensionName = detail.extension.name.ifBlank { cleanId },
                                dependents = detail.packOn,
                                isPack = true,
                                promptToken = promptTok,
                                packMembersFollow = true,
                                packMemberIds = detail.packOn.map { it.id }.toSet(),
                                baselineOwnerExtensionIds = baselineOwnerIds,
                            ),
                            feedback = null,
                        ),
                    )
                }
                return
            }
            startPackMembersFollow = confirmedPackMembersFollow ?: (detail.packMembersFollow && detail.packOn.isNotEmpty())
            startPackMemberIds = confirmedPackMemberIds ?: if (detail.packMembersFollow) detail.packOn.map { it.id }.toSet() else emptySet()
            startBaselineOwnerExtIds = confirmedBaselineOwnerExtIds ?: ownerInstalledExtensionIdsLocked(currentOwnerForPack)
            targetOwner = resolveExtensionManagerLocked(cleanId)
            connection = activeLiveConnectionLocked()
            startRoute = connection?.route?.value
            startSocketGen = connection?.currentHello?.value?.generation
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemo) null else activeApiLocked(hubGen)
            startReconnectEpoch = reconnectEpoch
            startCascadeConsentEpoch = cascadeConsentEpoch
            startUninstallEpoch = extensionUninstallEpochSeq
            if (detailJob?.isActive == true || extState.detailLoading) {
                pendingInterruptedReload = PendingDetailReload(
                    hubGen = hubGen,
                    extensionId = cleanId,
                    manager = targetOwner,
                    preserveFieldErrors = true,
                )
            }
            if (absenceVerifyJob?.isActive == true) {
                absenceVerifyJob?.cancel(); absenceVerifyJob = null; absenceVerifySeq++
                pendingAbsenceVerify = PendingAbsenceVerify(hubGen, cleanId, targetOwner)
            }
            detailJob?.cancel(); detailJob = null; detailSeq++
            writeJob?.cancel()
            seq = ++writeSeq
            // R60-P2-1 / R61-P2-2: Keep an in-flight consent snapshot (including confirmed `packMemberIds` and
            // `packOn` alongside `extensionPack`) until wire dispatch/finally so synchronous member install/upgrade
            // notifications arriving after `pendingCascade` clears STILL bump `cascadeConsentEpoch`!
            inFlightCascadeConsent = if (cascade || packConfirmed) {
                val startDeclaredPackIds = detail.extensionPack.mapNotNull { it.id.trim().takeIf(String::isNotEmpty) }.toSet()
                val startKnownPackIds = buildSet {
                    addAll(startDeclaredPackIds)
                    addAll(startPackMemberIds)
                    extState.pendingCascade?.let { curP ->
                        addAll(curP.packMemberIds)
                        if (curP.isPack) {
                            curP.dependents.mapNotNullTo(this) { it.id.trim().takeIf(String::isNotEmpty) }
                        }
                    }
                    detail.packOn.mapNotNullTo(this) { it.id.trim().takeIf(String::isNotEmpty) }
                }
                InFlightCascadeConsent(
                    hubGen = hubGen,
                    writeSeq = seq,
                    extensionId = cleanId,
                    canonicalId = liveCanonicalId,
                    owner = targetOwner,
                    packScoped = startPackMembersFollow || detail.packMembersFollow,
                    declaredPackIds = startDeclaredPackIds,
                    knownPackMemberIds = startKnownPackIds,
                    baselineOwnerExtensionIds = startBaselineOwnerExtIds,
                )
            } else {
                null
            }
            state.update {
                it.copy(
                    extensions = it.extensions.copy(
                        detailLoading = false,
                        mutatingExtension = true,
                        pendingCascade = if (cascade || packConfirmed) null else it.extensions.pendingCascade,
                        feedback = null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || writeSeq != seq || state.value.extensions.selectedExtensionId != cleanId) return
                val detail = demoDetailForLocked(cleanId)
                // Demo cascade scenario: feishu-connector is depended on by github-connector while not disabled.
                if (!enabled && !cascade && cleanId == "feishu-connector") {
                    val github = demoDetailForLocked("github-connector")
                    if (github.extension.status != "disabled") {
                        val promptTok = ++cascadePromptSeq
                        state.update {
                            it.copy(
                                extensions = it.extensions.copy(
                                    mutatingExtension = false,
                                    pendingCascade = SpatialExtensionCascadePrompt(
                                        extensionId = cleanId,
                                        extensionName = detail.extension.name.ifBlank { cleanId },
                                        dependents = listOf(
                                            ExtensionDependent(
                                                id = github.extension.id,
                                                name = github.extension.name,
                                            ),
                                        ),
                                        isPack = false,
                                        promptToken = promptTok,
                                    ),
                                ),
                            )
                        }
                        return
                    }
                }
                val hasMissingRequiredSecret = detail.secrets.any { it.required == true && !it.set && it.reference == null }
                val nextStatus = when {
                    !enabled -> "disabled"
                    hasMissingRequiredSecret -> "needs_setup"
                    else -> "running"
                }
                val updated = detail.copy(
                    extension = detail.extension.copy(
                        enabled = enabled,
                        status = nextStatus,
                        autoUpgradePaused = if (!enabled && detail.extension.autoUpgrade != null) "disabled" else null,
                    ),
                )
                demoDetailsById[cleanId] = updated
                if (!enabled && cascade && cleanId == "feishu-connector") {
                    val dep = demoDetailForLocked("github-connector")
                    val disabledDep = dep.copy(
                        extension = dep.extension.copy(
                            enabled = false,
                            status = "disabled",
                            autoUpgradePaused = if (dep.extension.autoUpgrade != null) "disabled" else null,
                        ),
                    )
                    demoDetailsById["github-connector"] = disabledDep
                    syncExtensionInParityListLocked(disabledDep.extension)
                }
                val notice = when {
                    enabled -> SpatialExtensionNoticeKind.Enabled
                    cascade -> SpatialExtensionNoticeKind.CascadeDisabled
                    else -> SpatialExtensionNoticeKind.Disabled
                }
                applyMutatedDetailLocked(cleanId, updated, notice = notice, clearSaving = false, clearCascade = true)
            }
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && writeSeq == seq) {
                    state.update { it.copy(extensions = it.extensions.copy(mutatingExtension = false)) }
                }
            }
            return
        }

        val job = scope.launchTracked(Dispatchers.IO, start = CoroutineStart.LAZY) {
            var effectiveMutatedId = cleanId
            try {
                val startObsSeq = synchronized(hubStorageLock) {
                    defaultManagerDiscovery?.nextLiveObservationSeqLocked(hubGen) ?: 0L
                }
                val beforeEnqueue: () -> DetailDispatchGate = {
                    evaluateDetailDispatchGateLocked(
                        hubGen = hubGen,
                        connection = connection,
                        targetOwner = targetOwner,
                        seqValid = writeSeq == seq,
                        startReconnectEpoch = startReconnectEpoch,
                        cleanId = cleanId,
                        startUninstallEpoch = startUninstallEpoch,
                        requireCascadeConsent = cascade || packConfirmed,
                        startCascadeConsentEpoch = startCascadeConsentEpoch,
                        expectedPackMembersFollow = confirmedPackMembersFollow,
                        expectedPackMemberIds = confirmedPackMemberIds,
                        expectedBaselineOwnerExtIds = confirmedBaselineOwnerExtIds,
                    )
                }
                // R39-P1-1 / R46-P1-1 / R53-P1-2 / R54-P1-1: Pin every live detail write to its originating route,
                // socket hello generation, concrete owner, reconnect epoch, and uninstall watermark right at enqueue!
                val result = runCatching {
                    invokeDetailMutation(
                        hubGen = hubGen,
                        connection = connection,
                        expectedRoute = startRoute,
                        expectedSocketGen = startSocketGen,
                        cleanId = cleanId,
                        targetOwner = targetOwner,
                        method = "PUT",
                        pathSegments = listOf("api", "v1", "extensions", cleanId, "-", "enabled"),
                        body = buildJsonObject {
                            put("enabled", enabled)
                            if (cascade) put("cascade", true)
                        },
                        beforeEnqueueLocked = beforeEnqueue,
                        fallbackApiCall = { api.setEnabled(cleanId, enabled, cascade) },
                    )
                }
                val err = result.exceptionOrNull()
                if (err is CancellationException) throw err
                if (err is DetailMutationDispatchAbortedException) return@launchTracked
                var shouldRefreshList = false
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || writeSeq != seq) {
                        return@launchTracked
                    }
                    writeJob = null
                    result.onSuccess { updated ->
                        val resolvedOwner = SpatialAssistantGovernanceModel.normalizeManager(updated.extension.manager) ?: targetOwner
                        val canonicalId = updated.extension.id.trim().ifBlank { cleanId }
                        val reconnectedSinceStart = reconnectEpoch != startReconnectEpoch
                        val uninstalledSinceStart = wasUninstalledSinceLocked(resolvedOwner, canonicalId, startUninstallEpoch) ||
                            wasUninstalledSinceLocked(resolvedOwner, cleanId, startUninstallEpoch)
                        if (reconnectedSinceStart || uninstalledSinceStart) {
                            handlePreReconnectMutationSuccessLocked(
                                hubGen = hubGen,
                                cleanId = cleanId,
                                targetOwner = targetOwner,
                                clearSaving = false,
                                clearMutating = true,
                            )
                            shouldRefreshList = true
                        } else {
                            val notice = when {
                                enabled -> SpatialExtensionNoticeKind.Enabled
                                cascade -> SpatialExtensionNoticeKind.CascadeDisabled
                                else -> SpatialExtensionNoticeKind.Disabled
                            }
                            effectiveMutatedId = applyMutatedDetailLocked(
                                cleanId,
                                updated,
                                notice = notice,
                                clearSaving = false,
                                clearCascade = true,
                                expectedManager = targetOwner,
                                observedAtObsSeq = startObsSeq,
                            )
                            shouldRefreshList = cascade || updated.packMembersFollow
                        }
                    }.onFailure { failure ->
                        val liveDetailFor409 = state.value.extensions.selectedDetail
                        val liveCanonicalFor409 = liveDetailFor409?.extension?.id?.trim()?.ifBlank { cleanId }
                        val liveMembersFor409 = if (liveDetailFor409?.packMembersFollow == true) {
                            liveDetailFor409.packOn.map { it.id }.toSet()
                        } else {
                            emptySet()
                        }
                        val packChangedDuring409 = liveDetailFor409 == null ||
                            liveCanonicalFor409 != cleanId ||
                            if (startPackMembersFollow) {
                                !liveDetailFor409.packMembersFollow || liveMembersFor409 != startPackMemberIds
                            } else {
                                liveDetailFor409.packMembersFollow && liveMembersFor409.isNotEmpty()
                            }
                        val staleContext = reconnectEpoch != startReconnectEpoch ||
                            cascadeConsentEpoch != startCascadeConsentEpoch ||
                            packChangedDuring409 ||
                            wasUninstalledSinceLocked(targetOwner, cleanId, startUninstallEpoch) ||
                            anyExtensionUninstalledOnOwnerSinceLocked(targetOwner, startUninstallEpoch)
                        if (failure is ExtensionHasDependents && !staleContext) {
                            val promptTok = ++cascadePromptSeq
                            state.update { current ->
                                val name = current.extensions.selectedDetail?.extension?.name?.ifBlank { null } ?: cleanId
                                current.copy(
                                    extensions = current.extensions.copy(
                                        mutatingExtension = false,
                                        pendingCascade = SpatialExtensionCascadePrompt(
                                            extensionId = cleanId,
                                            extensionName = name,
                                            dependents = failure.dependents,
                                            isPack = false,
                                            promptToken = promptTok,
                                            packMembersFollow = startPackMembersFollow,
                                            packMemberIds = startPackMemberIds,
                                            baselineOwnerExtensionIds = startBaselineOwnerExtIds,
                                        ),
                                        feedback = null,
                                    ),
                                )
                            }
                        } else {
                            // R53-P2-9 / R54-P2-1: Never populate `pendingCascade` from a stale pre-reconnect or
                            // post-uninstall `409 has_dependents` response whose dependents or canonical target changed!
                            if (failure is ExtensionHasDependents && staleContext) {
                                queueReloadIfSelectedLocked(hubGen, cleanId, targetOwner)
                                shouldRefreshList = true
                            }
                            state.update { current ->
                                current.copy(
                                    extensions = current.extensions.copy(
                                        mutatingExtension = false,
                                        pendingCascade = if (staleContext) null else current.extensions.pendingCascade,
                                        feedback = SpatialExtensionFeedback(
                                            detail = SpatialExtensionsModel.redactError(failure, current.selectedLanguageTag),
                                            isError = true,
                                        ),
                                    ),
                                )
                            }
                        }
                    }
                }
                if (shouldRefreshList) {
                    onRequestExtensionsListRefresh(hubGen)
                }
            } finally {
                onBeforeMutationFinallyForTest?.invoke()
                var pendingReload: PendingDetailReload? = null
                var pendingVerify: PendingAbsenceVerify? = null
                synchronized(hubStorageLock) {
                    if (inFlightCascadeConsent?.hubGen == hubGen && inFlightCascadeConsent?.writeSeq == seq) {
                        inFlightCascadeConsent = null
                    }
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && writeSeq == seq) {
                        writeJob = null
                        if (state.value.extensions.mutatingExtension) {
                            state.update { it.copy(extensions = it.extensions.copy(mutatingExtension = false)) }
                        }
                        pendingReload = consumePendingReloadAfterMutationLocked(hubGen, effectiveMutatedId, targetOwner)
                        pendingVerify = consumePendingAbsenceVerifyLocked(hubGen, effectiveMutatedId, targetOwner)
                    }
                }
                pendingReload?.let { req ->
                    openExtension(
                        id = req.extensionId,
                        expectedHubGen = req.hubGen,
                        manager = req.manager,
                        onlyIfSelectedMatch = true,
                        preserveFieldErrorsOnSameExt = req.preserveFieldErrors,
                        expectedSavedConfig = req.expectedSavedConfig,
                        expectedSavedImmediatePath = req.expectedSavedImmediatePath,
                        expectedSavedImmediateValue = req.expectedSavedImmediateValue,
                    )
                }
                if (pendingReload == null) {
                    pendingVerify?.let { v -> launchAbsenceVerification(v.hubGen, v.extensionId, v.manager) }
                }
            }
        }
        var shouldStart = false
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && writeSeq == seq) {
                writeJob = job
                shouldStart = true
            } else {
                job.cancel()
            }
        }
        if (shouldStart) job.start()
    }

    // ---- Per-Extension Auto-Upgrade Toggle ----

    fun setAutoUpgrade(id: String, auto: Boolean, expectedHubGen: Long? = null) {
        val cleanId = id.trim()
        if (cleanId.isEmpty()) return
        val hubGen: Long
        val seq: Long
        val connection: OkHttpHubConnection?
        val startRoute: persona.core.hub.HubRoute?
        val startSocketGen: Long?
        val isDemo: Boolean
        val scope: CoroutineScope
        val api: ExtensionManagement?
        val targetOwner: String?
        val startReconnectEpoch: Long
        val startUninstallEpoch: Long
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val extState = state.value.extensions
            if (extState.selectedExtensionId != cleanId) return
            val detail = extState.selectedDetail ?: return
            if (detail.readOnly || !detail.fromMarket || hasActiveExtensionMutationLocked()) return
            if (invalidateOwnerlessDetailIfConcreteManagerLocked(hubGen)) return
            targetOwner = resolveExtensionManagerLocked(cleanId)
            connection = activeLiveConnectionLocked()
            startRoute = connection?.route?.value
            startSocketGen = connection?.currentHello?.value?.generation
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemo) null else activeApiLocked(hubGen)
            startReconnectEpoch = reconnectEpoch
            startUninstallEpoch = extensionUninstallEpochSeq
            if (detailJob?.isActive == true || extState.detailLoading) {
                pendingInterruptedReload = PendingDetailReload(
                    hubGen = hubGen,
                    extensionId = cleanId,
                    manager = targetOwner,
                    preserveFieldErrors = true,
                )
            }
            if (absenceVerifyJob?.isActive == true) {
                absenceVerifyJob?.cancel(); absenceVerifyJob = null; absenceVerifySeq++
                pendingAbsenceVerify = PendingAbsenceVerify(hubGen, cleanId, targetOwner)
            }
            detailJob?.cancel(); detailJob = null; detailSeq++
            writeJob?.cancel()
            seq = ++writeSeq
            state.update { it.copy(extensions = it.extensions.copy(detailLoading = false, mutatingExtension = true, feedback = null)) }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || writeSeq != seq || state.value.extensions.selectedExtensionId != cleanId) return
                val detail = demoDetailForLocked(cleanId)
                val updated = detail.copy(
                    extension = detail.extension.copy(
                        autoUpgrade = auto,
                        autoUpgradePaused = if (detail.extension.enabled == false) "disabled" else null,
                    ),
                )
                demoDetailsById[cleanId] = updated
                applyMutatedDetailLocked(cleanId, updated, notice = SpatialExtensionNoticeKind.AutoUpgradeSaved, clearSaving = false)
            }
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && writeSeq == seq) {
                    state.update { it.copy(extensions = it.extensions.copy(mutatingExtension = false)) }
                }
            }
            return
        }

        val job = scope.launchTracked(Dispatchers.IO, start = CoroutineStart.LAZY) {
            var effectiveMutatedId = cleanId
            try {
                val startObsSeq = synchronized(hubStorageLock) {
                    defaultManagerDiscovery?.nextLiveObservationSeqLocked(hubGen) ?: 0L
                }
                val beforeEnqueue: () -> DetailDispatchGate = {
                    evaluateDetailDispatchGateLocked(
                        hubGen = hubGen,
                        connection = connection,
                        targetOwner = targetOwner,
                        seqValid = writeSeq == seq,
                        startReconnectEpoch = startReconnectEpoch,
                        cleanId = cleanId,
                        startUninstallEpoch = startUninstallEpoch,
                    )
                }
                val result = runCatching {
                    invokeDetailMutation(
                        hubGen = hubGen,
                        connection = connection,
                        expectedRoute = startRoute,
                        expectedSocketGen = startSocketGen,
                        cleanId = cleanId,
                        targetOwner = targetOwner,
                        method = "PUT",
                        pathSegments = listOf("api", "v1", "extensions", cleanId, "-", "auto-upgrade"),
                        body = buildJsonObject { put("auto", auto) },
                        beforeEnqueueLocked = beforeEnqueue,
                        fallbackApiCall = { api.setAutoUpgrade(cleanId, auto) },
                    )
                }
                val err = result.exceptionOrNull()
                if (err is CancellationException) throw err
                if (err is DetailMutationDispatchAbortedException) return@launchTracked
                var shouldRefreshAfterReconnect = false
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || writeSeq != seq) return@launchTracked
                    writeJob = null
                    result.onSuccess { updated ->
                        val resolvedOwner = SpatialAssistantGovernanceModel.normalizeManager(updated.extension.manager) ?: targetOwner
                        val canonicalId = updated.extension.id.trim().ifBlank { cleanId }
                        val reconnectedSinceStart = reconnectEpoch != startReconnectEpoch
                        val uninstalledSinceStart = wasUninstalledSinceLocked(resolvedOwner, canonicalId, startUninstallEpoch) ||
                            wasUninstalledSinceLocked(resolvedOwner, cleanId, startUninstallEpoch)
                        if (reconnectedSinceStart || uninstalledSinceStart) {
                            handlePreReconnectMutationSuccessLocked(
                                hubGen = hubGen,
                                cleanId = cleanId,
                                targetOwner = targetOwner,
                                clearSaving = false,
                                clearMutating = true,
                            )
                            shouldRefreshAfterReconnect = true
                        } else {
                            effectiveMutatedId = applyMutatedDetailLocked(
                                cleanId,
                                updated,
                                notice = SpatialExtensionNoticeKind.AutoUpgradeSaved,
                                clearSaving = false,
                                expectedManager = targetOwner,
                                observedAtObsSeq = startObsSeq,
                            )
                        }
                    }.onFailure { failure ->
                        val unsupported = isRouteUnsupported(failure)
                        state.update { current ->
                            current.copy(
                                extensions = current.extensions.copy(
                                    mutatingExtension = false,
                                    feedback = SpatialExtensionFeedback(
                                        noticeKind = if (unsupported) SpatialExtensionNoticeKind.Unsupported else null,
                                        detail = if (unsupported) null else SpatialExtensionsModel.redactError(failure, current.selectedLanguageTag),
                                        isError = true,
                                    ),
                                ),
                            )
                        }
                    }
                }
                if (shouldRefreshAfterReconnect) {
                    onRequestExtensionsListRefresh(hubGen)
                }
            } finally {
                onBeforeMutationFinallyForTest?.invoke()
                var pendingReload: PendingDetailReload? = null
                var pendingVerify: PendingAbsenceVerify? = null
                synchronized(hubStorageLock) {
                    if (inFlightCascadeConsent?.hubGen == hubGen && inFlightCascadeConsent?.writeSeq == seq) {
                        inFlightCascadeConsent = null
                    }
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && writeSeq == seq) {
                        writeJob = null
                        if (state.value.extensions.mutatingExtension) {
                            state.update { it.copy(extensions = it.extensions.copy(mutatingExtension = false)) }
                        }
                        pendingReload = consumePendingReloadAfterMutationLocked(hubGen, effectiveMutatedId, targetOwner)
                        pendingVerify = consumePendingAbsenceVerifyLocked(hubGen, effectiveMutatedId, targetOwner)
                    }
                }
                pendingReload?.let { req ->
                    openExtension(
                        id = req.extensionId,
                        expectedHubGen = req.hubGen,
                        manager = req.manager,
                        onlyIfSelectedMatch = true,
                        preserveFieldErrorsOnSameExt = req.preserveFieldErrors,
                        expectedSavedConfig = req.expectedSavedConfig,
                        expectedSavedImmediatePath = req.expectedSavedImmediatePath,
                        expectedSavedImmediateValue = req.expectedSavedImmediateValue,
                    )
                }
                if (pendingReload == null) {
                    pendingVerify?.let { v -> launchAbsenceVerification(v.hubGen, v.extensionId, v.manager) }
                }
            }
        }
        var shouldStart = false
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && writeSeq == seq) {
                writeJob = job
                shouldStart = true
            } else {
                job.cancel()
            }
        }
        if (shouldStart) job.start()
    }

    // ---- Per-Contribution Switch ----

    fun setContribution(
        id: String,
        point: String,
        contributionId: String,
        enabled: Boolean,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = id.trim()
        val cleanPoint = point.trim()
        val cleanContrib = contributionId.trim()
        if (cleanId.isEmpty() || cleanPoint.isEmpty() || cleanContrib.isEmpty()) return
        val key = "$cleanPoint/$cleanContrib"
        val hubGen: Long
        val opSeq: Long
        val connection: OkHttpHubConnection?
        val startRoute: persona.core.hub.HubRoute?
        val startSocketGen: Long?
        val isDemo: Boolean
        val scope: CoroutineScope
        val api: ExtensionManagement?
        val targetOwner: String?
        val startReconnectEpoch: Long
        val startUninstallEpoch: Long
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val extState = state.value.extensions
            if (extState.selectedExtensionId != cleanId) return
            val detail = extState.selectedDetail ?: return
            if (detail.readOnly || hasActiveExtensionMutationLocked()) return
            if (invalidateOwnerlessDetailIfConcreteManagerLocked(hubGen)) return
            targetOwner = resolveExtensionManagerLocked(cleanId)
            connection = activeLiveConnectionLocked()
            startRoute = connection?.route?.value
            startSocketGen = connection?.currentHello?.value?.generation
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemo) null else activeApiLocked(hubGen)
            startReconnectEpoch = reconnectEpoch
            startUninstallEpoch = extensionUninstallEpochSeq
            if (detailJob?.isActive == true || extState.detailLoading) {
                pendingInterruptedReload = PendingDetailReload(
                    hubGen = hubGen,
                    extensionId = cleanId,
                    manager = targetOwner,
                    preserveFieldErrors = true,
                )
            }
            if (absenceVerifyJob?.isActive == true) {
                absenceVerifyJob?.cancel(); absenceVerifyJob = null; absenceVerifySeq++
                pendingAbsenceVerify = PendingAbsenceVerify(hubGen, cleanId, targetOwner)
            }
            detailJob?.cancel(); detailJob = null; detailSeq++
            opSeq = ++keyedOpSeq
            contributionSeqs[key] = opSeq
            state.update {
                it.copy(
                    extensions = it.extensions.copy(
                        detailLoading = false,
                        mutatingContributionKeys = it.extensions.mutatingContributionKeys + key,
                        feedback = null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || contributionSeqs[key] != opSeq || state.value.extensions.selectedExtensionId != cleanId) return
                contributionSeqs.remove(key)
                val detail = demoDetailForLocked(cleanId)
                val updated = detail.copy(
                    contributions = detail.contributions?.map { c ->
                        if (c.point == cleanPoint && c.id == cleanContrib) c.copy(enabled = enabled) else c
                    },
                )
                demoDetailsById[cleanId] = updated
                applyMutatedDetailLocked(
                    cleanId,
                    updated,
                    notice = SpatialExtensionNoticeKind.ContributionSaved,
                    clearSaving = false,
                    clearMutating = false,
                    clearContributionKey = key,
                )
            }
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && contributionSeqs[key] == opSeq) {
                    contributionSeqs.remove(key)
                    state.update {
                        it.copy(extensions = it.extensions.copy(mutatingContributionKeys = it.extensions.mutatingContributionKeys - key))
                    }
                }
            }
            return
        }

        val job = scope.launchTracked(Dispatchers.IO, start = CoroutineStart.LAZY) {
            var completedNormally = false
            var effectiveMutatedId = cleanId
            try {
                val startObsSeq = synchronized(hubStorageLock) {
                    defaultManagerDiscovery?.nextLiveObservationSeqLocked(hubGen) ?: 0L
                }
                val beforeEnqueue: () -> DetailDispatchGate = {
                    evaluateDetailDispatchGateLocked(
                        hubGen = hubGen,
                        connection = connection,
                        targetOwner = targetOwner,
                        seqValid = contributionSeqs[key] == opSeq,
                        startReconnectEpoch = startReconnectEpoch,
                        cleanId = cleanId,
                        startUninstallEpoch = startUninstallEpoch,
                    )
                }
                val result = runCatching {
                    invokeDetailMutation(
                        hubGen = hubGen,
                        connection = connection,
                        expectedRoute = startRoute,
                        expectedSocketGen = startSocketGen,
                        cleanId = cleanId,
                        targetOwner = targetOwner,
                        method = "PUT",
                        pathSegments = listOf("api", "v1", "extensions", cleanId, "-", "contributions", cleanPoint, cleanContrib),
                        body = buildJsonObject { put("enabled", enabled) },
                        beforeEnqueueLocked = beforeEnqueue,
                        fallbackApiCall = { api.setContribution(cleanId, cleanPoint, cleanContrib, enabled) },
                    )
                }
                val err = result.exceptionOrNull()
                if (err is CancellationException) throw err
                if (err is DetailMutationDispatchAbortedException) return@launchTracked
                var shouldRefreshAfterReconnect = false
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || contributionSeqs[key] != opSeq) return@launchTracked
                    completedNormally = true
                    contributionJobs.remove(key)
                    contributionSeqs.remove(key)
                    result.onSuccess { updated ->
                        val resolvedOwner = SpatialAssistantGovernanceModel.normalizeManager(updated.extension.manager) ?: targetOwner
                        val canonicalId = updated.extension.id.trim().ifBlank { cleanId }
                        val reconnectedSinceStart = reconnectEpoch != startReconnectEpoch
                        val uninstalledSinceStart = wasUninstalledSinceLocked(resolvedOwner, canonicalId, startUninstallEpoch) ||
                            wasUninstalledSinceLocked(resolvedOwner, cleanId, startUninstallEpoch)
                        if (reconnectedSinceStart || uninstalledSinceStart) {
                            handlePreReconnectMutationSuccessLocked(
                                hubGen = hubGen,
                                cleanId = cleanId,
                                targetOwner = targetOwner,
                                clearSaving = false,
                                clearMutating = false,
                                clearContributionKey = key,
                            )
                            shouldRefreshAfterReconnect = true
                        } else {
                            effectiveMutatedId = applyMutatedDetailLocked(
                                cleanId,
                                updated,
                                notice = SpatialExtensionNoticeKind.ContributionSaved,
                                clearSaving = false,
                                clearMutating = false,
                                clearContributionKey = key,
                                expectedManager = targetOwner,
                                observedAtObsSeq = startObsSeq,
                            )
                        }
                    }.onFailure { failure ->
                        val unsupported = isRouteUnsupported(failure)
                        state.update { current ->
                            current.copy(
                                extensions = current.extensions.copy(
                                    mutatingContributionKeys = current.extensions.mutatingContributionKeys - key,
                                    feedback = SpatialExtensionFeedback(
                                        noticeKind = if (unsupported) SpatialExtensionNoticeKind.Unsupported else null,
                                        detail = if (unsupported) null else SpatialExtensionsModel.redactError(failure, current.selectedLanguageTag),
                                        isError = true,
                                    ),
                                ),
                            )
                        }
                    }
                }
                if (shouldRefreshAfterReconnect) {
                    onRequestExtensionsListRefresh(hubGen)
                }
            } finally {
                var pendingReload: PendingDetailReload? = null
                var pendingVerify: PendingAbsenceVerify? = null
                synchronized(hubStorageLock) {
                    val seqStillOwned = currentGenLocked() == hubGen &&
                        activeLiveConnectionLocked() === connection &&
                        contributionSeqs[key] == opSeq
                    if (seqStillOwned) {
                        contributionJobs.remove(key)
                        contributionSeqs.remove(key)
                        if (key in state.value.extensions.mutatingContributionKeys) {
                            state.update {
                                it.copy(
                                    extensions = it.extensions.copy(
                                        mutatingContributionKeys = it.extensions.mutatingContributionKeys - key,
                                    ),
                                )
                            }
                        }
                    }
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && (completedNormally || seqStillOwned)) {
                        pendingReload = consumePendingReloadAfterMutationLocked(hubGen, effectiveMutatedId, targetOwner)
                        pendingVerify = consumePendingAbsenceVerifyLocked(hubGen, effectiveMutatedId, targetOwner)
                    }
                }
                pendingReload?.let { req ->
                    openExtension(
                        id = req.extensionId,
                        expectedHubGen = req.hubGen,
                        manager = req.manager,
                        onlyIfSelectedMatch = true,
                        preserveFieldErrorsOnSameExt = req.preserveFieldErrors,
                        expectedSavedConfig = req.expectedSavedConfig,
                        expectedSavedImmediatePath = req.expectedSavedImmediatePath,
                        expectedSavedImmediateValue = req.expectedSavedImmediateValue,
                    )
                }
                if (pendingReload == null) {
                    pendingVerify?.let { v -> launchAbsenceVerification(v.hubGen, v.extensionId, v.manager) }
                }
            }
        }
        var shouldStart = false
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && contributionSeqs[key] == opSeq) {
                contributionJobs[key] = job
                shouldStart = true
            } else {
                job.cancel()
            }
        }
        if (shouldStart) job.start()
    }

    // ---- Schema-Driven Configuration Draft & Save (`expectedRevision`, 400 field error, 409 settings_moved) ----

    fun updateDraftField(path: List<String>, value: JsonElement?, expectedHubGen: Long? = null) {
        if (path.isEmpty()) return
        val dotted = SpatialExtensionsModel.fieldPath(path)
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            val detail = state.value.extensions.selectedDetail ?: return
            if (detail.readOnly) return
            draftEditSeq += 1L
            state.update { current ->
                current.copy(
                    extensions = current.extensions.copy(
                        draftConfig = SpatialExtensionsModel.setAt(current.extensions.draftConfig, path, value),
                        // R59-P1-2: Manual draft edits supersede any prior immediate-field conflict replay payload!
                        configConflict = current.extensions.configConflict?.copy(
                            immediatePath = null,
                            immediateValue = null,
                        ),
                        fieldErrors = current.extensions.fieldErrors - dotted,
                        numberInputs = current.extensions.numberInputs - dotted,
                        numberErrors = current.extensions.numberErrors - dotted,
                    ),
                )
            }
        }
    }

    fun updateDraftNumber(path: List<String>, rawText: String, integer: Boolean, expectedHubGen: Long? = null) {
        if (path.isEmpty()) return
        val dotted = SpatialExtensionsModel.fieldPath(path)
        val (primitive, errorKind) = SpatialExtensionsModel.parseNumber(rawText, integer)
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            val detail = state.value.extensions.selectedDetail ?: return
            if (detail.readOnly) return
            draftEditSeq += 1L
            state.update { current ->
                val nextDraft = if (errorKind == null) {
                    SpatialExtensionsModel.setAt(current.extensions.draftConfig, path, primitive)
                } else {
                    current.extensions.draftConfig
                }
                current.copy(
                    extensions = current.extensions.copy(
                        draftConfig = nextDraft,
                        configConflict = current.extensions.configConflict?.copy(
                            immediatePath = null,
                            immediateValue = null,
                        ),
                        numberInputs = current.extensions.numberInputs + (dotted to rawText),
                        numberErrors = if (errorKind == null) {
                            current.extensions.numberErrors - dotted
                        } else {
                            current.extensions.numberErrors + (dotted to errorKind)
                        },
                        fieldErrors = current.extensions.fieldErrors - dotted,
                    ),
                )
            }
        }
    }

    fun resetDraftToSaved(expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            val extState = state.value.extensions
            val detail = extState.selectedDetail ?: return
            val selId = extState.selectedExtensionId ?: detail.extension.id
            val selOwner = resolveExtensionManagerLocked(selId)
            // R58-F7 / R59-P1-2 / R60-P2-6: Reset draft to the unified effective saved baseline (incorporating both
            // conflict `latestConfig` AND acknowledged pre-reconnect saves) and clear obsolete immediate replay state!
            val baselineConfig = effectiveSavedConfigForSelectedLocked(detail, selId, selOwner)
            state.update { current ->
                current.copy(
                    extensions = current.extensions.copy(
                        draftConfig = baselineConfig,
                        configConflict = current.extensions.configConflict?.copy(
                            immediatePath = null,
                            immediateValue = null,
                        ),
                        numberInputs = emptyMap(),
                        numberErrors = emptyMap(),
                        fieldErrors = emptyMap(),
                    ),
                )
            }
        }
    }

    fun saveConfig(id: String, expectedHubGen: Long? = null) {
        val cleanId = id.trim()
        if (cleanId.isEmpty()) return
        val hubGen: Long
        val seq: Long
        val connection: OkHttpHubConnection?
        val startRoute: persona.core.hub.HubRoute?
        val startSocketGen: Long?
        val isDemo: Boolean
        val scope: CoroutineScope
        val api: ExtensionManagement?
        val detailSnapshot: ExtensionDetail
        val effectiveSavedBaseAtStart: JsonObject
        val effectiveSavedRevisionAtStart: String?
        val draftSnapshot: JsonObject
        val conflictSnapshot: SpatialExtensionConfigConflict?
        val targetOwner: String?
        val startReconnectEpoch: Long
        val startUninstallEpoch: Long
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val extState = state.value.extensions
            if (extState.selectedExtensionId != cleanId) return
            val detail = extState.selectedDetail ?: return
            if (detail.readOnly || hasActiveExtensionMutationLocked()) return
            if (extState.numberErrors.isNotEmpty()) return
            val resolvedOwnerAtStart = resolveExtensionManagerLocked(cleanId)
            val savedBaseForDirty = effectiveSavedConfigForSelectedLocked(detail, cleanId, resolvedOwnerAtStart)
            val effectiveDetailForDirty = detail.copy(config = savedBaseForDirty)
            if (!SpatialExtensionsModel.isDirty(effectiveDetailForDirty, extState.draftConfig, extState.numberErrors) && extState.configConflict == null) return
            if (invalidateOwnerlessDetailIfConcreteManagerLocked(hubGen)) return
            targetOwner = resolvedOwnerAtStart
            detailSnapshot = detail
            effectiveSavedBaseAtStart = savedBaseForDirty
            effectiveSavedRevisionAtStart = effectiveSavedRevisionForSelectedLocked(
                detail = detail,
                id = cleanId,
                targetOwner = resolvedOwnerAtStart,
                conflict = extState.configConflict,
            )
            draftSnapshot = extState.draftConfig
            conflictSnapshot = extState.configConflict
            startReconnectEpoch = reconnectEpoch
            startUninstallEpoch = extensionUninstallEpochSeq
            connection = activeLiveConnectionLocked()
            startRoute = connection?.route?.value
            startSocketGen = connection?.currentHello?.value?.generation
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemo) null else activeApiLocked(hubGen)
            if (detailJob?.isActive == true || extState.detailLoading) {
                pendingInterruptedReload = PendingDetailReload(
                    hubGen = hubGen,
                    extensionId = cleanId,
                    manager = targetOwner,
                    preserveFieldErrors = true,
                )
            }
            if (absenceVerifyJob?.isActive == true) {
                absenceVerifyJob?.cancel(); absenceVerifyJob = null; absenceVerifySeq++
                pendingAbsenceVerify = PendingAbsenceVerify(hubGen, cleanId, targetOwner)
            }
            detailJob?.cancel(); detailJob = null; detailSeq++
            writeJob?.cancel()
            seq = ++writeSeq
            state.update {
                it.copy(
                    extensions = it.extensions.copy(
                        detailLoading = false,
                        savingConfig = true,
                        fieldErrors = emptyMap(),
                        feedback = null,
                    ),
                )
            }
        }

        var keepEmpty = SpatialExtensionsModel.keepEmptyArrayFields(detailSnapshot.form)
        var preserveEntries = SpatialExtensionsModel.hasComplexListFields(detailSnapshot.form)

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || writeSeq != seq || state.value.extensions.selectedExtensionId != cleanId) return
                val payload = SpatialExtensionsModel.compact(draftSnapshot, keepEmpty)
                val detail = demoDetailForLocked(cleanId)
                val updated = detail.copy(
                    config = payload,
                    revision = "demo-rev-$cleanId-${demoRevCounter++}",
                )
                demoDetailsById[cleanId] = updated
                applyMutatedDetailLocked(
                    cleanId,
                    updated,
                    notice = SpatialExtensionNoticeKind.ConfigSaved,
                    clearSaving = true,
                    clearMutating = false,
                    savedConfig = true,
                )
            }
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && writeSeq == seq) {
                    state.update { it.copy(extensions = it.extensions.copy(savingConfig = false)) }
                }
            }
            return
        }

        val job = scope.launchTracked(Dispatchers.IO, start = CoroutineStart.LAZY) {
            var effectiveMutatedId = cleanId
            var effectiveMutatedOwner = targetOwner
            try {
                val initialGate = synchronized(hubStorageLock) {
                    val g = evaluateDetailDispatchGateLocked(
                        hubGen = hubGen,
                        connection = connection,
                        targetOwner = targetOwner,
                        seqValid = writeSeq == seq,
                        startReconnectEpoch = startReconnectEpoch,
                        cleanId = cleanId,
                        startUninstallEpoch = startUninstallEpoch,
                    )
                    if (g == DetailDispatchGate.RecoverableFailure) {
                        writeJob = null
                        state.update { current ->
                            current.copy(
                                extensions = current.extensions.copy(
                                    savingConfig = false,
                                    feedback = SpatialExtensionFeedback(
                                        detail = SpatialExtensionsModel.redactError(HubFailure(HubError.NoNetwork), current.selectedLanguageTag),
                                        isError = true,
                                    ),
                                ),
                            )
                        }
                    }
                    g
                }
                if (initialGate != DetailDispatchGate.Allow) return@launchTracked
                // If recovering from a 409 conflict without a server snapshot, fetch fresh base & rebase first.
                var effectiveDraft = draftSnapshot
                var latestBaseConfig = effectiveSavedBaseAtStart
                var effectiveRevision = effectiveSavedRevisionAtStart
                var recoveredCanonicalId: String? = null
                var recoveredOwner: String? = targetOwner
                if (conflictSnapshot != null && !conflictSnapshot.latestLoaded) {
                    val recoveryGetStartObsSeq = synchronized(hubStorageLock) {
                        defaultManagerDiscovery?.nextLiveObservationSeqLocked(hubGen) ?: 0L
                    }
                    val freshResult = runCatching {
                        withContext(requestManagerContext(targetOwner)) {
                            api.extension(cleanId)
                        }
                    }
                    val freshErr = freshResult.exceptionOrNull()
                    if (freshErr is CancellationException) throw freshErr
                    val fresh = freshResult.getOrElse { failure ->
                        synchronized(hubStorageLock) {
                            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && writeSeq == seq) {
                                writeJob = null
                                if (reconnectEpoch != startReconnectEpoch) {
                                    queueReloadIfSelectedLocked(hubGen, cleanId, targetOwner)
                                }
                                state.update { current ->
                                    current.copy(
                                        extensions = current.extensions.copy(
                                            savingConfig = false,
                                            feedback = SpatialExtensionFeedback(
                                                detail = SpatialExtensionsModel.redactError(failure, current.selectedLanguageTag),
                                                isError = true,
                                            ),
                                        ),
                                    )
                                }
                            }
                        }
                        return@launchTracked
                    }
                    latestBaseConfig = fresh.config
                    effectiveRevision = fresh.revision
                    var recoveredReadOnly = false
                    synchronized(hubStorageLock) {
                        val freshOwner = SpatialAssistantGovernanceModel.normalizeManager(fresh.extension.manager) ?: targetOwner
                        val freshCanonical = fresh.extension.id.trim().ifBlank { cleanId }
                        recoveredCanonicalId = freshCanonical
                        recoveredOwner = freshOwner
                        val postGetGate = evaluateDetailDispatchGateLocked(
                            hubGen = hubGen,
                            connection = connection,
                            targetOwner = targetOwner,
                            seqValid = writeSeq == seq,
                            startReconnectEpoch = startReconnectEpoch,
                            cleanId = cleanId,
                            startUninstallEpoch = startUninstallEpoch,
                            extraCheckId = freshCanonical,
                            extraCheckOwner = freshOwner,
                        )
                        if (postGetGate != DetailDispatchGate.Allow) {
                            if (postGetGate == DetailDispatchGate.RecoverableFailure) {
                                writeJob = null
                                state.update { current ->
                                    current.copy(
                                        extensions = current.extensions.copy(
                                            savingConfig = false,
                                            feedback = SpatialExtensionFeedback(
                                                detail = SpatialExtensionsModel.redactError(HubFailure(HubError.NoNetwork), current.selectedLanguageTag),
                                                isError = true,
                                            ),
                                        ),
                                    )
                                }
                            }
                            return@launchTracked
                        }
                        // R57-P2-2 / R60-P2-8: Recompute schema-dependent `keepEmpty` & `preserveEntries` from fresh
                        // schema, record positive observation & pack declaration, and abort PUT if fresh is `readOnly`!
                        val stampedFresh = if (fresh.extension.manager.isNullOrBlank() && freshOwner != null) {
                            fresh.copy(extension = fresh.extension.copy(manager = freshOwner))
                        } else {
                            fresh
                        }
                        keepEmpty = SpatialExtensionsModel.keepEmptyArrayFields(stampedFresh.form)
                        preserveEntries = SpatialExtensionsModel.hasComplexListFields(stampedFresh.form)
                        if (recoveryGetStartObsSeq > 0L) {
                            defaultManagerDiscovery?.recordPositiveExtensionObservationLocked(
                                currentHubGen = hubGen,
                                owner = freshOwner,
                                extensionId = freshCanonical,
                                obsSeq = recoveryGetStartObsSeq,
                            )
                        }
                        val persistedForRecovery = consumeComparisonEditsLocked(
                            id = cleanId,
                            targetOwner = freshOwner,
                        )
                        val effectiveRecoveryBase = applySavedComparisonToConfig(detailSnapshot.config, persistedForRecovery)
                        recoveredReadOnly = stampedFresh.readOnly
                        // R61-P2-6 / R62: Preserve recoverable draft edits via rebase even when fresh detail becomes
                        // read-only, while reverting any rejected immediate-edit field (`conflictSnapshot.immediatePath`)
                        // to the fresh read-only server value!
                        val rebasedRecoveryDraft = SpatialExtensionsModel.rebase(
                            base = effectiveRecoveryBase,
                            draft = draftSnapshot,
                            fresh = stampedFresh.config,
                            keepEmptyArrays = keepEmpty,
                        )
                        effectiveDraft = if (recoveredReadOnly && conflictSnapshot.immediatePath != null) {
                            SpatialExtensionsModel.setAt(
                                rebasedRecoveryDraft,
                                conflictSnapshot.immediatePath,
                                SpatialExtensionsModel.valueAt(stampedFresh.config, conflictSnapshot.immediatePath),
                            )
                        } else {
                            rebasedRecoveryDraft
                        }
                        // R58-F8: Route recovery GET publication through full canonicalization, parity/alias update,
                        // and `reconcilePendingCascadeForDetailLocked` so a renamed extension never leaves a split
                        // `selectedExtensionId != selectedDetail.id` or an actionable stale pack/cascade token!
                        migratePendingAfterCanonicalizationLocked(cleanId, freshCanonical, freshOwner)
                        effectiveMutatedId = freshCanonical
                        effectiveMutatedOwner = freshOwner
                        if (recoveredReadOnly) writeJob = null
                        onExtensionRowMutatedLocked(currentGenLocked())
                        defaultManagerDiscovery?.notifyExtensionDetailPackDeclarationLocked(
                            currentHubGen = hubGen,
                            owner = freshOwner,
                            requestedExtensionId = cleanId,
                            canonicalExtensionId = freshCanonical,
                            declaredPackMemberIds = stampedFresh.extensionPack.mapNotNull { it.id.trim().takeIf(String::isNotEmpty) }.toSet(),
                        )
                        state.update { current ->
                            val prev = current.extensions
                            val bothExactInstalled = freshCanonical != cleanId &&
                                current.hubParity.extensions.any {
                                    it.id == cleanId && (freshOwner == null || SpatialAssistantGovernanceModel.normalizeManager(it.manager) == freshOwner)
                                } &&
                                current.hubParity.extensions.any {
                                    it.id == freshCanonical && (freshOwner == null || SpatialAssistantGovernanceModel.normalizeManager(it.manager) == freshOwner)
                                }
                            val updatedParity = updatedHubParity(
                                parity = current.hubParity,
                                updated = stampedFresh.extension,
                                targetOwner = freshOwner,
                                replacedAliasId = cleanId.takeIf { it != freshCanonical && !bothExactInstalled },
                            )
                            val nextAliases = if (freshCanonical != cleanId && !bothExactInstalled) {
                                prev.renamedAliases + ((freshOwner to cleanId) to freshCanonical)
                            } else {
                                prev.renamedAliases.filterKeys { (aliasOwner, aliasId) ->
                                    !(aliasId == cleanId && SpatialAssistantGovernanceModel.normalizeManager(aliasOwner) == freshOwner)
                                }
                            }
                            val nextPendingCascade = reconcilePendingCascadeForDetailLocked(
                                prevPending = prev.pendingCascade,
                                requestedId = cleanId,
                                prevOwner = prev.selectedDetail?.extension?.manager ?: prev.selectedExtensionManager,
                                detail = stampedFresh,
                                targetOwner = freshOwner,
                            )
                            current.copy(
                                hubParity = updatedParity,
                                extensions = prev.copy(
                                    selectedExtensionId = freshCanonical,
                                    selectedExtensionManager = freshOwner ?: prev.selectedExtensionManager,
                                    selectedDetail = stampedFresh,
                                    draftConfig = effectiveDraft,
                                    acknowledgedSavedConfig = null,
                                    numberInputs = prev.numberInputs.filterKeys { it in prev.numberErrors },
                                    numberErrors = prev.numberErrors,
                                    fieldErrors = prev.fieldErrors,
                                    savingConfig = if (recoveredReadOnly) false else prev.savingConfig,
                                    pendingCascade = nextPendingCascade,
                                    renamedAliases = nextAliases,
                                    configConflict = SpatialExtensionConfigConflict(
                                        extensionId = freshCanonical,
                                        latestRevision = stampedFresh.revision,
                                        latestConfig = stampedFresh.config,
                                        latestLoaded = true,
                                        immediatePath = if (recoveredReadOnly) null else conflictSnapshot.immediatePath,
                                        immediateValue = if (recoveredReadOnly) null else conflictSnapshot.immediateValue,
                                    ),
                                    feedback = if (recoveredReadOnly) {
                                        SpatialExtensionFeedback(noticeKind = SpatialExtensionNoticeKind.ReadOnly, isError = true)
                                    } else {
                                        prev.feedback
                                    },
                                ),
                            )
                        }
                    }
                    if (recoveredReadOnly) return@launchTracked
                }

                val putId = recoveredCanonicalId ?: cleanId
                val putOwner = recoveredOwner ?: targetOwner
                val putStartObsSeq = synchronized(hubStorageLock) {
                    defaultManagerDiscovery?.nextLiveObservationSeqLocked(hubGen) ?: 0L
                }
                val immediatePath = conflictSnapshot?.immediatePath
                val payload = if (immediatePath != null) {
                    SpatialExtensionsModel.compact(
                        SpatialExtensionsModel.setAt(latestBaseConfig, immediatePath, conflictSnapshot.immediateValue),
                        keepEmpty,
                    )
                } else {
                    SpatialExtensionsModel.compact(effectiveDraft, keepEmpty)
                }
                val beforeEnqueueSave: () -> DetailDispatchGate = {
                    evaluateDetailDispatchGateLocked(
                        hubGen = hubGen,
                        connection = connection,
                        targetOwner = putOwner,
                        seqValid = writeSeq == seq,
                        startReconnectEpoch = startReconnectEpoch,
                        cleanId = putId,
                        startUninstallEpoch = startUninstallEpoch,
                        extraCheckId = cleanId.takeIf { it != putId },
                        extraCheckOwner = targetOwner,
                    )
                }
                val queryParams = if (preserveEntries || immediatePath != null) {
                    listOf("entry_lists" to "1", "object_lists" to "1", "preserve_entries" to "1")
                } else {
                    listOf("entry_lists" to "1", "object_lists" to "1")
                }
                val putBody = buildJsonObject {
                    put("config", payload)
                    effectiveRevision?.trim()?.takeIf(String::isNotEmpty)?.let { put("expected_revision", it) }
                }
                val result = runCatching {
                    invokeDetailMutation(
                        hubGen = hubGen,
                        connection = connection,
                        expectedRoute = startRoute,
                        expectedSocketGen = startSocketGen,
                        cleanId = putId,
                        targetOwner = putOwner,
                        method = "PUT",
                        pathSegments = listOf("api", "v1", "extensions", putId, "-", "config"),
                        queryParams = queryParams,
                        body = putBody,
                        beforeEnqueueLocked = beforeEnqueueSave,
                        fallbackApiCall = {
                            if (preserveEntries || immediatePath != null) {
                                api.setConfigPreservingEntries(putId, payload, effectiveRevision)
                            } else {
                                api.setConfig(putId, payload, effectiveRevision)
                            }
                        },
                    )
                }
                val err = result.exceptionOrNull()
                if (err is CancellationException) throw err
                if (err is DetailMutationDispatchAbortedException) return@launchTracked
                var shouldRefreshAfterReconnect = false
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || writeSeq != seq) return@launchTracked
                    writeJob = null
                    result.onSuccess { updated ->
                        val resolvedOwner = SpatialAssistantGovernanceModel.normalizeManager(updated.extension.manager) ?: putOwner
                        val canonicalId = updated.extension.id.trim().ifBlank { putId }
                        effectiveMutatedOwner = resolvedOwner
                        val reconnectedSinceStart = reconnectEpoch != startReconnectEpoch
                        val uninstalledSinceStart = wasUninstalledSinceLocked(resolvedOwner, canonicalId, startUninstallEpoch) ||
                            wasUninstalledSinceLocked(resolvedOwner, putId, startUninstallEpoch) ||
                            wasUninstalledSinceLocked(targetOwner, cleanId, startUninstallEpoch) ||
                            (recoveredCanonicalId != null && wasUninstalledSinceLocked(recoveredOwner, recoveredCanonicalId, startUninstallEpoch))
                        if (reconnectedSinceStart || uninstalledSinceStart) {
                            handlePreReconnectMutationSuccessLocked(
                                hubGen = hubGen,
                                cleanId = putId,
                                targetOwner = putOwner,
                                clearSaving = true,
                                clearMutating = false,
                                clearConflict = !uninstalledSinceStart,
                                savedConfigNotice = !uninstalledSinceStart,
                                expectedSavedConfig = if (!uninstalledSinceStart && immediatePath == null) payload else null,
                                expectedSavedImmediatePath = if (!uninstalledSinceStart) immediatePath else null,
                                expectedSavedImmediateValue = if (!uninstalledSinceStart) conflictSnapshot?.immediateValue else null,
                                expectedSavedRevision = if (!uninstalledSinceStart) updated.revision else null,
                            )
                            shouldRefreshAfterReconnect = true
                        } else {
                            effectiveMutatedId = if (immediatePath != null) {
                                applyImmediateFieldSavedLocked(putId, immediatePath, updated, keepEmpty, expectedManager = putOwner, observedAtObsSeq = putStartObsSeq)
                            } else {
                                applyMutatedDetailLocked(
                                    putId,
                                    updated,
                                    notice = SpatialExtensionNoticeKind.ConfigSaved,
                                    clearSaving = true,
                                    clearMutating = false,
                                    savedConfig = true,
                                    expectedManager = putOwner,
                                    observedAtObsSeq = putStartObsSeq,
                                )
                            }
                        }
                    }.onFailure { failure ->
                        val staleContext = reconnectEpoch != startReconnectEpoch ||
                            wasUninstalledSinceLocked(targetOwner, cleanId, startUninstallEpoch) ||
                            wasUninstalledSinceLocked(putOwner, putId, startUninstallEpoch) ||
                            (recoveredCanonicalId != null && wasUninstalledSinceLocked(recoveredOwner, recoveredCanonicalId, startUninstallEpoch)) ||
                            anyExtensionUninstalledOnOwnerSinceLocked(putOwner, startUninstallEpoch)
                        when {
                            failure is ExtensionConfigRejected && !staleContext -> {
                                val drawn = SpatialExtensionsModel.drawnFieldPaths(
                                    state.value.extensions.selectedDetail?.form ?: detailSnapshot.form,
                                )
                                val reason = SpatialExtensionsModel.redactError(failure, state.value.selectedLanguageTag)
                                state.update { current ->
                                    if (failure.field.isNotBlank() && failure.field in drawn) {
                                        current.copy(
                                            extensions = current.extensions.copy(
                                                savingConfig = false,
                                                fieldErrors = mapOf(failure.field to reason),
                                                feedback = null,
                                            ),
                                        )
                                    } else {
                                        val msg = listOf(failure.field, reason).filter(String::isNotBlank).joinToString(": ")
                                        current.copy(
                                            extensions = current.extensions.copy(
                                                savingConfig = false,
                                                fieldErrors = emptyMap(),
                                                feedback = SpatialExtensionFeedback(detail = msg, isError = true),
                                            ),
                                        )
                                    }
                                }
                            }
                            failure is ExtensionSettingsMoved && !staleContext -> {
                                val remoteConfig = failure.currentConfig
                                val remoteRevision = failure.currentRevision
                                val latestLoaded = remoteConfig != null && remoteRevision != null
                                // R57-P2-2: Consume & apply persisted acknowledged saved-config comparison ONLY when
                                // `remoteConfig != null` publishes a reconciled baseline (keeping it intact on a
                                // snapshotless 409 so the subsequent recovery GET can rebase against it!).
                                val persistedForConflict = if (remoteConfig != null) {
                                    consumeComparisonEditsLocked(
                                        id = putId,
                                        targetOwner = putOwner,
                                    )
                                } else {
                                    null
                                }
                                state.update { current ->
                                    val prevDetail = current.extensions.selectedDetail ?: detailSnapshot
                                    val nextDetail = if (remoteConfig != null) {
                                        prevDetail.copy(
                                            config = remoteConfig,
                                            revision = remoteRevision ?: prevDetail.revision,
                                        )
                                    } else {
                                        prevDetail
                                    }
                                    val nextDraft = if (remoteConfig != null) {
                                        val effectiveBase = applySavedComparisonToConfig(prevDetail.config, persistedForConflict)
                                        SpatialExtensionsModel.rebase(
                                            base = effectiveBase,
                                            draft = current.extensions.draftConfig,
                                            fresh = remoteConfig,
                                            keepEmptyArrays = keepEmpty,
                                        )
                                    } else {
                                        current.extensions.draftConfig
                                    }
                                    current.copy(
                                        extensions = current.extensions.copy(
                                            selectedDetail = nextDetail,
                                            draftConfig = nextDraft,
                                            acknowledgedSavedConfig = if (remoteConfig != null) null else current.extensions.acknowledgedSavedConfig,
                                            numberInputs = if (remoteConfig != null) emptyMap() else current.extensions.numberInputs,
                                            savingConfig = false,
                                            fieldErrors = emptyMap(),
                                            configConflict = SpatialExtensionConfigConflict(
                                                extensionId = putId,
                                                latestRevision = remoteRevision,
                                                latestConfig = remoteConfig,
                                                latestLoaded = latestLoaded,
                                                immediatePath = immediatePath,
                                                immediateValue = conflictSnapshot?.immediateValue,
                                            ),
                                            feedback = SpatialExtensionFeedback(
                                                noticeKind = SpatialExtensionNoticeKind.ConfigConflict,
                                                isError = true,
                                            ),
                                        ),
                                    )
                                }
                            }
                            else -> {
                                if ((failure is ExtensionSettingsMoved || failure is ExtensionConfigRejected) && staleContext) {
                                    queueReloadIfSelectedLocked(hubGen, putId, putOwner)
                                    shouldRefreshAfterReconnect = true
                                }
                                state.update { current ->
                                    current.copy(
                                        extensions = current.extensions.copy(
                                            savingConfig = false,
                                            feedback = SpatialExtensionFeedback(
                                                detail = SpatialExtensionsModel.redactError(failure, current.selectedLanguageTag),
                                                isError = true,
                                            ),
                                        ),
                                    )
                                }
                            }
                        }
                    }
                }
                if (shouldRefreshAfterReconnect) {
                    onRequestExtensionsListRefresh(hubGen)
                }
            } finally {
                var pendingReload: PendingDetailReload? = null
                var pendingVerify: PendingAbsenceVerify? = null
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && writeSeq == seq) {
                        writeJob = null
                        if (state.value.extensions.savingConfig) {
                            state.update { it.copy(extensions = it.extensions.copy(savingConfig = false)) }
                        }
                        pendingReload = consumePendingReloadAfterMutationLocked(hubGen, effectiveMutatedId, effectiveMutatedOwner)
                        pendingVerify = consumePendingAbsenceVerifyLocked(hubGen, effectiveMutatedId, effectiveMutatedOwner)
                    }
                }
                pendingReload?.let { req ->
                    openExtension(
                        id = req.extensionId,
                        expectedHubGen = req.hubGen,
                        manager = req.manager,
                        onlyIfSelectedMatch = true,
                        preserveFieldErrorsOnSameExt = req.preserveFieldErrors,
                        expectedSavedConfig = req.expectedSavedConfig,
                        expectedSavedImmediatePath = req.expectedSavedImmediatePath,
                        expectedSavedImmediateValue = req.expectedSavedImmediateValue,
                    )
                }
                if (pendingReload == null) {
                    pendingVerify?.let { v -> launchAbsenceVerification(v.hubGen, v.extensionId, v.manager) }
                }
            }
        }
        var shouldStart = false
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && writeSeq == seq) {
                writeJob = job
                shouldStart = true
            } else {
                job.cancel()
            }
        }
        if (shouldStart) job.start()
    }

    /**
     * Immediately persists a single machine-list switch change via `setConfigPreservingEntries`
     * (`docs/extensions/extensions.md` machine-list immediate save), preserving any unrelated
     * unsaved draft edits and rolling back only [path] if the server rejects the change.
     */
    fun saveConfigFieldImmediately(
        id: String,
        path: List<String>,
        value: JsonElement?,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = id.trim()
        if (cleanId.isEmpty() || path.isEmpty()) return
        val dotted = SpatialExtensionsModel.fieldPath(path)
        val hubGen: Long
        val seq: Long
        val connection: OkHttpHubConnection?
        val startRoute: persona.core.hub.HubRoute?
        val startSocketGen: Long?
        val isDemo: Boolean
        val scope: CoroutineScope
        val api: ExtensionManagement?
        val detailSnapshot: ExtensionDetail
        val effectiveSavedBaseAtStart: JsonObject
        val effectiveSavedRevisionAtStart: String?
        val conflictSnapshot: SpatialExtensionConfigConflict?
        val rollbackValue: JsonElement?
        val targetOwner: String?
        val startReconnectEpoch: Long
        val startUninstallEpoch: Long
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val extState = state.value.extensions
            if (extState.selectedExtensionId != cleanId) return
            val detail = extState.selectedDetail ?: return
            if (detail.readOnly || hasActiveExtensionMutationLocked()) return
            if (invalidateOwnerlessDetailIfConcreteManagerLocked(hubGen)) return
            targetOwner = resolveExtensionManagerLocked(cleanId)
            detailSnapshot = detail
            // R59-P2-5 / R62-P2-2: Build immediate-save payload and expected revision from the unified effective
            // acknowledged saved baseline so an interrupted post-reconnect save whose reconciliation GET fails
            // never reverts either payload OR `expected_revision` back to obsolete `detail`!
            effectiveSavedBaseAtStart = effectiveSavedConfigForSelectedLocked(detail, cleanId, targetOwner)
            effectiveSavedRevisionAtStart = effectiveSavedRevisionForSelectedLocked(
                detail = detail,
                id = cleanId,
                targetOwner = targetOwner,
                conflict = extState.configConflict,
            )
            conflictSnapshot = extState.configConflict
            rollbackValue = SpatialExtensionsModel.valueAt(extState.draftConfig, path)
            connection = activeLiveConnectionLocked()
            startRoute = connection?.route?.value
            startSocketGen = connection?.currentHello?.value?.generation
            isDemo = isDemoLocked()
            startReconnectEpoch = reconnectEpoch
            startUninstallEpoch = extensionUninstallEpochSeq
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemo) null else activeApiLocked(hubGen)
            if (detailJob?.isActive == true || extState.detailLoading) {
                pendingInterruptedReload = PendingDetailReload(
                    hubGen = hubGen,
                    extensionId = cleanId,
                    manager = targetOwner,
                    preserveFieldErrors = true,
                )
            }
            if (absenceVerifyJob?.isActive == true) {
                absenceVerifyJob?.cancel(); absenceVerifyJob = null; absenceVerifySeq++
                pendingAbsenceVerify = PendingAbsenceVerify(hubGen, cleanId, targetOwner)
            }
            detailJob?.cancel(); detailJob = null; detailSeq++
            writeJob?.cancel()
            seq = ++writeSeq
            state.update { current ->
                current.copy(
                    extensions = current.extensions.copy(
                        detailLoading = false,
                        draftConfig = SpatialExtensionsModel.setAt(current.extensions.draftConfig, path, value),
                        fieldErrors = current.extensions.fieldErrors - dotted,
                        savingConfig = true,
                        feedback = null,
                    ),
                )
            }
        }

        var keepEmpty = SpatialExtensionsModel.keepEmptyArrayFields(detailSnapshot.form)

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || writeSeq != seq || state.value.extensions.selectedExtensionId != cleanId) return
                val detail = demoDetailForLocked(cleanId)
                val nextServerConfig = SpatialExtensionsModel.compact(
                    SpatialExtensionsModel.setAt(detail.config, path, value),
                    keepEmpty,
                )
                val updated = detail.copy(
                    config = nextServerConfig,
                    revision = "demo-rev-$cleanId-${demoRevCounter++}",
                )
                demoDetailsById[cleanId] = updated
                applyImmediateFieldSavedLocked(cleanId, path, updated, keepEmpty)
            }
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && writeSeq == seq) {
                    state.update { current ->
                        current.copy(
                            extensions = current.extensions.copy(
                                draftConfig = SpatialExtensionsModel.setAt(current.extensions.draftConfig, path, rollbackValue),
                                savingConfig = false,
                            ),
                        )
                    }
                }
            }
            return
        }

        val job = scope.launchTracked(Dispatchers.IO, start = CoroutineStart.LAZY) {
            var effectiveMutatedId = cleanId
            var effectiveMutatedOwner = targetOwner
            var recoveredCanonicalId: String? = null
            var recoveredOwner: String? = targetOwner
            var rollbackTargetValue: JsonElement? = rollbackValue
            fun rollbackOptimisticImmediateLocked(clearSaving: Boolean = false) {
                if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || writeSeq != seq) return
                val curExt = state.value.extensions
                val activeId = recoveredCanonicalId ?: cleanId
                val matchesSelected = curExt.selectedExtensionId == cleanId || curExt.selectedExtensionId == activeId
                val shouldRollbackDraft = matchesSelected && SpatialExtensionsModel.valueAt(curExt.draftConfig, path) == value
                if (shouldRollbackDraft || clearSaving) {
                    state.update { current ->
                        val prev = current.extensions
                        current.copy(
                            extensions = prev.copy(
                                draftConfig = if (shouldRollbackDraft) {
                                    SpatialExtensionsModel.setAt(prev.draftConfig, path, rollbackTargetValue)
                                } else {
                                    prev.draftConfig
                                },
                                // R60-P1-2: Atomically drop obsolete immediate replay metadata on rollback!
                                configConflict = if (shouldRollbackDraft) {
                                    prev.configConflict?.copy(immediatePath = null, immediateValue = null)
                                } else {
                                    prev.configConflict
                                },
                                savingConfig = if (clearSaving) false else prev.savingConfig,
                            ),
                        )
                    }
                }
            }
            try {
                // R60-P2-6 / R62-P2-2: Derive BOTH `savedBase` and `expectedRevision` from the unified effective baseline!
                var savedBase = effectiveSavedBaseAtStart
                var expectedRevision = effectiveSavedRevisionAtStart
                val initialGate = synchronized(hubStorageLock) {
                    val g = evaluateDetailDispatchGateLocked(
                        hubGen = hubGen,
                        connection = connection,
                        targetOwner = targetOwner,
                        seqValid = writeSeq == seq,
                        startReconnectEpoch = startReconnectEpoch,
                        cleanId = cleanId,
                        startUninstallEpoch = startUninstallEpoch,
                    )
                    if (g != DetailDispatchGate.Allow) rollbackOptimisticImmediateLocked(clearSaving = g != DetailDispatchGate.RecoverableFailure)
                    if (g == DetailDispatchGate.RecoverableFailure) {
                        writeJob = null
                        state.update { current ->
                            current.copy(
                                extensions = current.extensions.copy(
                                    savingConfig = false,
                                    feedback = SpatialExtensionFeedback(
                                        detail = SpatialExtensionsModel.redactError(HubFailure(HubError.NoNetwork), current.selectedLanguageTag),
                                        isError = true,
                                    ),
                                ),
                            )
                        }
                    }
                    g
                }
                if (initialGate != DetailDispatchGate.Allow) return@launchTracked
                if (conflictSnapshot != null && !conflictSnapshot.latestLoaded) {
                    val recoveryGetStartObsSeq = synchronized(hubStorageLock) {
                        defaultManagerDiscovery?.nextLiveObservationSeqLocked(hubGen) ?: 0L
                    }
                    val freshResult = runCatching {
                        withContext(requestManagerContext(targetOwner)) {
                            api.extension(cleanId)
                        }
                    }
                    val freshErr = freshResult.exceptionOrNull()
                    if (freshErr is CancellationException) throw freshErr
                    val fresh = freshResult.getOrElse { failure ->
                        synchronized(hubStorageLock) {
                            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && writeSeq == seq) {
                                writeJob = null
                                if (reconnectEpoch != startReconnectEpoch) {
                                    queueReloadIfSelectedLocked(hubGen, cleanId, targetOwner)
                                }
                                state.update { current ->
                                    current.copy(
                                        extensions = current.extensions.copy(
                                            draftConfig = SpatialExtensionsModel.setAt(current.extensions.draftConfig, path, rollbackTargetValue),
                                            configConflict = current.extensions.configConflict?.copy(
                                                immediatePath = null,
                                                immediateValue = null,
                                            ),
                                            savingConfig = false,
                                            feedback = SpatialExtensionFeedback(
                                                detail = SpatialExtensionsModel.redactError(failure, current.selectedLanguageTag),
                                                isError = true,
                                            ),
                                        ),
                                    )
                                }
                            }
                        }
                        return@launchTracked
                    }
                    // R54-P1-2 / R59-P2-6 / R60-P2-8: Route immediate-field recovery GET through full canonicalization,
                    // parity/alias update, cascade reconciliation, fresh schema `keepEmpty` recomputation, `readOnly`
                    // check, positive observation, and pack declaration notification!
                    var recoveredReadOnly = false
                    val freshOk = synchronized(hubStorageLock) {
                        val freshOwner = SpatialAssistantGovernanceModel.normalizeManager(fresh.extension.manager) ?: targetOwner
                        val freshCanonical = fresh.extension.id.trim().ifBlank { cleanId }
                        recoveredCanonicalId = freshCanonical
                        recoveredOwner = freshOwner
                        val g = evaluateDetailDispatchGateLocked(
                            hubGen = hubGen,
                            connection = connection,
                            targetOwner = targetOwner,
                            seqValid = writeSeq == seq,
                            startReconnectEpoch = startReconnectEpoch,
                            cleanId = cleanId,
                            startUninstallEpoch = startUninstallEpoch,
                            extraCheckId = freshCanonical,
                            extraCheckOwner = freshOwner,
                        )
                        if (g != DetailDispatchGate.Allow) rollbackOptimisticImmediateLocked(clearSaving = g != DetailDispatchGate.RecoverableFailure)
                        if (g == DetailDispatchGate.RecoverableFailure) {
                            writeJob = null
                            state.update { current ->
                                current.copy(
                                    extensions = current.extensions.copy(
                                        savingConfig = false,
                                        feedback = SpatialExtensionFeedback(
                                            detail = SpatialExtensionsModel.redactError(HubFailure(HubError.NoNetwork), current.selectedLanguageTag),
                                            isError = true,
                                        ),
                                    ),
                                )
                            }
                        }
                        if (g == DetailDispatchGate.Allow) {
                            val persistedForRecovery = consumeComparisonEditsLocked(id = cleanId, targetOwner = freshOwner)
                            val effectiveRecoveryBase = applySavedComparisonToConfig(detailSnapshot.config, persistedForRecovery)
                            val stampedFresh = if (fresh.extension.manager.isNullOrBlank() && freshOwner != null) {
                                fresh.copy(extension = fresh.extension.copy(manager = freshOwner))
                            } else {
                                fresh
                            }
                            keepEmpty = SpatialExtensionsModel.keepEmptyArrayFields(stampedFresh.form)
                            if (recoveryGetStartObsSeq > 0L) {
                                defaultManagerDiscovery?.recordPositiveExtensionObservationLocked(
                                    currentHubGen = hubGen,
                                    owner = freshOwner,
                                    extensionId = freshCanonical,
                                    obsSeq = recoveryGetStartObsSeq,
                                )
                            }
                            rollbackTargetValue = SpatialExtensionsModel.valueAt(stampedFresh.config, path)
                            recoveredReadOnly = stampedFresh.readOnly
                            migratePendingAfterCanonicalizationLocked(cleanId, freshCanonical, freshOwner)
                            effectiveMutatedId = freshCanonical
                            effectiveMutatedOwner = freshOwner
                            if (recoveredReadOnly) writeJob = null
                            onExtensionRowMutatedLocked(currentGenLocked())
                            defaultManagerDiscovery?.notifyExtensionDetailPackDeclarationLocked(
                                currentHubGen = hubGen,
                                owner = freshOwner,
                                requestedExtensionId = cleanId,
                                canonicalExtensionId = freshCanonical,
                                declaredPackMemberIds = stampedFresh.extensionPack.mapNotNull { it.id.trim().takeIf(String::isNotEmpty) }.toSet(),
                            )
                            state.update { current ->
                                val prev = current.extensions
                                val bothExactInstalled = freshCanonical != cleanId &&
                                    current.hubParity.extensions.any {
                                        it.id == cleanId && (freshOwner == null || SpatialAssistantGovernanceModel.normalizeManager(it.manager) == freshOwner)
                                    } &&
                                    current.hubParity.extensions.any {
                                        it.id == freshCanonical && (freshOwner == null || SpatialAssistantGovernanceModel.normalizeManager(it.manager) == freshOwner)
                                    }
                                val updatedParity = updatedHubParity(
                                    parity = current.hubParity,
                                    updated = stampedFresh.extension,
                                    targetOwner = freshOwner,
                                    replacedAliasId = cleanId.takeIf { it != freshCanonical && !bothExactInstalled },
                                )
                                val nextAliases = if (freshCanonical != cleanId && !bothExactInstalled) {
                                    prev.renamedAliases + ((freshOwner to cleanId) to freshCanonical)
                                } else {
                                    prev.renamedAliases.filterKeys { (aliasOwner, aliasId) ->
                                        !(aliasId == cleanId && SpatialAssistantGovernanceModel.normalizeManager(aliasOwner) == freshOwner)
                                    }
                                }
                                // R61-P2-6: Preserve unrelated draft edits via rebase even when fresh detail becomes
                                // read-only, reverting ONLY the rejected immediate field to `rollbackTargetValue`!
                                val draftWithoutOptimistic = SpatialExtensionsModel.setAt(prev.draftConfig, path, rollbackValue)
                                val rebasedWithoutImmediate = SpatialExtensionsModel.rebase(
                                    base = effectiveRecoveryBase,
                                    draft = draftWithoutOptimistic,
                                    fresh = stampedFresh.config,
                                    keepEmptyArrays = keepEmpty,
                                )
                                val rebasedDraft = if (recoveredReadOnly) {
                                    SpatialExtensionsModel.setAt(rebasedWithoutImmediate, path, rollbackTargetValue)
                                } else {
                                    SpatialExtensionsModel.setAt(rebasedWithoutImmediate, path, value)
                                }
                                val nextCascade = reconcilePendingCascadeForDetailLocked(
                                    prevPending = prev.pendingCascade,
                                    requestedId = cleanId,
                                    prevOwner = prev.selectedDetail?.extension?.manager ?: prev.selectedExtensionManager,
                                    detail = stampedFresh,
                                    targetOwner = freshOwner,
                                )
                                current.copy(
                                    hubParity = updatedParity,
                                    extensions = prev.copy(
                                        selectedExtensionId = freshCanonical,
                                        selectedExtensionManager = freshOwner ?: prev.selectedExtensionManager,
                                        selectedDetail = stampedFresh,
                                        draftConfig = rebasedDraft,
                                        acknowledgedSavedConfig = null,
                                        numberInputs = prev.numberInputs.filterKeys { it in prev.numberErrors },
                                        numberErrors = prev.numberErrors,
                                        fieldErrors = prev.fieldErrors,
                                        savingConfig = if (recoveredReadOnly) false else prev.savingConfig,
                                        pendingCascade = nextCascade,
                                        renamedAliases = nextAliases,
                                        configConflict = SpatialExtensionConfigConflict(
                                            extensionId = freshCanonical,
                                            latestRevision = stampedFresh.revision,
                                            latestConfig = stampedFresh.config,
                                            latestLoaded = true,
                                            immediatePath = if (recoveredReadOnly) null else path,
                                            immediateValue = if (recoveredReadOnly) null else value,
                                        ),
                                        feedback = if (recoveredReadOnly) {
                                            SpatialExtensionFeedback(noticeKind = SpatialExtensionNoticeKind.ReadOnly, isError = true)
                                        } else {
                                            prev.feedback
                                        },
                                    ),
                                )
                            }
                        }
                        g == DetailDispatchGate.Allow && !recoveredReadOnly
                    }
                    if (!freshOk) return@launchTracked
                    savedBase = fresh.config
                    expectedRevision = fresh.revision
                }

                val putId = recoveredCanonicalId ?: cleanId
                val putOwner = recoveredOwner ?: targetOwner
                val putStartObsSeq = synchronized(hubStorageLock) {
                    defaultManagerDiscovery?.nextLiveObservationSeqLocked(hubGen) ?: 0L
                }
                val payload = SpatialExtensionsModel.compact(
                    SpatialExtensionsModel.setAt(savedBase, path, value),
                    keepEmpty,
                )
                val beforeEnqueueImmediate: () -> DetailDispatchGate = {
                    evaluateDetailDispatchGateLocked(
                        hubGen = hubGen,
                        connection = connection,
                        targetOwner = putOwner,
                        seqValid = writeSeq == seq,
                        startReconnectEpoch = startReconnectEpoch,
                        cleanId = putId,
                        startUninstallEpoch = startUninstallEpoch,
                        extraCheckId = cleanId.takeIf { it != putId },
                        extraCheckOwner = targetOwner,
                    )
                }
                val putBody = buildJsonObject {
                    put("config", payload)
                    expectedRevision?.trim()?.takeIf(String::isNotEmpty)?.let { put("expected_revision", it) }
                }
                val result = runCatching {
                    invokeDetailMutation(
                        hubGen = hubGen,
                        connection = connection,
                        expectedRoute = startRoute,
                        expectedSocketGen = startSocketGen,
                        cleanId = putId,
                        targetOwner = putOwner,
                        method = "PUT",
                        pathSegments = listOf("api", "v1", "extensions", putId, "-", "config"),
                        queryParams = listOf("entry_lists" to "1", "object_lists" to "1", "preserve_entries" to "1"),
                        body = putBody,
                        beforeEnqueueLocked = beforeEnqueueImmediate,
                        fallbackApiCall = { api.setConfigPreservingEntries(putId, payload, expectedRevision) },
                    )
                }
                val err = result.exceptionOrNull()
                if (err is CancellationException) throw err
                if (err is DetailMutationDispatchAbortedException) {
                    synchronized(hubStorageLock) { rollbackOptimisticImmediateLocked(clearSaving = true) }
                    return@launchTracked
                }
                var shouldRefreshAfterReconnect = false
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || writeSeq != seq) return@launchTracked
                    writeJob = null
                    result.onSuccess { updated ->
                        val resolvedOwner = SpatialAssistantGovernanceModel.normalizeManager(updated.extension.manager) ?: putOwner
                        val canonicalId = updated.extension.id.trim().ifBlank { putId }
                        effectiveMutatedOwner = resolvedOwner
                        val reconnectedSinceStart = reconnectEpoch != startReconnectEpoch
                        val uninstalledSinceStart = wasUninstalledSinceLocked(resolvedOwner, canonicalId, startUninstallEpoch) ||
                            wasUninstalledSinceLocked(resolvedOwner, putId, startUninstallEpoch) ||
                            wasUninstalledSinceLocked(targetOwner, cleanId, startUninstallEpoch) ||
                            (recoveredCanonicalId != null && wasUninstalledSinceLocked(recoveredOwner, recoveredCanonicalId, startUninstallEpoch))
                        if (reconnectedSinceStart || uninstalledSinceStart) {
                            val liveConflict = state.value.extensions.configConflict
                            handlePreReconnectMutationSuccessLocked(
                                hubGen = hubGen,
                                cleanId = putId,
                                targetOwner = putOwner,
                                clearSaving = true,
                                clearMutating = false,
                                clearConflict = !uninstalledSinceStart && (
                                    conflictSnapshot?.immediatePath != null ||
                                        liveConflict?.immediatePath != null
                                    ),
                                savedConfigNotice = !uninstalledSinceStart,
                                expectedSavedImmediatePath = if (!uninstalledSinceStart) path else null,
                                expectedSavedImmediateValue = if (!uninstalledSinceStart) value else null,
                                expectedSavedRevision = if (!uninstalledSinceStart) updated.revision else null,
                                rollbackImmediatePath = if (uninstalledSinceStart) path else null,
                                rollbackImmediateValue = if (uninstalledSinceStart) rollbackTargetValue else null,
                            )
                            shouldRefreshAfterReconnect = true
                        } else {
                            effectiveMutatedId = applyImmediateFieldSavedLocked(
                                putId,
                                path,
                                updated,
                                keepEmpty,
                                expectedManager = putOwner,
                                observedAtObsSeq = putStartObsSeq,
                            )
                        }
                    }.onFailure { failure ->
                        val staleContext = reconnectEpoch != startReconnectEpoch ||
                            wasUninstalledSinceLocked(targetOwner, cleanId, startUninstallEpoch) ||
                            wasUninstalledSinceLocked(putOwner, putId, startUninstallEpoch) ||
                            (recoveredCanonicalId != null && wasUninstalledSinceLocked(recoveredOwner, recoveredCanonicalId, startUninstallEpoch)) ||
                            anyExtensionUninstalledOnOwnerSinceLocked(putOwner, startUninstallEpoch)
                        if (failure is ExtensionSettingsMoved && !staleContext) {
                            val remoteConfig = failure.currentConfig
                            val remoteRevision = failure.currentRevision
                            val latestLoaded = remoteConfig != null && remoteRevision != null
                            // R57-P2-2: Consume & apply persisted acknowledged saved-config comparison ONLY when
                            // `remoteConfig != null` publishes the reconciled baseline!
                            val persistedForConflict = if (remoteConfig != null) {
                                consumeComparisonEditsLocked(id = putId, targetOwner = putOwner)
                            } else {
                                null
                            }
                            state.update { current ->
                                val prevDetail = current.extensions.selectedDetail ?: detailSnapshot
                                val nextDetail = if (remoteConfig != null) {
                                    prevDetail.copy(
                                        config = remoteConfig,
                                        revision = remoteRevision ?: prevDetail.revision,
                                    )
                                } else {
                                    prevDetail
                                }
                                val nextDraft = if (remoteConfig != null) {
                                    val effectiveBase = applySavedComparisonToConfig(prevDetail.config, persistedForConflict)
                                    val rebased = SpatialExtensionsModel.rebase(
                                        base = effectiveBase,
                                        draft = current.extensions.draftConfig,
                                        fresh = remoteConfig,
                                        keepEmptyArrays = keepEmpty,
                                    )
                                    SpatialExtensionsModel.setAt(rebased, path, value)
                                } else {
                                    current.extensions.draftConfig
                                }
                                current.copy(
                                    extensions = current.extensions.copy(
                                        selectedDetail = nextDetail,
                                        draftConfig = nextDraft,
                                        acknowledgedSavedConfig = if (remoteConfig != null) null else current.extensions.acknowledgedSavedConfig,
                                        numberInputs = if (remoteConfig != null) {
                                            current.extensions.numberInputs.filterKeys { it in current.extensions.numberErrors }
                                        } else {
                                            current.extensions.numberInputs
                                        },
                                        savingConfig = false,
                                        fieldErrors = emptyMap(),
                                        configConflict = SpatialExtensionConfigConflict(
                                            extensionId = putId,
                                            latestRevision = remoteRevision,
                                            latestConfig = remoteConfig,
                                            latestLoaded = latestLoaded,
                                            immediatePath = path,
                                            immediateValue = value,
                                        ),
                                        feedback = SpatialExtensionFeedback(
                                            noticeKind = SpatialExtensionNoticeKind.ConfigConflict,
                                            isError = true,
                                        ),
                                    ),
                                )
                            }
                        } else {
                            if (failure is ExtensionSettingsMoved && staleContext) {
                                queueReloadIfSelectedLocked(hubGen, putId, putOwner)
                                shouldRefreshAfterReconnect = true
                            }
                            val reason = SpatialExtensionsModel.redactError(failure, state.value.selectedLanguageTag)
                            state.update { current ->
                                current.copy(
                                    extensions = current.extensions.copy(
                                        draftConfig = SpatialExtensionsModel.setAt(current.extensions.draftConfig, path, rollbackTargetValue),
                                        // R60-P1-2: Rolling back the immediate edit must drop its replay metadata so
                                        // subsequent Apply Draft submits strictly the visible draft!
                                        configConflict = current.extensions.configConflict?.copy(
                                            immediatePath = null,
                                            immediateValue = null,
                                        ),
                                        savingConfig = false,
                                        feedback = SpatialExtensionFeedback(detail = reason, isError = true),
                                    ),
                                )
                            }
                        }
                    }
                }
                if (shouldRefreshAfterReconnect) {
                    onRequestExtensionsListRefresh(hubGen)
                }
            } finally {
                var pendingReload: PendingDetailReload? = null
                var pendingVerify: PendingAbsenceVerify? = null
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && writeSeq == seq) {
                        writeJob = null
                        if (state.value.extensions.savingConfig) {
                            // R60-P2-7: Restore recovered `rollbackTargetValue` (never obsolete pre-recovery value)
                            // and drop replay metadata atomically!
                            rollbackOptimisticImmediateLocked(clearSaving = true)
                        }
                        pendingReload = consumePendingReloadAfterMutationLocked(hubGen, effectiveMutatedId, effectiveMutatedOwner)
                        pendingVerify = consumePendingAbsenceVerifyLocked(hubGen, effectiveMutatedId, effectiveMutatedOwner)
                    }
                }
                pendingReload?.let { req ->
                    openExtension(
                        id = req.extensionId,
                        expectedHubGen = req.hubGen,
                        manager = req.manager,
                        onlyIfSelectedMatch = true,
                        preserveFieldErrorsOnSameExt = req.preserveFieldErrors,
                        expectedSavedConfig = req.expectedSavedConfig,
                        expectedSavedImmediatePath = req.expectedSavedImmediatePath,
                        expectedSavedImmediateValue = req.expectedSavedImmediateValue,
                    )
                }
                if (pendingReload == null) {
                    pendingVerify?.let { v -> launchAbsenceVerification(v.hubGen, v.extensionId, v.manager) }
                }
            }
        }
        var shouldStart = false
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && writeSeq == seq) {
                writeJob = job
                shouldStart = true
            } else {
                job.cancel()
            }
        }
        if (shouldStart) job.start()
    }

    private fun applyImmediateFieldSavedLocked(
        id: String,
        path: List<String>,
        rawUpdated: ExtensionDetail,
        keepEmpty: Set<String>,
        expectedManager: String? = null,
        observedAtObsSeq: Long = 0L,
    ): String {
        pendingInterruptedReload = null
        val persistedForImmediate = consumeComparisonEditsLocked(
            id = id,
            targetOwner = SpatialAssistantGovernanceModel.normalizeManager(
                rawUpdated.extension.manager ?: expectedManager ?: state.value.extensions.selectedExtensionManager,
            ),
        )
        var resolvedCanonicalId = id
        var publishedOwner: String? = null
        var publishedPackMembers: Set<String> = emptySet()
        state.update { current ->
            val targetOwner = SpatialAssistantGovernanceModel.normalizeManager(rawUpdated.extension.manager)
                ?: SpatialAssistantGovernanceModel.normalizeManager(expectedManager)
                ?: SpatialAssistantGovernanceModel.normalizeManager(
                    current.extensions.selectedExtensionManager.takeIf { current.extensions.selectedExtensionId == id },
                )
                ?: SpatialAssistantGovernanceModel.normalizeManager(
                    current.extensions.selectedDetail?.extension?.manager?.takeIf { current.extensions.selectedExtensionId == id },
                )
            val stampedExtension = if (rawUpdated.extension.manager.isNullOrBlank() && targetOwner != null) {
                rawUpdated.extension.copy(manager = targetOwner)
            } else {
                rawUpdated.extension
            }
            val updated = if (stampedExtension !== rawUpdated.extension) {
                rawUpdated.copy(extension = stampedExtension)
            } else {
                rawUpdated
            }
            val canonicalId = updated.extension.id.trim().ifBlank { id }
            resolvedCanonicalId = canonicalId
            publishedOwner = targetOwner
            publishedPackMembers = updated.extensionPack.mapNotNull { it.id.trim().takeIf(String::isNotEmpty) }.toSet()
            migratePendingAfterCanonicalizationLocked(id, canonicalId, targetOwner)
            val bothExactInstalled = canonicalId != id &&
                current.hubParity.extensions.any {
                    it.id == id && (targetOwner == null || SpatialAssistantGovernanceModel.normalizeManager(it.manager) == targetOwner)
                } &&
                current.hubParity.extensions.any {
                    it.id == canonicalId && (targetOwner == null || SpatialAssistantGovernanceModel.normalizeManager(it.manager) == targetOwner)
                }
            val updatedParity = updatedHubParity(
                parity = current.hubParity,
                updated = updated.extension,
                targetOwner = targetOwner,
                replacedAliasId = id.takeIf { it != canonicalId && !bothExactInstalled },
            )
            // R43-P2-11: Advance extension row mutation ordering on immediate field saves (matching applyExtensionDetailLocked)
            // so an older in-flight Parity listing cannot overwrite this confirmed configuration update!
            onExtensionRowMutatedLocked(currentGenLocked())
            if (current.extensions.selectedExtensionId != id) {
                return@update current.copy(
                    hubParity = updatedParity,
                    extensions = current.extensions.copy(savingConfig = false),
                )
            }
            val prev = current.extensions
            val prevDetail = prev.selectedDetail
            val effectiveBaseConfig = prevDetail?.let { applySavedComparisonToConfig(it.config, persistedForImmediate) }
            val confirmedAtPath = SpatialExtensionsModel.valueAt(updated.config, path)
            val rebased = if (effectiveBaseConfig != null) {
                SpatialExtensionsModel.rebase(effectiveBaseConfig, prev.draftConfig, updated.config, keepEmpty)
            } else {
                prev.draftConfig
            }
            val mergedDraft = SpatialExtensionsModel.setAt(rebased, path, confirmedAtPath)
            val keepOtherEdits = SpatialExtensionsModel.compact(mergedDraft, keepEmpty) !=
                SpatialExtensionsModel.compact(updated.config, keepEmpty) || prev.numberErrors.isNotEmpty()
            val nextDraft = if (keepOtherEdits) mergedDraft else updated.config
            val nextConflict = when {
                prev.configConflict == null -> null
                prev.configConflict.immediatePath != null -> null
                keepOtherEdits -> prev.configConflict.copy(
                    extensionId = canonicalId,
                    latestRevision = updated.revision,
                    latestConfig = updated.config,
                    latestLoaded = true,
                )
                else -> null
            }
            val nextPendingCascade = reconcilePendingCascadeForDetailLocked(
                prevPending = prev.pendingCascade,
                requestedId = id,
                prevOwner = prev.selectedDetail?.extension?.manager ?: prev.selectedExtensionManager,
                detail = updated,
                targetOwner = targetOwner,
            )
            current.copy(
                hubParity = updatedParity,
                extensions = prev.copy(
                    selectedExtensionId = canonicalId,
                    selectedDetail = updated,
                    draftConfig = nextDraft,
                    acknowledgedSavedConfig = null,
                    numberInputs = if (keepOtherEdits) prev.numberInputs else emptyMap(),
                    numberErrors = if (keepOtherEdits) prev.numberErrors else emptyMap(),
                    fieldErrors = emptyMap(),
                    configConflict = nextConflict,
                    pendingCascade = nextPendingCascade,
                    savingConfig = false,
                    configSaveEpoch = if (!keepOtherEdits) prev.configSaveEpoch + 1L else prev.configSaveEpoch,
                    renamedAliases = if (canonicalId != id && !bothExactInstalled) {
                        prev.renamedAliases + ((targetOwner to id) to canonicalId)
                    } else {
                        prev.renamedAliases.filterKeys { (aliasOwner, aliasId) ->
                            !(aliasId == id && SpatialAssistantGovernanceModel.normalizeManager(aliasOwner) == targetOwner)
                        }
                    },
                    feedback = SpatialExtensionFeedback(noticeKind = SpatialExtensionNoticeKind.ConfigSaved),
                ),
            )
        }
        val hubGenNow = currentGenLocked()
        if (observedAtObsSeq > 0L) {
            defaultManagerDiscovery?.recordPositiveExtensionObservationLocked(hubGenNow, publishedOwner, resolvedCanonicalId, observedAtObsSeq)
        }
        defaultManagerDiscovery?.notifyExtensionDetailPackDeclarationLocked(
            currentHubGen = hubGenNow,
            owner = publishedOwner,
            requestedExtensionId = id,
            canonicalExtensionId = resolvedCanonicalId,
            declaredPackMemberIds = publishedPackMembers,
        )
        return resolvedCanonicalId
    }

    /** Discards the unsaved draft after `409 settings_moved` and loads the latest server config cleanly. */
    fun discardConflictDraftAndLoadLatest(id: String, expectedHubGen: Long? = null) {
        val cleanId = id.trim()
        if (cleanId.isEmpty()) return
        val selectedMgr: String?
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            val extState = state.value.extensions
            if (extState.selectedExtensionId != cleanId) return
            if (hasActiveExtensionMutationLocked()) return
            selectedMgr = resolveExtensionManagerLocked(cleanId)
            // R58-F7: Reset draft to the effective acknowledged baseline (NEVER obsolete `selectedDetail.config`!)
            // and force-follow the fresh server configuration on reload unless the user starts a brand-new edit!
            val baselineConfig = extState.selectedDetail?.let { detail ->
                effectiveSavedConfigForSelectedLocked(detail, cleanId, selectedMgr)
            } ?: JsonObject(emptyMap())
            state.update { current ->
                current.copy(
                    extensions = current.extensions.copy(
                        configConflict = null,
                        fieldErrors = emptyMap(),
                        numberInputs = emptyMap(),
                        numberErrors = emptyMap(),
                        draftConfig = baselineConfig,
                        feedback = null,
                    ),
                )
            }
        }
        openExtension(cleanId, expectedHubGen = expectedHubGen, manager = selectedMgr, forceFollowServer = true)
    }

    // ---- Write-Only Secrets (`setSecret`, `setSecretReference`, `clearSecret`) ----

    fun setSecret(
        id: String,
        name: String,
        value: String,
        isReference: Boolean = false,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = id.trim()
        val cleanName = name.trim()
        val cleanValue = value.trim()
        if (cleanId.isEmpty() || cleanName.isEmpty() || cleanValue.isEmpty()) return
        val hubGen: Long
        val opSeq: Long
        val connection: OkHttpHubConnection?
        val startRoute: persona.core.hub.HubRoute?
        val startSocketGen: Long?
        val isDemo: Boolean
        val scope: CoroutineScope
        val api: ExtensionManagement?
        val targetOwner: String?
        val startReconnectEpoch: Long
        val startUninstallEpoch: Long
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val extState = state.value.extensions
            if (extState.selectedExtensionId != cleanId) return
            val detail = extState.selectedDetail ?: return
            if (detail.readOnly || hasActiveExtensionMutationLocked()) return
            if (invalidateOwnerlessDetailIfConcreteManagerLocked(hubGen)) return
            targetOwner = resolveExtensionManagerLocked(cleanId)
            connection = activeLiveConnectionLocked()
            startRoute = connection?.route?.value
            startSocketGen = connection?.currentHello?.value?.generation
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemo) null else activeApiLocked(hubGen)
            startReconnectEpoch = reconnectEpoch
            startUninstallEpoch = extensionUninstallEpochSeq
            if (detailJob?.isActive == true || extState.detailLoading) {
                pendingInterruptedReload = PendingDetailReload(
                    hubGen = hubGen,
                    extensionId = cleanId,
                    manager = targetOwner,
                    preserveFieldErrors = true,
                )
            }
            if (absenceVerifyJob?.isActive == true) {
                absenceVerifyJob?.cancel(); absenceVerifyJob = null; absenceVerifySeq++
                pendingAbsenceVerify = PendingAbsenceVerify(hubGen, cleanId, targetOwner)
            }
            detailJob?.cancel(); detailJob = null; detailSeq++
            opSeq = ++keyedOpSeq
            secretSeqs[cleanName] = opSeq
            state.update {
                it.copy(
                    extensions = it.extensions.copy(
                        detailLoading = false,
                        mutatingSecretNames = it.extensions.mutatingSecretNames + cleanName,
                        feedback = null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || secretSeqs[cleanName] != opSeq || state.value.extensions.selectedExtensionId != cleanId) return
                secretSeqs.remove(cleanName)
                val detail = demoDetailForLocked(cleanId)
                val hintLast4 = if (isReference) null else cleanValue.takeLast(4).takeIf { cleanValue.length >= 4 }
                val updatedSecrets = detail.secrets.map { s ->
                    if (s.name == cleanName) {
                        s.copy(
                            set = true,
                            hint = hintLast4,
                            reference = if (isReference) persona.core.contracts.api.SecretReference(reference = cleanValue) else null,
                        )
                    } else {
                        s
                    }
                }
                val stillNeedsSetup = updatedSecrets.any { it.required == true && !it.set && it.reference == null }
                val nextExt = if (!stillNeedsSetup && detail.extension.status == "needs_setup") {
                    detail.extension.copy(status = "running", enabled = true, needsSetup = emptyList())
                } else {
                    detail.extension
                }
                val updated = detail.copy(extension = nextExt, secrets = updatedSecrets)
                demoDetailsById[cleanId] = updated
                applyMutatedDetailLocked(
                    cleanId,
                    updated,
                    notice = SpatialExtensionNoticeKind.SecretSaved,
                    clearSaving = false,
                    clearMutating = false,
                    clearSecretName = cleanName,
                    bumpSecretEpoch = true,
                )
            }
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && secretSeqs[cleanName] == opSeq) {
                    secretSeqs.remove(cleanName)
                    state.update {
                        it.copy(extensions = it.extensions.copy(mutatingSecretNames = it.extensions.mutatingSecretNames - cleanName))
                    }
                }
            }
            return
        }

        val job = scope.launchTracked(Dispatchers.IO, start = CoroutineStart.LAZY) {
            var completedNormally = false
            var effectiveMutatedId = cleanId
            try {
                val startObsSeq = synchronized(hubStorageLock) {
                    defaultManagerDiscovery?.nextLiveObservationSeqLocked(hubGen) ?: 0L
                }
                val beforeEnqueue: () -> DetailDispatchGate = {
                    evaluateDetailDispatchGateLocked(
                        hubGen = hubGen,
                        connection = connection,
                        targetOwner = targetOwner,
                        seqValid = secretSeqs[cleanName] == opSeq,
                        startReconnectEpoch = startReconnectEpoch,
                        cleanId = cleanId,
                        startUninstallEpoch = startUninstallEpoch,
                    )
                }
                val result = runCatching {
                    invokeDetailMutation(
                        hubGen = hubGen,
                        connection = connection,
                        expectedRoute = startRoute,
                        expectedSocketGen = startSocketGen,
                        cleanId = cleanId,
                        targetOwner = targetOwner,
                        method = "PUT",
                        pathSegments = listOf("api", "v1", "extensions", cleanId, "-", "secrets", cleanName),
                        body = buildJsonObject {
                            if (isReference) put("reference", cleanValue) else put("value", cleanValue)
                        },
                        beforeEnqueueLocked = beforeEnqueue,
                        fallbackApiCall = {
                            if (isReference) api.setSecretReference(cleanId, cleanName, cleanValue)
                            else api.setSecret(cleanId, cleanName, cleanValue)
                        },
                    )
                }
                val err = result.exceptionOrNull()
                if (err is CancellationException) throw err
                if (err is DetailMutationDispatchAbortedException) return@launchTracked
                var shouldRefreshAfterReconnect = false
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || secretSeqs[cleanName] != opSeq) return@launchTracked
                    completedNormally = true
                    secretJobs.remove(cleanName)
                    secretSeqs.remove(cleanName)
                    result.onSuccess { updated ->
                        val resolvedOwner = SpatialAssistantGovernanceModel.normalizeManager(updated.extension.manager) ?: targetOwner
                        val canonicalId = updated.extension.id.trim().ifBlank { cleanId }
                        val reconnectedSinceStart = reconnectEpoch != startReconnectEpoch
                        val uninstalledSinceStart = wasUninstalledSinceLocked(resolvedOwner, canonicalId, startUninstallEpoch) ||
                            wasUninstalledSinceLocked(resolvedOwner, cleanId, startUninstallEpoch)
                        if (reconnectedSinceStart || uninstalledSinceStart) {
                            // R53-P2-8: Advance `secretSaveEpoch` on post-reconnect/post-uninstall secret save success
                            // so the open secret editor clears & hides the revealed plaintext immediately!
                            handlePreReconnectMutationSuccessLocked(
                                hubGen = hubGen,
                                cleanId = cleanId,
                                targetOwner = targetOwner,
                                clearSaving = false,
                                clearMutating = false,
                                clearSecretName = cleanName,
                                bumpSecretEpoch = true,
                            )
                            shouldRefreshAfterReconnect = true
                        } else {
                            effectiveMutatedId = applyMutatedDetailLocked(
                                cleanId,
                                updated,
                                notice = SpatialExtensionNoticeKind.SecretSaved,
                                clearSaving = false,
                                clearMutating = false,
                                clearSecretName = cleanName,
                                bumpSecretEpoch = true,
                                expectedManager = targetOwner,
                                observedAtObsSeq = startObsSeq,
                            )
                        }
                    }.onFailure { failure ->
                        val unsupported = isRouteUnsupported(failure)
                        state.update { current ->
                            current.copy(
                                extensions = current.extensions.copy(
                                    mutatingSecretNames = current.extensions.mutatingSecretNames - cleanName,
                                    feedback = SpatialExtensionFeedback(
                                        noticeKind = if (unsupported) SpatialExtensionNoticeKind.Unsupported else null,
                                        detail = if (unsupported) null else SpatialExtensionsModel.redactError(failure, current.selectedLanguageTag),
                                        isError = true,
                                    ),
                                ),
                            )
                        }
                    }
                }
                if (shouldRefreshAfterReconnect) {
                    onRequestExtensionsListRefresh(hubGen)
                }
            } finally {
                var pendingReload: PendingDetailReload? = null
                var pendingVerify: PendingAbsenceVerify? = null
                synchronized(hubStorageLock) {
                    val seqStillOwned = currentGenLocked() == hubGen &&
                        activeLiveConnectionLocked() === connection &&
                        secretSeqs[cleanName] == opSeq
                    if (seqStillOwned) {
                        secretJobs.remove(cleanName)
                        secretSeqs.remove(cleanName)
                        if (cleanName in state.value.extensions.mutatingSecretNames) {
                            state.update {
                                it.copy(
                                    extensions = it.extensions.copy(
                                        mutatingSecretNames = it.extensions.mutatingSecretNames - cleanName,
                                    ),
                                )
                            }
                        }
                    }
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && (completedNormally || seqStillOwned)) {
                        pendingReload = consumePendingReloadAfterMutationLocked(hubGen, effectiveMutatedId, targetOwner)
                        pendingVerify = consumePendingAbsenceVerifyLocked(hubGen, effectiveMutatedId, targetOwner)
                    }
                }
                pendingReload?.let { req ->
                    openExtension(
                        id = req.extensionId,
                        expectedHubGen = req.hubGen,
                        manager = req.manager,
                        onlyIfSelectedMatch = true,
                        preserveFieldErrorsOnSameExt = req.preserveFieldErrors,
                        expectedSavedConfig = req.expectedSavedConfig,
                        expectedSavedImmediatePath = req.expectedSavedImmediatePath,
                        expectedSavedImmediateValue = req.expectedSavedImmediateValue,
                    )
                }
                if (pendingReload == null) {
                    pendingVerify?.let { v -> launchAbsenceVerification(v.hubGen, v.extensionId, v.manager) }
                }
            }
        }
        var shouldStart = false
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && secretSeqs[cleanName] == opSeq) {
                secretJobs[cleanName] = job
                shouldStart = true
            } else {
                job.cancel()
            }
        }
        if (shouldStart) job.start()
    }

    fun clearSecret(id: String, name: String, expectedHubGen: Long? = null) {
        val cleanId = id.trim()
        val cleanName = name.trim()
        if (cleanId.isEmpty() || cleanName.isEmpty()) return
        val hubGen: Long
        val opSeq: Long
        val connection: OkHttpHubConnection?
        val startRoute: persona.core.hub.HubRoute?
        val startSocketGen: Long?
        val isDemo: Boolean
        val scope: CoroutineScope
        val api: ExtensionManagement?
        val targetOwner: String?
        val startReconnectEpoch: Long
        val startUninstallEpoch: Long
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val extState = state.value.extensions
            if (extState.selectedExtensionId != cleanId) return
            val detail = extState.selectedDetail ?: return
            if (detail.readOnly || hasActiveExtensionMutationLocked()) return
            if (invalidateOwnerlessDetailIfConcreteManagerLocked(hubGen)) return
            targetOwner = resolveExtensionManagerLocked(cleanId)
            connection = activeLiveConnectionLocked()
            startRoute = connection?.route?.value
            startSocketGen = connection?.currentHello?.value?.generation
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemo) null else activeApiLocked(hubGen)
            startReconnectEpoch = reconnectEpoch
            startUninstallEpoch = extensionUninstallEpochSeq
            if (detailJob?.isActive == true || extState.detailLoading) {
                pendingInterruptedReload = PendingDetailReload(
                    hubGen = hubGen,
                    extensionId = cleanId,
                    manager = targetOwner,
                    preserveFieldErrors = true,
                )
            }
            if (absenceVerifyJob?.isActive == true) {
                absenceVerifyJob?.cancel(); absenceVerifyJob = null; absenceVerifySeq++
                pendingAbsenceVerify = PendingAbsenceVerify(hubGen, cleanId, targetOwner)
            }
            detailJob?.cancel(); detailJob = null; detailSeq++
            opSeq = ++keyedOpSeq
            secretSeqs[cleanName] = opSeq
            state.update {
                it.copy(
                    extensions = it.extensions.copy(
                        detailLoading = false,
                        mutatingSecretNames = it.extensions.mutatingSecretNames + cleanName,
                        feedback = null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || secretSeqs[cleanName] != opSeq || state.value.extensions.selectedExtensionId != cleanId) return
                secretSeqs.remove(cleanName)
                val detail = demoDetailForLocked(cleanId)
                val updatedSecrets = detail.secrets.map { s ->
                    if (s.name == cleanName) s.copy(set = false, hint = null, reference = null) else s
                }
                val needsSetup = updatedSecrets.any { it.required == true && !it.set && it.reference == null }
                val nextExt = if (needsSetup && detail.extension.enabled != false) {
                    detail.extension.copy(status = "needs_setup")
                } else {
                    detail.extension
                }
                val updated = detail.copy(extension = nextExt, secrets = updatedSecrets)
                demoDetailsById[cleanId] = updated
                applyMutatedDetailLocked(
                    cleanId,
                    updated,
                    notice = SpatialExtensionNoticeKind.SecretCleared,
                    clearSaving = false,
                    clearMutating = false,
                    clearSecretName = cleanName,
                )
            }
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && secretSeqs[cleanName] == opSeq) {
                    secretSeqs.remove(cleanName)
                    state.update {
                        it.copy(extensions = it.extensions.copy(mutatingSecretNames = it.extensions.mutatingSecretNames - cleanName))
                    }
                }
            }
            return
        }

        val job = scope.launchTracked(Dispatchers.IO, start = CoroutineStart.LAZY) {
            var completedNormally = false
            var effectiveMutatedId = cleanId
            try {
                val startObsSeq = synchronized(hubStorageLock) {
                    defaultManagerDiscovery?.nextLiveObservationSeqLocked(hubGen) ?: 0L
                }
                val beforeEnqueue: () -> DetailDispatchGate = {
                    evaluateDetailDispatchGateLocked(
                        hubGen = hubGen,
                        connection = connection,
                        targetOwner = targetOwner,
                        seqValid = secretSeqs[cleanName] == opSeq,
                        startReconnectEpoch = startReconnectEpoch,
                        cleanId = cleanId,
                        startUninstallEpoch = startUninstallEpoch,
                    )
                }
                val result = runCatching {
                    invokeDetailMutation(
                        hubGen = hubGen,
                        connection = connection,
                        expectedRoute = startRoute,
                        expectedSocketGen = startSocketGen,
                        cleanId = cleanId,
                        targetOwner = targetOwner,
                        method = "DELETE",
                        pathSegments = listOf("api", "v1", "extensions", cleanId, "-", "secrets", cleanName),
                        body = null,
                        beforeEnqueueLocked = beforeEnqueue,
                        fallbackApiCall = { api.clearSecret(cleanId, cleanName) },
                    )
                }
                val err = result.exceptionOrNull()
                if (err is CancellationException) throw err
                if (err is DetailMutationDispatchAbortedException) return@launchTracked
                var shouldRefreshAfterReconnect = false
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || secretSeqs[cleanName] != opSeq) return@launchTracked
                    completedNormally = true
                    secretJobs.remove(cleanName)
                    secretSeqs.remove(cleanName)
                    result.onSuccess { updated ->
                        val resolvedOwner = SpatialAssistantGovernanceModel.normalizeManager(updated.extension.manager) ?: targetOwner
                        val canonicalId = updated.extension.id.trim().ifBlank { cleanId }
                        val reconnectedSinceStart = reconnectEpoch != startReconnectEpoch
                        val uninstalledSinceStart = wasUninstalledSinceLocked(resolvedOwner, canonicalId, startUninstallEpoch) ||
                            wasUninstalledSinceLocked(resolvedOwner, cleanId, startUninstallEpoch)
                        if (reconnectedSinceStart || uninstalledSinceStart) {
                            handlePreReconnectMutationSuccessLocked(
                                hubGen = hubGen,
                                cleanId = cleanId,
                                targetOwner = targetOwner,
                                clearSaving = false,
                                clearMutating = false,
                                clearSecretName = cleanName,
                            )
                            shouldRefreshAfterReconnect = true
                        } else {
                            effectiveMutatedId = applyMutatedDetailLocked(
                                cleanId,
                                updated,
                                notice = SpatialExtensionNoticeKind.SecretCleared,
                                clearSaving = false,
                                clearMutating = false,
                                clearSecretName = cleanName,
                                expectedManager = targetOwner,
                                observedAtObsSeq = startObsSeq,
                            )
                        }
                    }.onFailure { failure ->
                        state.update { current ->
                            current.copy(
                                extensions = current.extensions.copy(
                                    mutatingSecretNames = current.extensions.mutatingSecretNames - cleanName,
                                    feedback = SpatialExtensionFeedback(
                                        detail = SpatialExtensionsModel.redactError(failure, current.selectedLanguageTag),
                                        isError = true,
                                    ),
                                ),
                            )
                        }
                    }
                }
                if (shouldRefreshAfterReconnect) {
                    onRequestExtensionsListRefresh(hubGen)
                }
            } finally {
                var pendingReload: PendingDetailReload? = null
                var pendingVerify: PendingAbsenceVerify? = null
                synchronized(hubStorageLock) {
                    val seqStillOwned = currentGenLocked() == hubGen &&
                        activeLiveConnectionLocked() === connection &&
                        secretSeqs[cleanName] == opSeq
                    if (seqStillOwned) {
                        secretJobs.remove(cleanName)
                        secretSeqs.remove(cleanName)
                        if (cleanName in state.value.extensions.mutatingSecretNames) {
                            state.update {
                                it.copy(
                                    extensions = it.extensions.copy(
                                        mutatingSecretNames = it.extensions.mutatingSecretNames - cleanName,
                                    ),
                                )
                            }
                        }
                    }
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && (completedNormally || seqStillOwned)) {
                        pendingReload = consumePendingReloadAfterMutationLocked(hubGen, effectiveMutatedId, targetOwner)
                        pendingVerify = consumePendingAbsenceVerifyLocked(hubGen, effectiveMutatedId, targetOwner)
                    }
                }
                pendingReload?.let { req ->
                    openExtension(
                        id = req.extensionId,
                        expectedHubGen = req.hubGen,
                        manager = req.manager,
                        onlyIfSelectedMatch = true,
                        preserveFieldErrorsOnSameExt = req.preserveFieldErrors,
                        expectedSavedConfig = req.expectedSavedConfig,
                        expectedSavedImmediatePath = req.expectedSavedImmediatePath,
                        expectedSavedImmediateValue = req.expectedSavedImmediateValue,
                    )
                }
                if (pendingReload == null) {
                    pendingVerify?.let { v -> launchAbsenceVerification(v.hubGen, v.extensionId, v.manager) }
                }
            }
        }
        var shouldStart = false
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && secretSeqs[cleanName] == opSeq) {
                secretJobs[cleanName] = job
                shouldStart = true
            } else {
                job.cancel()
            }
        }
        if (shouldStart) job.start()
    }

    // ---- Remembered Hand-off Rules (`removeHandoffRule`) ----

    fun removeHandoffRule(id: String, ruleId: String, expectedHubGen: Long? = null) {
        val cleanId = id.trim()
        val cleanRule = ruleId.trim()
        if (cleanId.isEmpty() || cleanRule.isEmpty()) return
        val hubGen: Long
        val opSeq: Long
        val connection: OkHttpHubConnection?
        val startRoute: persona.core.hub.HubRoute?
        val startSocketGen: Long?
        val isDemo: Boolean
        val scope: CoroutineScope
        val api: ExtensionManagement?
        val targetOwner: String?
        val startReconnectEpoch: Long
        val startUninstallEpoch: Long
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val extState = state.value.extensions
            if (extState.selectedExtensionId != cleanId) return
            if (hasActiveExtensionMutationLocked()) return
            if (invalidateOwnerlessDetailIfConcreteManagerLocked(hubGen)) return
            targetOwner = resolveExtensionManagerLocked(cleanId)
            connection = activeLiveConnectionLocked()
            startRoute = connection?.route?.value
            startSocketGen = connection?.currentHello?.value?.generation
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemo) null else activeApiLocked(hubGen)
            startReconnectEpoch = reconnectEpoch
            startUninstallEpoch = extensionUninstallEpochSeq
            if (detailJob?.isActive == true || extState.detailLoading) {
                pendingInterruptedReload = PendingDetailReload(
                    hubGen = hubGen,
                    extensionId = cleanId,
                    manager = targetOwner,
                    preserveFieldErrors = true,
                )
            }
            if (absenceVerifyJob?.isActive == true) {
                absenceVerifyJob?.cancel(); absenceVerifyJob = null; absenceVerifySeq++
                pendingAbsenceVerify = PendingAbsenceVerify(hubGen, cleanId, targetOwner)
            }
            detailJob?.cancel(); detailJob = null; detailSeq++
            opSeq = ++keyedOpSeq
            handoffSeqs[cleanRule] = opSeq
            state.update {
                it.copy(
                    extensions = it.extensions.copy(
                        detailLoading = false,
                        removingHandoffIds = it.extensions.removingHandoffIds + cleanRule,
                        feedback = null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || handoffSeqs[cleanRule] != opSeq || state.value.extensions.selectedExtensionId != cleanId) return
                handoffSeqs.remove(cleanRule)
                val detail = demoDetailForLocked(cleanId)
                val updated = detail.copy(handoffRules = detail.handoffRules.filterNot { it.id == cleanRule })
                demoDetailsById[cleanId] = updated
                applyMutatedDetailLocked(
                    cleanId,
                    updated,
                    notice = SpatialExtensionNoticeKind.HandoffRuleRemoved,
                    clearSaving = false,
                    clearMutating = false,
                    clearHandoffRuleId = cleanRule,
                )
            }
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && handoffSeqs[cleanRule] == opSeq) {
                    handoffSeqs.remove(cleanRule)
                    state.update {
                        it.copy(extensions = it.extensions.copy(removingHandoffIds = it.extensions.removingHandoffIds - cleanRule))
                    }
                }
            }
            return
        }

        val job = scope.launchTracked(Dispatchers.IO, start = CoroutineStart.LAZY) {
            var completedNormally = false
            var effectiveMutatedId = cleanId
            try {
                val startObsSeq = synchronized(hubStorageLock) {
                    defaultManagerDiscovery?.nextLiveObservationSeqLocked(hubGen) ?: 0L
                }
                val beforeEnqueue: () -> DetailDispatchGate = {
                    evaluateDetailDispatchGateLocked(
                        hubGen = hubGen,
                        connection = connection,
                        targetOwner = targetOwner,
                        seqValid = handoffSeqs[cleanRule] == opSeq,
                        startReconnectEpoch = startReconnectEpoch,
                        cleanId = cleanId,
                        startUninstallEpoch = startUninstallEpoch,
                    )
                }
                val result = runCatching {
                    invokeDetailMutation(
                        hubGen = hubGen,
                        connection = connection,
                        expectedRoute = startRoute,
                        expectedSocketGen = startSocketGen,
                        cleanId = cleanId,
                        targetOwner = targetOwner,
                        method = "DELETE",
                        pathSegments = listOf("api", "v1", "extensions", cleanId, "-", "handoff-rules", cleanRule),
                        body = null,
                        beforeEnqueueLocked = beforeEnqueue,
                        fallbackApiCall = { api.removeHandoffRule(cleanId, cleanRule) },
                    )
                }
                val err = result.exceptionOrNull()
                if (err is CancellationException) throw err
                if (err is DetailMutationDispatchAbortedException) return@launchTracked
                var shouldRefreshAfterReconnect = false
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || handoffSeqs[cleanRule] != opSeq) return@launchTracked
                    completedNormally = true
                    handoffJobs.remove(cleanRule)
                    handoffSeqs.remove(cleanRule)
                    result.onSuccess { updated ->
                        val resolvedOwner = SpatialAssistantGovernanceModel.normalizeManager(updated.extension.manager) ?: targetOwner
                        val canonicalId = updated.extension.id.trim().ifBlank { cleanId }
                        val reconnectedSinceStart = reconnectEpoch != startReconnectEpoch
                        val uninstalledSinceStart = wasUninstalledSinceLocked(resolvedOwner, canonicalId, startUninstallEpoch) ||
                            wasUninstalledSinceLocked(resolvedOwner, cleanId, startUninstallEpoch)
                        if (reconnectedSinceStart || uninstalledSinceStart) {
                            handlePreReconnectMutationSuccessLocked(
                                hubGen = hubGen,
                                cleanId = cleanId,
                                targetOwner = targetOwner,
                                clearSaving = false,
                                clearMutating = false,
                                clearHandoffRuleId = cleanRule,
                            )
                            shouldRefreshAfterReconnect = true
                        } else {
                            effectiveMutatedId = applyMutatedDetailLocked(
                                cleanId,
                                updated,
                                notice = SpatialExtensionNoticeKind.HandoffRuleRemoved,
                                clearSaving = false,
                                clearMutating = false,
                                clearHandoffRuleId = cleanRule,
                                expectedManager = targetOwner,
                                observedAtObsSeq = startObsSeq,
                            )
                        }
                    }.onFailure { failure ->
                        val unsupported = isRouteUnsupported(failure)
                        state.update { current ->
                            current.copy(
                                extensions = current.extensions.copy(
                                    removingHandoffIds = current.extensions.removingHandoffIds - cleanRule,
                                    feedback = SpatialExtensionFeedback(
                                        noticeKind = if (unsupported) SpatialExtensionNoticeKind.Unsupported else null,
                                        detail = if (unsupported) null else SpatialExtensionsModel.redactError(failure, current.selectedLanguageTag),
                                        isError = true,
                                    ),
                                ),
                            )
                        }
                    }
                }
                if (shouldRefreshAfterReconnect) {
                    onRequestExtensionsListRefresh(hubGen)
                }
            } finally {
                var pendingReload: PendingDetailReload? = null
                var pendingVerify: PendingAbsenceVerify? = null
                synchronized(hubStorageLock) {
                    val seqStillOwned = currentGenLocked() == hubGen &&
                        activeLiveConnectionLocked() === connection &&
                        handoffSeqs[cleanRule] == opSeq
                    if (seqStillOwned) {
                        handoffJobs.remove(cleanRule)
                        handoffSeqs.remove(cleanRule)
                        if (cleanRule in state.value.extensions.removingHandoffIds) {
                            state.update {
                                it.copy(
                                    extensions = it.extensions.copy(
                                        removingHandoffIds = it.extensions.removingHandoffIds - cleanRule,
                                    ),
                                )
                            }
                        }
                    }
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && (completedNormally || seqStillOwned)) {
                        pendingReload = consumePendingReloadAfterMutationLocked(hubGen, effectiveMutatedId, targetOwner)
                        pendingVerify = consumePendingAbsenceVerifyLocked(hubGen, effectiveMutatedId, targetOwner)
                    }
                }
                pendingReload?.let { req ->
                    openExtension(
                        id = req.extensionId,
                        expectedHubGen = req.hubGen,
                        manager = req.manager,
                        onlyIfSelectedMatch = true,
                        preserveFieldErrorsOnSameExt = req.preserveFieldErrors,
                        expectedSavedConfig = req.expectedSavedConfig,
                        expectedSavedImmediatePath = req.expectedSavedImmediatePath,
                        expectedSavedImmediateValue = req.expectedSavedImmediateValue,
                    )
                }
                if (pendingReload == null) {
                    pendingVerify?.let { v -> launchAbsenceVerification(v.hubGen, v.extensionId, v.manager) }
                }
            }
        }
        var shouldStart = false
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && handoffSeqs[cleanRule] == opSeq) {
                handoffJobs[cleanRule] = job
                shouldStart = true
            } else {
                job.cancel()
            }
        }
        if (shouldStart) job.start()
    }

    // ---- Internal State Application Helpers (caller MUST hold hubStorageLock) ----

    private fun queueReloadIfSelectedLocked(
        hubGen: Long,
        cleanId: String,
        targetOwner: String?,
        expectedSavedConfig: JsonObject? = null,
        expectedSavedImmediatePath: List<String>? = null,
        expectedSavedImmediateValue: JsonElement? = null,
    ) {
        if (state.value.extensions.selectedExtensionId != cleanId) return
        val existing = pendingReloadAfterMutation
        pendingReloadAfterMutation = if (
            existing != null &&
            existing.hubGen == hubGen &&
            existing.extensionId == cleanId &&
            existing.manager == targetOwner
        ) {
            existing.copy(
                expectedSavedConfig = expectedSavedConfig ?: existing.expectedSavedConfig,
                expectedSavedImmediatePath = expectedSavedImmediatePath ?: existing.expectedSavedImmediatePath,
                expectedSavedImmediateValue = if (expectedSavedImmediatePath != null) {
                    expectedSavedImmediateValue
                } else {
                    existing.expectedSavedImmediateValue
                },
            )
        } else if (existing == null) {
            PendingDetailReload(
                hubGen = hubGen,
                extensionId = cleanId,
                manager = targetOwner,
                preserveFieldErrors = true,
                expectedSavedConfig = expectedSavedConfig,
                expectedSavedImmediatePath = expectedSavedImmediatePath,
                expectedSavedImmediateValue = expectedSavedImmediateValue,
            )
        } else {
            existing
        }
    }

    /**
     * R52-P1-3 / R53-P1-1 / R53-P2-7 / R53-P2-8: When a manager-pinned detail mutation started BEFORE a WebSocket
     * reconnect or canonical uninstall returns later, never apply its stale snapshot to parity or aliases; clear the
     * busy flag, advance `secretSaveEpoch` / clear config conflict when appropriate, and schedule a fresh reload!
     */
    private fun handlePreReconnectMutationSuccessLocked(
        hubGen: Long,
        cleanId: String,
        targetOwner: String?,
        clearSaving: Boolean,
        clearMutating: Boolean,
        clearContributionKey: String? = null,
        clearSecretName: String? = null,
        clearHandoffRuleId: String? = null,
        bumpSecretEpoch: Boolean = false,
        clearConflict: Boolean = false,
        savedConfigNotice: Boolean = false,
        expectedSavedConfig: JsonObject? = null,
        expectedSavedImmediatePath: List<String>? = null,
        expectedSavedImmediateValue: JsonElement? = null,
        expectedSavedRevision: String? = null,
        rollbackImmediatePath: List<String>? = null,
        rollbackImmediateValue: JsonElement? = null,
    ) {
        pendingInterruptedReload = null
        // R54-P2-6 / R59-P2-5 / R61-P2-5: Compute and persist saved-config comparison metadata FIRST so immediate-edit
        // replay metadata (`immediatePath`/`immediateValue`) retires atomically across reconnect while preserving any
        // unrelated unsaved draft edits and conflict recovery state!
        val normOwner = SpatialAssistantGovernanceModel.normalizeManager(targetOwner)
        val cleanExpectedRev = expectedSavedRevision?.trim()?.takeIf(String::isNotEmpty)
        val nextComparison: SavedConfigComparison? = if (expectedSavedConfig != null || expectedSavedImmediatePath != null) {
            val existing = pendingSavedConfigComparison?.takeIf {
                it.hubGen == hubGen && it.extensionId == cleanId && it.manager == normOwner
            }
            val computed = if (expectedSavedConfig != null) {
                SavedConfigComparison(
                    hubGen = hubGen,
                    extensionId = cleanId,
                    manager = normOwner,
                    expectedSavedConfig = expectedSavedConfig,
                    expectedSavedImmediateEdits = emptyList(),
                    expectedSavedRevision = cleanExpectedRev ?: existing?.expectedSavedRevision,
                )
            } else {
                SavedConfigComparison(
                    hubGen = hubGen,
                    extensionId = cleanId,
                    manager = normOwner,
                    expectedSavedConfig = existing?.expectedSavedConfig,
                    expectedSavedImmediateEdits = existing?.expectedSavedImmediateEdits.orEmpty() +
                        (expectedSavedImmediatePath!! to expectedSavedImmediateValue),
                    expectedSavedRevision = cleanExpectedRev ?: existing?.expectedSavedRevision,
                )
            }
            pendingSavedConfigComparison = computed
            computed
        } else {
            null
        }
        state.update { current ->
            val prev = current.extensions
            val nextDraft = if (rollbackImmediatePath != null && prev.selectedExtensionId == cleanId) {
                SpatialExtensionsModel.setAt(prev.draftConfig, rollbackImmediatePath, rollbackImmediateValue)
            } else {
                prev.draftConfig
            }
            val curDetail = prev.selectedDetail
            val ackConfig = if (nextComparison != null && prev.selectedExtensionId == cleanId && curDetail != null) {
                val baseForAck = prev.configConflict
                    ?.takeIf { it.extensionId == cleanId && it.latestLoaded && it.latestConfig != null }
                    ?.latestConfig
                    ?: curDetail.config
                applySavedComparisonToConfig(baseForAck, nextComparison)
            } else {
                prev.acknowledgedSavedConfig
            }
            val hasUnrelatedDraftEdits = if (expectedSavedImmediatePath != null && prev.selectedExtensionId == cleanId && curDetail != null && ackConfig != null) {
                val keepEmptyForAck = SpatialExtensionsModel.keepEmptyArrayFields(curDetail.form)
                prev.numberErrors.isNotEmpty() ||
                    SpatialExtensionsModel.compact(nextDraft, keepEmptyForAck) != SpatialExtensionsModel.compact(ackConfig, keepEmptyForAck)
            } else {
                false
            }
            val nextConflict = when {
                expectedSavedImmediatePath != null -> {
                    val existingConflict = prev.configConflict
                    when {
                        existingConflict == null -> null
                        clearConflict && !hasUnrelatedDraftEdits -> null
                        else -> existingConflict.copy(
                            latestRevision = expectedSavedRevision?.trim()?.takeIf(String::isNotEmpty) ?: existingConflict.latestRevision,
                            latestConfig = existingConflict.latestConfig?.let {
                                SpatialExtensionsModel.setAt(it, expectedSavedImmediatePath, expectedSavedImmediateValue)
                            },
                            immediatePath = null,
                            immediateValue = null,
                        )
                    }
                }
                clearConflict -> null
                else -> prev.configConflict
            }
            val retiredFullConflict = nextConflict == null && (clearConflict || prev.configConflict != null)
            current.copy(
                extensions = prev.copy(
                    draftConfig = nextDraft,
                    acknowledgedSavedConfig = ackConfig,
                    mutatingExtension = if (clearMutating) false else prev.mutatingExtension,
                    savingConfig = if (clearSaving) false else prev.savingConfig,
                    mutatingContributionKeys = if (clearContributionKey != null) prev.mutatingContributionKeys - clearContributionKey else prev.mutatingContributionKeys,
                    mutatingSecretNames = if (clearSecretName != null) prev.mutatingSecretNames - clearSecretName else prev.mutatingSecretNames,
                    removingHandoffIds = if (clearHandoffRuleId != null) prev.removingHandoffIds - clearHandoffRuleId else prev.removingHandoffIds,
                    secretSaveEpoch = if (bumpSecretEpoch) prev.secretSaveEpoch + 1L else prev.secretSaveEpoch,
                    configSaveEpoch = if (retiredFullConflict) prev.configSaveEpoch + 1L else prev.configSaveEpoch,
                    configConflict = nextConflict,
                    fieldErrors = if (retiredFullConflict) emptyMap() else prev.fieldErrors,
                    feedback = if (savedConfigNotice) SpatialExtensionFeedback(noticeKind = SpatialExtensionNoticeKind.ConfigSaved) else prev.feedback,
                ),
            )
        }
        queueReloadIfSelectedLocked(
            hubGen = hubGen,
            cleanId = cleanId,
            targetOwner = targetOwner,
            expectedSavedConfig = expectedSavedConfig,
            expectedSavedImmediatePath = expectedSavedImmediatePath,
            expectedSavedImmediateValue = expectedSavedImmediateValue,
        )
    }

    /**
     * R57-P2-1: Reconciles any active `pendingCascade` consent prompt against an incoming [detail] publication.
     * Invalidates pack (or dependent) consent and advances [cascadeConsentEpoch] whenever canonical identity,
     * owning manager, `packMembersFollow`, or affected `packOn` member IDs change so stale pack consent can never
     * disable newly affected pack members! Caller MUST hold [hubStorageLock].
     */
    private fun reconcilePendingCascadeForDetailLocked(
        prevPending: SpatialExtensionCascadePrompt?,
        requestedId: String,
        prevOwner: String?,
        detail: ExtensionDetail,
        targetOwner: String?,
    ): SpatialExtensionCascadePrompt? {
        if (prevPending == null) return null
        val canonicalId = detail.extension.id.trim().ifBlank { requestedId }
        if (prevPending.extensionId != requestedId && prevPending.extensionId != canonicalId) {
            return prevPending
        }
        val normPrevOwner = SpatialAssistantGovernanceModel.normalizeManager(prevOwner)
        val normTargetOwner = SpatialAssistantGovernanceModel.normalizeManager(targetOwner)
        val identityOrOwnerChanged = canonicalId != requestedId ||
            canonicalId != prevPending.extensionId ||
            normPrevOwner != normTargetOwner
        if (identityOrOwnerChanged) {
            cascadeConsentEpoch += 1L
            return null
        }
        if (prevPending.isPack || prevPending.packMembersFollow) {
            val prevMemberIds = if (prevPending.isPack) {
                prevPending.packMemberIds.ifEmpty { prevPending.dependents.map { it.id }.toSet() }
            } else {
                prevPending.packMemberIds
            }
            val newMemberIds = if (detail.packMembersFollow) detail.packOn.map { it.id }.toSet() else emptySet()
            if (!detail.packMembersFollow || newMemberIds.isEmpty() || prevMemberIds != newMemberIds) {
                cascadeConsentEpoch += 1L
                return null
            }
        } else if (detail.packMembersFollow && detail.packOn.isNotEmpty()) {
            cascadeConsentEpoch += 1L
            return null
        }
        return prevPending
    }

    private fun peekComparisonEditsLocked(
        id: String,
        targetOwner: String?,
    ): SavedConfigComparison? {
        val normOwner = SpatialAssistantGovernanceModel.normalizeManager(targetOwner)
        return pendingSavedConfigComparison?.takeIf { saved ->
            saved.hubGen == currentGenLocked() &&
                saved.extensionId == id &&
                saved.manager == normOwner
        }
    }

    private fun effectiveSavedConfigForSelectedLocked(
        detail: ExtensionDetail,
        id: String,
        targetOwner: String?,
    ): JsonObject {
        // R60-P2-6: Maintain ONE unified saved baseline across conflict `latestConfig`, acknowledged saves, Reset,
        // dirty projection, and immediate-save payload construction!
        val conflictBase = state.value.extensions.configConflict
            ?.takeIf { it.extensionId == id && it.latestLoaded && it.latestConfig != null }
            ?.latestConfig
        return applySavedComparisonToConfig(
            base = conflictBase ?: detail.config,
            persisted = peekComparisonEditsLocked(id, targetOwner),
        )
    }

    private fun effectiveSavedRevisionForSelectedLocked(
        detail: ExtensionDetail,
        id: String,
        targetOwner: String?,
        conflict: SpatialExtensionConfigConflict? = state.value.extensions.configConflict,
    ): String? {
        // R62-P2-2: Preserve the latest acknowledged revision across reconnect even when conflict clears without
        // unrelated draft edits and the follow-up reconciliation GET fails!
        val conflictRev = conflict
            ?.takeIf { it.extensionId == id }
            ?.latestRevision
            ?.trim()
            ?.takeIf(String::isNotEmpty)
        if (conflictRev != null) return conflictRev
        val comparisonRev = peekComparisonEditsLocked(id, targetOwner)
            ?.expectedSavedRevision
            ?.trim()
            ?.takeIf(String::isNotEmpty)
        if (comparisonRev != null) return comparisonRev
        return detail.revision
    }

    private fun consumeComparisonEditsLocked(
        id: String,
        targetOwner: String?,
    ): SavedConfigComparison? {
        val persisted = peekComparisonEditsLocked(id, targetOwner)
        if (persisted != null && state.value.extensions.selectedExtensionId == id) {
            pendingSavedConfigComparison = null
        }
        return persisted
    }

    private fun applySavedComparisonToConfig(
        base: JsonObject,
        persisted: SavedConfigComparison?,
        expectedSavedConfig: JsonObject? = null,
        expectedSavedImmediatePath: List<String>? = null,
        expectedSavedImmediateValue: JsonElement? = null,
    ): JsonObject {
        val effectiveSavedConfig = expectedSavedConfig ?: persisted?.expectedSavedConfig
        val effectiveSavedImmediateEdits: List<Pair<List<String>, JsonElement?>> = buildList {
            persisted?.expectedSavedImmediateEdits?.let(::addAll)
            if (expectedSavedImmediatePath != null) {
                val explicit = expectedSavedImmediatePath to expectedSavedImmediateValue
                if (lastOrNull() != explicit) add(explicit)
            }
        }
        var out = effectiveSavedConfig ?: base
        for ((savedPath, savedVal) in effectiveSavedImmediateEdits) {
            out = SpatialExtensionsModel.setAt(out, savedPath, savedVal)
        }
        return out
    }

    private fun applyLoadedDetailLocked(
        id: String,
        rawDetail: ExtensionDetail,
        expectedManager: String? = null,
        expectedSavedConfig: JsonObject? = null,
        expectedSavedImmediatePath: List<String>? = null,
        expectedSavedImmediateValue: JsonElement? = null,
        forceFollowServer: Boolean = false,
        observedAtObsSeq: Long = 0L,
    ) {
        val persistedComparison = consumeComparisonEditsLocked(
            id = id,
            targetOwner = SpatialAssistantGovernanceModel.normalizeManager(
                rawDetail.extension.manager ?: expectedManager ?: state.value.extensions.selectedExtensionManager,
            ),
        )
        var publishedOwner: String? = null
        var publishedCanonicalId: String = id
        var publishedPackMembers: Set<String> = emptySet()
        state.update { current ->
            // R38-P2-1: Single-extension detail responses omit `manager` (`extension_routes.go:480-486`); preserve the
            // stamped owner from selection/parity so uninstall and multi-manager routing NEVER lose ownership!
            val targetOwner = SpatialAssistantGovernanceModel.normalizeManager(rawDetail.extension.manager)
                ?: SpatialAssistantGovernanceModel.normalizeManager(expectedManager)
                ?: SpatialAssistantGovernanceModel.normalizeManager(
                    current.extensions.selectedExtensionManager.takeIf { current.extensions.selectedExtensionId == id },
                )
            val stampedExtension = if (rawDetail.extension.manager.isNullOrBlank() && targetOwner != null) {
                rawDetail.extension.copy(manager = targetOwner)
            } else {
                rawDetail.extension
            }
            val detail = if (stampedExtension !== rawDetail.extension) {
                rawDetail.copy(extension = stampedExtension)
            } else {
                rawDetail
            }
            // R46-P2-9: Canonicalize `selectedExtensionId` when the server resolves a renamed alias (`old-id` ->
            // `new-id`) so subsequent uninstalls/mutations never pass the obsolete alias or miss parity filtering!
            val canonicalId = detail.extension.id.trim().ifBlank { id }
            publishedOwner = targetOwner
            publishedCanonicalId = canonicalId
            publishedPackMembers = detail.extensionPack.mapNotNull { it.id.trim().takeIf(String::isNotEmpty) }.toSet()
            migratePendingAfterCanonicalizationLocked(id, canonicalId, targetOwner)
            val bothExactInstalled = canonicalId != id &&
                current.hubParity.extensions.any {
                    it.id == id && (targetOwner == null || SpatialAssistantGovernanceModel.normalizeManager(it.manager) == targetOwner)
                } &&
                current.hubParity.extensions.any {
                    it.id == canonicalId && (targetOwner == null || SpatialAssistantGovernanceModel.normalizeManager(it.manager) == targetOwner)
                }
            val updatedParity = updatedHubParity(
                parity = current.hubParity,
                updated = detail.extension,
                targetOwner = targetOwner,
                replacedAliasId = id.takeIf { it != canonicalId && !bothExactInstalled },
            )
            // R42-P2-10: Advance extension row mutation ordering so an older in-flight Parity listing cannot
            // overwrite this confirmed extension mutation (e.g. disable/autoUpgrade/config/contribution)!
            onExtensionRowMutatedLocked(currentGenLocked())
            if (current.extensions.selectedExtensionId != id) {
                return@update current.copy(hubParity = updatedParity)
            }
            val prev = current.extensions
            val prevDetail = prev.selectedDetail
            val keepEmpty = SpatialExtensionsModel.keepEmptyArrayFields(detail.form)
            // R53-P2-7 / R54-P2-6 / R56-P2-2: Build the effective acknowledged comparison base FIRST and use it
            // consistently for dirty detection, divergence detection, AND 3-way rebase so an already-acknowledged
            // immediate save is never misclassified as an unsaved local edit overwriting a newer remote value!
            val comparisonPrevDetail = if (prevDetail == null) {
                null
            } else {
                val baseConfig = applySavedComparisonToConfig(
                    base = prevDetail.config,
                    persisted = persistedComparison,
                    expectedSavedConfig = expectedSavedConfig,
                    expectedSavedImmediatePath = expectedSavedImmediatePath,
                    expectedSavedImmediateValue = expectedSavedImmediateValue,
                )
                if (baseConfig === prevDetail.config) prevDetail else prevDetail.copy(config = baseConfig)
            }
            val wasDirty = SpatialExtensionsModel.isDirty(comparisonPrevDetail, prev.draftConfig, prev.numberErrors)
            val draftMatchesServer = prevDetail != null &&
                prevDetail.form == detail.form &&
                prev.numberErrors.isEmpty() &&
                SpatialExtensionsModel.compact(prev.draftConfig, keepEmpty) == SpatialExtensionsModel.compact(detail.config, keepEmpty)
            val followServer = forceFollowServer || prevDetail == null || (!wasDirty && prev.configConflict == null) || draftMatchesServer
            val remoteDiverged = !followServer && comparisonPrevDetail != null && hasRemoteConfigDiverged(comparisonPrevDetail, detail, keepEmpty)
            val shouldRebase = !followServer && (prev.configConflict != null || remoteDiverged)
            val nextDraft = when {
                followServer -> detail.config
                shouldRebase -> SpatialExtensionsModel.rebase(
                    comparisonPrevDetail?.config ?: prevDetail.config,
                    prev.draftConfig,
                    detail.config,
                    keepEmpty,
                )
                else -> prev.draftConfig
            }
            val nextConflict = when {
                followServer -> null
                prev.configConflict != null -> prev.configConflict.copy(
                    extensionId = canonicalId,
                    latestRevision = detail.revision,
                    latestConfig = detail.config,
                    latestLoaded = true,
                )
                remoteDiverged -> SpatialExtensionConfigConflict(
                    extensionId = canonicalId,
                    latestRevision = detail.revision,
                    latestConfig = detail.config,
                    latestLoaded = true,
                )
                else -> null
            }
            val nextNumberInputs = when {
                followServer -> emptyMap()
                shouldRebase -> prev.numberInputs.filterKeys { it in prev.numberErrors }
                else -> prev.numberInputs
            }
            val nextFeedback = if (remoteDiverged && prev.configConflict == null) {
                SpatialExtensionFeedback(noticeKind = SpatialExtensionNoticeKind.ConfigConflict, isError = true)
            } else {
                prev.feedback
            }
            current.copy(
                hubParity = updatedParity,
                extensions = prev.copy(
                    selectedExtensionId = canonicalId,
                    selectedExtensionManager = targetOwner ?: prev.selectedExtensionManager,
                    selectedDetail = detail,
                    detailLoading = false,
                    detailError = null,
                    draftConfig = nextDraft,
                    acknowledgedSavedConfig = null,
                    numberInputs = nextNumberInputs,
                    numberErrors = if (followServer) emptyMap() else prev.numberErrors,
                    fieldErrors = if (followServer || remoteDiverged) emptyMap() else prev.fieldErrors,
                    configConflict = nextConflict,
                    pendingCascade = reconcilePendingCascadeForDetailLocked(
                        prevPending = prev.pendingCascade,
                        requestedId = id,
                        prevOwner = prev.selectedDetail?.extension?.manager ?: prev.selectedExtensionManager,
                        detail = detail,
                        targetOwner = targetOwner,
                    ),
                    renamedAliases = if (canonicalId != id && !bothExactInstalled) {
                        prev.renamedAliases + ((targetOwner to id) to canonicalId)
                    } else {
                        prev.renamedAliases.filterKeys { (aliasOwner, aliasId) ->
                            !(aliasId == id && SpatialAssistantGovernanceModel.normalizeManager(aliasOwner) == targetOwner)
                        }
                    },
                    feedback = nextFeedback,
                ),
            )
        }
        val hubGenNow = currentGenLocked()
        if (observedAtObsSeq > 0L) {
            defaultManagerDiscovery?.recordPositiveExtensionObservationLocked(hubGenNow, publishedOwner, publishedCanonicalId, observedAtObsSeq)
        }
        defaultManagerDiscovery?.notifyExtensionDetailPackDeclarationLocked(
            currentHubGen = hubGenNow,
            owner = publishedOwner,
            requestedExtensionId = id,
            canonicalExtensionId = publishedCanonicalId,
            declaredPackMemberIds = publishedPackMembers,
        )
    }

    private fun applyMutatedDetailLocked(
        id: String,
        rawDetail: ExtensionDetail,
        notice: SpatialExtensionNoticeKind,
        clearSaving: Boolean,
        clearMutating: Boolean = true,
        savedConfig: Boolean = false,
        clearCascade: Boolean = false,
        clearContributionKey: String? = null,
        clearSecretName: String? = null,
        bumpSecretEpoch: Boolean = false,
        clearHandoffRuleId: String? = null,
        expectedManager: String? = null,
        observedAtObsSeq: Long = 0L,
    ): String {
        pendingInterruptedReload = null
        val persistedForMutation = if (savedConfig) {
            pendingSavedConfigComparison = null
            null
        } else {
            consumeComparisonEditsLocked(
                id = id,
                targetOwner = SpatialAssistantGovernanceModel.normalizeManager(
                    rawDetail.extension.manager ?: expectedManager ?: state.value.extensions.selectedExtensionManager,
                ),
            )
        }
        var resolvedCanonicalId = id
        var publishedOwner: String? = null
        var publishedPackMembers: Set<String> = emptySet()
        state.update { current ->
            val targetOwner = SpatialAssistantGovernanceModel.normalizeManager(rawDetail.extension.manager)
                ?: SpatialAssistantGovernanceModel.normalizeManager(expectedManager)
                ?: SpatialAssistantGovernanceModel.normalizeManager(
                    current.extensions.selectedExtensionManager.takeIf { current.extensions.selectedExtensionId == id },
                )
                ?: SpatialAssistantGovernanceModel.normalizeManager(
                    current.extensions.selectedDetail?.extension?.manager?.takeIf { current.extensions.selectedExtensionId == id },
                )
            val stampedExtension = if (rawDetail.extension.manager.isNullOrBlank() && targetOwner != null) {
                rawDetail.extension.copy(manager = targetOwner)
            } else {
                rawDetail.extension
            }
            val detail = if (stampedExtension !== rawDetail.extension) {
                rawDetail.copy(extension = stampedExtension)
            } else {
                rawDetail
            }
            val canonicalId = detail.extension.id.trim().ifBlank { id }
            resolvedCanonicalId = canonicalId
            publishedOwner = targetOwner
            publishedPackMembers = detail.extensionPack.mapNotNull { it.id.trim().takeIf(String::isNotEmpty) }.toSet()
            migratePendingAfterCanonicalizationLocked(id, canonicalId, targetOwner)
            val bothExactInstalled = canonicalId != id &&
                current.hubParity.extensions.any {
                    it.id == id && (targetOwner == null || SpatialAssistantGovernanceModel.normalizeManager(it.manager) == targetOwner)
                } &&
                current.hubParity.extensions.any {
                    it.id == canonicalId && (targetOwner == null || SpatialAssistantGovernanceModel.normalizeManager(it.manager) == targetOwner)
                }
            val updatedParity = updatedHubParity(
                parity = current.hubParity,
                updated = detail.extension,
                targetOwner = targetOwner,
                replacedAliasId = id.takeIf { it != canonicalId && !bothExactInstalled },
            )
            // R42-P2-10: Advance extension row mutation ordering so an older in-flight Parity listing cannot
            // overwrite this confirmed extension mutation (e.g. disable/autoUpgrade/config/contribution)!
            onExtensionRowMutatedLocked(currentGenLocked())
            val prev = current.extensions
            val nextContribs = if (clearContributionKey != null) prev.mutatingContributionKeys - clearContributionKey else prev.mutatingContributionKeys
            val nextSecrets = if (clearSecretName != null) prev.mutatingSecretNames - clearSecretName else prev.mutatingSecretNames
            val nextHandoffs = if (clearHandoffRuleId != null) prev.removingHandoffIds - clearHandoffRuleId else prev.removingHandoffIds
            val nextSecretEpoch = if (bumpSecretEpoch) prev.secretSaveEpoch + 1L else prev.secretSaveEpoch
            if (prev.selectedExtensionId != id) {
                return@update current.copy(
                    hubParity = updatedParity,
                    extensions = prev.copy(
                        mutatingExtension = if (clearMutating) false else prev.mutatingExtension,
                        savingConfig = if (clearSaving) false else prev.savingConfig,
                        mutatingContributionKeys = nextContribs,
                        mutatingSecretNames = nextSecrets,
                        removingHandoffIds = nextHandoffs,
                        secretSaveEpoch = nextSecretEpoch,
                    ),
                )
            }
            val prevDetail = prev.selectedDetail
            val keepEmpty = SpatialExtensionsModel.keepEmptyArrayFields(detail.form)
            // R55-P2-3 / R56-P2-2: Apply any persisted acknowledged saved-config baseline FIRST across intervening
            // non-config mutations (e.g. setAutoUpgrade, setSecret, setEnabled) for dirty detection, divergence
            // detection, AND rebase consistently across all three detail publication paths!
            val comparisonPrevDetail = if (prevDetail == null) {
                null
            } else {
                val baseConfig = applySavedComparisonToConfig(prevDetail.config, persistedForMutation)
                if (baseConfig === prevDetail.config) prevDetail else prevDetail.copy(config = baseConfig)
            }
            val wasDirty = SpatialExtensionsModel.isDirty(comparisonPrevDetail, prev.draftConfig, prev.numberErrors)
            val draftMatchesServer = prevDetail != null &&
                prevDetail.form == detail.form &&
                prev.numberErrors.isEmpty() &&
                SpatialExtensionsModel.compact(prev.draftConfig, keepEmpty) == SpatialExtensionsModel.compact(detail.config, keepEmpty)
            val followServer = savedConfig || (!wasDirty && prev.configConflict == null) || draftMatchesServer
            val remoteDiverged = !followServer && comparisonPrevDetail != null && hasRemoteConfigDiverged(comparisonPrevDetail, detail, keepEmpty)
            val shouldRebase = !followServer && prevDetail != null && (prev.configConflict != null || remoteDiverged)
            val nextDraft = when {
                followServer -> detail.config
                shouldRebase -> SpatialExtensionsModel.rebase(comparisonPrevDetail?.config ?: prevDetail.config, prev.draftConfig, detail.config, keepEmpty)
                else -> prev.draftConfig
            }
            val nextConflict = when {
                savedConfig -> null
                prev.configConflict != null -> prev.configConflict.copy(
                    extensionId = canonicalId,
                    latestRevision = detail.revision,
                    latestConfig = detail.config,
                    latestLoaded = true,
                )
                remoteDiverged -> SpatialExtensionConfigConflict(
                    extensionId = canonicalId,
                    latestRevision = detail.revision,
                    latestConfig = detail.config,
                    latestLoaded = true,
                )
                else -> null
            }
            val nextNumberInputs = when {
                followServer -> emptyMap()
                shouldRebase -> prev.numberInputs.filterKeys { it in prev.numberErrors }
                else -> prev.numberInputs
            }
            current.copy(
                hubParity = updatedParity,
                extensions = prev.copy(
                    selectedExtensionId = canonicalId,
                    selectedDetail = detail,
                    detailLoading = false,
                    detailError = null,
                    draftConfig = nextDraft,
                    acknowledgedSavedConfig = null,
                    numberInputs = nextNumberInputs,
                    numberErrors = if (followServer) emptyMap() else prev.numberErrors,
                    fieldErrors = if (savedConfig) emptyMap() else prev.fieldErrors,
                    configConflict = nextConflict,
                    pendingCascade = if (clearCascade) {
                        null
                    } else {
                        reconcilePendingCascadeForDetailLocked(
                            prevPending = prev.pendingCascade,
                            requestedId = id,
                            prevOwner = prev.selectedDetail?.extension?.manager ?: prev.selectedExtensionManager,
                            detail = detail,
                            targetOwner = targetOwner,
                        )
                    },
                    mutatingExtension = if (clearMutating) false else prev.mutatingExtension,
                    savingConfig = if (clearSaving) false else prev.savingConfig,
                    mutatingContributionKeys = nextContribs,
                    mutatingSecretNames = nextSecrets,
                    removingHandoffIds = nextHandoffs,
                    secretSaveEpoch = nextSecretEpoch,
                    configSaveEpoch = if (savedConfig) prev.configSaveEpoch + 1L else prev.configSaveEpoch,
                    renamedAliases = if (canonicalId != id && !bothExactInstalled) {
                        prev.renamedAliases + ((targetOwner to id) to canonicalId)
                    } else {
                        prev.renamedAliases.filterKeys { (aliasOwner, aliasId) ->
                            !(aliasId == id && SpatialAssistantGovernanceModel.normalizeManager(aliasOwner) == targetOwner)
                        }
                    },
                    feedback = SpatialExtensionFeedback(noticeKind = notice),
                ),
            )
        }
        val hubGenNow = currentGenLocked()
        if (observedAtObsSeq > 0L) {
            defaultManagerDiscovery?.recordPositiveExtensionObservationLocked(hubGenNow, publishedOwner, resolvedCanonicalId, observedAtObsSeq)
        }
        defaultManagerDiscovery?.notifyExtensionDetailPackDeclarationLocked(
            currentHubGen = hubGenNow,
            owner = publishedOwner,
            requestedExtensionId = id,
            canonicalExtensionId = resolvedCanonicalId,
            declaredPackMemberIds = publishedPackMembers,
        )
        return resolvedCanonicalId
    }

    private fun hasRemoteConfigDiverged(
        previous: ExtensionDetail,
        incoming: ExtensionDetail,
        keepEmpty: Set<String>,
    ): Boolean {
        // R51-P2-6: Server `revision` derives from `Record.UpdatedAt` (`registry_settings.go:262-272, 566-568`),
        // which also advances on non-config mutations like enable/disable! Treat configuration as diverged ONLY when
        // the schema (`form`) or compacted configuration values actually changed!
        if (previous.form != incoming.form) return true
        val prevCompact = SpatialExtensionsModel.compact(previous.config, keepEmpty)
        val nextCompact = SpatialExtensionsModel.compact(incoming.config, keepEmpty)
        return prevCompact != nextCompact
    }

    private fun updatedHubParity(
        parity: HubParitySnapshot,
        updated: HubExtension,
        targetOwner: String? = null,
        replacedAliasId: String? = null,
    ): HubParitySnapshot {
        if (updated.id.isBlank()) return parity
        val effectiveOwner = SpatialAssistantGovernanceModel.normalizeManager(updated.manager)
            ?: SpatialAssistantGovernanceModel.normalizeManager(targetOwner)
        val prunedList = if (!replacedAliasId.isNullOrBlank() && replacedAliasId != updated.id) {
            val hasExactAliasOwner = effectiveOwner != null && parity.extensions.any {
                it.id == replacedAliasId && SpatialAssistantGovernanceModel.normalizeManager(it.manager) == effectiveOwner
            }
            parity.extensions.filterNot { existing ->
                if (existing.id != replacedAliasId) {
                    false
                } else {
                    val existingMgr = SpatialAssistantGovernanceModel.normalizeManager(existing.manager)
                    when {
                        effectiveOwner != null -> if (hasExactAliasOwner) existingMgr == effectiveOwner else existingMgr == null
                        else -> parity.extensions.count { it.id == replacedAliasId } == 1
                    }
                }
            }
        } else {
            parity.extensions
        }
        if (prunedList.none { it.id == updated.id }) {
            return if (prunedList.size != parity.extensions.size) {
                val stamped = if (updated.manager.isNullOrBlank() && effectiveOwner != null) {
                    updated.copy(manager = effectiveOwner)
                } else {
                    updated
                }
                parity.copy(extensions = prunedList + stamped)
            } else {
                parity
            }
        }
        val hasExactOwnerMatch = effectiveOwner != null && prunedList.any {
            it.id == updated.id && SpatialAssistantGovernanceModel.normalizeManager(it.manager) == effectiveOwner
        }
        var replaced = false
        val mapped = prunedList.map { existing ->
            if (!replaced && existing.id == updated.id) {
                val existingMgr = SpatialAssistantGovernanceModel.normalizeManager(existing.manager)
                val ownerMatches = when {
                    effectiveOwner != null -> if (hasExactOwnerMatch) {
                        existingMgr == effectiveOwner
                    } else {
                        existingMgr == null
                    }
                    else -> prunedList.count { it.id == updated.id } == 1
                }
                if (ownerMatches) {
                    replaced = true
                    val preservedManager = effectiveOwner ?: existingMgr
                    if (updated.manager.isNullOrBlank() && preservedManager != null) {
                        updated.copy(manager = preservedManager)
                    } else {
                        updated
                    }
                } else {
                    existing
                }
            } else {
                existing
            }
        }
        // R47-P2-7: When alias pruning dropped manager A's `old-id` row and another manager B already owns `new-id`,
        // `replaced` remains false after skipping B — append manager A's canonical `new-id` row instead of losing it!
        val finalExtensions = if (!replaced && prunedList.size != parity.extensions.size) {
            val stamped = if (updated.manager.isNullOrBlank() && effectiveOwner != null) {
                updated.copy(manager = effectiveOwner)
            } else {
                updated
            }
            mapped + stamped
        } else {
            mapped
        }
        return parity.copy(extensions = finalExtensions)
    }

    private fun syncExtensionInParityListLocked(updated: HubExtension) {
        if (updated.id.isBlank()) return
        state.update { current -> current.copy(hubParity = updatedHubParity(current.hubParity, updated)) }
    }

    private fun demoDetailForLocked(id: String): ExtensionDetail {
        val fromList = state.value.hubParity.extensions.firstOrNull { it.id == id }
        val base = demoDetailsById.getOrPut(id) { SpatialExtensionsModel.demoDetail(id, fromList) }
        if (fromList == null) return base
        val synced = base.copy(
            extension = base.extension.copy(
                version = fromList.version ?: base.extension.version,
                upgrade = fromList.upgrade,
                status = fromList.status.ifBlank { base.extension.status },
                enabled = fromList.enabled ?: base.extension.enabled,
            ),
        )
        demoDetailsById[id] = synced
        return synced
    }

    private fun isRouteUnsupported(err: Throwable): Boolean {
        if (err is UnsupportedOperationException) return true
        val hf = err as? HubFailure ?: return false
        // R42-P2-8: HTTP 404 `no_manager` indicates missing routing ownership (`hub/ownership.go:607-617`),
        // NEVER an unsupported route!
        if (hf.status == 404 && hf.code.equals("no_manager", ignoreCase = true)) return false
        return hf.status == 404 || hf.status == 405 || hf.status == 501
    }
}
